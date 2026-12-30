package service

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
	"gorm.io/gorm"

	"github.com/atopos31/llmio/bridge"
	"github.com/atopos31/llmio/models"
)

// SelfHealMaxDrops 是单次选路的默认删参预算，工具内容降级另计一次。
const SelfHealMaxDrops = 3

// SelfHealNotePrefix 自愈记账短码前缀，后接参数路径（self_heal_dropped:top_k）。
// 经 BridgeNotes 落到 chat_logs.bridge_notes，日志详情抽屉既有通道直接展示。
const SelfHealNotePrefix = "self_heal_dropped:"

func healableStatus(status int) bool {
	return status == 400 || status == 422
}

// paramComplaintPatterns 短语类模式表，捕获组 1 = 参数路径。
// 数据不是逻辑：新上游措辞 = 加一行正则 + 一条表驱动用例
// （docs/plans/usage-insights-plan.md §3.9 的校验循环）。
var paramComplaintPatterns = []*regexp.Regexp{
	// OpenAI 官方：Unknown parameter: 'top_k'.
	regexp.MustCompile(`(?i)unknown parameter:?\s*'([\w.\-]+)'`),
	// OpenAI 兼容第三方（vLLM/OpenRouter 一类）：Unrecognized request argument supplied: logit_bias
	regexp.MustCompile(`(?i)unrecognized request arguments? (?:supplied|provided):?\s*'?([\w.\-]+)'?`),
	// Pydantic 系网关（前缀式）：messages.0.meta: Extra inputs are not permitted
	regexp.MustCompile(`(?i)'?([\w.\-]+)'?\s*:\s*extra inputs are not permitted`),
	// Pydantic 系网关（括号式）：Extra inputs are not permitted (path: top_k)
	regexp.MustCompile(`(?i)extra inputs are not permitted[^\n]*path[=:]\s*'?([\w.\-]+)'?`),
	// Anthropic：Unsupported parameter: 'metadata'
	regexp.MustCompile(`(?i)unsupported parameter:?\s*'([\w.\-]+)'`),
	// Anthropic：top_k is not supported by this model / api
	regexp.MustCompile(`(?i)([\w.\-]+) is not supported by this (?:model|api)`),
	// Gemini：Unknown name "top_k" at 'input'
	regexp.MustCompile(`(?i)unknown name "([\w.\-]+)"`),
	// 通用：field 'foo' is not supported / parameter 'foo' is not supported
	regexp.MustCompile(`(?i)(?:field|parameter) '([\w.\-]+)' is not supported`),
}

// protectedFields 路径**恰好等于**其中之一时不自愈：整删消息流或改流式开关
// 从来不是"自愈"。嵌套子路径（messages.0.metadata）允许删——删的是消息里的
// 一个非标准子字段，消息本体保留。
var protectedFields = map[string]bool{
	"model":               true,
	"messages":            true,
	"stream":              true,
	"tools":               true,
	"parallel_tool_calls": true,
	"system":              true,
	"contents":            true,
	"input":               true,
}

var dropPathShape = regexp.MustCompile(`^[A-Za-z_][\w.\-]*$`)

// For an unstructured rejection, accept only a whole parameter complaint,
// never a phrase embedded in output, an SSE frame or a truncated JSON body.
func plainParamComplaint(body []byte) bool {
	text := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(string(body)), "plain text:"))
	if text == "" || strings.ContainsAny(text, "{}[]\r\n") {
		return false
	}
	for _, re := range paramComplaintPatterns {
		if match := re.FindString(text); match != "" && (match == text || match+"." == text) {
			return true
		}
	}
	return false
}

// DetectParamComplaint 判定一条上游错误是否点名了"我们不认识的参数"。
// 返回参数路径（JSON 点路径，支持 messages.0.foo 的数组下标写法）。
func DetectParamComplaint(status int, body []byte) (string, bool) {
	if !healableStatus(status) {
		return "", false
	}
	return complaintPath(complaintText(body))
}

func complaintPath(text string) (string, bool) {
	for _, re := range paramComplaintPatterns {
		if m := re.FindStringSubmatch(text); m != nil {
			return m[1], true
		}
	}
	return "", false
}

// complaintText 从错误体提取报错文本。三种信封逐个试（message 可能是数组——
// Anthropic 校验器风格，逐项拼接）；都不是 JSON 就按原文匹配，桩上游与真实
// 网关都见过非 JSON 的 400 报文。
//
//	OpenAI:    {"error":{"message":"..."}}
//	Anthropic: {"type":"error","error":{"message":"..."}}
//	Gemini:    {"error":{"message":"...","status":"INVALID_ARGUMENT"}}
func complaintText(body []byte) string {
	for _, key := range []string{"error.message", "message"} {
		v := gjson.GetBytes(body, key)

		switch {
		case v.Type == gjson.String:
			return v.String()
		case v.IsArray():
			var parts []string
			for _, item := range v.Array() {
				parts = append(parts, item.String())
			}
			return strings.Join(parts, "\n")
		}
	}
	if e := gjson.GetBytes(body, "error"); e.Type == gjson.String {
		return e.String() // {"error":"text"} 的简写信封
	}
	return string(body)
}

func dropsOutputContract(sent []byte, path string) bool {
	root, rest, nested := strings.Cut(path, ".")
	var fields []string
	switch root {
	case "response_format", "output_config", "output_format", "tool_choice":
		return true
	case "text":
		fields = []string{"format"}
	case "generationConfig", "generation_config", "config":
		fields = []string{"responseSchema", "response_schema", "responseJsonSchema", "response_json_schema", "responseMimeType", "response_mime_type"}
	default:
		return false
	}
	if nested {
		field, _, _ := strings.Cut(rest, ".")
		return slices.Contains(fields, field)
	}
	parent := gjson.GetBytes(sent, root)
	for _, field := range fields {
		if parent.Get(field).Exists() {
			return true
		}
	}
	return false
}

// PlanDrop 只允许删除实发请求中存在的可选参数，不能连同父对象一起删掉输出约束。
func PlanDrop(sent []byte, path string, dropped map[string]bool) bool {
	if len(path) == 0 || len(path) > 128 || !dropPathShape.MatchString(path) {
		return false
	}
	if protectedFields[path] || dropped[path] || dropsOutputContract(sent, path) {
		return false
	}
	return gjson.GetBytes(sent, path).Exists()
}

// ApplyDrop 从实发请求体删掉指定路径并返回新字节（sjson 点路径原生支持数组
// 下标）。路径已在 PlanDrop 验过，删除失败理论上不可达；真发生时保守返回
// 原样，由调用方的下一轮请求自然失败，不做半截改写。
func ApplyDrop(raw []byte, path string) []byte {
	out, err := sjson.DeleteBytes(raw, path)
	if err != nil {
		return raw
	}
	return out
}

func (a *chatAttempt) heal(body []byte, contentType string, safe, complete bool) string {
	text := complaintText(body)
	if len(a.drops) < a.maxDrops && (safe || complete && !strings.Contains(strings.ToLower(contentType), "text/event-stream") && plainParamComplaint(body)) {
		if path, ok := complaintPath(text); ok && PlanDrop(a.body, path, a.drops) {
			if a.drops == nil {
				a.drops = make(map[string]bool)
			}
			a.drops[path] = true
			a.body = ApplyDrop(a.body, path)
			a.notes.record([]bridge.Note{bridge.Note(SelfHealNotePrefix + path)})
			a.log.Retry = a.retry + len(a.drops)
			return "self-heal: dropped " + path
		}
	}
	if !safe || a.downgraded || !toolContentArrayPattern.MatchString(text) {
		return ""
	}
	next, images := FlattenToolContent(a.body)
	if images < 0 || bytes.Equal(next, a.body) {
		return ""
	}
	a.body, a.downgraded = next, true
	if images > 0 {
		a.notes.record([]bridge.Note{bridge.NoteDroppedToolResultImage})
	}
	a.log.Retry = a.retry + len(a.drops) + 1
	return fmt.Sprintf("downgrade: tool content to text, %d image(s) dropped", images)
}

// DefaultSelfHealPolicy 默认开启：自愈替代的是"整单失败"，不是某个正常工作的
// 功能；且每次删参都有记账与失败行可查，不是静默改写。
func DefaultSelfHealPolicy() *models.SelfHealPolicy {
	return &models.SelfHealPolicy{Enabled: true, MaxDrops: SelfHealMaxDrops}
}

// selfHealCacheTTL 读侧在转发路径上，短 TTL + 写后失效。
const selfHealCacheTTL = 30 * time.Second

var (
	selfHealMu       sync.RWMutex
	selfHealCached   *models.SelfHealPolicy
	selfHealCachedAt time.Time
)

// GetSelfHealPolicy 缺行、空值、坏 JSON 一律回默认继续服务。
func GetSelfHealPolicy(ctx context.Context) *models.SelfHealPolicy {
	selfHealMu.RLock()
	if selfHealCached != nil && time.Since(selfHealCachedAt) < selfHealCacheTTL {
		policy := selfHealCached
		selfHealMu.RUnlock()
		return policy
	}
	selfHealMu.RUnlock()

	config, err := gorm.G[models.Config](models.DB).
		Where("key = ?", models.KeySelfHealPolicy).First(ctx)
	policy := DefaultSelfHealPolicy()
	if err == nil && strings.TrimSpace(config.Value) != "" {
		if err := json.Unmarshal([]byte(config.Value), policy); err != nil {
			policy = DefaultSelfHealPolicy()
		}
	}

	selfHealMu.Lock()
	selfHealCached = policy
	selfHealCachedAt = time.Now()
	selfHealMu.Unlock()
	return policy
}

func InvalidateSelfHealPolicy() {
	selfHealMu.Lock()
	selfHealCached = nil
	selfHealCachedAt = time.Time{}
	selfHealMu.Unlock()
}

// EnsureSelfHealPolicyConfig 在缺行时落一行默认策略，避免每次缓存过期都报 record not found。
func EnsureSelfHealPolicyConfig(ctx context.Context) error {
	return models.EnsureConfigIfMissing(ctx, models.KeySelfHealPolicy, DefaultSelfHealPolicy())
}

// toolContentArrayPattern 识别"上游不收 tool 消息的块数组 content"这类 400。
// 它是**类型错**，按 §3.4 不进通用删参（正确动作不是删参数而是压形状），
// 单独一条协议感知的降级规则处理。
var toolContentArrayPattern = regexp.MustCompile(`(?i)invalid type for 'content': expected a string`)

// ToolContentDowngradeNote 工具结果图片被降级丢弃的记账短码。
const ToolContentDowngradeNote = "dropped_tool_result_image"

// FlattenToolContent 把 rawBody 里所有 role:"tool" 且 content 为块数组的消息
// 压回纯文本字符串（丢 image 块、保 text 块）。返回 (新 body, 丢弃的图片块数)；
// 没有可压的目标时返回 (原 body, -1)。幂等：再跑一遍找不到目标，原样返回。
func FlattenToolContent(raw []byte) ([]byte, int) {
	msgs := gjson.GetBytes(raw, "messages")
	if !msgs.IsArray() {
		return raw, -1
	}
	out := raw
	dropped := 0
	changed := false
	i := 0
	msgs.ForEach(func(_, msg gjson.Result) bool {
		if content := msg.Get("content"); content.IsArray() && msg.Get("role").String() == "tool" {
			var text strings.Builder
			content.ForEach(func(_, part gjson.Result) bool {
				switch part.Get("type").String() {
				case "image_url":
					dropped++
				case "text", "input_text":
					text.WriteString(part.Get("text").String())
				}
				return true
			})
			next, err := sjson.SetBytes(out, fmt.Sprintf("messages.%d.content", i), text.String())
			if err != nil {
				return true
			}
			out, changed = next, true
		}
		i++
		return true
	})
	if !changed {
		return raw, -1
	}
	return out, dropped
}

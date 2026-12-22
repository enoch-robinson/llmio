package modelmeta

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/atopos31/llmio/models"
)

// fetchTotalTimeout 限制目录下载时间，覆盖响应头和完整响应体读取。
// http.go 的 fetchTimeout 只覆盖等待响应头；后台定时刷新还需要给失控的慢响应体
// 一个明确上界，避免一次刷新永久占住后台 goroutine。
const fetchTotalTimeout = 90 * time.Second

// modelsDevURL 是全量端点。
//
// 三个实测过的约束（§2.1）决定了这里的写法：
//   - **没有分片端点**：`api.json?provider=anthropic` 静默忽略参数、照返回全量
//     5.3 MB，所以取子集只能整包拉下来再本地建索引。
//   - **不支持条件请求**：带正确 If-None-Match 仍返回 200 + 全量而不是 304，
//     所以缓存必须按时间（见 Manager.ttl），不能靠 revalidate。
//   - `model-schema.json` **不是字段 schema**，它的 $defs.Model 是 8k 个模型 ID
//     的枚举，所以下面这些结构体只能手写。
const modelsDevURL = "https://models.dev/api.json"

// CurrencyUSD 是两个源共同的口径：USD / 每百万 token。
//
// 写死成常量是因为它**必须**跟着价格一起写进表单：现有表单默认 CNY，
// 不一起改币种就会拿美元数字当人民币计价，而日志页的成本是按 currency
// 渲染的，这个错会直接体现为金额错误（§3.6）。
const CurrencyUSD = "USD"

type modelsDevSource struct {
	client httpDoer
}

func newModelsDevSource(client httpDoer) modelsDevSource { return modelsDevSource{client: client} }

func (modelsDevSource) Name() string { return SourceModelsDev }

type modelsDevProvider struct {
	ID     string                    `json:"id"`
	Npm    string                    `json:"npm"`
	API    string                    `json:"api"`
	Name   string                    `json:"name"`
	Models map[string]modelsDevModel `json:"models"`
}

type modelsDevModalities struct {
	Input []string `json:"input"`
}

type modelsDevLimit struct {
	Context int `json:"context"`
	Output  int `json:"output"`
}

// cost 的三个字段都是指针：源里 cost 会整个缺失（437/8389 条 limit 或 cost
// 任一缺失），单档也可能缺失，而缺失必须一路保持成 nil 到建议里。
type modelsDevCost struct {
	Input     *float64 `json:"input"`
	Output    *float64 `json:"output"`
	CacheRead *float64 `json:"cache_read"`
	// 阶梯定价不在固定三档结构里：用 RawMessage 只判"有没有"，不展开内容。
	// 有阶梯时基础价仍保留供确认，但必须标记 PriceReferenceOnly，不能把基础价
	// 当成固定自动价写进表单。
	Tiers           json.RawMessage `json:"tiers"`
	ContextOver200k json.RawMessage `json:"context_over_200k"`
}

func rawJSONPresent(raw json.RawMessage) bool {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return false
	}
	return !bytes.Equal(trimmed, []byte("null")) &&
		!bytes.Equal(trimmed, []byte("[]")) &&
		!bytes.Equal(trimmed, []byte("{}"))
}

func (c *modelsDevCost) hasTieredPricing() bool {
	if c == nil {
		return false
	}
	return rawJSONPresent(c.Tiers) || rawJSONPresent(c.ContextOver200k)
}

type modelsDevModel struct {
	ToolCall         *bool                `json:"tool_call"`
	StructuredOutput *bool                `json:"structured_output"`
	Modalities       *modelsDevModalities `json:"modalities"`
	Limit            *modelsDevLimit      `json:"limit"`
	Cost             *modelsDevCost       `json:"cost"`
	Status           string               `json:"status"`

	// 新能力字段先按 RawMessage 接收再宽松解释：某个模型把这些字段写成
	// 意外类型时只把该字段视为未知，不能让整份 models.dev 目录解码失败。
	Reasoning              json.RawMessage `json:"reasoning"`
	ReasoningOptions       json.RawMessage `json:"reasoning_options"`
	ReasoningEfforts       json.RawMessage `json:"reasoning_efforts"`
	DefaultReasoningEffort json.RawMessage `json:"default_reasoning_effort"`
}

// parseRawBool 只接受明确的 JSON true/false；缺失、null 或类型异常都保持
// 未知（nil），对应条目里的三态约定。
func parseRawBool(raw json.RawMessage) *bool {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil
	}
	var v bool
	if err := json.Unmarshal(trimmed, &v); err != nil {
		return nil
	}
	return &v
}

func parseRawString(raw json.RawMessage) string {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return ""
	}
	var s string
	if err := json.Unmarshal(trimmed, &s); err != nil {
		return ""
	}
	return s
}

func parseStringList(raw json.RawMessage) []string {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil
	}
	var values []string
	if err := json.Unmarshal(trimmed, &values); err != nil {
		return nil
	}
	var out []string
	seen := make(map[string]bool)
	for _, v := range values {
		if !models.ValidReasoningEffort(v) || seen[v] {
			continue
		}
		seen[v] = true
		out = append(out, v)
	}
	return out
}

// parseReasoningOptions 从 models.dev 的 reasoning_options 中只取明确标为
// effort 的支持等级，以及 option 自己明确给出的 default/default_effort。
// toggle、budget_tokens 等不会凭空折算成 effort 等级。
func parseReasoningOptions(raw json.RawMessage) ([]string, string) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil, ""
	}
	var items []json.RawMessage
	if err := json.Unmarshal(trimmed, &items); err != nil {
		return nil, ""
	}
	var efforts []string
	seen := make(map[string]bool, 8)
	var defaultEffort string
	for _, item := range items {
		var option struct {
			Type          json.RawMessage `json:"type"`
			Values        json.RawMessage `json:"values"`
			Default       json.RawMessage `json:"default"`
			DefaultEffort json.RawMessage `json:"default_effort"`
		}
		if err := json.Unmarshal(item, &option); err != nil {
			continue
		}
		if !strings.EqualFold(strings.TrimSpace(parseRawString(option.Type)), "effort") {
			continue
		}
		for _, v := range parseStringList(option.Values) {
			if !seen[v] {
				seen[v] = true
				efforts = append(efforts, v)
			}
		}
		if defaultEffort == "" {
			defaultEffort = parseRawString(option.Default)
			if defaultEffort == "" {
				defaultEffort = parseRawString(option.DefaultEffort)
			}
		}
	}
	return efforts, defaultEffort
}

func extractModelsDevReasoning(m modelsDevModel) (*bool, []string, string) {
	efforts := parseStringList(m.ReasoningEfforts)
	defaultEffort := parseRawString(m.DefaultReasoningEffort)
	optionEfforts, optionDefault := parseReasoningOptions(m.ReasoningOptions)
	if len(efforts) == 0 {
		efforts = optionEfforts
	}
	if defaultEffort == "" {
		defaultEffort = optionDefault
	}
	return parseRawBool(m.Reasoning), efforts, defaultEffort
}

func (s modelsDevSource) Fetch(ctx context.Context) (*Catalog, error) {
	ctx, cancel := context.WithTimeout(ctx, fetchTotalTimeout)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, modelsDevURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")

	res, err := s.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()

	if res.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("models.dev: status code %d", res.StatusCode)
	}

	body, err := readBoundedBody(res.Body, maxResponseBytes)
	if err != nil {
		return nil, fmt.Errorf("models.dev: read body: %w", err)
	}
	var raw map[string]modelsDevProvider
	if err := json.Unmarshal(body, &raw); err != nil {
		return nil, fmt.Errorf("models.dev: decode: %w", err)
	}
	catalog := parseModelsDev(raw, time.Now())
	if len(catalog.entries) == 0 {
		return nil, fmt.Errorf("models.dev: empty model catalog")
	}
	return catalog, nil
}

// parseModelsDev 把解出来的 JSON 折成 Catalog。
//
// 上游与模型都**排序后**再建索引。JSON 对象解进 map 之后迭代顺序是随机的，
// 而索引的规则是"先写进去的赢"（putIfAbsent），不排序就会让同一份数据
// 每次启动给出不同的匹配结果。
func parseModelsDev(raw map[string]modelsDevProvider, fetchedAt time.Time) *Catalog {
	providerIDs := make([]string, 0, len(raw))
	for id := range raw {
		providerIDs = append(providerIDs, id)
	}
	slices.Sort(providerIDs)

	entries := make([]Entry, 0, 8192)
	infos := make(map[string]ProviderInfo, len(raw))
	for _, pid := range providerIDs {
		p := raw[pid]
		infos[pid] = ProviderInfo{API: p.API, Npm: p.Npm}

		modelIDs := make([]string, 0, len(p.Models))
		for mid := range p.Models {
			modelIDs = append(modelIDs, mid)
		}
		slices.Sort(modelIDs)

		for _, mid := range modelIDs {
			m := p.Models[mid]
			e := Entry{
				Source:           SourceModelsDev,
				Provider:         pid,
				ProviderName:     p.Name,
				Model:            mid,
				Status:           m.Status,
				ToolCall:         m.ToolCall,
				StructuredOutput: m.StructuredOutput,
				Currency:         CurrencyUSD,
			}
			// 视觉和 PDF 是从 modalities.input 里有没有 "image" / "pdf"
			// 折出来的——它们没有独立的布尔字段。整块缺失时是 nil 而不是 false。
			if m.Modalities != nil && m.Modalities.Input != nil {
				e.Image = new(slices.Contains(m.Modalities.Input, "image"))
				e.PDF = new(slices.Contains(m.Modalities.Input, "pdf"))
			}
			e.Reasoning, e.ReasoningEfforts, e.DefaultReasoningEffort = extractModelsDevReasoning(m)
			if m.Limit != nil {
				e.ContextLimit = m.Limit.Context
				e.OutputLimit = m.Limit.Output
			}
			if m.Cost != nil {
				e.InputPrice = m.Cost.Input
				e.OutputPrice = m.Cost.Output
				e.CacheReadPrice = m.Cost.CacheRead
				e.PriceReferenceOnly = m.Cost.hasTieredPricing()
			}
			entries = append(entries, e)
		}
	}
	return buildCatalog(SourceModelsDev, fetchedAt, entries, infos)
}

func boolPtr(v bool) *bool { return &v }

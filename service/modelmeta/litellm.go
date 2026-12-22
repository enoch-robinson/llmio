package modelmeta

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"slices"
	"strings"
	"time"
)

// liteLLMURL 是数据集本体。它在仓库根，适用根目录的 MIT 许可
// （例外只有 enterprise/ 目录，见 §2.2）。
const liteLLMURL = "https://raw.githubusercontent.com/BerriAI/litellm/main/model_prices_and_context_window.json"

// perTokenToPerMillion 把 LiteLLM 的"每 token 美元"折成 llmio 的口径
// "每百万 token 单价"。两个源的价格单位不同，这是唯一需要换算的地方。
const perTokenToPerMillion = 1_000_000

// liteLLMChatModes 是接受的 mode。
//
// 这个文件里有 19 种 mode（image_generation 408 条、embedding 151 条、
// audio_transcription 93 条…）。llmio 是对话代理，嵌入与图像条目的
// 能力字段与价格跟对话不是一回事，混进来只会污染建议。
var liteLLMChatModes = []string{"chat", "completion", "responses"}

type liteLLMSource struct {
	client httpDoer
}

func newLiteLLMSource(client httpDoer) liteLLMSource { return liteLLMSource{client: client} }

func (liteLLMSource) Name() string { return SourceLiteLLM }

type liteLLMEntry struct {
	Mode            string `json:"mode"`
	LiteLLMProvider string `json:"litellm_provider"`

	InputCostPerToken       *float64 `json:"input_cost_per_token"`
	OutputCostPerToken      *float64 `json:"output_cost_per_token"`
	CacheReadInputTokenCost *float64 `json:"cache_read_input_token_cost"`
	// 部分条目只有旧的 cache_hit 字段；作为缓存读单价的后备，显式 0 优先。
	InputCostPerTokenCacheHit *float64 `json:"input_cost_per_token_cache_hit"`

	SupportsFunctionCalling *bool `json:"supports_function_calling"`
	// 结构化输出的正确字段是 supports_response_schema。
	// supports_structured_output 在这个文件里 0/4480 条——映射错了会静默
	// 0 填充，一行日志都不会有（§2.2 的字段名陷阱）。
	SupportsResponseSchema *bool `json:"supports_response_schema"`
	SupportsVision         *bool `json:"supports_vision"`

	// 新增能力字段按 RawMessage 接，类型异常只让该字段保持未知，
	// 不会导致整条对话模型被 Unmarshal 失败而跳过。
	SupportsReasoning         json.RawMessage `json:"supports_reasoning"`
	SupportsPDFInput          json.RawMessage `json:"supports_pdf_input"`
	ReasoningEfforts          json.RawMessage `json:"reasoning_efforts"`
	SupportedReasoningEfforts json.RawMessage `json:"supported_reasoning_efforts"`
	DefaultReasoningEffort    json.RawMessage `json:"default_reasoning_effort"`

	DeprecationDate *string `json:"deprecation_date"`

	MaxInputTokens  *int `json:"max_input_tokens"`
	MaxOutputTokens *int `json:"max_output_tokens"`
}

func (s liteLLMSource) Fetch(ctx context.Context) (*Catalog, error) {
	ctx, cancel := context.WithTimeout(ctx, fetchTotalTimeout)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, liteLLMURL, nil)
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
		return nil, fmt.Errorf("litellm: status code %d", res.StatusCode)
	}

	body, err := readBoundedBody(res.Body, maxResponseBytes)
	if err != nil {
		return nil, fmt.Errorf("litellm: read body: %w", err)
	}
	// 先解成 RawMessage 再逐条解：顶层除了模型条目还有两个**必须排除**的键
	// （sample_spec 是文档占位符、fallback_generalizations 是正则规则表），
	// 它们与模型条目共用一个命名空间，逐条解才能既跳过它们又不因为某一条
	// 形态意外而整包失败。
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(body, &raw); err != nil {
		return nil, fmt.Errorf("litellm: decode: %w", err)
	}
	catalog := parseLiteLLM(raw, time.Now())
	if len(catalog.entries) == 0 {
		return nil, fmt.Errorf("litellm: empty model catalog")
	}
	return catalog, nil
}

// parseLiteLLM 折成 Catalog。
//
// 键排序后再建索引，理由与 models.dev 那边相同：putIfAbsent 的规则是
// "先写的赢"，不排序就会让重复键（`together_ai/baai/...` 与
// `together_ai/BAAI/...` 这类大小写重复，go 的 map 会静默取后者）在
// 每次启动给出不同结果。
func parseLiteLLM(raw map[string]json.RawMessage, fetchedAt time.Time) *Catalog {
	keys := make([]string, 0, len(raw))
	for k := range raw {
		if k == "sample_spec" || k == "fallback_generalizations" {
			continue
		}
		keys = append(keys, k)
	}
	slices.Sort(keys)

	entries := make([]Entry, 0, len(keys))
	for _, key := range keys {
		var e liteLLMEntry
		if err := json.Unmarshal(raw[key], &e); err != nil {
			// 单条解不动就跳过。一条形态意外不该让整份建议消失。
			continue
		}
		if e.LiteLLMProvider == "" || !slices.Contains(liteLLMChatModes, e.Mode) {
			continue
		}
		cacheReadCost := e.CacheReadInputTokenCost
		if cacheReadCost == nil {
			cacheReadCost = e.InputCostPerTokenCacheHit
		}
		efforts := parseStringList(e.ReasoningEfforts)
		if len(efforts) == 0 {
			efforts = parseStringList(e.SupportedReasoningEfforts)
		}
		entries = append(entries, Entry{
			Source:                 SourceLiteLLM,
			Provider:               e.LiteLLMProvider,
			ProviderName:           e.LiteLLMProvider, // LiteLLM 没有显示名，用 id 顶
			Model:                  key,
			Status:                 liteLLMStatus(e),
			ToolCall:               e.SupportsFunctionCalling,
			StructuredOutput:       e.SupportsResponseSchema,
			Image:                  e.SupportsVision,
			Reasoning:              parseRawBool(e.SupportsReasoning),
			PDF:                    parseRawBool(e.SupportsPDFInput),
			ReasoningEfforts:       efforts,
			DefaultReasoningEffort: parseRawString(e.DefaultReasoningEffort),
			InputPrice:             scaleCost(e.InputCostPerToken),
			OutputPrice:            scaleCost(e.OutputCostPerToken),
			CacheReadPrice:         scaleCost(cacheReadCost),
			PriceReferenceOnly:     hasLiteLLMContextTierPricing(raw[key]),
			Currency:               CurrencyUSD,
			ContextLimit:           intOrZero(e.MaxInputTokens),
			OutputLimit:            intOrZero(e.MaxOutputTokens),
		})
	}
	return buildCatalog(SourceLiteLLM, fetchedAt, entries, nil)
}

// 实际上下文阶梯键的前缀：只认输入、输出、缓存读三档的 `*_above_*_tokens`。
// 仅 batch / flex / priority / 缓存写费用（cache_creation_*）都不是上下文阶梯；
// 前缀之后仍要求出现 "tokens"（如 above_200k_tokens），避免匹配到 above_1hr。
var liteLLMContextTierPrefixes = [...]string{
	"input_cost_per_token_above_",
	"output_cost_per_token_above_",
	"cache_read_input_token_cost_above_",
}

func isLiteLLMContextTierPricingKey(key string) bool {
	for _, prefix := range liteLLMContextTierPrefixes {
		if strings.HasPrefix(key, prefix) {
			// 只认基础上下文阶梯（above_*_tokens）；*_tokens_batches 是批处理
			// 变体，不能单独视为基础阶梯。
			return strings.HasSuffix(key[len(prefix):], "_tokens")
		}
	}
	return false
}

// hasLiteLLMContextTierPricing 用 Token + RawMessage 扫描一层对象键，
// 不把整条额外字段反序列化成 map[string]any（嵌套对象 / 数组只按原样跳过）。
// 绝大多数条目没有任何 *_above_ 字段，先按原始字节快速判无，避免每条都
// 再走一遍 decoder。
func hasLiteLLMContextTierPricing(raw json.RawMessage) bool {
	if !bytes.Contains(raw, []byte("_above_")) {
		return false
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	tok, err := dec.Token()
	if err != nil {
		return false
	}
	delim, ok := tok.(json.Delim)
	if !ok || delim != '{' {
		return false
	}
	for dec.More() {
		keyTok, err := dec.Token()
		if err != nil {
			return false
		}
		key, ok := keyTok.(string)
		if ok && isLiteLLMContextTierPricingKey(key) {
			return true
		}
		var value json.RawMessage
		if err := dec.Decode(&value); err != nil {
			return false
		}
	}
	return false
}

// liteLLMStatus 把 deprecation_date 折成 status。
//
// 只判"有没有这个字段"，**不拿它跟今天比**：比日期会让同一个模型在今年
// 得到建议、明年得不到，测试也就钉不住。而它的用途只有一个——默认不给建议——
// 所以取保守的那一侧是对的。
func liteLLMStatus(e liteLLMEntry) string {
	if e.DeprecationDate != nil && *e.DeprecationDate != "" {
		return "deprecated"
	}
	return ""
}

// costDecimals 是折算后保留的小数位。
//
// 它修的是浮点乘法的表示误差，不是"四舍五入到某个精度"：源里写的是
// 3.2e-06，乘 1e6 在数学上正好是 3.2，但 float64 给出 3.1999999999999997。
// 这个数字会一路进表单输入框、进库、再被读回来显示，肉眼可见的丑，
// 而它一个 bit 的信息量都没有。
//
// 6 位绰绰有余：源里最细的一档是 1e-09/token，折过来是 0.001/百万。
const costDecimals = 6

func scaleCost(perToken *float64) *float64 {
	if perToken == nil {
		return nil
	}
	raw := *perToken
	if math.IsNaN(raw) || math.IsInf(raw, 0) || raw < 0 {
		return nil
	}
	// 显式 0 表示免费，必须保留为 0；正数折算后舍入到 0 则是精度丢失，
	// 不能伪装成免费。
	if raw == 0 {
		return new(0.0)
	}
	scaled := raw * perTokenToPerMillion
	if math.IsNaN(scaled) || math.IsInf(scaled, 0) {
		return nil
	}
	scale := math.Pow10(costDecimals)
	rounded := math.Round(scaled*scale) / scale
	if math.IsNaN(rounded) || math.IsInf(rounded, 0) || rounded == 0 {
		return nil
	}
	return new(rounded)
}

func intOrZero(v *int) int {
	if v == nil {
		return 0
	}
	return *v
}

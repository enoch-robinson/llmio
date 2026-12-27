package modelmeta

import (
	"bytes"
	"cmp"
	"encoding/json"
	"maps"
	"math"
	"slices"
	"strings"
	"time"
)

// liteLLMURL 是数据集本体。它在仓库根，适用根目录的 MIT 许可
// （例外只有 enterprise/ 目录，见 §2.2）。
const liteLLMURL = "https://raw.githubusercontent.com/BerriAI/litellm/main/model_prices_and_context_window.json"

const perTokenToPerMillion = 1_000_000

var liteLLMChatModes = []string{"chat", "completion", "responses"}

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

func parseLiteLLM(raw map[string]json.RawMessage, fetchedAt time.Time) *Catalog {
	entries := make([]Entry, 0, len(raw))
	for _, key := range slices.Sorted(maps.Keys(raw)) {
		if key == "sample_spec" || key == "fallback_generalizations" {
			continue
		}
		var e liteLLMEntry
		if err := json.Unmarshal(raw[key], &e); err != nil {
			// 单条解不动就跳过。一条形态意外不该让整份建议消失。
			continue
		}
		if e.LiteLLMProvider == "" || !slices.Contains(liteLLMChatModes, e.Mode) {
			continue
		}
		cacheReadCost := cmp.Or(e.CacheReadInputTokenCost, e.InputCostPerTokenCacheHit)
		efforts := appendEfforts(nil, e.ReasoningEfforts)
		if len(efforts) == 0 {
			efforts = appendEfforts(nil, e.SupportedReasoningEfforts)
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
			Reasoning:              optionalJSON[*bool](e.SupportsReasoning),
			PDF:                    optionalJSON[*bool](e.SupportsPDFInput),
			ReasoningEfforts:       efforts,
			DefaultReasoningEffort: optionalJSON[string](e.DefaultReasoningEffort),
			InputPrice:             scaleCost(e.InputCostPerToken),
			OutputPrice:            scaleCost(e.OutputCostPerToken),
			CacheReadPrice:         scaleCost(cacheReadCost),
			PriceReferenceOnly:     hasLiteLLMContextTierPricing(raw[key]),
			Currency:               CurrencyUSD,
			ContextLimit:           intOrZero(e.MaxInputTokens),
			OutputLimit:            intOrZero(e.MaxOutputTokens),
		})
	}
	return NewCatalog(SourceLiteLLM, fetchedAt, entries, nil)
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

func hasLiteLLMContextTierPricing(raw json.RawMessage) bool {
	if !bytes.Contains(raw, []byte("_above_")) {
		return false
	}
	for key := range optionalJSON[map[string]json.RawMessage](raw) {
		if isLiteLLMContextTierPricingKey(key) {
			return true
		}
	}
	return false
}

// 是否废弃只看 deprecation_date 是否非空，不与当前时间比较。
func liteLLMStatus(e liteLLMEntry) string {
	if e.DeprecationDate != nil && *e.DeprecationDate != "" {
		return "deprecated"
	}
	return ""
}

// 折算后保留六位小数，消除 3.2e-06 乘 1e6 变成 3.1999999999999997 等表示误差。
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

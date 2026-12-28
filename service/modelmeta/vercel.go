package modelmeta

import (
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
)

// vercelURL 是 Vercel AI Gateway 的公开模型目录。固定地址、无密钥；
// 只在渠道 base_url 主机精确等于 vercelOfficialHost 时按需请求，
// 不把任何用户地址拿来做外联。
const vercelURL = vercelAPIBaseURL + "/models"

const vercelAPIBaseURL = "https://" + vercelOfficialHost + "/v1"

type vercelModalities struct {
	Input *[]string `json:"input"`
}

type vercelModel struct {
	ID                  string                     `json:"id"`
	Type                string                     `json:"type"`
	ContextWindow       int                        `json:"context_window"`
	MaxTokens           int                        `json:"max_tokens"`
	Modalities          *vercelModalities          `json:"modalities"`
	SupportedParameters *[]string                  `json:"supported_parameters"`
	Pricing             map[string]json.RawMessage `json:"pricing"`
}

func parseVercel(body []byte) (*Catalog, error) {
	var env struct {
		Data []json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(body, &env); err != nil {
		return nil, fmt.Errorf("vercel: decode: %w", err)
	}

	entries := make([]Entry, 0, len(env.Data))
	for _, raw := range env.Data {
		var m vercelModel
		if err := json.Unmarshal(raw, &m); err != nil {
			continue
		}
		// 只收 language 模型：embedding / image / video 等条目的能力与
		// 计费口径与对话代理不是一回事。
		if m.Type != "language" || m.ID == "" {
			continue
		}
		e := Entry{
			Source:       SourceVercel,
			Provider:     SourceVercel,
			ProviderName: "Vercel AI Gateway",
			Model:        m.ID,
			Currency:     CurrencyUSD,
			ContextLimit: m.ContextWindow,
			OutputLimit:  m.MaxTokens,
		}
		if m.Modalities != nil && m.Modalities.Input != nil {
			e.Image = new(slices.Contains(*m.Modalities.Input, "image"))
		}
		if m.SupportedParameters != nil {
			params := *m.SupportedParameters
			e.ToolCall = new(slices.Contains(params, "tools"))
			e.StructuredOutput = new(slices.Contains(params, "structured_outputs") || slices.Contains(params, "response_format"))
		}
		var invalidInput, invalidOutput, invalidCache bool
		e.InputPrice, invalidInput = vercelPriceFromToken(m.Pricing["input"])
		e.OutputPrice, invalidOutput = vercelPriceFromToken(m.Pricing["output"])
		e.CacheReadPrice, invalidCache = vercelPriceFromToken(m.Pricing["input_cache_read"])
		e.PriceReferenceOnly = invalidInput || invalidOutput || invalidCache || vercelPricingComplex(m.Pricing)
		entries = append(entries, e)
	}
	if len(entries) == 0 {
		return nil, fmt.Errorf("vercel: empty payload")
	}
	slices.SortFunc(entries, func(a, b Entry) int { return strings.Compare(a.Model, b.Model) })

	infos := map[string]ProviderInfo{
		SourceVercel: {API: vercelAPIBaseURL},
	}
	return NewCatalog(SourceVercel, time.Now(), entries, infos), nil
}

// vercelPriceFromToken 把价格字符串（USD/token）转成每百万 token，
// 保留 6 位小数。0、缺失与无效/动态价格严格分开：
//   - 缺失 / null -> (nil, false)
//   - "0" -> 指针 0
//   - "-1" 或其他负数 / 非法值 -> (nil, true)，由调用方标为仅参考
func vercelPriceFromToken(raw json.RawMessage) (*float64, bool) {
	token := strings.TrimSpace(string(raw))
	if token == "" || token == "null" {
		return nil, false
	}
	if strings.HasPrefix(token, "\"") {
		token = strings.TrimSpace(optionalJSON[string](raw))
	}
	f, err := strconv.ParseFloat(token, 64)
	if err != nil {
		return nil, true
	}
	v := scaleCost(&f)
	return v, v == nil
}

// vercelPricingComplex 识别不能当作单一确定性价格使用的计费结构。
// 缓存写、搜索等附加费用不是基础单价，不混入 input/output/cache_read；
// 这里只看会改变基础单价语义的那些标记。
func vercelPricingComplex(pricing map[string]json.RawMessage) bool {
	for key, raw := range pricing {
		switch key {
		case "request", "overrides", "regional", "fast", "varies_by_provider":
		default:
			if !strings.HasSuffix(key, "_tiers") {
				continue
			}
		}
		if vercelCharge(raw, key == "request") {
			return true
		}
	}
	return false
}

func vercelCharge(raw json.RawMessage, request bool) bool {
	s := strings.TrimSpace(string(raw))
	if s == "" || s == "null" {
		return false
	}
	switch s[0] {
	case '"':
		var v string
		if err := json.Unmarshal(raw, &v); err != nil {
			return true
		}
		s = strings.TrimSpace(v)
		if !request {
			return s != "" && s != "0" && s != "false"
		}
	case '[', '{':
		// 非空结构即使内部全是 0 也仍然有分区域或分档语义。
		return request || len(s) < 2 || strings.TrimSpace(s[1:len(s)-1]) != ""
	}
	if s == "" || (!request && s == "false") {
		return false
	}
	f, err := strconv.ParseFloat(s, 64)
	return err != nil || f != 0
}

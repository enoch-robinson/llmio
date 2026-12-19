package modelmeta

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
)

// vercelURL 是 Vercel AI Gateway 的公开模型目录。固定地址、无密钥；
// 只在渠道 base_url 主机精确等于 vercelOfficialHost 时按需请求，
// 不把任何用户地址拿来做外联。
const vercelURL = "https://ai-gateway.vercel.sh/v1/models"

const vercelAPIBaseURL = "https://ai-gateway.vercel.sh/v1"

type vercelSource struct {
	client httpDoer
}

func newVercelSource(client httpDoer) vercelSource { return vercelSource{client: client} }

func (vercelSource) Name() string { return SourceVercel }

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

func (s vercelSource) Fetch(ctx context.Context) (*Catalog, error) {
	ctx, cancel := context.WithTimeout(ctx, fetchTimeout)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, vercelURL, nil)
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
		return nil, fmt.Errorf("vercel: status code %d", res.StatusCode)
	}

	body, err := readBoundedBody(res.Body, maxResponseBytes)
	if err != nil {
		return nil, fmt.Errorf("vercel: read body: %w", err)
	}
	var env struct {
		Data []json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(body, &env); err != nil {
		return nil, fmt.Errorf("vercel: decode: %w", err)
	}
	if len(env.Data) == 0 {
		return nil, fmt.Errorf("vercel: empty payload")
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
		if len(m.Pricing) > 0 {
			in, inInvalid := vercelPriceFromToken(m.Pricing["input"])
			out, outInvalid := vercelPriceFromToken(m.Pricing["output"])
			cacheRead, cacheInvalid := vercelPriceFromToken(m.Pricing["input_cache_read"])
			e.InputPrice = in
			e.OutputPrice = out
			e.CacheReadPrice = cacheRead
			if inInvalid || outInvalid || cacheInvalid || vercelPricingComplex(m.Pricing) {
				e.PriceReferenceOnly = true
			}
		}
		entries = append(entries, e)
	}
	if len(entries) == 0 {
		return nil, fmt.Errorf("vercel: empty payload")
	}
	slices.SortFunc(entries, func(a, b Entry) int { return strings.Compare(a.Model, b.Model) })

	infos := map[string]ProviderInfo{
		SourceVercel: {API: vercelAPIBaseURL},
	}
	return buildCatalog(SourceVercel, time.Now(), entries, infos), nil
}

// vercelPriceFromToken 把价格字符串（USD/token）转成每百万 token，
// 保留 6 位小数。0、缺失与无效/动态价格严格分开：
//   - 缺失 / null -> (nil, false)
//   - "0" -> 指针 0
//   - "-1" 或其他负数 / 非法值 -> (nil, true)，由调用方标为仅参考
func vercelPriceFromToken(raw json.RawMessage) (*float64, bool) {
	raw = json.RawMessage(strings.TrimSpace(string(raw)))
	if len(raw) == 0 || string(raw) == "null" {
		return nil, false
	}
	token := string(raw)
	if raw[0] == '"' {
		var s string
		if err := json.Unmarshal(raw, &s); err != nil {
			return nil, true
		}
		token = s
	}
	token = strings.TrimSpace(token)
	if token == "" {
		return nil, true
	}
	f, err := strconv.ParseFloat(token, 64)
	if err != nil || math.IsNaN(f) || math.IsInf(f, 0) || f < 0 {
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
		switch {
		case key == "overrides" || key == "regional" || key == "fast" || key == "varies_by_provider":
			if vercelMeaningfulJSON(raw) {
				return true
			}
		case strings.HasSuffix(key, "_tiers"):
			if vercelMeaningfulJSON(raw) {
				return true
			}
		case key == "request":
			if vercelNonZeroNumber(raw) {
				return true
			}
		}
	}
	return false
}

func vercelMeaningfulJSON(raw json.RawMessage) bool {
	s := strings.TrimSpace(string(raw))
	if s == "" || s == "null" || s == "false" || s == "[]" || s == "{}" {
		return false
	}
	switch s[0] {
	case '"':
		var v string
		if err := json.Unmarshal([]byte(s), &v); err != nil {
			return true
		}
		v = strings.TrimSpace(v)
		return v != "" && v != "0" && v != "false"
	case '[':
		var arr []json.RawMessage
		if err := json.Unmarshal([]byte(s), &arr); err != nil {
			return true
		}
		// 非空结构一律视为复杂计费，不递归检查内部值；即使里面
		// 全是 0（例如 regional.us.price=0）也仍然有分区域语义。
		return len(arr) > 0
	case '{':
		var obj map[string]json.RawMessage
		if err := json.Unmarshal([]byte(s), &obj); err != nil {
			return true
		}
		return len(obj) > 0
	default:
		f, err := strconv.ParseFloat(s, 64)
		if err != nil {
			return true
		}
		return f != 0
	}
}

func vercelNonZeroNumber(raw json.RawMessage) bool {
	s := strings.TrimSpace(string(raw))
	if s == "" || s == "null" {
		return false
	}
	if s[0] == '"' {
		var v string
		if err := json.Unmarshal([]byte(s), &v); err != nil {
			return true
		}
		s = strings.TrimSpace(v)
	}
	if s == "" {
		return false
	}
	f, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return true
	}
	return f != 0
}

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

// huggingFaceURL 是 Hugging Face Router 的公开模型目录。免密、固定端点，
// 不接受用户输入，也不带任何凭据。
const huggingFaceURL = "https://router.huggingface.co/v1/models"

// huggingFaceAPI 用于把 router.huggingface.co/v1 对齐到本来源。
const huggingFaceAPI = "https://router.huggingface.co/v1"

const huggingFaceProviderName = "Hugging Face"

type huggingFaceSource struct {
	client httpDoer
}

func newHuggingFaceSource(client httpDoer) Source {
	return huggingFaceSource{client: client}
}

func (huggingFaceSource) Name() string { return SourceHuggingFace }

type huggingFaceResponse struct {
	Data []huggingFaceModel `json:"data"`
}

type huggingFaceArchitecture struct {
	InputModalities []string `json:"input_modalities"`
}

type huggingFacePrice struct {
	value *float64
}

// UnmarshalJSON 只接受有限的非负数字。
//
// 0 是合法价格（显式写 0 ≠ 缺失），但缺失、负数、null、字符串等非法值
// 一律变成 nil，不能拿 0 冒充"免费"。
func (p *huggingFacePrice) UnmarshalJSON(data []byte) error {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		p.value = nil
		return nil
	}
	var v float64
	if err := json.Unmarshal(trimmed, &v); err != nil {
		p.value = nil
		return nil
	}
	if math.IsNaN(v) || math.IsInf(v, 0) || v < 0 {
		p.value = nil
		return nil
	}
	p.value = new(v)
	return nil
}

type huggingFacePricing struct {
	Input          huggingFacePrice `json:"input"`
	Output         huggingFacePrice `json:"output"`
	InputCacheRead huggingFacePrice `json:"input_cache_read"`
}

type huggingFaceOffer struct {
	Provider                 string          `json:"provider"`
	Status                   string          `json:"status"`
	IsFree                   *bool           `json:"is_free"`
	SupportsTools            *bool           `json:"supports_tools"`
	SupportsStructuredOutput *bool           `json:"supports_structured_output"`
	ContextLength            *int            `json:"context_length"`
	MaxCompletionTokens      *int            `json:"max_completion_tokens"`
	Pricing                  json.RawMessage `json:"pricing"`

	inputPrice     *float64
	cacheReadPrice *float64
	outputPrice    *float64
}

type huggingFaceModel struct {
	ID           string                   `json:"id"`
	Architecture *huggingFaceArchitecture `json:"architecture"`
	Providers    []huggingFaceOffer       `json:"providers"`
}

func (s huggingFaceSource) Fetch(ctx context.Context) (*Catalog, error) {
	ctx, cancel := context.WithTimeout(ctx, fetchTimeout)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, huggingFaceURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")

	res, err := s.client.Do(req)
	if err != nil {
		return nil, err
	}
	if res == nil {
		return nil, fmt.Errorf("huggingface: empty response")
	}
	defer res.Body.Close()

	if res.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("huggingface: status code %d", res.StatusCode)
	}

	body, err := readBoundedBody(res.Body, maxResponseBytes)
	if err != nil {
		return nil, fmt.Errorf("huggingface: read body: %w", err)
	}
	return parseHuggingFace(body, time.Now())
}

// parseHuggingFace 把公开目录折成索引。
//
// 每个 live offer 建一条 `<org>/<model>:<provider>` 条目；原始
// `<org>/<model>` 的每一档价格只在各家取值一致时回填，全缺保持 nil，
// 只有真实分歧（含一方有值另一方缺失）才整组留空并标记 PriceReferenceOnly。
func parseHuggingFace(body []byte, fetchedAt time.Time) (*Catalog, error) {
	var payload huggingFaceResponse
	if err := json.Unmarshal(body, &payload); err != nil {
		return nil, fmt.Errorf("huggingface: decode: %w", err)
	}
	if len(payload.Data) == 0 {
		return nil, fmt.Errorf("huggingface: empty payload")
	}

	slices.SortFunc(payload.Data, func(a, b huggingFaceModel) int {
		return strings.Compare(a.ID, b.ID)
	})

	entries := make([]Entry, 0, len(payload.Data)*4)
	for _, model := range payload.Data {
		modelID := strings.TrimSpace(model.ID)
		if modelID == "" {
			continue
		}

		image := huggingFaceImage(model.Architecture)
		offers := make([]huggingFaceOffer, 0, len(model.Providers))
		for _, offer := range model.Providers {
			offer.Provider = strings.TrimSpace(offer.Provider)
			if offer.Provider == "" || !strings.EqualFold(strings.TrimSpace(offer.Status), "live") {
				continue
			}
			// is_free 是临时状态，不能当成永久 0 价；价格只认 pricing 里明确给出的数值。
			offer.inputPrice, offer.cacheReadPrice, offer.outputPrice = parseHuggingFacePricing(offer.Pricing)
			offers = append(offers, offer)
		}
		if len(offers) == 0 {
			continue
		}
		slices.SortFunc(offers, func(a, b huggingFaceOffer) int {
			return strings.Compare(a.Provider, b.Provider)
		})

		for _, offer := range offers {
			entries = append(entries, Entry{
				Source:             SourceHuggingFace,
				Provider:           SourceHuggingFace,
				ProviderName:       huggingFaceProviderName,
				Model:              modelID + ":" + offer.Provider,
				ToolCall:           offer.SupportsTools,
				StructuredOutput:   offer.SupportsStructuredOutput,
				Image:              image,
				InputPrice:         offer.inputPrice,
				CacheReadPrice:     offer.cacheReadPrice,
				OutputPrice:        offer.outputPrice,
				Currency:           CurrencyUSD,
				ContextLimit:       huggingFaceLimit(offer.ContextLength),
				OutputLimit:        huggingFaceLimit(offer.MaxCompletionTokens),
				PriceReferenceOnly: huggingFaceOfferIsFree(offer),
			})
		}

		base := Entry{
			Source:           SourceHuggingFace,
			Provider:         SourceHuggingFace,
			ProviderName:     huggingFaceProviderName,
			Model:            modelID,
			ToolCall:         consistentHuggingFaceBool(offers, func(o huggingFaceOffer) *bool { return o.SupportsTools }),
			StructuredOutput: consistentHuggingFaceBool(offers, func(o huggingFaceOffer) *bool { return o.SupportsStructuredOutput }),
			Image:            image,
			Currency:         CurrencyUSD,
			ContextLimit:     consistentHuggingFaceInt(offers, func(o huggingFaceOffer) int { return huggingFaceLimit(o.ContextLength) }),
			OutputLimit:      consistentHuggingFaceInt(offers, func(o huggingFaceOffer) int { return huggingFaceLimit(o.MaxCompletionTokens) }),
		}
		base.InputPrice, base.CacheReadPrice, base.OutputPrice, base.PriceReferenceOnly = consistentHuggingFacePrices(offers)
		entries = append(entries, base)
	}
	if len(entries) == 0 {
		return nil, fmt.Errorf("huggingface: no live models")
	}

	infos := map[string]ProviderInfo{
		SourceHuggingFace: {API: huggingFaceAPI},
	}
	return buildCatalog(SourceHuggingFace, fetchedAt, entries, infos), nil
}

func huggingFaceImage(arch *huggingFaceArchitecture) *bool {
	if arch == nil || arch.InputModalities == nil {
		return nil
	}
	return new(slices.Contains(arch.InputModalities, "image"))
}

func huggingFaceLimit(v *int) int {
	if v == nil || *v < 0 {
		return 0
	}
	return *v
}

func parseHuggingFacePricing(raw json.RawMessage) (input, cacheRead, output *float64) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil, nil, nil
	}
	var pricing huggingFacePricing
	if err := json.Unmarshal(trimmed, &pricing); err != nil {
		return nil, nil, nil
	}
	return pricing.Input.value, pricing.InputCacheRead.value, pricing.Output.value
}

func huggingFaceOfferIsFree(offer huggingFaceOffer) bool {
	return offer.IsFree != nil && *offer.IsFree
}

func consistentHuggingFaceBool(offers []huggingFaceOffer, get func(huggingFaceOffer) *bool) *bool {
	if len(offers) == 0 {
		return nil
	}
	first := get(offers[0])
	if first == nil {
		return nil
	}
	for _, offer := range offers[1:] {
		cur := get(offer)
		if cur == nil || *cur != *first {
			return nil
		}
	}
	return new(*first)
}

func consistentHuggingFaceInt(offers []huggingFaceOffer, get func(huggingFaceOffer) int) int {
	if len(offers) == 0 {
		return 0
	}
	first := get(offers[0])
	for _, offer := range offers[1:] {
		if get(offer) != first {
			return 0
		}
	}
	return first
}

// consistentHuggingFacePrice 比较单档价格。
//
// 所有 offer 都缺这一档 -> (nil, false)，缺项不是冲突；
// 各家都给值但不一致，或一方有值另一方缺失 -> (nil, true)。
func consistentHuggingFacePrice(offers []huggingFaceOffer, get func(huggingFaceOffer) *float64) (*float64, bool) {
	var first *float64
	sawValue := false
	hasMissing := false
	for _, offer := range offers {
		v := get(offer)
		if v == nil {
			hasMissing = true
			continue
		}
		if sawValue && *v != *first {
			return nil, true
		}
		if hasMissing {
			return nil, true
		}
		sawValue = true
		first = v
	}
	if !sawValue || hasMissing {
		return nil, hasMissing && sawValue
	}
	return first, false
}

func consistentHuggingFacePrices(offers []huggingFaceOffer) (input, cacheRead, output *float64, referenceOnly bool) {
	if len(offers) == 0 {
		return nil, nil, nil, false
	}
	input, inputConflict := consistentHuggingFacePrice(offers, func(o huggingFaceOffer) *float64 { return o.inputPrice })
	cacheRead, cacheReadConflict := consistentHuggingFacePrice(offers, func(o huggingFaceOffer) *float64 { return o.cacheReadPrice })
	output, outputConflict := consistentHuggingFacePrice(offers, func(o huggingFaceOffer) *float64 { return o.outputPrice })
	if inputConflict || cacheReadConflict || outputConflict {
		return nil, nil, nil, true
	}
	anyFree := false
	for _, offer := range offers {
		if huggingFaceOfferIsFree(offer) {
			anyFree = true
			break
		}
	}
	return input, cacheRead, output, anyFree
}

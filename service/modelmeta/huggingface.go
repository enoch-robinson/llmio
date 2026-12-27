package modelmeta

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"
)

// huggingFaceURL 是 Hugging Face Router 的公开模型目录。免密、固定端点，
// 不接受用户输入，也不带任何凭据。
const huggingFaceURL = huggingFaceAPI + "/models"

// huggingFaceAPI 用于把 router.huggingface.co/v1 对齐到本来源。
const huggingFaceAPI = "https://" + huggingFaceOfficialHost + "/v1"

const huggingFaceProviderName = "Hugging Face"

type huggingFaceResponse struct {
	Data []huggingFaceModel `json:"data"`
}

type huggingFaceArchitecture struct {
	InputModalities []string `json:"input_modalities"`
}

type huggingFacePricing struct {
	Input          json.RawMessage `json:"input"`
	Output         json.RawMessage `json:"output"`
	InputCacheRead json.RawMessage `json:"input_cache_read"`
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
}

type huggingFaceModel struct {
	ID           string                   `json:"id"`
	Architecture *huggingFaceArchitecture `json:"architecture"`
	Providers    []huggingFaceOffer       `json:"providers"`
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
		offers := model.Providers[:0]
		for _, offer := range model.Providers {
			offer.Provider = strings.TrimSpace(offer.Provider)
			if offer.Provider == "" || !strings.EqualFold(strings.TrimSpace(offer.Status), "live") {
				continue
			}
			offers = append(offers, offer)
		}
		if len(offers) == 0 {
			continue
		}
		slices.SortFunc(offers, func(a, b huggingFaceOffer) int {
			return strings.Compare(a.Provider, b.Provider)
		})

		start := len(entries)
		for _, offer := range offers {
			pricing := optionalJSON[huggingFacePricing](offer.Pricing)
			entries = append(entries, Entry{
				Source:           SourceHuggingFace,
				Provider:         SourceHuggingFace,
				ProviderName:     huggingFaceProviderName,
				Model:            modelID + ":" + offer.Provider,
				ToolCall:         offer.SupportsTools,
				StructuredOutput: offer.SupportsStructuredOutput,
				Image:            image,
				InputPrice:       huggingFacePrice(pricing.Input),
				CacheReadPrice:   huggingFacePrice(pricing.InputCacheRead),
				OutputPrice:      huggingFacePrice(pricing.Output),
				Currency:         CurrencyUSD,
				ContextLimit:     max(0, intOrZero(offer.ContextLength)),
				OutputLimit:      max(0, intOrZero(offer.MaxCompletionTokens)),
				// is_free 是临时状态，不能当成永久 0 价。
				PriceReferenceOnly: offer.IsFree != nil && *offer.IsFree,
			})
		}
		entries = append(entries, huggingFaceBase(modelID, entries[start:]))
	}
	if len(entries) == 0 {
		return nil, fmt.Errorf("huggingface: no live models")
	}

	infos := map[string]ProviderInfo{
		SourceHuggingFace: {API: huggingFaceAPI},
	}
	return NewCatalog(SourceHuggingFace, fetchedAt, entries, infos), nil
}

func huggingFaceImage(arch *huggingFaceArchitecture) *bool {
	if arch == nil || arch.InputModalities == nil {
		return nil
	}
	return new(slices.Contains(arch.InputModalities, "image"))
}

func huggingFacePrice(raw json.RawMessage) *float64 {
	price := optionalJSON[*float64](raw)
	if price != nil && *price < 0 {
		return nil
	}
	return price
}

func equalPtr[T comparable](a, b *T) bool {
	return a == b || (a != nil && b != nil && *a == *b)
}

func huggingFaceBase(id string, offers []Entry) Entry {
	base := offers[0]
	base.Model = id
	base.ToolCall = cloneValue(base.ToolCall)
	base.StructuredOutput = cloneValue(base.StructuredOutput)
	for _, e := range offers[1:] {
		if !equalPtr(base.ToolCall, e.ToolCall) {
			base.ToolCall = nil
		}
		if !equalPtr(base.StructuredOutput, e.StructuredOutput) {
			base.StructuredOutput = nil
		}
		if base.ContextLimit != e.ContextLimit {
			base.ContextLimit = 0
		}
		if base.OutputLimit != e.OutputLimit {
			base.OutputLimit = 0
		}
		base.PriceReferenceOnly = base.PriceReferenceOnly || e.PriceReferenceOnly
		if !equalPtr(base.InputPrice, e.InputPrice) ||
			!equalPtr(base.CacheReadPrice, e.CacheReadPrice) ||
			!equalPtr(base.OutputPrice, e.OutputPrice) {
			base.InputPrice, base.CacheReadPrice, base.OutputPrice = nil, nil, nil
			base.PriceReferenceOnly = true
		} else {
			base.InputPrice, base.CacheReadPrice, base.OutputPrice = e.InputPrice, e.CacheReadPrice, e.OutputPrice
		}
	}
	return base
}

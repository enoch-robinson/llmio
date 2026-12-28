package modelmeta

import (
	"bytes"
	"cmp"
	"encoding/json"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/atopos31/llmio/models"
)

// models.dev 忽略 provider 筛选和条件请求，只能全量下载后按 TTL 缓存。
const modelsDevURL = "https://models.dev/api.json"

// CurrencyUSD 是每百万 token 的计价币种，不能沿用表单默认的 CNY。
const CurrencyUSD = "USD"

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
	switch string(bytes.TrimSpace(raw)) {
	case "", "null", "[]", "{}":
		return false
	default:
		return true
	}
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

func optionalJSON[T any](raw json.RawMessage) T {
	var v T
	if len(raw) != 0 && json.Unmarshal(raw, &v) != nil {
		var zero T
		return zero
	}
	return v
}

func appendEfforts(out []string, raw json.RawMessage) []string {
	for _, level := range optionalJSON[[]string](raw) {
		if models.ValidReasoningEffort(level) && !slices.Contains(out, level) {
			out = append(out, level)
		}
	}
	return out
}

func extractModelsDevReasoning(m modelsDevModel) (*bool, []string, string) {
	efforts := appendEfforts(nil, m.ReasoningEfforts)
	defaultEffort := optionalJSON[string](m.DefaultReasoningEffort)
	var optionEfforts []string
	for _, item := range optionalJSON[[]json.RawMessage](m.ReasoningOptions) {
		var option struct {
			Type          json.RawMessage `json:"type"`
			Values        json.RawMessage `json:"values"`
			Default       json.RawMessage `json:"default"`
			DefaultEffort json.RawMessage `json:"default_effort"`
		}
		if err := json.Unmarshal(item, &option); err != nil {
			continue
		}
		if !strings.EqualFold(strings.TrimSpace(optionalJSON[string](option.Type)), "effort") {
			continue
		}
		if len(efforts) == 0 {
			optionEfforts = appendEfforts(optionEfforts, option.Values)
		}
		if defaultEffort == "" {
			defaultEffort = cmp.Or(optionalJSON[string](option.Default), optionalJSON[string](option.DefaultEffort))
		}
	}
	if len(efforts) == 0 {
		efforts = optionEfforts
	}
	return optionalJSON[*bool](m.Reasoning), efforts, defaultEffort
}

// parseModelsDev 把解出来的 JSON 折成 Catalog。
//
// 上游与模型都**排序后**再建索引。JSON 对象解进 map 之后迭代顺序是随机的，
// 而索引的规则是"先写进去的赢"（putIfAbsent），不排序就会让同一份数据
// 每次启动给出不同的匹配结果。
func parseModelsDev(raw map[string]modelsDevProvider, fetchedAt time.Time) *Catalog {
	entries := make([]Entry, 0, 8192)
	infos := make(map[string]ProviderInfo, len(raw))
	for _, pid := range slices.Sorted(maps.Keys(raw)) {
		p := raw[pid]
		infos[pid] = ProviderInfo{API: p.API, Npm: p.Npm}

		for _, mid := range slices.Sorted(maps.Keys(p.Models)) {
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
				e.PriceReferenceOnly = rawJSONPresent(m.Cost.Tiers) || rawJSONPresent(m.Cost.ContextOver200k)
			}
			entries = append(entries, e)
		}
	}
	return NewCatalog(SourceModelsDev, fetchedAt, entries, infos)
}

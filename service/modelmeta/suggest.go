package modelmeta

import (
	"context"
	"encoding/json"
	"sort"
	"strconv"
	"strings"

	"github.com/atopos31/llmio/models"
)

const (
	ReasonNoProviderMatch    = "no_provider_match"
	ReasonNoModelMatch       = "no_model_match"
	ReasonCatalogUnavailable = "catalog_unavailable"
	ReasonDeprecatedModel    = "deprecated_model"
)

const maxCandidates = 5

type Query struct {
	ProviderType   string
	ProviderConfig string
	ProviderName   string
	ProviderModel  string
}

// Candidate 只能供用户选择，不是可自动填写的值。
type Candidate struct {
	Source       string `json:"source"`
	Provider     string `json:"provider"`
	ProviderName string `json:"provider_name"`
	Model        string `json:"model"`

	ToolCall         *bool `json:"tool_call"`
	StructuredOutput *bool `json:"structured_output"`
	Image            *bool `json:"image"`

	InputPrice     *float64 `json:"input_price"`
	CacheReadPrice *float64 `json:"cache_read_price"`
	OutputPrice    *float64 `json:"output_price"`
	Currency       string   `json:"currency"`

	ContextLimit int `json:"context_limit,omitempty"`
	OutputLimit  int `json:"output_limit,omitempty"`

	// SameProtocol 说明这条候选的协议与当前上游一致。同协议的排前面，
	// 因为转售通常同协议（§4.1.1）。
	SameProtocol bool `json:"same_protocol"`
}

// Suggestion 中能力和价格为 nil 时，前端保留表单原值。
type Suggestion struct {
	Matched bool   `json:"matched"`
	Reason  string `json:"reason,omitempty"`

	Source       string `json:"source,omitempty"`
	Provider     string `json:"provider,omitempty"`
	ProviderName string `json:"provider_name,omitempty"`
	// ProviderMatchRule 是上游对齐命中的步：base_url / host_alias / type_fallback。
	ProviderMatchRule string `json:"provider_match_rule,omitempty"`
	// Model 是源里的模型 id（不是用户填的那个），用来核对归一化是否合理。
	Model string `json:"model,omitempty"`
	// MatchRule 是模型 id 命中的归一化步，取值见 Rule* 常量。
	MatchRule string `json:"match_rule,omitempty"`
	// Status 是源标出的生命周期：空 / deprecated / beta。
	Status string `json:"status,omitempty"`

	ToolCall         *bool `json:"tool_call"`
	StructuredOutput *bool `json:"structured_output"`
	Image            *bool `json:"image"`

	InputPrice     *float64 `json:"input_price"`
	CacheReadPrice *float64 `json:"cache_read_price"`
	OutputPrice    *float64 `json:"output_price"`
	// 只有填写价格时才同步币种。
	Currency string `json:"currency,omitempty"`

	// PriceReferenceOnly 表示价格只作参考：来自弱匹配、复杂计费，或官方目录
	// 失败后的聚合源回退。前端不应把它静默当作可直接填写的确定性价格。
	PriceReferenceOnly bool `json:"price_reference_only,omitempty"`

	ContextLimit int `json:"context_limit,omitempty"`
	OutputLimit  int `json:"output_limit,omitempty"`

	// Candidates 只在 Matched=false 且当前上游没命中、别的上游有同名模型时出现。
	// **带 candidates 时前端不得自动填写**（§4.1.1）。
	Candidates []Candidate `json:"candidates,omitempty"`
}

// Suggest 只读。Enabled 和 Overwrite 决定前端是否应用结果，不影响查询。
func (m *Manager) Suggest(ctx context.Context, q Query, policy models.ModelAutofillPolicy) Suggestion {
	baseURL := baseURLFromConfig(q.ProviderConfig)
	var candidates []Candidate
	var weak *Suggestion
	reason := ReasonNoProviderMatch
	for read := range m.catalogs(policy, hostOf(baseURL)) {
		if read.wait {
			return Suggestion{Reason: ReasonCatalogUnavailable}
		}
		cat := read.cat
		if cat == nil {
			reason = ReasonCatalogUnavailable
			continue
		}
		refs := alignProviders(cat, q.ProviderType, baseURL)
		if len(refs) == 0 {
			continue
		}
		hit := cat.match(refs, q.ProviderModel, policy.AllowDeprecated, false)
		if hit.entry == nil {
			if reason == ReasonNoProviderMatch {
				reason = ReasonNoModelMatch
			}
			candidates = append(candidates, cat.candidatesFor(q, refs, policy)...)
			continue
		}
		suggestion := cat.suggestion(hit, read.fallback)
		if !hit.weak {
			return suggestion
		}
		if weak == nil {
			weak = &suggestion
		}
	}
	if weak != nil {
		return *weak
	}
	return Suggestion{
		Reason:     reason,
		Candidates: orderCandidates(candidates, q.ProviderModel),
	}
}

// Suggest 是进程级管理器的便捷入口，自带策略读取。
func Suggest(ctx context.Context, q Query) Suggestion {
	return Default().Suggest(ctx, q, LoadPolicy(ctx))
}

func (c *Catalog) suggestion(hit providerMatch, fallback bool) Suggestion {
	e := hit.entry
	out := Suggestion{
		Source:            c.Source,
		Provider:          hit.ref.ID,
		ProviderName:      c.providerName(hit.ref.ID),
		ProviderMatchRule: hit.ref.Rule,
		Model:             e.Model,
		Status:            e.Status,
	}
	if hit.blocked {
		out.Reason = ReasonDeprecatedModel
		return out
	}
	out.Matched = true
	out.MatchRule = hit.rule
	out.ToolCall = e.ToolCall
	out.StructuredOutput = e.StructuredOutput
	out.Image = e.Image
	out.InputPrice = e.InputPrice
	out.CacheReadPrice = e.CacheReadPrice
	out.OutputPrice = e.OutputPrice
	out.Currency = e.Currency
	out.PriceReferenceOnly = fallback || hit.weak || e.PriceReferenceOnly
	out.ContextLimit = e.ContextLimit
	out.OutputLimit = e.OutputLimit
	return out
}

// candidatesFor 收集一个源里的跨上游同名候选。
func (c *Catalog) candidatesFor(q Query, refs []providerRef, policy models.ModelAutofillPolicy) []Candidate {
	exclude := make(map[string]bool, len(refs))
	for _, ref := range refs {
		exclude[ref.ID] = true
	}

	idxs := c.crossProviderCandidates(q.ProviderModel, exclude)
	out := make([]Candidate, 0, len(idxs))
	for _, i := range idxs {
		e := c.entries[i]
		if e.blocked(policy.AllowDeprecated) {
			continue
		}
		out = append(out, Candidate{
			Source:           c.Source,
			Provider:         e.Provider,
			ProviderName:     c.providerName(e.Provider),
			Model:            e.Model,
			ToolCall:         e.ToolCall,
			StructuredOutput: e.StructuredOutput,
			Image:            e.Image,
			InputPrice:       e.InputPrice,
			CacheReadPrice:   e.CacheReadPrice,
			OutputPrice:      e.OutputPrice,
			Currency:         e.Currency,
			ContextLimit:     e.ContextLimit,
			OutputLimit:      e.OutputLimit,
			SameProtocol:     c.providerStyle[e.Provider] == q.ProviderType,
		})
	}
	return out
}

// orderCandidates 在原有"同协议优先"契约之上，把完整同名与有输入
// 输出价的候选排前，并优先排除 :free/:batch 这类不同计费后缀的默认推荐。
func orderCandidates(in []Candidate, queryModel string) []Candidate {
	if len(in) == 0 {
		return nil
	}
	out := make([]Candidate, 0, len(in))
	seen := make(map[string]bool, len(in))
	suffix := billingSuffix(queryModel)
	for _, c := range in {
		// 计费后缀不一致（例如查询基础模型却推荐 :free/:batch）直接去掉，
		// 不让它落在完整同名的不同协议候选前面成为默认推荐。
		if queryModel != "" && suffix != billingSuffix(c.Model) {
			continue
		}
		key := candidateDedupKey(c)
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, c)
	}
	sort.SliceStable(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a.SameProtocol != b.SameProtocol {
			return a.SameProtocol
		}
		if queryModel != "" {
			exactA, exactB := strings.EqualFold(a.Model, queryModel), strings.EqualFold(b.Model, queryModel)
			if exactA != exactB {
				return exactA
			}
		}
		return a.InputPrice != nil && a.OutputPrice != nil && (b.InputPrice == nil || b.OutputPrice == nil)
	})
	return out[:min(len(out), maxCandidates)]
}

// candidateDedupKey 只折叠确定重复：同一 provider/model、同样三档报价、
// 币种和能力。不同来源给出的完全一样的一条不该重复占 5 个名额。
func candidateDedupKey(c Candidate) string {
	return c.Provider + "\x00" + c.Model + "\x00" + c.Currency + "\x00" +
		priceKey(c.InputPrice) + "\x00" + priceKey(c.CacheReadPrice) + "\x00" + priceKey(c.OutputPrice) + "\x00" +
		boolKey(c.ToolCall) + "\x00" + boolKey(c.StructuredOutput) + "\x00" + boolKey(c.Image)
}

func priceKey(p *float64) string {
	if p == nil {
		return "n"
	}
	return "v:" + strconv.FormatFloat(*p, 'g', -1, 64)
}

func boolKey(p *bool) string {
	if p == nil {
		return "n"
	}
	if *p {
		return "t"
	}
	return "f"
}

func billingSuffix(model string) string {
	lower := strings.ToLower(model)
	for _, suffix := range knownSuffixes {
		if strings.HasSuffix(lower, suffix) {
			return suffix
		}
	}
	return ""
}

// baseURLFromConfig 从上游配置里取 base_url。
//
// 四种协议的配置结构体字段名都是 base_url（providers/openai.go 等），
// 所以这里只解一个字段，不必按类型分支。
func baseURLFromConfig(config string) string {
	var c struct {
		BaseURL string `json:"base_url"`
	}
	if err := json.Unmarshal([]byte(config), &c); err != nil {
		return ""
	}
	return c.BaseURL
}

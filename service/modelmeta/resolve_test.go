package modelmeta

import (
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/atopos31/llmio/consts"
	"github.com/atopos31/llmio/models"
)

func TestResolveByNameExactMatchAndNoPricesOrPrivateFields(t *testing.T) {
	cat := NewCatalog(SourceModelsDev, testFetchedAt, []Entry{{
		Source: SourceModelsDev, Provider: "acme", ProviderName: "Acme",
		Model: "m1", ContextLimit: 64000, OutputLimit: 8192,
		Reasoning: new(true), PDF: new(false),
		ReasoningEfforts: []string{"high", "low"}, DefaultReasoningEffort: "low",
		InputPrice: new(1.0), OutputPrice: new(2.0), Currency: CurrencyUSD,
	}}, map[string]ProviderInfo{"acme": {API: "https://api.acme.example/v1"}})
	src := &fakeSource{name: SourceModelsDev, cat: cat}
	m := managerAt(testFetchedAt, src)
	m.SetCatalog(cat)

	got := m.ResolveByName(t.Context(), "m1", policyFor(SourceModelsDev))
	if !got.Matched || got.Source != SourceModelsDev {
		t.Fatalf("ResolveByName = %+v，期望命中 models.dev", got)
	}
	check(t, "ContextLimit", got.ContextLimit, 64000)
	check(t, "OutputLimit", got.OutputLimit, 8192)
	checkPtr(t, "Reasoning", got.Reasoning, new(true))
	checkPtr(t, "SupportsPDFInput", got.SupportsPDFInput, new(false))
	if !reflect.DeepEqual(got.ReasoningEfforts, []string{"low", "high"}) || got.DefaultReasoningEffort != "low" {
		t.Errorf("efforts = %v default=%q", got.ReasoningEfforts, got.DefaultReasoningEffort)
	}
	checkNoFetch(t, m, "名称解析已有缓存", src)

	// 名称必须精确：大小写、后缀、相似名称都不匹配。
	for _, name := range []string{"M1", "m1-20260101", "m"} {
		if got := m.ResolveByName(t.Context(), name, policyFor(SourceModelsDev)); got.Matched {
			t.Errorf("名称 %q 不应命中：%+v", name, got)
		}
	}
}

func TestResolveByNameConflictAndUnknownDoNotGuess(t *testing.T) {
	cat := NewCatalog(SourceModelsDev, testFetchedAt, []Entry{
		{Source: SourceModelsDev, Provider: "a", Model: "same", ContextLimit: 1000},
		{Source: SourceModelsDev, Provider: "b", Model: "same", ContextLimit: 2000},
		{Source: SourceModelsDev, Provider: "c", Model: "agree", ContextLimit: 1000},
		{Source: SourceModelsDev, Provider: "d", Model: "agree", ContextLimit: 1000},
	}, nil)
	m := cachedManager(cat)
	policy := policyFor(SourceModelsDev)

	if got := m.ResolveByName(t.Context(), "same", policy); got.Matched || got.Reason != ReasonNameConflict {
		t.Errorf("冲突模型 = %+v，期望 conflict 且不命中", got)
	}
	got := m.ResolveByName(t.Context(), "agree", policy)
	check(t, "Matched", got.Matched, true)
	check(t, "ContextLimit", got.ContextLimit, 1000)
	if got := m.ResolveByName(t.Context(), "missing", policy); got.Matched || got.Reason != ReasonNoModelMatch {
		t.Errorf("未知模型 = %+v，期望 no_model_match", got)
	}
}

func TestResolveByNameOfficialExceptionsAndConservatism(t *testing.T) {
	m := NewManager(&fakeSource{name: SourceModelsDev})
	policy := policyFor(SourceModelsDev)

	cases := []struct {
		name     string
		efforts  []string
		defaultE string
	}{
		{"gpt-6.3-astra", []string{"low", "medium", "high", "xhigh"}, "medium"},
		{"gpt-6.1-terra", []string{"none", "low", "medium", "high", "xhigh", "max"}, "medium"},
		{"gpt-6-luna", []string{"none", "low", "medium", "high", "xhigh", "max"}, "medium"},
		{"claude-opus-5.6", []string{"low", "medium", "high", "xhigh", "max"}, "medium"},
		{"claude-sonnet-4-6", []string{"low", "medium", "high", "max"}, "high"},
	}
	for _, tc := range cases {
		got := m.ResolveByName(t.Context(), tc.name, policy)
		if !got.Matched || got.Source != SourceOfficial {
			t.Fatalf("%q = %+v，期望官方例外命中", tc.name, got)
		}
		if !reflect.DeepEqual(got.ReasoningEfforts, tc.efforts) || got.DefaultReasoningEffort != tc.defaultE {
			t.Errorf("%q efforts=%v default=%q，期望 %v/%q", tc.name, got.ReasoningEfforts, got.DefaultReasoningEffort, tc.efforts, tc.defaultE)
		}
	}
}

func TestResolveOfficialNamePrefersSameVendorCatalogFields(t *testing.T) {
	cat := NewCatalog(SourceModelsDev, testFetchedAt, []Entry{
		{
			Source: SourceModelsDev, Provider: "openai", ProviderName: "OpenAI",
			Model: "gpt-6.3-astra", ContextLimit: 400000, OutputLimit: 128000, PDF: new(true),
			InputPrice: new(9.0), Currency: CurrencyUSD,
		},
		{
			// 不同渠道同名项：不得合并或覆盖官方厂商的字段。
			Source: SourceModelsDev, Provider: "reseller", ProviderName: "别家",
			Model: "gpt-6.3-astra", ContextLimit: 999999, PDF: new(false),
		},
		{
			Source: SourceModelsDev, Provider: "openai", ProviderName: "OpenAI",
			Model: "gpt-6.1-terra", ContextLimit: 777, Reasoning: new(false),
			ReasoningEfforts: []string{"low", "high"},
		},
		{
			Source: SourceModelsDev, Provider: "openai", ProviderName: "OpenAI",
			Model: "openai/gpt-6-luna", ContextLimit: 888, OutputLimit: 99,
		},
	}, nil)
	m := cachedManager(cat)
	policy := policyFor(SourceModelsDev)

	got := m.ResolveByName(t.Context(), "gpt-6.3-astra", policy)
	if !got.Matched || got.Source != SourceModelsDev || got.ContextLimit != 400000 || got.OutputLimit != 128000 {
		t.Fatalf("官方模型目录安全字段未取到同厂商值: %+v", got)
	}
	checkPtr(t, "SupportsPDFInput", got.SupportsPDFInput, new(true))
	if !slices.Equal(got.ReasoningEfforts, []string{"low", "medium", "high", "xhigh"}) || got.DefaultReasoningEffort != "medium" {
		t.Errorf("官方推理等级未补充或扩大了 Chat 未确认项: %v default=%q", got.ReasoningEfforts, got.DefaultReasoningEffort)
	}

	// 目录明确 reasoning=false / 受限等级时保持目录声明，不扩大。
	got = m.ResolveByName(t.Context(), "gpt-6.1-terra", policy)
	check(t, "Matched", got.Matched, true)
	check(t, "ContextLimit", got.ContextLimit, 777)
	checkPtr(t, "Reasoning", got.Reasoning, new(false))
	check(t, "len(got.ReasoningEfforts)", len(got.ReasoningEfforts), 0)
	check(t, "DefaultReasoningEffort", got.DefaultReasoningEffort, "")

	// openai/ 前缀只与指定厂商精确匹配。
	got = m.ResolveByName(t.Context(), "gpt-6-luna", policy)
	check(t, "Matched", got.Matched, true)
	check(t, "ContextLimit", got.ContextLimit, 888)
	check(t, "OutputLimit", got.OutputLimit, 99)
	if !slices.Equal(got.ReasoningEfforts, []string{"none", "low", "medium", "high", "xhigh", "max"}) {
		t.Errorf("luna 推理等级 = %v", got.ReasoningEfforts)
	}
}

func TestResolveOfficialNameIgnoresOtherVendorsWhenOfficialMissing(t *testing.T) {
	cat := NewCatalog(SourceModelsDev, testFetchedAt, []Entry{{
		Source: SourceModelsDev, Provider: "reseller", ProviderName: "别家",
		Model: "gpt-6.3-astra", ContextLimit: 999999, OutputLimit: 999, PDF: new(true),
	}}, nil)
	m := cachedManager(cat)
	got := m.ResolveByName(t.Context(), "gpt-6.3-astra", policyFor(SourceModelsDev))
	if !got.Matched || got.Source != SourceOfficial {
		t.Fatalf("缺官方厂商目录时仍应保留官方推理信息: %+v", got)
	}
	check(t, "ContextLimit", got.ContextLimit, 0)
	check(t, "OutputLimit", got.OutputLimit, 0)
	checkPtr(t, "SupportsPDFInput", got.SupportsPDFInput, nil)
	if !slices.Equal(got.ReasoningEfforts, []string{"low", "medium", "high", "xhigh"}) || got.DefaultReasoningEffort != "medium" {
		t.Errorf("官方推理信息缺失: %v default=%q", got.ReasoningEfforts, got.DefaultReasoningEffort)
	}
}

func TestResolveOfficialNameRespectsCatalogRestrictedEfforts(t *testing.T) {
	cat := NewCatalog(SourceModelsDev, testFetchedAt, []Entry{
		{
			Source: SourceModelsDev, Provider: "openai", ProviderName: "OpenAI",
			Model: "gpt-6.3-astra", ContextLimit: 500, ReasoningEfforts: []string{"low", "max"},
		},
		{
			Source: SourceModelsDev, Provider: "openai", ProviderName: "OpenAI",
			Model: "gpt-6.1-terra", ContextLimit: 600, ReasoningEfforts: []string{"low", "medium"},
		},
	}, nil)
	m := cachedManager(cat)
	policy := policyFor(SourceModelsDev)

	got := m.ResolveByName(t.Context(), "gpt-6.3-astra", policy)
	if !got.Matched || got.ContextLimit != 500 {
		t.Fatalf("受限目录字段未取到: %+v", got)
	}
	if !slices.Equal(got.ReasoningEfforts, []string{"low"}) {
		t.Errorf("受限等级被替换或扩大: %v", got.ReasoningEfforts)
	}
	check(t, "DefaultReasoningEffort", got.DefaultReasoningEffort, "")

	got = m.ResolveByName(t.Context(), "gpt-6.1-terra", policy)
	if !slices.Equal(got.ReasoningEfforts, []string{"low", "medium"}) {
		t.Errorf("受限等级被替换或扩大: %v", got.ReasoningEfforts)
	}
	check(t, "DefaultReasoningEffort", got.DefaultReasoningEffort, "medium")
}

func TestLookupDiscoveryOfficialReasoningIntersectsCatalogLevels(t *testing.T) {
	cat := NewCatalog(SourceModelsDev, testFetchedAt, []Entry{{
		Source: SourceModelsDev, Provider: "openai", ProviderName: "OpenAI",
		Model: "gpt-6.3-astra", ReasoningEfforts: []string{"low", "max"},
	}}, map[string]ProviderInfo{"openai": {API: "https://api.openai.com/v1"}})
	m := cachedManager(cat)
	policy := policyFor(SourceModelsDev)
	query := func(providerType string) Query {
		return Query{
			ProviderType: providerType, ProviderModel: "gpt-6.3-astra",
			ProviderConfig: `{"base_url":"https://api.openai.com/v1"}`,
		}
	}

	// Chat 的已核实范围不含 max：目录里的 [low,max] 取交集为 [low]。
	got, ok := m.LookupDiscovery(query(consts.StyleOpenAI), policy)
	if !ok || !reflect.DeepEqual(got.ReasoningEfforts, []string{"low"}) {
		t.Fatalf("Astra Chat 交集 = %+v ok=%v，期望只剩 [low]", got.ReasoningEfforts, ok)
	}
	check(t, "DefaultReasoningEffort", got.DefaultReasoningEffort, "")

	// 同一目录等级在 Responses 下与官方范围兼容，保留 max。
	got, ok = m.LookupDiscovery(query(consts.StyleOpenAIRes), policy)
	if !ok || !reflect.DeepEqual(got.ReasoningEfforts, []string{"low", "max"}) {
		t.Fatalf("Astra Responses 交集 = %+v ok=%v，期望 [low max]", got.ReasoningEfforts, ok)
	}
}

func TestLookupDiscoveryOfficialReasoningDoesNotFillDisjointLowerSource(t *testing.T) {
	md := NewCatalog(SourceModelsDev, testFetchedAt, []Entry{{
		Source: SourceModelsDev, Provider: "openai", ProviderName: "OpenAI",
		Model: "gpt-6.3-astra", ReasoningEfforts: []string{"max"},
	}}, map[string]ProviderInfo{"openai": {API: "https://api.openai.com/v1"}})
	llm := NewCatalog(SourceLiteLLM, testFetchedAt, []Entry{{
		Source: SourceLiteLLM, Provider: "openai", ProviderName: "OpenAI",
		Model: "gpt-6.3-astra", ReasoningEfforts: []string{"low"},
	}}, map[string]ProviderInfo{"openai": {API: "https://api.openai.com/v1"}})
	m := cachedManager(md, llm)

	got, ok := m.LookupDiscovery(Query{
		ProviderType: consts.StyleOpenAI, ProviderModel: "gpt-6.3-astra",
		ProviderConfig: `{"base_url":"https://api.openai.com/v1"}`,
	}, policyFor(SourceModelsDev, SourceLiteLLM))
	if !ok {
		t.Fatal("主来源应命中")
	}
	if len(got.ReasoningEfforts) != 0 {
		t.Fatalf("交集为空后低优先源不应再补等级：%+v", got.ReasoningEfforts)
	}
}

func TestResolveConstraintsSurviveConflictingCatalogs(t *testing.T) {
	m := NewManager(&fakeSource{name: SourceModelsDev}, &fakeSource{name: SourceLiteLLM})
	for i, source := range []string{SourceModelsDev, SourceLiteLLM} {
		m.SetCatalog(NewCatalog(source, time.Now(), []Entry{
			{Provider: "openai", Model: "gpt-6.3-astra", ContextLimit: 100 + i, ReasoningEfforts: []string{"low", "medium"}[:i+1]},
			{Provider: "other", Model: "ordinary", Reasoning: new(false), ReasoningEfforts: []string{"low"}, DefaultReasoningEffort: "low"},
		}, nil))
	}
	policy := policyFor(SourceModelsDev, SourceLiteLLM)
	got := m.ResolveByName(t.Context(), "gpt-6.3-astra", policy)
	if !slices.Equal(got.ReasoningEfforts, []string{"low"}) || got.DefaultReasoningEffort != "" || got.ContextLimit != 0 {
		t.Errorf("conflicting entries: %+v", got)
	}
	got = m.ResolveByName(t.Context(), "ordinary", policy)
	checkPtr(t, "Reasoning", got.Reasoning, new(false))
	check(t, "len(got.ReasoningEfforts)", len(got.ReasoningEfforts), 0)
	check(t, "DefaultReasoningEffort", got.DefaultReasoningEffort, "")
}

func TestResolveByNameDisabledAndCatalogPreparing(t *testing.T) {
	m := NewManager(&fakeSource{name: SourceModelsDev})
	if got := m.ResolveByName(t.Context(), "m1", models.ModelAutofillPolicy{Enabled: false}); got.Matched || got.Reason != ReasonDisabled {
		t.Errorf("禁用策略 = %+v，期望 disabled", got)
	}
	got := m.ResolveByName(t.Context(), "m1", policyFor(SourceModelsDev))
	check(t, "Matched", got.Matched, false)
	check(t, "Reason", got.Reason, ReasonCatalogUnavailable)
}

func TestLookupDiscoveryFillsVerifiedOfficialReasoningByProtocol(t *testing.T) {
	entries := []Entry{
		{Source: SourceModelsDev, Provider: "openai", ProviderName: "OpenAI", Model: "gpt-6.3-astra"},
		{Source: SourceModelsDev, Provider: "openai", ProviderName: "OpenAI", Model: "gpt-6.1-terra"},
		{Source: SourceModelsDev, Provider: "openai", ProviderName: "OpenAI", Model: "gpt-6-luna"},
		{Source: SourceModelsDev, Provider: "anthropic", ProviderName: "Anthropic", Model: "claude-opus-5-6"},
		{Source: SourceModelsDev, Provider: "anthropic", ProviderName: "Anthropic", Model: "claude-opus-4-6"},
	}
	cat := NewCatalog(SourceModelsDev, testFetchedAt, entries, map[string]ProviderInfo{
		"openai":    {API: "https://api.openai.com/v1"},
		"anthropic": {API: "https://api.anthropic.com"},
	})
	m := cachedManager(cat)
	policy := policyFor(SourceModelsDev)

	lookup := func(providerType, baseURL, model string) (Entry, bool) {
		return m.LookupDiscovery(Query{
			ProviderType: providerType, ProviderConfig: `{"base_url":"` + baseURL + `"}`, ProviderModel: model,
		}, policy)
	}

	got, ok := lookup(consts.StyleOpenAI, "https://api.openai.com/v1", "gpt-6.3-astra")
	if !ok || !reflect.DeepEqual(got.ReasoningEfforts, []string{"low", "medium", "high", "xhigh"}) || got.DefaultReasoningEffort != "medium" {
		t.Errorf("astra chat = %+v ok=%v", got, ok)
	}
	got, ok = lookup(consts.StyleOpenAIRes, "https://api.openai.com/v1", "gpt-6.3-astra")
	if !ok || !reflect.DeepEqual(got.ReasoningEfforts, []string{"low", "medium", "high", "xhigh", "max"}) {
		t.Errorf("astra responses = %+v ok=%v", got, ok)
	}
	// 决策协议未确认：不补档位。
	got, ok = lookup(consts.StyleOpenAIDecisions, "https://api.openai.com/v1", "gpt-6.3-astra")
	if ok && (got.Reasoning != nil || len(got.ReasoningEfforts) != 0) {
		t.Errorf("astra decisions 不应补未确认档位：%+v", got)
	}
	got, ok = lookup(consts.StyleOpenAIRes, "https://api.openai.com/v1", "gpt-6.1-terra")
	if !ok || !reflect.DeepEqual(got.ReasoningEfforts, []string{"none", "low", "medium", "high", "xhigh", "max"}) {
		t.Errorf("terra responses = %+v ok=%v", got, ok)
	}
	// Terra/Luna 的 Chat 档位未经证实：不补。
	got, ok = lookup(consts.StyleOpenAI, "https://api.openai.com/v1", "gpt-6.1-terra")
	if !ok || got.Reasoning != nil || len(got.ReasoningEfforts) != 0 {
		t.Errorf("terra chat 不应补未确认档位：%+v", got)
	}
	got, ok = lookup(consts.StyleOpenAIDecisions, "https://api.openai.com/v1", "gpt-6-luna")
	if !ok || got.Reasoning != nil || len(got.ReasoningEfforts) != 0 {
		t.Errorf("luna decisions 不应补未确认档位：%+v", got)
	}
	got, ok = lookup(consts.StyleAnthropic, "https://api.anthropic.com", "claude-opus-5-6")
	if !ok || !reflect.DeepEqual(got.ReasoningEfforts, []string{"low", "medium", "high", "xhigh", "max"}) || got.DefaultReasoningEffort != "medium" {
		t.Errorf("opus 5.6 messages = %+v ok=%v", got, ok)
	}
	got, ok = lookup(consts.StyleAnthropic, "https://api.anthropic.com", "claude-opus-4-6")
	if !ok || !reflect.DeepEqual(got.ReasoningEfforts, []string{"low", "medium", "high", "max"}) || got.DefaultReasoningEffort != "high" {
		t.Errorf("opus 4.6 messages = %+v ok=%v", got, ok)
	}
	// 转换协议不照搬原生 Messages 等级。
	got, ok = lookup(consts.StyleOpenAI, "https://api.anthropic.com", "claude-opus-5-6")
	if !ok || len(got.ReasoningEfforts) != 0 || got.Reasoning != nil {
		t.Errorf("Claude 转 Chat 不应带原生推理等级：%+v", got)
	}
}

func TestLookupDiscoveryOfficialRespectsCatalogRestrictions(t *testing.T) {
	cat := NewCatalog(SourceModelsDev, testFetchedAt, []Entry{
		{Source: SourceModelsDev, Provider: "openai", ProviderName: "OpenAI", Model: "gpt-6.3-astra", Reasoning: new(false)},
		{Source: SourceModelsDev, Provider: "openai", ProviderName: "OpenAI", Model: "gpt-6.1-terra", ReasoningEfforts: []string{"low", "medium"}},
	}, map[string]ProviderInfo{"openai": {API: "https://api.openai.com/v1"}})
	m := cachedManager(cat)
	q := Query{
		ProviderType:   consts.StyleOpenAIRes,
		ProviderConfig: `{"base_url":"https://api.openai.com/v1"}`,
	}
	policy := policyFor(SourceModelsDev)

	q.ProviderModel = "gpt-6.3-astra"
	got, ok := m.LookupDiscovery(q, policy)
	if !ok || got.Reasoning == nil || *got.Reasoning || len(got.ReasoningEfforts) != 0 || got.DefaultReasoningEffort != "" {
		t.Errorf("目录明确 reasoning=false 被扩大声明：%+v ok=%v", got, ok)
	}

	q.ProviderModel = "gpt-6.1-terra"
	got, ok = m.LookupDiscovery(q, policy)
	if !ok || !reflect.DeepEqual(got.ReasoningEfforts, []string{"low", "medium"}) {
		t.Errorf("目录受限等级被替换或扩大：%+v ok=%v", got, ok)
	}
	check(t, "DefaultReasoningEffort", got.DefaultReasoningEffort, "")
	for _, style := range []string{consts.StyleOpenAI, consts.StyleOpenAIDecisions} {
		q.ProviderType = style
		got, ok = m.LookupDiscovery(q, policy)
		if !ok || len(got.ReasoningEfforts) != 0 || got.DefaultReasoningEffort != "" {
			t.Errorf("%s 不应继承未核实的通用目录等级：%v", style, got.ReasoningEfforts)
		}
	}
}

func TestResolveByNameFromOtherSourceOnlyAfterUnavailable(t *testing.T) {
	cat := NewCatalog(SourceLiteLLM, testFetchedAt, []Entry{{
		Source: SourceLiteLLM, Provider: "openai", Model: "m1", ContextLimit: 128000,
	}}, nil)
	m := NewManager(
		&fakeSource{name: SourceModelsDev},
		&fakeSource{name: SourceLiteLLM, cat: cat},
	)
	m.now = func() time.Time { return testFetchedAt }
	m.SetCatalog(cat)
	got := m.ResolveByName(t.Context(), "m1", models.ModelAutofillPolicy{
		Enabled: true, Sources: []string{SourceModelsDev, SourceLiteLLM},
	})
	if !got.Matched || !got.Preparing || got.Source != SourceLiteLLM || got.ContextLimit != 128000 {
		t.Fatalf("ResolveByName = %+v，期望已有缓存的 litellm 命中", got)
	}
}

func TestResolveByNamePendingAndDeprecated(t *testing.T) {
	catalog := NewCatalog(SourceModelsDev, testFetchedAt, []Entry{
		{Provider: "openai", Model: "gpt-6.3-astra", Status: "deprecated"},
		{Provider: "other", Model: "retired", Status: "deprecated"},
		{Provider: "a", Model: "conflict", ContextLimit: 1},
		{Provider: "b", Model: "conflict", ContextLimit: 2},
	}, nil)
	pending := &fakeSource{name: SourceLiteLLM, unblock: make(chan struct{})}
	defer close(pending.unblock)
	m := managerAt(testFetchedAt, &fakeSource{name: SourceModelsDev}, pending)
	m.SetCatalog(catalog)
	policy := policyFor(SourceModelsDev, SourceLiteLLM)
	for _, tc := range []struct {
		name      string
		reason    string
		preparing bool
	}{
		{"retired", ReasonDeprecatedModel, true},
		{"gpt-6.3-astra", ReasonDeprecatedModel, true},
		{"conflict", ReasonNameConflict, true},
		{"unknown", ReasonCatalogUnavailable, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := m.ResolveByName(t.Context(), tc.name, policy)
			check(t, "Matched", got.Matched, false)
			check(t, "Reason", got.Reason, tc.reason)
			check(t, "Preparing", got.Preparing, tc.preparing)
		})
	}
	policy.AllowDeprecated = true
	got := m.ResolveByName(t.Context(), "gpt-6.3-astra", policy)
	check(t, "允许废弃", got.Matched, true)
	check(t, "来源", got.Source, SourceModelsDev)
	check(t, "仍在加载", got.Preparing, true)
}

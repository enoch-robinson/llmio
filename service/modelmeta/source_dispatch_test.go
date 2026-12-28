package modelmeta

import (
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/atopos31/llmio/consts"
	"github.com/atopos31/llmio/models"
)

func TestNewManagerDefaultSources(t *testing.T) {
	m := NewManager()
	for _, name := range []string{SourceVercel, SourceHuggingFace, SourceModelsDev, SourceLiteLLM} {
		if _, ok := m.sources[name]; !ok {
			t.Errorf("默认 Manager 缺少来源 %q", name)
		}
	}
	check(t, "len(m.sources)", len(m.sources), 4)
}

func TestNormalizePolicyRecognizesNewSourcesWithoutInjectingOldList(t *testing.T) {
	old := normalizePolicy(models.ModelAutofillPolicy{Sources: []string{"models.dev", "litellm"}})
	checkStrings(t, "已有来源", old.Sources, []string{"models.dev", "litellm"})
	explicit := normalizePolicy(models.ModelAutofillPolicy{
		Sources: []string{"openrouter", "huggingface", "vercel", "huggingface", "litellm"},
	})
	want := []string{"huggingface", "vercel", "litellm"}
	checkStrings(t, "指定来源", explicit.Sources, want)
}

func TestSuggestColdStartOfficialPreparingDoesNotFallback(t *testing.T) {
	vBlock := &fakeSource{name: SourceVercel, cat: NewCatalog(SourceVercel, testFetchedAt, nil, nil), unblock: make(chan struct{})}
	mdCat := modelsDevCatalog(t)
	md := &fakeSource{name: SourceModelsDev, cat: mdCat}
	m := managerAt(testFetchedAt.Add(time.Hour), vBlock, md)
	m.SetCatalog(mdCat)

	got := m.Suggest(t.Context(), testQuery(consts.StyleOpenAI, "https://ai-gateway.vercel.sh/v1", "gpt-5.4"), DefaultPolicy())
	close(vBlock.unblock)

	if got.Matched {
		t.Fatal("官方目录准备中不该静默使用后备")
	}
	check(t, "Reason", got.Reason, ReasonCatalogUnavailable)
	checkNoFetch(t, m, "冷启动", md)
}

func TestSuggestOfficialFailureFallsBackMarkedReference(t *testing.T) {
	entries := []Entry{{
		Source: SourceModelsDev, Provider: "fallback", ProviderName: "Fallback",
		Model: "gpt-5.4", Currency: CurrencyUSD,
		InputPrice: new(1.0), OutputPrice: new(2.0),
	}}
	mdCat := NewCatalog(SourceModelsDev, testFetchedAt, entries, map[string]ProviderInfo{
		"fallback": {API: "https://ai-gateway.vercel.sh/v1"},
	})
	vercel := &fakeSource{name: SourceVercel, err: errors.New("down")}
	md := &fakeSource{name: SourceModelsDev, cat: mdCat}
	m := managerAt(testFetchedAt.Add(time.Hour), vercel, md)
	m.SetCatalog(mdCat)
	if _, err := m.Refresh(t.Context(), SourceVercel); err == nil {
		t.Fatal("先制造一次真实抓取失败")
	}

	vercel.err = nil
	vercel.unblock = make(chan struct{})
	release := sync.OnceFunc(func() { close(vercel.unblock) })
	defer release()
	vercel.cat = NewCatalog(SourceVercel, testFetchedAt, []Entry{
		{Provider: SourceVercel, Model: "gpt-5.4"},
	}, map[string]ProviderInfo{SourceVercel: {API: vercelAPIBaseURL}})
	q := testQuery(consts.StyleOpenAI, "https://ai-gateway.vercel.sh/v1", "gpt-5.4")
	policy := policyFor(SourceVercel, SourceModelsDev)
	got := m.Suggest(t.Context(), q, policy)
	if !got.Matched {
		t.Fatalf("真实失败后应可回退，得到 reason=%q", got.Reason)
	}
	check(t, "Source", got.Source, SourceModelsDev)
	check(t, "PriceReferenceOnly", got.PriceReferenceOnly, true)
	waitUntil(t, "官方源重试", func() bool { return vercel.fetchCount() == 2 })
	release()
	waitUntil(t, "官方源恢复", func() bool { return m.sourceError(SourceVercel) == nil })
	got = m.Suggest(t.Context(), q, policy)
	check(t, "恢复后命中", got.Matched, true)
	check(t, "恢复后来源", got.Source, SourceVercel)
	check(t, "恢复后参考价", got.PriceReferenceOnly, false)

}

func TestSuggestOrdinaryChannelNeverRequestsOfficialCatalogs(t *testing.T) {
	vercel := &fakeSource{name: SourceVercel, err: errors.New("should not fetch")}
	hf := &fakeSource{name: SourceHuggingFace, err: errors.New("should not fetch")}
	mdCat := modelsDevCatalog(t)
	md := &fakeSource{name: SourceModelsDev, cat: mdCat}
	m := managerAt(testFetchedAt.Add(time.Hour), vercel, hf, md)
	m.SetCatalog(mdCat)

	got := m.Suggest(t.Context(), sonnetQuery(), DefaultPolicy())
	if !got.Matched || got.Source != SourceModelsDev {
		t.Fatalf("普通渠道应由旧源命中，得到 matched=%v source=%q reason=%q", got.Matched, got.Source, got.Reason)
	}
	checkNoFetch(t, m, "普通渠道", vercel, hf)

	// 只在官方主机精确匹配时才会查询；近似恶意域名也必须保持零请求。
	_ = m.Suggest(t.Context(), testQuery(consts.StyleOpenAI, "https://ai-gateway.vercel.sh.evil.example/v1", "x"), DefaultPolicy())
	_ = m.Suggest(t.Context(), testQuery(consts.StyleOpenAI, "https://router.huggingface.co.evil.example/v1", "x"), DefaultPolicy())
	checkNoFetch(t, m, "近似域名", vercel, hf)
}

func TestSuggestVercelHostMatchesWithoutRequestingOthers(t *testing.T) {
	entries := []Entry{{
		Source: SourceVercel, Provider: SourceVercel, ProviderName: "Vercel AI Gateway",
		Model: "acme/chat", Currency: CurrencyUSD,
		InputPrice: new(0.0), OutputPrice: new(0.0),
	}}
	vc := NewCatalog(SourceVercel, testFetchedAt, entries, map[string]ProviderInfo{
		SourceVercel: {API: vercelAPIBaseURL},
	})
	hf := &fakeSource{name: SourceHuggingFace, err: errors.New("should not fetch")}
	md := &fakeSource{name: SourceModelsDev, err: errors.New("should not fetch")}
	m := managerAt(testFetchedAt.Add(time.Hour), &fakeSource{name: SourceVercel, cat: vc}, hf, md)
	m.SetCatalog(vc)

	got := m.Suggest(t.Context(), testQuery(consts.StyleOpenAI, "https://ai-gateway.vercel.sh/v1", "acme/chat"), DefaultPolicy())
	if !got.Matched || got.Source != SourceVercel || got.Provider != SourceVercel {
		t.Fatalf("Vercel 渠道命中错误：%+v", got)
	}
	check(t, "MatchRule", got.MatchRule, RuleExact)
	check(t, "PriceReferenceOnly", got.PriceReferenceOnly, false)
	checkPtr(t, "InputPrice", got.InputPrice, new(0.0))
	checkPtr(t, "OutputPrice", got.OutputPrice, new(0.0))
	checkNoFetch(t, m, "Vercel 命中", hf, md)
}

func TestSuggestHuggingFaceHostFullIDAndReferenceOnlyPassThrough(t *testing.T) {
	entries := []Entry{
		{
			Source: SourceHuggingFace, Provider: SourceHuggingFace, ProviderName: "Hugging Face",
			Model: "org/model", Currency: CurrencyUSD, PriceReferenceOnly: true,
			InputPrice: nil,
		},
		{
			Source: SourceHuggingFace, Provider: SourceHuggingFace, ProviderName: "Hugging Face",
			Model: "org/model:provider", Currency: CurrencyUSD,
			InputPrice: new(1.0), OutputPrice: new(2.0),
		},
	}
	hfCat := NewCatalog(SourceHuggingFace, testFetchedAt, entries, map[string]ProviderInfo{
		SourceHuggingFace: {API: "https://router.huggingface.co/v1"},
	})
	vercel := &fakeSource{name: SourceVercel, err: errors.New("should not fetch")}
	md := &fakeSource{name: SourceModelsDev, err: errors.New("should not fetch")}
	m := managerAt(testFetchedAt.Add(time.Hour), vercel, &fakeSource{name: SourceHuggingFace, cat: hfCat}, md)
	m.SetCatalog(hfCat)

	q := testQuery(consts.StyleOpenAI, "https://router.huggingface.co/v1", "org/model")
	got := m.Suggest(t.Context(), q, DefaultPolicy())
	if !got.Matched || got.Source != SourceHuggingFace || got.Provider != SourceHuggingFace {
		t.Fatalf("HF 渠道命中错误：%+v", got)
	}
	check(t, "PriceReferenceOnly", got.PriceReferenceOnly, true)
	checkPtr(t, "InputPrice", got.InputPrice, nil)
	checkNoFetch(t, m, "HF 命中", vercel)

	// 禁止丢尾名：只填尾名或另一种 provider 后缀都不该命中。
	for _, model := range []string{"model", "model:provider", "org/model:other"} {
		q.ProviderModel = model
		bad := m.Suggest(t.Context(), q, DefaultPolicy())
		check(t, model+" Matched", bad.Matched, false)
	}

	q.ProviderModel = "org/model:provider"
	exactOffer := m.Suggest(t.Context(), q, DefaultPolicy())
	check(t, "exactOffer.Matched", exactOffer.Matched, true)
	check(t, "exactOffer.MatchRule", exactOffer.MatchRule, RuleExact)
}

func TestSuggestWeakMatchContinuesToStrongAndKeepsWeakReference(t *testing.T) {
	mdEntries := []Entry{{
		Source: SourceModelsDev, Provider: "openai", ProviderName: "OpenAI",
		Model: "gpt-5.4", Currency: CurrencyUSD,
		InputPrice: new(2.5), OutputPrice: new(15.0),
	}}
	mdCat := NewCatalog(SourceModelsDev, testFetchedAt, mdEntries, nil)

	makeManager := func(llmEntries []Entry) *Manager {
		llmCat := NewCatalog(SourceLiteLLM, testFetchedAt, llmEntries, nil)
		return cachedManager(mdCat, llmCat)
	}
	q := testQuery(consts.StyleOpenAI, "https://api.openai.com", "gpt-5.4:free")

	// models.dev 只有去后缀的弱匹配；LiteLLM 有 :free 的精确条目，应胜出。
	m := makeManager([]Entry{{
		Source: SourceLiteLLM, Provider: "openai", ProviderName: "openai",
		Model: "gpt-5.4:free", Currency: CurrencyUSD,
		InputPrice: new(0.0), OutputPrice: new(0.0),
	}})
	got := m.Suggest(t.Context(), q, policyFor(SourceModelsDev, SourceLiteLLM))
	check(t, "Source", got.Source, SourceLiteLLM)
	check(t, "MatchRule", got.MatchRule, RuleExact)
	check(t, "PriceReferenceOnly", got.PriceReferenceOnly, false)

	// 都没有精确条目时，保留弱匹配作参考，但不能静默带出基础价。
	m = makeManager([]Entry{{
		Source: SourceLiteLLM, Provider: "openai", ProviderName: "openai",
		Model: "gpt-5.4", Currency: CurrencyUSD,
		InputPrice: new(2.5), OutputPrice: new(15.0),
	}})
	got = m.Suggest(t.Context(), q, policyFor(SourceModelsDev, SourceLiteLLM))
	if !got.Matched {
		t.Fatalf("弱匹配也应保留结果，得到 reason=%q", got.Reason)
	}
	check(t, "MatchRule", got.MatchRule, RuleSuffixStrip)
	check(t, "PriceReferenceOnly", got.PriceReferenceOnly, true)
}

func TestSuggestTypeFallbackIsReferenceOnly(t *testing.T) {
	m := fullTestManager(t)
	got := m.Suggest(t.Context(), Query{
		ProviderType:   consts.StyleOpenAI,
		ProviderConfig: `{}`,
		ProviderModel:  "gpt-5.4",
	}, policyFor(SourceModelsDev))
	if !got.Matched {
		t.Fatalf("期望命中，得到 reason=%q", got.Reason)
	}
	check(t, "ProviderMatchRule", got.ProviderMatchRule, ProviderRuleTypeFallback)
	check(t, "PriceReferenceOnly", got.PriceReferenceOnly, true)
}

func TestSuggestOpenRouterUsesAggregatorCatalog(t *testing.T) {
	m := fullTestManager(t)
	q := testQuery(consts.StyleOpenAI, "https://openrouter.ai/api/v1", "anthropic/claude-opus-4.5")
	got := m.Suggest(t.Context(), q, policyFor())
	if !got.Matched {
		t.Fatalf("OpenRouter 应经 models.dev 命中，得到 reason=%q", got.Reason)
	}
	check(t, "Source", got.Source, SourceModelsDev)
	check(t, "Provider", got.Provider, "openrouter")
	check(t, "MatchRule", got.MatchRule, RuleExact)
	check(t, "PriceReferenceOnly", got.PriceReferenceOnly, false)
	checkPtr(t, "InputPrice", got.InputPrice, new(5.0))

	for _, suffix := range []string{":free", ":batch"} {
		q.ProviderModel = "anthropic/claude-opus-4.5" + suffix
		got = m.Suggest(t.Context(), q, policyFor())
		if !got.Matched {
			t.Fatalf("%s 弱匹配应保留参考，得到 reason=%q", suffix, got.Reason)
		}
		check(t, suffix+" MatchRule", got.MatchRule, RuleSuffixStrip)
		check(t, suffix+" PriceReferenceOnly", got.PriceReferenceOnly, true)
	}
}

func TestOpenRouterVendorModelAliasAndAmbiguousTailProtection(t *testing.T) {
	payload := `{
		"openrouter/alpha/shared": {"mode": "chat", "litellm_provider": "openrouter", "input_cost_per_token": 1e-06},
		"openrouter/beta/shared": {"mode": "chat", "litellm_provider": "openrouter", "input_cost_per_token": 2e-06},
		"openrouter/gamma/unique": {"mode": "chat", "litellm_provider": "openrouter", "input_cost_per_token": 3e-06}
	}`
	llm := parseLiteLLMPayload(t, payload)

	idx, rule, ok := llm.lookupInProvider("openrouter", "alpha/shared")
	if !ok {
		t.Fatal("vendor/model 完整匹配应命中")
	}
	if rule != RuleIDPrefix {
		t.Errorf("rule = %q，期望 %q（去掉 openrouter/ 前缀）", rule, RuleIDPrefix)
	}
	if got := llm.entries[idx].Model; got != "openrouter/alpha/shared" {
		t.Errorf("命中模型 = %q", got)
	}
	if _, rule, ok := llm.lookupInProvider("openrouter", "shared"); ok {
		t.Errorf("歧义尾名 shared 不该命中（rule=%q）", rule)
	}
	if idx, _, ok := llm.lookupInProvider("openrouter", "unique"); !ok || llm.entries[idx].Model != "openrouter/gamma/unique" {
		t.Error("无歧义尾名仍可按别名命中")
	}
	if idx, rule, ok := llm.lookupInProvider("openrouter", "openrouter/beta/shared"); !ok || rule != RuleExact || idx != 1 {
		t.Errorf("完整源内 ID 应精确命中：idx=%d rule=%q ok=%v", idx, rule, ok)
	}

	// 通过 Suggestion 走一遍：去掉 openrouter/ 前缀后仍保留完整的
	// vendor/model，属于强匹配；只有共享尾名才是弱匹配/歧义。
	entries := []Entry{{
		Source: SourceLiteLLM, Provider: "openrouter", ProviderName: "openrouter",
		Model: "openrouter/alpha/shared", Currency: CurrencyUSD, InputPrice: new(1.0),
	}}
	cat := NewCatalog(SourceLiteLLM, testFetchedAt, entries, nil)
	m := cachedManager(cat)
	for _, tc := range []struct {
		model     string
		reference bool
	}{
		{"alpha/shared", false},
		{"alpha/shared:free", true},
	} {
		t.Run(tc.model, func(t *testing.T) {
			q := testQuery(consts.StyleOpenAI, "https://openrouter.ai/api/v1", tc.model)
			got := m.Suggest(t.Context(), q, policyFor(SourceLiteLLM))
			if !got.Matched || got.MatchRule != RuleIDPrefix {
				t.Fatalf("别名匹配错误：%+v", got)
			}
			check(t, "PriceReferenceOnly", got.PriceReferenceOnly, tc.reference)
		})
	}

	// 同一上游里两个命名空间的尾名相同：拒绝静默选一个。
	mdEntries := []Entry{
		{Source: SourceModelsDev, Provider: "openrouter", ProviderName: "OpenRouter", Model: "alpha/shared"},
		{Source: SourceModelsDev, Provider: "openrouter", ProviderName: "OpenRouter", Model: "beta/shared"},
	}
	md := NewCatalog(SourceModelsDev, testFetchedAt, mdEntries, nil)
	if _, rule, ok := md.lookupInProvider("openrouter", "shared"); ok {
		t.Errorf("models.dev 歧义尾名不该命中（rule=%q）", rule)
	}
	if _, rule, ok := md.lookupInProvider("openrouter", "alpha/shared"); !ok || rule != RuleExact {
		t.Errorf("完整 vendor/model 应精确命中：rule=%q ok=%v", rule, ok)
	}
}

func TestOrderCandidatesPrefersFullNamePricedSameProtocolAndDedupes(t *testing.T) {
	zero := 0.0
	one := 1.0
	tr := true
	in := []Candidate{
		{Provider: "p1", Model: "org/m:free", SameProtocol: true, InputPrice: &zero, OutputPrice: &zero},
		{Provider: "p2", Model: "org/m", SameProtocol: true},
		{Provider: "p3", Model: "vendor/m", SameProtocol: true, InputPrice: &one, OutputPrice: &one},
	}
	got := orderCandidates(in, "org/m")
	if len(got) != 2 {
		t.Fatalf("候选数 = %d，期望去掉计费后缀不一致的 p1 后剩 2 条", len(got))
	}
	if got[0].Provider != "p2" {
		t.Errorf("第一项 = %q，期望完整同名的 p2", got[0].Provider)
	}
	if got[1].Provider != "p3" {
		t.Errorf("第二项 = %q，期望无计费后缀且有价的 p3", got[1].Provider)
	}

	// 不同协议但完整同名，仍应胜过同协议但不同计费后缀的 :free 项。
	diffProtocolExact := Candidate{Provider: "exact-other", Model: "org/m", SameProtocol: false, InputPrice: &one, OutputPrice: &one}
	freeSameProtocol := Candidate{Provider: "free-same", Model: "org/m:free", SameProtocol: true, InputPrice: &zero, OutputPrice: &zero}
	got = orderCandidates([]Candidate{freeSameProtocol, diffProtocolExact}, "org/m")
	if len(got) != 1 || got[0].Provider != "exact-other" {
		t.Fatalf("计费后缀不一致项应被去掉，完整同名不同协议项应留下：%+v", got)
	}

	// 同协议内：有输入输出价的排前。
	unpriced := Candidate{Provider: "u", Model: "vendor/m", SameProtocol: true}
	priced := Candidate{Provider: "v", Model: "other/m", SameProtocol: true, InputPrice: &one, OutputPrice: &one}
	got = orderCandidates([]Candidate{unpriced, priced}, "m")
	if got[0].Provider != "v" {
		t.Errorf("有输入输出价的候选应排前，得到 %q", got[0].Provider)
	}

	// 同一 provider/model、同样三档报价与能力的跨来源重复项不占名额。
	dupA := Candidate{Source: "s1", Provider: "dup", Model: "m", SameProtocol: true, Currency: CurrencyUSD, InputPrice: &one, OutputPrice: &one, ToolCall: &tr}
	dupB := dupA
	dupB.Source = "s2"
	if candidateDedupKey(dupA) != candidateDedupKey(dupB) {
		t.Fatal("完全重复的候选应得到相同去重键")
	}
	differentPrice := dupB
	differentPrice.OutputPrice = new(2.0)
	if candidateDedupKey(dupA) == candidateDedupKey(differentPrice) {
		t.Fatal("报价不同的候选不该被去重")
	}
	list := []Candidate{dupA, dupB}
	for _, id := range []string{"u1", "u2", "u3", "u4", "u5"} {
		list = append(list, Candidate{Provider: id, Model: id, SameProtocol: true})
	}
	got = orderCandidates(list, "")
	if len(got) != maxCandidates {
		t.Fatalf("截断后长度 = %d，期望 %d", len(got), maxCandidates)
	}
	dupCount := 0
	seenU4 := false
	for _, c := range got {
		if c.Model == "m" {
			dupCount++
		}
		if c.Provider == "u4" {
			seenU4 = true
		}
	}
	if dupCount != 1 {
		t.Errorf("重复项占用了 %d 个名额，期望 1", dupCount)
	}
	if !seenU4 {
		t.Error("去重后第 5 个名额应留给后续唯一候选 u4")
	}
}

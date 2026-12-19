package modelmeta

import (
	"context"
	"encoding/json"
	"errors"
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
	if len(m.sources) != 4 {
		t.Errorf("默认来源数 = %d，期望 4", len(m.sources))
	}
}

func TestNormalizePolicyRecognizesNewSourcesWithoutInjectingOldList(t *testing.T) {
	old := normalizePolicy(models.ModelAutofillPolicy{Sources: []string{"models.dev", "litellm"}})
	if len(old.Sources) != 2 || old.Sources[0] != "models.dev" || old.Sources[1] != "litellm" {
		t.Errorf("既有源列表被改动：%v", old.Sources)
	}
	explicit := normalizePolicy(models.ModelAutofillPolicy{
		Sources: []string{"openrouter", "huggingface", "vercel", "huggingface", "litellm"},
	})
	want := []string{"huggingface", "vercel", "litellm"}
	if len(explicit.Sources) != len(want) {
		t.Fatalf("Sources = %v，期望 %v", explicit.Sources, want)
	}
	for i := range want {
		if explicit.Sources[i] != want[i] {
			t.Fatalf("Sources = %v，期望 %v", explicit.Sources, want)
		}
	}
}

func TestSuggestColdStartOfficialPreparingDoesNotFallback(t *testing.T) {
	vBlock := &blockingSource{name: SourceVercel, cat: NewCatalog(SourceVercel, testFetchedAt, nil, nil), unblock: make(chan struct{})}
	mdCat := modelsDevCatalog(t)
	mdCat.FetchedAt = testFetchedAt
	md := &fakeSource{name: SourceModelsDev, cat: mdCat}
	m := NewManager(vBlock, md)
	m.now = func() time.Time { return testFetchedAt.Add(time.Hour) }
	m.SetCatalog(mdCat)

	got := m.Suggest(context.Background(), Query{
		ProviderType:   consts.StyleOpenAI,
		ProviderConfig: `{"base_url":"https://ai-gateway.vercel.sh/v1"}`,
		ProviderModel:  "gpt-5.4",
	}, DefaultPolicy())
	close(vBlock.unblock)

	if got.Matched {
		t.Fatal("官方目录准备中不该静默使用后备")
	}
	if got.Reason != ReasonCatalogUnavailable {
		t.Errorf("Reason = %q，期望 %q", got.Reason, ReasonCatalogUnavailable)
	}
	if n := md.fetchCount(); n != 0 {
		t.Errorf("冷启动时请求了无关的 models.dev %d 次", n)
	}
}

func TestSuggestOfficialFailureFallsBackMarkedReference(t *testing.T) {
	entries := []Entry{{
		Source: SourceModelsDev, Provider: "fallback", ProviderName: "Fallback",
		Model: "gpt-5.4", Currency: CurrencyUSD,
		InputPrice: floatTestPtr(1), OutputPrice: floatTestPtr(2),
	}}
	mdCat := NewCatalog(SourceModelsDev, testFetchedAt, entries, map[string]ProviderInfo{
		"fallback": {API: "https://ai-gateway.vercel.sh/v1"},
	})
	vercel := &fakeSource{name: SourceVercel, err: errors.New("down")}
	md := &fakeSource{name: SourceModelsDev, cat: mdCat}
	m := NewManager(vercel, md)
	m.now = func() time.Time { return testFetchedAt.Add(time.Hour) }
	m.SetCatalog(mdCat)
	if _, err := m.Refresh(context.Background(), SourceVercel); err == nil {
		t.Fatal("先制造一次真实抓取失败")
	}

	got := m.Suggest(context.Background(), Query{
		ProviderType:   consts.StyleOpenAI,
		ProviderConfig: `{"base_url":"https://ai-gateway.vercel.sh/v1"}`,
		ProviderModel:  "gpt-5.4",
	}, policyFor(SourceVercel, SourceModelsDev))
	if !got.Matched {
		t.Fatalf("真实失败后应可回退，得到 reason=%q", got.Reason)
	}
	if got.Source != SourceModelsDev {
		t.Errorf("Source = %q，期望回退到 %q", got.Source, SourceModelsDev)
	}
	if !got.PriceReferenceOnly {
		t.Error("官方源真实失败后的回退结果必须标 reference-only")
	}
}

func TestSuggestOrdinaryChannelNeverRequestsOfficialCatalogs(t *testing.T) {
	vercel := &fakeSource{name: SourceVercel, err: errors.New("should not fetch")}
	hf := &fakeSource{name: SourceHuggingFace, err: errors.New("should not fetch")}
	mdCat := modelsDevCatalog(t)
	mdCat.FetchedAt = testFetchedAt
	md := &fakeSource{name: SourceModelsDev, cat: mdCat}
	m := NewManager(vercel, hf, md)
	m.now = func() time.Time { return testFetchedAt.Add(time.Hour) }
	m.SetCatalog(mdCat)

	got := m.Suggest(context.Background(), Query{
		ProviderType:   consts.StyleAnthropic,
		ProviderConfig: `{"base_url":"https://api.anthropic.com"}`,
		ProviderModel:  "claude-sonnet-4-5",
	}, DefaultPolicy())
	if !got.Matched || got.Source != SourceModelsDev {
		t.Fatalf("普通渠道应由旧源命中，得到 matched=%v source=%q reason=%q", got.Matched, got.Source, got.Reason)
	}
	if n := vercel.fetchCount(); n != 0 {
		t.Errorf("普通渠道请求了 Vercel %d 次", n)
	}
	if n := hf.fetchCount(); n != 0 {
		t.Errorf("普通渠道请求了 Hugging Face %d 次", n)
	}

	// 只在官方主机精确匹配时才会查询；近似恶意域名也必须保持零请求。
	_ = m.Suggest(context.Background(), Query{
		ProviderType:   consts.StyleOpenAI,
		ProviderConfig: `{"base_url":"https://ai-gateway.vercel.sh.evil.example/v1"}`,
		ProviderModel:  "x",
	}, DefaultPolicy())
	_ = m.Suggest(context.Background(), Query{
		ProviderType:   consts.StyleOpenAI,
		ProviderConfig: `{"base_url":"https://router.huggingface.co.evil.example/v1"}`,
		ProviderModel:  "x",
	}, DefaultPolicy())
	if vercel.fetchCount() != 0 || hf.fetchCount() != 0 {
		t.Errorf("近似域名触发了官方目录请求：vercel=%d hf=%d", vercel.fetchCount(), hf.fetchCount())
	}
}

func TestSuggestVercelHostMatchesWithoutRequestingOthers(t *testing.T) {
	entries := []Entry{{
		Source: SourceVercel, Provider: SourceVercel, ProviderName: "Vercel AI Gateway",
		Model: "acme/chat", Currency: CurrencyUSD,
		InputPrice: floatTestPtr(0), OutputPrice: floatTestPtr(0),
	}}
	vc := NewCatalog(SourceVercel, testFetchedAt, entries, map[string]ProviderInfo{
		SourceVercel: {API: vercelAPIBaseURL},
	})
	hf := &fakeSource{name: SourceHuggingFace, err: errors.New("should not fetch")}
	md := &fakeSource{name: SourceModelsDev, err: errors.New("should not fetch")}
	m := NewManager(&fakeSource{name: SourceVercel, cat: vc}, hf, md)
	m.now = func() time.Time { return testFetchedAt.Add(time.Hour) }
	m.SetCatalog(vc)

	got := m.Suggest(context.Background(), Query{
		ProviderType:   consts.StyleOpenAI,
		ProviderConfig: `{"base_url":"https://ai-gateway.vercel.sh/v1"}`,
		ProviderModel:  "acme/chat",
	}, DefaultPolicy())
	if !got.Matched || got.Source != SourceVercel || got.Provider != SourceVercel {
		t.Fatalf("Vercel 渠道命中错误：%+v", got)
	}
	if got.MatchRule != RuleExact || got.PriceReferenceOnly {
		t.Errorf("精确渠道免费 0 应可用：rule=%q ref=%v", got.MatchRule, got.PriceReferenceOnly)
	}
	if got.InputPrice == nil || *got.InputPrice != 0 || got.OutputPrice == nil || *got.OutputPrice != 0 {
		t.Errorf("免费 0 价应保留为 0：input=%v output=%v", got.InputPrice, got.OutputPrice)
	}
	if hf.fetchCount() != 0 || md.fetchCount() != 0 {
		t.Errorf("Vercel 命中后不该请求其他目录：hf=%d md=%d", hf.fetchCount(), md.fetchCount())
	}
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
			InputPrice: floatTestPtr(1), OutputPrice: floatTestPtr(2),
		},
	}
	hfCat := NewCatalog(SourceHuggingFace, testFetchedAt, entries, map[string]ProviderInfo{
		SourceHuggingFace: {API: "https://router.huggingface.co/v1"},
	})
	vercel := &fakeSource{name: SourceVercel, err: errors.New("should not fetch")}
	md := &fakeSource{name: SourceModelsDev, err: errors.New("should not fetch")}
	m := NewManager(vercel, &fakeSource{name: SourceHuggingFace, cat: hfCat}, md)
	m.now = func() time.Time { return testFetchedAt.Add(time.Hour) }
	m.SetCatalog(hfCat)

	got := m.Suggest(context.Background(), Query{
		ProviderType:   consts.StyleOpenAI,
		ProviderConfig: `{"base_url":"https://router.huggingface.co/v1"}`,
		ProviderModel:  "org/model",
	}, DefaultPolicy())
	if !got.Matched || got.Source != SourceHuggingFace || got.Provider != SourceHuggingFace {
		t.Fatalf("HF 渠道命中错误：%+v", got)
	}
	if !got.PriceReferenceOnly {
		t.Error("Entry.PriceReferenceOnly 应完整透传到 Suggestion")
	}
	if got.InputPrice != nil {
		t.Errorf("多渠道不一致的空价格应保持 nil，得到 %v", *got.InputPrice)
	}
	if vercel.fetchCount() != 0 {
		t.Errorf("HF 渠道请求了 Vercel %d 次", vercel.fetchCount())
	}

	// 禁止丢尾名：只填尾名或另一种 provider 后缀都不该命中。
	for _, model := range []string{"model", "model:provider", "org/model:other"} {
		bad := m.Suggest(context.Background(), Query{
			ProviderType:   consts.StyleOpenAI,
			ProviderConfig: `{"base_url":"https://router.huggingface.co/v1"}`,
			ProviderModel:  model,
		}, DefaultPolicy())
		if bad.Matched {
			t.Errorf("%q 不该命中", model)
		}
	}

	exactOffer := m.Suggest(context.Background(), Query{
		ProviderType:   consts.StyleOpenAI,
		ProviderConfig: `{"base_url":"https://router.huggingface.co/v1"}`,
		ProviderModel:  "org/model:provider",
	}, DefaultPolicy())
	if !exactOffer.Matched || exactOffer.MatchRule != RuleExact {
		t.Errorf("org/model:provider 应精确命中：%+v", exactOffer)
	}
}

func TestSuggestWeakMatchContinuesToStrongAndKeepsWeakReference(t *testing.T) {
	mdEntries := []Entry{{
		Source: SourceModelsDev, Provider: "openai", ProviderName: "OpenAI",
		Model: "gpt-5.4", Currency: CurrencyUSD,
		InputPrice: floatTestPtr(2.5), OutputPrice: floatTestPtr(15),
	}}
	mdCat := NewCatalog(SourceModelsDev, testFetchedAt, mdEntries, nil)

	makeManager := func(llmEntries []Entry) *Manager {
		llmCat := NewCatalog(SourceLiteLLM, testFetchedAt, llmEntries, nil)
		m := NewManager(
			&fakeSource{name: SourceModelsDev, cat: mdCat},
			&fakeSource{name: SourceLiteLLM, cat: llmCat},
		)
		m.now = func() time.Time { return testFetchedAt.Add(time.Hour) }
		m.SetCatalog(mdCat)
		m.SetCatalog(llmCat)
		return m
	}
	q := Query{
		ProviderType:   consts.StyleOpenAI,
		ProviderConfig: `{"base_url":"https://api.openai.com"}`,
		ProviderModel:  "gpt-5.4:free",
	}

	// models.dev 只有去后缀的弱匹配；LiteLLM 有 :free 的精确条目，应胜出。
	m := makeManager([]Entry{{
		Source: SourceLiteLLM, Provider: "openai", ProviderName: "openai",
		Model: "gpt-5.4:free", Currency: CurrencyUSD,
		InputPrice: floatTestPtr(0), OutputPrice: floatTestPtr(0),
	}})
	got := m.Suggest(context.Background(), q, policyFor(SourceModelsDev, SourceLiteLLM))
	if got.Source != SourceLiteLLM || got.MatchRule != RuleExact {
		t.Errorf("应继续找到更精确命中：source=%q rule=%q", got.Source, got.MatchRule)
	}
	if got.PriceReferenceOnly {
		t.Error("精确命中的 :free 条目不该标参考")
	}

	// 都没有精确条目时，保留弱匹配作参考，但不能静默带出基础价。
	m = makeManager([]Entry{{
		Source: SourceLiteLLM, Provider: "openai", ProviderName: "openai",
		Model: "gpt-5.4", Currency: CurrencyUSD,
		InputPrice: floatTestPtr(2.5), OutputPrice: floatTestPtr(15),
	}})
	got = m.Suggest(context.Background(), q, policyFor(SourceModelsDev, SourceLiteLLM))
	if !got.Matched {
		t.Fatalf("弱匹配也应保留结果，得到 reason=%q", got.Reason)
	}
	if got.MatchRule != RuleSuffixStrip {
		t.Errorf("MatchRule = %q，期望 %q", got.MatchRule, RuleSuffixStrip)
	}
	if !got.PriceReferenceOnly {
		t.Error("去 :free 后缀的弱匹配必须标 reference-only")
	}
}

func TestSuggestTypeFallbackIsReferenceOnly(t *testing.T) {
	m := fullTestManager(t)
	got := m.Suggest(context.Background(), Query{
		ProviderType:   consts.StyleOpenAI,
		ProviderConfig: `{}`,
		ProviderModel:  "gpt-5.4",
	}, policyFor(SourceModelsDev))
	if !got.Matched {
		t.Fatalf("期望命中，得到 reason=%q", got.Reason)
	}
	if got.ProviderMatchRule != ProviderRuleTypeFallback {
		t.Errorf("ProviderMatchRule = %q，期望 %q", got.ProviderMatchRule, ProviderRuleTypeFallback)
	}
	if !got.PriceReferenceOnly {
		t.Error("type_fallback 命中必须标 reference-only")
	}
}

func TestSuggestOpenRouterUsesAggregatorCatalog(t *testing.T) {
	m := fullTestManager(t)
	q := Query{
		ProviderType:   consts.StyleOpenAI,
		ProviderConfig: `{"base_url":"https://openrouter.ai/api/v1"}`,
		ProviderModel:  "anthropic/claude-opus-4.5",
	}
	got := m.Suggest(context.Background(), q, policyFor())
	if !got.Matched {
		t.Fatalf("OpenRouter 应经 models.dev 命中，得到 reason=%q", got.Reason)
	}
	if got.Source != SourceModelsDev || got.Provider != "openrouter" {
		t.Errorf("命中 = (%q, %q)，期望 (models.dev, openrouter)", got.Source, got.Provider)
	}
	if got.MatchRule != RuleExact || got.PriceReferenceOnly {
		t.Errorf("完整 vendor/model 精确匹配应可用：rule=%q ref=%v", got.MatchRule, got.PriceReferenceOnly)
	}
	if got.InputPrice == nil || *got.InputPrice != 5 {
		t.Errorf("InputPrice = %v，期望 5", got.InputPrice)
	}

	for _, suffix := range []string{":free", ":batch"} {
		q.ProviderModel = "anthropic/claude-opus-4.5" + suffix
		got = m.Suggest(context.Background(), q, policyFor())
		if !got.Matched {
			t.Fatalf("%s 弱匹配应保留参考，得到 reason=%q", suffix, got.Reason)
		}
		if got.MatchRule != RuleSuffixStrip {
			t.Errorf("%s MatchRule = %q，期望 %q", suffix, got.MatchRule, RuleSuffixStrip)
		}
		if !got.PriceReferenceOnly {
			t.Errorf("%s 不能静默降级为自动基础价", suffix)
		}
	}
}

func TestOpenRouterVendorModelAliasAndAmbiguousTailProtection(t *testing.T) {
	payload := `{
		"openrouter/alpha/shared": {"mode": "chat", "litellm_provider": "openrouter", "input_cost_per_token": 1e-06},
		"openrouter/beta/shared": {"mode": "chat", "litellm_provider": "openrouter", "input_cost_per_token": 2e-06},
		"openrouter/gamma/unique": {"mode": "chat", "litellm_provider": "openrouter", "input_cost_per_token": 3e-06}
	}`
	var raw map[string]json.RawMessage
	if err := json.Unmarshal([]byte(payload), &raw); err != nil {
		t.Fatalf("解内联载荷: %v", err)
	}
	llm := parseLiteLLM(raw, testFetchedAt)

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
		Model: "openrouter/alpha/shared", Currency: CurrencyUSD, InputPrice: floatTestPtr(1),
	}}
	cat := NewCatalog(SourceLiteLLM, testFetchedAt, entries, nil)
	m := singleSourceManager(t, cat)
	got := m.Suggest(context.Background(), Query{
		ProviderType:   consts.StyleOpenAI,
		ProviderConfig: `{"base_url":"https://openrouter.ai/api/v1"}`,
		ProviderModel:  "alpha/shared",
	}, policyFor(SourceLiteLLM))
	if !got.Matched || got.MatchRule != RuleIDPrefix {
		t.Fatalf("别名匹配错误：%+v", got)
	}
	if got.PriceReferenceOnly {
		t.Error("仍保留完整 vendor/model 的别名匹配应可用，不应标 reference-only")
	}

	// 经 suffix_strip 命中完整 alias（openrouter/alpha/shared -> alpha/shared）
	// 时，不能丢掉后缀弱标志当作收费强匹配；alpha/shared 本身仍是强匹配。
	got = m.Suggest(context.Background(), Query{
		ProviderType:   consts.StyleOpenAI,
		ProviderConfig: `{"base_url":"https://openrouter.ai/api/v1"}`,
		ProviderModel:  "alpha/shared:free",
	}, policyFor(SourceLiteLLM))
	if !got.Matched || got.MatchRule != RuleIDPrefix {
		t.Fatalf("suffix_strip 命中 alias 错误：%+v", got)
	}
	if !got.PriceReferenceOnly {
		t.Error("alpha/shared:free 经 suffix_strip 命中完整 alias 时必须标 reference-only")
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
	got := orderCandidatesForModel(in, consts.StyleOpenAI, "org/m")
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
	got = orderCandidatesForModel([]Candidate{freeSameProtocol, diffProtocolExact}, consts.StyleOpenAI, "org/m")
	if len(got) != 1 || got[0].Provider != "exact-other" {
		t.Fatalf("计费后缀不一致项应被去掉，完整同名不同协议项应留下：%+v", got)
	}

	// 同协议内：有输入输出价的排前。
	unpriced := Candidate{Provider: "u", Model: "vendor/m", SameProtocol: true}
	priced := Candidate{Provider: "v", Model: "other/m", SameProtocol: true, InputPrice: &one, OutputPrice: &one}
	got = orderCandidatesForModel([]Candidate{unpriced, priced}, consts.StyleOpenAI, "m")
	if got[0].Provider != "v" {
		t.Errorf("有输入输出价的候选应排前，得到 %q", got[0].Provider)
	}

	// 同一 provider/model、同样三档报价与能力的跨来源重复项不占名额。
	dupA := Candidate{Source: "s1", Provider: "dup", Model: "m", SameProtocol: true, Currency: CurrencyUSD, InputPrice: &one, OutputPrice: &one, ToolCall: &tr}
	dupB := Candidate{Source: "s2", Provider: "dup", Model: "m", SameProtocol: true, Currency: CurrencyUSD, InputPrice: &one, OutputPrice: &one, ToolCall: &tr}
	if candidateDedupKey(dupA) != candidateDedupKey(dupB) {
		t.Fatal("完全重复的候选应得到相同去重键")
	}
	differentPrice := dupB
	otherPrice := 2.0
	differentPrice.OutputPrice = &otherPrice
	if candidateDedupKey(dupA) == candidateDedupKey(differentPrice) {
		t.Fatal("报价不同的候选不该被去重")
	}
	list := []Candidate{dupA, dupB}
	for _, id := range []string{"u1", "u2", "u3", "u4", "u5"} {
		list = append(list, Candidate{Provider: id, Model: id, SameProtocol: true})
	}
	got = orderCandidates(list, consts.StyleOpenAI)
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

func floatTestPtr(v float64) *float64 { return &v }

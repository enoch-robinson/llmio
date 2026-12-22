package modelmeta

import (
	"reflect"
	"testing"
	"time"

	"github.com/atopos31/llmio/consts"
	"github.com/atopos31/llmio/models"
)

func TestDiscoveryRefreshRejectsEmptyIndex(t *testing.T) {
	// A proxy may return a JSON error envelope even with status 200.
	doer := &stubDoer{body: []byte(`{"error":{"message":"unavailable"}}`)}
	for _, src := range []Source{newModelsDevSource(doer), newLiteLLMSource(doer)} {
		m := NewManager(src)
		stale := NewCatalog(src.Name(), testFetchedAt, []Entry{{Provider: "openai", Model: "old"}}, nil)
		m.SetCatalog(stale)
		if got, err := m.Refresh(t.Context(), src.Name()); err == nil || got != stale {
			t.Errorf("%s replaced a usable catalog with an empty index", src.Name())
		}
	}
}

func TestLookupDiscoveryReadsOnlyExistingCacheWithoutFetch(t *testing.T) {
	cat := NewCatalog(SourceModelsDev, testFetchedAt, []Entry{{
		Source: SourceModelsDev, Provider: "acme", ProviderName: "Acme",
		Model: "m1", Currency: CurrencyUSD,
	}}, map[string]ProviderInfo{"acme": {API: "https://api.acme.example/v1"}})

	src := &fakeSource{name: SourceModelsDev, cat: cat}
	m := NewManager(src)
	m.now = func() time.Time { return testFetchedAt }
	q := Query{
		ProviderType:   consts.StyleOpenAI,
		ProviderConfig: `{"base_url":"https://api.acme.example/v1"}`,
		ProviderModel:  "m1",
	}

	if _, ok := m.LookupDiscovery(q, policyFor(SourceModelsDev)); ok {
		t.Fatal("缓存为空时不应命中")
	}
	if n := src.fetchCount(); n != 0 {
		t.Fatalf("LookupDiscovery 触发了抓取 %d 次，发现查询必须零联网", n)
	}

	m.SetCatalog(cat)
	if _, ok := m.LookupDiscovery(q, models.ModelAutofillPolicy{Enabled: false, Sources: []string{SourceModelsDev}}); ok {
		t.Fatal("策略禁用时不应命中")
	}
	if _, ok := m.LookupDiscovery(q, policyFor(SourceModelsDev)); !ok {
		t.Fatal("已有缓存快照且策略启用时应命中")
	}
	if n := src.fetchCount(); n != 0 {
		t.Fatalf("既有缓存命中路径触发了抓取 %d 次", n)
	}

	// 过期快照也只读，不启动后台刷新。
	m.now = func() time.Time { return testFetchedAt.Add(72 * time.Hour) }
	if _, ok := m.LookupDiscovery(q, policyFor(SourceModelsDev)); !ok {
		t.Fatal("过期快照仍应从内存读取并命中")
	}
	if n := src.fetchCount(); n != 0 {
		t.Fatalf("过期快照的发现查询触发了后台抓取 %d 次", n)
	}
}

func TestLookupDiscoveryStrongMatchMergeAndNoOverwrite(t *testing.T) {
	md := NewCatalog(SourceModelsDev, testFetchedAt, []Entry{{
		Source:                 SourceModelsDev,
		Provider:               "acme",
		ProviderName:           "Acme",
		Model:                  "m1",
		Status:                 "",
		StructuredOutput:       new(false),
		Image:                  new(false),
		Reasoning:              new(false),
		DefaultReasoningEffort: "",
		InputPrice:             new(1.0),
		Currency:               "EUR",
		PriceReferenceOnly:     true,
		OutputLimit:            128,
	}}, map[string]ProviderInfo{"acme": {API: "https://api.acme.example/v1"}})

	llm := NewCatalog(SourceLiteLLM, testFetchedAt, []Entry{{
		Source:                 SourceLiteLLM,
		Provider:               "acme",
		ProviderName:           "acme",
		Model:                  "m1",
		ToolCall:               new(true),
		StructuredOutput:       new(true),
		Image:                  new(true),
		Reasoning:              new(true),
		PDF:                    new(true),
		ReasoningEfforts:       []string{"low", "high"},
		DefaultReasoningEffort: "low",
		InputPrice:             new(99.0),
		OutputPrice:            new(88.0),
		CacheReadPrice:         new(77.0),
		Currency:               CurrencyUSD,
		PriceReferenceOnly:     false,
		ContextLimit:           64000,
	}}, map[string]ProviderInfo{"acme": {API: "https://api.acme.example/v1"}})

	m := NewManager(
		&fakeSource{name: SourceModelsDev, cat: md},
		&fakeSource{name: SourceLiteLLM, cat: llm},
	)
	m.SetCatalog(md)
	m.SetCatalog(llm)

	q := Query{
		ProviderType:   consts.StyleOpenAI,
		ProviderConfig: `{"base_url":"https://api.acme.example/v1"}`,
		ProviderModel:  "m1",
	}
	got, ok := m.LookupDiscovery(q, policyFor(SourceModelsDev, SourceLiteLLM))
	if !ok {
		t.Fatal("期望强匹配命中")
	}
	if got.Source != SourceModelsDev || got.Provider != "acme" || got.Model != "m1" {
		t.Fatalf("主条目身份错误：%+v", got)
	}
	// 低优先源补缺。
	if got.ToolCall == nil || !*got.ToolCall {
		t.Errorf("ToolCall = %v，期望从低优先源补成 true", got.ToolCall)
	}
	if got.PDF == nil || !*got.PDF {
		t.Errorf("PDF = %v，期望从低优先源补成 true", got.PDF)
	}
	if !reflect.DeepEqual(got.ReasoningEfforts, []string{"low", "high"}) {
		t.Errorf("ReasoningEfforts = %v，期望从低优先源补缺", got.ReasoningEfforts)
	}
	if got.DefaultReasoningEffort != "low" {
		t.Errorf("DefaultReasoningEffort = %q，期望从低优先源补缺", got.DefaultReasoningEffort)
	}
	if got.ContextLimit != 64000 {
		t.Errorf("ContextLimit = %d，期望从低优先源补缺", got.ContextLimit)
	}
	// 已有值（包括明确 false）不覆盖。
	if got.StructuredOutput == nil || *got.StructuredOutput {
		t.Errorf("StructuredOutput = %v，主条目的明确 false 不能被覆盖", got.StructuredOutput)
	}
	if got.Image == nil || *got.Image {
		t.Errorf("Image = %v，主条目的明确 false 不能被覆盖", got.Image)
	}
	if got.Reasoning == nil || *got.Reasoning {
		t.Errorf("Reasoning = %v，主条目的明确 false 不能被覆盖", got.Reasoning)
	}
	if got.OutputLimit != 128 {
		t.Errorf("OutputLimit = %d，期望保留主条目值 128", got.OutputLimit)
	}
	// 价格组完全不合并。
	if got.InputPrice == nil || *got.InputPrice != 1 {
		t.Errorf("InputPrice = %v，期望保留主条目 1", got.InputPrice)
	}
	if got.OutputPrice != nil || got.CacheReadPrice != nil {
		t.Errorf("价格不应从低优先源合并：output=%v cache=%v", got.OutputPrice, got.CacheReadPrice)
	}
	if got.Currency != "EUR" || !got.PriceReferenceOnly {
		t.Errorf("价格标记不应被合并覆盖：currency=%q ref=%v", got.Currency, got.PriceReferenceOnly)
	}

	// 返回的是副本：调用方改它不应污染缓存快照。
	*got.ToolCall = false
	again, ok := m.LookupDiscovery(q, policyFor(SourceModelsDev, SourceLiteLLM))
	if !ok || again.ToolCall == nil || !*again.ToolCall {
		t.Error("LookupDiscovery 返回值不应与缓存共享可变指针")
	}

	// 策略来源顺序翻转时，主条目随之改变。
	reversed, ok := m.LookupDiscovery(q, policyFor(SourceLiteLLM, SourceModelsDev))
	if !ok {
		t.Fatal("反转来源顺序后也应命中")
	}
	if reversed.Source != SourceLiteLLM {
		t.Errorf("Source = %q，期望按策略顺序取 litellm", reversed.Source)
	}
	if reversed.InputPrice == nil || *reversed.InputPrice != 99 {
		t.Errorf("InputPrice = %v，期望主条目 litellm 的 99", reversed.InputPrice)
	}
	if reversed.OutputLimit != 128 {
		t.Errorf("OutputLimit = %d，期望由低优先 models.dev 补成 128", reversed.OutputLimit)
	}
}

func TestLookupDiscoveryDeprecatedPolicy(t *testing.T) {
	md := NewCatalog(SourceModelsDev, testFetchedAt, []Entry{{
		Source: SourceModelsDev, Provider: "acme", ProviderName: "Acme",
		Model: "m1", Status: "deprecated", Reasoning: new(true),
	}}, map[string]ProviderInfo{"acme": {API: "https://api.acme.example/v1"}})
	llm := NewCatalog(SourceLiteLLM, testFetchedAt, []Entry{{
		Source: SourceLiteLLM, Provider: "acme", ProviderName: "acme",
		Model: "m1", Reasoning: new(false), PDF: new(true),
	}}, map[string]ProviderInfo{"acme": {API: "https://api.acme.example/v1"}})

	m := NewManager(
		&fakeSource{name: SourceModelsDev, cat: md},
		&fakeSource{name: SourceLiteLLM, cat: llm},
	)
	m.SetCatalog(md)
	m.SetCatalog(llm)
	q := Query{ProviderConfig: `{"base_url":"https://api.acme.example/v1"}`, ProviderModel: "m1"}

	p := policyFor(SourceModelsDev, SourceLiteLLM)
	p.AllowDeprecated = false
	got, ok := m.LookupDiscovery(q, p)
	if !ok || got.Source != SourceLiteLLM {
		t.Fatalf("禁用 deprecated 时应跳过主源并取后续强命中：ok=%v source=%q", ok, got.Source)
	}
	p.AllowDeprecated = true
	got, ok = m.LookupDiscovery(q, p)
	if !ok || got.Source != SourceModelsDev {
		t.Fatalf("允许 deprecated 时应按来源顺序取 models.dev：ok=%v source=%q", ok, got.Source)
	}
	if got.PDF == nil || !*got.PDF {
		t.Errorf("允许 deprecated 时低优先源仍应补缺 PDF：%v", got.PDF)
	}
}

func TestLookupDiscoveryRejectsUntrustedMatches(t *testing.T) {
	baseURL := "https://api.acme.example/v1"
	infos := map[string]ProviderInfo{"acme": {API: baseURL}}

	t.Run("排除类型兜底", func(t *testing.T) {
		cat := NewCatalog(SourceModelsDev, testFetchedAt, []Entry{{
			Source: SourceModelsDev, Provider: "openai", Model: "gpt-x",
		}}, nil)
		m := NewManager(&fakeSource{name: SourceModelsDev, cat: cat})
		m.SetCatalog(cat)
		if _, ok := m.LookupDiscovery(Query{
			ProviderType:   consts.StyleOpenAI,
			ProviderConfig: `{"base_url":"https://my-own-gateway.example/v1"}`,
			ProviderModel:  "gpt-x",
		}, policyFor(SourceModelsDev)); ok {
			t.Fatal("类型兜底的上游对齐不能作为可信命中")
		}
	})

	t.Run("排除弱尾名别名", func(t *testing.T) {
		cat := NewCatalog(SourceLiteLLM, testFetchedAt, []Entry{{
			Source: SourceLiteLLM, Provider: "zai", Model: "zai/glm-5",
		}}, map[string]ProviderInfo{"zai": {API: baseURL}})
		m := NewManager(&fakeSource{name: SourceLiteLLM, cat: cat})
		m.SetCatalog(cat)
		if _, ok := m.LookupDiscovery(Query{
			ProviderConfig: `{"base_url":"` + baseURL + `"}`,
			ProviderModel:  "glm-5",
		}, policyFor(SourceLiteLLM)); ok {
			t.Fatal("弱尾名别名不能作为可信命中")
		}
		got, ok := m.LookupDiscovery(Query{
			ProviderConfig: `{"base_url":"` + baseURL + `"}`,
			ProviderModel:  "zai/glm-5",
		}, policyFor(SourceLiteLLM))
		if !ok || got.Model != "zai/glm-5" {
			t.Fatal("原始完整模型 id 应作为可信命中")
		}
	})

	for _, tc := range []struct {
		name         string
		catalogModel string
		queryModel   string
	}{
		{name: "排除去日期", catalogModel: "m", queryModel: "m-20250101"},
		{name: "排除去计费后缀", catalogModel: "m", queryModel: "m:free"},
		{name: "排除点横线归一化", catalogModel: "m-1", queryModel: "m.1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cat := NewCatalog(SourceModelsDev, testFetchedAt, []Entry{{
				Source: SourceModelsDev, Provider: "acme", Model: tc.catalogModel,
				Reasoning: new(true),
			}}, infos)
			m := NewManager(&fakeSource{name: SourceModelsDev, cat: cat})
			m.SetCatalog(cat)
			if _, ok := m.LookupDiscovery(Query{
				ProviderConfig: `{"base_url":"` + baseURL + `"}`,
				ProviderModel:  tc.queryModel,
			}, policyFor(SourceModelsDev)); ok {
				t.Fatalf("弱归一化规则命中的 %q -> %q 不能作为可信命中", tc.queryModel, tc.catalogModel)
			}
			if _, ok := m.LookupDiscovery(Query{
				ProviderConfig: `{"base_url":"` + baseURL + `"}`,
				ProviderModel:  tc.catalogModel,
			}, policyFor(SourceModelsDev)); !ok {
				t.Fatalf("完整原样 id %q 应命中", tc.catalogModel)
			}
		})
	}

	t.Run("排除跨渠道同名", func(t *testing.T) {
		cat := NewCatalog(SourceModelsDev, testFetchedAt, []Entry{{
			Source: SourceModelsDev, Provider: "other", Model: "m1",
		}}, map[string]ProviderInfo{
			"acme":  {API: baseURL},
			"other": {API: "https://api.other.example/v1"},
		})
		m := NewManager(&fakeSource{name: SourceModelsDev, cat: cat})
		m.SetCatalog(cat)
		if _, ok := m.LookupDiscovery(Query{
			ProviderConfig: `{"base_url":"` + baseURL + `"}`,
			ProviderModel:  "m1",
		}, policyFor(SourceModelsDev)); ok {
			t.Fatal("别的渠道下同名模型不能当作当前渠道命中")
		}
	})

	t.Run("低优先源的弱匹配不能补缺", func(t *testing.T) {
		md := NewCatalog(SourceModelsDev, testFetchedAt, []Entry{{
			Source: SourceModelsDev, Provider: "acme", Model: "m:free", Reasoning: new(true),
		}}, infos)
		llm := NewCatalog(SourceLiteLLM, testFetchedAt, []Entry{{
			Source: SourceLiteLLM, Provider: "acme", Model: "m", PDF: new(true),
		}}, infos)
		m := NewManager(
			&fakeSource{name: SourceModelsDev, cat: md},
			&fakeSource{name: SourceLiteLLM, cat: llm},
		)
		m.SetCatalog(md)
		m.SetCatalog(llm)
		got, ok := m.LookupDiscovery(Query{
			ProviderConfig: `{"base_url":"` + baseURL + `"}`,
			ProviderModel:  "m:free",
		}, policyFor(SourceModelsDev, SourceLiteLLM))
		if !ok {
			t.Fatal("主源精确命中应成功")
		}
		if got.PDF != nil {
			t.Errorf("低优先源经去后缀弱匹配得到的 PDF=%v 不应补缺", *got.PDF)
		}
	})
}

func TestLookupDiscoveryHonorsOfficialHostGate(t *testing.T) {
	cat := NewCatalog(SourceVercel, testFetchedAt, []Entry{{
		Source: SourceVercel, Provider: SourceVercel, Model: "acme/chat",
		Reasoning: new(true),
	}}, map[string]ProviderInfo{
		SourceVercel: {API: vercelAPIBaseURL},
	})
	m := NewManager(&fakeSource{name: SourceVercel, cat: cat})
	m.SetCatalog(cat)

	if _, ok := m.LookupDiscovery(Query{
		ProviderConfig: `{"base_url":"https://ai-gateway.vercel.sh.evil.example/v1"}`,
		ProviderModel:  "acme/chat",
	}, policyFor(SourceVercel)); ok {
		t.Fatal("非官方主机不能使用官方目录快照")
	}
	if _, ok := m.LookupDiscovery(Query{
		ProviderConfig: `{"base_url":"https://ai-gateway.vercel.sh/v1"}`,
		ProviderModel:  "acme/chat",
	}, policyFor(SourceVercel)); !ok {
		t.Fatal("官方主机精确匹配时应命中")
	}
}

package modelmeta

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/atopos31/llmio/consts"
	"github.com/atopos31/llmio/models"
)

func testQuery(style, url, model string, names ...string) Query {
	query := Query{
		ProviderType:   style,
		ProviderConfig: `{"base_url":"` + url + `"}`,
		ProviderModel:  model,
	}
	if len(names) > 0 {
		query.ProviderName = names[0]
	}
	return query
}

// policyFor 造一份只改来源的策略，其余取默认。
func policyFor(sources ...string) models.ModelAutofillPolicy {
	p := DefaultPolicy()
	if len(sources) > 0 {
		p.Sources = sources
	}
	return p
}

func sonnetQuery() Query {
	return testQuery(consts.StyleAnthropic, "https://api.anthropic.com", "claude-sonnet-4-5")
}

func requireMatched(t *testing.T, got Suggestion) {
	t.Helper()
	if !got.Matched {
		t.Fatalf("期望命中，得到 reason=%q", got.Reason)
	}
}

func TestSuggestMatched(t *testing.T) {
	m := fullTestManager(t)

	q := sonnetQuery()
	q.ProviderName = "Anthropic 官方"
	got := m.Suggest(t.Context(), q, policyFor())

	requireMatched(t, got)
	check(t, "Reason", got.Reason, "")
	check(t, "Source", got.Source, SourceModelsDev)
	check(t, "Provider", got.Provider, "anthropic")
	// 显示名写进提示文案：用户认得的是"Anthropic"，不是源里的 id。
	check(t, "ProviderName", got.ProviderName, "Anthropic")
	// 官方上游在源里没有 api 字段，只能靠别名表对齐——这一步必须回给前端，
	// 因为对齐错了，模型 id 再准也会取到别家的价格（§3.3 末尾）。
	check(t, "ProviderMatchRule", got.ProviderMatchRule, ProviderRuleHostAlias)
	check(t, "Model", got.Model, "claude-sonnet-4-5")
	check(t, "MatchRule", got.MatchRule, RuleExact)
	check(t, "Status", got.Status, "")

	checkPtr(t, "ToolCall", got.ToolCall, new(true))
	checkPtr(t, "StructuredOutput", got.StructuredOutput, new(true))
	checkPtr(t, "Image", got.Image, new(true))
	checkPtr(t, "InputPrice", got.InputPrice, new(3.0))
	checkPtr(t, "CacheReadPrice", got.CacheReadPrice, new(0.3))
	checkPtr(t, "OutputPrice", got.OutputPrice, new(15.0))
	// 价格必须跟币种一起给：现有表单默认 CNY，不一起改币种就会拿美元数字
	// 当人民币计价（§3.6）。
	check(t, "Currency", got.Currency, CurrencyUSD)
	check(t, "ContextLimit", got.ContextLimit, 1000000)
	check(t, "OutputLimit", got.OutputLimit, 64000)
	check(t, "len(got.Candidates)", len(got.Candidates), 0)
}

func TestSuggestMissingFieldsAreNilNotFalse(t *testing.T) {
	m := fullTestManager(t)

	got := m.Suggest(t.Context(), testQuery(consts.StyleOpenAI, "https://api.z.ai", "glm-5", "Z.ai"), policyFor())

	requireMatched(t, got)
	// 走的是 LiteLLM：这个模型只有那边有。
	check(t, "Source", got.Source, SourceLiteLLM)
	// 键带命名空间，命中的是尾名别名——报 id_prefix 而**不是** exact。
	check(t, "MatchRule", got.MatchRule, RuleIDPrefix)
	check(t, "Model", got.Model, "zai/glm-5")
	checkPtr(t, "ToolCall", got.ToolCall, new(true))
	// 这两条源里根本没有。nil 的含义是"不要碰表单里这两格"。
	checkPtr(t, "StructuredOutput", got.StructuredOutput, nil)
	checkPtr(t, "Image", got.Image, nil)
	checkPtr(t, "InputPrice", got.InputPrice, new(1.0))
}

func TestSuggestExplicitFalseIsNotNil(t *testing.T) {
	m := fullTestManager(t)

	p := policyFor()
	p.AllowDeprecated = true
	got := m.Suggest(t.Context(), testQuery(consts.StyleOpenAI, "https://api.qnaigc.com/v1", "gemini-2.0-flash", "七牛云"), p)

	requireMatched(t, got)
	checkPtr(t, "got.StructuredOutput", got.StructuredOutput, new(false))
	// 同一条里 tool_call 与 image 都是 true，用来对照：不是整条都成了 false。
	checkPtr(t, "ToolCall", got.ToolCall, new(true))
	checkPtr(t, "Image", got.Image, new(true))
	// cost 整块不在，三档价格必须全 nil——**不能**变成 0，0 是"免费"。
	checkPtr(t, "InputPrice", got.InputPrice, nil)
	checkPtr(t, "OutputPrice", got.OutputPrice, nil)
	checkPtr(t, "CacheReadPrice", got.CacheReadPrice, nil)
	// 但币种照给：它描述的是"这些价格（如果有）是什么单位"，
	// 前端只在确实写了至少一档价格时才连带写它（§3.6）。
	check(t, "Currency", got.Currency, CurrencyUSD)
	check(t, "ContextLimit", got.ContextLimit, 1048576)
	check(t, "OutputLimit", got.OutputLimit, 8192)
}

func TestSuggestAlignmentRules(t *testing.T) {
	m := fullTestManager(t)

	for _, tc := range []struct {
		name    string
		query   Query
		rule    string
		wantPvd string
	}{
		{
			name:  "base_url 精确",
			query: testQuery(consts.StyleOpenAI, "https://api.qnaigc.com/v1", "gemini-2.0-flash"),
			rule:  ProviderRuleBaseURL, wantPvd: "qiniu-ai",
		},
		{
			name:  "少写了 /v1，按主机对上",
			query: testQuery(consts.StyleOpenAI, "https://api.qnaigc.com", "gemini-2.0-flash"),
			rule:  ProviderRuleHostAlias, wantPvd: "qiniu-ai",
		},
		{
			name:  "多写了路径，按主机对上",
			query: testQuery(consts.StyleOpenAI, "https://api.qnaigc.com/v1/chat/completions", "gemini-2.0-flash"),
			rule:  ProviderRuleHostAlias, wantPvd: "qiniu-ai",
		},
		{
			// 用户手填的 base_url 缺协议头是常态，补 https 之后能精确对上，
			// 所以这条报的是 base_url 而不是更弱的主机名对齐。
			name:  "缺协议头",
			query: testQuery(consts.StyleOpenAI, "api.deepseek.com", "deepseek-flash"),
			rule:  ProviderRuleBaseURL, wantPvd: "deepseek",
		},
		{
			name: "配置里没有 base_url，只剩类型兜底",
			query: Query{ProviderType: consts.StyleGemini, ProviderConfig: `{}`,
				ProviderModel: "gemini-2.5-flash"},
			rule: ProviderRuleTypeFallback, wantPvd: "google",
		},
		{
			name: "配置根本不是 JSON",
			query: Query{ProviderType: consts.StyleAnthropic, ProviderConfig: `not json at all`,
				ProviderModel: "claude-haiku-4-5"},
			rule: ProviderRuleTypeFallback, wantPvd: "anthropic",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := m.Suggest(t.Context(), tc.query, policyFor())
			requireMatched(t, got)
			check(t, "Provider", got.Provider, tc.wantPvd)
			if got.ProviderMatchRule != tc.rule {
				t.Errorf("ProviderMatchRule = %q，期望 %q", got.ProviderMatchRule, tc.rule)
			}
		})
	}
}

func checkNoFillValues(t *testing.T, got Suggestion) {
	t.Helper()
	checkPtr(t, "ToolCall", got.ToolCall, nil)
	checkPtr(t, "StructuredOutput", got.StructuredOutput, nil)
	checkPtr(t, "Image", got.Image, nil)
	checkPtr(t, "InputPrice", got.InputPrice, nil)
	checkPtr(t, "OutputPrice", got.OutputPrice, nil)
	checkPtr(t, "CacheReadPrice", got.CacheReadPrice, nil)
}

func TestSuggestDeprecatedModel(t *testing.T) {
	m := fullTestManager(t)
	q := testQuery(consts.StyleOpenAI, "https://api.deepseek.com", "deepseek-v4-flash-vision-exp", "DeepSeek")

	got := m.Suggest(t.Context(), q, policyFor())
	if got.Matched {
		t.Fatal("默认策略下不该给已废弃的模型建议")
	}
	check(t, "Reason", got.Reason, ReasonDeprecatedModel)
	// 就算不给值，"是按哪个上游、哪条命中的"也要照给：用户得能自己去看一眼。
	check(t, "Source", got.Source, SourceModelsDev)
	check(t, "Provider", got.Provider, "deepseek")
	check(t, "ProviderName", got.ProviderName, "DeepSeek")
	check(t, "ProviderMatchRule", got.ProviderMatchRule, ProviderRuleBaseURL)
	check(t, "Model", got.Model, "deepseek-v4-flash-vision-exp")
	check(t, "Status", got.Status, "deprecated")
	checkNoFillValues(t, got)
	check(t, "len(got.Candidates)", len(got.Candidates), 0)

	// 放开之后照给。
	p := policyFor()
	p.AllowDeprecated = true
	got = m.Suggest(t.Context(), q, p)
	if !got.Matched {
		t.Fatalf("放开 AllowDeprecated 后该命中，得到 reason=%q", got.Reason)
	}
	checkPtr(t, "ToolCall", got.ToolCall, new(true))
	check(t, "Status", got.Status, "deprecated")
}

func TestSuggestDeprecatedFromLiteLLM(t *testing.T) {
	m := fullTestManager(t)
	q := sonnetQuery()

	got := m.Suggest(t.Context(), q, policyFor(SourceLiteLLM))
	check(t, "Reason", got.Reason, ReasonDeprecatedModel)
	check(t, "Source", got.Source, SourceLiteLLM)

	p := policyFor(SourceLiteLLM)
	p.AllowDeprecated = true
	got = m.Suggest(t.Context(), q, p)
	if !got.Matched {
		t.Fatalf("放开后该命中，得到 reason=%q", got.Reason)
	}
	// 同一个模型在两个源里的价格一致，这是这条断言能顺带钉住的事：
	// LiteLLM 那边是每 token 单价，折过来必须与 models.dev 的每百万单价相等。
	checkPtr(t, "InputPrice", got.InputPrice, new(3.0))
}

func TestSuggestSourcesOrderMatters(t *testing.T) {
	m := fullTestManager(t)
	q := sonnetQuery()

	// 默认顺序先问 models.dev，它没把这条标成废弃。
	p := policyFor()
	p.AllowDeprecated = true
	if got := m.Suggest(t.Context(), q, p); got.Source != SourceModelsDev {
		t.Errorf("默认顺序该命中 models.dev，得到 %q", got.Source)
	}

	// 把 LiteLLM 提到前面，结论就该来自它。
	p = policyFor(SourceLiteLLM, SourceModelsDev)
	p.AllowDeprecated = true
	if got := m.Suggest(t.Context(), q, p); got.Source != SourceLiteLLM {
		t.Errorf("调换顺序后该命中 litellm，得到 %q", got.Source)
	}

	// 而**废弃判定只看第一个命中的源**：LiteLLM 说废弃就是废弃，
	// 不会再去问 models.dev 是否同意。这是一条决策而不是巧合——
	// 想换个源的说法就调 Sources 的顺序，用户手里有这个旋钮。
	if got := m.Suggest(t.Context(), q, policyFor(SourceLiteLLM)); got.Reason != ReasonDeprecatedModel {
		t.Errorf("Reason = %q，期望 %q", got.Reason, ReasonDeprecatedModel)
	}
}

func TestSuggestCrossProviderCandidate(t *testing.T) {
	m := fullTestManager(t)

	// poe 下没有 gemini-2.0-flash，而 qiniu-ai 有。
	got := m.Suggest(t.Context(), testQuery(consts.StyleOpenAI, "https://api.poe.com/v1", "gemini-2.0-flash", "Poe"), policyFor())

	if got.Matched {
		t.Fatal("本家没有这个模型，不该给可填写值")
	}
	// 对齐上了上游，只是没有这个模型——这与"上游都不在数据源里"是两件事。
	check(t, "Reason", got.Reason, ReasonNoModelMatch)
	if len(got.Candidates) != 1 {
		t.Fatalf("期望 1 条候选，得到 %d 条", len(got.Candidates))
	}
	c := got.Candidates[0]
	check(t, "c.Provider", c.Provider, "qiniu-ai")
	check(t, "c.ProviderName", c.ProviderName, "Qiniu")
	check(t, "c.Model", c.Model, "gemini-2.0-flash")
	check(t, "c.Source", c.Source, SourceModelsDev)
	// 候选自己带着它那份完整的值，供用户点"采用"之后填写。
	checkPtr(t, "c.ToolCall", c.ToolCall, new(true))
	checkPtr(t, "c.StructuredOutput", c.StructuredOutput, new(false))
	check(t, "c.ContextLimit", c.ContextLimit, 1048576)
	// 同协议：qiniu-ai 是 openai 兼容，当前上游也是 openai 类型。
	check(t, "c.SameProtocol", c.SameProtocol, true)
}

func TestSuggestCandidatesAreNotFillable(t *testing.T) {
	m := fullTestManager(t)

	got := m.Suggest(t.Context(), testQuery(consts.StyleOpenAI, "https://api.poe.com/v1", "gemini-2.0-flash"), policyFor())

	if len(got.Candidates) == 0 {
		t.Fatal("这条查询该有候选")
	}
	if got.Matched {
		t.Fatal("有候选时 Matched 必须是 false")
	}
	check(t, "Model", got.Model, "")
	check(t, "Provider", got.Provider, "")
	check(t, "ProviderName", got.ProviderName, "")
	check(t, "MatchRule", got.MatchRule, "")
	check(t, "ProviderMatchRule", got.ProviderMatchRule, "")
	checkNoFillValues(t, got)
	check(t, "Currency", got.Currency, "")
	check(t, "ContextLimit", got.ContextLimit, 0)
	check(t, "OutputLimit", got.OutputLimit, 0)
}

func TestSuggestNoSimilarityMatching(t *testing.T) {
	m := fullTestManager(t)

	for _, model := range []string{
		"claude-3-5-haiku-latest",
		"claude-3-5-sonnet-20241022",
		"gpt-5.4-turbo",
	} {
		got := m.Suggest(t.Context(), testQuery(consts.StyleAnthropic, "https://api.anthropic.com", model, "Anthropic 官方"), policyFor())

		check(t, model+" Matched", got.Matched, false)
		check(t, model+" Reason", got.Reason, ReasonNoModelMatch)
		check(t, model+" candidates", len(got.Candidates), 0)
		check(t, model+" Model", got.Model, "")
	}
}

func TestSuggestProviderNotInSource(t *testing.T) {
	m := fullTestManager(t)

	got := m.Suggest(t.Context(), testQuery("", "https://api.my-own-gateway.example.com/v1", "my-model", "自建网关"), policyFor())

	if got.Matched {
		t.Fatal("不该命中")
	}
	check(t, "Reason", got.Reason, ReasonNoProviderMatch)
	check(t, "len(got.Candidates)", len(got.Candidates), 0)
}

func TestSuggestCatalogUnavailable(t *testing.T) {
	m := managerAt(testFetchedAt, &fakeSource{name: SourceModelsDev, err: errors.New("network down")})

	got := m.Suggest(t.Context(), sonnetQuery(), policyFor(SourceModelsDev))

	if got.Matched {
		t.Fatal("数据没准备好时不该命中")
	}
	// 关键点：**不能**报成 no_model_match——那个源里可能就有这个模型，
	// 只是还没抓下来。说"没有"是过度断言。
	check(t, "Reason", got.Reason, ReasonCatalogUnavailable)
}

func TestSuggestStaleCatalogStillServes(t *testing.T) {
	stale := modelsDevCatalog(t)
	stale.FetchedAt = testFetchedAt.Add(-48 * time.Hour) // 早过 TTL

	src := &fakeSource{name: SourceModelsDev, err: errors.New("refresh fails")}
	m := managerAt(testFetchedAt, src)
	m.SetCatalog(stale)

	got := m.Suggest(t.Context(), sonnetQuery(), policyFor(SourceModelsDev))

	if !got.Matched {
		t.Fatalf("陈旧的缓存也该照常给建议，得到 reason=%q", got.Reason)
	}
	checkPtr(t, "StructuredOutput", got.StructuredOutput, new(true))

	// 后台确实去刷新了（而且失败了也不影响答案，因为 Refresh 会保住旧缓存）。
	waitUntil(t, "过期后后台刷新失败", func() bool { return src.fetchCount() > 0 && m.sourceError(SourceModelsDev) != nil })
	// 刷新失败后旧缓存还在。
	if cat, err := m.Catalog(t.Context(), SourceModelsDev); err != nil || cat != stale {
		t.Errorf("抓取失败该保住旧缓存，得到 (%v, %v)", cat, err)
	}
}

func TestSuggestMissingSourceInManagerIsSkipped(t *testing.T) {
	m := cachedManager(modelsDevCatalog(t))

	got := m.Suggest(t.Context(), sonnetQuery(), policyFor(SourceModelsDev, SourceLiteLLM))

	if !got.Matched {
		t.Fatalf("该由 models.dev 给出答案，得到 reason=%q", got.Reason)
	}
	check(t, "Source", got.Source, SourceModelsDev)
}

func TestSuggestDoesNotConsultEnabled(t *testing.T) {
	m := fullTestManager(t)

	p := policyFor()
	p.Enabled = false
	p.Overwrite = true // 同样不该被读

	got := m.Suggest(t.Context(), sonnetQuery(), p)

	if !got.Matched {
		t.Fatalf("建议端点不该看 Enabled，得到 reason=%q", got.Reason)
	}
}

func TestSuggestCandidateDeprecatedFiltered(t *testing.T) {
	entries := []Entry{
		{Source: SourceModelsDev, Provider: "b", ProviderName: "B", Model: "m1", Status: "deprecated", Currency: CurrencyUSD},
		{Source: SourceModelsDev, Provider: "d", ProviderName: "D", Model: "m1", Currency: CurrencyUSD},
	}
	infos := map[string]ProviderInfo{
		"a": {API: "https://a.example.com"}, // 当前上游：存在，但没有 m1
	}
	cat := NewCatalog(SourceModelsDev, testFetchedAt, entries, infos)
	m := cachedManager(cat)

	q := testQuery(consts.StyleOpenAI, "https://a.example.com", "m1")

	got := m.Suggest(t.Context(), q, policyFor(SourceModelsDev))
	if got.Reason != ReasonNoModelMatch {
		t.Fatalf("Reason = %q，期望 %q", got.Reason, ReasonNoModelMatch)
	}
	if len(got.Candidates) != 1 || got.Candidates[0].Provider != "d" {
		t.Fatalf("期望只剩 d 一条候选，得到 %+v", got.Candidates)
	}

	p := policyFor(SourceModelsDev)
	p.AllowDeprecated = true
	got = m.Suggest(t.Context(), q, p)
	if len(got.Candidates) != 2 {
		t.Fatalf("放开后期望 2 条候选，得到 %d 条", len(got.Candidates))
	}
	// 顺序跟着条目顺序走，是确定的。
	if got.Candidates[0].Provider != "b" || got.Candidates[1].Provider != "d" {
		t.Errorf("候选顺序 = %q, %q，期望 b, d", got.Candidates[0].Provider, got.Candidates[1].Provider)
	}
}

func TestSuggestCandidateOrderSameProtocolFirst(t *testing.T) {
	entries := []Entry{
		{Source: SourceModelsDev, Provider: "z", ProviderName: "Z", Model: "m1"},
		{Source: SourceModelsDev, Provider: "y", ProviderName: "Y", Model: "m1"},
	}
	infos := map[string]ProviderInfo{
		"a": {API: "https://a.example.com"},
		"z": {API: "https://z.example.com", Npm: "@ai-sdk/anthropic"},
		"y": {API: "https://y.example.com", Npm: "@ai-sdk/openai-compatible"},
	}
	cat := NewCatalog(SourceModelsDev, testFetchedAt, entries, infos)
	m := cachedManager(cat)

	got := m.Suggest(t.Context(), testQuery(consts.StyleOpenAI, "https://a.example.com", "m1"), policyFor(SourceModelsDev))

	if len(got.Candidates) != 2 {
		t.Fatalf("期望 2 条候选，得到 %d 条", len(got.Candidates))
	}
	if got.Candidates[0].Provider != "y" {
		t.Errorf("第一条候选 = %q，期望同协议的 y", got.Candidates[0].Provider)
	}
	if !got.Candidates[0].SameProtocol {
		t.Error("y 的 SameProtocol 期望 true")
	}
	if got.Candidates[1].Provider != "z" || got.Candidates[1].SameProtocol {
		t.Errorf("第二条 = (%q, same=%v)，期望 (z, false)", got.Candidates[1].Provider, got.Candidates[1].SameProtocol)
	}
}

func TestSuggestCandidatesTruncated(t *testing.T) {
	var entries []Entry
	infos := map[string]ProviderInfo{"a": {API: "https://a.example.com"}}
	for _, id := range []string{"p1", "p2", "p3", "p4", "p5", "p6", "p7"} {
		entries = append(entries, Entry{Source: SourceModelsDev, Provider: id, ProviderName: id, Model: "m1"})
		infos[id] = ProviderInfo{API: "https://" + id + ".example.com"}
	}
	cat := NewCatalog(SourceModelsDev, testFetchedAt, entries, infos)
	m := cachedManager(cat)

	got := m.Suggest(t.Context(), testQuery(consts.StyleOpenAI, "https://a.example.com", "m1"), policyFor(SourceModelsDev))

	if len(got.Candidates) != maxCandidates {
		t.Fatalf("候选数 = %d，期望 %d", len(got.Candidates), maxCandidates)
	}
	var ids []string
	for _, c := range got.Candidates {
		ids = append(ids, c.Provider)
	}
	checkStrings(t, "ids", ids, []string{"p1", "p2", "p3", "p4", "p5"})
}

func TestOrderCandidatesDedup(t *testing.T) {
	in := []Candidate{
		{Source: "s", Provider: "p", Model: "m", SameProtocol: false},
		{Source: "s", Provider: "p", Model: "m", SameProtocol: true},
		// 同一个上游的**不同模型**是两条，不能被当成重复。
		{Source: "s", Provider: "p", Model: "m2"},
	}
	got := orderCandidates(in, "")
	if len(got) != 2 {
		t.Fatalf("去重后 = %d 条，期望 2 条", len(got))
	}
	// 先出现的那条被留下（SameProtocol=false），两者都不在同协议桶里，
	// 所以顺序就是出现顺序。
	if got[0].Model != "m" || got[1].Model != "m2" {
		t.Errorf("顺序 = %q, %q，期望 m, m2", got[0].Model, got[1].Model)
	}
}

func TestOrderCandidatesEmpty(t *testing.T) {
	if got := orderCandidates(nil, ""); got != nil {
		t.Errorf("空输入该返回 nil，得到 %v", got)
	}
}

func TestBaseURLFromConfig(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{`{"base_url":"https://api.deepseek.com"}`, "https://api.deepseek.com"},
		{`{"base_url":"","proxy":""}`, ""},
		{`{}`, ""},
		{``, ""},
		{`not json`, ""},
		// 大小写不同的字段名解不出来。这是有意的：四种协议的配置结构体
		// 用的都是 base_url，多认几种写法只会把"两边不一致"藏起来。
		{`{"BaseURL":"https://api.deepseek.com"}`, ""},
	} {
		if got := baseURLFromConfig(tc.in); got != tc.want {
			t.Errorf("baseURLFromConfig(%q) = %q，期望 %q", tc.in, got, tc.want)
		}
	}
}

func TestSuggestEmptyModel(t *testing.T) {
	m := fullTestManager(t)
	got := m.Suggest(t.Context(), testQuery(consts.StyleAnthropic, "https://api.anthropic.com", ""), policyFor())

	check(t, "Matched", got.Matched, false)
	check(t, "Reason", got.Reason, ReasonNoModelMatch)
}

func TestSuggestUnknownSourceIsSkipped(t *testing.T) {
	m := fullTestManager(t)

	got := m.Suggest(t.Context(), sonnetQuery(), policyFor("no-such-source"))

	if !got.Matched {
		t.Fatalf("不认识的来源该被丢掉、退回默认，得到 reason=%q", got.Reason)
	}
}

func TestSuggestPackageLevelEntry(t *testing.T) {
	setupPolicyDB(t)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	prev := Default()
	defaultManager = fullTestManager(t)
	t.Cleanup(func() { defaultManager = prev })

	got := Suggest(ctx, sonnetQuery())
	requireMatched(t, got)
	check(t, "Source", got.Source, SourceModelsDev)
}

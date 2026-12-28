package modelmeta

import (
	"bytes"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/atopos31/llmio/consts"
)

func TestParseModelsDevCounts(t *testing.T) {
	cat := modelsDevCatalog(t)
	check(t, "cat.Source", cat.Source, SourceModelsDev)
	// 语料里 8 家上游共 11 条模型。数字本身不重要，重要的是它是**精确**的：
	// 少一条说明有条目在解析时被悄悄吞了。
	check(t, "cat.EntryCount", cat.EntryCount, 11)
	if len(cat.entries) != cat.EntryCount {
		t.Errorf("entries 长度 %d 与 EntryCount %d 不一致", len(cat.entries), cat.EntryCount)
	}
}

func TestModelsDevMissingStructuredOutputStaysNil(t *testing.T) {
	cat := modelsDevCatalog(t)
	e := entryOf(t, cat, "deepinfra", "stepfun-ai/Step-3.7-Flash")

	checkPtr(t, "StructuredOutput", e.StructuredOutput, nil)
	// 同一条里 tool_call 是有的，用来对照：不是"整条都没解析出来"。
	checkPtr(t, "ToolCall", e.ToolCall, new(true))
	checkPtr(t, "Image", e.Image, new(true))
}

func TestModelsDevMissingCostKeepsAllPricesNil(t *testing.T) {
	cat := modelsDevCatalog(t)
	e := entryOf(t, cat, "poe", "cerebras/qwen3-32b-cs")

	checkPrices(t, e, nil, nil, nil)
	// limit 块在，但两个数都是 0。这两个 0 是**源自己写的 0**，
	// 与"缺字段"不同，所以它们原样带 0 走（当前只用于候选文案）。
	check(t, "ContextLimit", e.ContextLimit, 0)
	check(t, "OutputLimit", e.OutputLimit, 0)
	// 这条的 modalities.input 只有 text，所以 Image 是**明确的 false**
	// （非 nil）——它和上面那种 nil 是两回事，这条断言把两者分开了。
	checkPtr(t, "e.Image", e.Image, new(false))
}

func TestModelsDevImageFromModalities(t *testing.T) {
	cat := modelsDevCatalog(t)
	if !value(t, entryOf(t, cat, "anthropic", "claude-sonnet-4-5").Image) {
		t.Error("claude-sonnet-4-5 的 Image 期望 true")
	}
	if value(t, entryOf(t, cat, "poe", "cerebras/qwen3-32b-cs").Image) {
		t.Error("poe/cerebras 的 Image 期望 false")
	}
}

func TestModelsDevMissingModalitiesStaysNil(t *testing.T) {
	payload := `{
		"acme": {
			"id": "acme", "name": "Acme",
			"models": {"m1": {"tool_call": true}}
		}
	}`
	raw := decodeFixture[modelsDevProvider](t, []byte(payload))
	cat := parseModelsDev(raw, testFetchedAt)
	e := entryOf(t, cat, "acme", "m1")

	checkPtr(t, "Image", e.Image, nil)
	checkPtr(t, "StructuredOutput", e.StructuredOutput, nil)
	checkPrices(t, e, nil, nil, nil)
	check(t, "ContextLimit", e.ContextLimit, 0)
	check(t, "OutputLimit", e.OutputLimit, 0)
}

func TestModelsDevReasoningAndPDFCapabilities(t *testing.T) {
	cat := modelsDevCatalog(t)

	opus := entryOf(t, cat, "anthropic", "claude-opus-4-5")
	checkPtr(t, "opus.Reasoning", opus.Reasoning, new(true))
	checkPtr(t, "opus.PDF", opus.PDF, new(true))
	checkStrings(t, "opus.ReasoningEfforts", opus.ReasoningEfforts, []string{"low", "medium", "high"})
	check(t, "opus.DefaultReasoningEffort", opus.DefaultReasoningEffort, "")

	// 只有 budget_tokens / toggle，没有 effort 支持等级：不能猜出一个等级列表。
	sonnet := entryOf(t, cat, "anthropic", "claude-sonnet-4-5")
	if sonnet.ReasoningEfforts != nil {
		t.Errorf("claude-sonnet-4-5 ReasoningEfforts = %v，期望 nil", sonnet.ReasoningEfforts)
	}
	checkPtr(t, "sonnet.PDF", sonnet.PDF, new(true))
	checkPtr(t, "sonnet.Reasoning", sonnet.Reasoning, new(true))

	gpt := entryOf(t, cat, "openai", "gpt-5.4")
	checkStrings(t, "gpt.ReasoningEfforts", gpt.ReasoningEfforts, []string{"none", "low", "medium", "high", "xhigh"})

	// modalities 存在但不含 pdf 是明确的 false，不是 nil。
	step := entryOf(t, cat, "deepinfra", "stepfun-ai/Step-3.7-Flash")
	checkPtr(t, "step.PDF", step.PDF, new(false))
	if step.ReasoningEfforts != nil {
		t.Errorf("Step-3.7-Flash ReasoningEfforts = %v，空 reasoning_options 不应产出等级", step.ReasoningEfforts)
	}

	qiniu := entryOf(t, cat, "qiniu-ai", "gemini-2.0-flash")
	checkPtr(t, "qiniu.Reasoning", qiniu.Reasoning, new(false))
	checkPtr(t, "qiniu.PDF", qiniu.PDF, new(false))
}

func TestModelsDevMalformedNewFieldsDoNotBreakCatalog(t *testing.T) {
	payload := `{
		"acme": {
			"id": "acme", "name": "Acme",
			"models": {
				"good": {
					"tool_call": true,
					"reasoning": true,
					"modalities": {"input": ["text", "pdf"]},
					"reasoning_options": [
						{"type": "effort", "values": ["low", "high"], "default": "low"}
					]
				},
				"bad_types": {
					"tool_call": true,
					"reasoning": "yes",
					"modalities": {"input": ["text", "pdf"]},
					"reasoning_options": {"type": "effort"},
					"reasoning_efforts": "low",
					"default_reasoning_effort": 123
				},
				"plain": {"tool_call": true}
			}
		}
	}`
	raw := decodeFixture[modelsDevProvider](t, []byte(payload))
	cat := parseModelsDev(raw, testFetchedAt)
	if cat.EntryCount != 3 {
		t.Fatalf("EntryCount = %d，新字段类型异常不该让已有目录丢条目", cat.EntryCount)
	}

	good := entryOf(t, cat, "acme", "good")
	checkPtr(t, "good.Reasoning", good.Reasoning, new(true))
	checkPtr(t, "good.PDF", good.PDF, new(true))
	checkPtr(t, "good.ToolCall", good.ToolCall, new(true))
	checkStrings(t, "good.ReasoningEfforts", good.ReasoningEfforts, []string{"low", "high"})
	check(t, "good.DefaultReasoningEffort", good.DefaultReasoningEffort, "low")

	bad := entryOf(t, cat, "acme", "bad_types")
	if bad.Reasoning != nil || bad.ReasoningEfforts != nil || bad.DefaultReasoningEffort != "" {
		t.Errorf("类型异常的 reasoning 字段必须按未知处理：reasoning=%v efforts=%v default=%q",
			bad.Reasoning, bad.ReasoningEfforts, bad.DefaultReasoningEffort)
	}
	checkPtr(t, "bad.ToolCall", bad.ToolCall, new(true))
	checkPtr(t, "bad.PDF", bad.PDF, new(true))

	plain := entryOf(t, cat, "acme", "plain")
	if plain.Reasoning != nil || plain.PDF != nil || plain.ReasoningEfforts != nil || plain.DefaultReasoningEffort != "" {
		t.Error("源里缺失的新字段应保持未知（nil / 空），不能折成 false")
	}
}

func TestModelsDevPricesAndLimits(t *testing.T) {
	cat := modelsDevCatalog(t)
	e := entryOf(t, cat, "openai", "gpt-5.4")

	checkPrices(t, e, new(2.5), new(0.25), new(15.0))
	// models.dev 的价格口径就是"每百万 token 美元"，不做任何换算。
	// 与 LiteLLM 那边（每 token，要乘 1e6）是两个单位，混了就是 100 万倍的错。
	check(t, "Currency", e.Currency, CurrencyUSD)
	check(t, "ContextLimit", e.ContextLimit, 1050000)
	check(t, "OutputLimit", e.OutputLimit, 128000)
}

func TestModelsDevProviderIndexes(t *testing.T) {
	cat := modelsDevCatalog(t)

	for raw, want := range map[string]string{
		"https://api.deepseek.com":     "deepseek",
		"https://openrouter.ai/api/v1": "openrouter",
		"https://api.qnaigc.com/v1":    "qiniu-ai",
		"https://api.poe.com/v1":       "poe",
	} {
		got, ok := cat.providerByURL[normalizeURL(raw)]
		if !ok {
			t.Errorf("providerByURL 里没有 %s", raw)
			continue
		}
		if got != want {
			t.Errorf("providerByURL[%s] = %q，期望 %q", raw, got, want)
		}
	}

	for host, want := range map[string]string{
		"api.deepseek.com": "deepseek",
		"api.qnaigc.com":   "qiniu-ai",
		"openrouter.ai":    "openrouter",
	} {
		if got := cat.providerByHost[host]; got != want {
			t.Errorf("providerByHost[%s] = %q，期望 %q", host, got, want)
		}
	}

	// 官方上游的 api 是空的：两张表里都不该有它们。这不是遗漏，
	// 是源的真实形态，对齐得靠 hostAliases。
	for _, host := range []string{"api.anthropic.com", "api.openai.com", "generativelanguage.googleapis.com"} {
		if got, ok := cat.providerByHost[host]; ok {
			t.Errorf("providerByHost[%s] = %q，源里这几家的 api 为空，不该有索引", host, got)
		}
	}
}

func TestModelsDevProviderStyleFromNpm(t *testing.T) {
	cat := modelsDevCatalog(t)

	if got := cat.providerStyle["qiniu-ai"]; got != consts.StyleOpenAI {
		t.Errorf("qiniu-ai 的风格 = %q，期望 %q", got, consts.StyleOpenAI)
	}
	if got := cat.providerStyle["anthropic"]; got != consts.StyleAnthropic {
		t.Errorf("anthropic 的风格 = %q，期望 %q", got, consts.StyleAnthropic)
	}
	if got := cat.providerStyle["google"]; got != consts.StyleGemini {
		t.Errorf("google 的风格 = %q，期望 %q", got, consts.StyleGemini)
	}
	// 折不出来的包名留空**且不留键**。留一个空串键会让"有没有风格"
	// 这个判断从"键在不在"变成"值空不空"，两处写法迟早会不一致。
	if got, ok := cat.providerStyle["openrouter"]; ok {
		t.Errorf("openrouter 的风格 = %q，包名不认得，期望没有这个键", got)
	}
}

func TestModelsDevProviderName(t *testing.T) {
	cat := modelsDevCatalog(t)
	if got := cat.providerName("qiniu-ai"); got != "Qiniu" {
		t.Errorf("providerName(qiniu-ai) = %q，期望 Qiniu", got)
	}
	// 没有显示名时用 id 顶。提示文案里必须写出"是哪个上游"，
	// 空字符串会让那句话读不通。
	if got := cat.providerName("no-such-provider"); got != "no-such-provider" {
		t.Errorf("providerName(未知) = %q，期望回落成 id", got)
	}
}

func TestModelsDevStatus(t *testing.T) {
	cat := modelsDevCatalog(t)
	if got := entryOf(t, cat, "deepseek", "deepseek-v4-flash-vision-exp").Status; got != "deprecated" {
		t.Errorf("Status = %q，期望 deprecated", got)
	}
	if got := entryOf(t, cat, "deepseek", "deepseek-flash").Status; got != "" {
		t.Errorf("Status = %q，期望空串", got)
	}
}

func TestParseModelsDevDeterministic(t *testing.T) {
	raw := decodeFixture[modelsDevProvider](t, readFixture(t, fixtureModelsDev))
	first := parseModelsDev(raw, testFetchedAt)
	for i := 0; i < 8; i++ {
		again := parseModelsDev(raw, testFetchedAt)
		if !reflect.DeepEqual(first.entries, again.entries) {
			t.Fatalf("第 %d 次解析的条目顺序与第一次不同", i+1)
		}
	}
	// 排序的另一个可见后果：反过来也能查。语料里 "deepseek-flash" 排在
	// "deepseek-v4-flash-vision-exp" 前面，两者都在同一个上游下。
	if !hasEntry(first, "deepseek", "deepseek-flash") || !hasEntry(first, "deepseek", "deepseek-v4-flash-vision-exp") {
		t.Error("deepseek 的两条都该在索引里")
	}
}

func TestModelsDevFetch(t *testing.T) {
	cat := fetchSample(t, SourceModelsDev, readFixture(t, fixtureModelsDev), modelsDevURL, fetchTotalTimeout, 11)
	// Fetch 里的时间戳是**抓取那一刻**，缓存新鲜度全靠它。
	if time.Since(cat.FetchedAt) > time.Minute {
		t.Errorf("FetchedAt = %v，期望接近现在", cat.FetchedAt)
	}
}

func TestModelsDevTieredPricingReferenceOnly(t *testing.T) {
	cat := modelsDevCatalog(t)
	gpt := entryOf(t, cat, "openai", "gpt-5.4")
	check(t, "gpt.PriceReferenceOnly", gpt.PriceReferenceOnly, true)
	// 基础三档价仍保留给用户核对。
	checkPrices(t, gpt, new(2.5), new(0.25), new(15.0))
	// 反例：普通价格（哪怕带 cache_write）不是阶梯定价。
	if entryOf(t, cat, "anthropic", "claude-sonnet-4-5").PriceReferenceOnly {
		t.Error("claude-sonnet-4-5 价格不是阶梯，PriceReferenceOnly 期望 false")
	}

	cases := []struct {
		name string
		cost string
		want bool
	}{
		{
			name: "tiers 非空",
			cost: `{"input":1,"output":2,"tiers":[{"input":3}]}`,
			want: true,
		},
		{
			name: "context_over_200k 非空",
			cost: `{"input":1,"output":2,"context_over_200k":{"input":3}}`,
			want: true,
		},
		{
			name: "tiers 为空数组不算",
			cost: `{"input":1,"output":2,"tiers":[]}`,
			want: false,
		},
		{
			name: "context_over_200k 为 null 不算",
			cost: `{"input":1,"output":2,"context_over_200k":null}`,
			want: false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			payload := `{"acme":{"id":"acme","name":"Acme","models":{"m1":{"cost":` + tc.cost + `}}}}`
			raw := decodeFixture[modelsDevProvider](t, []byte(payload))
			e := entryOf(t, parseModelsDev(raw, testFetchedAt), "acme", "m1")
			check(t, "PriceReferenceOnly", e.PriceReferenceOnly, tc.want)
		})
	}
}

func TestModelsDevFreeAndMissingSinglePrice(t *testing.T) {
	payload := `{
		"acme": {
			"id": "acme", "name": "Acme",
			"models": {
				"free": {"cost": {"input": 0, "output": 0, "cache_read": 0}},
				"partial": {"cost": {"input": 1.5}},
				"missing_output": {"cost": {"cache_read": 0.1}}
			}
		}
	}`
	raw := decodeFixture[modelsDevProvider](t, []byte(payload))
	cat := parseModelsDev(raw, testFetchedAt)

	free := entryOf(t, cat, "acme", "free")
	checkPrices(t, free, new(0.0), new(0.0), new(0.0))
	check(t, "free.PriceReferenceOnly", free.PriceReferenceOnly, false)

	partial := entryOf(t, cat, "acme", "partial")
	checkPrices(t, partial, new(1.5), nil, nil)
	check(t, "partial.PriceReferenceOnly", partial.PriceReferenceOnly, false)

	missing := entryOf(t, cat, "acme", "missing_output")
	checkPtr(t, "missing.InputPrice", missing.InputPrice, nil)
	checkPtr(t, "missing.OutputPrice", missing.OutputPrice, nil)
	checkPtr(t, "missing.CacheReadPrice", missing.CacheReadPrice, new(0.1))
}

func TestModelsDevFetchErrors(t *testing.T) {
	checkFetchErrors(t, SourceModelsDev, 503, "{}", "not json", errors.New("boom"))
}

func TestModelsDevRefreshFailureKeepsStaleCatalog(t *testing.T) {
	stale := modelsDevCatalog(t)
	stale.FetchedAt = testFetchedAt.Add(-72 * time.Hour)
	checkFailedRefresh(t, stale, bytes.Repeat([]byte(" "), maxResponseBytes+1), errResponseTooLarge)
}

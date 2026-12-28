package modelmeta

import (
	"bytes"
	"encoding/json"
	"errors"
	"math"
	"testing"
	"time"
)

func TestParseLiteLLMCounts(t *testing.T) {
	cat := liteLLMCatalog(t)
	check(t, "cat.Source", cat.Source, SourceLiteLLM)
	// 语料 10 个键 - sample_spec - fallback_generalizations - 2 条 embedding = 6。
	check(t, "cat.EntryCount", cat.EntryCount, 6)
	// LiteLLM 没有上游显示名，ProviderName 用 id 顶——提示文案里那句
	// "数据源在「X」下"必须有东西可填。
	for _, e := range cat.entries {
		if e.ProviderName != e.Provider {
			t.Errorf("%s 的 ProviderName = %q，期望与 Provider 相同", e.Model, e.ProviderName)
		}
		check(t, e.Model+" Currency", e.Currency, CurrencyUSD)
	}
}

func TestLiteLLMSkipsNonChatModes(t *testing.T) {
	cat := liteLLMCatalog(t)
	for _, e := range cat.entries {
		if e.Provider != "together_ai" {
			continue
		}
		t.Errorf("together_ai 的两条都是 embedding，不该进索引：%s", e.Model)
	}
	if hasEntry(cat, "together_ai", "together_ai/baai/bge-base-en-v1.5") ||
		hasEntry(cat, "together_ai", "together_ai/BAAI/bge-base-en-v1.5") {
		t.Error("embedding 条目被收进来了")
	}
}

func TestLiteLLMSkipsNonModelKeys(t *testing.T) {
	cat := liteLLMCatalog(t)
	for _, e := range cat.entries {
		if e.Model == "sample_spec" || e.Model == "fallback_generalizations" {
			t.Errorf("非模型键进了索引：%s", e.Model)
		}
		// sample_spec 的 litellm_provider 是一句说明文字。它要是漏进来，
		// 上游对齐会被一个不存在的上游名污染。
		if e.Provider == "one of https://docs.litellm.ai/docs/providers" {
			t.Error("sample_spec 的说明字符串被当成了上游 id")
		}
	}
}

func TestLiteLLMStructuredOutputUsesResponseSchema(t *testing.T) {
	cat := liteLLMCatalog(t)
	e := entryOf(t, cat, "anthropic", "claude-sonnet-4-5")
	checkPtr(t, "StructuredOutput", e.StructuredOutput, new(true))
	checkPtr(t, "ToolCall", e.ToolCall, new(true))
	checkPtr(t, "Image", e.Image, new(true))
}

func TestLiteLLMIgnoresNativeStructuredOutput(t *testing.T) {
	payload := `{
		"acme/m1": {
			"mode": "chat", "litellm_provider": "acme",
			"supports_native_structured_output": true
		},
		"acme/m2": {
			"mode": "chat", "litellm_provider": "acme",
			"supports_response_schema": false
		}
	}`
	cat := parseLiteLLMPayload(t, payload)

	if e := entryOf(t, cat, "acme", "acme/m1"); e.StructuredOutput != nil {
		t.Errorf("StructuredOutput = %v，supports_native_structured_output 不该被读", *e.StructuredOutput)
	}
	// 明确写了 false 的要保住 false（非 nil）——这是三态里的第三态。
	e := entryOf(t, cat, "acme", "acme/m2")
	checkPtr(t, "e.StructuredOutput", e.StructuredOutput, new(false))
}

func TestLiteLLMCostsScaledToPerMillion(t *testing.T) {
	cat := liteLLMCatalog(t)
	e := entryOf(t, cat, "anthropic", "claude-sonnet-4-5")

	checkPrices(t, e, new(3.0), new(0.3), new(15.0))
	check(t, "ContextLimit", e.ContextLimit, 1000000)
	check(t, "OutputLimit", e.OutputLimit, 64000)
}

func TestLiteLLMMissingFieldsStayNil(t *testing.T) {
	cat := liteLLMCatalog(t)
	e := entryOf(t, cat, "zai", "zai/glm-5")

	checkPtr(t, "StructuredOutput", e.StructuredOutput, nil)
	checkPtr(t, "Image", e.Image, nil)
	checkPtr(t, "ToolCall", e.ToolCall, new(true))
	checkPtr(t, "InputPrice", e.InputPrice, new(1.0))
	checkPtr(t, "OutputPrice", e.OutputPrice, new(3.2))
}

func TestLiteLLMReasoningAndPDFCapabilities(t *testing.T) {
	cat := liteLLMCatalog(t)

	sonnet := entryOf(t, cat, "anthropic", "claude-sonnet-4-5")
	checkPtr(t, "sonnet.Reasoning", sonnet.Reasoning, new(true))
	checkPtr(t, "sonnet.PDF", sonnet.PDF, new(true))
	if sonnet.ReasoningEfforts != nil || sonnet.DefaultReasoningEffort != "" {
		t.Errorf("源未给出等级/默认值时不应猜测：efforts=%v default=%q",
			sonnet.ReasoningEfforts, sonnet.DefaultReasoningEffort)
	}

	// 字段缺失保持 nil，不能折成 false。
	deepseek := entryOf(t, cat, "deepseek", "deepseek-chat")
	checkPtr(t, "deepseek.Reasoning", deepseek.Reasoning, nil)
	checkPtr(t, "deepseek.PDF", deepseek.PDF, nil)

	// 只有 supports_reasoning，没有 supports_pdf_input。
	zai := entryOf(t, cat, "zai", "zai/glm-5")
	checkPtr(t, "zai.Reasoning", zai.Reasoning, new(true))
	checkPtr(t, "zai.PDF", zai.PDF, nil)
}

func TestLiteLLMReasoningExplicitLevelsAndBadTypes(t *testing.T) {
	payload := `{
		"acme/m1": {
			"mode": "chat", "litellm_provider": "acme",
			"supports_function_calling": true,
			"supports_reasoning": false,
			"supports_pdf_input": true,
			"reasoning_efforts": ["low", "high"],
			"default_reasoning_effort": "low"
		},
		"acme/bad": {
			"mode": "chat", "litellm_provider": "acme",
			"supports_vision": true,
			"supports_reasoning": "yes",
			"supports_pdf_input": {"x": 1},
			"reasoning_efforts": "low",
			"default_reasoning_effort": 123
		},
		"acme/supported": {
			"mode": "chat", "litellm_provider": "acme",
			"supported_reasoning_efforts": ["minimal", "medium"],
			"default_reasoning_effort": "medium"
		}
	}`
	cat := parseLiteLLMPayload(t, payload)
	if cat.EntryCount != 3 {
		t.Fatalf("EntryCount = %d，新增字段类型异常不该跳过条目", cat.EntryCount)
	}

	m1 := entryOf(t, cat, "acme", "acme/m1")
	checkPtr(t, "m1.Reasoning", m1.Reasoning, new(false))
	checkPtr(t, "m1.PDF", m1.PDF, new(true))
	checkStrings(t, "m1.ReasoningEfforts", m1.ReasoningEfforts, []string{"low", "high"})
	check(t, "m1.DefaultReasoningEffort", m1.DefaultReasoningEffort, "low")
	checkPtr(t, "m1.ToolCall", m1.ToolCall, new(true))

	bad := entryOf(t, cat, "acme", "acme/bad")
	if bad.Reasoning != nil || bad.PDF != nil || bad.ReasoningEfforts != nil || bad.DefaultReasoningEffort != "" {
		t.Errorf("类型异常的新字段应按未知处理：reasoning=%v pdf=%v efforts=%v default=%q",
			bad.Reasoning, bad.PDF, bad.ReasoningEfforts, bad.DefaultReasoningEffort)
	}
	checkPtr(t, "bad.Image", bad.Image, new(true))

	supported := entryOf(t, cat, "acme", "acme/supported")
	checkStrings(t, "supported.ReasoningEfforts", supported.ReasoningEfforts, []string{"minimal", "medium"})
	check(t, "supported.DefaultReasoningEffort", supported.DefaultReasoningEffort, "medium")
}

func TestLiteLLMStatus(t *testing.T) {
	cat := liteLLMCatalog(t)
	// 有 deprecation_date 就是 deprecated，**不拿它跟今天比**：
	// 比日期会让同一个模型今年给建议、明年不给，测试也就钉不住。
	if got := entryOf(t, cat, "anthropic", "claude-sonnet-4-5").Status; got != "deprecated" {
		t.Errorf("Status = %q，期望 deprecated（语料里 deprecation_date=2026-11-30，晚于今天也一样）", got)
	}
	if got := entryOf(t, cat, "anthropic", "claude-opus-4-5-20251101").Status; got != "" {
		t.Errorf("Status = %q，期望空串", got)
	}
}

func TestLiteLLMNamespaceAlias(t *testing.T) {
	cat := liteLLMCatalog(t)

	idx, rule, ok := cat.lookupInProvider("zai", "glm-5")
	if !ok {
		t.Fatal("zai/glm-5 该按尾名别名命中")
	}
	// 报告 id_prefix 而不是 exact：这一格是别名，说 exact 是在撒谎，
	// 而 match_rule 就是给用户判断可信度用的。
	if rule != RuleIDPrefix {
		t.Errorf("rule = %q，期望 %q", rule, RuleIDPrefix)
	}
	if got := cat.entries[idx].Model; got != "zai/glm-5" {
		t.Errorf("命中的模型 = %q，期望源里的全名 zai/glm-5", got)
	}

	// 全名也照样能命中，而且**报的是 exact**——别名不该顶掉真身。
	if _, rule, ok := cat.lookupInProvider("zai", "zai/glm-5"); !ok || rule != RuleExact {
		t.Errorf("全名查找 = (%q, %v)，期望 (exact, true)", rule, ok)
	}
}

func TestLiteLLMFullNameWinsOverAlias(t *testing.T) {
	cat := liteLLMCatalog(t)

	idx, rule, ok := cat.lookupInProvider("deepseek", "deepseek-chat")
	if !ok {
		t.Fatal("deepseek-chat 该命中")
	}
	if rule != RuleExact {
		t.Errorf("rule = %q，期望 exact", rule)
	}
	if got := cat.entries[idx].Model; got != "deepseek-chat" {
		t.Errorf("命中的模型 = %q，期望 deepseek-chat", got)
	}
}

func TestLiteLLMCaseDuplicateKeys(t *testing.T) {
	payload := `{
		"acme/BAAI/m1": {"mode": "chat", "litellm_provider": "acme", "input_cost_per_token": 1e-06},
		"acme/baai/m1": {"mode": "chat", "litellm_provider": "acme", "input_cost_per_token": 9e-06}
	}`
	raw := decodeFixture[json.RawMessage](t, []byte(payload))

	// 尾名别名把两条压到同一个键上，先写进去的赢。跑多次必须给同一个答案。
	var firstModel string
	var firstPrice float64
	for i := 0; i < 8; i++ {
		cat := parseLiteLLM(raw, testFetchedAt)
		idx, _, ok := cat.lookupInProvider("acme", "m1")
		if !ok {
			t.Fatal("m1 该按尾名命中")
		}
		model := cat.entries[idx].Model
		price := value(t, cat.entries[idx].InputPrice)
		if i == 0 {
			firstModel, firstPrice = model, price
			continue
		}
		if model != firstModel || price != firstPrice {
			t.Fatalf("第 %d 次命中的是 %s(%v)，第一次是 %s(%v)", i+1, model, price, firstModel, firstPrice)
		}
	}
	// 排序是字节序：大写 B(0x42) 在小写 b(0x62) 前，所以 BAAI 那条赢。
	if firstModel != "acme/BAAI/m1" {
		t.Errorf("命中 %q，期望 acme/BAAI/m1", firstModel)
	}
	if firstPrice != 1 {
		t.Errorf("价格 = %v，期望 1（即语料里的 1e-06）", firstPrice)
	}
}

func TestLiteLLMBrokenEntryDoesNotKillTheRest(t *testing.T) {
	payload := `{
		"acme/broken": "this is not an object",
		"acme/m1": {"mode": "chat", "litellm_provider": "acme", "supports_function_calling": true}
	}`
	cat := parseLiteLLMPayload(t, payload)

	if cat.EntryCount != 1 {
		t.Fatalf("EntryCount = %d，期望 1", cat.EntryCount)
	}
	if !value(t, entryOf(t, cat, "acme", "acme/m1").ToolCall) {
		t.Error("好条目该照常解析")
	}
}

func TestLiteLLMNoProviderSkipped(t *testing.T) {
	payload := `{
		"m1": {"mode": "chat", "supports_function_calling": true}
	}`
	if cat := parseLiteLLMPayload(t, payload); cat.EntryCount != 0 {
		t.Errorf("EntryCount = %d，期望 0", cat.EntryCount)
	}
}

func parseLiteLLMPayload(t *testing.T, payload string) *Catalog {
	t.Helper()
	raw := decodeFixture[json.RawMessage](t, []byte(payload))
	return parseLiteLLM(raw, testFetchedAt)
}

func TestLiteLLMContextTierPricingReferenceOnly(t *testing.T) {
	cat := liteLLMCatalog(t)
	sonnet := entryOf(t, cat, "anthropic", "claude-sonnet-4-5")
	check(t, "sonnet.PriceReferenceOnly", sonnet.PriceReferenceOnly, true)
	checkPrices(t, sonnet, new(3.0), new(0.3), new(15.0))

	// 反例：opus 只有 batch 变体与缓存写费用（cache_creation_*），不是上下文阶梯。
	if entryOf(t, cat, "anthropic", "claude-opus-4-5-20251101").PriceReferenceOnly {
		t.Error("claude-opus 仅 batch / 缓存写费用，PriceReferenceOnly 期望 false")
	}
	// gemini 只有 batch / flex / priority / 音频 / 缓存 batch 字段，没有上下文阶梯。
	if entryOf(t, cat, "gemini", "gemini/gemini-2.5-flash").PriceReferenceOnly {
		t.Error("gemini-2.5-flash 没有上下文阶梯键，PriceReferenceOnly 期望 false")
	}
	// deepseek-chat 带 cache_hit 字段但不是阶梯。
	if entryOf(t, cat, "deepseek", "deepseek/deepseek-chat").PriceReferenceOnly {
		t.Error("deepseek/deepseek-chat PriceReferenceOnly 期望 false")
	}

	cases := []struct {
		name  string
		extra string
		want  bool
	}{
		{
			name:  "输入上下文阶梯",
			extra: `"input_cost_per_token_above_200k_tokens": 2e-6`,
			want:  true,
		},
		{
			name:  "输出上下文阶梯",
			extra: `"output_cost_per_token_above_200k_tokens": 2e-6`,
			want:  true,
		},
		{
			name:  "缓存读上下文阶梯",
			extra: `"cache_read_input_token_cost_above_200k_tokens": 2e-7`,
			want:  true,
		},
		{
			name:  "仅 batch 定价不算",
			extra: `"input_cost_per_token_batches": 1e-6, "output_cost_per_token_batches": 1e-6, "cache_read_input_token_cost_batches": 1e-7`,
			want:  false,
		},
		{
			name:  "仅缓存写上下文阶梯不算",
			extra: `"cache_creation_input_token_cost_above_200k_tokens": 7.5e-6, "cache_creation_input_token_cost_batches": 1.8e-6`,
			want:  false,
		},
		{
			name:  "仅 cache_hit 不算",
			extra: `"input_cost_per_token_cache_hit": 2e-7`,
			want:  false,
		},
		{
			name:  "仅有上下文阶梯的 batch 变体不算基础阶梯",
			extra: `"input_cost_per_token_above_200k_tokens_batches": 2e-6, "output_cost_per_token_above_200k_tokens_batches": 3e-6, "cache_read_input_token_cost_above_200k_tokens_batches": 2e-7`,
			want:  false,
		},
		{
			name:  "值里出现 _above_ 但键不是阶梯不算",
			extra: `"source": "https://example.com/pricing_above_200k_tokens"`,
			want:  false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			payload := `{"acme/m1":{"mode":"chat","litellm_provider":"acme","input_cost_per_token":1e-6,` + tc.extra + `}}`
			e := entryOf(t, parseLiteLLMPayload(t, payload), "acme", "acme/m1")
			check(t, "PriceReferenceOnly", e.PriceReferenceOnly, tc.want)
		})
	}
}

func TestLiteLLMCacheReadFallback(t *testing.T) {
	payload := `{
		"acme/fallback": {
			"mode": "chat", "litellm_provider": "acme",
			"input_cost_per_token": 1e-6,
			"input_cost_per_token_cache_hit": 2e-7
		},
		"acme/explicit-zero": {
			"mode": "chat", "litellm_provider": "acme",
			"input_cost_per_token": 1e-6,
			"cache_read_input_token_cost": 0,
			"input_cost_per_token_cache_hit": 2e-7
		},
		"acme/no-cache": {
			"mode": "chat", "litellm_provider": "acme",
			"input_cost_per_token": 1e-6
		}
	}`
	cat := parseLiteLLMPayload(t, payload)

	fallback := entryOf(t, cat, "acme", "acme/fallback")
	checkPtr(t, "fallback.CacheReadPrice", fallback.CacheReadPrice, new(0.2))
	check(t, "fallback.PriceReferenceOnly", fallback.PriceReferenceOnly, false)

	zero := entryOf(t, cat, "acme", "acme/explicit-zero")
	if zero.CacheReadPrice == nil {
		t.Fatal("explicit-zero CacheReadPrice 期望非 nil 的 0")
	}
	if *zero.CacheReadPrice != 0 {
		t.Errorf("explicit-zero CacheReadPrice = %v，显式 0 不能被 cache_hit 覆盖", *zero.CacheReadPrice)
	}

	missing := entryOf(t, cat, "acme", "acme/no-cache")
	checkPtr(t, "missing.CacheReadPrice", missing.CacheReadPrice, nil)
}

func TestLiteLLMFreeAndMissingSinglePrice(t *testing.T) {
	payload := `{
		"acme/free": {
			"mode": "chat", "litellm_provider": "acme",
			"input_cost_per_token": 0,
			"output_cost_per_token": 0,
			"cache_read_input_token_cost": 0
		},
		"acme/partial": {
			"mode": "chat", "litellm_provider": "acme",
			"input_cost_per_token": 1e-6
		}
	}`
	cat := parseLiteLLMPayload(t, payload)

	free := entryOf(t, cat, "acme", "acme/free")
	checkPrices(t, free, new(0.0), new(0.0), new(0.0))
	check(t, "free.PriceReferenceOnly", free.PriceReferenceOnly, false)

	partial := entryOf(t, cat, "acme", "acme/partial")
	checkPrices(t, partial, new(1.0), nil, nil)
	check(t, "partial.PriceReferenceOnly", partial.PriceReferenceOnly, false)
}

func TestScaleCostNil(t *testing.T) {
	if got := scaleCost(nil); got != nil {
		t.Errorf("scaleCost(nil) = %v，期望 nil", *got)
	}
	zero := 0.0
	if got := scaleCost(&zero); got == nil {
		t.Fatal("0 要保住 0，不能折成 nil")
	} else if *got != 0 {
		t.Errorf("scaleCost(0) = %v，期望 0", *got)
	}
}

func TestScaleCostBoundaries(t *testing.T) {
	cases := []struct {
		name string
		in   float64
		want *float64
	}{
		{name: "正常六位", in: 3.2e-6, want: new(3.2)},
		{name: "显式零", in: 0, want: new(0.0)},
		{name: "负数", in: -1e-6, want: nil},
		{name: "NaN", in: math.NaN(), want: nil},
		{name: "正无穷", in: math.Inf(1), want: nil},
		{name: "负无穷", in: math.Inf(-1), want: nil},
		{name: "乘法溢出", in: 1e308, want: nil},
		{name: "正数舍入到零", in: 1e-15, want: nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			checkPtr(t, "scaleCost", scaleCost(&tc.in), tc.want)
		})
	}
}

func TestLiteLLMFetch(t *testing.T) {
	cat := fetchSample(t, SourceLiteLLM, readFixture(t, fixtureLiteLLM), liteLLMURL, fetchTotalTimeout, 6)
	// LiteLLM 没有 models.dev 那种上游 api 字段，两张对齐索引必须为空——
	// 它的上游对齐只能靠静态别名表与类型兜底。
	check(t, "len(cat.providerByURL)", len(cat.providerByURL), 0)
	check(t, "len(cat.providerByHost)", len(cat.providerByHost), 0)
}

func TestLiteLLMFetchErrors(t *testing.T) {
	checkFetchErrors(t, SourceLiteLLM, 404, "{}", "not json", errors.New("boom"))
}

func TestLiteLLMRefreshFailureKeepsStaleCatalog(t *testing.T) {
	stale := liteLLMCatalog(t)
	stale.FetchedAt = testFetchedAt.Add(-72 * time.Hour)
	checkFailedRefresh(t, stale, bytes.Repeat([]byte(" "), maxResponseBytes+1), errResponseTooLarge)
}

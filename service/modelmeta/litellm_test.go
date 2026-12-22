package modelmeta

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"math"
	"reflect"
	"testing"
	"time"
)

// 这一组钉的是 LiteLLM 解析器。它比 models.dev 那边多两处独有的坑：
// 价格是"每 token"（要乘 1e6）、键带 `<上游>/` 命名空间（要做尾名别名），
// 外加一个字段名陷阱（§2.2）。

func TestParseLiteLLMCounts(t *testing.T) {
	cat := liteLLMCatalog(t)
	if cat.Source != SourceLiteLLM {
		t.Errorf("Source = %q，期望 %q", cat.Source, SourceLiteLLM)
	}
	// 语料 10 个键 - sample_spec - fallback_generalizations - 2 条 embedding = 6。
	if cat.EntryCount != 6 {
		t.Errorf("EntryCount = %d，期望 6", cat.EntryCount)
	}
	// LiteLLM 没有上游显示名，ProviderName 用 id 顶——提示文案里那句
	// "数据源在「X」下"必须有东西可填。
	for _, e := range cat.entries {
		if e.ProviderName != e.Provider {
			t.Errorf("%s 的 ProviderName = %q，期望与 Provider 相同", e.Model, e.ProviderName)
		}
		if e.Currency != CurrencyUSD {
			t.Errorf("%s 的 Currency = %q，期望 %q", e.Model, e.Currency, CurrencyUSD)
		}
	}
}

// TestLiteLLMSkipsNonChatModes：这个文件里有 19 种 mode，embedding 有 151 条、
// image_generation 有 408 条。llmio 是对话代理，嵌入条目的能力字段与价格
// 与对话不是一回事，混进来只会污染建议。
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

// TestLiteLLMSkipsNonModelKeys：顶层有两个与模型条目**共用命名空间**的键——
// sample_spec 是字段说明占位符（值里 mode 是"one of: chat, embedding, ..."），
// fallback_generalizations 是正则规则表。逐条解码是为了能跳过它们而不整包失败。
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

// TestLiteLLMStructuredOutputUsesResponseSchema 钉的是字段名陷阱。
//
// 正确的字段是 supports_response_schema；supports_structured_output 在这个
// 文件里 0/4480 条。映射错了不会报错，只会静默 0 填充——所有模型的
// 结构化输出建议都变成"源没提供"，一行日志都不会有。
func TestLiteLLMStructuredOutputUsesResponseSchema(t *testing.T) {
	cat := liteLLMCatalog(t)
	e := entryOf(t, cat, "anthropic", "claude-sonnet-4-5")
	if got := boolValue(t, e.StructuredOutput); !got {
		t.Error("StructuredOutput 期望 true（来自 supports_response_schema）")
	}
	if got := boolValue(t, e.ToolCall); !got {
		t.Error("ToolCall 期望 true")
	}
	if got := boolValue(t, e.Image); !got {
		t.Error("Image 期望 true（supports_vision）")
	}
}

// TestLiteLLMIgnoresNativeStructuredOutput：即使只有一个"看起来更对"的
// 字段在，也不能读它。这条用一个最小载荷单独钉住——语料里两条字段总是同时
// 出现，光看语料分不出解析器读的是哪一个。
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
	var raw map[string]json.RawMessage
	if err := json.Unmarshal([]byte(payload), &raw); err != nil {
		t.Fatalf("解内联载荷: %v", err)
	}
	cat := parseLiteLLM(raw, testFetchedAt)

	if e := entryOf(t, cat, "acme", "acme/m1"); e.StructuredOutput != nil {
		t.Errorf("StructuredOutput = %v，supports_native_structured_output 不该被读", *e.StructuredOutput)
	}
	// 明确写了 false 的要保住 false（非 nil）——这是三态里的第三态。
	e := entryOf(t, cat, "acme", "acme/m2")
	if e.StructuredOutput == nil {
		t.Fatal("StructuredOutput 期望非 nil 的 false")
	}
	if *e.StructuredOutput {
		t.Error("StructuredOutput 期望 false")
	}
}

// TestLiteLLMCostsScaledToPerMillion：LiteLLM 记的是每 token 单价，
// llmio 的表存的是每百万 token。少乘 1e6 会得到 0.000003 这种数字，
// 前端显示成 0，日志页的成本全是 0。
func TestLiteLLMCostsScaledToPerMillion(t *testing.T) {
	cat := liteLLMCatalog(t)
	e := entryOf(t, cat, "anthropic", "claude-sonnet-4-5")

	if got := floatValue(t, e.InputPrice); got != 3 {
		t.Errorf("InputPrice = %v，期望 3（语料里是 3e-06）", got)
	}
	if got := floatValue(t, e.CacheReadPrice); got != 0.3 {
		t.Errorf("CacheReadPrice = %v，期望 0.3（语料里是 3e-07）", got)
	}
	if got := floatValue(t, e.OutputPrice); got != 15 {
		t.Errorf("OutputPrice = %v，期望 15（语料里是 1.5e-05）", got)
	}
	if e.ContextLimit != 1000000 {
		t.Errorf("ContextLimit = %d，期望 1000000", e.ContextLimit)
	}
	if e.OutputLimit != 64000 {
		t.Errorf("OutputLimit = %d，期望 64000", e.OutputLimit)
	}
}

// TestLiteLLMMissingFieldsStayNil：zai/glm-5 没有 supports_response_schema，
// 也没有 supports_vision。两者都必须保持 nil——LiteLLM 的 supports_vision
// 只覆盖 42% 的对话条目，把缺的当 false 会给一半模型凭空断言"不支持图片"。
func TestLiteLLMMissingFieldsStayNil(t *testing.T) {
	cat := liteLLMCatalog(t)
	e := entryOf(t, cat, "zai", "zai/glm-5")

	if e.StructuredOutput != nil {
		t.Errorf("StructuredOutput = %v，期望 nil", *e.StructuredOutput)
	}
	if e.Image != nil {
		t.Errorf("Image = %v，期望 nil", *e.Image)
	}
	if !boolValue(t, e.ToolCall) {
		t.Error("ToolCall 期望 true（supports_function_calling 在）")
	}
	if got := floatValue(t, e.InputPrice); got != 1 {
		t.Errorf("InputPrice = %v，期望 1", got)
	}
	if got := floatValue(t, e.OutputPrice); got != 3.2 {
		t.Errorf("OutputPrice = %v，期望 3.2", got)
	}
}

func TestLiteLLMReasoningAndPDFCapabilities(t *testing.T) {
	cat := liteLLMCatalog(t)

	sonnet := entryOf(t, cat, "anthropic", "claude-sonnet-4-5")
	if !boolValue(t, sonnet.Reasoning) {
		t.Error("claude-sonnet-4-5 Reasoning 期望 true（supports_reasoning）")
	}
	if !boolValue(t, sonnet.PDF) {
		t.Error("claude-sonnet-4-5 PDF 期望 true（supports_pdf_input）")
	}
	if sonnet.ReasoningEfforts != nil || sonnet.DefaultReasoningEffort != "" {
		t.Errorf("源未给出等级/默认值时不应猜测：efforts=%v default=%q",
			sonnet.ReasoningEfforts, sonnet.DefaultReasoningEffort)
	}

	// 字段缺失保持 nil，不能折成 false。
	deepseek := entryOf(t, cat, "deepseek", "deepseek-chat")
	if deepseek.Reasoning != nil || deepseek.PDF != nil {
		t.Errorf("缺失字段应为 nil：reasoning=%v pdf=%v", deepseek.Reasoning, deepseek.PDF)
	}

	// 只有 supports_reasoning，没有 supports_pdf_input。
	zai := entryOf(t, cat, "zai", "zai/glm-5")
	if !boolValue(t, zai.Reasoning) {
		t.Error("zai/glm-5 Reasoning 期望 true")
	}
	if zai.PDF != nil {
		t.Errorf("zai/glm-5 PDF = %v，缺失应为 nil", zai.PDF)
	}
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
	if m1.Reasoning == nil || *m1.Reasoning {
		t.Errorf("acme/m1 Reasoning = %v，期望明确 false", m1.Reasoning)
	}
	if !boolValue(t, m1.PDF) {
		t.Error("acme/m1 PDF 期望 true")
	}
	if !reflect.DeepEqual(m1.ReasoningEfforts, []string{"low", "high"}) {
		t.Errorf("acme/m1 ReasoningEfforts = %v，期望 [low high]", m1.ReasoningEfforts)
	}
	if m1.DefaultReasoningEffort != "low" {
		t.Errorf("acme/m1 DefaultReasoningEffort = %q，期望 low", m1.DefaultReasoningEffort)
	}
	if !boolValue(t, m1.ToolCall) {
		t.Error("acme/m1 既有能力应保留")
	}

	bad := entryOf(t, cat, "acme", "acme/bad")
	if bad.Reasoning != nil || bad.PDF != nil || bad.ReasoningEfforts != nil || bad.DefaultReasoningEffort != "" {
		t.Errorf("类型异常的新字段应按未知处理：reasoning=%v pdf=%v efforts=%v default=%q",
			bad.Reasoning, bad.PDF, bad.ReasoningEfforts, bad.DefaultReasoningEffort)
	}
	if !boolValue(t, bad.Image) {
		t.Error("坏的新字段不该导致同一条目的既有能力丢失")
	}

	supported := entryOf(t, cat, "acme", "acme/supported")
	if !reflect.DeepEqual(supported.ReasoningEfforts, []string{"minimal", "medium"}) {
		t.Errorf("acme/supported ReasoningEfforts = %v，期望 [minimal medium]", supported.ReasoningEfforts)
	}
	if supported.DefaultReasoningEffort != "medium" {
		t.Errorf("acme/supported DefaultReasoningEffort = %q，期望 medium", supported.DefaultReasoningEffort)
	}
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

// TestLiteLLMNamespaceAlias：LiteLLM 的键带 `<上游>/` 命名空间
// （zai 的 16 条全是 `zai/glm-5` 这种形态），而用户在 llmio 里填的是
// 上游自己的名字 `glm-5`。不做这层索引侧别名，LiteLLM 对这批上游
// 一条也匹配不上。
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

// TestLiteLLMFullNameWinsOverAlias：deepseek 下同时有 `deepseek-chat`
// 与 `deepseek/deepseek-chat`（同一份数据的两种写法）。查 `deepseek-chat`
// 必须命中**真身**，不能被别名指到带命名空间的那条上——两条的字段并不完全
// 一样（命名空间那条多了 cache_creation_input_token_cost）。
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

// TestLiteLLMCaseDuplicateKeys：这个文件里真实存在只差大小写的重复键
// （together_ai/baai/... 与 together_ai/BAAI/...）。go 的 map 会静默取后者，
// 所以只有先排序再建索引，结果才是确定的。
func TestLiteLLMCaseDuplicateKeys(t *testing.T) {
	payload := `{
		"acme/BAAI/m1": {"mode": "chat", "litellm_provider": "acme", "input_cost_per_token": 1e-06},
		"acme/baai/m1": {"mode": "chat", "litellm_provider": "acme", "input_cost_per_token": 9e-06}
	}`
	var raw map[string]json.RawMessage
	if err := json.Unmarshal([]byte(payload), &raw); err != nil {
		t.Fatalf("解内联载荷: %v", err)
	}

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
		price := floatValue(t, cat.entries[idx].InputPrice)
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

// TestLiteLLMBrokenEntryDoesNotKillTheRest：一条形态意外不该让整份建议消失。
func TestLiteLLMBrokenEntryDoesNotKillTheRest(t *testing.T) {
	payload := `{
		"acme/broken": "this is not an object",
		"acme/m1": {"mode": "chat", "litellm_provider": "acme", "supports_function_calling": true}
	}`
	var raw map[string]json.RawMessage
	if err := json.Unmarshal([]byte(payload), &raw); err != nil {
		t.Fatalf("解内联载荷: %v", err)
	}
	cat := parseLiteLLM(raw, testFetchedAt)

	if cat.EntryCount != 1 {
		t.Fatalf("EntryCount = %d，期望 1", cat.EntryCount)
	}
	if !boolValue(t, entryOf(t, cat, "acme", "acme/m1").ToolCall) {
		t.Error("好条目该照常解析")
	}
}

// TestLiteLLMNoProviderSkipped：没有 litellm_provider 的条目落不进任何上游，
// 留着只会变成一条永远对齐不上的死数据。
func TestLiteLLMNoProviderSkipped(t *testing.T) {
	payload := `{
		"m1": {"mode": "chat", "supports_function_calling": true}
	}`
	var raw map[string]json.RawMessage
	if err := json.Unmarshal([]byte(payload), &raw); err != nil {
		t.Fatalf("解内联载荷: %v", err)
	}
	if cat := parseLiteLLM(raw, testFetchedAt); cat.EntryCount != 0 {
		t.Errorf("EntryCount = %d，期望 0", cat.EntryCount)
	}
}

func parseLiteLLMPayload(t *testing.T, payload string) *Catalog {
	t.Helper()
	var raw map[string]json.RawMessage
	if err := json.Unmarshal([]byte(payload), &raw); err != nil {
		t.Fatalf("解内联载荷: %v", err)
	}
	return parseLiteLLM(raw, testFetchedAt)
}

// TestLiteLLMContextTierPricingReferenceOnly：有输入 / 输出 / 缓存读上下文
// 阶梯键时保留基础价但标 PriceReferenceOnly；只有 batch、flex、priority 或
// 缓存写费用、cache_hit 字段的条目不能算阶梯。
func TestLiteLLMContextTierPricingReferenceOnly(t *testing.T) {
	cat := liteLLMCatalog(t)
	sonnet := entryOf(t, cat, "anthropic", "claude-sonnet-4-5")
	if !sonnet.PriceReferenceOnly {
		t.Error("claude-sonnet-4-5 带 *_above_200k_tokens，PriceReferenceOnly 期望 true")
	}
	if got := floatValue(t, sonnet.InputPrice); got != 3 {
		t.Errorf("claude-sonnet-4-5 InputPrice = %v，期望保留基础价 3", got)
	}
	if got := floatValue(t, sonnet.CacheReadPrice); got != 0.3 {
		t.Errorf("claude-sonnet-4-5 CacheReadPrice = %v，期望保留基础价 0.3", got)
	}
	if got := floatValue(t, sonnet.OutputPrice); got != 15 {
		t.Errorf("claude-sonnet-4-5 OutputPrice = %v，期望保留基础价 15", got)
	}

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
			if e.PriceReferenceOnly != tc.want {
				t.Errorf("PriceReferenceOnly = %v，期望 %v", e.PriceReferenceOnly, tc.want)
			}
		})
	}
}

// TestLiteLLMCacheReadFallback：cache_read_input_token_cost 缺失时回退到
// input_cost_per_token_cache_hit；显式 0 不能被后备覆盖；两者都缺才是 nil。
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
	if got := floatValue(t, fallback.CacheReadPrice); got != 0.2 {
		t.Errorf("fallback CacheReadPrice = %v，期望 0.2（2e-7 * 1e6）", got)
	}
	if fallback.PriceReferenceOnly {
		t.Error("fallback 不是阶梯定价，PriceReferenceOnly 期望 false")
	}

	zero := entryOf(t, cat, "acme", "acme/explicit-zero")
	if zero.CacheReadPrice == nil {
		t.Fatal("explicit-zero CacheReadPrice 期望非 nil 的 0")
	}
	if *zero.CacheReadPrice != 0 {
		t.Errorf("explicit-zero CacheReadPrice = %v，显式 0 不能被 cache_hit 覆盖", *zero.CacheReadPrice)
	}

	missing := entryOf(t, cat, "acme", "acme/no-cache")
	if missing.CacheReadPrice != nil {
		t.Errorf("no-cache CacheReadPrice = %v，期望 nil", *missing.CacheReadPrice)
	}
}

// TestLiteLLMFreeAndMissingSinglePrice：显式 0 是免费（非 nil），缺档仍是 nil。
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
	for name, ptr := range map[string]*float64{
		"InputPrice": free.InputPrice, "OutputPrice": free.OutputPrice, "CacheReadPrice": free.CacheReadPrice,
	} {
		if ptr == nil {
			t.Errorf("free %s 期望非 nil 的 0", name)
		} else if *ptr != 0 {
			t.Errorf("free %s = %v，期望 0", name, *ptr)
		}
	}
	if free.PriceReferenceOnly {
		t.Error("free PriceReferenceOnly 期望 false")
	}

	partial := entryOf(t, cat, "acme", "acme/partial")
	if got := floatValue(t, partial.InputPrice); got != 1 {
		t.Errorf("partial InputPrice = %v，期望 1", got)
	}
	if partial.OutputPrice != nil || partial.CacheReadPrice != nil {
		t.Error("partial 缺失的输出 / 缓存读单价必须保持 nil")
	}
	if partial.PriceReferenceOnly {
		t.Error("partial PriceReferenceOnly 期望 false")
	}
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
			got := scaleCost(&tc.in)
			if tc.want == nil {
				if got != nil {
					t.Fatalf("scaleCost(%v) = %v，期望 nil", tc.in, *got)
				}
				return
			}
			if got == nil {
				t.Fatalf("scaleCost(%v) = nil，期望 %v", tc.in, *tc.want)
			}
			if *got != *tc.want {
				t.Errorf("scaleCost(%v) = %v，期望 %v", tc.in, *got, *tc.want)
			}
		})
	}
}

func TestLiteLLMFetch(t *testing.T) {
	doer := &stubDoer{body: readFixture(t, fixtureLiteLLM)}
	cat, err := newLiteLLMSource(doer).Fetch(context.Background())
	if err != nil {
		t.Fatalf("Fetch: %v", err)
	}
	if doer.gotURL != liteLLMURL {
		t.Errorf("请求 URL = %q，期望 %q", doer.gotURL, liteLLMURL)
	}
	if doer.gotDeadline.IsZero() {
		t.Error("Fetch 应给整个请求设置总 timeout deadline")
	} else if remaining := time.Until(doer.gotDeadline); remaining <= 0 || remaining > fetchTotalTimeout {
		t.Errorf("总 timeout 剩余 = %v，期望在 (0, %v] 内", remaining, fetchTotalTimeout)
	}
	if cat.EntryCount != 6 {
		t.Errorf("EntryCount = %d，期望 6", cat.EntryCount)
	}
	// LiteLLM 没有 models.dev 那种上游 api 字段，两张对齐索引必须为空——
	// 它的上游对齐只能靠静态别名表与类型兜底。
	if len(cat.providerByURL) != 0 || len(cat.providerByHost) != 0 {
		t.Error("LiteLLM 该没有 providerByURL / providerByHost 索引")
	}
}

func TestLiteLLMFetchErrors(t *testing.T) {
	t.Run("状态码不是 200", func(t *testing.T) {
		doer := &stubDoer{status: 404, body: []byte(`{}`)}
		if _, err := newLiteLLMSource(doer).Fetch(context.Background()); err == nil {
			t.Fatal("期望报错")
		}
	})
	t.Run("载荷为空", func(t *testing.T) {
		doer := &stubDoer{body: []byte(`{}`)}
		if _, err := newLiteLLMSource(doer).Fetch(context.Background()); err == nil {
			t.Fatal("期望报错")
		}
	})
	t.Run("网络错误", func(t *testing.T) {
		doer := &stubDoer{err: errors.New("boom")}
		if _, err := newLiteLLMSource(doer).Fetch(context.Background()); err == nil {
			t.Fatal("期望报错")
		}
	})
	t.Run("响应体超过上限", func(t *testing.T) {
		doer := &stubDoer{body: bytes.Repeat([]byte(" "), maxResponseBytes+1)}
		_, err := newLiteLLMSource(doer).Fetch(context.Background())
		if !errors.Is(err, errResponseTooLarge) {
			t.Fatalf("err = %v，期望 errResponseTooLarge", err)
		}
	})
	t.Run("总超时覆盖响应体读取", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
		defer cancel()
		_, err := newLiteLLMSource(ctxBodyDoer{}).Fetch(ctx)
		if err == nil {
			t.Fatal("响应体阻塞到总超时后应报错")
		}
	})
}

func TestLiteLLMRefreshFailureKeepsStaleCatalog(t *testing.T) {
	stale := liteLLMCatalog(t)
	stale.FetchedAt = testFetchedAt.Add(-72 * time.Hour)

	src := newLiteLLMSource(&stubDoer{body: bytes.Repeat([]byte(" "), maxResponseBytes+1)})
	m := NewManager(src)
	m.now = func() time.Time { return stale.FetchedAt.Add(time.Hour) }
	m.SetCatalog(stale)

	got, err := m.Refresh(context.Background(), SourceLiteLLM)
	if !errors.Is(err, errResponseTooLarge) {
		t.Fatalf("Refresh err = %v，期望 errResponseTooLarge", err)
	}
	if got != stale {
		t.Fatalf("Refresh 返回 %v，期望保留陈旧快照", got)
	}
	cached, err := m.Catalog(context.Background(), SourceLiteLLM)
	if err != nil || cached != stale {
		t.Fatalf("异常抓取覆盖了陈旧可用目录：cat=%v err=%v", cached, err)
	}
	if m.sourceError(SourceLiteLLM) == nil {
		t.Error("异常抓取应记录 lastErr 供状态区分")
	}
}

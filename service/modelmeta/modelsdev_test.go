package modelmeta

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/atopos31/llmio/consts"
)

// 这一组钉的是 models.dev 解析器的**三态纪律**：源里没有的字段必须一路保持
// nil，不能在任何一步被折成 false / 0。三个能力字段与三档价格里，
// 有 44% 的模型没有 structured_output、437/8389 条缺 limit 或 cost——
// 这不是边角情况，是被引用最多的那批模型以外的常态。

func TestParseModelsDevCounts(t *testing.T) {
	cat := modelsDevCatalog(t)
	if cat.Source != SourceModelsDev {
		t.Errorf("Source = %q，期望 %q", cat.Source, SourceModelsDev)
	}
	// 语料里 8 家上游共 11 条模型。数字本身不重要，重要的是它是**精确**的：
	// 少一条说明有条目在解析时被悄悄吞了。
	if cat.EntryCount != 11 {
		t.Errorf("EntryCount = %d，期望 11", cat.EntryCount)
	}
	if len(cat.entries) != cat.EntryCount {
		t.Errorf("entries 长度 %d 与 EntryCount %d 不一致", len(cat.entries), cat.EntryCount)
	}
}

// TestModelsDevMissingStructuredOutputStaysNil 是**最重要的一条**。
//
// deepinfra 的 stepfun 那条没有 structured_output 字段。如果解析器把它折成
// false，用户保存后这个上游就会从结构化输出的候选池里消失——而且不会有
// 任何报错，只是某个请求突然路由到了别的上游。
func TestModelsDevMissingStructuredOutputStaysNil(t *testing.T) {
	cat := modelsDevCatalog(t)
	e := entryOf(t, cat, "deepinfra", "stepfun-ai/Step-3.7-Flash")

	if e.StructuredOutput != nil {
		t.Errorf("StructuredOutput = %v，源里没有这个字段，必须是 nil", *e.StructuredOutput)
	}
	// 同一条里 tool_call 是有的，用来对照：不是"整条都没解析出来"。
	if !boolValue(t, e.ToolCall) {
		t.Error("ToolCall 期望 true")
	}
	if !boolValue(t, e.Image) {
		t.Error("Image 期望 true（modalities.input 含 image）")
	}
}

// TestModelsDevMissingCostKeepsAllPricesNil：poe 的 cerebras 那条整个 cost
// 块都不在。三档价格必须全 nil，**不能**变成 0——0 是"免费"，nil 才是
// "不知道"，而日志页会拿 0 去算成本并显示为 0 元。
func TestModelsDevMissingCostKeepsAllPricesNil(t *testing.T) {
	cat := modelsDevCatalog(t)
	e := entryOf(t, cat, "poe", "cerebras/qwen3-32b-cs")

	if e.InputPrice != nil {
		t.Errorf("InputPrice = %v，期望 nil", *e.InputPrice)
	}
	if e.OutputPrice != nil {
		t.Errorf("OutputPrice = %v，期望 nil", *e.OutputPrice)
	}
	if e.CacheReadPrice != nil {
		t.Errorf("CacheReadPrice = %v，期望 nil", *e.CacheReadPrice)
	}
	// limit 块在，但两个数都是 0。这两个 0 是**源自己写的 0**，
	// 与"缺字段"不同，所以它们原样带 0 走（当前只用于候选文案）。
	if e.ContextLimit != 0 || e.OutputLimit != 0 {
		t.Errorf("limits = (%d, %d)，语料里就是 0", e.ContextLimit, e.OutputLimit)
	}
	// 这条的 modalities.input 只有 text，所以 Image 是**明确的 false**
	// （非 nil）——它和上面那种 nil 是两回事，这条断言把两者分开了。
	if e.Image == nil {
		t.Fatal("Image 期望非 nil 的 false（modalities 存在且不含 image）")
	}
	if *e.Image {
		t.Error("Image 期望 false")
	}
}

// TestModelsDevImageFromModalities：视觉是从 modalities.input 里有没有
// "image" 折出来的，源里没有独立的布尔字段。
func TestModelsDevImageFromModalities(t *testing.T) {
	cat := modelsDevCatalog(t)
	if !boolValue(t, entryOf(t, cat, "anthropic", "claude-sonnet-4-5").Image) {
		t.Error("claude-sonnet-4-5 的 Image 期望 true")
	}
	if boolValue(t, entryOf(t, cat, "poe", "cerebras/qwen3-32b-cs").Image) {
		t.Error("poe/cerebras 的 Image 期望 false")
	}
}

// TestModelsDevMissingModalitiesStaysNil：整个 modalities 块缺失时，
// Image 必须是 nil 而不是 false。语料里没有这种条目（实测 8389 条都有），
// 所以用一个最小内联载荷补上这一个分支。
func TestModelsDevMissingModalitiesStaysNil(t *testing.T) {
	var raw map[string]modelsDevProvider
	payload := `{
		"acme": {
			"id": "acme", "name": "Acme",
			"models": {"m1": {"tool_call": true}}
		}
	}`
	if err := json.Unmarshal([]byte(payload), &raw); err != nil {
		t.Fatalf("解内联载荷: %v", err)
	}
	cat := parseModelsDev(raw, testFetchedAt)
	e := entryOf(t, cat, "acme", "m1")

	if e.Image != nil {
		t.Errorf("Image = %v，modalities 整块缺失时必须是 nil", *e.Image)
	}
	if e.StructuredOutput != nil {
		t.Errorf("StructuredOutput = %v，期望 nil", *e.StructuredOutput)
	}
	if e.InputPrice != nil || e.OutputPrice != nil || e.CacheReadPrice != nil {
		t.Error("cost 整块缺失时三档价格都该是 nil")
	}
	if e.ContextLimit != 0 || e.OutputLimit != 0 {
		t.Error("limit 整块缺失时两个上限都该是 0")
	}
}

func TestModelsDevReasoningAndPDFCapabilities(t *testing.T) {
	cat := modelsDevCatalog(t)

	opus := entryOf(t, cat, "anthropic", "claude-opus-4-5")
	if !boolValue(t, opus.Reasoning) {
		t.Error("claude-opus-4-5 Reasoning 期望 true")
	}
	if !boolValue(t, opus.PDF) {
		t.Error("claude-opus-4-5 PDF 期望 true（modalities.input 含 pdf）")
	}
	if !reflect.DeepEqual(opus.ReasoningEfforts, []string{"low", "medium", "high"}) {
		t.Errorf("claude-opus-4-5 ReasoningEfforts = %v，期望 [low medium high]", opus.ReasoningEfforts)
	}
	if opus.DefaultReasoningEffort != "" {
		t.Errorf("claude-opus-4-5 DefaultReasoningEffort = %q，源未给出时应为空", opus.DefaultReasoningEffort)
	}

	// 只有 budget_tokens / toggle，没有 effort 支持等级：不能猜出一个等级列表。
	sonnet := entryOf(t, cat, "anthropic", "claude-sonnet-4-5")
	if sonnet.ReasoningEfforts != nil {
		t.Errorf("claude-sonnet-4-5 ReasoningEfforts = %v，期望 nil", sonnet.ReasoningEfforts)
	}
	if !boolValue(t, sonnet.PDF) || !boolValue(t, sonnet.Reasoning) {
		t.Error("claude-sonnet-4-5 PDF / Reasoning 期望 true")
	}

	gpt := entryOf(t, cat, "openai", "gpt-5.4")
	if !reflect.DeepEqual(gpt.ReasoningEfforts, []string{"none", "low", "medium", "high", "xhigh"}) {
		t.Errorf("gpt-5.4 ReasoningEfforts = %v，期望保留源里的完整 effort 等级", gpt.ReasoningEfforts)
	}

	// modalities 存在但不含 pdf 是明确的 false，不是 nil。
	step := entryOf(t, cat, "deepinfra", "stepfun-ai/Step-3.7-Flash")
	if step.PDF == nil {
		t.Fatal("Step-3.7-Flash PDF 期望非 nil 的 false（modalities 存在且不含 pdf）")
	}
	if *step.PDF {
		t.Error("Step-3.7-Flash PDF 期望 false")
	}
	if step.ReasoningEfforts != nil {
		t.Errorf("Step-3.7-Flash ReasoningEfforts = %v，空 reasoning_options 不应产出等级", step.ReasoningEfforts)
	}

	qiniu := entryOf(t, cat, "qiniu-ai", "gemini-2.0-flash")
	if qiniu.Reasoning == nil {
		t.Fatal("qiniu gemini-2.0-flash Reasoning 期望明确 false")
	}
	if *qiniu.Reasoning {
		t.Error("qiniu gemini-2.0-flash Reasoning 期望 false")
	}
	if qiniu.PDF == nil || *qiniu.PDF {
		t.Errorf("qiniu gemini-2.0-flash PDF = %v，期望明确 false", qiniu.PDF)
	}
}

func TestModelsDevMalformedNewFieldsDoNotBreakCatalog(t *testing.T) {
	var raw map[string]modelsDevProvider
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
	if err := json.Unmarshal([]byte(payload), &raw); err != nil {
		t.Fatalf("解内联载荷: %v", err)
	}
	cat := parseModelsDev(raw, testFetchedAt)
	if cat.EntryCount != 3 {
		t.Fatalf("EntryCount = %d，新字段类型异常不该让已有目录丢条目", cat.EntryCount)
	}

	good := entryOf(t, cat, "acme", "good")
	if !boolValue(t, good.Reasoning) || !boolValue(t, good.PDF) || !boolValue(t, good.ToolCall) {
		t.Error("good 条目的既有能力与新增能力应正常解析")
	}
	if !reflect.DeepEqual(good.ReasoningEfforts, []string{"low", "high"}) {
		t.Errorf("good ReasoningEfforts = %v，期望 [low high]", good.ReasoningEfforts)
	}
	if good.DefaultReasoningEffort != "low" {
		t.Errorf("good DefaultReasoningEffort = %q，期望 low", good.DefaultReasoningEffort)
	}

	bad := entryOf(t, cat, "acme", "bad_types")
	if bad.Reasoning != nil || bad.ReasoningEfforts != nil || bad.DefaultReasoningEffort != "" {
		t.Errorf("类型异常的 reasoning 字段必须按未知处理：reasoning=%v efforts=%v default=%q",
			bad.Reasoning, bad.ReasoningEfforts, bad.DefaultReasoningEffort)
	}
	if !boolValue(t, bad.ToolCall) || !boolValue(t, bad.PDF) {
		t.Error("坏的新字段不应导致同一模型的既有能力丢失")
	}

	plain := entryOf(t, cat, "acme", "plain")
	if plain.Reasoning != nil || plain.PDF != nil || plain.ReasoningEfforts != nil || plain.DefaultReasoningEffort != "" {
		t.Error("源里缺失的新字段应保持未知（nil / 空），不能折成 false")
	}
}

func TestModelsDevPricesAndLimits(t *testing.T) {
	cat := modelsDevCatalog(t)
	e := entryOf(t, cat, "openai", "gpt-5.4")

	if got := floatValue(t, e.InputPrice); got != 2.5 {
		t.Errorf("InputPrice = %v，期望 2.5", got)
	}
	if got := floatValue(t, e.CacheReadPrice); got != 0.25 {
		t.Errorf("CacheReadPrice = %v，期望 0.25", got)
	}
	if got := floatValue(t, e.OutputPrice); got != 15 {
		t.Errorf("OutputPrice = %v，期望 15", got)
	}
	// models.dev 的价格口径就是"每百万 token 美元"，不做任何换算。
	// 与 LiteLLM 那边（每 token，要乘 1e6）是两个单位，混了就是 100 万倍的错。
	if e.Currency != CurrencyUSD {
		t.Errorf("Currency = %q，期望 %q", e.Currency, CurrencyUSD)
	}
	if e.ContextLimit != 1050000 {
		t.Errorf("ContextLimit = %d，期望 1050000", e.ContextLimit)
	}
	if e.OutputLimit != 128000 {
		t.Errorf("OutputLimit = %d，期望 128000", e.OutputLimit)
	}
}

// TestModelsDevProviderIndexes：上游对齐的三级索引。
//
// models.dev 的 api 字段只有 226 家里的 200 家带、填了值的又只有
// openai-compatible 的那 185 家，所以官方上游（anthropic / openai / google）
// 在这两张表里**必然缺席**，只能靠别名表——这条断言同时钉住了那个事实。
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

// TestParseModelsDevDeterministic：JSON 对象解进 map 之后迭代顺序是随机的，
// 而索引规则是"先写进去的赢"。不排序就会让同一份数据每次启动给出不同的
// 匹配结果——包括这里没测到的那些大小写重复键。
func TestParseModelsDevDeterministic(t *testing.T) {
	var raw map[string]modelsDevProvider
	if err := json.Unmarshal(readFixture(t, fixtureModelsDev), &raw); err != nil {
		t.Fatalf("解语料: %v", err)
	}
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
	doer := &stubDoer{body: readFixture(t, fixtureModelsDev)}
	cat, err := newModelsDevSource(doer).Fetch(context.Background())
	if err != nil {
		t.Fatalf("Fetch: %v", err)
	}
	if doer.gotURL != modelsDevURL {
		t.Errorf("请求 URL = %q，期望 %q", doer.gotURL, modelsDevURL)
	}
	if doer.gotAccept != "application/json" {
		t.Errorf("Accept = %q，期望 application/json", doer.gotAccept)
	}
	if doer.gotDeadline.IsZero() {
		t.Error("Fetch 应给整个请求设置总 timeout deadline")
	} else if remaining := time.Until(doer.gotDeadline); remaining <= 0 || remaining > fetchTotalTimeout {
		t.Errorf("总 timeout 剩余 = %v，期望在 (0, %v] 内", remaining, fetchTotalTimeout)
	}
	if cat.EntryCount != 11 {
		t.Errorf("EntryCount = %d，期望 11", cat.EntryCount)
	}
	// Fetch 里的时间戳是**抓取那一刻**，缓存新鲜度全靠它。
	if time.Since(cat.FetchedAt) > time.Minute {
		t.Errorf("FetchedAt = %v，期望接近现在", cat.FetchedAt)
	}
}

// TestModelsDevTieredPricingReferenceOnly：带阶梯定价（cost.tiers /
// cost.context_over_200k）的条目不能把基础价当固定自动价，但同时保留基础价
// 供用户确认；普通条目以及只有 cache_write 的条目不受影响。
func TestModelsDevTieredPricingReferenceOnly(t *testing.T) {
	cat := modelsDevCatalog(t)
	gpt := entryOf(t, cat, "openai", "gpt-5.4")
	if !gpt.PriceReferenceOnly {
		t.Error("gpt-5.4 带 cost.tiers / context_over_200k，PriceReferenceOnly 期望 true")
	}
	// 基础三档价仍保留给用户核对。
	if got := floatValue(t, gpt.InputPrice); got != 2.5 {
		t.Errorf("gpt-5.4 InputPrice = %v，期望保留基础价 2.5", got)
	}
	if got := floatValue(t, gpt.CacheReadPrice); got != 0.25 {
		t.Errorf("gpt-5.4 CacheReadPrice = %v，期望保留基础价 0.25", got)
	}
	if got := floatValue(t, gpt.OutputPrice); got != 15 {
		t.Errorf("gpt-5.4 OutputPrice = %v，期望保留基础价 15", got)
	}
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
			var raw map[string]modelsDevProvider
			payload := `{"acme":{"id":"acme","name":"Acme","models":{"m1":{"cost":` + tc.cost + `}}}}`
			if err := json.Unmarshal([]byte(payload), &raw); err != nil {
				t.Fatalf("解内联载荷: %v", err)
			}
			e := entryOf(t, parseModelsDev(raw, testFetchedAt), "acme", "m1")
			if e.PriceReferenceOnly != tc.want {
				t.Errorf("PriceReferenceOnly = %v，期望 %v", e.PriceReferenceOnly, tc.want)
			}
		})
	}
}

// TestModelsDevFreeAndMissingSinglePrice：显式 0 是免费（非 nil），缺档仍是
// nil；两者都不能被误判成阶梯参考价。
func TestModelsDevFreeAndMissingSinglePrice(t *testing.T) {
	var raw map[string]modelsDevProvider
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
	if err := json.Unmarshal([]byte(payload), &raw); err != nil {
		t.Fatalf("解内联载荷: %v", err)
	}
	cat := parseModelsDev(raw, testFetchedAt)

	free := entryOf(t, cat, "acme", "free")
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
		t.Error("free 不是阶梯定价，PriceReferenceOnly 期望 false")
	}

	partial := entryOf(t, cat, "acme", "partial")
	if got := floatValue(t, partial.InputPrice); got != 1.5 {
		t.Errorf("partial InputPrice = %v，期望 1.5", got)
	}
	if partial.OutputPrice != nil || partial.CacheReadPrice != nil {
		t.Error("partial 缺失的输出 / 缓存读单价必须保持 nil")
	}
	if partial.PriceReferenceOnly {
		t.Error("partial PriceReferenceOnly 期望 false")
	}

	missing := entryOf(t, cat, "acme", "missing_output")
	if missing.InputPrice != nil || missing.OutputPrice != nil {
		t.Error("missing_output 缺失的输入 / 输出单价必须保持 nil")
	}
	if got := floatValue(t, missing.CacheReadPrice); got != 0.1 {
		t.Errorf("missing_output CacheReadPrice = %v，期望 0.1", got)
	}
}

func TestModelsDevFetchErrors(t *testing.T) {
	t.Run("状态码不是 200", func(t *testing.T) {
		doer := &stubDoer{status: 503, body: []byte(`{}`)}
		if _, err := newModelsDevSource(doer).Fetch(context.Background()); err == nil {
			t.Fatal("期望报错")
		}
	})

	t.Run("载荷为空", func(t *testing.T) {
		// 空载荷要当失败，不能当"零条模型"：后者会让缓存存下一份空索引，
		// 之后 24 小时里所有建议都查不到东西。
		doer := &stubDoer{body: []byte(`{}`)}
		if _, err := newModelsDevSource(doer).Fetch(context.Background()); err == nil {
			t.Fatal("期望报错")
		}
	})

	t.Run("网络错误", func(t *testing.T) {
		doer := &stubDoer{err: errors.New("boom")}
		if _, err := newModelsDevSource(doer).Fetch(context.Background()); err == nil {
			t.Fatal("期望报错")
		}
	})

	t.Run("载荷不是合法 JSON", func(t *testing.T) {
		doer := &stubDoer{body: []byte(`not json`)}
		if _, err := newModelsDevSource(doer).Fetch(context.Background()); err == nil {
			t.Fatal("期望报错")
		}
	})

	t.Run("响应体超过上限", func(t *testing.T) {
		doer := &stubDoer{body: bytes.Repeat([]byte(" "), maxResponseBytes+1)}
		_, err := newModelsDevSource(doer).Fetch(context.Background())
		if !errors.Is(err, errResponseTooLarge) {
			t.Fatalf("err = %v，期望 errResponseTooLarge", err)
		}
	})

	t.Run("总超时覆盖响应体读取", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
		defer cancel()
		_, err := newModelsDevSource(ctxBodyDoer{}).Fetch(ctx)
		if err == nil {
			t.Fatal("响应体阻塞到总超时后应报错")
		}
	})
}

func TestModelsDevRefreshFailureKeepsStaleCatalog(t *testing.T) {
	stale := modelsDevCatalog(t)
	stale.FetchedAt = testFetchedAt.Add(-72 * time.Hour)

	src := newModelsDevSource(&stubDoer{body: bytes.Repeat([]byte(" "), maxResponseBytes+1)})
	m := NewManager(src)
	m.now = func() time.Time { return stale.FetchedAt.Add(time.Hour) }
	m.SetCatalog(stale)

	got, err := m.Refresh(context.Background(), SourceModelsDev)
	if !errors.Is(err, errResponseTooLarge) {
		t.Fatalf("Refresh err = %v，期望 errResponseTooLarge", err)
	}
	if got != stale {
		t.Fatalf("Refresh 返回 %v，期望保留陈旧快照", got)
	}
	cached, err := m.Catalog(context.Background(), SourceModelsDev)
	if err != nil || cached != stale {
		t.Fatalf("异常抓取覆盖了陈旧可用目录：cat=%v err=%v", cached, err)
	}
	if m.sourceError(SourceModelsDev) == nil {
		t.Error("异常抓取应记录 lastErr 供状态区分")
	}
}

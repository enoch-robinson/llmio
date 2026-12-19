package modelmeta

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestVercelFetchAndParse(t *testing.T) {
	payload := []byte(`{
		"data": [
			{
				"id": "acme/chat",
				"type": "language",
				"context_window": 128000,
				"max_tokens": 4096,
				"modalities": {"input": ["text", "image"]},
				"supported_parameters": ["tools", "structured_outputs"],
				"pricing": {
					"input": "0.000003",
					"output": "0.000015",
					"input_cache_read": "0.0000003",
					"input_cache_write": "0.00000375"
				}
			},
			{
				"id": "acme/free",
				"type": "language",
				"modalities": {"input": ["text"]},
				"supported_parameters": [],
				"pricing": {"input": "0", "output": "0"}
			},
			{
				"id": "acme/missing",
				"type": "language",
				"modalities": {"input": ["text"]}
			},
			{
				"id": "acme/dynamic",
				"type": "language",
				"pricing": {"input": "-1", "output": "0.000001", "input_cache_read": "bad"}
			},
			{
				"id": "acme/tiered",
				"type": "language",
				"pricing": {
					"input": "0.000001",
					"output": "0.000002",
					"input_tiers": [{"cost": "0.000001", "min": 0}],
					"request": "0.01"
				}
			},
			{
				"id": "acme/regional",
				"type": "language",
				"pricing": {
					"input": "0.000001",
					"output": "0.000002",
					"regional": {"us": {"input": "0.000001"}},
					"varies_by_provider": true
				}
			},
			{
				"id": "acme/overrides",
				"type": "language",
				"pricing": {
					"input": "0.000001",
					"output": "0.000002",
					"overrides": [{"prompt": "0.000002"}]
				}
			},
			{
				"id": "acme/request-zero",
				"type": "language",
				"pricing": {"input": "0.000001", "output": "0.000002", "request": "0"}
			},
			{
				"id": "acme/extreme",
				"type": "language",
				"pricing": {"input": "1e308", "output": "1e-15"}
			},
			{
				"id": "acme/embedding",
				"type": "embedding",
				"pricing": {"input": "0.1"}
			}
		]
	}`)
	doer := &stubDoer{body: payload}
	cat, err := newVercelSource(doer).Fetch(context.Background())
	if err != nil {
		t.Fatalf("Fetch: %v", err)
	}
	if doer.gotURL != vercelURL {
		t.Errorf("请求 URL = %q，期望 %q", doer.gotURL, vercelURL)
	}
	if doer.gotAccept != "application/json" {
		t.Errorf("Accept = %q，期望 application/json", doer.gotAccept)
	}
	if got := doer.gotHeaders.Get("Authorization"); got != "" {
		t.Errorf("不该带 Authorization，得到 %q", got)
	}
	if cat.EntryCount != 9 {
		t.Fatalf("EntryCount = %d，期望 9（跳过 embedding）", cat.EntryCount)
	}
	if _, ok := cat.lower["vercel"]["acme/embedding"]; ok {
		t.Error("非 language 条目不该进入索引")
	}

	chat := entryOf(t, cat, SourceVercel, "acme/chat")
	if chat.ProviderName != "Vercel AI Gateway" {
		t.Errorf("ProviderName = %q", chat.ProviderName)
	}
	if got := floatValue(t, chat.InputPrice); got != 3 {
		t.Errorf("InputPrice = %v，期望 3", got)
	}
	if got := floatValue(t, chat.OutputPrice); got != 15 {
		t.Errorf("OutputPrice = %v，期望 15", got)
	}
	// 缓存写是附加费用，不能混进 cache_read。
	if got := floatValue(t, chat.CacheReadPrice); got != 0.3 {
		t.Errorf("CacheReadPrice = %v，期望 0.3", got)
	}
	if !boolValue(t, chat.ToolCall) || !boolValue(t, chat.StructuredOutput) || !boolValue(t, chat.Image) {
		t.Error("acme/chat 的能力应全部为 true")
	}
	if chat.ContextLimit != 128000 || chat.OutputLimit != 4096 {
		t.Errorf("limits = (%d, %d)", chat.ContextLimit, chat.OutputLimit)
	}
	if chat.Currency != CurrencyUSD {
		t.Errorf("Currency = %q", chat.Currency)
	}
	if chat.PriceReferenceOnly {
		t.Error("普通计费不该标为仅参考")
	}

	free := entryOf(t, cat, SourceVercel, "acme/free")
	if free.InputPrice == nil || *free.InputPrice != 0 || free.OutputPrice == nil || *free.OutputPrice != 0 {
		t.Error("显式 0 价应保留为 0")
	}
	if free.CacheReadPrice != nil {
		t.Errorf("缺失的 cache_read 应为 nil，得到 %v", *free.CacheReadPrice)
	}
	if free.PriceReferenceOnly {
		t.Error("精确渠道免费 0 应可用")
	}
	if free.ToolCall == nil || *free.ToolCall {
		t.Error("supported_parameters 为空数组时 ToolCall 应为非 nil 的 false")
	}
	if free.StructuredOutput == nil || *free.StructuredOutput {
		t.Error("supported_parameters 为空数组时 StructuredOutput 应为非 nil 的 false")
	}
	if free.Image == nil || *free.Image {
		t.Error("modalities.input 不含 image 时 Image 应为非 nil 的 false")
	}

	missing := entryOf(t, cat, SourceVercel, "acme/missing")
	if missing.InputPrice != nil || missing.OutputPrice != nil || missing.CacheReadPrice != nil {
		t.Error("缺失价格必须都是 nil")
	}
	if missing.ToolCall != nil || missing.StructuredOutput != nil {
		t.Error("缺失的 supported_parameters 必须保持 nil")
	}
	if missing.Image == nil || *missing.Image {
		t.Error("modalities.input 存在但不含 image 时 Image 应为非 nil 的 false")
	}
	if missing.PriceReferenceOnly {
		t.Error("单纯缺字段不该标为仅参考")
	}

	dynamic := entryOf(t, cat, SourceVercel, "acme/dynamic")
	if dynamic.InputPrice != nil || dynamic.CacheReadPrice != nil {
		t.Error("-1 与非法价格应为 nil，不猜价")
	}
	if got := floatValue(t, dynamic.OutputPrice); got != 1 {
		t.Errorf("OutputPrice = %v，期望 1", got)
	}
	if !dynamic.PriceReferenceOnly {
		t.Error("动态/无效价格应标为仅参考")
	}

	for _, id := range []string{"acme/tiered", "acme/regional", "acme/overrides"} {
		if !entryOf(t, cat, SourceVercel, id).PriceReferenceOnly {
			t.Errorf("%s 的复杂计费应标为仅参考", id)
		}
	}
	if entryOf(t, cat, SourceVercel, "acme/request-zero").PriceReferenceOnly {
		t.Error("request=0 不应标为仅参考")
	}

	extreme := entryOf(t, cat, SourceVercel, "acme/extreme")
	if extreme.InputPrice != nil || extreme.OutputPrice != nil {
		t.Error("溢出成 Inf 或小到变 0 的价格必须为 nil，不能输出非法金额或伪免费")
	}
	if !extreme.PriceReferenceOnly {
		t.Error("非法折算价格应标为仅参考")
	}
}

func TestVercelRegionalZeroStillReferenceOnly(t *testing.T) {
	payload := []byte(`{"data":[{
		"id":"acme/regional-zero","type":"language",
		"pricing":{"input":"0.000001","output":"0.000002","regional":{"us":{"price":"0"}}}
	}]}`)
	cat, err := newVercelSource(&stubDoer{body: payload}).Fetch(context.Background())
	if err != nil {
		t.Fatalf("Fetch: %v", err)
	}
	if !entryOf(t, cat, SourceVercel, "acme/regional-zero").PriceReferenceOnly {
		t.Error("非空 regional 结构即使内部为 0 也必须标为仅参考")
	}
}

func TestVercelRefreshEmptyEntriesKeepsOldCache(t *testing.T) {
	src := newVercelSource(&stubDoer{body: []byte(`{"data":[{"id":"e","type":"embedding"}]}`)})
	old := NewCatalog(SourceVercel, testFetchedAt, []Entry{{
		Source: SourceVercel, Provider: SourceVercel, ProviderName: "Vercel AI Gateway",
		Model: "acme/old", Currency: CurrencyUSD,
	}}, map[string]ProviderInfo{SourceVercel: {API: vercelAPIBaseURL}})
	m := NewManager(src)
	m.now = func() time.Time { return testFetchedAt }
	m.SetCatalog(old)

	cat, err := m.Refresh(context.Background(), SourceVercel)
	if err == nil {
		t.Fatal("全是非语言/坏条目时应报错")
	}
	if cat != old {
		t.Error("抓取失败应保留旧缓存")
	}
	if got, err := m.Catalog(context.Background(), SourceVercel); err != nil || got != old {
		t.Errorf("Catalog = (%v, %v)，期望旧缓存仍在", got, err)
	}
}

func TestVercelFullIDOnly(t *testing.T) {
	entries := []Entry{{
		Source: SourceVercel, Provider: SourceVercel, ProviderName: "Vercel AI Gateway",
		Model: "acme/chat", Currency: CurrencyUSD,
	}}
	cat := NewCatalog(SourceVercel, testFetchedAt, entries, map[string]ProviderInfo{
		SourceVercel: {API: vercelAPIBaseURL},
	})
	if idx, rule, ok := cat.lookupInProvider(SourceVercel, "acme/chat"); !ok || rule != RuleExact || idx != 0 {
		t.Errorf("完整 ID 匹配 = (%d, %q, %v)", idx, rule, ok)
	}
	for _, q := range []string{"chat", "acme/chat:free", "ACME/CHAT", "acme.chat"} {
		if _, rule, ok := cat.lookupInProvider(SourceVercel, q); ok {
			t.Errorf("%q 不该命中（rule=%q）", q, rule)
		}
	}
}

func TestVercelFetchErrors(t *testing.T) {
	t.Run("状态码不是 200", func(t *testing.T) {
		if _, err := newVercelSource(&stubDoer{status: 500, body: []byte(`{"data":[]}`)}).Fetch(context.Background()); err == nil {
			t.Fatal("期望报错")
		}
	})
	t.Run("空载荷", func(t *testing.T) {
		if _, err := newVercelSource(&stubDoer{body: []byte(`{"data":[]}`)}).Fetch(context.Background()); err == nil {
			t.Fatal("期望报错")
		}
	})
	t.Run("全是非语言或坏条目", func(t *testing.T) {
		for _, body := range []string{
			`{"data":[{"id":"e","type":"embedding"}]}`,
			`{"data":[123]}`,
		} {
			if _, err := newVercelSource(&stubDoer{body: []byte(body)}).Fetch(context.Background()); err == nil {
				t.Errorf("body=%s 期望报错", body)
			}
		}
	})
	t.Run("不是合法 JSON", func(t *testing.T) {
		if _, err := newVercelSource(&stubDoer{body: []byte(`not json`)}).Fetch(context.Background()); err == nil {
			t.Fatal("期望报错")
		}
	})
	t.Run("网络错误", func(t *testing.T) {
		if _, err := newVercelSource(&stubDoer{err: errors.New("boom")}).Fetch(context.Background()); err == nil {
			t.Fatal("期望报错")
		}
	})
}

func TestReadBoundedBody(t *testing.T) {
	got, err := readBoundedBody(strings.NewReader("1234"), 4)
	if err != nil || string(got) != "1234" {
		t.Fatalf("等于上限应成功，得到 (%q, %v)", got, err)
	}
	if _, err := readBoundedBody(strings.NewReader("12345"), 4); !errors.Is(err, errResponseTooLarge) {
		t.Errorf("超过上限 err = %v，期望 %v", err, errResponseTooLarge)
	}
}

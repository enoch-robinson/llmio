package modelmeta

import (
	"errors"
	"strings"
	"testing"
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
	cat := fetchSample(t, SourceVercel, payload, vercelURL, fetchTimeout, 9)
	if _, ok := cat.lower["vercel"]["acme/embedding"]; ok {
		t.Error("非 language 条目不该进入索引")
	}

	chat := entryOf(t, cat, SourceVercel, "acme/chat")
	check(t, "chat.ProviderName", chat.ProviderName, "Vercel AI Gateway")
	checkPtr(t, "chat.InputPrice", chat.InputPrice, new(3.0))
	checkPtr(t, "chat.OutputPrice", chat.OutputPrice, new(15.0))
	// 缓存写是附加费用，不能混进 cache_read。
	checkPtr(t, "chat.CacheReadPrice", chat.CacheReadPrice, new(0.3))
	checkPtr(t, "chat.ToolCall", chat.ToolCall, new(true))
	checkPtr(t, "chat.StructuredOutput", chat.StructuredOutput, new(true))
	checkPtr(t, "chat.Image", chat.Image, new(true))
	check(t, "chat.ContextLimit", chat.ContextLimit, 128000)
	check(t, "chat.OutputLimit", chat.OutputLimit, 4096)
	check(t, "chat.Currency", chat.Currency, CurrencyUSD)
	check(t, "chat.PriceReferenceOnly", chat.PriceReferenceOnly, false)

	free := entryOf(t, cat, SourceVercel, "acme/free")
	checkPtr(t, "free.InputPrice", free.InputPrice, new(0.0))
	checkPtr(t, "free.OutputPrice", free.OutputPrice, new(0.0))
	checkPtr(t, "free.CacheReadPrice", free.CacheReadPrice, nil)
	check(t, "free.PriceReferenceOnly", free.PriceReferenceOnly, false)
	checkPtr(t, "free.ToolCall", free.ToolCall, new(false))
	checkPtr(t, "free.StructuredOutput", free.StructuredOutput, new(false))
	checkPtr(t, "free.Image", free.Image, new(false))

	missing := entryOf(t, cat, SourceVercel, "acme/missing")
	checkPtr(t, "missing.InputPrice", missing.InputPrice, nil)
	checkPtr(t, "missing.OutputPrice", missing.OutputPrice, nil)
	checkPtr(t, "missing.CacheReadPrice", missing.CacheReadPrice, nil)
	checkPtr(t, "missing.ToolCall", missing.ToolCall, nil)
	checkPtr(t, "missing.StructuredOutput", missing.StructuredOutput, nil)
	checkPtr(t, "missing.Image", missing.Image, new(false))
	check(t, "missing.PriceReferenceOnly", missing.PriceReferenceOnly, false)

	dynamic := entryOf(t, cat, SourceVercel, "acme/dynamic")
	checkPtr(t, "dynamic.InputPrice", dynamic.InputPrice, nil)
	checkPtr(t, "dynamic.CacheReadPrice", dynamic.CacheReadPrice, nil)
	checkPtr(t, "dynamic.OutputPrice", dynamic.OutputPrice, new(1.0))
	check(t, "dynamic.PriceReferenceOnly", dynamic.PriceReferenceOnly, true)

	for _, id := range []string{"acme/tiered", "acme/regional", "acme/overrides"} {
		if !entryOf(t, cat, SourceVercel, id).PriceReferenceOnly {
			t.Errorf("%s 的复杂计费应标为仅参考", id)
		}
	}
	if entryOf(t, cat, SourceVercel, "acme/request-zero").PriceReferenceOnly {
		t.Error("request=0 不应标为仅参考")
	}

	extreme := entryOf(t, cat, SourceVercel, "acme/extreme")
	checkPtr(t, "extreme.InputPrice", extreme.InputPrice, nil)
	checkPtr(t, "extreme.OutputPrice", extreme.OutputPrice, nil)
	check(t, "extreme.PriceReferenceOnly", extreme.PriceReferenceOnly, true)
}

func TestVercelRegionalZeroStillReferenceOnly(t *testing.T) {
	payload := []byte(`{"data":[{
		"id":"acme/regional-zero","type":"language",
		"pricing":{"input":"0.000001","output":"0.000002","regional":{"us":{"price":"0"}}}
	}]}`)
	cat, err := (remoteSource{SourceVercel, &stubDoer{body: payload}}).Fetch(t.Context())
	if err != nil {
		t.Fatalf("Fetch: %v", err)
	}
	if !entryOf(t, cat, SourceVercel, "acme/regional-zero").PriceReferenceOnly {
		t.Error("非空 regional 结构即使内部为 0 也必须标为仅参考")
	}
}

func TestVercelRefreshEmptyEntriesKeepsOldCache(t *testing.T) {
	old := NewCatalog(SourceVercel, testFetchedAt, []Entry{{
		Source: SourceVercel, Provider: SourceVercel, ProviderName: "Vercel AI Gateway",
		Model: "acme/old", Currency: CurrencyUSD,
	}}, map[string]ProviderInfo{SourceVercel: {API: vercelAPIBaseURL}})
	checkFailedRefresh(t, old, []byte(`{"data":[{"id":"e","type":"embedding"}]}`), nil)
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
	checkFetchErrors(t, SourceVercel, 500, emptyData, "not json", errors.New("boom"))
	t.Run("全是非语言或坏条目", func(t *testing.T) {
		for _, body := range []string{
			`{"data":[{"id":"e","type":"embedding"}]}`,
			`{"data":[123]}`,
		} {
			src := remoteSource{SourceVercel, &stubDoer{body: []byte(body)}}
			if _, err := src.Fetch(t.Context()); err == nil {
				t.Errorf("body=%s 期望报错", body)
			}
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

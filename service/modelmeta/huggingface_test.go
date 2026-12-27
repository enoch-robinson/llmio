package modelmeta

import (
	"context"
	"strings"
	"testing"
)

const huggingFaceSample = `{
	"data": [{
		"id": "org/model-a",
		"architecture": {"input_modalities": ["text", "image"]},
		"providers": [
			{
				"provider": "anyscale",
				"status": "live",
				"is_free": false,
				"supports_tools": true,
				"supports_structured_output": false,
				"context_length": 1048576,
				"max_completion_tokens": 943718,
				"pricing": {"input": 0.09, "output": 0.36, "input_cache_read": 0.0018}
			},
			{
				"provider": "together",
				"status": "live",
				"is_free": false,
				"supports_tools": true,
				"supports_structured_output": false,
				"context_length": 1048576,
				"max_completion_tokens": 943718,
				"pricing": {"input": 0.09, "output": 0.36, "input_cache_read": 0.0018}
			}
		]
	}]
}`

func mustParseHuggingFace(t *testing.T, body string) *Catalog {
	t.Helper()
	cat, err := parseHuggingFace([]byte(body), testFetchedAt)
	if err != nil {
		t.Fatalf("parseHuggingFace: %v", err)
	}
	return cat
}

func TestParseHuggingFaceOffersAndBase(t *testing.T) {
	cat := mustParseHuggingFace(t, huggingFaceSample)
	check(t, "cat.Source", cat.Source, SourceHuggingFace)
	check(t, "cat.EntryCount", cat.EntryCount, 3)
	if !hasEntry(cat, SourceHuggingFace, "org/model-a:anyscale") {
		t.Error("缺少完整 id:provider 条目 org/model-a:anyscale")
	}
	if !hasEntry(cat, SourceHuggingFace, "org/model-a:together") {
		t.Error("缺少完整 id:provider 条目 org/model-a:together")
	}
	if !hasEntry(cat, SourceHuggingFace, "org/model-a") {
		t.Error("缺少原始 org/model 条目")
	}

	offer := entryOf(t, cat, SourceHuggingFace, "org/model-a:anyscale")
	if offer.ProviderName != huggingFaceProviderName {
		t.Errorf("ProviderName = %q，期望 %q", offer.ProviderName, huggingFaceProviderName)
	}
	checkPrices(t, offer, new(0.09), new(0.0018), new(0.36))
	check(t, "offer.Currency", offer.Currency, CurrencyUSD)
	checkPtr(t, "offer.ToolCall", offer.ToolCall, new(true))
	checkPtr(t, "offer.StructuredOutput", offer.StructuredOutput, new(false))
	checkPtr(t, "offer.Image", offer.Image, new(true))
	check(t, "offer.ContextLimit", offer.ContextLimit, 1048576)
	check(t, "offer.OutputLimit", offer.OutputLimit, 943718)

	base := entryOf(t, cat, SourceHuggingFace, "org/model-a")
	check(t, "base.PriceReferenceOnly", base.PriceReferenceOnly, false)
	checkPtr(t, "base.InputPrice", base.InputPrice, new(0.09))
	checkPtr(t, "base.ToolCall", base.ToolCall, new(true))
	checkPtr(t, "base.StructuredOutput", base.StructuredOutput, new(false))

	if got := cat.providerByURL[normalizeURL(huggingFaceAPI)]; got != SourceHuggingFace {
		t.Errorf("providerByURL = %q，期望 %q", got, SourceHuggingFace)
	}
	if got := cat.providerByHost[hostOf(huggingFaceAPI)]; got != SourceHuggingFace {
		t.Errorf("providerByHost = %q，期望 %q", got, SourceHuggingFace)
	}
}

func TestParseHuggingFacePricingTable(t *testing.T) {
	cases := []struct {
		name       string
		offer      string
		wantInput  *float64
		wantCache  *float64
		wantOutput *float64
		wantRef    bool
	}{
		{
			name:       "显式零价有效",
			offer:      `{"provider":"p","status":"live","pricing":{"input":0,"output":0,"input_cache_read":0}}`,
			wantInput:  new(0.0),
			wantCache:  new(0.0),
			wantOutput: new(0.0),
		},
		{
			name:    "is_free 缺价不当永久免费",
			offer:   `{"provider":"p","status":"live","is_free":true}`,
			wantRef: true,
		},
		{
			name:       "is_free 明确零价也只作参考",
			offer:      `{"provider":"p","status":"live","is_free":true,"pricing":{"input":0,"output":0,"input_cache_read":0}}`,
			wantInput:  new(0.0),
			wantCache:  new(0.0),
			wantOutput: new(0.0),
			wantRef:    true,
		},
		{
			name:       "负数不回填且保留其他已知档",
			offer:      `{"provider":"p","status":"live","pricing":{"input":-0.1,"output":0.36,"input_cache_read":-1}}`,
			wantOutput: new(0.36),
		},
		{
			name:       "非法类型与 null 不回填且保留已知档",
			offer:      `{"provider":"p","status":"live","pricing":{"input":"0.2","output":0.36,"input_cache_read":null}}`,
			wantOutput: new(0.36),
		},
		{
			name:       "唯一 live 缺缓存价时保留输入输出",
			offer:      `{"provider":"p","status":"live","pricing":{"input":0.1,"output":0.2}}`,
			wantInput:  new(0.1),
			wantOutput: new(0.2),
		},
		{
			name:  "pricing 缺失",
			offer: `{"provider":"p","status":"live","is_free":false}`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			body := `{"data":[{"id":"org/m","providers":[` + tc.offer + `]}]}`
			cat := mustParseHuggingFace(t, body)

			for _, id := range []string{"org/m:p", "org/m"} {
				e := entryOf(t, cat, SourceHuggingFace, id)
				checkPrices(t, e, tc.wantInput, tc.wantCache, tc.wantOutput)
				check(t, id+" PriceReferenceOnly", e.PriceReferenceOnly, tc.wantRef)
			}
		})
	}
}

func TestParseHuggingFacePriceReferenceOnlyTable(t *testing.T) {
	cases := []struct {
		name           string
		providers      string
		wantRefOnly    bool
		wantInput      *float64
		wantCache      *float64
		wantOutput     *float64
		wantTool       *bool
		wantStructured *bool
	}{
		{
			name: "所有 live 报价一致才填原始模型价",
			providers: `[
				{"provider":"a","status":"live","supports_tools":true,"supports_structured_output":false,"pricing":{"input":1,"output":2,"input_cache_read":0.5}},
				{"provider":"b","status":"live","supports_tools":true,"supports_structured_output":false,"pricing":{"input":1,"output":2,"input_cache_read":0.5}}
			]`,
			wantInput:      new(1.0),
			wantCache:      new(0.5),
			wantOutput:     new(2.0),
			wantTool:       new(true),
			wantStructured: new(false),
		},
		{
			name: "价格不一致时不取首家或最低价",
			providers: `[
				{"provider":"a","status":"live","pricing":{"input":0.1,"output":0.2,"input_cache_read":0.05}},
				{"provider":"b","status":"live","pricing":{"input":0.9,"output":0.2,"input_cache_read":0.05}}
			]`,
			wantRefOnly: true,
		},
		{
			name: "缓存价一方有值另一方缺失视为冲突整组不填",
			providers: `[
				{"provider":"a","status":"live","pricing":{"input":0.1,"output":0.2,"input_cache_read":0.05}},
				{"provider":"b","status":"live","pricing":{"input":0.1,"output":0.2}}
			]`,
			wantRefOnly: true,
		},
		{
			name: "多家缓存价都缺失时保留一致的输入输出",
			providers: `[
				{"provider":"a","status":"live","pricing":{"input":1,"output":2}},
				{"provider":"b","status":"live","pricing":{"input":1,"output":2}}
			]`,
			wantInput:  new(1.0),
			wantOutput: new(2.0),
		},
		{
			name: "缓存价各不相同视为冲突",
			providers: `[
				{"provider":"a","status":"live","pricing":{"input":0.1,"output":0.2,"input_cache_read":0.05}},
				{"provider":"b","status":"live","pricing":{"input":0.1,"output":0.2,"input_cache_read":0.06}}
			]`,
			wantRefOnly: true,
		},
		{
			name: "非 live offer 不参与价格和一致判断",
			providers: `[
				{"provider":"a","status":"live","pricing":{"input":0.1,"output":0.2,"input_cache_read":0.05}},
				{"provider":"b","status":"offline","pricing":{"input":9,"output":9,"input_cache_read":9}}
			]`,
			wantInput:  new(0.1),
			wantCache:  new(0.05),
			wantOutput: new(0.2),
		},
		{
			name: "能力布尔不一致时原始模型能力留空但保留一致价",
			providers: `[
				{"provider":"a","status":"live","supports_tools":true,"supports_structured_output":true,"pricing":{"input":0.1,"output":0.2,"input_cache_read":0.05}},
				{"provider":"b","status":"live","supports_tools":false,"pricing":{"input":0.1,"output":0.2,"input_cache_read":0.05}}
			]`,
			wantInput:  new(0.1),
			wantCache:  new(0.05),
			wantOutput: new(0.2),
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			body := `{"data":[{"id":"org/m","architecture":{"input_modalities":["image"]},"providers":` + tc.providers + `}]}`
			cat := mustParseHuggingFace(t, body)
			base := entryOf(t, cat, SourceHuggingFace, "org/m")
			check(t, "base.PriceReferenceOnly", base.PriceReferenceOnly, tc.wantRefOnly)
			checkPrices(t, base, tc.wantInput, tc.wantCache, tc.wantOutput)
			if tc.wantRefOnly && (base.InputPrice != nil || base.CacheReadPrice != nil || base.OutputPrice != nil) {
				t.Error("冲突时三档价格必须全为空")
			}
			checkPtr(t, "ToolCall", base.ToolCall, tc.wantTool)
			checkPtr(t, "StructuredOutput", base.StructuredOutput, tc.wantStructured)
			checkPtr(t, "base.Image", base.Image, new(true))
		})
	}
}

func TestParseHuggingFaceSkipsNonLiveAndKeepsOrganizationsSeparate(t *testing.T) {
	body := `{
		"data": [
			{"id":"org-a/shared","providers":[
				{"provider":"fast","status":"live","pricing":{"input":1,"output":1,"input_cache_read":1}},
				{"provider":"staging","status":"staging","pricing":{"input":1,"output":1,"input_cache_read":1}}
			]},
			{"id":"org-b/shared","providers":[
				{"provider":"fast","status":"live","pricing":{"input":1,"output":1,"input_cache_read":1}}
			]},
			{"id":"org-c/no-live","providers":[
				{"provider":"fast","status":"offline"}
			]},
			{"id":"","providers":[
				{"provider":"fast","status":"live","pricing":{"input":1,"output":1,"input_cache_read":1}}
			]}
		]
	}`
	cat := mustParseHuggingFace(t, body)

	for _, model := range []string{"org-a/shared:fast", "org-a/shared", "org-b/shared:fast", "org-b/shared"} {
		if !hasEntry(cat, SourceHuggingFace, model) {
			t.Errorf("缺少条目 %s", model)
		}
	}
	for _, model := range []string{"org-a/shared:staging", "org-c/no-live", "org-c/no-live:fast", "shared:fast", "shared"} {
		if hasEntry(cat, SourceHuggingFace, model) {
			t.Errorf("不该存在条目 %s", model)
		}
	}
	check(t, "cat.EntryCount", cat.EntryCount, 4)
}

func TestParseHuggingFaceMissingFieldsStayNil(t *testing.T) {
	cases := []struct {
		name      string
		model     string
		wantImage *bool
		wantTools *bool
	}{
		{
			name:      "architecture 缺失时 Image 为 nil",
			model:     `{"id":"org/m","providers":[{"provider":"p","status":"live"}]}`,
			wantImage: nil,
			wantTools: nil,
		},
		{
			name:      "显式空 modalites 是 false 不是 nil",
			model:     `{"id":"org/m","architecture":{"input_modalities":[]},"providers":[{"provider":"p","status":"live","supports_tools":false}]}`,
			wantImage: new(false),
			wantTools: new(false),
		},
		{
			name:      "仅文本 modalites",
			model:     `{"id":"org/m","architecture":{"input_modalities":["text"]},"providers":[{"provider":"p","status":"live"}]}`,
			wantImage: new(false),
			wantTools: nil,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cat := mustParseHuggingFace(t, `{"data":[`+tc.model+`]}`)
			offer := entryOf(t, cat, SourceHuggingFace, "org/m:p")
			checkPtr(t, "Image", offer.Image, tc.wantImage)
			checkPtr(t, "ToolCall", offer.ToolCall, tc.wantTools)
		})
	}
}

func TestHuggingFaceFetch(t *testing.T) {
	fetchSample(t, SourceHuggingFace, []byte(huggingFaceSample), huggingFaceURL, fetchTimeout, 3)
}

func TestHuggingFaceFetchErrorsTable(t *testing.T) {
	checkFetchErrors(t, SourceHuggingFace, 503, emptyData, "{", context.DeadlineExceeded)
}

func TestParseHuggingFaceNoLiveModelsFails(t *testing.T) {
	cases := []struct {
		name string
		body string
	}{
		{
			name: "只有非 live offer",
			body: `{"data":[{"id":"org/m","providers":[{"provider":"p","status":"offline"}]}]}`,
		},
		{
			name: "live 但提供商名为空",
			body: `{"data":[{"id":"org/m","providers":[{"provider":"","status":"live","pricing":{"input":1,"output":1,"input_cache_read":1}}]}]}`,
		},
		{
			name: "live 但模型 id 为空",
			body: `{"data":[{"id":"","providers":[{"provider":"p","status":"live","pricing":{"input":1,"output":1,"input_cache_read":1}}]}]}`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := parseHuggingFace([]byte(tc.body), testFetchedAt)
			if err == nil {
				t.Fatal("期望返回错误，不能产出空目录")
			}
			if !strings.Contains(err.Error(), "no live models") {
				t.Errorf("err = %q，期望包含 no live models", err)
			}
		})
	}
}

func TestHuggingFaceEmptyResultKeepsOldCache(t *testing.T) {
	old := mustParseHuggingFace(t, huggingFaceSample)
	checkFailedRefresh(t, old, []byte(`{"data":[{"id":"org/m","providers":[{"provider":"p","status":"offline"}]}]}`), nil)
}

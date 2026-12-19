package modelmeta

import (
	"bytes"
	"context"
	"errors"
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
	if cat.Source != SourceHuggingFace {
		t.Errorf("Source = %q，期望 %q", cat.Source, SourceHuggingFace)
	}
	if cat.EntryCount != 3 {
		t.Errorf("EntryCount = %d，期望 3（2 个 live offer + 1 个原始模型）", cat.EntryCount)
	}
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
	if got := floatValue(t, offer.InputPrice); got != 0.09 {
		t.Errorf("InputPrice = %v，期望 0.09（单位已是 USD/百万，不可乘 1e6）", got)
	}
	if got := floatValue(t, offer.CacheReadPrice); got != 0.0018 {
		t.Errorf("CacheReadPrice = %v，期望 0.0018", got)
	}
	if got := floatValue(t, offer.OutputPrice); got != 0.36 {
		t.Errorf("OutputPrice = %v，期望 0.36", got)
	}
	if offer.Currency != CurrencyUSD {
		t.Errorf("Currency = %q，期望 %q", offer.Currency, CurrencyUSD)
	}
	if !boolValue(t, offer.ToolCall) {
		t.Error("ToolCall 期望 true")
	}
	if boolValue(t, offer.StructuredOutput) {
		t.Error("StructuredOutput 期望 false")
	}
	if !boolValue(t, offer.Image) {
		t.Error("Image 期望 true（input_modalities 含 image）")
	}
	if offer.ContextLimit != 1048576 || offer.OutputLimit != 943718 {
		t.Errorf("limits = (%d, %d)，期望 (1048576, 943718)", offer.ContextLimit, offer.OutputLimit)
	}

	base := entryOf(t, cat, SourceHuggingFace, "org/model-a")
	if base.PriceReferenceOnly {
		t.Error("所有 live offer 三档报价一致，PriceReferenceOnly 应为 false")
	}
	if got := floatValue(t, base.InputPrice); got != 0.09 {
		t.Errorf("原始模型 InputPrice = %v，期望 0.09", got)
	}
	if !boolValue(t, base.ToolCall) || boolValue(t, base.StructuredOutput) {
		t.Errorf("原始模型能力 = (tool=%v, structured=%v)，期望 (true, false)", base.ToolCall, base.StructuredOutput)
	}

	if got := cat.providerByURL[normalizeURL(huggingFaceAPI)]; got != SourceHuggingFace {
		t.Errorf("providerByURL = %q，期望 %q", got, SourceHuggingFace)
	}
	if got := cat.providerByHost[hostOf(huggingFaceAPI)]; got != SourceHuggingFace {
		t.Errorf("providerByHost = %q，期望 %q", got, SourceHuggingFace)
	}
}

func TestParseHuggingFacePricingTable(t *testing.T) {
	cases := []struct {
		name          string
		offer         string
		wantInput     *float64
		wantCache     *float64
		wantOutput    *float64
		wantOfferRef  bool
		wantBaseInput *float64
		wantBaseCache *float64
		wantBaseOut   *float64
		wantBaseRef   bool
	}{
		{
			name:          "显式零价有效",
			offer:         `{"provider":"p","status":"live","pricing":{"input":0,"output":0,"input_cache_read":0}}`,
			wantInput:     new(float64(0)),
			wantCache:     new(float64(0)),
			wantOutput:    new(float64(0)),
			wantBaseInput: new(float64(0)),
			wantBaseCache: new(float64(0)),
			wantBaseOut:   new(float64(0)),
		},
		{
			name:         "is_free 缺价不当永久免费",
			offer:        `{"provider":"p","status":"live","is_free":true}`,
			wantOfferRef: true,
			wantBaseRef:  true,
		},
		{
			name:          "is_free 明确零价也只作参考",
			offer:         `{"provider":"p","status":"live","is_free":true,"pricing":{"input":0,"output":0,"input_cache_read":0}}`,
			wantInput:     new(float64(0)),
			wantCache:     new(float64(0)),
			wantOutput:    new(float64(0)),
			wantOfferRef:  true,
			wantBaseInput: new(float64(0)),
			wantBaseCache: new(float64(0)),
			wantBaseOut:   new(float64(0)),
			wantBaseRef:   true,
		},
		{
			name:        "负数不回填且保留其他已知档",
			offer:       `{"provider":"p","status":"live","pricing":{"input":-0.1,"output":0.36,"input_cache_read":-1}}`,
			wantOutput:  new(0.36),
			wantBaseOut: new(0.36),
		},
		{
			name:        "非法类型与 null 不回填且保留已知档",
			offer:       `{"provider":"p","status":"live","pricing":{"input":"0.2","output":0.36,"input_cache_read":null}}`,
			wantOutput:  new(0.36),
			wantBaseOut: new(0.36),
		},
		{
			name:          "唯一 live 缺缓存价时保留输入输出",
			offer:         `{"provider":"p","status":"live","pricing":{"input":0.1,"output":0.2}}`,
			wantInput:     new(0.1),
			wantOutput:    new(0.2),
			wantBaseInput: new(0.1),
			wantBaseOut:   new(0.2),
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

			offer := entryOf(t, cat, SourceHuggingFace, "org/m:p")
			checkFloatPtr(t, "InputPrice", offer.InputPrice, tc.wantInput)
			checkFloatPtr(t, "CacheReadPrice", offer.CacheReadPrice, tc.wantCache)
			checkFloatPtr(t, "OutputPrice", offer.OutputPrice, tc.wantOutput)
			if offer.PriceReferenceOnly != tc.wantOfferRef {
				t.Errorf("offer PriceReferenceOnly = %v，期望 %v", offer.PriceReferenceOnly, tc.wantOfferRef)
			}

			base := entryOf(t, cat, SourceHuggingFace, "org/m")
			checkFloatPtr(t, "base InputPrice", base.InputPrice, tc.wantBaseInput)
			checkFloatPtr(t, "base CacheReadPrice", base.CacheReadPrice, tc.wantBaseCache)
			checkFloatPtr(t, "base OutputPrice", base.OutputPrice, tc.wantBaseOut)
			if base.PriceReferenceOnly != tc.wantBaseRef {
				t.Errorf("base PriceReferenceOnly = %v，期望 %v", base.PriceReferenceOnly, tc.wantBaseRef)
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
			wantInput:      new(float64(1)),
			wantCache:      new(0.5),
			wantOutput:     new(float64(2)),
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
			wantInput:  new(float64(1)),
			wantOutput: new(float64(2)),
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
			if base.PriceReferenceOnly != tc.wantRefOnly {
				t.Errorf("PriceReferenceOnly = %v，期望 %v", base.PriceReferenceOnly, tc.wantRefOnly)
			}
			checkFloatPtr(t, "InputPrice", base.InputPrice, tc.wantInput)
			checkFloatPtr(t, "CacheReadPrice", base.CacheReadPrice, tc.wantCache)
			checkFloatPtr(t, "OutputPrice", base.OutputPrice, tc.wantOutput)
			if tc.wantRefOnly && (base.InputPrice != nil || base.CacheReadPrice != nil || base.OutputPrice != nil) {
				t.Error("冲突时三档价格必须全为空")
			}
			checkBoolPtr(t, "ToolCall", base.ToolCall, tc.wantTool)
			checkBoolPtr(t, "StructuredOutput", base.StructuredOutput, tc.wantStructured)
			if base.Image == nil || !*base.Image {
				t.Errorf("Image = %v，期望 true（来自 architecture）", base.Image)
			}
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
	if cat.EntryCount != 4 {
		t.Errorf("EntryCount = %d，期望 4", cat.EntryCount)
	}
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
			checkBoolPtr(t, "Image", offer.Image, tc.wantImage)
			checkBoolPtr(t, "ToolCall", offer.ToolCall, tc.wantTools)
		})
	}
}

func TestHuggingFaceFetch(t *testing.T) {
	stub := &stubDoer{status: 200, body: []byte(huggingFaceSample)}
	src := newHuggingFaceSource(stub)
	if src.Name() != SourceHuggingFace {
		t.Errorf("Name = %q，期望 %q", src.Name(), SourceHuggingFace)
	}

	cat, err := src.Fetch(context.Background())
	if err != nil {
		t.Fatalf("Fetch: %v", err)
	}
	if stub.gotURL != huggingFaceURL {
		t.Errorf("URL = %q，期望固定端点 %q", stub.gotURL, huggingFaceURL)
	}
	if stub.gotAccept != "application/json" {
		t.Errorf("Accept = %q，期望 application/json", stub.gotAccept)
	}
	if got := stub.gotHeaders.Get("Authorization"); got != "" {
		t.Errorf("不该带凭据，Authorization = %q", got)
	}
	if got := stub.gotHeaders.Get("Cookie"); got != "" {
		t.Errorf("不该带 Cookie，Cookie = %q", got)
	}
	if cat.Source != SourceHuggingFace || cat.EntryCount != 3 {
		t.Errorf("目录 = (%q, %d)，期望 (%q, 3)", cat.Source, cat.EntryCount, SourceHuggingFace)
	}
}

func TestHuggingFaceFetchErrorsTable(t *testing.T) {
	tooLarge := bytes.Repeat([]byte(" "), maxResponseBytes+1)
	cases := []struct {
		name    string
		doer    *stubDoer
		wantErr string
		wantIs  error
	}{
		{
			name:    "非 200",
			doer:    &stubDoer{status: 503, body: []byte(`{"data":[]}`)},
			wantErr: "status code 503",
		},
		{
			name:    "JSON 异常",
			doer:    &stubDoer{body: []byte(`{`)},
			wantErr: "decode",
		},
		{
			name:    "空 payload",
			doer:    &stubDoer{body: []byte(`{"data":[]}`)},
			wantErr: "empty payload",
		},
		{
			name:    "响应体过大",
			doer:    &stubDoer{body: tooLarge},
			wantErr: "response body too large",
		},
		{
			name:    "客户端超时或网络异常",
			doer:    &stubDoer{err: context.DeadlineExceeded},
			wantErr: "deadline exceeded",
			wantIs:  context.DeadlineExceeded,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := newHuggingFaceSource(tc.doer).Fetch(context.Background())
			if err == nil {
				t.Fatal("期望返回错误")
			}
			if !strings.Contains(err.Error(), tc.wantErr) {
				t.Errorf("err = %q，期望包含 %q", err, tc.wantErr)
			}
			if tc.wantIs != nil && !errors.Is(err, tc.wantIs) {
				t.Errorf("err = %v，期望 errors.Is(%v)", err, tc.wantIs)
			}
		})
	}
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
	stub := &stubDoer{
		body: []byte(`{"data":[{"id":"org/m","providers":[{"provider":"p","status":"offline"}]}]}`),
	}
	m := NewManager(newHuggingFaceSource(stub))
	m.SetCatalog(old)

	got, err := m.Refresh(context.Background(), SourceHuggingFace)
	if err == nil {
		t.Fatal("空目录抓取应返回错误")
	}
	if got != old {
		t.Error("抓取失败时应沿用旧的缓存目录，不能被空目录替换")
	}
}

func checkFloatPtr(t *testing.T, name string, got, want *float64) {
	t.Helper()
	if want == nil {
		if got != nil {
			t.Errorf("%s = %v，期望 nil", name, *got)
		}
		return
	}
	if got == nil {
		t.Errorf("%s = nil，期望 %v", name, *want)
		return
	}
	if *got != *want {
		t.Errorf("%s = %v，期望 %v", name, *got, *want)
	}
}

func checkBoolPtr(t *testing.T, name string, got, want *bool) {
	t.Helper()
	if want == nil {
		if got != nil {
			t.Errorf("%s = %v，期望 nil", name, *got)
		}
		return
	}
	if got == nil {
		t.Errorf("%s = nil，期望 %v", name, *want)
		return
	}
	if *got != *want {
		t.Errorf("%s = %v，期望 %v", name, *got, *want)
	}
}

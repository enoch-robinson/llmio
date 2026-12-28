package quota

import (
	"encoding/base64"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestFillPlaceholders(t *testing.T) {
	vars := HTTPAdapterVars{APIKey: "sk-1", BaseURL: "https://api.x", ID: "p1", Name: "P"}

	fill := func(text string) string {
		return Fill(text, vars)
	}
	checkExamples(t, fill, []example[string, string]{
		{"空串", "", ""},
		{"无占位符", "https://api.x/v1/usage", "https://api.x/v1/usage"},
		{"baseUrl", "{{baseUrl}}/user/balance", "https://api.x/user/balance"},
		{"apiKey", "Bearer {{apiKey}}", "Bearer sk-1"},
		{"多占位符", "{{id}}-{{name}}", "p1-P"},
		{"未提供的原样保留", "{{apiKey}}/{{missing}}", "sk-1/{{missing}}"},
		{"变量名含空格不认", "{{ apiKey }}", "{{ apiKey }}"},
		{"变量名含中文不认", "{{中文}}", "{{中文}}"},
		{"未闭合", "{{apiKey", "{{apiKey"},
		{"只有一个右括号", "{{apiKey}", "{{apiKey}"},
		{"单花括号", "{apiKey}", "{apiKey}"},
		{"空变量名", "{{}}", "{{}}"},
		{"混合", "a{{apiKey}}b{{}}c", "ask-1b{{}}c"},
	})
}

func TestIsValidVarName(t *testing.T) {
	for _, s := range []string{"a", "A1", "_x", "apiKey"} {
		if !isValidVarName(s) {
			t.Fatalf("%q 应为合法变量名", s)
		}
	}
	for _, s := range []string{"", "a b", "中", "a-b", "a.b"} {
		if isValidVarName(s) {
			t.Fatalf("%q 应为非法变量名", s)
		}
	}
}

func TestPick(t *testing.T) {
	obj := map[string]any{
		"a":   map[string]any{"b": map[string]any{"c": 42}},
		"arr": []any{map[string]any{"v": "x"}, map[string]any{"v": "y"}},
		"n":   nil,
		"s":   "str",
	}

	pick := func(path string) any {
		return Pick(obj, path)
	}
	checkExamples(t, pick, []example[string, any]{
		{"空路径取不到", "", nil},
		{"深层路径", "a.b.c", 42},
		{"中间层对象", "a.b", map[string]any{"c": 42}},
		{"键不存在", "a.x", nil},
		{"数组下标 0", "arr.0.v", "x"},
		{"数组下标 1", "arr.1.v", "y"},
		{"数组下标越界", "arr.5.v", nil},
		{"数组下标非数字", "arr.x.v", nil},
		{"值为 nil 时取不到", "n.x", nil},
		{"中间不是容器", "s.x", nil},
		{"空段被忽略", "a..c", nil},
	})

	t.Run("全空段返回原对象", func(t *testing.T) {
		got := Pick(obj, "..")
		if _, ok := got.(map[string]any); !ok {
			t.Fatalf("期望原对象，实得 %#v", got)
		}
	})
}

func TestParseIndex(t *testing.T) {
	for _, s := range []string{"0", "12", "999"} {
		if _, err := parseIndex(s); err != nil {
			t.Fatalf("%q 应能解析", s)
		}
	}
	for _, s := range []string{"", "x", "1a", "99999999"} {
		if _, err := parseIndex(s); err == nil {
			t.Fatalf("%q 应解析失败", s)
		}
	}
}

func TestMapRow(t *testing.T) {
	row := map[string]any{
		"used":  10,
		"total": 100,
		"deep":  map[string]any{"x": "y"},
		"nilv":  nil,
	}
	mapping := map[string]any{
		"used":    "used",
		"total":   "total",
		"nested":  "deep.x",
		"literal": "=字面量",
		"empty":   "",
		"skipped": "not.there",
		"nilpath": "nilv",
		"number":  123,
		"bareEq":  "=",
	}

	out := MapRow(row, mapping)

	if out["used"] != 10 || out["total"] != 100 {
		t.Fatalf("直接路径映射不符: %#v", out)
	}
	requireEqual(t, out["nested"], "y")
	requireEqual(t, out["literal"], "字面量")
	requireEqual(t, out["bareEq"], "")
	for _, k := range []string{"empty", "skipped", "nilpath", "number"} {
		if _, has := out[k]; has {
			t.Fatalf("键 %q 不应出现在结果里: %#v", k, out)
		}
	}
}

func TestExtractItems(t *testing.T) {
	for _, tc := range []struct {
		name  string
		input any
		path  string
		want  string
	}{
		{"itemsPath 取不到时报错", map[string]any{"a": 1}, "nope", "nope"},
		{"取到标量时报错", "scalar", "x", "x"},
		{"无 itemsPath 且响应是标量时报错", 42, "", "(空)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := extractItems(tc.input, HTTPAdapterConfig{ItemsPath: tc.path})
			requireErrorContains(t, err, tc.want)
		})
	}
	for _, tc := range []struct {
		name  string
		input any
		cfg   HTTPAdapterConfig
		want  []map[string]any
	}{
		{
			name:  "裸数组",
			input: []any{map[string]any{"used": 1}, map[string]any{"used": 2}},
			want: []map[string]any{
				{"id": "item-1", "label": "item-1", "used": 1},
				{"id": "item-2", "label": "item-2", "used": 2},
			},
		},
		{
			name:  "单个对象当一条",
			input: map[string]any{"used": 7},
			want:  []map[string]any{{"id": "item-1", "label": "item-1", "used": 7}},
		},
		{
			name:  "itemsPath 取嵌套数组",
			input: map[string]any{"data": map[string]any{"items": []any{map[string]any{"used": 3}}}},
			cfg:   HTTPAdapterConfig{ItemsPath: "data.items"},
			want:  []map[string]any{{"id": "item-1", "label": "item-1", "used": 3}},
		},
		{
			name:  "数组元素非对象则跳过",
			input: []any{42, map[string]any{"used": 1}, "str"},
			want:  []map[string]any{{"id": "item-2", "label": "item-2", "used": 1}},
		},
		{
			name:  "constants 被 map 覆盖",
			input: map[string]any{"u": "CNY"},
			cfg: HTTPAdapterConfig{
				Constants: map[string]any{"unit": "USD", "window": "total"},
				Map:       map[string]any{"unit": "u"},
			},
			want: []map[string]any{{"id": "item-1", "label": "item-1", "unit": "CNY", "window": "total"}},
		},
		{
			name:  "map 是白名单不透传未映射字段",
			input: map[string]any{"id": "mine", "used": 3},
			cfg:   HTTPAdapterConfig{Map: map[string]any{"used": "used"}},
			want:  []map[string]any{{"id": "item-1", "label": "item-1", "used": 3}},
		},
		{
			name:  "map 定义了 id 且无 label 时 label 跟随 id",
			input: map[string]any{"k": "abc"},
			cfg:   HTTPAdapterConfig{Map: map[string]any{"id": "k", "used": "used"}},
			want:  []map[string]any{{"id": "abc", "label": "abc"}},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			items, err := extractItems(tc.input, tc.cfg)
			requireNoError(t, err)
			requireEqual(t, items, tc.want)
		})
	}
	t.Run("map 为空时整行透传", func(t *testing.T) {
		items, err := extractItems(map[string]any{"used": 25, "total": 100, "unit": "%"}, HTTPAdapterConfig{})
		requireNoError(t, err)
		requireEqual(t, items[0]["used"], 25)
		checkNormalizedPercent(t, items, 25)
	})
}

func checkNormalizedPercent(t *testing.T, rows []map[string]any, want float64) {
	t.Helper()
	items := mustNormalize(t, rows, NormalizeOptions{})
	requireEqual(t, len(items), 1)
	requireEqual(t, items[0].Percent, new(want))
}

func TestItemsPathLabel(t *testing.T) {
	requireEqual(t, itemsPathLabel(""), "(空)")
	requireEqual(t, itemsPathLabel("a.b"), "a.b")
}

func TestToStrForHeader(t *testing.T) {
	requireEqual(t, toStrForHeader("x"), "x")
	requireEqual(t, toStrForHeader(12), "12")
	requireEqual(t, toStrForHeader(make(chan int)), "")
}

func TestSortedKeys(t *testing.T) {
	got := SortedKeys(map[string]any{"c": 1, "a": 2, "b": 3})
	want := []string{"a", "b", "c"}
	requireEqual(t, got, want)
}

// recordedReq 记录服务端收到的请求。
//
// 必须在 handler 内部就把 body 读出来：请求返回后 r.Body 已被消费，读不到内容。
type recordedReq struct {
	Method string
	Path   string
	// RawQuery 是服务端收到的查询串（不含 "?"）。查询参数是拼在 URL 上的，
	// 不打点就只能从 Items 反推，而"参数有没有真的发出去"恰恰是这里要断言的。
	RawQuery string
	Headers  http.Header
	Body     string
}

func newJSONServer(t *testing.T, status int, body string) (*httptest.Server, *recordedReq) {
	t.Helper()
	rec := &recordedReq{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		rec.Method = r.Method
		rec.Path = r.URL.Path
		rec.RawQuery = r.URL.RawQuery
		rec.Headers = r.Header.Clone()
		rec.Body = string(b)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	return srv, rec
}

func TestRunHTTPMissingURL(t *testing.T) {
	if _, err := RunHTTP(HTTPAdapterConfig{}, HTTPAdapterVars{}, nil); err == nil {
		t.Fatal("未配置 url 应报错")
	}
	if _, err := RunHTTP(HTTPAdapterConfig{URL: "{{missing}}"}, HTTPAdapterVars{}, nil); err == nil {
		t.Fatal("插值后为空应报错")
	}
}

func TestRunHTTPSuccessBearerDefault(t *testing.T) {
	// 注意：不能用 unit:% 搭 used/total —— 契约规定 % 单位下 remaining 本身就是百分比，
	// used/total 会被当成「剩余 4%」。这里用普通数值验证百分比推导。
	srv, rec := newJSONServer(t, 200, `{"items":[{"used":25,"total":100}]}`)

	res, err := RunHTTP(HTTPAdapterConfig{
		URL:       srv.URL + "/usage",
		ItemsPath: "items",
		Auth:      HTTPAuth{Type: "bearer"},
	}, HTTPAdapterVars{APIKey: "sk-abc"}, nil)
	requireNoError(t, err)
	requireEqual(t, len(res.Items), 1)
	requireEqual(t, rec.Headers.Get("Authorization"), "Bearer sk-abc")
	requireEqual(t, rec.Headers.Get("Accept"), "application/json")
	if res.Raw == nil {
		t.Fatal("应带回原始响应体")
	}

	checkNormalizedPercent(t, res.Items, 25)
}

func recordedHTTP(t *testing.T, cfg HTTPAdapterConfig, vars HTTPAdapterVars) *recordedReq {
	t.Helper()
	srv, rec := newJSONServer(t, 200, `{}`)
	cfg.URL = srv.URL + cfg.URL
	_, err := RunHTTP(cfg, vars, nil)
	requireNoError(t, err)
	return rec
}

func TestRunHTTPAuthTypes(t *testing.T) {
	basic := "Basic " + base64.StdEncoding.EncodeToString([]byte("u1:p1"))
	for _, tc := range []struct {
		name   string
		auth   HTTPAuth
		key    string
		header string
		want   string
	}{
		{"类型留空且有密钥则按 bearer", HTTPAuth{}, "k", "Authorization", "Bearer k"},
		{"类型留空且无密钥则不加头", HTTPAuth{}, "", "Authorization", ""},
		{"header 型默认头名", HTTPAuth{Type: "header"}, "k", "x-api-key", "k"},
		{"header 型自定义头名", HTTPAuth{Type: "header", Header: "X-Token"}, "k", "X-Token", "k"},
		{"bearer 型 token 为空时不加头", HTTPAuth{Type: "bearer"}, "", "Authorization", ""},
		{"basic 型", HTTPAuth{Type: "basic", User: "u1"}, "p1", "Authorization", basic},
		{"none 型", HTTPAuth{Type: "none"}, "k", "Authorization", ""},
		{
			name:   "token 模板可插值",
			auth:   HTTPAuth{Type: "header", Header: "X-K", Token: "tok-{{apiKey}}"},
			key:    "z",
			header: "X-K",
			want:   "tok-z",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := recordedHTTP(t, HTTPAdapterConfig{Auth: tc.auth}, HTTPAdapterVars{APIKey: tc.key})
			requireEqual(t, rec.Headers.Get(tc.header), tc.want)
		})
	}
}

func TestRunHTTPHeadersInterpolated(t *testing.T) {
	rec := recordedHTTP(t, HTTPAdapterConfig{
		Headers: map[string]any{"X-Org": "{{id}}", "X-Num": 7},
	}, HTTPAdapterVars{ID: "p9"})
	requireEqual(t, rec.Headers.Get("X-Org"), "p9")
	requireEqual(t, rec.Headers.Get("X-Num"), "7")
}

// 查询参数原先**根本没被读**：http 类型的编辑器能填、配置里也存着，
// 但从 toHTTPConfig 到这里一路被丢掉，填了等于没填且没有任何提示。
// 因此这一组既钉"发得出去"，也钉两种写法与空值/已有 ? 的边界。
func TestRunHTTPQueryAppended(t *testing.T) {
	for _, tc := range []struct {
		name  string
		path  string
		query any
		vars  HTTPAdapterVars
		want  string
	}{
		{
			name:  "对象形式按 URL 编码拼在 url 之后",
			path:  "/usage",
			query: map[string]any{"page": 1, "key": "a b"},
			want:  "key=a+b&page=1",
		},
		{
			name:  "字符串形式原样附加",
			path:  "/usage",
			query: "page=2&size=5",
			want:  "page=2&size=5",
		},
		{
			name:  "url 上已有查询串时接 & 而不是 ?",
			path:  "/usage?token=t",
			query: map[string]any{"page": 1},
			want:  "token=t&page=1",
		},
		{
			name:  "空值跳过",
			path:  "/usage",
			query: map[string]any{"keep": "1", "drop": ""},
			want:  "keep=1",
		},
		{name: "未配置查询串时保持原样", path: "/usage", want: ""},
		// 这条是**刻意的差别**而非遗漏：内置适配器也只对 url/header 做 Fill，
		// 查询值原样发出。两边保持一致，免得同一份配置换个类型就变个行为。
		{
			name:  "占位符在 url 里插值，查询值不插值（与内置适配器一致）",
			path:  "/usage/{{id}}",
			query: "k={{id}}",
			vars:  HTTPAdapterVars{ID: "p9"},
			want:  "k={{id}}",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := recordedHTTP(t, HTTPAdapterConfig{URL: tc.path, Query: tc.query}, tc.vars)
			requireEqual(t, rec.RawQuery, tc.want)
		})
	}
}

func TestRunHTTPMethodDefaultIsGet(t *testing.T) {
	rec := recordedHTTP(t, HTTPAdapterConfig{}, HTTPAdapterVars{})
	requireEqual(t, rec.Method, http.MethodGet)
}

func TestRunHTTPPostStringBodyInterpolated(t *testing.T) {
	rec := recordedHTTP(t, HTTPAdapterConfig{
		Method: "post",
		Body:   `{"key":"{{apiKey}}"}`,
	}, HTTPAdapterVars{APIKey: "sk-x"})
	requireEqual(t, rec.Method, http.MethodPost)
	requireEqual(t, rec.Body, `{"key":"sk-x"}`)
	requireEqual(t, rec.Headers.Get("Content-Type"), "application/json")
}

func TestRunHTTPPostObjectBodyNotInterpolated(t *testing.T) {
	rec := recordedHTTP(t, HTTPAdapterConfig{
		Method: http.MethodPost,
		Body:   map[string]any{"k": "{{apiKey}}"},
	}, HTTPAdapterVars{APIKey: "sk-x"})
	requireEqual(t, rec.Body, `{"k":"{{apiKey}}"}`)
}

func TestRunHTTPGetIgnoresBody(t *testing.T) {
	rec := recordedHTTP(t, HTTPAdapterConfig{Body: map[string]any{"k": 1}}, HTTPAdapterVars{})
	requireEqual(t, rec.Body, "")
}

func TestRunHTTPBodyMarshalError(t *testing.T) {
	srv, _ := newJSONServer(t, 200, `{}`)
	_, err := RunHTTP(HTTPAdapterConfig{
		URL:    srv.URL,
		Method: http.MethodPost,
		Body:   make(chan int),
	}, HTTPAdapterVars{}, nil)
	requireErrorContains(t, err, "无法序列化")
}

func TestRunHTTPNon2xx(t *testing.T) {
	srv, _ := newJSONServer(t, 402, `{"error":"insufficient balance"}`)
	_, err := RunHTTP(HTTPAdapterConfig{URL: srv.URL}, HTTPAdapterVars{}, nil)
	requireErrorContains(t, err, "402", "insufficient balance")
}

func TestRunHTTPNonJSON(t *testing.T) {
	srv, _ := newJSONServer(t, 200, `not json at all`)
	_, err := RunHTTP(HTTPAdapterConfig{URL: srv.URL}, HTTPAdapterVars{}, nil)
	requireErrorContains(t, err, "不是 JSON")
}

func TestRunHTTPBodySizeCap(t *testing.T) {
	prev := maxHTTPBodyBytes
	maxHTTPBodyBytes = 16
	t.Cleanup(func() { maxHTTPBodyBytes = prev })

	srv, _ := newJSONServer(t, 200, `{"items":[{"used":1},{"used":2}]}`)
	_, err := RunHTTP(HTTPAdapterConfig{URL: srv.URL}, HTTPAdapterVars{}, nil)
	requireErrorContains(t, err, "上限")
}

func TestRunHTTPRequestError(t *testing.T) {
	_, err := RunHTTP(HTTPAdapterConfig{URL: "http://127.0.0.1:1/x"}, HTTPAdapterVars{}, nil)
	requireErrorContains(t, err, "请求失败")
}

func TestRunHTTPBadURL(t *testing.T) {
	_, err := RunHTTP(HTTPAdapterConfig{URL: "http://[::1]:named/x"}, HTTPAdapterVars{}, nil)
	requireErrorContains(t, err, "构造请求失败")
}

func TestRunHTTPCustomClient(t *testing.T) {
	srv, _ := newJSONServer(t, 200, `{"items":[{"used":5,"total":10}]}`)
	res, err := RunHTTP(HTTPAdapterConfig{URL: srv.URL, ItemsPath: "items"}, HTTPAdapterVars{}, &http.Client{})
	requireNoError(t, err)
	requireEqual(t, len(res.Items), 1)
}

func TestRunHTTPDefaultTimeoutBranch(t *testing.T) {
	srv, _ := newJSONServer(t, 200, `{}`)
	for _, ms := range []int{5000, 0} {
		_, err := RunHTTP(HTTPAdapterConfig{URL: srv.URL, TimeoutMs: ms}, HTTPAdapterVars{}, nil)
		requireNoError(t, err)
	}
}

func TestRunHTTPItemsExtractionError(t *testing.T) {
	// 响应是合法 JSON，但 itemsPath 取不到东西 —— 走 extractItems 的错误分支
	srv, _ := newJSONServer(t, 200, `{"a":1}`)
	_, err := RunHTTP(HTTPAdapterConfig{URL: srv.URL, ItemsPath: "nope"}, HTTPAdapterVars{}, nil)
	requireErrorContains(t, err, "nope")
}

// brokenBody 读取时立刻报错，用来覆盖"读响应体失败"这条分支。
type brokenBody struct{}

func (brokenBody) Read([]byte) (int, error) { return 0, errors.New("读取中断") }
func (brokenBody) Close() error             { return nil }

type brokenTransport struct{}

func (brokenTransport) RoundTrip(*http.Request) (*http.Response, error) {
	return &http.Response{
		StatusCode: 200,
		Body:       brokenBody{},
		Header:     make(http.Header),
	}, nil
}

func TestRunHTTPBodyReadError(t *testing.T) {
	_, err := RunHTTP(
		HTTPAdapterConfig{URL: "http://example.com/x"},
		HTTPAdapterVars{},
		&http.Client{Transport: brokenTransport{}},
	)
	requireErrorContains(t, err, "读取响应失败")
}

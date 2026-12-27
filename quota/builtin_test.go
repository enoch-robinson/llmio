package quota

import (
	"crypto/rand"
	"crypto/rsa"
	"encoding/base64"
	"errors"
	"io"
	"math"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// 注册表

func TestListBuiltins(t *testing.T) {
	list := ListBuiltins()
	want := []string{"deepseek", "moonshot", "scnet", "opencode", "commandcode", "custom"}
	requireEqual(t, len(list), len(want))
	for i, info := range list {
		requireEqual(t, info.ID, want[i])
		requireEqual(t, info.NeedsLogin, info.ID == "scnet" || info.ID == "opencode")
		requireEqual(t, info.Generic, info.ID == "custom")
	}
}

func TestRunBuiltinConfigErrors(t *testing.T) {
	// 登录信息只能来自配置白名单。
	for _, key := range []string{"SCNET_USER", "SCNET_PASS", "OPENCODE_COOKIE", "OPENCODE_SESSION"} {
		t.Setenv(key, "process-value")
	}
	for _, tc := range []struct {
		id   string
		want string
	}{
		{"nope", "未知内置适配器"},
		{"custom", "请求路径"},
		{"scnet", "SCNET_USER"},
		{"opencode", "OPENCODE_COOKIE"},
		{"commandcode", "apiKey"},
	} {
		t.Run(tc.id, func(t *testing.T) {
			_, err := RunBuiltin(BuiltinConfig{BuiltinID: tc.id, BaseURL: "http://[::1]:named"}, nil)
			requireErrorContains(t, err, tc.want)
		})
	}
}

func TestJoinURL(t *testing.T) {
	cases := []struct {
		name  string
		base  string
		path  string
		query any
		want  string
	}{
		{"基础", "https://a.com", "/v1/x", nil, "https://a.com/v1/x"},
		{"base 末尾斜杠", "https://a.com/", "/v1/x", nil, "https://a.com/v1/x"},
		{"path 无前导斜杠", "https://a.com", "v1/x", nil, "https://a.com/v1/x"},
		{"空 path", "https://a.com", "", nil, "https://a.com"},
		{"对象 query", "https://a.com", "/x", map[string]any{"b": "2", "a": "1"}, "https://a.com/x?a=1&b=2"},
		{"对象 query 跳过空值", "https://a.com", "/x", map[string]any{"a": "1", "b": ""}, "https://a.com/x?a=1"},
		{"字符串 query 去问号", "https://a.com", "/x", "?a=1&b=2", "https://a.com/x?a=1&b=2"},
		{"字符串 query", "https://a.com", "/x", "a=1", "https://a.com/x?a=1"},
		{"url 已带 ? 时用 &", "https://a.com", "/x?y=0", map[string]any{"a": "1"}, "https://a.com/x?y=0&a=1"},
		{"nil query", "https://a.com", "/x", nil, "https://a.com/x"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			requireEqual(t, joinURL(c.base, c.path, c.query), c.want)
		})
	}
}

func TestFormEncode(t *testing.T) {
	data, err := io.ReadAll(formEncode([][2]string{{"a", "1 2"}, {"b", "x&y"}}))
	requireNoError(t, err)
	requireEqual(t, string(data), "a=1+2&b=x%26y")
}

func TestRunBuiltinBalances(t *testing.T) {
	for _, tc := range []struct {
		name, provider, body string
		id, unit, status     string
		remaining            any
	}{
		{"账户可用但无明细", "deepseek", `{"is_available":true}`, "available", "", "unknown", nil},
		{"账户不可用", "deepseek", `{"is_available":false}`, "available", "", "exhausted", 0.0},
		{"跳过无效明细", "deepseek", `{"balance_infos":[42,{"currency":"USD","total_balance":"1"}]}`,
			"balance-USD", "USD", "ok", "1"},
		{"包一层 data", "moonshot", `{"data":{"available_balance":8.25,"voucher_balance":1,"cash_balance":7.25}}`,
			"balance", "CNY", "ok", 8.25},
		{"驼峰别名", "moonshot", `{"availableBalance":3}`, "balance", "CNY", "ok", 3.0},
		{"零余额", "moonshot", `{"available_balance":0}`, "balance", "CNY", "exhausted", 0.0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res, _ := runBuiltinJSON(t, BuiltinConfig{BuiltinID: tc.provider}, tc.body)
			requireEqual(t, res.Raw, parseJSON(t, tc.body))
			requireEqual(t, len(res.Items), 1)
			item := res.Items[0]
			requireEqual(t, item["id"], tc.id)
			requireEqual(t, item["remaining"], tc.remaining)
			requireEqual(t, item["unit"], tc.unit)
			requireEqual(t, item["window"], "total")
			requireEqual(t, item["status"], tc.status)
		})
	}
}

// 手写 PKCS#1 v1.5 —— 与标准库对拍

// TestRSAEncryptPKCS1v15MatchesStdlib 是这一处手写实现的核心保障：
// Go 1.24+ 的 crypto/rsa 拒绝 512 位密钥，而 scnet 的公钥就是 512 位，
// 所以这里自己实现公钥运算。必须证明它与标准库语义一致。
//
// 做法：临时放开位数下限生成一个 512 位密钥对，用本实现加密、
// 用标准库的私钥解密，能还原原文即证明 EM 构造正确。
func TestRSAEncryptPKCS1v15MatchesStdlib(t *testing.T) {
	priv := testRSAKey(t)
	for _, msg := range []string{"p", "password123", strings.Repeat("a", 53)} {
		ct, err := rsaEncryptPKCS1v15(&priv.PublicKey, []byte(msg))
		requireNoError(t, err)
		requireEqual(t, len(ct), 64)
		back, err := rsa.DecryptPKCS1v15(nil, priv, ct)
		requireNoError(t, err)
		requireEqual(t, string(back), msg)
	}
}

func testRSAKey(t *testing.T) *rsa.PrivateKey {
	t.Helper()
	t.Setenv("GODEBUG", "rsa1024min=0")
	priv, err := rsa.GenerateKey(rand.Reader, 512)
	if err != nil {
		t.Skipf("本环境无法生成 512 位密钥（%v），跳过", err)
	}
	return priv
}

func TestRSAEncryptPKCS1v15TooLong(t *testing.T) {
	priv := testRSAKey(t)
	// 512 位 = 64 字节，明文上限 64-11 = 53
	if _, err := rsaEncryptPKCS1v15(&priv.PublicKey, make([]byte, 54)); err == nil {
		t.Fatal("超长明文应报错")
	}
}

func TestParseRSAKeyErrors(t *testing.T) {
	if _, err := parseRSAKey("!!!not base64!!!"); err == nil {
		t.Fatal("非法 base64 应报错")
	}
	if _, err := parseRSAKey(base64.StdEncoding.EncodeToString([]byte("not a key"))); err == nil {
		t.Fatal("非 DER 内容应报错")
	}
	// 合法的非 RSA 公钥（Ed25519）
	const edPub = "MCowBQYDK2VwAyEAGb9ECWmEzf6FQbrBZ9w7lshQhqowtrbLDFw4rXAxZuE="
	if _, err := parseRSAKey(edPub); err == nil || !strings.Contains(err.Error(), "不是 RSA") {
		t.Fatalf("非 RSA 公钥应报错，实得 %v", err)
	}
}

func TestScnetEncryptPassword(t *testing.T) {
	// 用真实的 scnet 公钥加密：验证整条链路可用，密文为 64 字节 base64（88 字符）
	out, err := scnetEncryptPassword("password123")
	requireNoError(t, err)
	raw, err := base64.StdEncoding.DecodeString(out)
	requireNoError(t, err)
	requireEqual(t, len(raw), 64)
	requireEqual(t, len(out), 88)
	// 每次加密都应有不同的随机填充
	out2, _ := scnetEncryptPassword("password123")
	if out == out2 {
		t.Fatal("两次加密结果相同说明填充没有随机化")
	}
}

func TestScnetAnonIDAndRandHex(t *testing.T) {
	if got := randHex(8); len(got) != 8 {
		t.Fatalf("长度应为 8，实得 %q", got)
	}
	id := scnetAnonID()
	parts := strings.Split(id, "-")
	want := []int{14, 16, 8, 8, 12}
	if len(parts) != len(want) {
		t.Fatalf("分段数应为 %d，实得 %q", len(want), id)
	}
	for i, w := range want {
		requireEqual(t, len(parts[i]), w)
	}
}

func TestScnetServiceURL(t *testing.T) {
	got := scnetServiceURL("https://www.scnet.cn")
	// 双层编码：originalUrl 的值本身被编码了两次
	if !strings.Contains(got, "/ac/api/auth/loginSsoRedirect.action?originalUrl=") {
		t.Fatalf("路径不符: %q", got)
	}
	if strings.Contains(got, "#/llm/token-plan") {
		t.Fatalf("目标地址应被编码，实得 %q", got)
	}
	if !strings.Contains(got, "25") { // %25 = 被编码的 %
		t.Fatalf("应为双层编码，实得 %q", got)
	}
}

func TestScnetWindowOf(t *testing.T) {
	t.Run("空 request", func(t *testing.T) {
		window, rows := scnetWindowOf(map[string]any{})
		requireEqual(t, window, WindowNone)
		requireEqual(t, rows, []map[string]any(nil))
	})
	firstWindow := func(first any) Window {
		window, _ := scnetWindowOf(map[string]any{"request": []any{first}})
		return window
	}
	checkExamples(t, firstWindow, []example[any, Window]{
		{"首元素非对象", 42, WindowNone},
		{"unit 为空", map[string]any{"time": 1}, WindowNone},
		{"hour 映射为 5h", map[string]any{"unit": "hour", "time": 5}, Window5h},
		{"week", map[string]any{"unit": "week", "time": 1}, WindowWeek},
		{"未知单位走契约归一", map[string]any{"unit": "total", "time": 1}, WindowTotal},
	})
	t.Run("month 带多档", func(t *testing.T) {
		w, ws := scnetWindowOf(map[string]any{"request": []any{
			map[string]any{"unit": "month", "time": 1, "limit": 100},
			map[string]any{"unit": "day", "time": 5, "limit": 10},
			map[string]any{"unit": "week", "time": 1, "limit": 50},
		}})
		requireEqual(t, w, WindowMonth)
		requireEqual(t, len(ws), 3)
		requireEqual(t, ws[0]["text"], "每月")
		requireEqual(t, ws[1]["text"], "5 每日")
	})
	t.Run("非对象档位被跳过", func(t *testing.T) {
		_, ws := scnetWindowOf(map[string]any{"request": []any{
			map[string]any{"unit": "month", "time": 1, "limit": 1}, 42,
		}})
		requireEqual(t, len(ws), 1)
	})
}

func TestScnetBuildItems(t *testing.T) {
	overview := []any{
		map[string]any{
			"code": "plan-a", "name": "TokenPlan A", "models": "m1,m2,m3",
			"request": []any{map[string]any{"unit": "month", "time": 1, "limit": 100}},
		},
	}
	plans := []any{
		map[string]any{
			"status": "enable", "resourceId": "plan-a", "name": "套餐甲",
			"usedAmount": 30, "totalAmount": 100, "unit": "CREDITS",
			"resourceAccountId": "acc-1", "maxExpireTime": "2026-12-31",
			"totalDays": 30, "minValidTime": "2026-01-01",
		},
	}

	items := scnetBuildItems(plans, overview)
	requireEqual(t, len(items), 1)
	it := items[0]
	requireEqual(t, it["id"], "plan-acc-1")
	requireEqual(t, it["label"], "套餐甲")
	requireEqual(t, it["window"], WindowMonth)
	_, hasStatus := it["status"]
	requireEqual(t, hasStatus, false)
	extra := it["extra"].(map[string]any)
	requireEqual(t, extra["modelCount"], 3)
	requireEqual(t, extra["windowText"], "每月 上限 100")
	checkNormalizedPercent(t, items, 30)
}

func TestScnetBuildItemsFallbacks(t *testing.T) {
	// 缺少定义的套餐仍要显示，跳过无效元素和停用套餐后保留原下标。
	plans := []any{
		map[string]any{"status": "enable", "usedAmount": 1, "totalAmount": 2},
		42,
		map[string]any{"status": "disabled", "name": "停用", "usedAmount": 1, "totalAmount": 2},
		map[string]any{"status": "enable", "resourceId": "unknown", "name": "启用", "usedAmount": 1, "totalAmount": 2},
	}
	items := scnetBuildItems(plans, nil)
	requireEqual(t, len(items), 2)
	requireEqual(t, items[0]["id"], "plan-0")
	requireEqual(t, items[0]["label"], "TokenPlan")
	requireEqual(t, items[0]["unit"], string(UnitCredits))
	requireEqual(t, items[1]["id"], "plan-3")
	requireEqual(t, items[1]["label"], "启用")
	requireEqual(t, items[1]["window"], WindowNone)
}

func TestScnetBuildItemsFromDefinitionOnly(t *testing.T) {
	// 没有套餐记录但有套餐定义时，至少把限额结构报出来
	overview := parseJSON(t, `[
		42,
		{"code":"p1","name":"TokenPlan X","request":[
			{"unit":"month","time":1,"limit":100},
			{"unit":"day","time":1,"limit":5}
		]},
		{"code":"p2","request":[7,{"unit":"week","limit":3}]},
		{"code":"p","name":"P","request":[{"unit":"fortnight","time":2,"limit":5}]}
	]`).([]any)
	items := scnetBuildItems(nil, overview)
	want := []string{"TokenPlan X 1每月额度", "TokenPlan X 1每日额度", "TokenPlan 1每周额度", "P 2fortnight额度"}
	requireEqual(t, len(items), len(want))
	for i, label := range want {
		requireEqual(t, items[i]["status"], string(StatusUnknown))
		requireEqual(t, items[i]["label"], label)
	}
}

// opencode

func TestOpencodeSessionValue(t *testing.T) {
	checkExamples(t, opencodeSessionValue, []example[string, string]{
		{"空", "", ""},
		{"已是 st_ 值", "st_abc", "st_abc"},
		{"裸 uuid 补前缀", "12345678-1234-1234-1234-123456789abc", "st_12345678-1234-1234-1234-123456789abc"},
		{"从 Cookie 串里抽", "a=1; __Host-console_session=st_xyz; b=2", "st_xyz"},
		{"其他形式原样", "weird-value", "weird-value"},
	})
}

func TestOpencodeCookie(t *testing.T) {
	cases := []struct {
		name, cookie, session, want string
	}{
		{"cookie 优先", "k=v", "st_s", "k=v"},
		{"cookie 是裸值时补成整条", "st_raw", "", "__Host-console_session=st_raw"},
		{"用 session 拼", "", "st_s", "__Host-console_session=st_s"},
		{"都为空", "", "", ""},
		{"session 是 cookie 串", "", "x=1; __Host-console_session=st_y; z=2", "__Host-console_session=st_y"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			requireEqual(t, opencodeCookie(c.cookie, c.session), c.want)
		})
	}
}

func TestMicroToUSD(t *testing.T) {
	cases := []struct {
		name string
		in   any
		want *float64
	}{
		{"零", float64(0), new(0.0)},
		{"一美元", float64(1e8), new(1.0)},
		{"负一美元", float64(-1e8), new(-1.0)},
		{"小额保留小数", float64(1e4), new(0.0001)},
		{"非法值", "abc", nil},
		{"nil", nil, nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			checkOptionalFloat(t, microToUSD(c.in), c.want, "美元换算")
		})
	}
}

const opencodeMonthPayload = `{"access":{"meters":{"month":{"usedMicroCents":1e8,"limitMicroCents":1e8}}}}`

func TestBuiltinMeterRows(t *testing.T) {
	command := func(data map[string]any) ([]map[string]any, error) {
		return commandCodeBuildItems(data, commandCodePlan{})
	}
	for _, tc := range []struct {
		name   string
		build  func(map[string]any) ([]map[string]any, error)
		body   string
		ids    []string
		window any
		used   *float64
		total  *float64
		status Status
	}{
		{
			name:  "OpenCode 按窗口顺序换算为美元",
			build: opencodeBuildItems,
			body: `{"access":{"meters":{
				"month":{"usedMicroCents":0,"limitMicroCents":2e9},
				"week":{"usedMicroCents":1e8,"limitMicroCents":1e9},
				"fiveHour":{"usedMicroCents":2.5e8,"limitMicroCents":5e8}
			}}}`,
			ids: []string{"fiveHour", "week", "month"}, window: Window5h,
			used: new(2.5), total: new(5.0), status: StatusOK,
		},
		{
			name: "OpenCode 仅月度", build: opencodeBuildItems, body: opencodeMonthPayload,
			ids: []string{"month"}, window: WindowMonth,
			used: new(1.0), total: new(1.0), status: StatusExhausted,
		},
		{
			name:  "OpenCode 已用为零且没有上限",
			build: opencodeBuildItems,
			body:  `{"access":{"meters":{"week":{"usedMicroCents":"0"},"month":42}}}`,
			ids:   []string{"week"}, window: WindowWeek,
			used: new(0.0), status: StatusUnknown,
		},
		{
			name:  "Command Code 只有上限",
			build: command,
			body:  `{"windowLimits":{"fiveHour":{},"weekly":{"used":"bad","cap":"10"}}}`,
			ids:   []string{"weekly"}, window: "week",
			total: new(10.0), status: StatusUnknown,
		},
		{
			name:  "Command Code 上游提前判满",
			build: command,
			body:  `{"windowLimits":{"fiveHour":{"used":1,"cap":2,"exceeded":true}}}`,
			ids:   []string{"fiveHour"}, window: "5h",
			used: new(1.0), total: new(2.0), status: StatusExhausted,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rows, err := tc.build(parseJSON(t, tc.body).(map[string]any))
			requireNoError(t, err)
			requireEqual(t, len(rows), len(tc.ids))
			for i, id := range tc.ids {
				requireEqual(t, rows[i]["id"], id)
			}
			requireEqual(t, rows[0]["window"], tc.window)
			items := mustNormalize(t, rows, NormalizeOptions{})
			requireEqual(t, len(items), len(tc.ids))
			checkOptionalFloat(t, items[0].Used, tc.used, "used")
			checkOptionalFloat(t, items[0].Total, tc.total, "total")
			requireEqual(t, items[0].Status, tc.status)
		})
	}
}

// 真机抓下来的响应（2026-10-01，字段原样）。
//
// 它钉的是**出口**而不是取数：适配器把 window 与 resetsAt 都填进了行，
// 但归一之后 window 全变成了空串——toStr 的 default 不认命名 string 类型。
// 卡片上表现为三档都既没有「每周」这类周期，也没有重置时间，而取数本身
// 一直是对的。所以这里断言的是 Normalize 之后的 Item，不是 map。
func TestOpencodeRealPayloadSurvivesNormalize(t *testing.T) {
	items, err := opencodeBuildItems(parseJSON(t, `{
		"subscriberUserId":"acc_01KZ0P8AHTP7K2HW2JSXZV2ZS6","product":"go","renewalCurrency":"usd",
		"access":{"startsAt":"2026-09-28T01:22:15.000Z","endsAt":"2026-10-28T01:22:15.000Z","meters":{
			"fiveHour":{"startsAt":"2026-10-01T00:47:05.773Z","resetsAt":"2026-10-01T05:47:05.773Z","limitMicroCents":"1200000000","usedMicroCents":"10022267"},
			"week":{"startsAt":"2026-09-28T00:00:00.000Z","resetsAt":"2026-10-05T00:00:00.000Z","limitMicroCents":"3000000000","usedMicroCents":"1241957938"},
			"month":{"resetsAt":"2026-10-28T01:22:15.000Z","limitMicroCents":"6000000000","usedMicroCents":"1241957938"}}}}`).(map[string]any))
	requireNoError(t, err)
	norm := mustNormalize(t, items, NormalizeOptions{})

	want := []struct {
		id     string
		window Window
		reset  string
	}{
		{"fiveHour", Window5h, "2026-10-01T05:47:05Z"},
		{"week", WindowWeek, "2026-10-05T00:00:00Z"},
		{"month", WindowMonth, "2026-10-28T01:22:15Z"},
	}
	requireEqual(t, len(norm), len(want))
	for i, w := range want {
		requireEqual(t, norm[i].ID, w.id)
		requireEqual(t, norm[i].Window, w.window)
		// 重置时间是这张卡唯一会变的读数，丢了它用户只能靠刷新猜
		requireEqual(t, norm[i].ResetAt, w.reset)
	}
	// {window} 占位符走的是同一个字段，一并钉住
	requireEqual(t, RenderTemplate("{window}", norm[1]), "每周")
}

func TestOpencodeMeta(t *testing.T) {
	m := opencodeMeta(map[string]any{
		"product": "go", "renewalCurrency": "usd",
		"access": map[string]any{"endsAt": "2026-08-01"},
	})
	if m["product"] != "go" || m["currency"] != "USD" || m["periodEndsAt"] != "2026-08-01" {
		t.Fatalf("元信息不符: %#v", m)
	}
	// 缺字段时的默认
	m2 := opencodeMeta(map[string]any{})
	if m2["currency"] != "USD" || m2["product"] != "" || m2["periodEndsAt"] != nil {
		t.Fatalf("默认值不符: %#v", m2)
	}
}

func runBuiltinJSON(t *testing.T, cfg BuiltinConfig, body string) (*HTTPAdapterResult, *recordedReq) {
	t.Helper()
	srv, rec := newJSONServer(t, 200, body)
	cfg.BaseURL = srv.URL
	res, err := RunBuiltin(cfg, nil)
	requireNoError(t, err)
	return res, rec
}

func TestRunBuiltinDeepseekEndToEnd(t *testing.T) {
	cfg := BuiltinConfig{
		BuiltinID: "deepseek",
		APIKey:    "sk-d",
		Headers:   map[string]any{"X-H": "{{apiKey}}"},
		Query:     map[string]any{"q": "a b"},
		TimeoutMs: 5000,
	}
	res, rec := runBuiltinJSON(t, cfg, `{
		"is_available":true,
		"balance_infos":[
			{"currency":"CNY","total_balance":12.5,"granted_balance":1,"topped_up_balance":11.5},
			{"currency":"USD","total_balance":0}
		]}`)
	requireEqual(t, rec.Path, "/user/balance")
	requireEqual(t, rec.RawQuery, "q=a+b")
	requireEqual(t, rec.Headers.Get("Authorization"), "Bearer sk-d")
	requireEqual(t, rec.Headers.Get("X-H"), "sk-d")
	requireEqual(t, len(res.Items), 2)
	requireEqual(t, res.Items[0]["id"], "balance-CNY")
	requireEqual(t, res.Items[0]["label"], "余额 (CNY)")
	requireEqual(t, res.Items[0]["status"], "ok")
	requireEqual(t, res.Items[1]["status"], "exhausted")
	norm := mustNormalize(t, res.Items, NormalizeOptions{})
	requireEqual(t, len(norm), 2)
	requireEqual(t, norm[0].Remaining, new(12.5))
	requireEqual(t, norm[0].Extra["granted"], 1.0)
}

func TestRunBuiltinMapping(t *testing.T) {
	for _, tc := range []struct {
		name string
		cfg  BuiltinConfig
		body string
		want []map[string]any
	}{
		{
			name: "自定义端点按路径取数组",
			cfg: BuiltinConfig{
				BuiltinID: "custom", Path: "/whatever",
				ItemsPath: "data.list", Map: map[string]any{"used": "a"},
			},
			body: `{"data":{"list":[{"a":1},{"a":2}]}}`,
			want: []map[string]any{
				{"id": "item-1", "label": "item-1", "used": 1.0},
				{"id": "item-2", "label": "item-2", "used": 2.0},
			},
		},
		{
			name: "显式映射覆盖余额解析",
			cfg: BuiltinConfig{
				BuiltinID: "deepseek",
				ItemsPath: "rows",
				Map:       map[string]any{"label": "v", "used": "=1", "total": "=2"},
			},
			body: `{"rows":[{"v":"x"}]}`,
			want: []map[string]any{{"id": "item-1", "label": "x", "used": "1", "total": "2"}},
		},
		{
			name: "只配路径时透传",
			cfg:  BuiltinConfig{BuiltinID: "moonshot", ItemsPath: "rows"},
			body: `{"rows":[null,{"used":25,"total":100}]}`,
			want: []map[string]any{{"id": "item-2", "label": "item-2", "used": 25.0, "total": 100.0}},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res, _ := runBuiltinJSON(t, tc.cfg, tc.body)
			requireEqual(t, res.Items, tc.want)
			requireEqual(t, res.Raw, parseJSON(t, tc.body))
		})
	}
}

func TestRunBuiltinCustomUnrecognizableShapeReportsClearError(t *testing.T) {
	cfg := BuiltinConfig{BuiltinID: "custom", Path: "/x"}
	res, _ := runBuiltinJSON(t, cfg, `{"hello":"world"}`)
	_, err := Normalize(res.Items, NormalizeOptions{})
	requireErrorContains(t, err, "没有任何可识别")
}

func TestRunBuiltinResponseErrors(t *testing.T) {
	deepseek := BuiltinConfig{BuiltinID: "deepseek"}
	moonshot := BuiltinConfig{BuiltinID: "moonshot"}
	custom := BuiltinConfig{BuiltinID: "custom", Path: "/x", ItemsPath: "nope"}
	session := opencodeConfig("")
	org := opencodeConfig("")
	org.Env["OPENCODE_ORG_ID"] = "wrk_1"
	for _, tc := range []struct {
		name   string
		cfg    BuiltinConfig
		status int
		body   string
		want   string
	}{
		{"DeepSeek 服务错误", deepseek, 500, "boom", "HTTP 500: boom"},
		{"Moonshot 服务错误", moonshot, 500, "x", "HTTP 500: x"},
		{"非 JSON", deepseek, 200, "nope", "响应不是 JSON"},
		{"DeepSeek 非对象", deepseek, 200, `[]`, "DeepSeek 余额响应不是对象"},
		{"明细全无效", deepseek, 200, `{"balance_infos":[1,2]}`, "没有可用条目"},
		{"Moonshot 非对象", moonshot, 200, `"str"`, "Moonshot 余额响应不是对象"},
		{"缺余额", moonshot, 200, `{"x":1}`, "available_balance"},
		{"路径取不到", custom, 200, `{"a":1}`, "nope"},
		{"缺组织", session, 400, "bad request", "OPENCODE_ORG_ID"},
		{"有组织", org, 400, "bad request", "不合法"},
		{"会话失效", org, 401, "login", "会话失效"},
		{"组织无效", org, 404, "missing", "x-org-id"},
		{"返回登录页", org, 200, "<html>login</html>", "上游返回的不是 JSON"},
		{"非对象", org, 200, `[]`, "上游返回的不是 JSON"},
		{"缺 access", session, 200, `{}`, "没有 access"},
		{"缺 meters", session, 200, `{"access":{}}`, "meters"},
		{"窗口没有用量字段", session, 200, `{"access":{"meters":{"month":{"resetsAt":"x"}}}}`, "没有可用"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv, _ := newJSONServer(t, tc.status, tc.body)
			tc.cfg.BaseURL = srv.URL
			_, err := RunBuiltin(tc.cfg, nil)
			requireErrorContains(t, err, tc.want)
		})
	}
	requireEqual(t, opencodeStatusHint(500, true), "")
}

// scnet 登录链路（httptest 模拟真实流程）

type scnetTestOpts struct {
	loginPage  string
	submit     func(http.ResponseWriter)
	user       string
	plans      string
	overview   string
	disconnect bool
}

const scnetLoginPage = `<html><input name="execution" value="EXEC-1"/></html>`

func scnetConfig(base string) BuiltinConfig {
	return BuiltinConfig{
		BuiltinID: "scnet",
		BaseURL:   base,
		Env:       map[string]string{"SCNET_USER": "u", "SCNET_PASS": "p"},
	}
}

func envelope(data string) string {
	return `{"code":"0","data":` + data + `}`
}

func runBuiltinServer(cfg BuiltinConfig, serve http.HandlerFunc) (*HTTPAdapterResult, []string, error) {
	var mu sync.Mutex
	var paths []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		paths = append(paths, r.URL.Path)
		mu.Unlock()
		serve(w, r)
	}))
	cfg.BaseURL = srv.URL
	res, err := RunBuiltin(cfg, nil)
	srv.Close()
	mu.Lock()
	defer mu.Unlock()
	return res, paths, err
}

func runScnetFixture(t *testing.T, opts scnetTestOpts, timeout int) (*HTTPAdapterResult, []string, error) {
	t.Helper()
	if opts.loginPage == "" {
		opts.loginPage = `<input name="execution" value="E"/>`
	}
	responses := map[string]string{
		"/acx/user/users/current-user-info":              opts.user,
		"/acx/charge/account/currentuser/tokenplan/list": opts.plans,
		"/acx/llm/api/package/overview":                  opts.overview,
	}
	cfg := scnetConfig("")
	cfg.TimeoutMs = timeout
	return runBuiltinServer(cfg, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path != "/sso/login":
			if _, err := r.Cookie("TGC"); err != nil {
				t.Errorf("%s 未携带登录会话", r.URL.Path)
			}
			if opts.disconnect {
				dropConnection(w)
				return
			}
			if responses[r.URL.Path] == "" {
				w.WriteHeader(404)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, responses[r.URL.Path])
		case r.Method == http.MethodGet:
			_, _ = io.WriteString(w, opts.loginPage)
		case opts.submit != nil:
			opts.submit(w)
		default:
			http.SetCookie(w, &http.Cookie{Name: "TGC", Value: "t", Path: "/"})
		}
	})
}

func scnetConsole() scnetTestOpts {
	return scnetTestOpts{
		loginPage: scnetLoginPage,
		submit: func(w http.ResponseWriter) {
			http.SetCookie(w, &http.Cookie{Name: "TGC", Value: "tgc-1", Path: "/"})
			w.WriteHeader(400)
		},
		user: envelope(`{"id":"u1","userName":"tester","fullName":"测试员"}`),
		plans: envelope(`[{"status":"enable","resourceId":"pa","name":"套餐甲",
   "usedAmount":30,"totalAmount":100,"unit":"CREDITS","resourceAccountId":"a1",
   "maxExpireTime":"2026-12-31"}]`),
		overview: envelope(`[{"code":"pa","name":"TokenPlan A","models":"m1,m2",
   "request":[{"unit":"month","time":1,"limit":100}]}]`),
	}
}

func TestScnetLoginAndFetch(t *testing.T) {
	res, paths, err := runScnetFixture(t, scnetConsole(), 0)
	requireNoError(t, err)
	requireEqual(t, len(res.Items), 1)
	requireEqual(t, res.Items[0]["id"], "plan-a1")
	requireEqual(t, paths, []string{
		"/sso/login", "/sso/login",
		"/acx/user/users/current-user-info",
		"/acx/charge/account/currentuser/tokenplan/list",
		"/acx/llm/api/package/overview",
	})
}

func dropConnection(w http.ResponseWriter) {
	conn, _, err := w.(http.Hijacker).Hijack()
	if err == nil {
		_ = conn.Close()
	}
}

func TestScnetUpstreamFailures(t *testing.T) {
	noCookie := func(w http.ResponseWriter) {
		w.WriteHeader(400)
	}
	empty := envelope("[]")
	for _, tc := range []struct {
		name  string
		opts  scnetTestOpts
		want  string
		calls int
	}{
		{"登录页缺少 execution", scnetTestOpts{loginPage: `<html>没有那个字段</html>`}, "execution", 1},
		{"登录后没有 Cookie", scnetTestOpts{loginPage: scnetLoginPage, submit: noCookie}, "登录失败", 2},
		{"提交登录时断开连接", scnetTestOpts{submit: dropConnection}, "提交登录失败", 2},
		{"用户信息接口业务失败", scnetTestOpts{user: `{"code":"401","data":null}`}, "会话可能已失效", 3},
		{"用户信息正常但套餐列表接口业务失败", scnetTestOpts{
			user:  envelope(`{"id":"u"}`),
			plans: `{"code":"500","data":null}`,
		}, "会话可能已失效", 4},
		{"无套餐记录也无定义", scnetTestOpts{user: empty, plans: empty, overview: empty}, "未查询到", 5},
		{"控制台返回登录页", scnetTestOpts{user: "<html>登录页</html>"}, "返回非 JSON", 3},
		{"登录成功后控制台接口断开连接", scnetTestOpts{disconnect: true}, "请求 /acx/user/users/current-user-info", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, paths, err := runScnetFixture(t, tc.opts, 0)
			requireErrorContains(t, err, tc.want)
			if tc.calls != 0 {
				requireEqual(t, len(paths), tc.calls)
			}
		})
	}
}

func TestScnetOverviewFailureIsNonFatal(t *testing.T) {
	opts := scnetConsole()
	opts.overview = `{"code":"500","data":null}`
	res, _, err := runScnetFixture(t, opts, 0)
	requireNoError(t, err)
	requireEqual(t, len(res.Items), 1)
	raw := res.Raw.(map[string]any)
	if _, ok := raw["packageOverviewError"]; !ok {
		t.Fatalf("应记录定义接口的失败原因: %#v", raw)
	}
}

func TestScnetExecutionFromSecondRegexForm(t *testing.T) {
	opts := scnetConsole()
	opts.loginPage = `<input value="EXEC-2" name="execution"/>`
	opts.user = `{"code":0,"data":{"id":"u"}}`
	opts.overview = envelope("[]")
	res, _, err := runScnetFixture(t, opts, 8000)
	requireNoError(t, err)
	requireEqual(t, len(res.Items), 1)
}

// opencode 端到端

func TestRunOpencodeEndToEnd(t *testing.T) {
	cfg := BuiltinConfig{
		BuiltinID: "opencode",
		Env:       map[string]string{"OPENCODE_SESSION": "st_abc", "OPENCODE_ORG_ID": "wrk_1"},
		APIKey:    "unused",
		Query:     "unused=1",
	}
	res, rec := runBuiltinJSON(t, cfg, `{"product":"go","renewalCurrency":"usd",
			"access":{"endsAt":"2026-08-01","meters":{
				"fiveHour":{"usedMicroCents":2.5e8,"limitMicroCents":5e8},
				"month":{"usedMicroCents":1e8,"limitMicroCents":1e9}}}}`)
	requireEqual(t, len(res.Items), 2)
	requireEqual(t, rec.RawQuery, "")
	requireEqual(t, rec.Headers.Get("Authorization"), "")
	requireEqual(t, rec.Headers.Get("Cookie"), "__Host-console_session=st_abc")
	requireEqual(t, rec.Headers.Get("x-org-id"), "wrk_1")
	requireEqual(t, Pick(res.Raw, "meta"), map[string]any{
		"currency": "USD", "product": "go", "periodEndsAt": "2026-08-01",
	})
	items := mustNormalize(t, res.Items, NormalizeOptions{})
	requireEqual(t, items[0].Percent, new(50.0))
	requireEqual(t, items[0].Text, "2.5000 / 5.00 USD")
}

func opencodeConfig(base string) BuiltinConfig {
	return BuiltinConfig{
		BuiltinID: "opencode",
		BaseURL:   base,
		Env:       map[string]string{"OPENCODE_COOKIE": "st_x"},
	}
}

func TestRunOpencodeRequestOptions(t *testing.T) {
	for _, tc := range []struct {
		name      string
		path      string
		timeoutMs int
	}{
		{name: "自定义路径", path: "/custom/status"},
		{name: "带 TimeoutMs", timeoutMs: 3000},
		{name: "超时低于下限时抬到 1 秒", timeoutMs: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := opencodeConfig("")
			cfg.Path = tc.path
			cfg.TimeoutMs = tc.timeoutMs
			_, rec := runBuiltinJSON(t, cfg, opencodeMonthPayload)
			if tc.path != "" {
				requireEqual(t, rec.Path, tc.path)
			} else {
				requireEqual(t, rec.Path, "/console/api/go/status")
			}
		})
	}
}

// commandcode

// 下面两份是 2026-10-20 实测响应（结构说明见 quota/commandcode.go 顶部注释）。
// 单测直接用真实载荷，而不是照着实现手写一份"刚好对得上"的 JSON——那种用例
// 只能证明代码自洽，证明不了它读得懂上游。
const commandCodeCreditsPayload = `{"credits":{"belowThreshold":false,"creditThreshold":0,"monthlyCredits":69.7968224856,"purchasedCredits":0,"freeCredits":0},"windowLimits":{"limited":true,"fiveHour":{"used":0.2031775144,"cap":14,"exceeded":false,"resetAt":1792494834039},"weekly":{"used":0.2031775144,"cap":35,"exceeded":false,"resetAt":1793081634039}},"sandboxAccess":true}`

const commandCodeSubsPayload = `{"success":true,"data":{"planId":"individual-goat","status":"active","currentPeriodStart":"2026-10-20T06:05:41.000Z","currentPeriodEnd":"2026-11-20T06:05:41.000Z","cancelAtPeriodEnd":false}}`

func runCommandBilling(t *testing.T, path string, subscriptionStatus int) *HTTPAdapterResult {
	t.Helper()
	cfg := BuiltinConfig{
		BuiltinID: "commandcode",
		APIKey:    " user_test_key ",
		Path:      path,
		Query:     "page=1",
	}
	if path == "" {
		path = "/alpha/billing/credits"
	}
	const subscriptions = "/alpha/billing/subscriptions"
	res, paths, err := runBuiltinServer(cfg, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer user_test_key" {
			t.Errorf("%s 的鉴权头不符", r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.RequestURI() {
		case path + "?page=1":
			_, _ = io.WriteString(w, commandCodeCreditsPayload)
		case subscriptions:
			w.WriteHeader(subscriptionStatus)
			_, _ = io.WriteString(w, commandCodeSubsPayload)
		default:
			t.Errorf("意外请求 %s", r.URL.RequestURI())
			http.NotFound(w, r)
		}
	})
	requireNoError(t, err)
	requireEqual(t, paths, []string{path, subscriptions})
	return res
}

func checkAmount(t *testing.T, row map[string]any, key string, want float64) {
	t.Helper()
	value, ok := row[key].(float64)
	if !ok {
		t.Fatalf("%s 应为 float64，实得 %#v", key, row[key])
	}
	approx(t, &value, want, key)
}

func TestRunCommandCodeEndToEnd(t *testing.T) {
	res := runCommandBilling(t, "", 200)
	checkCommandRows(t, res.Items)
	checkCommandNormalized(t, mustNormalize(t, res.Items, NormalizeOptions{}))
	raw, ok := res.Raw.(map[string]any)
	requireEqual(t, ok, true)
	_, hasError := raw["subscriptionsError"]
	requireEqual(t, hasError, false)
	requireEqual(t, raw["credits"], parseJSON(t, commandCodeCreditsPayload))
	requireEqual(t, raw["subscriptions"], parseJSON(t, commandCodeSubsPayload))
	meta := raw["meta"].(map[string]any)
	requireEqual(t, meta["planName"], "GOAT")
	requireEqual(t, meta["status"], "active")
}

func TestRunCommandCodeSubscriptionsFailureTolerated(t *testing.T) {
	res := runCommandBilling(t, "", 500)
	requireEqual(t, len(res.Items), 3)
	raw := res.Raw.(map[string]any)
	_, failed := raw["subscriptionsError"]
	requireEqual(t, failed, true)
	monthly := res.Items[2]
	requireEqual(t, monthly["remaining"], 69.7968224856)
	_, hasUsed := monthly["used"]
	requireEqual(t, hasUsed, false)
	requireEqual(t, monthly["total"], nil)
	requireEqual(t, monthly["format"], "{remaining:2} CREDITS")
	requireEqual(t, raw["meta"].(map[string]any)["monthlyCapKnown"], false)
}

func TestRunCommandCodeCreditsFailures(t *testing.T) {
	for _, tc := range []struct {
		status int
		body   string
		want   []string
	}{
		{200, `[1,2]`, []string{"不是对象"}},
		{401, "boom", []string{"取 credits 失败", "API Key 无效"}},
		{403, "boom", []string{"取 credits 失败", "API Key 无效"}},
		{404, "boom", []string{"取 credits 失败", "path 覆盖"}},
		{429, "boom", []string{"取 credits 失败", "刷新间隔"}},
	} {
		t.Run(strconv.Itoa(tc.status), func(t *testing.T) {
			cfg := BuiltinConfig{BuiltinID: "commandcode", APIKey: "k"}
			_, paths, err := runBuiltinServer(cfg, func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("Authorization") != "Bearer k" {
					t.Error("credits 鉴权头不符")
				}
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, tc.body)
			})
			requireErrorContains(t, err, tc.want...)
			requireEqual(t, paths, []string{"/alpha/billing/credits"})
		})
	}
}

func TestRunCommandCodeCustomPath(t *testing.T) {
	runCommandBilling(t, "/custom/credits", 200)
}

func TestCommandCodePlanCredits(t *testing.T) {
	// 这张表是月度上限的唯一来源，错了会让「已用 = 上限 - 剩余」整体偏移
	want := map[string]float64{
		"individual-goat":     70,
		"individual-pro":      30,
		"individual-pro-v1":   80,
		"individual-provider": 15,
		"individual-max":      150,
		"individual-ultra":    300,
		"teams-pro":           40,
	}
	requireEqual(t, commandCodePlanCredits, want)
}

func TestCommandCodePlanName(t *testing.T) {
	cases := map[string]string{
		"individual-goat":  "GOAT",
		"individual-ultra": "ULTRA",
		"teams-pro":        "TEAMS-PRO",
		" individual-max ": "MAX",
		"individual-":      "",
		"":                 "",
	}
	for in, want := range cases {
		requireEqual(t, commandCodePlanName(in), want)
	}
}

func TestCommandCodeParseSubscription(t *testing.T) {
	t.Run("真实载荷", func(t *testing.T) {
		plan := commandCodeParseSubscription(parseJSON(t, commandCodeSubsPayload))
		requireEqual(t, plan, commandCodePlan{
			ID:             "individual-goat",
			Name:           "GOAT",
			Status:         "active",
			PeriodStart:    "2026-10-20T06:05:41.000Z",
			PeriodEnd:      "2026-11-20T06:05:41.000Z",
			CancelAtPeriod: false,
			MonthlyCap:     70,
			CapKnown:       true,
		})
	})
	t.Run("取消续费", func(t *testing.T) {
		plan := commandCodeParseSubscription(parseJSON(t, `{"data":{"planId":"individual-max","cancelAtPeriodEnd":true}}`))
		requireEqual(t, plan.CancelAtPeriod, true)
		requireEqual(t, plan.CapKnown, true)
		requireEqual(t, plan.MonthlyCap, 150.0)
	})
	t.Run("认不出的套餐", func(t *testing.T) {
		plan := commandCodeParseSubscription(parseJSON(t, `{"data":{"planId":"individual-unknown"}}`))
		requireEqual(t, plan.CapKnown, false)
		requireEqual(t, plan.MonthlyCap, 0.0)
		requireEqual(t, plan.Name, "UNKNOWN")
	})

	t.Run("结构不符返回零值", func(t *testing.T) {
		for _, raw := range []any{
			nil, "x", []any{}, 42,
			map[string]any{"data": 42},
			map[string]any{"data": map[string]any{}},
		} {
			plan := commandCodeParseSubscription(raw)
			requireEqual(t, plan, commandCodePlan{})
		}
	})
}

func checkCommandRows(t *testing.T, items []map[string]any) {
	t.Helper()
	requireEqual(t, len(items), 3)
	for i, id := range []string{"fiveHour", "weekly", "monthly"} {
		requireEqual(t, items[i]["id"], id)
	}
	fiveHour := items[0]
	requireEqual(t, fiveHour["label"], "5 小时限额")
	requireEqual(t, fiveHour["window"], "5h")
	requireEqual(t, fiveHour["unit"], "CREDITS")
	checkAmount(t, fiveHour, "used", 0.2031775144)
	requireEqual(t, fiveHour["total"], 14.0)
	requireEqual(t, fiveHour["resetAt"], float64(1792494834039))
	_, hasStatus := fiveHour["status"]
	requireEqual(t, hasStatus, false)
	requireEqual(t, items[1]["total"], 35.0)

	monthly := items[2]
	requireEqual(t, monthly["label"], "每月额度")
	requireEqual(t, monthly["window"], "month")
	checkAmount(t, monthly, "used", 70-69.7968224856)
	requireEqual(t, monthly["total"], 70.0)
	extra := monthly["extra"].(map[string]any)
	requireEqual(t, extra["planName"], "GOAT")
	requireEqual(t, extra["note"], "GOAT 套餐")
	requireEqual(t, extra["periodStart"], "2026-10-20T06:05:41Z")
	requireEqual(t, extra["periodEnd"], "2026-11-20T06:05:41Z")
}

func TestCommandCodeBuildItems(t *testing.T) {
	credits := parseJSON(t, `{"credits":{"monthlyCredits":5,"belowThreshold":true}}`).(map[string]any)
	items, err := commandCodeBuildItems(credits, commandCodePlan{ID: "unknown"})
	requireNoError(t, err)
	requireEqual(t, len(items), 1)
	requireEqual(t, items[0]["id"], "monthly")
	requireEqual(t, items[0]["status"], "warning")
	requireEqual(t, items[0]["remaining"], 5.0)
	requireEqual(t, items[0]["format"], "{remaining:2} CREDITS")

	_, err = commandCodeBuildItems(map[string]any{}, commandCodePlan{})
	requireErrorContains(t, err, "没有可识别的额度")
}

func checkCommandNormalized(t *testing.T, items []Item) {
	t.Helper()
	requireEqual(t, len(items), 3)
	fiveHour := items[0]
	approx(t, fiveHour.Used, 0.2031775144, "5h used")
	approx(t, fiveHour.Total, 14, "5h total")
	approx(t, fiveHour.Percent, 0.2031775144/14*100, "5h percent")
	requireEqual(t, fiveHour.Window, Window5h)
	requireEqual(t, fiveHour.Unit, UnitCredits)
	requireEqual(t, fiveHour.Text, "0.20 / 14.00 CREDITS")
	requireEqual(t, fiveHour.ResetAt, time.UnixMilli(1792494834039).UTC().Format(time.RFC3339))
	requireEqual(t, fiveHour.Status, StatusOK)
	requireEqual(t, items[1].Window, WindowWeek)
	approx(t, items[1].Total, 35, "week total")
	monthly := items[2]
	requireEqual(t, monthly.Window, WindowMonth)
	approx(t, monthly.Remaining, 69.7968224856, "month remaining")
	approx(t, monthly.Percent, 0.2031775144/70*100, "month percent")
	requireEqual(t, monthly.Text, "0.20 / 70.00 CREDITS")
	requireEqual(t, monthly.Extra["planName"], "GOAT")
	requireEqual(t, monthly.ResetAt, "2026-11-20T06:05:41Z")
}

func TestRunBuiltinBodySizeCap(t *testing.T) {
	prev := maxHTTPBodyBytes
	maxHTTPBodyBytes = 8
	t.Cleanup(func() { maxHTTPBodyBytes = prev })
	srv, _ := newJSONServer(t, 503, `{"a":1}      `)
	_, err := RunBuiltin(BuiltinConfig{BuiltinID: "deepseek", BaseURL: srv.URL}, nil)
	requireErrorContains(t, err, "上限")
}

func TestRunBuiltinCustomWithoutMapPassesRowThrough(t *testing.T) {
	srv, rec := newJSONServer(t, 200, `{"used":25,"total":100}`)
	cfg := BuiltinConfig{
		BuiltinID: "custom",
		BaseURL:   srv.URL,
		Path:      "/x",
		APIKey:    "key",
		Headers:   map[string]any{"authorization": "Custom {{apiKey}}"},
	}
	res, err := RunBuiltin(cfg, srv.Client())
	requireNoError(t, err)
	requireEqual(t, rec.Headers.Get("Authorization"), "Custom key")
	requireEqual(t, res.Raw, map[string]any{"used": 25.0, "total": 100.0})
	requireEqual(t, res.Items[0]["used"], 25.0)
	checkNormalizedPercent(t, res.Items, 25)
}

func TestHasScnetSessionCookieNilJar(t *testing.T) {
	if hasScnetSessionCookie(nil, &url.URL{}) {
		t.Fatal("jar 为 nil 时应为 false")
	}
	jar, _ := cookiejar.New(nil)
	if hasScnetSessionCookie(jar, &url.URL{Scheme: "https", Host: "x"}) {
		t.Fatal("空 jar 应为 false")
	}
	if hasScnetSessionCookie(jar, nil) {
		t.Fatal("url 为 nil 时应为 false")
	}
}

func TestNewScnetClientRedirectCap(t *testing.T) {
	c, err := newScnetClient(time.Second)
	requireNoError(t, err)
	// 首跳放行
	if err := c.CheckRedirect(&http.Request{}, nil); err != nil {
		t.Fatalf("首跳应放行，实得 %v", err)
	}
	// 达到 8 跳即拒绝，避免重定向环
	via := make([]*http.Request, 8)
	if err := c.CheckRedirect(&http.Request{}, via); err == nil {
		t.Fatal("超过 8 跳应被拒绝")
	}
}

func TestRunBuiltinRequestFailures(t *testing.T) {
	const invalid = "http://[::1]:named"
	const closed = "http://127.0.0.1:1"
	for _, tc := range []struct {
		cfg  BuiltinConfig
		want string
	}{
		{BuiltinConfig{BuiltinID: "deepseek", BaseURL: invalid}, "构造请求失败"},
		{opencodeConfig(invalid), "构造请求失败"},
		{opencodeConfig(closed), "请求失败"},
		{scnetConfig(invalid), "构造登录页请求失败"},
		{scnetConfig(closed), "打开登录页失败"},
	} {
		t.Run(tc.cfg.BuiltinID+"/"+tc.want, func(t *testing.T) {
			_, err := RunBuiltin(tc.cfg, nil)
			requireErrorContains(t, err, tc.want)
		})
	}
	_, err := scnetAPIGet(&http.Client{}, "", invalid+"/x")
	requireErrorContains(t, err, "构造请求失败")
}

func TestRunOpencodeShortBody(t *testing.T) {
	_, _, err := runBuiltinServer(opencodeConfig(""), func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "1000")
		_, _ = io.WriteString(w, "short")
	})
	requireErrorContains(t, err, "读取响应失败")
}

func TestScnetRandHexSourceFailure(t *testing.T) {
	// 随机源不可用时退回全零（匿名 ID 不该让整条取数失败）。
	// 无法在测试里让 crypto/rand 失败，这里只验证格式契约本身。
	got := randHex(12)
	requireEqual(t, len(got), 12)
	for _, c := range got {
		if !strings.ContainsRune("0123456789abcdef", c) {
			t.Fatalf("含非十六进制字符: %q", got)
		}
	}
}

// 在真正发出请求之前记录 client 设定的截止时间并返回错误，避免等待超时。
type errorTransport struct {
	deadline time.Time
}

func (tr *errorTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	tr.deadline, _ = req.Context().Deadline()
	return nil, errors.New("模拟传输失败")
}

func TestRunBuiltinTimeoutOverflow(t *testing.T) {
	// 用默认 Transport 观察 RunBuiltin 自建的 client，不能并行修改。
	original := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = original })
	check := func(t *testing.T, ms int, want time.Duration) {
		t.Helper()
		tr := &errorTransport{}
		http.DefaultTransport = tr
		cfg := BuiltinConfig{BuiltinID: "deepseek", BaseURL: "http://example.invalid", TimeoutMs: ms}
		start := time.Now()
		_, err := RunBuiltin(cfg, nil)
		requireErrorContains(t, err, "模拟传输失败")
		if tr.deadline.Before(start.Add(want)) || tr.deadline.After(time.Now().Add(want)) {
			t.Fatalf("timeoutMs=%d：期望超时 %v，实际截止时间 %v", ms, want, tr.deadline)
		}
	}
	check(t, 0, 20*time.Second)
	check(t, -1, 20*time.Second)
	check(t, 250, 250*time.Millisecond)
	if strconv.IntSize == 64 {
		// 乘以 1e6 后可能回绕为负数、零，甚至很小的正数。
		check(t, math.MaxInt, 20*time.Second)
		zero := int64(1) << 58
		check(t, int(zero), 20*time.Second)
		check(t, int(zero+1), 20*time.Second)
	}
}

func TestBuiltinTransportErrors(t *testing.T) {
	const base = "http://example.com"
	for _, tc := range []struct {
		transport           http.RoundTripper
		balance, api, login string
	}{
		{&errorTransport{}, "请求失败", "请求 /x 失败", "打开登录页失败"},
		{brokenTransport{}, "读取响应失败", "读取 /x 响应失败", "读取登录页失败"},
	} {
		t.Run(tc.balance, func(t *testing.T) {
			client := &http.Client{Transport: tc.transport}
			_, err := RunBuiltin(BuiltinConfig{BuiltinID: "deepseek", BaseURL: base}, client)
			requireErrorContains(t, err, tc.balance)
			_, err = scnetAPIGet(client, base, "/x")
			requireErrorContains(t, err, tc.api)
			requireErrorContains(t, scnetLogin(client, base, "u", "p"), tc.login)
		})
	}
}

func TestScnetModelsCappedAt60(t *testing.T) {
	models := make([]string, 0, 65)
	for i := 0; i < 65; i++ {
		models = append(models, "m"+strconv.Itoa(i))
	}
	overview := []any{map[string]any{
		"code": "p", "name": "P", "models": strings.Join(models, ","),
		"request": []any{map[string]any{"unit": "month", "time": 1, "limit": 10}},
	}}
	plans := []any{map[string]any{
		"status": "enable", "resourceId": "p", "name": "n", "usedAmount": 1, "totalAmount": 2,
	}}
	items := scnetBuildItems(plans, overview)
	requireEqual(t, len(items), 1)
	extra := items[0]["extra"].(map[string]any)
	requireEqual(t, extra["modelCount"], 65)
	if got := extra["models"].([]string); len(got) != 60 {
		t.Fatalf("models 应截到 60 条，实得 %d", len(got))
	}
}

// failReader 立刻报错，用来覆盖读取失败的分支。
type failReader struct{}

func (failReader) Read([]byte) (int, error) { return 0, errors.New("读取中断") }

func TestDecodeRequestReadError(t *testing.T) {
	if _, err := decodeRequest(failReader{}); err == nil {
		t.Fatal("读取失败应报错")
	}
}

func TestGuardHostReachableBranches(t *testing.T) {
	t.Run("空主机名", func(t *testing.T) {
		err := guardHost("")
		if err == nil || !strings.Contains(err.Error(), "缺少主机名") {
			t.Fatalf("应报缺主机名，实得 %v", err)
		}
	})

	t.Run("主机名过长导致解析失败", func(t *testing.T) {
		// 单个标签超过 63 字符会在发起 DNS 之前就被判为非法，
		// 比"查一个不存在域名"更确定（不受本地 DNS 影响）
		bad := strings.Repeat("a", 300) + ".com"
		err := guardHost(bad)
		if err == nil {
			t.Fatal("非法主机名应报错")
		}
		if !strings.Contains(err.Error(), "无法解析主机") && !strings.Contains(err.Error(), "拒绝访问") {
			t.Fatalf("应报解析失败或拒绝，实得 %v", err)
		}
	})
}

func TestEncryptPasswordWithKeyErrors(t *testing.T) {
	t.Run("公钥不可解析", func(t *testing.T) {
		if _, err := encryptPasswordWithKey("p", "not-a-key"); err == nil {
			t.Fatal("坏公钥应报错")
		}
	})

	t.Run("明文超长", func(t *testing.T) {
		// 512 位密钥的明文上限是 53 字节
		if _, err := encryptPasswordWithKey(strings.Repeat("x", 54), scnetPublicKeyBase64); err == nil ||
			!strings.Contains(err.Error(), "明文过长") {
			t.Fatalf("超长明文应报错，实得 %v", err)
		}
	})
}

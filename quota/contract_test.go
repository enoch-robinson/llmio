package quota

import (
	"encoding/json"
	"math"
	"reflect"
	"strings"
	"testing"
)

func requireEqual(t *testing.T, got, want any) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("期望 %#v，实得 %#v", want, got)
	}
}

func requireNoError(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func requireErrorContains(t *testing.T, err error, fragments ...string) {
	t.Helper()
	if err == nil {
		t.Fatalf("应报错，期望包含 %q", fragments)
	}
	for _, fragment := range fragments {
		if !strings.Contains(err.Error(), fragment) {
			t.Errorf("错误应包含 %q，实得 %v", fragment, err)
		}
	}
}

func checkAliases[I, O ~string](t *testing.T, normalize func(I) O, want O, inputs ...I) {
	t.Helper()
	for _, input := range inputs {
		if got := normalize(input); got != want {
			t.Errorf("输入 %q：期望 %q，实得 %q", input, want, got)
		}
	}
}

func parseJSON(t *testing.T, s string) any {
	t.Helper()
	var v any
	if err := json.Unmarshal([]byte(s), &v); err != nil {
		t.Fatalf("测试数据不是合法 JSON: %v（原文 %s）", err, s)
	}
	return v
}

func approx(t *testing.T, got *float64, want float64, what string) {
	t.Helper()
	if got == nil {
		t.Fatalf("%s: 期望 %v，实得 nil", what, want)
	}
	if !(math.Abs(*got-want) < 1e-9) {
		t.Fatalf("%s: 期望 %v，实得 %v", what, want, *got)
	}
}

func checkOptionalFloat(t *testing.T, got, want *float64, field string) {
	t.Helper()
	if want != nil {
		approx(t, got, *want, field)
	} else if got != nil {
		t.Fatalf("%s 应当为 nil，实得 %v", field, *got)
	}
}

func mustNormalize(t *testing.T, raw any, opts NormalizeOptions) []Item {
	t.Helper()
	items, err := Normalize(raw, opts)
	requireNoError(t, err)
	return items
}

func normalizeOne(t *testing.T, raw string) Item {
	t.Helper()
	items := mustNormalize(t, parseJSON(t, raw), NormalizeOptions{})
	requireEqual(t, len(items), 1)
	return items[0]
}

func TestNormalizeUnit(t *testing.T) {
	t.Parallel()
	checkAliases(t, NormalizeUnit, UnitPercent, "%", "percent", "PERCENTAGE", "百分比")
	checkAliases(t, NormalizeUnit, UnitCNY, "cny", "RMB", "元", "人民币", "¥", "  元  ")
	checkAliases(t, NormalizeUnit, UnitUSD, "usd", "$", "美元")
	checkAliases(t, NormalizeUnit, UnitTokens, "token", "TOKENS", "令牌")
	checkAliases(t, NormalizeUnit, UnitCredits, "credit", "credits", "算力")
	checkAliases(t, NormalizeUnit, UnitCount, "time", "count", "次", "times")
	checkAliases(t, NormalizeUnit, UnitUnknown, "", "credits2", "点数")
}

func TestUnitKindOf(t *testing.T) {
	t.Parallel()
	checkAliases(t, UnitKindOf, KindPercent, UnitPercent)
	checkAliases(t, UnitKindOf, KindMoney, UnitCNY, UnitUSD)
	checkAliases(t, UnitKindOf, KindAmount, UnitTokens, UnitCredits, UnitCount)
	checkAliases(t, UnitKindOf, KindUnknown, UnitUnknown, "weird")
}

func TestNormalizeWindow(t *testing.T) {
	t.Parallel()
	checkAliases(t, NormalizeWindow, Window5h, "5h", "5小时", "五小时")
	checkAliases(t, NormalizeWindow, WindowDay, "day", "DAILY", "日", "天", "每日")
	checkAliases(t, NormalizeWindow, WindowWeek, "week", "weekly", "周", "每周")
	checkAliases(t, NormalizeWindow, WindowMonth, "month", "monthly", "月", "每月", " 月 ")
	checkAliases(t, NormalizeWindow, WindowTotal, "total", "总额", "余额", "all", "总计")
	checkAliases(t, NormalizeWindow, WindowNone, "", "季度")
}

func TestWindowLabel(t *testing.T) {
	t.Parallel()
	checkAliases(t, WindowLabel, "5 小时", Window5h)
	checkAliases(t, WindowLabel, "每日", WindowDay)
	checkAliases(t, WindowLabel, "每周", WindowWeek)
	checkAliases(t, WindowLabel, "每月", WindowMonth)
	checkAliases(t, WindowLabel, "总额", WindowTotal)
	checkAliases(t, WindowLabel, "", WindowNone, "other")
}

type example[I, O any] struct {
	name string
	in   I
	want O
}

func checkExamples[I, O any](t *testing.T, fn func(I) O, examples []example[I, O]) {
	t.Helper()
	for _, ex := range examples {
		t.Run(ex.name, func(t *testing.T) {
			requireEqual(t, fn(ex.in), ex.want)
		})
	}
}

func TestCoerceTime(t *testing.T) {
	t.Parallel()
	checkExamples(t, CoerceTime, []example[any, string]{
		{"nil", nil, ""},
		{"空串", "", ""},
		{"空白串", "   ", ""},
		{"秒级时间戳字符串", "1735689600", "2025-01-01T00:00:00Z"},
		{"毫秒级时间戳字符串", "1735689600000", "2025-01-01T00:00:00Z"},
		{"float64 秒", float64(1735689600), "2025-01-01T00:00:00Z"},
		{"float64 毫秒", float64(1735689600000), "2025-01-01T00:00:00Z"},
		{"int64 秒", int64(1735689600), "2025-01-01T00:00:00Z"},
		{"非正数时间戳", float64(0), ""},
		{"负数时间戳", int64(-1), ""},

		{"RFC3339", "2025-01-01T00:00:00Z", "2025-01-01T00:00:00Z"},
		{"T 分隔无时区", "2025-01-01T08:30:00", "2025-01-01T08:30:00Z"},
		{"空格分隔", "2025-01-01 08:30:00", "2025-01-01T08:30:00Z"},
		{"精确到分", "2025-01-01 08:30", "2025-01-01T08:30:00Z"},
		{"仅日期", "2025-01-01", "2025-01-01T00:00:00Z"},
		{"斜杠日期时间", "2025/01/01 08:30:00", "2025-01-01T08:30:00Z"},
		{"斜杠日期", "2025/01/01", "2025-01-01T00:00:00Z"},
		{"前后空白", "  2025-01-01  ", "2025-01-01T00:00:00Z"},

		{"无法解析", "not a time", ""},
		{"不支持的 Go 类型", true, ""},
	})
}

// 输入形状

func TestNormalizeInputShapes(t *testing.T) {
	t.Parallel()
	const one = `{"used":3,"total":10}`
	for name, body := range map[string]string{
		"items 数组":   `{"items":[` + one + `]}`,
		"裸数组":        `[` + one + `]`,
		"data 数组":    `{"data":[` + one + `]}`,
		"list 数组":    `{"list":[` + one + `]}`,
		"result 数组":  `{"result":[` + one + `]}`,
		"results 数组": `{"results":[` + one + `]}`,
		"单条对象":       one,
		"items 对象映射": `{"items":{"a":` + one + `}}`,
		"data 对象映射":  `{"data":{"a":` + one + `}}`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			approx(t, normalizeOne(t, body).Used, 3, "used")
		})
	}
	t.Run("items 标量映射", func(t *testing.T) {
		rows := mustNormalize(t, parseJSON(t, `{"items":{"a":5,"b":7}}`), NormalizeOptions{})
		requireEqual(t, len(rows), 2)
		approx(t, rows[0].Remaining, 5, "a")
		approx(t, rows[1].Remaining, 7, "b")
	})
	t.Run("跳过非对象", func(t *testing.T) {
		raw := parseJSON(t, `{"items":["bad",42,null,{"used":1,"total":2},[],{"used":3,"total":4}]}`)
		rows := mustNormalize(t, raw, NormalizeOptions{})
		requireEqual(t, len(rows), 2)
		approx(t, rows[0].Used, 1, "used")
		approx(t, rows[1].Used, 3, "used")
	})
}

func TestNormalizeErrors(t *testing.T) {
	t.Parallel()
	for name, raw := range map[string]any{
		"nil":       nil,
		"标量":        42.0,
		"字符串":       "hello",
		"空对象":       map[string]any{},
		"对象里没有数值字段": map[string]any{"foo": "bar"},
		"数组里全非对象":   []any{"a", 1, nil},
		"空数组回退到没有数值的外层对象": parseJSON(t, `{"items":[]}`),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, err := Normalize(raw, NormalizeOptions{})
			requireErrorContains(t, err)
		})
	}
}

// 这是契约里最重要的一条约定：不能把"看不懂"当成"没有余量"。
func TestNormalizeErrorIsNotSilentEmpty(t *testing.T) {
	t.Parallel()
	_, err := Normalize(map[string]any{"status": "ok", "message": "all good"}, NormalizeOptions{})
	requireErrorContains(t, err, "没有任何可识别")
}

func TestNormalizeCompletion(t *testing.T) {
	t.Parallel()
	used, total, remaining := new(6.0), new(10.0), new(4.0)
	check := func(raw string, u, total, left *float64) {
		t.Run(raw, func(t *testing.T) {
			it := normalizeOne(t, raw)
			checkOptionalFloat(t, it.Used, u, "used")
			checkOptionalFloat(t, it.Total, total, "total")
			checkOptionalFloat(t, it.Remaining, left, "remaining")
		})
	}
	check(`{"total":10,"remaining":4}`, used, total, remaining)
	check(`{"used":6,"remaining":4}`, used, total, remaining)
	check(`{"used":6,"total":10}`, used, total, remaining)
	check(`{"used":6,"total":10,"remaining":3}`, used, total, new(3.0))
	check(`{"total":10}`, nil, total, nil)
	check(`{"used":6}`, used, nil, nil)
	check(`{"remaining":4}`, nil, nil, remaining)
	check(`{"used":"abc","total":10,"remaining":4}`, used, total, remaining)
	check(`{"used":"6","total":"10.5"}`, used, new(10.5), new(4.5))
	check(`{"remaining":"42%","total":100}`, new(58.0), new(100.0), new(42.0))

	raw := map[string]any{"used": math.NaN(), "total": math.Inf(1), "remaining": 4.0}
	items := mustNormalize(t, raw, NormalizeOptions{})
	checkOptionalFloat(t, items[0].Used, nil, "NaN")
	checkOptionalFloat(t, items[0].Total, nil, "Inf")
}

func TestNormalizeFieldAliases(t *testing.T) {
	t.Parallel()
	for name, raw := range map[string]string{
		"used/usedAmount": `{"usedAmount":1,"total":10}`,
		"usage":           `{"usage":1,"limit":10}`,
		"中文已用/总量":         `{"已用":1,"总量":10}`,
		"consumed/quota":  `{"consumed":1,"quota":10}`,
		"snake_case":      `{"used_amount":1,"total_amount":10}`,
	} {
		t.Run(name, func(t *testing.T) {
			it := normalizeOne(t, raw)
			approx(t, it.Used, 1, "used")
			approx(t, it.Total, 10, "total")
		})
	}
}

func TestNormalizeRemainingAliases(t *testing.T) {
	t.Parallel()
	for _, key := range []string{"remaining", "remain", "left", "balance", "剩余", "余额"} {
		t.Run(key, func(t *testing.T) {
			raw := map[string]any{key: 4.0, "total": 10.0}
			items := mustNormalize(t, raw, NormalizeOptions{})
			approx(t, items[0].Remaining, 4, key)
		})
	}
}

func TestNormalizeMetadata(t *testing.T) {
	t.Parallel()
	it := normalizeOne(t, `{"items": {"mykey": {
		"used":1, "total":2, "window":"每月", "extra":{"a":1,"b":"x"},
		"resetAt":"2025-01-01 00:00:00", "expireAt":1735689600000
	}}}`)
	requireEqual(t, it.ID, "mykey")
	requireEqual(t, it.Label, "mykey")
	requireEqual(t, it.Window, WindowMonth)
	requireEqual(t, it.ResetAt, "2025-01-01T00:00:00Z")
	requireEqual(t, it.ExpireAt, "2025-01-01T00:00:00Z")
	requireEqual(t, it.Extra, map[string]any{"a": 1.0, "b": "x"})

	raw := parseJSON(t, `[{"used":1,"extra":"not a map","resetAt":"下个月"},{"total":4}]`)
	items := mustNormalize(t, raw, NormalizeOptions{IDPrefix: "src-"})
	requireEqual(t, len(items), 2)
	requireEqual(t, items[0].ResetAt, "")
	requireEqual(t, len(items[0].Extra), 0)
	requireEqual(t, items[0].ID, "src-item-1")
	requireEqual(t, items[1].ID, "src-item-2")
}

func TestNormalizeStatus(t *testing.T) {
	t.Parallel()
	checkAliases(t, NormalizeStatus, StatusOK, "ok", "normal", "healthy", "good", "正常", "OK")
	checkAliases(t, NormalizeStatus, StatusWarning, "warning", "warn", "low", "告警", "偏低", "  Warning  ")
	checkAliases(t, NormalizeStatus, StatusExhausted, "exhausted", "depleted", "empty", "used", "已用尽", "耗尽")
	checkAliases(t, NormalizeStatus, StatusUnknown, "", "weird", "paused")
}

func TestStatusDerivation(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name      string
		raw       string
		warningAt float64
		want      Status
	}{
		{name: "显式健康优先于零余额", raw: `{"remaining":0,"status":"ok"}`, want: StatusOK},
		{name: "零余额优先于低用量", raw: `{"remaining":0,"percent":10}`, want: StatusExhausted},
		{name: "恰好达到阈值", raw: `{"percent":80}`, warningAt: 80, want: StatusWarning},
		{name: "额度充足", raw: `{"used": 1, "total": 100}`, warningAt: 80, want: StatusOK},
		{name: "达到告警线", raw: `{"used": 85, "total": 100}`, warningAt: 80, want: StatusWarning},
		{name: "恰好用完", raw: `{"used": 100, "total": 100}`, warningAt: 80, want: StatusExhausted},
		{name: "超额", raw: `{"used": 120, "total": 100}`, warningAt: 80, want: StatusExhausted},
		{name: "无剩余字段时按百分比判断用尽", raw: `{"used": 5, "percent": 120}`, warningAt: 80, want: StatusExhausted},
		{name: "未设告警线则不低于告警", raw: `{"used": 85, "total": 100}`, warningAt: 0, want: StatusOK},
		{name: "告警线为100时只有用尽才告警", raw: `{"used": 99, "total": 100}`, warningAt: 100, want: StatusOK},
		{name: "剩余归零", raw: `{"remaining": 0}`, want: StatusExhausted},
		{name: "剩余为正", raw: `{"remaining": 5}`, want: StatusOK},
		{name: "只有标签和剩余量也能判定状态", raw: `{"label": "x", "remaining": 5}`, want: StatusOK},
		{name: "上游显式状态优先", raw: `{"used": 1, "total": 100, "status": "exhausted"}`, want: StatusExhausted},
		{name: "未知状态回退到百分比推导", raw: `{"used": 90, "total": 100, "status": "много"}`, warningAt: 80, want: StatusWarning},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			items := mustNormalize(t, parseJSON(t, tc.raw), NormalizeOptions{WarningAt: tc.warningAt})
			requireEqual(t, items[0].Status, tc.want)
		})
	}
}

func TestWorstStatus(t *testing.T) {
	t.Parallel()
	checkExamples(t, WorstStatus, []example[[]Item, Status]{
		{"空列表视为 ok", nil, StatusOK},
		{"全 ok", []Item{{Status: StatusOK}, {Status: StatusOK}}, StatusOK},
		{"有告警取告警", []Item{{Status: StatusOK}, {Status: StatusWarning}}, StatusWarning},
		{"有耗尽取耗尽", []Item{{Status: StatusWarning}, {Status: StatusExhausted}}, StatusExhausted},
		{"unknown 排在 ok 之后警告之前", []Item{{Status: StatusOK}, {Status: StatusUnknown}}, StatusUnknown},
		{"告警重于 unknown", []Item{{Status: StatusUnknown}, {Status: StatusWarning}}, StatusWarning},
	})
}

// 展示文本

func TestDefaultFormat(t *testing.T) {
	t.Parallel()
	checkExamples(t, DefaultFormat, []example[Item, string]{
		{"百分比恒为剩余（自带单位符号，不拼 unit）",
			Item{Unit: UnitPercent, Remaining: new(8.0), Used: new(92.0), Total: new(100.0)}, "{remaining}%"},
		{"金额有总量 —— 主体仍是剩余", Item{Unit: UnitCNY, Used: new(3.0), Total: new(10.0)}, "{remaining} / {total} {unit}"},
		{"额度有总量", Item{Unit: UnitTokens, Used: new(3.0), Total: new(10.0)}, "{remaining} / {total} {unit}"},
		{"金额只有剩余 —— 要报出币种", Item{Unit: UnitUSD, Remaining: new(7.0)}, "{remaining} {unit}"},
		{"额度只有剩余 —— 单位本身无歧义", Item{Unit: UnitTokens, Remaining: new(7.0)}, "{remaining}"},
		{"金额只有已用", Item{Unit: UnitCNY, Used: new(3.0)}, "{used} {unit}"},
		{"额度只有已用", Item{Unit: UnitTokens, Used: new(3.0)}, "{used}"},
		{"单位未知且有总量 —— 不拼空单位", Item{Used: new(3.0), Total: new(10.0)}, "{remaining} / {total}"},
		{"单位未知且只有剩余", Item{Remaining: new(7.0)}, "{remaining}"},
		{"只有总量", Item{Unit: UnitTokens, Total: new(10.0)}, "{total} {unit}"},
		{"三个分量全无 —— 交给渲染器产出空串", Item{}, "{remaining}"},
	})
}

func TestNormalizeText(t *testing.T) {
	t.Parallel()
	requireEqual(t, RenderItem(Item{}), "")
	for body, want := range map[string]string{
		`{"remaining":42,"unit":"tokens"}`:                                     "42",
		`{"remaining":42,"currency":"CNY"}`:                                    "42.00 CNY",
		`{"used":3,"total":10,"unit":"tokens"}`:                                "7 / 10 tokens",
		`{"used":300,"total":1000,"unit":"tokens","format":"额度 {percent:0}%"}`: "额度 30%",
	} {
		requireEqual(t, normalizeOne(t, body).Text, want)
	}
}

func TestRenderTemplate(t *testing.T) {
	t.Parallel()
	item := Item{
		Label: "月度额度", Unit: UnitTokens, Window: WindowMonth,
		Used: new(300.0), Total: new(1000.0), Remaining: new(700.0), Percent: new(30.0),
	}

	render := func(format string) string {
		return RenderTemplate(format, item)
	}
	checkExamples(t, render, []example[string, string]{
		{"remaining 与 total", "{remaining} / {total}", "700 / 1000"},
		{"percent", "{percent}%", "30.0%"},
		{"percent 指定精度", "{percent:0}%", "30%"},
		{"used 指定精度", "{used:2}", "300.00"},
		{"unit 与 label", "{label} {unit}", "月度额度 tokens"},
		{"window 渲染为中文", "{used} {window}", "300 每月"},
		{"无占位符原样", "固定文本", "固定文本"},
		{"未知占位符保留", "{nope}", "{nope}"},
		{"未闭合花括号保留", "abc{used", "abc{used"},
	})
	requireEqual(t, RenderTemplate("{used}|{total}|{percent}", Item{}), "||")
}

func TestHumanizeAmount(t *testing.T) {
	t.Parallel()
	tests := []struct {
		in   float64
		want string
	}{
		{0, "0"},
		{999, "999"},
		{1234, "1234"},
		{10000, "1万"},
		{12345, "1.23万"},
		{100000000, "1亿"},
		{123456789, "1.23亿"},
		{1500.5, "1500.5"},
		{-20000, "-2万"},
	}
	for _, tc := range tests {
		if got := humanizeAmount(tc.in); got != tc.want {
			t.Fatalf("humanizeAmount(%v): 期望 %q，实得 %q", tc.in, tc.want, got)
		}
	}
}

func TestFormatNumMoneyAndPercent(t *testing.T) {
	t.Parallel()
	requireEqual(t, formatNum(new(12.5), UnitCNY, -1), "12.50")
	requireEqual(t, formatNum(new(30.0), UnitPercent, -1), "30.0")
	requireEqual(t, formatNum(nil, UnitCNY, -1), "")
	requireEqual(t, formatNum(new(1.23456), UnitCNY, 4), "1.2346")
}

// 字面值转换

// 两个只为 toStr 的用例而生的命名类型：一个命名 string（该被接受），
// 一个命名 int（该被拒绝，免得按 kind 放行时把数字也吞进来）。
type windowWithSpace string

type statusCode int

func TestToStr(t *testing.T) {
	t.Parallel()
	tests := []struct {
		in   any
		want string
	}{
		{"  x  ", "x"},
		{float64(42), "42"},
		{float64(42.5), "42.5"},
		{int64(7), "7"},
		{true, "true"},
		{false, "false"},
		{nil, ""},
		{[]any{1}, ""},
		// 命名 string 类型必须与 string 同等对待。原先它们落进 default
		// 变成空串，于是适配器填的 window 一路静默消失。
		{WindowWeek, "week"},
		{WindowNone, ""},
		{UnitUSD, "USD"},
		{windowWithSpace("  每月  "), "每月"},
		// 非字符串的命名类型仍应被拒（这里给的是命名 int）
		{statusCode(400), ""},
	}
	for _, tc := range tests {
		if got := toStr(tc.in); got != tc.want {
			t.Fatalf("toStr(%v): 期望 %q，实得 %q", tc.in, tc.want, got)
		}
	}
}

func TestToFloat(t *testing.T) {
	t.Parallel()
	for _, v := range []any{nil, "", "abc", []any{}} {
		if got := toFloat(v); got != nil {
			t.Errorf("toFloat(%#v) 应为 nil，实得 %v", v, *got)
		}
	}
	requireEqual(t, toFloat(5), new(5.0))
	requireEqual(t, toFloat(int64(5)), new(5.0))
	requireEqual(t, toFloat("  7.5  "), new(7.5))
}

// 同一份数据每次归一的结果必须完全一致，否则界面会无故跳动。
func TestNormalizeIsDeterministic(t *testing.T) {
	t.Parallel()
	raw := `{"items": {"z": {"used":1,"total":2}, "a": {"used":3,"total":4}, "m": {"used":5,"total":6}}}`
	for i := 0; i < 20; i++ {
		items := mustNormalize(t, parseJSON(t, raw), NormalizeOptions{})
		ids := make([]string, 0, len(items))
		for _, it := range items {
			ids = append(ids, it.ID)
		}
		requireEqual(t, ids, []string{"a", "m", "z"})
	}
}

// percent 表示已用比例。显式值优先，不能据此改写上游实际给出的用量。
func TestNormalizePercent(t *testing.T) {
	t.Parallel()
	check := func(raw string, used, percent float64, status Status) {
		t.Run(raw, func(t *testing.T) {
			items := mustNormalize(t, parseJSON(t, raw), NormalizeOptions{WarningAt: 80})
			requireEqual(t, len(items), 1)
			it := items[0]
			approx(t, it.Total, 100, "total")
			approx(t, it.Used, used, "used")
			approx(t, it.Remaining, 100-used, "remaining")
			approx(t, it.Percent, percent, "percent")
			requireEqual(t, it.Status, status)
		})
	}
	check(`{"used":90,"total":100}`, 90, 90, StatusWarning)
	check(`{"used":10,"total":100}`, 10, 10, StatusOK)
	check(`{"used":25,"unit":"%"}`, 25, 25, StatusOK)
	check(`{"remaining":25,"unit":"%"}`, 75, 75, StatusOK)
	check(`{"used":50,"total":100,"percent":12}`, 50, 12, StatusOK)
	check(`{"percent":73}`, 73, 73, StatusOK)
	check(`{"percent":100}`, 100, 100, StatusExhausted)

	it := normalizeOne(t, `{"total":50,"unit":"%"}`)
	checkOptionalFloat(t, it.Remaining, nil, "remaining")
	requireEqual(t, it.Status, StatusUnknown)
	_, err := Normalize(parseJSON(t, `{"percent":50,"unit":"CREDITS"}`), NormalizeOptions{})
	requireErrorContains(t, err)
}

func TestExtractRowsAcceptsMapSlice(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		raw  any
		used int
	}{
		{"顶层 map 切片", []map[string]any{{"used": 5, "total": 10}}, 5},
		{"容器内 map 切片", map[string]any{"items": []map[string]any{{"used": 5}}}, 5},
		{"容器内空 map 切片落到后续分支", map[string]any{
			"items": []map[string]any{},
			"data":  map[string]any{"k": map[string]any{"used": 2}},
		}, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			checkExtractedRow(t, tc.raw, "used", tc.used)
		})
	}
}

func checkExtractedRow(t *testing.T, raw any, key string, want int) {
	t.Helper()
	rows, err := extractRows(raw)
	requireNoError(t, err)
	requireEqual(t, len(rows), 1)
	requireEqual(t, rows[0][key], want)
}

func TestExtractRowsContainerFallback(t *testing.T) {
	t.Parallel()
	checkExtractedRow(t, map[string]any{
		"items": []any{"不是对象"},
		"data":  []any{map[string]any{"used": 9}},
	}, "used", 9)
	checkExtractedRow(t, map[string]any{"items": []any{"不是对象"}, "total": 3}, "total", 3)
	_, err := Normalize(parseJSON(t, `{"items":{},"data":[{"used":9}]}`), NormalizeOptions{})
	requireErrorContains(t, err, "没有任何可识别")
}

// `{"usage": {"rolling": ..., "weekly": ..., "monthly": ...}}` 是 opencode 的 /usage
// 形状，也是用户脚本最容易原样丢回来的形状。整行认不出数值时才摊开——
// 认得出来说明用的是平铺写法，再摊一次就会凭空多出条目。
func TestNormalizeWindowContainer(t *testing.T) {
	t.Parallel()
	raw := parseJSON(t, `[
		{"id": "item-1", "label": "item-1", "usage": {
			"rolling": {"percent": 0,  "resetsAt": "2026-10-04T08:32:15.000Z", "status": "ok"},
			"weekly":  {"percent": 73, "resetsAt": "2026-10-05T00:00:00.000Z", "status": "ok"},
			"monthly": {"percent": 36, "resetsAt": "2026-10-28T01:22:15.000Z", "status": "ok"}
		}}
	]`)
	items := mustNormalize(t, raw, NormalizeOptions{IDPrefix: "s1:"})
	requireEqual(t, len(items), 3)

	// 展开后的顺序按窗口长短固定：5 小时 → 每周 → 每月
	want := []struct {
		id      string
		label   string
		window  Window
		percent float64
	}{
		{"s1:item-1:rolling", "5 小时", Window5h, 0},
		{"s1:item-1:weekly", "每周", WindowWeek, 73},
		{"s1:item-1:monthly", "每月", WindowMonth, 36},
	}
	for i, w := range want {
		it := items[i]
		requireEqual(t, it.ID, w.id)
		requireEqual(t, it.Label, w.label)
		requireEqual(t, it.Window, w.window)
		requireEqual(t, it.Unit, UnitPercent)
		requireEqual(t, it.Status, StatusOK)
		approx(t, it.Percent, w.percent, "percent")
	}
	// 时间与状态一并带过来：摊开不该丢掉窗口自己的字段
	requireEqual(t, items[1].ResetAt, "2026-10-05T00:00:00Z")
	requireEqual(t, items[2].ResetAt, "2026-10-28T01:22:15Z")
}

// 容器字段名不在名单里，但形状对（值全是对象）时也要认——上游换个名字
// 就整源认不出，是这类"按名字认"的写法最容易犯的错。
func TestNormalizeUnknownContainerExpands(t *testing.T) {
	t.Parallel()
	items := mustNormalize(t, parseJSON(t, `{"套餐": {
		"5h":    {"percent": 10},
		"month": {"percent": 20}
	}}`), NormalizeOptions{})
	requireEqual(t, len(items), 2)
	requireEqual(t, items[0].Window, Window5h)
	requireEqual(t, items[1].Window, WindowMonth)
}

func TestNormalizeWindowFallbacks(t *testing.T) {
	t.Parallel()
	it := normalizeOne(t, `{"label":null,"name":"套餐甲","usage":{"remaining":3}}`)
	requireEqual(t, it.Label, "套餐甲")

	items := mustNormalize(t, parseJSON(t, `{
		"套餐": {"custom":{"used":2}, "day":{"used":1}},
		"元信息": {"duration":1, "extra":{"used":9}}
	}`), NormalizeOptions{})
	requireEqual(t, len(items), 2)
	requireEqual(t, items[0].Window, WindowDay)
	requireEqual(t, items[1].Window, WindowNone)
	requireEqual(t, items[1].Label, "custom")
}

func TestNormalizeMultipleWindowContainers(t *testing.T) {
	t.Parallel()
	raw := parseJSON(t, `{
		"key":"plan","name":"套餐",
		"usage":{"weekly":{"used":2},"week":{"used":1,"id":"override"},"remaining":99},
		"meters":{"remaining":3},
		"other":{"month":{"used":4}}
	}`)
	items := mustNormalize(t, raw, NormalizeOptions{IDPrefix: "src:"})
	requireEqual(t, len(items), 3)
	requireEqual(t, items[0].ID, "override")
	requireEqual(t, items[0].Used, new(1.0))
	requireEqual(t, items[1].ID, "src:plan:weekly")
	requireEqual(t, items[1].Used, new(2.0))
	requireEqual(t, items[2].ID, "src:plan")
	requireEqual(t, items[2].Label, "套餐")
	requireEqual(t, items[2].Remaining, new(3.0))
}

// 数嵌在容器里（usage 里直接放 used/total）也是常见形状：容器本身当一条看。
func TestNormalizeNestedSingleRow(t *testing.T) {
	t.Parallel()
	it := normalizeOne(t, `{"usage": {"used": 5, "total": 10}}`)
	approx(t, it.Used, 5, "used")
	approx(t, it.Total, 10, "total")
}

// 整行自己就有数值时不再摊父级，否则一个数值会长出好几条重复条目。
func TestNormalizeRowWithNumbersIsNotExpanded(t *testing.T) {
	t.Parallel()
	it := normalizeOne(t, `{
		"used": 1, "total": 2,
		"usage": {"monthly": {"percent": 50}, "weekly": {"percent": 10}}
	}`)
	approx(t, it.Used, 1, "used")
}

func TestStatusRank(t *testing.T) {
	t.Parallel()
	// 顺序是行为承诺：ok < unknown < warning < exhausted
	if !(StatusRank(StatusOK) < StatusRank(StatusUnknown) &&
		StatusRank(StatusUnknown) < StatusRank(StatusWarning) &&
		StatusRank(StatusWarning) < StatusRank(StatusExhausted)) {
		t.Fatalf("状态序不符: ok=%d unknown=%d warning=%d exhausted=%d",
			StatusRank(StatusOK), StatusRank(StatusUnknown),
			StatusRank(StatusWarning), StatusRank(StatusExhausted))
	}

	// 未知状态按 unknown 处理，而不是排到最后——
	// 排最后会让它盖过真实的 exhausted，"最差"就报错了
	if StatusRank(Status("乱七八糟")) != StatusRank(StatusUnknown) {
		t.Fatalf("未识别状态应按 unknown 计，实得 %d", StatusRank(Status("乱七八糟")))
	}
	if StatusRank(Status("")) != StatusRank(StatusUnknown) {
		t.Fatal("空状态应按 unknown 计")
	}
}

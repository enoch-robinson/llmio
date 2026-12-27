package service

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/atopos31/llmio/models"
)

// ---------------------------------------------------------------------------
// 测试辅助
// ---------------------------------------------------------------------------

func setupPeakDB(t *testing.T) {
	t.Helper()
	db := openTempSQLite(t, "peak.db", &models.Config{})
	prev := models.DB
	models.DB = db
	InvalidatePeakCalendar()
	t.Cleanup(func() {
		models.DB = prev
		InvalidatePeakCalendar()
	})
}

// sh 构造指定时区的时间，便于断言时不受运行环境时区影响。
func sh(t *testing.T, y int, m time.Month, d, hh, mm int) time.Time {
	t.Helper()
	loc, err := time.LoadLocation("Asia/Shanghai")
	if err != nil {
		t.Fatalf("load tz: %v", err)
	}
	return time.Date(y, m, d, hh, mm, 0, 0, loc)
}

func enabledPeakTerms(periods ...models.PeakPeriod) models.PeakTerms {
	return models.PeakTerms{Enabled: true, Periods: periods}
}

func nightDiscount() models.PeakPeriod {
	return models.PeakPeriod{Name: "夜间", Start: "00:30", End: "08:30", Multiplier: 0.25}
}

// ---------------------------------------------------------------------------
// 时钟解析
// ---------------------------------------------------------------------------

func TestParseClock(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		in      string
		want    int
		wantErr bool
	}{
		{name: "零点", in: "00:00", want: 0},
		{name: "常规", in: "08:30", want: 8*60 + 30},
		{name: "带前导零", in: "09:05", want: 9*60 + 5},
		{name: "无前导零", in: "9:5", want: 9*60 + 5},
		{name: "23:59", in: "23:59", want: 23*60 + 59},
		{name: "24:00 表示一天结束", in: "24:00", want: 1440},
		{name: "前后空白", in: "  08:30  ", want: 8*60 + 30},
		{name: "冒号两侧空白", in: " 08 : 30 ", want: 8*60 + 30},

		{name: "小时越界", in: "25:00", wantErr: true},
		{name: "分钟越界", in: "08:60", wantErr: true},
		{name: "负数", in: "-1:00", wantErr: true},
		{name: "24:01 非法", in: "24:01", wantErr: true},
		{name: "缺少分钟", in: "08", wantErr: true},
		{name: "缺少小时", in: ":30", wantErr: true},
		{name: "非数字", in: "ab:cd", wantErr: true},
		{name: "小时合法但分钟非数字", in: "08:xx", wantErr: true},
		{name: "多余冒号", in: "08:30:00", wantErr: true},
		{name: "空串", in: "", wantErr: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := ParseClock(tc.in)
			if (err != nil) != tc.wantErr {
				t.Fatalf("ParseClock(%q) = (%d, %v)，wantErr=%v", tc.in, got, err, tc.wantErr)
			}
			if !tc.wantErr && got != tc.want {
				t.Fatalf("ParseClock(%q) = %d，期望 %d", tc.in, got, tc.want)
			}
		})
	}
}

func TestInClockWindow(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		minutes    int
		start, end int
		want       bool
	}{
		// 普通窗口 [start, end)
		{name: "窗口内", minutes: 600, start: 540, end: 660, want: true},
		{name: "等于起点含在内", minutes: 540, start: 540, end: 660, want: true},
		{name: "等于终点不含", minutes: 660, start: 540, end: 660, want: false},
		{name: "起点之前", minutes: 539, start: 540, end: 660, want: false},
		{name: "终点之后", minutes: 661, start: 540, end: 660, want: false},

		// start == end 视为全天
		{name: "起止相同视为全天-零点", minutes: 0, start: 0, end: 0, want: true},
		{name: "起止相同视为全天-正午", minutes: 720, start: 0, end: 0, want: true},

		// 跨零点（start > end）
		{name: "跨零点-起点之后", minutes: 23 * 60, start: 22 * 60, end: 6 * 60, want: true},
		{name: "跨零点-终点之前", minutes: 5 * 60, start: 22 * 60, end: 6 * 60, want: true},
		{name: "跨零点-恰在起点", minutes: 22 * 60, start: 22 * 60, end: 6 * 60, want: true},
		{name: "跨零点-恰在终点不含", minutes: 6 * 60, start: 22 * 60, end: 6 * 60, want: false},
		{name: "跨零点-窗口外", minutes: 12 * 60, start: 22 * 60, end: 6 * 60, want: false},

		// 夜间优惠的实际形态 00:30-08:30
		{name: "00:30-08:30 内", minutes: 3 * 60, start: 30, end: 8*60 + 30, want: true},
		{name: "00:30-08:30 外", minutes: 12 * 60, start: 30, end: 8*60 + 30, want: false},
		{name: "00:30 之前", minutes: 10, start: 30, end: 8*60 + 30, want: false},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := InClockWindow(tc.minutes, tc.start, tc.end); got != tc.want {
				t.Fatalf("want %v, got %v", tc.want, got)
			}
		})
	}
}

// ---------------------------------------------------------------------------
// 工作日判定
// ---------------------------------------------------------------------------

func TestIsWorkday(t *testing.T) {
	t.Parallel()

	weekdays := []int{1, 2, 3, 4, 5}
	regular := models.PeakCalendar{Weekdays: weekdays}
	custom := models.PeakCalendar{Weekdays: []int{2}}
	overrides := models.PeakCalendar{
		Weekdays: weekdays,
		DateOverrides: map[string]string{
			"2026-10-02": models.DateOverrideRest,
			"2026-10-10": models.DateOverrideWork,
		},
	}
	unknown := models.PeakCalendar{
		Weekdays:      weekdays,
		DateOverrides: map[string]string{"2026-09-28": "nonsense"},
	}
	monday := sh(t, 2026, 9, 28, 12, 0)
	saturday := sh(t, 2026, 10, 3, 12, 0)
	for _, tc := range []struct {
		name string
		cal  models.PeakCalendar
		at   time.Time
		want bool
	}{
		{"周一工作", regular, monday, true},
		{"周六休息", regular, saturday, false},
		{"周日休息", regular, sh(t, 2026, 10, 4, 12, 0), false},
		{"默认周一工作", models.PeakCalendar{}, monday, true},
		{"默认周六休息", models.PeakCalendar{}, saturday, false},
		{"国庆周五放假", overrides, sh(t, 2026, 10, 2, 12, 0), false},
		{"调休周六上班", overrides, sh(t, 2026, 10, 10, 12, 0), true},
		{"未知覆盖值回落到星期规则", unknown, monday, true},
		{"仅周二工作", custom, sh(t, 2026, 9, 29, 12, 0), true},
		{"仅周二工作时周一休息", custom, monday, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := NewPeakResolver(models.PeakTerms{}, tc.cal)
			if got := r.IsWorkday(tc.at); got != tc.want {
				t.Fatalf("IsWorkday(%v) = %v，期望 %v", tc.at, got, tc.want)
			}
		})
	}
}

// ---------------------------------------------------------------------------
// 时段解析
// ---------------------------------------------------------------------------

func TestResolvePeriod(t *testing.T) {
	t.Parallel()

	weekdays := models.PeakCalendar{Weekdays: []int{1, 2, 3, 4, 5}}
	plain := models.PeakCalendar{}
	priority := NewPeakResolver(enabledPeakTerms(
		models.PeakPeriod{Name: "尖峰", Start: "12:00", End: "14:00", Multiplier: 2, Workday: new(true)},
		models.PeakPeriod{Name: "标准", Start: "00:00", End: "24:00", Multiplier: 1},
	), weekdays)
	night := NewPeakResolver(enabledPeakTerms(nightDiscount()), plain)
	weekend := NewPeakResolver(enabledPeakTerms(
		models.PeakPeriod{Name: "周末优惠", Start: "00:00", End: "24:00", Multiplier: 0.5, Days: []int{0, 6}},
	), plain)
	byWorkday := NewPeakResolver(enabledPeakTerms(
		models.PeakPeriod{Name: "工作日价", Start: "00:00", End: "24:00", Multiplier: 1, Workday: new(true)},
		models.PeakPeriod{Name: "休息日价", Start: "00:00", End: "24:00", Multiplier: 0.5, Workday: new(false)},
	), weekdays)
	badStart := NewPeakResolver(enabledPeakTerms(
		models.PeakPeriod{Name: "坏时段", Start: "bogus", End: "24:00", Multiplier: 9},
		models.PeakPeriod{Name: "好东西", Start: "00:00", End: "24:00", Multiplier: 1.5},
	), plain)
	badEnd := NewPeakResolver(enabledPeakTerms(
		models.PeakPeriod{Name: "起点合法终点坏", Start: "00:00", End: "25:99", Multiplier: 9},
		models.PeakPeriod{Name: "正常", Start: "00:00", End: "24:00", Multiplier: 1.5},
	), plain)
	monday := sh(t, 2026, 9, 28, 12, 0)
	saturday := sh(t, 2026, 10, 3, 12, 0)
	for _, tc := range []struct {
		name       string
		r          PeakResolver
		at         time.Time
		period     string
		multiplier float64
	}{
		{"重叠时首个命中优先", priority, sh(t, 2026, 9, 28, 13, 0), "尖峰", 2},
		{"午间以外回落标准", priority, sh(t, 2026, 9, 28, 9, 0), "标准", 1},
		{"凌晨命中夜间", night, sh(t, 2026, 9, 28, 2, 0), "夜间", 0.25},
		{"正午不命中夜间", night, monday, "", 1},
		{"周六命中周末优惠", weekend, saturday, "周末优惠", 0.5},
		{"周一不命中周末优惠", weekend, monday, "", 1},
		{"周一工作日价", byWorkday, monday, "工作日价", 1},
		{"周六休息日价", byWorkday, saturday, "休息日价", 0.5},
		{"跳过非法起点", badStart, monday, "好东西", 1.5},
		{"跳过非法终点", badEnd, monday, "正常", 1.5},
		{"无时段", NewPeakResolver(enabledPeakTerms(), plain), monday, "", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := tc.r.ResolvePeriod(tc.at)
			if tc.period == "" {
				if p != nil {
					t.Fatalf("ResolvePeriod(%v) 应为 nil，实得 %+v", tc.at, p)
				}
			} else if p == nil || p.Name != tc.period || p.Multiplier != tc.multiplier {
				t.Fatalf("ResolvePeriod(%v) 应为 %q ×%v，实得 %+v", tc.at, tc.period, tc.multiplier, p)
			}
			m, name, _ := tc.r.resolveSchedulePoint(tc.at)
			if m != tc.multiplier || name != tc.period {
				t.Fatalf("预览 %v 应为 %q ×%v，实得 %q ×%v", tc.at, tc.period, tc.multiplier, name, m)
			}
		})
	}
}

func TestResolveMultiplier(t *testing.T) {
	t.Parallel()

	night := enabledPeakTerms(nightDiscount())
	off := night
	off.Enabled = false
	allDay := enabledPeakTerms(models.PeakPeriod{Name: "全天", Start: "00:00", End: "24:00", Multiplier: 2})
	early := sh(t, 2026, 9, 28, 2, 0)
	noon := sh(t, 2026, 9, 28, 12, 0)
	// 同一绝对时刻，在 Asia/Shanghai 是 02:00（命中夜间），在 UTC 是 18:00（不命中）。
	at := time.Date(2026, 9, 27, 18, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name   string
		terms  models.PeakTerms
		zone   string
		at     time.Time
		multi  float64
		period string
	}{
		{"启用且命中", night, "", early, 0.25, "夜间"},
		{"启用但未命中回落基础价", night, "", noon, 1, ""},
		{"未启用时恒为基础价", off, "", early, 1, ""},
		{"上海次日凌晨命中", night, "Asia/Shanghai", at, 0.25, "夜间"},
		{"同一时刻 UTC 不命中", night, "UTC", at, 1, ""},
		// 时区无法解析时应退回原时间，而不是失败
		{"未知时区不阻断判定", allDay, "Not/AZone", noon, 2, "全天"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := NewPeakResolver(tc.terms, models.PeakCalendar{Timezone: tc.zone})
			m, name := r.ResolveMultiplier(tc.at)
			if m != tc.multi || name != tc.period {
				t.Fatalf("ResolveMultiplier(%v, %q) = %v/%q，期望 %v/%q", tc.at, tc.zone, m, name, tc.multi, tc.period)
			}
		})
	}
}

func TestTzLocationCache(t *testing.T) {
	t.Parallel()

	first := tzLocation("Asia/Shanghai")
	if first == nil {
		t.Fatalf("Asia/Shanghai 应能加载")
	}
	if second := tzLocation("Asia/Shanghai"); second != first {
		t.Fatalf("同名应命中缓存返回同一指针")
	}
	if tzLocation("") != nil {
		t.Fatalf("空名应回 nil（未配置语义）")
	}
	if tzLocation("Not/AZone") != nil {
		t.Fatalf("坏名应回 nil（加载失败语义）")
	}
	if got := tzLocation("UTC"); got != time.UTC {
		t.Fatalf("UTC 应等于 time.UTC，实得 %v", got)
	}
}

func TestResolverReturnsBothHalves(t *testing.T) {
	t.Parallel()

	// 判定器同时持有条款与日历，两个取值器各自原样返回自己那一半——
	// 别让"取条款"顺手把日历也塞进去，那样调用方就分不清哪份是哪份了。
	terms := models.PeakTerms{Enabled: true, Periods: []models.PeakPeriod{
		{Name: "夜间", Start: "00:00", End: "08:00", Multiplier: 0.25},
	}}
	cal := models.PeakCalendar{Timezone: "UTC", Weekdays: []int{6}}
	r := NewPeakResolver(terms, cal)

	if got := r.Terms(); !got.Enabled || len(got.Periods) != 1 || got.Periods[0].Name != "夜间" {
		t.Fatalf("Terms() 应返回条款，实得 %+v", got)
	}
	if got := r.Calendar(); got.Timezone != "UTC" || len(got.Weekdays) != 1 || got.Weekdays[0] != 6 {
		t.Fatalf("Calendar() 应返回日历，实得 %+v", got)
	}
}

// ---------------------------------------------------------------------------
// 乘数应用
// ---------------------------------------------------------------------------

func TestApplyPeakMultiplier(t *testing.T) {
	t.Parallel()

	type prices struct {
		input, cacheRead, output float64
	}
	for _, tc := range []struct {
		name       string
		base       prices
		multiplier float64
		want       prices
	}{
		{"乘数为 1 时原值返回", prices{1, 2, 3}, 1, prices{1, 2, 3}},
		{"打折", prices{4, 2, 8}, 0.25, prices{1, 0.5, 2}},
		{"加价", prices{2, 3, 4}, 2, prices{4, 6, 8}},
		{"乘数为 0 时归零", prices{5, 5, 5}, 0, prices{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			i, c, o := ApplyPeakMultiplier(tc.base.input, tc.base.cacheRead, tc.base.output, tc.multiplier)
			got := prices{i, c, o}
			if got != tc.want {
				t.Fatalf("%+v × %v = %+v，期望 %+v", tc.base, tc.multiplier, got, tc.want)
			}
		})
	}
}

// ---------------------------------------------------------------------------
// 日历读取与持久化
// ---------------------------------------------------------------------------

func saveTestCalendar(t *testing.T, ctx context.Context, cfg models.PeakCalendar) {
	t.Helper()
	if err := SavePeakCalendar(ctx, cfg); err != nil {
		t.Fatalf("SavePeakCalendar(%+v): %v", cfg, err)
	}
}

func TestGetPeakCalendarDefaultsWhenAbsent(t *testing.T) {
	setupPeakDB(t)

	cfg := GetPeakCalendar(context.Background())
	if cfg.Timezone != "Asia/Shanghai" {
		t.Fatalf("默认时区不符：%q", cfg.Timezone)
	}
	if len(cfg.Weekdays) == 0 {
		t.Fatal("默认应给出工作日定义（周一至周五）")
	}
	if cfg.DateOverrides == nil {
		t.Fatal("DateOverrides 应为非 nil，避免调用方需做空值判断")
	}
}

func TestGetPeakCalendarInvalidConfigFallsBack(t *testing.T) {
	for _, tc := range []struct {
		name  string
		value string
	}{
		{"配置损坏", "{not json"},
		{"仅有空白", "   "},
	} {
		t.Run(tc.name, func(t *testing.T) {
			setupPeakDB(t)
			if err := models.DB.Create(&models.Config{Key: models.KeyPeakCalendar, Value: tc.value}).Error; err != nil {
				t.Fatalf("seed: %v", err)
			}
			InvalidatePeakCalendar()
			if cfg := GetPeakCalendar(context.Background()); cfg.Timezone != "Asia/Shanghai" {
				t.Fatalf("配置 %q 应回落到默认日历，实得 %+v", tc.value, cfg)
			}
		})
	}
}

func TestSavePeakCalendarCreatesThenUpdates(t *testing.T) {
	setupPeakDB(t)
	ctx := context.Background()

	cfg := models.DefaultPeakCalendar()
	cfg.Timezone = "UTC"
	cfg.Weekdays = []int{1, 2, 3, 4, 5, 6}

	saveTestCalendar(t, ctx, cfg)
	got := GetPeakCalendar(ctx)
	if got.Timezone != "UTC" || len(got.Weekdays) != 6 {
		t.Fatalf("首次保存后读取不符：%+v", got)
	}

	cfg.Timezone = "Asia/Tokyo"
	saveTestCalendar(t, ctx, cfg)
	got = GetPeakCalendar(ctx)
	if got.Timezone != "Asia/Tokyo" {
		t.Fatalf("更新后读取不符：%+v", got)
	}

	var count int64
	if err := models.DB.Model(&models.Config{}).Where("key = ?", models.KeyPeakCalendar).Count(&count).Error; err != nil {
		t.Fatalf("count: %v", err)
	}
	if count != 1 {
		t.Fatalf("配置应只有一行，实得 %d", count)
	}
}

func TestSavePeakCalendarNormalizesNilOverrides(t *testing.T) {
	setupPeakDB(t)

	cfg := models.PeakCalendar{Timezone: "Asia/Shanghai"}
	saveTestCalendar(t, context.Background(), cfg)
	// 落库后应是 {} 而非 null，便于前端直接做 map 操作
	var row models.Config
	if err := models.DB.Where("key = ?", models.KeyPeakCalendar).First(&row).Error; err != nil {
		t.Fatalf("load: %v", err)
	}
	var decoded map[string]any
	if err := json.Unmarshal([]byte(row.Value), &decoded); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if ov, ok := decoded["dateOverrides"]; !ok || ov == nil {
		t.Fatalf("dateOverrides 应落库为 {}，实得 %v", decoded["dateOverrides"])
	}
}

func TestInvalidatePeakCalendarForcesReload(t *testing.T) {
	setupPeakDB(t)
	ctx := context.Background()

	if cfg := GetPeakCalendar(ctx); cfg.Timezone != "Asia/Shanghai" {
		t.Fatal("初始应为默认时区")
	}

	// 绕过 Save（不触发失效）直接改库，模拟外部改动
	cfg := models.DefaultPeakCalendar()
	cfg.Timezone = "UTC"
	raw, _ := json.Marshal(cfg)
	if err := models.DB.Create(&models.Config{Key: models.KeyPeakCalendar, Value: string(raw)}).Error; err != nil {
		t.Fatalf("seed: %v", err)
	}

	// 仍在 TTL 内，读到的还是旧值
	if GetPeakCalendar(ctx).Timezone != "Asia/Shanghai" {
		t.Fatal("TTL 内应命中缓存")
	}

	InvalidatePeakCalendar()
	if GetPeakCalendar(ctx).Timezone != "UTC" {
		t.Fatal("失效后应读到新值")
	}
}

func TestResolvePricingForDisabledIsZeroOverhead(t *testing.T) {
	setupPeakDB(t)

	// 没配峰谷（nil）与配了但没启用，都必须原样返回，且**不读库**：
	// 热路径上绝大多数关联都是这两种状态，多一次日历查询就是白花。
	i, c, o, period := ResolvePricingFor(context.Background(), time.Now(), nil, 1, 2, 3)
	if i != 1 || c != 2 || o != 3 || period != "" {
		t.Fatalf("nil 条款应原样返回，实得 %v,%v,%v,%q", i, c, o, period)
	}

	off := models.PeakTerms{Enabled: false, Periods: []models.PeakPeriod{
		{Name: "夜间", Start: "00:00", End: "24:00", Multiplier: 0.25},
	}}
	i, c, o, period = ResolvePricingFor(context.Background(), time.Now(), &off, 1, 2, 3)
	if i != 1 || c != 2 || o != 3 || period != "" {
		t.Fatalf("未启用的条款应原样返回，实得 %v,%v,%v,%q", i, c, o, period)
	}
}

func TestResolvePricingForEnabled(t *testing.T) {
	setupPeakDB(t)
	ctx := context.Background()

	saveTestCalendar(t, ctx, models.DefaultPeakCalendar())
	terms := enabledPeakTerms(models.PeakPeriod{Name: "夜间", Start: "00:00", End: "24:00", Multiplier: 0.25})

	at := sh(t, 2026, 9, 28, 12, 0)
	i, c, o, period := ResolvePricingFor(ctx, at, &terms, 4, 2, 8)
	if i != 1 || c != 0.5 || o != 2 {
		t.Fatalf("单价未按乘数折算：%v,%v,%v", i, c, o)
	}
	if period != "夜间" {
		t.Fatalf("时段名应为夜间，实得 %q", period)
	}
}

// 条款与日历的归属是这次改造的核心，单独钉一遍：
// 时段（哪几个小时算峰时）按上游走，工作日/时区全局共用。
func TestPeakTermsAndCalendarAreSeparate(t *testing.T) {
	setupPeakDB(t)
	ctx := context.Background()

	// 同一份日历，两份条款 → 结果必须不同：说明乘数取自条款
	saveTestCalendar(t, ctx, models.PeakCalendar{Timezone: "Asia/Shanghai"})
	at := sh(t, 2026, 9, 28, 12, 0)
	half := models.PeakTerms{Enabled: true, Periods: []models.PeakPeriod{
		{Name: "半价", Start: "00:00", End: "24:00", Multiplier: 0.5},
	}}
	double := models.PeakTerms{Enabled: true, Periods: []models.PeakPeriod{
		{Name: "双倍", Start: "00:00", End: "24:00", Multiplier: 2},
	}}
	if _, _, o, name := ResolvePricingFor(ctx, at, &half, 4, 2, 8); o != 4 || name != "半价" {
		t.Fatalf("半价条款应得 4，实得 %v（%s）", o, name)
	}
	if _, _, o, name := ResolvePricingFor(ctx, at, &double, 4, 2, 8); o != 16 || name != "双倍" {
		t.Fatalf("双倍条款应得 16，实得 %v（%s）", o, name)
	}

	// 同一份条款，两份日历 → 结果必须不同：说明工作日取自全局日历
	rest := models.PeakTerms{Enabled: true, Periods: []models.PeakPeriod{
		{Name: "仅休息日", Start: "00:00", End: "24:00", Multiplier: 0.5, Workday: new(false)},
	}}
	if _, _, _, name := ResolvePricingFor(ctx, at, &rest, 4, 2, 8); name != "" {
		t.Fatalf("2026-09-28 是周一，休息日条款不该命中，实得 %q", name)
	}
	saveTestCalendar(t, ctx, models.PeakCalendar{
		Timezone:      "Asia/Shanghai",
		DateOverrides: map[string]string{"2026-09-28": models.DateOverrideRest},
	})
	if _, _, _, name := ResolvePricingFor(ctx, at, &rest, 4, 2, 8); name != "仅休息日" {
		t.Fatalf("日历把该日改成休息日后应命中，实得 %q", name)
	}
}

// ---------------------------------------------------------------------------
// 时间轴预览
// ---------------------------------------------------------------------------

func TestPreviewScheduleSegments(t *testing.T) {
	t.Parallel()

	cal := models.PeakCalendar{Timezone: "Asia/Shanghai", Weekdays: []int{1, 2, 3, 4, 5}}
	split := enabledPeakTerms(
		models.PeakPeriod{Name: "夜间", Start: "00:00", End: "08:00", Multiplier: 0.25},
		models.PeakPeriod{Name: "白天", Start: "08:00", End: "24:00", Multiplier: 1},
	)
	allDay := enabledPeakTerms(models.PeakPeriod{Name: "全天", Start: "00:00", End: "24:00", Multiplier: 1})
	type segment struct {
		hours      int
		period     string
		multiplier float64
		workday    bool
	}
	for _, tc := range []struct {
		name  string
		terms models.PeakTerms
		start time.Time
		days  int
		want  []segment
	}{
		{
			name:  "周一相邻采样合并为夜间和白天",
			terms: split,
			start: sh(t, 2026, 9, 28, 0, 0),
			days:  1,
			want:  []segment{{8, "夜间", 0.25, true}, {16, "白天", 1, true}},
		},
		{
			name:  "同价周末合并且周一按工作日标记切段",
			terms: allDay,
			start: sh(t, 2026, 10, 3, 0, 0),
			days:  3,
			want:  []segment{{48, "全天", 1, false}, {24, "全天", 1, true}},
		},
		{
			name:  "周日到周一切段",
			terms: allDay,
			start: sh(t, 2026, 10, 4, 0, 0),
			days:  2,
			want:  []segment{{24, "全天", 1, false}, {24, "全天", 1, true}},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := PreviewSchedule(NewPeakResolver(tc.terms, cal), tc.start, tc.days)
			if len(got) != len(tc.want) {
				t.Fatalf("应有 %d 段，实得 %d：%+v", len(tc.want), len(got), got)
			}
			start := tc.start.UnixMilli()
			for i, seg := range tc.want {
				want := SchedulePoint{
					Start:      start,
					End:        start + (time.Duration(seg.hours) * time.Hour).Milliseconds(),
					Period:     seg.period,
					Multiplier: seg.multiplier,
					Workday:    seg.workday,
				}
				if got[i] != want {
					t.Fatalf("第 %d 段（%d 小时）应为 %+v，实得 %+v", i+1, seg.hours, want, got[i])
				}
				start = want.End
			}
		})
	}
}

func TestPreviewScheduleClampsDays(t *testing.T) {
	t.Parallel()

	r := NewPeakResolver(enabledPeakTerms(), models.PeakCalendar{})
	start := sh(t, 2026, 9, 28, 0, 0)

	// days < 1 应钳到 1 天而不是返回空或 panic
	points := PreviewSchedule(r, start, 0)
	if len(points) == 0 {
		t.Fatal("days=0 应钳到 1 天")
	}
	total := points[len(points)-1].End - points[0].Start
	if total != (24 * time.Hour).Milliseconds() {
		t.Fatalf("应覆盖 24 小时，实得 %d ms", total)
	}
}

func TestPreviewScheduleDisabledIsSingleSegment(t *testing.T) {
	t.Parallel()

	r := NewPeakResolver(models.PeakTerms{}, models.PeakCalendar{})
	points := PreviewSchedule(r, sh(t, 2026, 9, 28, 0, 0), 1)

	// 未启用时全程基础价，但工作日标记仍会切换，因此至少 1 段
	if len(points) == 0 {
		t.Fatal("不应返回空")
	}
	for _, p := range points {
		if p.Multiplier != 1 {
			t.Fatalf("未启用时乘数应恒为 1：%+v", p)
		}
		if p.Period != "" {
			t.Fatalf("未启用时时段名应为空：%+v", p)
		}
	}
}

// ---------------------------------------------------------------------------
// 节假日转换与同步
// ---------------------------------------------------------------------------

func TestToDateOverrides(t *testing.T) {
	t.Parallel()

	days := []models.HolidayDay{
		{Date: "2026-10-01", Name: "国庆节", IsOffDay: true},
		{Date: "2026-10-10", Name: "国庆节后上班", IsOffDay: false},
		{Date: "", Name: "无日期应被跳过", IsOffDay: true},
	}
	got := models.ToDateOverrides(days)

	if len(got) != 2 {
		t.Fatalf("应产出 2 条（跳过空日期），实得 %d：%v", len(got), got)
	}
	if got["2026-10-01"] != models.DateOverrideRest {
		t.Fatalf("放假应映射为 rest，实得 %q", got["2026-10-01"])
	}
	if got["2026-10-10"] != models.DateOverrideWork {
		t.Fatalf("调休应映射为 work，实得 %q", got["2026-10-10"])
	}
}

func TestSyncHolidaysMergesAndReplacesByYear(t *testing.T) {
	setupPeakDB(t)
	ctx := context.Background()

	// 预置：2025 年的旧数据 + 同一个 2026 年的一条陈旧数据 + 手动覆盖
	cfg := models.DefaultPeakCalendar()
	cfg.DateOverrides = map[string]string{
		"2025-01-01":  models.DateOverrideRest,
		"2026-10-01":  models.DateOverrideRest, // 陈旧，应被 2026 同步结果替换
		"2026-12-31":  models.DateOverrideWork, // 手动覆盖，同属 2026，会被年度替换清掉
		"2023-05-01:": models.DateOverrideWork, // 非法键也不应让同步失败
	}
	saveTestCalendar(t, ctx, cfg)

	fake := func(_ context.Context, year int) ([]models.HolidayDay, string, error) {
		if year != 2026 {
			return nil, "", errors.New("unexpected year")
		}
		return []models.HolidayDay{
			{Date: "2026-10-01", Name: "国庆节", IsOffDay: true},
			{Date: "2026-10-10", Name: "调休上班", IsOffDay: false},
		}, "fake://source", nil
	}

	got, count, err := SyncHolidays(ctx, 2026, fake)
	if err != nil {
		t.Fatalf("sync: %v", err)
	}
	if count != 2 {
		t.Fatalf("同步条数应为 2，实得 %d", count)
	}

	if got.DateOverrides["2025-01-01"] != models.DateOverrideRest {
		t.Fatal("其他年份的覆盖应保留")
	}
	if _, exists := got.DateOverrides["2026-12-31"]; exists {
		t.Fatal("同年的旧条目应被年度替换清除（保证重复同步幂等）")
	}
	if got.DateOverrides["2026-10-01"] != models.DateOverrideRest {
		t.Fatalf("同步结果未写入：%v", got.DateOverrides)
	}
	if got.DateOverrides["2026-10-10"] != models.DateOverrideWork {
		t.Fatalf("调休未写入：%v", got.DateOverrides)
	}
	if got.HolidaySource != "fake://source" {
		t.Fatalf("来源未记录：%q", got.HolidaySource)
	}
	if got.HolidaySyncedAt == 0 {
		t.Fatal("同步时间未记录")
	}

	// 落库且缓存已失效，重新读取应拿到新值
	if GetPeakCalendar(ctx).DateOverrides["2026-10-10"] != models.DateOverrideWork {
		t.Fatal("同步结果未持久化")
	}
}

func TestSyncHolidaysIsIdempotent(t *testing.T) {
	setupPeakDB(t)
	ctx := context.Background()

	fake := func(_ context.Context, _ int) ([]models.HolidayDay, string, error) {
		return []models.HolidayDay{
			{Date: "2026-10-01", Name: "国庆节", IsOffDay: true},
		}, "fake", nil
	}

	first, _, err := SyncHolidays(ctx, 2026, fake)
	if err != nil {
		t.Fatalf("first sync: %v", err)
	}
	second, _, err := SyncHolidays(ctx, 2026, fake)
	if err != nil {
		t.Fatalf("second sync: %v", err)
	}

	if len(first.DateOverrides) != len(second.DateOverrides) {
		t.Fatalf("重复同步应幂等：%d vs %d", len(first.DateOverrides), len(second.DateOverrides))
	}
}

func TestSyncHolidaysFetcherError(t *testing.T) {
	setupPeakDB(t)

	fake := func(_ context.Context, _ int) ([]models.HolidayDay, string, error) {
		return nil, "", errors.New("network down")
	}
	if _, _, err := SyncHolidays(context.Background(), 2026, fake); err == nil {
		t.Fatal("数据源失败时应返回错误")
	}
}

func TestSyncHolidaysEmptyResultIsError(t *testing.T) {
	setupPeakDB(t)

	// 数据源返回了 200 但内容为空：不能当成"同步成功 0 条"，
	// 否则会静默清空该年份的既有覆盖
	fake := func(_ context.Context, _ int) ([]models.HolidayDay, string, error) {
		return nil, "fake", nil
	}
	if _, _, err := SyncHolidays(context.Background(), 2026, fake); err == nil {
		t.Fatal("空结果应报错")
	}
}

func TestSyncHolidaysNilFetcherUsesDefault(t *testing.T) {
	setupPeakDB(t)

	withHolidaySources(t, "http://127.0.0.1:1/%d.json")
	// 传 nil 应使用 DefaultHolidayFetcher。内置数据覆盖 2024-2026，
	// 因此这个年份即使完全离线也应成功。
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	cfg, count, err := SyncHolidays(ctx, 2026, nil)
	if err != nil {
		t.Fatalf("内置数据应保证 2026 可用：%v", err)
	}
	if count == 0 {
		t.Fatal("应同步出条目")
	}
	if cfg.DateOverrides["2026-10-10"] != models.DateOverrideWork {
		t.Fatalf("调休日未写入：%v", cfg.DateOverrides)
	}
}

// ---------------------------------------------------------------------------
// 内置节假日数据
// ---------------------------------------------------------------------------

func TestEmbeddedHolidayYears(t *testing.T) {
	t.Parallel()

	years := EmbeddedHolidayYears()
	if len(years) == 0 {
		t.Fatal("应内置至少一个年份的节假日数据")
	}
	want := map[int]bool{2024: true, 2025: true, 2026: true}
	for _, y := range years {
		delete(want, y)
	}
	if len(want) > 0 {
		t.Fatalf("缺少内置年份：%v（实有 %v）", want, years)
	}
	// 必须升序
	for i := 1; i < len(years); i++ {
		if years[i] <= years[i-1] {
			t.Fatalf("年份应升序：%v", years)
		}
	}
}

func TestLoadEmbeddedHolidays(t *testing.T) {
	t.Parallel()

	days, source, err := LoadEmbeddedHolidays(2026)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if len(days) == 0 {
		t.Fatal("应解析出条目")
	}
	if !strings.HasPrefix(source, "bundled:") {
		t.Fatalf("来源应标记为 bundled，实得 %q", source)
	}

	// 数据必须同时含放假与调休，否则"工作日"判定无法覆盖调休场景
	var hasOff, hasWork bool
	for _, d := range days {
		if d.Date == "" {
			t.Fatal("日期不应为空")
		}
		if d.IsOffDay {
			hasOff = true
		} else {
			hasWork = true
		}
	}
	if !hasOff || !hasWork {
		t.Fatalf("内置数据应同时含放假日与调休日：off=%v work=%v", hasOff, hasWork)
	}
}

func TestLoadEmbeddedHolidaysMissingYear(t *testing.T) {
	t.Parallel()

	if _, _, err := LoadEmbeddedHolidays(1999); err == nil {
		t.Fatal("未内置的年份应报错")
	}
}

// 内置数据是调休判定的最后一道保障，因此校验其完整性与内部一致性。
func TestEmbeddedHolidaysAreWellFormed(t *testing.T) {
	t.Parallel()

	for _, year := range EmbeddedHolidayYears() {
		days, _, err := LoadEmbeddedHolidays(year)
		if err != nil {
			t.Fatalf("%d: %v", year, err)
		}
		seen := map[string]bool{}
		for _, d := range days {
			parsed, err := time.Parse("2006-01-02", d.Date)
			if err != nil {
				t.Fatalf("%d: 非法日期 %q", year, d.Date)
			}
			if parsed.Year() != year {
				t.Fatalf("%d: 日期 %q 不在该年份内", year, d.Date)
			}
			if seen[d.Date] {
				t.Fatalf("%d: 日期 %q 重复", year, d.Date)
			}
			seen[d.Date] = true
		}
		// 内置数据条数应在合理区间：过少说明取数不完整
		if len(days) < 20 {
			t.Fatalf("%d: 仅 %d 条，疑似数据不完整", year, len(days))
		}
	}
}

func withHolidaySources(t *testing.T, urls ...string) {
	t.Helper()
	prev := HolidaySourceURLs
	HolidaySourceURLs = urls
	t.Cleanup(func() { HolidaySourceURLs = prev })
}

func serveHolidayResponse(t *testing.T, body string) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	withHolidaySources(t, srv.URL+"/%d.json")
}

func TestDefaultHolidayFetcherFallsBackToEmbedded(t *testing.T) {
	// 把远端地址指向必然失败的本地端口，验证回落到内置数据
	withHolidaySources(t, "http://127.0.0.1:1/%d.json")

	days, source, err := DefaultHolidayFetcher(context.Background(), 2026)
	if err != nil {
		t.Fatalf("远端不可用时应回落到内置数据：%v", err)
	}
	if len(days) == 0 {
		t.Fatal("应拿到内置条目")
	}
	if !strings.HasPrefix(source, "bundled:") {
		t.Fatalf("回落后来源应标记为 bundled，实得 %q", source)
	}
}

func TestDefaultHolidayFetcherBothFail(t *testing.T) {
	// 远端不可用 + 年份未内置 → 必须报错，让调用方保留既有配置
	withHolidaySources(t, "http://127.0.0.1:1/%d.json")

	if _, _, err := DefaultHolidayFetcher(context.Background(), 1999); err == nil {
		t.Fatal("两者都不可用时应报错")
	}
}

func TestDefaultHolidayFetcherPrefersRemote(t *testing.T) {
	// 远端可用时应优先采用远端（当年的安排可能被调整）
	serveHolidayResponse(t, `{"year":2026,"days":[{"date":"2026-12-25","name":"远端专用","isOffDay":true}]}`)

	days, source, err := DefaultHolidayFetcher(context.Background(), 2026)
	if err != nil {
		t.Fatalf("fetch: %v", err)
	}
	if !strings.HasPrefix(source, "remote:") {
		t.Fatalf("应优先采用远端，实得来源 %q", source)
	}
	if len(days) != 1 || days[0].Date != "2026-12-25" {
		t.Fatalf("应采用远端数据，实得 %+v", days)
	}
}

// ---------------------------------------------------------------------------
// 远端数据源
// ---------------------------------------------------------------------------

const holidayTestPayload = `{"year":2026,"days":[
		{"date":"2026-01-01","name":"元旦","isOffDay":true},
		{"date":"2026-01-04","name":"调休上班","isOffDay":false}
	]}`

func TestFetchHolidaysFromRemote(t *testing.T) {
	var got holidayResponse
	if err := json.Unmarshal([]byte(holidayTestPayload), &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if got.Year != 2026 || len(got.Days) != 2 {
		t.Fatalf("解析结果不符：%+v", got)
	}
	overrides := models.ToDateOverrides(got.Days)
	if overrides["2026-01-01"] != models.DateOverrideRest || overrides["2026-01-04"] != models.DateOverrideWork {
		t.Fatalf("转换结果不符：%v", overrides)
	}
}

func TestFetchHolidaysFromRemoteEndToEnd(t *testing.T) {
	// 把数据源指向本地服务器，真正走一遍 FetchHolidaysFromRemote 的
	// 请求、状态码、体积限制与解析路径。
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/2026.json") {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(holidayTestPayload))
	}))
	defer srv.Close()

	withHolidaySources(t, srv.URL+"/%d.json")

	days, source, err := FetchHolidaysFromRemote(context.Background(), 2026)
	if err != nil {
		t.Fatalf("fetch: %v", err)
	}
	if len(days) != 2 {
		t.Fatalf("应解析出 2 条，实得 %d", len(days))
	}
	if days[0].Date != "2026-01-01" || !days[0].IsOffDay {
		t.Fatalf("首条不符：%+v", days[0])
	}
	if source == "" {
		t.Fatal("应回传数据来源")
	}

	// 年份不在服务端已知范围时应报错而不是返回空
	if _, _, err := FetchHolidaysFromRemote(context.Background(), 1999); err == nil {
		t.Fatal("非 200 响应应报错")
	}
}

func TestFetchHolidaysFromRemoteRejectsInvalidBody(t *testing.T) {
	for _, tc := range []struct {
		name string
		body string
	}{
		{"非 JSON 响应", `<html>not json</html>`},
		// 200 但无条目：必须报错，否则会静默清空该年份的既有覆盖
		{"空 days", `{"year":2026,"days":[]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			serveHolidayResponse(t, tc.body)
			if _, _, err := FetchHolidaysFromRemote(context.Background(), 2026); err == nil {
				t.Fatalf("响应 %q 应报错", tc.body)
			}
		})
	}
}

func TestFetchHolidaysFromRemoteContextCancelled(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(200 * time.Millisecond)
		_, _ = w.Write([]byte(`{"year":2026,"days":[{"date":"2026-01-01","isOffDay":true}]}`))
	}))
	defer srv.Close()

	withHolidaySources(t, srv.URL+"/%d.json")

	ctx, cancel := context.WithCancel(context.Background())
	cancel() // 立即取消

	if _, _, err := FetchHolidaysFromRemote(ctx, 2026); err == nil {
		t.Fatal("已取消的 context 应报错")
	}
}

// TestDefaultPeakTermsMatchesDeepSeek 钉住默认模板与 DeepSeek 现行峰谷方案的
// 对齐（2026-08-16 起：峰时=工作日 09:00–12:00 与 14:00–18:00 东八区 ×2，
// 其余全部 ×1 谷价——基础价是自动填充写进的官方标价即谷价，方向不是
// 谷价 ×0.5）。模板是示例，但示例错了照抄的人全错，靠这条用例防回退。
func TestDefaultPeakTermsMatchesDeepSeek(t *testing.T) {
	terms := models.DefaultPeakTerms()
	if terms.Enabled {
		t.Fatal("模板必须保持默认关闭")
	}
	// 判定器对关闭的条款直接短路（回落 ×1），测时段语义要先打开副本
	terms.Enabled = true
	r := NewPeakResolver(terms, models.DefaultPeakCalendar())

	cases := []struct {
		name   string
		at     time.Time
		multi  float64
		period string
	}{
		{"工作日上午峰时", sh(t, 2026, 10, 21, 10, 0), 2, "峰时·上午"}, // 周三
		{"工作日下午峰时", sh(t, 2026, 10, 21, 15, 0), 2, "峰时·下午"}, // 周三
		{"工作日午间空档落谷时", sh(t, 2026, 10, 21, 13, 0), 1, "谷时"}, // 12:00–14:00 不在两个峰时窗内
		{"工作日傍晚落谷时", sh(t, 2026, 10, 21, 18, 30), 1, "谷时"},
		{"工作日凌晨落谷时", sh(t, 2026, 10, 21, 3, 0), 1, "谷时"},
		{"周末白天落谷时", sh(t, 2026, 10, 24, 10, 0), 1, "谷时"}, // 周六
		{"周末深夜落谷时", sh(t, 2026, 10, 25, 2, 0), 1, "谷时"},  // 周日
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			multi, period := r.ResolveMultiplier(tc.at)
			if multi != tc.multi || period != tc.period {
				t.Fatalf("%s: ResolveMultiplier = (%v, %q)，期望 (%v, %q)",
					tc.name, multi, period, tc.multi, tc.period)
			}
		})
	}

	t.Run("法定节假日全天落谷时（日期覆盖）", func(t *testing.T) {
		// 节假日同步写进 DateOverrides，峰时段因 Workday=true 自动让位
		cal := models.DefaultPeakCalendar()
		cal.DateOverrides["2026-10-21"] = models.DateOverrideRest
		r := NewPeakResolver(terms, cal)
		multi, period := r.ResolveMultiplier(sh(t, 2026, 10, 21, 10, 0))
		if multi != 1 || period != "谷时" {
			t.Fatalf("节假日峰时应落谷价（×1），实得 (%v, %q)", multi, period)
		}
	})
}

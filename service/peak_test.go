package service

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/atopos31/llmio/models"
)

func setupPeakDB(t *testing.T) {
	t.Helper()
	useStatsDB(t, "peak.db", &models.Config{})
	InvalidatePeakCalendar()
	t.Cleanup(InvalidatePeakCalendar)
}

func sh(t *testing.T, y int, m time.Month, d, hh, mm int) time.Time {
	t.Helper()
	loc, err := time.LoadLocation("Asia/Shanghai")
	requireNoError(t, err)
	return time.Date(y, m, d, hh, mm, 0, 0, loc)
}

func enabledPeakTerms(periods ...models.PeakPeriod) models.PeakTerms {
	return models.PeakTerms{Enabled: true, Periods: periods}
}

func nightDiscount() models.PeakPeriod {
	return models.PeakPeriod{Name: "夜间", Start: "00:30", End: "08:30", Multiplier: 0.25}
}

func TestParseClock(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]int{
		"00:00":     0,
		"08:30":     510,
		"09:05":     545,
		"9:5":       545,
		"23:59":     1439,
		"24:00":     1440,
		"  08:30  ": 510,
		" 08 : 30 ": 510,
	} {
		got, err := ParseClock(in)
		requireNoError(t, err)
		requireStat(t, in, got, want)
	}
	for _, in := range []string{"25:00", "08:60", "-1:00", "24:01", "08", ":30", "ab:cd", "08:xx", "08:30:00", ""} {
		if _, err := ParseClock(in); err == nil {
			t.Errorf("应拒绝 %q", in)
		}
	}
}

func TestInClockWindow(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		start, end      int
		inside, outside []int
	}{
		{540, 660, []int{540, 600}, []int{539, 660, 661}},
		{0, 0, []int{0, 720}, nil},
		{22 * 60, 6 * 60, []int{22 * 60, 23 * 60, 5 * 60}, []int{6 * 60, 12 * 60}},
		{30, 510, []int{3 * 60}, []int{12 * 60, 10}},
	} {
		for want, minutes := range map[bool][]int{true: tc.inside, false: tc.outside} {
			for _, minute := range minutes {
				if InClockWindow(minute, tc.start, tc.end) != want {
					t.Errorf("[%d,%d) 分钟 %d 应命中=%t", tc.start, tc.end, minute, want)
				}
			}
		}
	}
}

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

func TestResolvePeriod(t *testing.T) {
	t.Parallel()
	weekdays := models.PeakCalendar{Weekdays: []int{1, 2, 3, 4, 5}}
	plain := models.PeakCalendar{}
	overnight := NewPeakResolver(enabledPeakTerms(
		models.PeakPeriod{Name: "跨夜", Start: "22:00", End: "06:00", Multiplier: 0.5},
		models.PeakPeriod{Name: "全天", Start: "00:00", End: "00:00", Multiplier: 2},
	), models.PeakCalendar{Timezone: "Asia/Shanghai"})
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
		{"跨夜重叠开始", overnight, sh(t, 2026, 9, 28, 22, 0).UTC(), "跨夜", 0.5},
		{"次日同样优先", overnight, sh(t, 2026, 9, 29, 5, 59).UTC(), "跨夜", 0.5},
		{"终点回落全天", overnight, sh(t, 2026, 9, 29, 6, 0).UTC(), "全天", 2},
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
			requireStat(t, "时段缺失", p == nil, tc.period == "")
			if p != nil {
				requireStat(t, "时段", p.Name, tc.period)
				requireStat(t, "乘数", p.Multiplier, tc.multiplier)
			}
			checkPeakPrice(t, tc.r, tc.at, tc.multiplier, tc.period)
		})
	}
}

func checkPeakPrice(t *testing.T, r PeakResolver, at time.Time, multiplier float64, period string) {
	t.Helper()
	m, name := r.ResolveMultiplier(at)
	requireStat(t, "乘数", m, multiplier)
	requireStat(t, "时段", name, period)
	m, name, _ = r.resolveSchedulePoint(at)
	requireStat(t, "预览乘数", m, multiplier)
	requireStat(t, "预览时段", name, period)
}

func TestResolveMultiplier(t *testing.T) {
	t.Parallel()
	night := enabledPeakTerms(nightDiscount())
	off := night
	off.Enabled = false
	allDay := enabledPeakTerms(models.PeakPeriod{Name: "全天", Start: "00:00", End: "24:00", Multiplier: 2})
	early := sh(t, 2026, 9, 28, 2, 0)
	noon := sh(t, 2026, 9, 28, 12, 0)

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

		{"未知时区不阻断判定", allDay, "Not/AZone", noon, 2, "全天"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := NewPeakResolver(tc.terms, models.PeakCalendar{Timezone: tc.zone})
			checkPeakPrice(t, r, tc.at, tc.multi, tc.period)
		})
	}
}

func TestTzLocationCache(t *testing.T) {
	t.Parallel()
	first := tzLocation("Asia/Shanghai")
	if first == nil {
		t.Fatalf("Asia/Shanghai 应能加载")
	}
	requireStat(t, "同名时区缓存", tzLocation("Asia/Shanghai") == first, true)
	requireStat(t, "空时区", tzLocation(""), nil)
	requireStat(t, "无效时区", tzLocation("Not/AZone"), nil)
	requireStat(t, "UTC", tzLocation("UTC") == time.UTC, true)
}

func TestResolverReturnsBothHalves(t *testing.T) {
	t.Parallel()
	terms := models.PeakTerms{Enabled: true, Periods: []models.PeakPeriod{
		{Name: "夜间", Start: "00:00", End: "08:00", Multiplier: 0.25},
	}}
	cal := models.PeakCalendar{Timezone: "UTC", Weekdays: []int{6}}
	r := NewPeakResolver(terms, cal)

	requireStat(t, "条款", r.Terms(), terms)
	requireStat(t, "日历", r.Calendar(), cal)
}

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

func TestGetPeakCalendarDefaultsWhenAbsent(t *testing.T) {
	for _, tc := range []struct {
		name, value, zone string
	}{
		{"未配置", "", "Asia/Shanghai"},
		{"配置损坏", "{not json", "Asia/Shanghai"},
		{"仅有空白", "   ", "Asia/Shanghai"},
		{"旧配置缺少覆盖表", `{"timezone":"UTC"}`, "UTC"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			setupPeakDB(t)
			if tc.value != "" {
				requireNoError(t, models.DB.Create(&models.Config{Key: models.KeyPeakCalendar, Value: tc.value}).Error)
				InvalidatePeakCalendar()
			}
			cfg := GetPeakCalendar(t.Context())
			requireStat(t, "时区", cfg.Timezone, tc.zone)
			requireStat(t, "覆盖表缺失", cfg.DateOverrides == nil, false)
			if tc.zone == "Asia/Shanghai" {
				requireStat(t, "默认工作日", cfg.Weekdays, []int{1, 2, 3, 4, 5})
			}
		})
	}
}

func TestSavePeakCalendarCreatesThenUpdates(t *testing.T) {
	setupPeakDB(t)
	ctx := t.Context()

	cfg := models.DefaultPeakCalendar()
	cfg.Weekdays = []int{1, 2, 3, 4, 5, 6}
	for _, zone := range []string{"UTC", "Asia/Tokyo"} {
		cfg.Timezone = zone
		requireNoError(t, SavePeakCalendar(ctx, cfg))
		requireStat(t, zone, GetPeakCalendar(ctx), cfg)
	}
	var count int64
	requireNoError(t, models.DB.Model(&models.Config{}).Where("key = ?", models.KeyPeakCalendar).Count(&count).Error)
	requireStat(t, "配置行数", count, 1)
}

func TestSavePeakCalendarNormalizesNilOverrides(t *testing.T) {
	setupPeakDB(t)
	cfg := models.PeakCalendar{Timezone: "Asia/Shanghai"}
	requireNoError(t, SavePeakCalendar(t.Context(), cfg))
	var row models.Config
	requireNoError(t, models.DB.Where("key = ?", models.KeyPeakCalendar).First(&row).Error)
	var decoded map[string]json.RawMessage
	requireNoError(t, json.Unmarshal([]byte(row.Value), &decoded))
	requireStat(t, "dateOverrides", string(decoded["dateOverrides"]), "{}")
}

func TestInvalidatePeakCalendarForcesReload(t *testing.T) {
	setupPeakDB(t)
	ctx := t.Context()

	requireStat(t, "初始时区", GetPeakCalendar(ctx).Timezone, "Asia/Shanghai")
	cfg := models.DefaultPeakCalendar()
	cfg.Timezone = "UTC"
	raw, err := json.Marshal(cfg)
	requireNoError(t, err)
	requireNoError(t, models.DB.Create(&models.Config{Key: models.KeyPeakCalendar, Value: string(raw)}).Error)
	requireStat(t, "TTL 内", GetPeakCalendar(ctx).Timezone, "Asia/Shanghai")
	InvalidatePeakCalendar()
	requireStat(t, "失效后", GetPeakCalendar(ctx).Timezone, "UTC")
}

func allDayTerms(name string, price float64) models.PeakTerms {
	return enabledPeakTerms(models.PeakPeriod{Name: name, Start: "00:00", End: "24:00", Multiplier: price})
}

func TestResolvePricingForDisabledIsZeroOverhead(t *testing.T) {
	setupPeakDB(t)
	off := allDayTerms("夜间", 0.25)
	off.Enabled = false
	for _, terms := range []*models.PeakTerms{nil, &off} {
		i, c, o, period := ResolvePricingFor(t.Context(), time.Now(), terms, 1, 2, 3)
		requireStat(t, "未启用价格", [3]float64{i, c, o}, [3]float64{1, 2, 3})
		requireStat(t, "未启用时段", period, "")
	}
}

func TestResolvePricingForEnabled(t *testing.T) {
	setupPeakDB(t)
	requireNoError(t, SavePeakCalendar(t.Context(), models.DefaultPeakCalendar()))
	terms := allDayTerms("夜间", 0.25)
	checkResolvedPrices(t, terms, "夜间", [3]float64{1, 0.5, 2})
}

func checkResolvedPrices(t *testing.T, terms models.PeakTerms, name string, want [3]float64) {
	t.Helper()
	at := sh(t, 2026, 9, 28, 12, 0)
	i, c, o, period := ResolvePricingFor(t.Context(), at, &terms, 4, 2, 8)
	requireStat(t, "价格", [3]float64{i, c, o}, want)
	requireStat(t, "时段", period, name)
}

func TestPeakTermsAndCalendarAreSeparate(t *testing.T) {
	setupPeakDB(t)
	cal := models.PeakCalendar{Timezone: "Asia/Shanghai"}
	requireNoError(t, SavePeakCalendar(t.Context(), cal))
	checkResolvedPrices(t, allDayTerms("半价", 0.5), "半价", [3]float64{2, 1, 4})
	checkResolvedPrices(t, allDayTerms("双倍", 2), "双倍", [3]float64{8, 4, 16})
	rest := allDayTerms("仅休息日", 0.5)
	rest.Periods[0].Workday = new(false)
	checkResolvedPrices(t, rest, "", [3]float64{4, 2, 8})
	cal.DateOverrides = map[string]string{"2026-09-28": models.DateOverrideRest}
	requireNoError(t, SavePeakCalendar(t.Context(), cal))
	checkResolvedPrices(t, rest, "仅休息日", [3]float64{2, 1, 4})
}

func TestPreviewScheduleSegments(t *testing.T) {
	t.Parallel()
	cal := models.PeakCalendar{Timezone: "Asia/Shanghai", Weekdays: []int{1, 2, 3, 4, 5}}
	split := enabledPeakTerms(
		models.PeakPeriod{Name: "夜间", Start: "00:00", End: "08:00", Multiplier: 0.25},
		models.PeakPeriod{Name: "白天", Start: "08:00", End: "24:00", Multiplier: 1},
	)
	allDay := allDayTerms("全天", 1)
	monday := sh(t, 2026, 9, 28, 0, 0)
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
		{"昼夜", split, monday, 1, []segment{{8, "夜间", 0.25, true}, {16, "白天", 1, true}}},
		{"周末合并", allDay, sh(t, 2026, 10, 3, 0, 0), 3, []segment{{48, "全天", 1, false}, {24, "全天", 1, true}}},
		{"周日到周一", allDay, sh(t, 2026, 10, 4, 0, 0), 2, []segment{{24, "全天", 1, false}, {24, "全天", 1, true}}},
		{"零天按一天", enabledPeakTerms(), monday, 0, []segment{{24, "", 1, true}}},
		{"禁用按基础价", models.PeakTerms{}, monday, 1, []segment{{24, "", 1, true}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := PreviewSchedule(NewPeakResolver(tc.terms, cal), tc.start, tc.days)
			requireStat(t, "分段数", len(got), len(tc.want))
			start := tc.start.UnixMilli()
			for i, seg := range tc.want {
				end := start + (time.Duration(seg.hours) * time.Hour).Milliseconds()
				requireStat(t, seg.period, got[i], SchedulePoint{start, end, seg.period, seg.multiplier, seg.workday})
				start = end
			}
		})
	}
}

func TestPreviewScheduleDST(t *testing.T) {
	t.Parallel()
	loc, err := time.LoadLocation("America/New_York")
	requireNoError(t, err)
	r := NewPeakResolver(allDayTerms("全天", 1), models.PeakCalendar{Timezone: loc.String()})
	for _, tc := range []struct {
		month      time.Month
		day, hours int
	}{
		{time.March, 8, 23},
		{time.November, 1, 25},
	} {
		start := time.Date(2026, tc.month, tc.day, 0, 0, 0, 0, loc)
		end := start.Add(time.Duration(tc.hours) * time.Hour)
		requireStat(t, tc.month.String(), PreviewSchedule(r, start, 1), []SchedulePoint{
			{Start: start.UnixMilli(), End: end.UnixMilli(), Period: "全天", Multiplier: 1},
		})
	}
}

func TestToDateOverrides(t *testing.T) {
	t.Parallel()
	days := []models.HolidayDay{
		{Date: "2026-10-01", Name: "国庆节", IsOffDay: true},
		{Date: "2026-10-10", Name: "国庆节后上班", IsOffDay: false},
		{Date: "", Name: "无日期应被跳过", IsOffDay: true},
	}
	requireStat(t, "日期覆盖", models.ToDateOverrides(days), map[string]string{
		"2026-10-01": models.DateOverrideRest,
		"2026-10-10": models.DateOverrideWork,
	})
}

func holidayFixture(_ context.Context, year int) ([]models.HolidayDay, string, error) {
	if year != 2026 {
		return nil, "", errors.New("unexpected year")
	}
	return []models.HolidayDay{
		{Date: "2026-10-01", Name: "国庆节", IsOffDay: true},
		{Date: "2026-10-10", Name: "调休上班"},
	}, "fake://source", nil
}

func TestSyncHolidaysMergesAndReplacesByYear(t *testing.T) {
	setupPeakDB(t)
	ctx := t.Context()

	cfg := models.DefaultPeakCalendar()
	cfg.DateOverrides = map[string]string{
		"2025-01-01":  models.DateOverrideRest,
		"2026-10-01":  models.DateOverrideRest, // 陈旧，应被 2026 同步结果替换
		"2026-12-31":  models.DateOverrideWork, // 手动覆盖，同属 2026，会被年度替换清掉
		"2023-05-01:": models.DateOverrideWork, // 非法键也不应让同步失败
	}
	requireNoError(t, SavePeakCalendar(ctx, cfg))
	for range 2 {
		got, count, err := SyncHolidays(ctx, 2026, holidayFixture)
		requireNoError(t, err)
		requireStat(t, "同步条数", count, 2)
		requireStat(t, "按年替换", got.DateOverrides, map[string]string{
			"2025-01-01":  models.DateOverrideRest,
			"2026-10-01":  models.DateOverrideRest,
			"2026-10-10":  models.DateOverrideWork,
			"2023-05-01:": models.DateOverrideWork,
		})
		requireStat(t, "同步来源", got.HolidaySource, "fake://source")
		requireStat(t, "同步时间缺失", got.HolidaySyncedAt == 0, false)
		requireStat(t, "持久化", GetPeakCalendar(ctx), got)
	}
}

func TestSyncHolidaysIsIdempotent(t *testing.T) {
	setupPeakDB(t)
	fake := func(context.Context, int) ([]models.HolidayDay, string, error) {
		return []models.HolidayDay{{Date: "2026-10-01", Name: "国庆节", IsOffDay: true}}, "fake", nil
	}
	first, _, err := SyncHolidays(t.Context(), 2026, fake)
	requireNoError(t, err)
	second, _, err := SyncHolidays(t.Context(), 2026, fake)
	requireNoError(t, err)
	requireStat(t, "重复同步", second.DateOverrides, first.DateOverrides)
}

func TestSyncHolidaysFetcherError(t *testing.T) {
	for _, failure := range []error{errors.New("network down"), nil} {
		fake := func(context.Context, int) ([]models.HolidayDay, string, error) {
			return nil, "fake", failure
		}
		setupPeakDB(t)
		if _, _, err := SyncHolidays(t.Context(), 2026, fake); err == nil {
			t.Errorf("空结果或数据源失败应报错：%v", failure)
		}
	}
}

func TestSyncHolidaysNilFetcherUsesDefault(t *testing.T) {
	setupPeakDB(t)
	withHolidaySources(t, "http://127.0.0.1:1/%d.json")

	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()

	cfg, count, err := SyncHolidays(ctx, 2026, nil)
	requireNoError(t, err)
	if count == 0 {
		t.Fatal("应同步出条目")
	}
	if cfg.DateOverrides["2026-10-10"] != models.DateOverrideWork {
		t.Fatalf("调休日未写入：%v", cfg.DateOverrides)
	}
}

func TestEmbeddedHolidayYears(t *testing.T) {
	t.Parallel()
	years := EmbeddedHolidayYears()
	for _, year := range []int{2024, 2025, 2026} {
		requireStat(t, "内置年份", slices.Contains(years, year), true)
	}
	for i, year := range years {
		if i > 0 && year <= years[i-1] {
			t.Fatalf("年份应严格升序：%v", years)
		}
		days, source, err := LoadEmbeddedHolidays(year)
		requireNoError(t, err)
		requireStat(t, "内置来源", strings.HasPrefix(source, "bundled:"), true)
		if len(days) < 20 {
			t.Fatalf("%d: 仅 %d 条，疑似数据不完整", year, len(days))
		}
		seen := map[string]bool{}
		kinds := map[bool]bool{}
		for _, d := range days {
			parsed, err := time.Parse(time.DateOnly, d.Date)
			requireNoError(t, err)
			requireStat(t, d.Date, parsed.Year(), year)
			requireStat(t, d.Date, seen[d.Date], false)
			seen[d.Date] = true
			kinds[d.IsOffDay] = true
		}
		if year == 2026 {
			requireStat(t, "放假和调休", len(kinds), 2)
		}
	}
	if _, _, err := LoadEmbeddedHolidays(1999); err == nil {
		t.Fatal("未内置的年份应报错")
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

func TestDefaultHolidayFetcher(t *testing.T) {
	withHolidaySources(t, "http://127.0.0.1:1/%d.json")
	days, source, err := DefaultHolidayFetcher(t.Context(), 2026)
	requireNoError(t, err)
	requireStat(t, "内置回退", strings.HasPrefix(source, "bundled:"), true)
	requireStat(t, "无内置条目", len(days) == 0, false)
	if _, _, err := DefaultHolidayFetcher(t.Context(), 1999); err == nil {
		t.Fatal("两者都不可用时应报错")
	}

	serveHolidayResponse(t, `{"year":2026,"days":[{"date":"2026-12-25","name":"远端专用","isOffDay":true}]}`)
	days, source, err = DefaultHolidayFetcher(t.Context(), 2026)
	requireNoError(t, err)
	requireStat(t, "远端优先", strings.HasPrefix(source, "remote:"), true)
	requireStat(t, "远端数据", days, []models.HolidayDay{{Date: "2026-12-25", Name: "远端专用", IsOffDay: true}})
}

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

	days, source, err := FetchHolidaysFromRemote(t.Context(), 2026)
	requireNoError(t, err)
	if len(days) != 2 {
		t.Fatalf("应解析出 2 条，实得 %d", len(days))
	}
	if days[0].Date != "2026-01-01" || !days[0].IsOffDay {
		t.Fatalf("首条不符：%+v", days[0])
	}
	if source == "" {
		t.Fatal("应回传数据来源")
	}

	if _, _, err := FetchHolidaysFromRemote(t.Context(), 1999); err == nil {
		t.Fatal("非 200 响应应报错")
	}
}

func TestFetchHolidaysFromRemoteRejectsInvalidBody(t *testing.T) {
	for _, tc := range []struct {
		name string
		body string
	}{
		{"非 JSON 响应", `<html>not json</html>`},

		{"空 days", `{"year":2026,"days":[]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			serveHolidayResponse(t, tc.body)
			if _, _, err := FetchHolidaysFromRemote(t.Context(), 2026); err == nil {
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

	ctx, cancel := context.WithCancel(t.Context())
	cancel() // 立即取消

	if _, _, err := FetchHolidaysFromRemote(ctx, 2026); err == nil {
		t.Fatal("已取消的 context 应报错")
	}
}

func TestDefaultPeakTermsMatchesDeepSeek(t *testing.T) {
	terms := models.DefaultPeakTerms()
	if terms.Enabled {
		t.Fatal("模板必须保持默认关闭")
	}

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
			checkPeakPrice(t, r, tc.at, tc.multi, tc.period)
		})
	}
	t.Run("法定节假日全天落谷时（日期覆盖）", func(t *testing.T) {
		cal := models.DefaultPeakCalendar()
		cal.DateOverrides["2026-10-21"] = models.DateOverrideRest
		r := NewPeakResolver(terms, cal)
		checkPeakPrice(t, r, sh(t, 2026, 10, 21, 10, 0), 1, "谷时")
	})
}

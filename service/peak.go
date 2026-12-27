package service

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	// 内嵌时区库：单二进制可能部署在没有 tzdata 的容器里，
	// 缺少它会让 time.LoadLocation 失败，分时段判定随之整体错位。
	_ "time/tzdata"

	"github.com/atopos31/llmio/models"
)

// ParseClock 把 "HH:MM" 解析为一天中的分钟数。
//
// 接受 "24:00" 并返回 1440，便于把一整天写成 "00:00"-"24:00"。
func ParseClock(s string) (int, error) {
	s = strings.TrimSpace(s)
	hour, minute, ok := strings.Cut(s, ":")
	if !ok || strings.Contains(minute, ":") {
		return 0, fmt.Errorf("invalid clock %q: expected HH:MM", s)
	}
	h, err := strconv.Atoi(strings.TrimSpace(hour))
	if err != nil {
		return 0, fmt.Errorf("invalid hour in %q", s)
	}
	m, err := strconv.Atoi(strings.TrimSpace(minute))
	if err != nil {
		return 0, fmt.Errorf("invalid minute in %q", s)
	}
	if h < 0 || h > 24 || m < 0 || m > 59 {
		return 0, fmt.Errorf("clock out of range: %q", s)
	}
	if h == 24 && m != 0 {
		return 0, fmt.Errorf("24:%02d is not a valid clock", m)
	}
	return h*60 + m, nil
}

// InClockWindow 判断某个时刻是否落在 [start, end) 窗口内。
//
// start == end 视为覆盖全天；start > end 视为跨零点（如 22:00-06:00）。
func InClockWindow(minutes, start, end int) bool {
	if start < end {
		return minutes >= start && minutes < end
	}
	return minutes >= start || minutes < end
}

var defaultWorkdays = models.DefaultPeakCalendar().Weekdays

// IsWorkday 判断某个日期是否为工作日，日期覆盖优先于星期几规则。
func (r PeakResolver) IsWorkday(t time.Time) bool {
	if len(r.cal.DateOverrides) > 0 {
		var date [len(time.DateOnly)]byte
		switch r.cal.DateOverrides[string(t.AppendFormat(date[:0], time.DateOnly))] {
		case models.DateOverrideWork:
			return true
		case models.DateOverrideRest:
			return false
		}
	}
	weekdays := r.cal.Weekdays
	if len(weekdays) == 0 {
		weekdays = defaultWorkdays
	}
	return slices.Contains(weekdays, int(t.Weekday())) // 0=周日
}

// ResolvePeriod 返回指定时刻命中的时段。未命中任何时段时返回 nil。
//
// 按配置顺序首个命中者胜出，因此 Periods 的顺序即优先级。
func (r PeakResolver) ResolvePeriod(t time.Time) *models.PeakPeriod {
	if len(r.clocks) == 0 {
		return nil
	}
	p, _ := r.resolve(t, true)
	return p
}

func (r PeakResolver) resolve(local time.Time, applyPeriods bool) (*models.PeakPeriod, bool) {
	if r.loc != nil {
		local = local.In(r.loc)
	}
	workday := r.IsWorkday(local)
	if !applyPeriods {
		return nil, workday
	}
	minutes := local.Hour()*60 + local.Minute()
	wd := int(local.Weekday())

	for _, clock := range r.clocks {
		p := clock.period
		if InClockWindow(minutes, clock.start, clock.end) &&
			(p.Workday == nil || *p.Workday == workday) && matchesAny(p.Days, wd) {
			return p, workday
		}
	}
	return nil, workday
}

// ResolveMultiplier 返回指定时刻适用的价格乘数与命中的时段名。
// 未命中任何时段时返回 1 与空名（即基础价）。
func (r PeakResolver) ResolveMultiplier(t time.Time) (float64, string) {
	if !r.terms.Enabled || len(r.clocks) == 0 {
		return 1, ""
	}
	multiplier, period, _ := r.resolveSchedulePoint(t)
	return multiplier, period
}

// PeakResolver 在条款与日历之上封装判定逻辑；条款按上游，日历全局共用。
type PeakResolver struct {
	terms models.PeakTerms
	cal   models.PeakCalendar
	// loc 为 nil 表示时区未配置或加载失败，判定按原值。
	loc    *time.Location
	clocks []resolvedClock
}

type resolvedClock struct {
	period     *models.PeakPeriod
	start, end int
}

// tzCache 按 IANA 名缓存 *time.Location：LoadLocation 每次调用都可能重付
// tzdata 解析（实测约 9µs，含 open 系统调用），而时区名是配置枚举值。
var tzCache sync.Map

// tzLocation 未配置或加载失败时回 nil，判定按原值（与 EffectiveTime 一致）。
func tzLocation(name string) *time.Location {
	if name == "" {
		return nil
	}
	if v, ok := tzCache.Load(name); ok {
		return v.(*time.Location)
	}
	loc, err := time.LoadLocation(name)
	if err != nil {
		return nil
	}
	v, _ := tzCache.LoadOrStore(name, loc)
	return v.(*time.Location)
}

// NewPeakResolver 构造判定器，时区加载与时钟解析在此一次性完成。
func NewPeakResolver(terms models.PeakTerms, cal models.PeakCalendar) PeakResolver {
	r := PeakResolver{terms: terms, cal: cal, loc: tzLocation(cal.Timezone)}
	r.clocks = make([]resolvedClock, 0, len(terms.Periods))
	for i := range terms.Periods {
		p := &terms.Periods[i]
		start, err := ParseClock(p.Start)
		if err != nil {
			continue
		}
		if end, err := ParseClock(p.End); err == nil {
			r.clocks = append(r.clocks, resolvedClock{p, start, end})
		}
	}
	return r
}

// Terms 返回底层条款。
func (r PeakResolver) Terms() models.PeakTerms { return r.terms }

// Calendar 返回底层日历。
func (r PeakResolver) Calendar() models.PeakCalendar { return r.cal }

// SchedulePoint 是时间轴上的一段（同一时段连续区间的合并结果）。
type SchedulePoint struct {
	Start      int64   `json:"start"`      // Unix 毫秒
	End        int64   `json:"end"`        // Unix 毫秒
	Period     string  `json:"period"`     // 时段名，空表示基础价
	Multiplier float64 `json:"multiplier"` // 该段的乘数
	Workday    bool    `json:"workday"`    // 该段起始日是否为工作日
}

func (r PeakResolver) resolveSchedulePoint(t time.Time) (multiplier float64, period string, workday bool) {
	p, workday := r.resolve(t, r.terms.Enabled)
	if p != nil {
		return p.Multiplier, p.Name, workday
	}
	return 1, "", workday
}

// PreviewSchedule 从 start 起按分钟步进采样 days 天，把相邻同结果的采样
// 合并为连续区间返回（逐分钟是 4 万多条，前端读不懂；合并后通常只剩十几段）。
func PreviewSchedule(r PeakResolver, start time.Time, days int) []SchedulePoint {
	start = start.Truncate(time.Minute)
	end := start.AddDate(0, 0, max(days, 1))
	out := make([]SchedulePoint, 0, 16)
	for t := start; t.Before(end); t = t.Add(time.Minute) {
		multiplier, period, workday := r.resolveSchedulePoint(t)
		ms := t.UnixMilli()
		if n := len(out); n > 0 {
			last := &out[n-1]
			if last.Period == period && last.Multiplier == multiplier && last.Workday == workday {
				last.End = ms + time.Minute.Milliseconds()
				continue
			}
		}
		out = append(out, SchedulePoint{
			Start: ms, End: ms + time.Minute.Milliseconds(),
			Period: period, Multiplier: multiplier, Workday: workday,
		})
	}
	return out
}

// peakCacheTTL 日历缓存有效期：判定在热路径上不能每次读库，短 TTL 保证改配置后及时生效。
const peakCacheTTL = 30 * time.Second

var (
	peakMu       sync.RWMutex
	peakCached   models.PeakCalendar
	peakCachedAt time.Time
)

// GetPeakCalendar 读取全局工作日日历，带短 TTL 缓存；读取失败或配置为空时返回默认日历。
func GetPeakCalendar(ctx context.Context) models.PeakCalendar {
	peakMu.RLock()
	if time.Since(peakCachedAt) < peakCacheTTL {
		cfg := peakCached
		peakMu.RUnlock()
		return cfg
	}
	peakMu.RUnlock()

	cfg := loadPeakCalendar(ctx)

	peakMu.Lock()
	peakCached = cfg
	peakCachedAt = time.Now()
	peakMu.Unlock()
	return cfg
}

func loadPeakCalendar(ctx context.Context) models.PeakCalendar {
	var row models.Config
	err := models.DB.WithContext(ctx).Where("key = ?", models.KeyPeakCalendar).First(&row).Error
	var cfg models.PeakCalendar
	if err != nil || json.Unmarshal([]byte(row.Value), &cfg) != nil {
		return models.DefaultPeakCalendar()
	}
	return normalizedCalendar(cfg)
}

func normalizedCalendar(cfg models.PeakCalendar) models.PeakCalendar {
	if cfg.DateOverrides == nil {
		cfg.DateOverrides = map[string]string{}
	}
	return cfg
}

// InvalidatePeakCalendar 使日历缓存失效。
func InvalidatePeakCalendar() {
	peakMu.Lock()
	peakCachedAt = time.Time{}
	peakMu.Unlock()
}

// ApplyPeakMultiplier 把乘数应用到三档单价上；价格进入 ChatLog 快照的唯一入口，
// 日志记录的是实际生效价，历史成本不随配置修改改写。
func ApplyPeakMultiplier(inputPrice, cacheReadPrice, outputPrice, multiplier float64) (float64, float64, float64) {
	if multiplier == 1 {
		return inputPrice, cacheReadPrice, outputPrice
	}
	return inputPrice * multiplier, cacheReadPrice * multiplier, outputPrice * multiplier
}

// ResolvePricingFor 是热路径入口：terms 为 nil（该关联没配峰谷）或未启用时直接返回原价。
func ResolvePricingFor(ctx context.Context, at time.Time, terms *models.PeakTerms, inputPrice, cacheReadPrice, outputPrice float64) (float64, float64, float64, string) {
	if terms == nil || !terms.Enabled {
		return inputPrice, cacheReadPrice, outputPrice, ""
	}
	multiplier, period := NewPeakResolver(*terms, GetPeakCalendar(ctx)).ResolveMultiplier(at)
	i, c, o := ApplyPeakMultiplier(inputPrice, cacheReadPrice, outputPrice, multiplier)
	return i, c, o, period
}

// SyncHolidays 拉取指定年份节假日并合并进日历的 DateOverrides。
// fetch 为 nil 时使用 DefaultHolidayFetcher。同年覆盖整体替换、他年保留，
// 使重复同步幂等——已撤销的调休不会以陈旧条目残留。
func SyncHolidays(ctx context.Context, year int, fetch HolidayFetcher) (models.PeakCalendar, int, error) {
	if fetch == nil {
		fetch = DefaultHolidayFetcher
	}
	days, source, err := fetch(ctx, year)
	if err != nil {
		return models.PeakCalendar{}, 0, err
	}
	overrides := models.ToDateOverrides(days)
	if len(overrides) == 0 {
		return models.PeakCalendar{}, 0, fmt.Errorf("holiday source returned no usable dates for %d", year)
	}

	cfg := GetPeakCalendar(ctx)

	prefix := fmt.Sprintf("%04d-", year)
	merged := make(map[string]string, len(cfg.DateOverrides)+len(overrides))
	for date, v := range cfg.DateOverrides {
		if !strings.HasPrefix(date, prefix) {
			merged[date] = v
		}
	}
	maps.Copy(merged, overrides)
	cfg.DateOverrides = merged
	cfg.HolidaySyncedAt = time.Now().Unix()
	cfg.HolidaySource = source

	if err := SavePeakCalendar(ctx, cfg); err != nil {
		return models.PeakCalendar{}, 0, err
	}
	return cfg, len(overrides), nil
}

// SavePeakCalendar 持久化全局日历并使其缓存失效。
func SavePeakCalendar(ctx context.Context, cfg models.PeakCalendar) error {
	raw, err := json.Marshal(normalizedCalendar(cfg))
	if err != nil {
		return err
	}
	if err := models.SaveConfigValue(ctx, models.KeyPeakCalendar, string(raw)); err != nil {
		return err
	}

	InvalidatePeakCalendar()
	return nil
}

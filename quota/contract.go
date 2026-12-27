// Package quota 实现配额/余量数据的采集、归一与缓存。
//
// 本文件是**归一契约**：任何数据源（内置适配器、HTTP 配置、脚本）产出的原始值，
// 都要经过这里变成同一种形状，前端因此只需理解一种结构。
//
// 契约刻意做得宽松：各家供应商的余量接口字段命名毫无共识（used/usedAmount/usage、
// total/totalAmount/limit/quota、remaining/remain/left/balance），且中文供应商
// 直接用「已用/总量/剩余」。与其为每家写一个适配器，不如把宽容度集中在归一这一层。
package quota

import (
	"cmp"
	"fmt"
	"iter"
	"maps"
	"math"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Unit 是归一后的单位。
type Unit string

const (
	UnitPercent Unit = "%"
	UnitCNY     Unit = "CNY"
	UnitUSD     Unit = "USD"
	UnitTokens  Unit = "tokens"
	UnitCredits Unit = "CREDITS"
	UnitCount   Unit = "次"
	UnitUnknown Unit = ""
)

// UnitKind 决定默认的数值格式化方式。
type UnitKind string

const (
	KindPercent UnitKind = "percent"
	KindMoney   UnitKind = "money"
	KindAmount  UnitKind = "amount" // tokens / credits / 次
	KindUnknown UnitKind = ""
)

// Window 是归一后的时间窗口。
type Window string

const (
	Window5h    Window = "5h"
	WindowDay   Window = "day"
	WindowWeek  Window = "week"
	WindowMonth Window = "month"
	WindowTotal Window = "total"
	WindowNone  Window = ""
)

// Status 是条目状态。
type Status string

const (
	StatusOK        Status = "ok"
	StatusWarning   Status = "warning"
	StatusExhausted Status = "exhausted"
	StatusUnknown   Status = "unknown"
)

// statusRank 用于取整源的最差状态。
var statusRank = map[Status]int{
	StatusOK:        0,
	StatusUnknown:   1,
	StatusWarning:   2,
	StatusExhausted: 3,
}

// Item 是归一后的一个余量条目。
//
// Used / Total / Remaining / Percent 用指针：nil 表示"上游没给这个数"，
// 与"给了 0"是两回事。用 0 代替 nil 会让"未提供"显示成"已用光"。
type Item struct {
	ID        string         `json:"id"`
	Label     string         `json:"label"`
	Used      *float64       `json:"used"`
	Total     *float64       `json:"total"`
	Remaining *float64       `json:"remaining"`
	Percent   *float64       `json:"percent"`
	Unit      Unit           `json:"unit"`
	Window    Window         `json:"window"`
	ResetAt   string         `json:"resetAt,omitempty"`
	ExpireAt  string         `json:"expireAt,omitempty"`
	Status    Status         `json:"status"`
	Format    string         `json:"format,omitempty"`
	Extra     map[string]any `json:"extra,omitempty"`
	// Text 是服务端按 Format 渲染好的展示文本。
	//
	// 之所以由服务端算好下发：格式化引擎只有一份实现（就在这里），
	// 前端不再需要一份镜像。原 dashboard 里有前后端各一份、
	// 靠注释要求手工同步——那必然漂移。
	Text string `json:"text"`
}

// unitAliases 把各家写法映射到归一单位。键统一小写去空格后比较。
var unitAliases = map[string]Unit{
	"%": UnitPercent, "percent": UnitPercent, "percentage": UnitPercent, "百分比": UnitPercent,
	"cny": UnitCNY, "rmb": UnitCNY, "元": UnitCNY, "人民币": UnitCNY, "¥": UnitCNY,
	"usd": UnitUSD, "$": UnitUSD, "美元": UnitUSD,
	"token": UnitTokens, "tokens": UnitTokens, "令牌": UnitTokens,
	"credit": UnitCredits, "credits": UnitCredits, "算力": UnitCredits,
	"time": UnitCount, "count": UnitCount, "次": UnitCount, "times": UnitCount,
}

// NormalizeUnit 归一单位。无法识别时返回 UnitUnknown。
func NormalizeUnit(raw string) Unit {
	return unitAliases[strings.ToLower(strings.TrimSpace(raw))]
}

// UnitKindOf 把单位归类，决定默认格式化。
func UnitKindOf(u Unit) UnitKind {
	switch u {
	case UnitPercent:
		return KindPercent
	case UnitCNY, UnitUSD:
		return KindMoney
	case UnitTokens, UnitCredits, UnitCount:
		return KindAmount
	default:
		return KindUnknown
	}
}

var windowAliases = map[string]Window{
	"5h": Window5h, "5小时": Window5h, "五小时": Window5h,
	// rolling 是 opencode 对"5 小时滚动窗口"的叫法（它的 usage.rolling 与
	// commandcode 的 windowLimits.fiveHour 是同一个窗口）。不认它，这类上游
	// 摊开后窗口会变成空，卡片上既没有"5 小时"也没有 {window}
	"rolling": Window5h, "fivehour": Window5h, "five_hour": Window5h, "5hours": Window5h,
	"day": WindowDay, "daily": WindowDay, "日": WindowDay, "天": WindowDay, "每日": WindowDay,
	"week": WindowWeek, "weekly": WindowWeek, "周": WindowWeek, "每周": WindowWeek,
	"month": WindowMonth, "monthly": WindowMonth, "月": WindowMonth, "每月": WindowMonth,
	"total": WindowTotal, "总额": WindowTotal, "余额": WindowTotal, "all": WindowTotal, "总计": WindowTotal,
}

var windowInfo = map[Window]struct {
	label string
	rank  int
}{
	Window5h:    {"5 小时", 0},
	WindowDay:   {"每日", 1},
	WindowWeek:  {"每周", 2},
	WindowMonth: {"每月", 3},
	WindowTotal: {"总额", 4},
	WindowNone:  {"", 5},
}

func WindowLabel(w Window) string {
	return windowInfo[w].label
}

// NormalizeWindow 归一窗口。无法识别返回 WindowNone。
func NormalizeWindow(raw string) Window {
	return windowAliases[strings.ToLower(strings.TrimSpace(raw))]
}

// CoerceTime 把各种时间表示归一成 ISO8601。
//
// 数值按位数判断秒或毫秒（< 1e11 视为秒）——这是唯一可靠的判据：
// 1e11 秒是公元 5138 年，1e11 毫秒是 1973 年，两者的取值范围不重叠。
// 无法解析时返回空串（而不是原样返回），因为调用方会把它当作时间使用。
func CoerceTime(v any) string {
	switch t := v.(type) {
	case string:
		s := strings.TrimSpace(t)
		if s == "" {
			return ""
		}
		if n, err := strconv.ParseInt(s, 10, 64); err == nil {
			return fromEpoch(n)
		}
		for _, layout := range looseLayouts {
			if parsed, err := time.ParseInLocation(layout, s, time.UTC); err == nil {
				return parsed.UTC().Format(time.RFC3339)
			}
		}
	case float64:
		return fromEpoch(int64(t))
	case int64:
		return fromEpoch(t)
	}
	return ""
}

func fromEpoch(n int64) string {
	if n <= 0 {
		return ""
	}
	var t time.Time
	if n < 1e11 {
		t = time.Unix(n, 0)
	} else {
		t = time.UnixMilli(n)
	}
	return t.UTC().Format(time.RFC3339)
}

// looseLayouts 覆盖上游常见的几种非标准写法。
var looseLayouts = []string{
	time.RFC3339,
	"2006-01-02T15:04:05",
	"2006-01-02 15:04:05",
	"2006-01-02 15:04",
	"2006-01-02",
	"2006/01/02 15:04:05",
	"2006/01/02",
}

// NormalizeOptions 影响状态推导与展示。
type NormalizeOptions struct {
	// WarningAt 百分比达到多少算告警。
	WarningAt float64
	// IDPrefix 给自动生成的条目 ID 加前缀，避免不同源的条目撞 ID。
	IDPrefix string
}

// Normalize 把任意形状的原始值归一成条目列表。
//
// 接受的输入形状（原 dashboard 的宽容度必须保留，用户脚本依赖它）：
//   - {"items": [...]}
//   - 裸数组 [...]
//   - {"data": [...]}
//   - {"items": {"key": value}}  → 每个键变成一条
//   - 单个条目对象 {...}
//
// 一条都无法识别时返回错误——**不能默默返回空列表**：
// "接口返回了 200 但内容看不懂" 与 "真的没有余量了" 必须区分开，
// 否则面板会显示"一切正常"而实际是取数坏了。
func Normalize(raw any, opts NormalizeOptions) ([]Item, error) {
	rows, err := extractRows(raw)
	if err != nil {
		return nil, err
	}

	items := make([]Item, 0, len(rows))
	for i, row := range rows {
		base := opts.IDPrefix + "item-" + strconv.Itoa(i+1)
		item, ok := normItem(row, opts)
		if !ok {
			// 一行里装着多个窗口是上游的常见形态
			// （{"usage": {"rolling": {...}, "weekly": {...}}}），逐窗口摊开；
			// 摊不开就还是"认不出"，由下面的错误说明
			items = append(items, expandWindows(row, opts, base)...)
			continue
		}
		item.ID = cmp.Or(item.ID, base)
		items = append(items, item)
	}

	if len(items) == 0 {
		return nil, fmt.Errorf("数据源返回了 JSON，但没有任何可识别的余量数值")
	}
	return items, nil
}

// extractRows 把各种外层容器摊平成一列条目对象。
//
// 同时接受 []any 与 []map[string]any：JSON 反序列化得到前者，
// 而 Go 侧适配器（HTTP / 内置）构造出的行天然是后者。
// 只认 []any 会让「上游 JSON 能归一、适配器产出反而不能」这种怪事发生。
func extractRows(raw any) ([]map[string]any, error) {
	switch v := raw.(type) {
	case nil:
		return nil, fmt.Errorf("数据源没有返回任何内容")
	case []any:
		return filterRecords(v), nil
	case []map[string]any:
		return v, nil
	case map[string]any:
		// 先看有无 items / data 容器
		for _, key := range []string{"items", "data", "list", "result", "results"} {
			var rows []map[string]any
			switch inner := v[key].(type) {
			case []any:
				rows = filterRecords(inner)
			case []map[string]any:
				rows = inner
			case map[string]any:
				return rowsFromMap(inner), nil
			}
			if len(rows) > 0 {
				return rows, nil
			}
		}
		// 不是容器，那就当成单条
		return []map[string]any{v}, nil
	default:
		return nil, fmt.Errorf("数据源返回的 JSON 既不是对象也不是数组")
	}
}

func records(arr []any) iter.Seq2[int, map[string]any] {
	return func(yield func(int, map[string]any) bool) {
		for i, v := range arr {
			if row, ok := v.(map[string]any); ok && !yield(i, row) {
				return
			}
		}
	}
}

func filterRecords(arr []any) []map[string]any {
	out := make([]map[string]any, 0, len(arr))
	for _, row := range records(arr) {
		out = append(out, row)
	}
	return out
}

// rowsFromMap 把对象映射摊成条目。键序不稳定，因此排序后输出——
// 否则同一个数据源每次刷新条目顺序都可能不同，界面上会跳。
func rowsFromMap(m map[string]any) []map[string]any {
	out := make([]map[string]any, 0, len(m))
	for _, key := range SortedKeys(m) {
		row := map[string]any{"id": key, "label": key}
		if fields, ok := m[key].(map[string]any); ok {
			maps.Copy(row, fields)
		} else {
			row["remaining"] = m[key]
		}
		out = append(out, row)
	}
	return out
}

// containerAliases 是"一行里装着多个窗口"时的容器字段名。
//
// 上游常把几个窗口塞进一个对象里：
//
//	{"usage": {"rolling": {...}, "weekly": {...}, "monthly": {...}}}
//
// 先按这些名字找容器；一个都对不上时再退一步看任意"值都是对象"的字段——
// 字段名千变万化，认死一份名单会让上游换个名字就整源认不出。
var containerAliases = []string{
	"usage", "windows", "window", "limits", "limit", "meters",
	"quotas", "quota", "periods", "period", "detail", "details",
}

// expandWindows 把"一行装着多个窗口"摊成多条。
//
// 只在整行认不出任何余量数值时才调用：认得出就说明用的是平铺写法，
// 再去摊父级只会凭空多出条目。
func expandWindows(row map[string]any, opts NormalizeOptions, base string) []Item {
	// 父级自己给了 id 就用它做前缀，条目标识才追得回原始数据；
	// 没给才退回"第几条"的生成式 id（与 Normalize 的默认一致）
	prefix := base
	if id := toStr(lookup(row, "id")); id != "" {
		prefix = opts.IDPrefix + id
	}

	containers := make([]map[string]any, 0, 2)
	for _, key := range containerAliases {
		if m, ok := row[key].(map[string]any); ok && len(m) > 0 {
			containers = append(containers, m)
		}
	}
	if len(containers) == 0 {
		for _, key := range SortedKeys(row) {
			m, ok := row[key].(map[string]any)
			if ok && len(m) > 0 && allObjects(m) {
				containers = append(containers, m)
			}
		}
	}

	var items []Item
	for _, container := range containers {
		expanded := false
		for _, key := range windowOrder(container) {
			sub, ok := container[key].(map[string]any)
			if !ok {
				continue
			}
			expanded = true
			child := map[string]any{
				"id":     prefix + ":" + key,
				"window": key,
				"label":  cmp.Or(WindowLabel(NormalizeWindow(key)), key),
			}
			maps.Copy(child, sub)
			if item, ok := normItem(child, opts); ok {
				items = append(items, item)
			}
		}
		if expanded {
			continue
		}
		// 容器里一个对象子项都没有：它本身可能就是一条
		// （{"usage": {"used": 5, "total": 10}}）。补上父级的 id/label 再试。
		child := map[string]any{"id": prefix}
		maps.Copy(child, container)
		if lookup(child, "label") == nil {
			child["label"] = lookup(row, "label")
		}
		if item, ok := normItem(child, opts); ok {
			items = append(items, item)
		}
	}
	return items
}

// windowOrder 给摊开后的条目定序：短窗口在前，认不出的键按名字排在最后。
//
// 不定序的话顺序随 map 遍历变化，同一个源每刷一次卡片上的条目就重排一次。
func windowOrder(container map[string]any) []string {
	keys := SortedKeys(container)
	sort.SliceStable(keys, func(i, j int) bool {
		return windowRank(keys[i]) < windowRank(keys[j])
	})
	return keys
}

func windowRank(key string) int {
	return windowInfo[NormalizeWindow(key)].rank
}

// allObjects 判断对象里每个值都是对象——"容器"的形状判据。
func allObjects(m map[string]any) bool {
	for _, v := range m {
		if _, ok := v.(map[string]any); !ok {
			return false
		}
	}
	return true
}

// fieldAliases 各语义字段的别名。
var fieldAliases = map[string][]string{
	"used":      {"used", "usedAmount", "used_amount", "usage", "已用", "使用量", "consumed"},
	"percent":   {"percent", "percentage", "usedPercent", "used_percent", "usagePercent", "百分比", "使用率", "已用百分比"},
	"total":     {"total", "totalAmount", "total_amount", "limit", "quota", "总量", "额度"},
	"remaining": {"remaining", "remain", "left", "balance", "剩余", "余额"},
	"unit":      {"unit", "单位", "currency"},
	"window":    {"window", "period", "周期", "窗口"},
	"resetAt":   {"resetAt", "reset_at", "resetTime", "reset_time", "resetsAt", "reset", "重置时间"},
	"expireAt":  {"expireAt", "expire_at", "expiredAt", "expiry", "expireTime", "到期时间", "有效期"},
	"status":    {"status", "state", "状态"},
	"format":    {"format", "template", "格式", "模板"},
	"label":     {"label", "name", "title", "名称", "标题"},
	"id":        {"id", "key", "code", "标识"},
	"extra":     {"extra", "detail", "details", "额外"},
}

func firstPresent(row map[string]any, keys ...string) any {
	for _, key := range keys {
		if v := row[key]; v != nil {
			return v
		}
	}
	return nil
}

func lookup(row map[string]any, kind string) any {
	return firstPresent(row, fieldAliases[kind]...)
}

// toFloat 把字段值转成浮点。非数值返回 nil。
func toFloat(v any) *float64 {
	var f float64
	switch n := v.(type) {
	case float64:
		f = n
	case int64:
		return new(float64(n))
	case int:
		return new(float64(n))
	case string:
		var err error
		f, err = strconv.ParseFloat(strings.TrimSpace(strings.TrimSuffix(n, "%")), 64)
		if err != nil {
			return nil
		}
	default:
		return nil
	}
	if math.IsNaN(f) || math.IsInf(f, 0) {
		return nil
	}
	return &f
}

func toStr(v any) string {
	switch s := v.(type) {
	case string:
		return strings.TrimSpace(s)
	case float64:
		// 整数值不要显示成 1.000000
		if s == math.Trunc(s) && math.Abs(s) < 1e15 {
			return strconv.FormatInt(int64(s), 10)
		}
		return strconv.FormatFloat(s, 'f', -1, 64)
	case int64:
		return strconv.FormatInt(s, 10)
	case int:
		return strconv.Itoa(s)
	case bool:
		return strconv.FormatBool(s)
	}
	if rv := reflect.ValueOf(v); rv.Kind() == reflect.String {
		return strings.TrimSpace(rv.String())
	}
	return ""
}

// normItem 归一单条。
//
// 返回 ok=false 表示这条完全没有可识别的数值——按契约应当跳过。
func normItem(row map[string]any, opts NormalizeOptions) (Item, bool) {
	item := Item{
		ID:        toStr(lookup(row, "id")),
		Label:     toStr(lookup(row, "label")),
		Used:      toFloat(lookup(row, "used")),
		Total:     toFloat(lookup(row, "total")),
		Remaining: toFloat(lookup(row, "remaining")),
		Percent:   toFloat(lookup(row, "percent")),
		Unit:      NormalizeUnit(toStr(lookup(row, "unit"))),
	}
	item.Label = cmp.Or(item.Label, item.ID)
	if !complete(&item) {
		return Item{}, false
	}

	item.Window = NormalizeWindow(toStr(lookup(row, "window")))
	item.ResetAt = CoerceTime(lookup(row, "resetAt"))
	item.ExpireAt = CoerceTime(lookup(row, "expireAt"))
	item.Format = toStr(lookup(row, "format"))
	if extra, ok := lookup(row, "extra").(map[string]any); ok {
		item.Extra = extra
	} else {
		item.Extra = map[string]any{}
	}

	item.Status = deriveStatus(row, item, opts.WarningAt)
	item.Text = RenderItem(item)
	return item, true
}

func complete(item *Item) bool {
	// opencode 的用量窗口可能只报已用百分比，不能把它当成其他单位的额度。
	if item.Percent != nil && item.Used == nil && item.Total == nil && item.Remaining == nil &&
		(item.Unit == UnitUnknown || item.Unit == UnitPercent) {
		item.Unit = UnitPercent
		item.Used = new(*item.Percent)
	}
	// 单位给了 % 但没给总量时，总量按 100 算——否则百分比无从比较
	if item.Unit == UnitPercent && item.Total == nil {
		item.Total = new(100.0)
	}

	switch {
	case item.Used == nil && item.Total != nil && item.Remaining != nil:
		item.Used = new(*item.Total - *item.Remaining)
	case item.Total == nil && item.Used != nil && item.Remaining != nil:
		item.Total = new(*item.Used + *item.Remaining)
	case item.Remaining == nil && item.Used != nil && item.Total != nil:
		item.Remaining = new(*item.Total - *item.Used)
	}
	if item.Percent == nil {
		switch {
		case item.Unit == UnitPercent && item.Remaining != nil:
			item.Percent = new(100 - *item.Remaining)
		case item.Used != nil && item.Total != nil && *item.Total > 0:
			item.Percent = new(*item.Used / *item.Total * 100)
		}
	}
	return item.Used != nil || item.Total != nil || item.Remaining != nil
}

// deriveStatus 推导状态。
//
// 优先用上游显式给的状态（它知道得比我们多），否则按阈值推。
func deriveStatus(row map[string]any, item Item, warningAt float64) Status {
	if s := NormalizeStatus(toStr(lookup(row, "status"))); s != StatusUnknown {
		return s
	}

	switch {
	case item.Remaining != nil && *item.Remaining <= 0:
		return StatusExhausted
	case item.Percent != nil && *item.Percent >= 100:
		return StatusExhausted
	case item.Percent != nil && warningAt > 0 && *item.Percent >= warningAt:
		return StatusWarning
	case item.Percent != nil || item.Remaining != nil:
		return StatusOK
	default:
		return StatusUnknown
	}
}

// NormalizeStatus 归一状态。
//
// 无法识别时返回 StatusUnknown（而不是 StatusOK）——把"看不懂"当成"正常"
// 是最危险的默认值。
func NormalizeStatus(raw string) Status {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "ok", "normal", "healthy", "good", "正常":
		return StatusOK
	case "warning", "warn", "low", "告警", "偏低":
		return StatusWarning
	case "exhausted", "depleted", "empty", "used", "已用尽", "耗尽":
		return StatusExhausted
	default:
		return StatusUnknown
	}
}

// StatusRank 返回状态的可比序：ok < unknown < warning < exhausted。
//
// 导出它是因为"取最差"这个判断在编排层也要用（跨数据源比较）。
// 在那里再维护一份顺序表必然与这里漂移——顺序本就是契约的一部分。
func StatusRank(s Status) int {
	if r, ok := statusRank[s]; ok {
		return r
	}
	// 未知状态按 unknown 处理，而不是排到最后：
	// 排最后会让它盖过真实的 exhausted，"最差"就报错了。
	return statusRank[StatusUnknown]
}

// WorstStatus 取一组条目里最差的状态。整源状态由此得出。
func WorstStatus(items []Item) Status {
	worst := StatusOK
	for _, it := range items {
		if statusRank[it.Status] > statusRank[worst] {
			worst = it.Status
		}
	}
	return worst
}

// DefaultFormat 按条目实际拿到的值给出默认格式模板。
//
// **不能只看单位**：额度类的默认模板 `{remaining} / {total} {unit}` 在缺 total
// 时会渲染出 `42 /  tokens` 这样带悬空分隔符与双空格的文本——deepseek 的
// 余额接口只返回 total_balance，正是最常见的"只有剩余"场景，等于是默认路径
// 上的瑕疵。缺分量时退回只报能报的那一部分。
func DefaultFormat(it Item) string {
	kind := UnitKindOf(it.Unit)

	if kind == KindPercent {
		return "{remaining}%"
	}
	suffix := ""
	if it.Unit != "" {
		suffix = " {unit}"
	}
	switch {
	case it.Used != nil && it.Total != nil:
		return "{remaining} / {total}" + suffix
	case it.Remaining != nil || it.Used != nil:
		field := "{remaining}"
		if it.Remaining == nil {
			field = "{used}"
		}
		if kind == KindMoney {
			return field + suffix
		}
		return field
	case it.Total != nil:
		return "{total}" + suffix
	default:
		return "{remaining}"
	}
}

// RenderItem 按条目自己的 Format（没有则按实际值选默认）渲染展示文本。
//
// 模板语法：{used} {total} {remaining} {percent} {unit} {label} {window}
// 精度用 `{used:2}` 表示保留两位小数；`{window}` 渲染成中文窗口名。
func RenderItem(it Item) string {
	format := it.Format
	if format == "" {
		format = DefaultFormat(it)
	}
	return RenderTemplate(format, it)
}

// TryRenderItem 渲染并回报是否有可展示的内容。
//
// 保留 RenderItem 只返回字符串（`text` 字段的形状不变），把"有没有内容"
// 单独回给调用方：条目三个分量全缺时应被界面隐藏，而不是显示一个像样的
// 假值或一个空白的进度条行。
func TryRenderItem(it Item) (string, bool) {
	text := RenderItem(it)
	return text, text != ""
}

// RenderTemplate 按模板渲染。未知占位符原样保留——
// 静默吞掉会让"模板写错了"看起来像"没数据"。
func RenderTemplate(format string, it Item) string {
	var b strings.Builder
	for {
		prefix, rest, found := strings.Cut(format, "{")
		b.WriteString(prefix)
		if !found {
			break
		}
		token, tail, closed := strings.Cut(rest, "}")
		if !closed {
			b.WriteString("{")
			b.WriteString(rest)
			break
		}
		b.WriteString(renderToken(token, it))
		format = tail
	}
	return strings.TrimSpace(b.String())
}

func renderToken(token string, it Item) string {
	name, precision, specified := strings.Cut(token, ":")
	digits := -1
	if specified {
		if n, err := strconv.Atoi(precision); err == nil {
			digits = n
		}
	}

	switch name {
	case "used":
		return formatNum(it.Used, it.Unit, digits)
	case "total":
		return formatNum(it.Total, it.Unit, digits)
	case "remaining":
		return formatNum(it.Remaining, it.Unit, digits)
	case "percent":
		return formatNum(it.Percent, UnitPercent, digits)
	case "unit":
		return string(it.Unit)
	case "label":
		return it.Label
	case "window":
		return WindowLabel(it.Window)
	default:
		// 未知占位符原样保留
		return "{" + token + "}"
	}
}

// formatNum 格式化数值。
//
// digits 由调用方决定；未指定时金额与百分比给两位，额度类整数化
// （tokens 显示成 1234.5 没有意义），且大数用万/亿简写。
func formatNum(v *float64, u Unit, digits int) string {
	if v == nil {
		return ""
	}
	n := *v
	if digits >= 0 {
		return strconv.FormatFloat(n, 'f', digits, 64)
	}

	switch UnitKindOf(u) {
	case KindMoney:
		return strconv.FormatFloat(n, 'f', 2, 64)
	case KindPercent:
		return strconv.FormatFloat(n, 'f', 1, 64)
	default:
		return humanizeAmount(n)
	}
}

// humanizeAmount 把大额整数简写成万/亿，小数保留两位。
func humanizeAmount(n float64) string {
	abs := math.Abs(n)
	switch {
	case abs >= 1e8:
		return trimZero(n/1e8) + "亿"
	case abs >= 1e4:
		return trimZero(n/1e4) + "万"
	case n == math.Trunc(n):
		return strconv.FormatInt(int64(n), 10)
	default:
		return trimZero(n)
	}
}

func trimZero(n float64) string {
	s := strconv.FormatFloat(n, 'f', 2, 64)
	s = strings.TrimRight(s, "0")
	return strings.TrimSuffix(s, ".")
}

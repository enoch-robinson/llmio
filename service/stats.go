package service

import (
	"cmp"
	"container/heap"
	"context"
	"fmt"
	"hash/fnv"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/atopos31/llmio/consts"
	"github.com/atopos31/llmio/models"
	"gorm.io/gorm"
)

const BucketAuto = "auto"

const targetBuckets = 60

type bucketStep struct {
	name string
	d    time.Duration
}

var bucketLadder = []bucketStep{
	{"5m", 5 * time.Minute},
	{"15m", 15 * time.Minute},
	{"30m", 30 * time.Minute},
	{"1h", time.Hour},
	{"2h", 2 * time.Hour},
	{"6h", 6 * time.Hour},
	{"12h", 12 * time.Hour},
	{"1d", 24 * time.Hour},
	{"7d", 7 * 24 * time.Hour},
}

func ResolveBucket(granularity string, span time.Duration) (time.Duration, error) {
	auto := granularity == "" || granularity == BucketAuto
	for _, step := range bucketLadder {
		if granularity == step.name || auto && step.d >= span/targetBuckets {
			return step.d, nil
		}
	}
	if auto {
		return bucketLadder[len(bucketLadder)-1].d, nil
	}
	return 0, fmt.Errorf("invalid granularity %q", granularity)
}

// BucketGranularities 返回受支持的档位名（升序），供文档与前端下拉使用。
func BucketGranularities() []string {
	names := make([]string, 0, len(bucketLadder))
	for _, s := range bucketLadder {
		names = append(names, s.name)
	}
	return names
}

// Percentile 计算最近秩分位（nearest-rank）。
//
// 定义：idx = floor((n-1)*p)，**非插值**。这与 dashboard 原实现一致，
// 前端需在 UI 上注明，否则与直觉的"线性插值分位"结果不同会被当成 bug。
// 入参必须是已升序排序的切片；空切片返回 0。
func Percentile(sorted []float64, p float64) float64 {
	n := len(sorted)
	if n == 0 {
		return 0
	}
	p = min(1, max(0, p))
	return sorted[int(float64(n-1)*p)]
}

// SortFloats 原地升序排序，便于在聚合中统一用法（避免各处重复 sort.Float64s）。
func SortFloats(v []float64) { sort.Float64s(v) }

type ErrorClass struct {
	Type string `json:"type"` // 人类可读类别
	Code string `json:"code"` // 稳定代码，供前端分组与稳定映射，不受文案变化影响
}

// errorRawLimit 保留在归类结果中的原始错误文本长度上限。
const errorRawLimit = 500

// statusClass 把可精确解析的 HTTP 状态码映射到类别。
// 仅列出有独立运维含义的码；其余 4xx/5xx 走区间兜底。
var statusClass = map[int]ErrorClass{
	400: {Type: "请求无效", Code: "400"},
	401: {Type: "鉴权失败", Code: "401"},
	402: {Type: "余额不足", Code: "402"},
	403: {Type: "无权限", Code: "403"},
	404: {Type: "上游未找到", Code: "404"},
	408: {Type: "超时", Code: "timeout"},
	429: {Type: "限流", Code: "429"},
}

// textRule 是无法解析状态码时的正文特征规则。
type textRule struct {
	class    ErrorClass
	patterns []string
}

// textRules **有序**，首个命中者胜出，顺序即优先级。
//
// 顺序上"超时"必须排在"网络错误"之前：Go 的拨号超时错误形如
// `dial tcp 1.2.3.4:443: i/o timeout`，同时含两类特征，而归因为超时对运维更有用。
//
// "客户端断开"必须排在"重试耗尽"之前：cancel 会让 BalanceChat 提前收尾，
// 错误文本里可能同时带着 "All retry failed" 外壳，但根因是对端先跑了——
// 归成"重试耗尽"会让人误以为上游有问题。
var textRules = []textRule{
	{class: ErrorClass{Type: "超时", Code: "timeout"}, patterns: []string{"deadline exceeded", "timeout", "timed out"}},
	{class: ErrorClass{Type: "客户端断开", Code: "client-cancel"}, patterns: []string{"context canceled", "context cancelled", "canceled by client"}},
	{class: ErrorClass{Type: "上游业务错误", Code: "upstream-body"}, patterns: []string{"matched provider error sample"}},
	{class: ErrorClass{Type: "重试耗尽", Code: "exhausted"}, patterns: []string{"all retry failed"}},
	{class: ErrorClass{Type: "网络错误", Code: "network"}, patterns: []string{
		"dial tcp", "connection refused", "connection reset", "no such host",
		"broken pipe", "eof",
	}},
}

func ParseStatusCode(raw string) (int, bool) {
	s, ok := strings.CutPrefix(strings.TrimSpace(raw), "status:")
	if !ok {
		return 0, false
	}
	s = strings.TrimLeft(s, " \t\n\r\f")
	if len(s) < 3 {
		return 0, false
	}
	d0, d1, d2 := s[0], s[1], s[2]
	if d0 < '0' || d0 > '9' || d1 < '0' || d1 > '9' || d2 < '0' || d2 > '9' {
		return 0, false
	}
	if len(s) > 3 && s[3] >= '0' && s[3] <= '9' {
		return 0, false
	}
	return int(d0-'0')*100 + int(d1-'0')*10 + int(d2-'0'), true
}

// ClassifyError 归类一条错误文本，并返回截断后的样本。
//
// 优先级：可精确解析的 HTTP 状态码 > 正文特征规则 > 其他。
// 先解状态码是因为 `status: <code>` 是结构化且确定的；在自由文本里子串匹配
// 数字（如 dashboard 原实现匹配 "402"）会误命中 trace ID、token 数等无关数字。
func ClassifyError(raw string) (ErrorClass, string) {
	sample := Truncate(raw, errorRawLimit)

	if code, ok := ParseStatusCode(raw); ok {
		if c, hit := statusClass[code]; hit {
			return c, sample
		}
		if code >= 500 {
			return ErrorClass{"上游 5xx", "5xx"}, sample
		}
		if code >= 400 {
			return ErrorClass{"上游 4xx", "4xx"}, sample
		}
	}

	lower := strings.ToLower(raw)
	for _, rule := range textRules {
		for _, p := range rule.patterns {
			if strings.Contains(lower, p) {
				return rule.class, sample
			}
		}
	}
	return ErrorClass{"其他错误", "other"}, sample
}

// Truncate 按 rune 截断字符串并追加省略号；max <= 0 时返回空串。
// 按 rune 而非字节截断，避免把多字节字符切成无效 UTF-8。
func Truncate(s string, max int) string {
	if max <= 0 {
		return ""
	}
	if len(s) <= max {
		return s
	}
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max]) + "…"
}

const tokensPerMillion = 1e6

// Cost 计算单条日志的费用（单位由 Currency 决定）。
//
// 口径：非缓存输入 × input_price + 缓存读 × cache_read_price + 输出 × output_price，
// 均按每百万 token 计价。三档单价是**请求时的快照**，已随行落库，无需 join 关联表。
func Cost(l models.ChatLog) float64 {
	return logCost(&l)
}

func logCost(l *models.ChatLog) float64 {
	nonCached := max(0, l.PromptTokens-l.PromptTokensDetails.CachedTokens)
	return (float64(nonCached)*l.InputPrice +
		float64(l.PromptTokensDetails.CachedTokens)*l.CacheReadPrice +
		float64(l.CompletionTokens)*l.OutputPrice) / tokensPerMillion
}

// StatsFilter 是聚合的筛选条件。多值字段为空表示不筛选。
type StatsFilter struct {
	From        time.Time
	To          time.Time
	Providers   []string
	Models      []string
	Names       []string
	Statuses    []string
	KeyIDs      []uint
	UserAgents  []string
	Granularity string
}

// match 判断单条日志是否落在筛选窗口内。窗口为左闭右开 [From, To)。
func (f *StatsFilter) match(l *models.ChatLog) bool {
	return (f.From.IsZero() || !l.CreatedAt.Before(f.From)) &&
		(f.To.IsZero() || l.CreatedAt.Before(f.To)) &&
		matchesAny(f.Statuses, l.Status) &&
		matchesAny(f.Providers, l.ProviderName) &&
		matchesAny(f.Models, l.ProviderModel) &&
		matchesAny(f.Names, l.Name) &&
		matchesAny(f.UserAgents, l.UserAgent) &&
		matchesAny(f.KeyIDs, l.AuthKeyID)
}

func matchesAny[T comparable](allowed []T, value T) bool {
	return len(allowed) == 0 || slices.Contains(allowed, value)
}

type KPI struct {
	Total            int64   `json:"total"`
	Success          int64   `json:"success"`
	Failed           int64   `json:"failed"`
	Running          int64   `json:"running"`
	Finished         int64   `json:"finished"` // success + failed
	SuccessRate      float64 `json:"successRate"`
	PromptTokens     int64   `json:"promptTokens"`
	CompletionTokens int64   `json:"completionTokens"`
	TotalTokens      int64   `json:"totalTokens"`
	CachedTokens     int64   `json:"cachedTokens"`
	CacheHitRate     float64 `json:"cacheHitRate"`
	Cost             float64 `json:"cost"`
	Currency         string  `json:"currency"`
	// MixedCurrency 为 true 表示同一窗口出现多个不同的非空币种（含非零未知币种），
	// 或空币种但 Cost != 0 的行与非空币种同窗。为兼容旧客户端，Currency 仍保留
	// 首个非空币种、Cost 仍保留既有相加结果；二者此时不代表真实总价，UI/导出应据
	// 本标记忽略混币成本。
	MixedCurrency bool  `json:"mixedCurrency"`
	TotalRetries  int64 `json:"totalRetries"`
	// AvgRetries 是"平均每请求重试次数"，**不是比率**。
	AvgRetries float64 `json:"avgRetries"`
}

// TrendPoint 是时间序列的一个桶。
type TrendPoint struct {
	Ts              int64   `json:"ts"` // 桶起点，Unix 毫秒
	Total           int64   `json:"total"`
	Success         int64   `json:"success"`
	Error           int64   `json:"error"`
	Running         int64   `json:"running"`
	Tokens          int64   `json:"tokens"`
	Prompt          int64   `json:"prompt"`
	Completion      int64   `json:"completion"`
	Cached          int64   `json:"cached"`
	Cost            float64 `json:"cost"`
	AvgTps          float64 `json:"avgTps"`
	AvgFirstChunkMs float64 `json:"avgFirstChunkMs"`
}

// GroupStat 是单个分组的统计。
type GroupStat struct {
	Name string `json:"name"`
	// Model / Provider 只在联合维度填写，**按内容命名**：Provider 一律装
	// 提供商名；Model 装模型一侧——byModelProvider 里是请求名（历史契约），
	// byProviderModel 里是上游模型名。其余维度留空。
	Model           string  `json:"model,omitempty"`
	Provider        string  `json:"provider,omitempty"`
	Total           int64   `json:"total"`
	Success         int64   `json:"success"`
	Error           int64   `json:"error"`
	Running         int64   `json:"running"`
	SuccessRate     float64 `json:"successRate"`
	Prompt          int64   `json:"prompt"`
	Completion      int64   `json:"completion"`
	TotalTokens     int64   `json:"totalTokens"`
	Cached          int64   `json:"cached"`
	CacheHitRate    float64 `json:"cacheHitRate"`
	AvgTps          float64 `json:"avgTps"`
	MaxTps          float64 `json:"maxTps"`
	AvgFirstChunkMs float64 `json:"avgFirstChunkMs"`
	P95FirstChunkMs float64 `json:"p95FirstChunkMs"`
	AvgProxyMs      float64 `json:"avgProxyMs"`
	Retries         int64   `json:"retries"`
	Cost            float64 `json:"cost"`
}

// ErrorSample 是一条可点击的错误样本。
type ErrorSample struct {
	ID        uint   `json:"id"`
	CreatedAt int64  `json:"createdAt"`
	Error     string `json:"error"`
}

// ErrorGroup 是按类别聚拢的错误。
type ErrorGroup struct {
	Type      string        `json:"type"`
	Code      string        `json:"code"`
	Count     int64         `json:"count"`
	Providers []CountItem   `json:"providers"`
	Models    []CountItem   `json:"models"`
	Samples   []ErrorSample `json:"samples"`
}

// CountItem 是"名称 + 计数"对。
type CountItem struct {
	Name  string `json:"name"`
	Count int64  `json:"count"`
}

// Histogram 是预分箱的样本分布：counts[i] 统计落在 [edges[i], edges[i+1]) 的样本，
// 末桶兑底 ≥ 末边界；边界随响应下发，前端不再自持常量。
type Histogram struct {
	Edges  []float64 `json:"edges"`
	Counts []int64   `json:"counts"`
	Total  int64     `json:"total"`
}

// LatencyStat 是一组延迟分布。
type LatencyStat struct {
	P50 float64 `json:"p50"`
	P90 float64 `json:"p90"`
	P95 float64 `json:"p95"`
	P99 float64 `json:"p99"`
	Avg float64 `json:"avg"`
	Max float64 `json:"max"`
	// 只在 firstChunk 上填充；tps/proxy 只需要分位数
	Histogram *Histogram `json:"histogram,omitempty"`
}

// LogRow 是排行榜里的一行。
type LogRow struct {
	ID        uint  `json:"id"`
	CreatedAt int64 `json:"createdAt"`
	// Model 是上游模型名（provider_model），与 byModel 同一口径；
	// RequestName 是客户端请求体里写的名字，两者可能不同。
	Model           string  `json:"model"`
	RequestName     string  `json:"requestName,omitempty"`
	Provider        string  `json:"provider"`
	KeyName         string  `json:"keyName"`
	Tps             float64 `json:"tps"`
	FirstChunkMs    float64 `json:"firstChunkMs"`
	CompletionToken int64   `json:"completionTokens"`
	PromptToken     int64   `json:"promptTokens"`
	Error           string  `json:"error,omitempty"`
	Retry           int     `json:"retry"`
}

// StatsResult 是聚合输出的完整结果。
type StatsResult struct {
	GeneratedAt int64        `json:"generatedAt"`
	BucketMs    int64        `json:"bucketMs"`
	Truncated   bool         `json:"truncated"`
	Range       RangeInfo    `json:"range"`
	KPI         KPI          `json:"kpi"`
	Trend       []TrendPoint `json:"trend"`
	ByModel     []GroupStat  `json:"byModel"`
	ByProvider  []GroupStat  `json:"byProvider"`
	// ByModelProvider 是请求名×提供商的联合分布（字段名沿用 JSON 契约）。
	ByModelProvider []GroupStat `json:"byModelProvider"`
	// ByProviderModel 是提供商×上游模型的联合分布（JSON 字段名沿用契约）。
	ByProviderModel []GroupStat      `json:"byProviderModel"`
	ByKey           []GroupStat      `json:"byKey"`
	ByName          []GroupStat      `json:"byName"`
	ByUserAgent     []GroupStat      `json:"byUa"`
	Errors          []ErrorGroup     `json:"errors"`
	ErrorTrend      []TrendPoint     `json:"errorTrend"`
	Latency         LatencyBreakdown `json:"latency"`
	TopTps          []LogRow         `json:"topTps"`
	Slowest         []LogRow         `json:"slowest"`
	RecentError     []LogRow         `json:"recentErrors"`
}

// RangeInfo 是本次聚合实际覆盖的时间范围。
type RangeInfo struct {
	From int64 `json:"from"`
	To   int64 `json:"to"`
}

// unixMilliOrZero 把零值时间表示为 0 而非 time.Time{}.UnixMilli() 的巨负值，
// 避免未指定范围时前端拿到无意义的数字。
func unixMilliOrZero(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return t.UnixMilli()
}

// LatencyBreakdown 汇总各类延迟。
type LatencyBreakdown struct {
	FirstChunk LatencyStat `json:"firstChunk"`
	Tps        LatencyStat `json:"tps"`
	Proxy      LatencyStat `json:"proxyMs"`
}

// 排行榜与错误样本的容量上限。
const (
	leaderboardLimit = 10
	maxErrorSamples  = 3
	topGroupLimit    = 5 // 每个错误类别的"受影响供应商/模型"条数上限，与 dashboard 一致
)

// Aggregate 对一批日志做完整聚合。纯函数，无 IO。
//
// 关键口径：
//   - 成功率分母 = success + failed，**排除 running**（在途请求不应拉低成功率）
//   - 缓存命中率 = cached / prompt（prompt 为 0 时为 0）
//   - 分组内延迟分位用最近秩法（Percentile）
//   - 每个分组与时间序列的时间字段统一用**毫秒**，纳秒按 1e6 换算
//   - 分组维度与筛选是同一口径：byModel 按 provider_model（上游模型名），
//     byName 按 name（请求名），筛选也按各自的列精确匹配。点分组名下钻
//     才会回到「恰好这个组」的行，否则名字与上游 id 不同就筛出 0 行。
func Aggregate(logs []models.ChatLog, f StatsFilter) StatsResult {
	bucket, _ := ResolveBucket(f.Granularity, f.To.Sub(f.From))
	return AggregateWithBucket(logs, f, bucket)
}

// AggregateWithBucket 与 Aggregate 相同，但显式指定分桶宽度，
// 便于测试与复用（调用方已解析过档位时避免重复解析）。
func AggregateWithBucket(logs []models.ChatLog, f StatsFilter, bucket time.Duration) StatsResult {
	a := newStatsAccumulator(f, bucket)
	for i := range logs {
		a.add(&logs[i])
	}
	return a.result(StatsFilter{}, false)
}

type statsAccumulator struct {
	filter                                   StatsFilter
	bucket                                   time.Duration
	generatedAt                              int64
	total                                    TrendPoint
	retries                                  int64
	currency                                 string
	mixed, costWithoutCurrency               bool
	first, tps, proxy                        *latencyDigest
	buckets                                  map[int64]*TrendPoint
	byModel, byProvider, byName, byKey, byUA groupAcc
	byModelProvider, byProviderModel         groupAcc
	errors                                   map[string]*ErrorGroup
	top, slow, recent                        leaderTopK
}

func newStatsAccumulator(f StatsFilter, bucket time.Duration) *statsAccumulator {
	return &statsAccumulator{
		filter:      f,
		bucket:      bucket,
		generatedAt: time.Now().UnixMilli(),
		first:       newLatencyDigest(true),
		tps:         newLatencyDigest(false),
		proxy:       newLatencyDigest(false),
		buckets:     make(map[int64]*TrendPoint),
		errors:      make(map[string]*ErrorGroup),
	}
}

type statsRow struct {
	*models.ChatLog
	cost, firstMs, proxyMs float64
}

func (p *TrendPoint) count(l statsRow) {
	p.Total++
	switch l.Status {
	case consts.StatusSuccess:
		p.Success++
	case consts.StatusError:
		p.Error++
	case consts.StatusRunning:
		p.Running++
	}
	p.Prompt += l.PromptTokens
	p.Completion += l.CompletionTokens
	p.Tokens += l.TotalTokens
	p.Cached += l.PromptTokensDetails.CachedTokens
	p.Cost += l.cost
}

func (a *statsAccumulator) add(l *models.ChatLog) {
	if !a.filter.match(l) {
		return
	}
	row := statsRow{l, logCost(l), durationToMs(l.FirstChunkTime), durationToMs(l.ProxyTime)}
	a.total.count(row)
	a.retries += int64(l.Retry)
	if l.Currency == "" {
		a.costWithoutCurrency = a.costWithoutCurrency || row.cost != 0
	} else {
		a.currency = cmp.Or(a.currency, l.Currency)
		a.mixed = a.mixed || l.Currency != a.currency
	}

	ts := bucketStart(l.CreatedAt, a.bucket).UnixMilli()
	p := a.buckets[ts]
	if p == nil {
		p = &TrendPoint{Ts: ts}
		a.buckets[ts] = p
	}
	p.count(row)
	p.AvgTps += l.Tps
	p.AvgFirstChunkMs += row.firstMs

	keyName := keyLabel(l.AuthKeyID)
	a.byModel.item(l.ProviderModel).add(row)
	a.byProvider.item(l.ProviderName).add(row)
	a.byModelProvider.joint(l.Name, l.ProviderName).add(row)
	a.byProviderModel.joint(l.ProviderModel, l.ProviderName).add(row)
	a.byName.item(l.Name).add(row)
	a.byKey.item(keyName).add(row)
	a.byUA.item(l.UserAgent).add(row)

	entry := LogRow{
		ID:              l.ID,
		CreatedAt:       l.CreatedAt.UnixMilli(),
		Model:           l.ProviderModel,
		RequestName:     l.Name,
		Provider:        l.ProviderName,
		KeyName:         keyName,
		Tps:             l.Tps,
		FirstChunkMs:    row.firstMs,
		CompletionToken: l.CompletionTokens,
		PromptToken:     l.PromptTokens,
		Error:           l.Error,
		Retry:           l.Retry,
	}
	switch l.Status {
	case consts.StatusSuccess:
		a.first.add(row.firstMs / 1000)
		a.tps.add(l.Tps)
		a.proxy.add(row.proxyMs)
		a.top.add(entry, l.Tps)
		a.slow.add(entry, row.firstMs)
	case consts.StatusError:
		a.recent.add(entry, float64(entry.CreatedAt))
		class, sample := ClassifyError(l.Error)
		g := a.errors[class.Code]
		if g == nil {
			g = &ErrorGroup{Type: class.Type, Code: class.Code}
			a.errors[class.Code] = g
		}
		g.Count++
		g.Providers = bump(g.Providers, l.ProviderName)
		g.Models = bump(g.Models, l.ProviderModel)
		if len(g.Samples) < maxErrorSamples {
			g.Samples = append(g.Samples, ErrorSample{ID: l.ID, CreatedAt: entry.CreatedAt, Error: sample})
		}
	}
}

func (a *statsAccumulator) result(window StatsFilter, truncated bool) StatsResult {
	t := a.total
	res := StatsResult{
		GeneratedAt: a.generatedAt,
		BucketMs:    a.bucket.Milliseconds(),
		Range:       RangeInfo{From: unixMilliOrZero(a.filter.From), To: unixMilliOrZero(a.filter.To)},
		Truncated:   truncated,
		KPI: KPI{
			Total: t.Total, Success: t.Success, Failed: t.Error, Running: t.Running,
			Finished:     t.Success + t.Error,
			SuccessRate:  ratio(t.Success, t.Success+t.Error) * 100,
			PromptTokens: t.Prompt, CompletionTokens: t.Completion, TotalTokens: t.Tokens,
			CachedTokens: t.Cached, CacheHitRate: ratio(t.Cached, t.Prompt) * 100,
			Cost: t.Cost, Currency: a.currency,
			MixedCurrency: a.mixed || a.costWithoutCurrency && a.currency != "",
			TotalRetries:  a.retries, AvgRetries: ratio(a.retries, t.Total),
		},
		ByModel:         a.byModel.result(),
		ByProvider:      a.byProvider.result(),
		ByModelProvider: a.byModelProvider.result(),
		ByProviderModel: a.byProviderModel.result(),
		ByKey:           a.byKey.result(),
		ByName:          a.byName.result(),
		ByUserAgent:     a.byUA.result(),
		Latency:         LatencyBreakdown{FirstChunk: a.first.result(), Tps: a.tps.result(), Proxy: a.proxy.result()},
		TopTps:          a.top.result(),
		Slowest:         a.slow.result(),
		RecentError:     a.recent.result(),
		Errors:          make([]ErrorGroup, 0, len(a.errors)),
		Trend:           make([]TrendPoint, 0, len(a.buckets)),
		ErrorTrend:      []TrendPoint{},
	}
	for _, g := range a.errors {
		g.Providers = topN(g.Providers, topGroupLimit)
		g.Models = topN(g.Models, topGroupLimit)
		res.Errors = append(res.Errors, *g)
	}
	sort.Slice(res.Errors, func(i, j int) bool {
		x, y := &res.Errors[i], &res.Errors[j]
		return rankedBefore(x.Count, x.Code, y.Count, y.Code)
	})
	for _, p := range a.buckets {
		p.AvgTps /= float64(p.Total)
		p.AvgFirstChunkMs /= float64(p.Total)
		res.Trend = append(res.Trend, *p)
	}
	sort.Slice(res.Trend, func(i, j int) bool { return res.Trend[i].Ts < res.Trend[j].Ts })
	for _, p := range res.Trend {
		if p.Error > 0 {
			res.ErrorTrend = append(res.ErrorTrend, TrendPoint{Ts: p.Ts, Error: p.Error})
		}
	}
	fillTrendWindow(&res, window)
	return res
}

// leaderEntry 记录行的原始到达序号 seq，分数并列时保持与全量稳定排序一致的
// “先到者在前”次序。
type leaderEntry struct {
	row   LogRow
	score float64
	seq   int
}

// leaderWorse 分数低者差；并列分时后到者差（与全量稳定排序的并列语义一致）。
func leaderWorse(a, b leaderEntry) bool {
	if a.score != b.score {
		return a.score < b.score
	}
	return a.seq > b.seq
}

type leaderHeap []leaderEntry

func (h leaderHeap) Len() int           { return len(h) }
func (h leaderHeap) Less(i, j int) bool { return leaderWorse(h[i], h[j]) }
func (h leaderHeap) Swap(i, j int)      { h[i], h[j] = h[j], h[i] }
func (h *leaderHeap) Push(x any)        { *h = append(*h, x.(leaderEntry)) }
func (h *leaderHeap) Pop() any {
	last := len(*h) - 1
	x := (*h)[last]
	*h = (*h)[:last]
	return x
}

type leaderTopK struct {
	heap leaderHeap
	seq  int
}

func (k *leaderTopK) add(row LogRow, score float64) {
	k.seq++
	e := leaderEntry{row: row, score: score, seq: k.seq}
	if len(k.heap) < leaderboardLimit {
		k.heap = append(k.heap, e)
		heap.Fix(&k.heap, len(k.heap)-1)
		return
	}
	if leaderWorse(k.heap[0], e) {
		k.heap[0] = e
		heap.Fix(&k.heap, 0)
	}
}

// result 分数降序、并列分按 seq 升序；只在聚合收尾调用一次，可原地排序。
func (k *leaderTopK) result() []LogRow {
	entries := k.heap
	sort.SliceStable(entries, func(i, j int) bool {
		return leaderWorse(entries[j], entries[i])
	})
	out := make([]LogRow, len(entries))
	for i := range entries {
		out[i] = entries[i].row
	}
	return out
}

func durationToMs(d time.Duration) float64 {
	return float64(d) / float64(time.Millisecond)
}

// bucketStart 返回 ts 所在桶的起点。
func bucketStart(ts time.Time, bucket time.Duration) time.Time {
	if bucket <= 0 {
		return ts
	}
	return ts.Truncate(bucket)
}

// normalizeTrendSeries 保证时间序列在 [start, end] 之间连续补齐空桶。
//
// 补齐是刻意的：折线图上跳过空桶会让人误读为"那段时间没有请求"与
// "那段时间数据缺失"是同一件事；补齐为 0 后语义统一为"没有请求"。
//
// start/end 为 0 表示该端不设边界，此时以观测到的首尾为界。任一端都会扩到
// 与观测区间的**并集**：窗口来自查询参数，不该在这里假设它一定盖得住数据。
// 漏掉真实数据点比多补几个空桶严重得多。
func normalizeTrendSeries(points []TrendPoint, bucket time.Duration, start, end int64) []TrendPoint {
	stepMs := bucket.Milliseconds()
	if len(points) == 0 || stepMs <= 0 {
		return points
	}

	first, last := points[0].Ts, points[len(points)-1].Ts
	if start != 0 && start < first {
		first -= (first - start) / stepMs * stepMs
	}
	if end != 0 && end > last {
		last += (end - last) / stepMs * stepMs
	}
	if len(points) == 1 && first == last {
		return points
	}

	out := make([]TrendPoint, (last-first)/stepMs+1)
	for i := range out {
		out[i].Ts = first + int64(i)*stepMs
	}
	for _, p := range points {
		if p.Ts >= first && p.Ts <= last && (p.Ts-first)%stepMs == 0 {
			out[(p.Ts-first)/stepMs] = p
		}
	}
	return out
}

// keyLabel 把 AuthKeyID 转成展示名。0 代表管理台 TOKEN 直连，其余由调用方补名。
func keyLabel(id uint) string {
	if id == 0 {
		return "admin"
	}
	return strconv.FormatUint(uint64(id), 10)
}

// groupAcc 是分组的累加器。
type groupAcc struct {
	items      map[string]*groupItem
	jointCache map[[2]string]*groupItem
}

// reservoirP95K 分组 P95 的采样容量：高基数分组（ua/joint）在 20 万行窗口下
// 原实现要存 ~5-11MB 样本，采样后每组最多 K*8B。
const reservoirP95K = 1024

const reservoirLazyCap = 16

// splitMix64 是蓄水池采样用的确定性 PRNG。
type splitMix64 struct{ state uint64 }

func (s *splitMix64) next() uint64 {
	s.state += 0x9e3779b97f4a7c15
	z := s.state
	z = (z ^ (z >> 30)) * 0xbf58476d1ce4e5b9
	z = (z ^ (z >> 27)) * 0x94d049bb133111eb
	return z ^ (z >> 31)
}

func (s *splitMix64) intn(n int) int {
	return int((s.next() >> 32) * uint64(n) >> 32)
}

// reservoirP95 是分组 P95 的有界采样器（Vitter R 蓄水池）。样本数 ≤ K 时与全量
// 计算逐位一致；随机数由组键播种，同一份输入结果可复现。
type reservoirP95 struct {
	seen   int
	sample []float64
	rng    splitMix64
}

func newReservoirP95(key string) reservoirP95 {
	h := fnv.New64a()
	h.Write([]byte(key))
	return reservoirP95{rng: splitMix64{state: h.Sum64()}}
}

func (r *reservoirP95) add(v float64) {
	r.seen++
	if len(r.sample) < reservoirP95K {
		if len(r.sample) == cap(r.sample) {
			r.growSample()
		}
		r.sample = append(r.sample, v)
		return
	}
	if j := r.rng.intn(r.seen); j < reservoirP95K {
		r.sample[j] = v
	}
}

// growSample 按需扩到 reservoirLazyCap 以内的小容量，超过后一次扩到 K。
func (r *reservoirP95) growSample() {
	n := max(1, cap(r.sample)*4)
	if n > reservoirLazyCap {
		n = reservoirP95K
	}
	next := make([]float64, len(r.sample), n)
	copy(next, r.sample)
	r.sample = next
}

// percentile 无样本时返回 0（与 Percentile 空入参行为一致）。
func (r *reservoirP95) percentile(p float64) float64 {
	SortFloats(r.sample)
	return Percentile(r.sample, p)
}

type groupItem struct {
	TrendPoint
	model, provider  string
	retries          int64
	maxTps, proxySum float64
	p95Samples       reservoirP95
}

func (a *groupAcc) item(name string) *groupItem {
	name = cmp.Or(name, "-")
	if a.items == nil {
		a.items = make(map[string]*groupItem)
	}
	it := a.items[name]
	if it == nil {
		it = &groupItem{p95Samples: newReservoirP95(name)}
		a.items[name] = it
	}
	return it
}

func (a *groupAcc) joint(model, provider string) *groupItem {
	key := [2]string{cmp.Or(model, "-"), cmp.Or(provider, "-")}
	it := a.jointCache[key]
	if it == nil {
		if a.jointCache == nil {
			a.jointCache = make(map[[2]string]*groupItem)
		}
		it = a.item(key[0] + " · " + key[1])
		a.jointCache[key] = it
	}
	it.model, it.provider = key[0], key[1]
	return it
}

func (it *groupItem) add(l statsRow) {
	it.count(l)
	it.retries += int64(l.Retry)
	if l.Tps > it.maxTps {
		it.maxTps = l.Tps
	}
	if l.Status == consts.StatusSuccess {
		it.AvgTps += l.Tps
		it.AvgFirstChunkMs += l.firstMs
		it.p95Samples.add(l.firstMs)
		it.proxySum += l.proxyMs
	}
}

func (a *groupAcc) result() []GroupStat {
	out := make([]GroupStat, 0, len(a.items))
	for name, it := range a.items {
		s := GroupStat{
			Name: name, Model: it.model, Provider: it.provider,
			Total: it.Total, Success: it.Success, Error: it.Error, Running: it.Running,
			Prompt: it.Prompt, Completion: it.Completion, TotalTokens: it.Tokens, Cached: it.Cached,
			Retries: it.retries, Cost: it.Cost, MaxTps: it.maxTps,
			P95FirstChunkMs: it.p95Samples.percentile(0.95),
		}
		s.updateRates()
		if n := float64(it.Success); n > 0 {
			s.AvgTps = it.AvgTps / n
			s.AvgFirstChunkMs = it.AvgFirstChunkMs / n
			s.AvgProxyMs = it.proxySum / n
		}
		out = append(out, s)
	}
	sortGroupStats(out)
	return out
}

func (s *GroupStat) updateRates() {
	s.SuccessRate = ratio(s.Success, s.Success+s.Error) * 100
	s.CacheHitRate = ratio(s.Cached, s.Prompt) * 100
}

func rankedBefore(count int64, name string, otherCount int64, otherName string) bool {
	return count > otherCount || count == otherCount && name < otherName
}

func sortGroupStats(groups []GroupStat) {
	sort.Slice(groups, func(i, j int) bool {
		return rankedBefore(groups[i].Total, groups[i].Name, groups[j].Total, groups[j].Name)
	})
}

// bump 在 CountItem 列表中加一。
func bump(items []CountItem, name string) []CountItem {
	name = cmp.Or(name, "-")
	for i := range items {
		if items[i].Name == name {
			items[i].Count++
			return items
		}
	}
	return append(items, CountItem{Name: name, Count: 1})
}

// topN 取计数最高的 n 项（同数量按名称稳定排序）。
func topN(items []CountItem, n int) []CountItem {
	sort.SliceStable(items, func(i, j int) bool {
		return rankedBefore(items[i].Count, items[i].Name, items[j].Count, items[j].Name)
	})
	return head(items, n)
}

// head 取前 n 项。nil 入参返回非 nil 空切片。
//
// "非 nil" 是刻意的：这些切片会直接序列化给前端，nil 会变成 JSON `null`，
// 迫使前端对每个集合都做空值判断；统一为 `[]` 可以让前端只判断长度。
func head[T any](s []T, n int) []T {
	if s == nil {
		return []T{}
	}
	if len(s) > n {
		return slices.Clone(s[:n])
	}
	return s
}

// firstChunkHistogramEdges 首包直方图的桶边界（秒），与原 webui 前端分桶一致。
var firstChunkHistogramEdges = []float64{0, 0.5, 1, 2, 3, 5, 8, 10, 15, 20, 30, 60}

// ratio 返回 a/b；b <= 0 时返回 0（避免前端拿到 NaN/Inf）。
func ratio(a, b int64) float64 {
	if b <= 0 {
		return 0
	}
	return float64(a) / float64(b)
}

var histogramCount = len(firstChunkHistogramEdges)

type latencyDigest struct {
	res  reservoirP95
	sum  float64
	max  float64
	hist []int64
}

func newLatencyDigest(withHistogram bool) *latencyDigest {
	d := &latencyDigest{res: newReservoirP95("kpi-latency")}
	if withHistogram {
		d.hist = make([]int64, histogramCount)
	}
	return d
}

// add 计入一个样本 v（v ≥ 0）。
func (d *latencyDigest) add(v float64) {
	d.res.add(v)
	d.sum += v
	if d.res.seen == 1 || v > d.max {
		d.max = v
	}
	if d.hist != nil {
		d.hist[histogramBucket(v)]++
	}
}

// histogramBucket 把首包秒数映射到直方图桶。
func histogramBucket(s float64) int {
	for j := 0; j < histogramCount-1; j++ {
		if s >= firstChunkHistogramEdges[j] && s < firstChunkHistogramEdges[j+1] {
			return j
		}
	}
	return histogramCount - 1
}

func (d *latencyDigest) result() LatencyStat {
	sample := d.res.sample
	SortFloats(sample)
	stat := LatencyStat{
		P50: Percentile(sample, 0.50),
		P90: Percentile(sample, 0.90),
		P95: Percentile(sample, 0.95),
		P99: Percentile(sample, 0.99),
		Max: d.max,
	}
	if d.res.seen > 0 {
		stat.Avg = d.sum / float64(d.res.seen)
	}
	if d.hist != nil {
		stat.Histogram = &Histogram{
			Edges:  firstChunkHistogramEdges,
			Counts: d.hist,
			Total:  int64(d.res.seen),
		}
	}
	return stat
}

var StatsScanLimit = 200_000

func whereStatsIn[T string | uint](q *gorm.DB, column string, values []T) *gorm.DB {
	if len(values) == 0 {
		return q
	}
	return q.Where(column+" IN ?", values)
}

func statsLogsQuery(tx *gorm.DB, f StatsFilter) *gorm.DB {
	q := tx.Model(&models.ChatLog{})

	if !f.From.IsZero() {
		q = q.Where("created_at >= ?", f.From)
	}
	if !f.To.IsZero() {
		q = q.Where("created_at < ?", f.To)
	}
	q = whereStatsIn(q, "status", f.Statuses)
	q = whereStatsIn(q, "auth_key_id", f.KeyIDs)
	q = whereStatsIn(q, "provider_name", f.Providers)
	q = whereStatsIn(q, "provider_model", f.Models)
	q = whereStatsIn(q, "name", f.Names)
	q = whereStatsIn(q, "user_agent", f.UserAgents)
	return q.Order("created_at DESC").Limit(StatsScanLimit + 1)
}

// LoadChatLogs 按筛选条件把日志读成完整切片（走 GORM 的 Find）。
func LoadChatLogs(ctx context.Context, f StatsFilter) ([]models.ChatLog, bool, error) {
	var logs []models.ChatLog
	if err := statsLogsQuery(models.DB.WithContext(ctx), f).Find(&logs).Error; err != nil {
		return nil, false, err
	}
	if len(logs) > StatsScanLimit {
		return logs[:StatsScanLimit], true, nil
	}
	return logs, false, nil
}

const maxTrendFill = 10_000

func fillTrendWindow(res *StatsResult, f StatsFilter) {
	bucket := time.Duration(res.BucketMs) * time.Millisecond
	var start, end int64
	if bucket > 0 && !res.Truncated && !f.From.IsZero() && !f.To.IsZero() && len(res.Trend) > 0 {
		start = bucketStart(f.From, bucket).UnixMilli()
		end = bucketStart(f.To.Add(-time.Nanosecond), bucket).UnixMilli()
		if end < start {
			start, end = 0, 0
		} else if (end-start)/res.BucketMs >= maxTrendFill {
			start = end - (maxTrendFill-1)*res.BucketMs
		}
	}
	res.Trend = normalizeTrendSeries(res.Trend, bucket, start, end)
	res.ErrorTrend = normalizeTrendSeries(res.ErrorTrend, bucket, start, end)
}

// resolveKeyGroups 把 ByKey 分组的裸 ID 换成 AuthKey 名称，并**按名称合并**。
func resolveKeyGroups(ctx context.Context, res *StatsResult) {
	ids := make([]uint, 0, len(res.ByKey))
	for _, g := range res.ByKey {
		if g.Name == "admin" || g.Name == "-" {
			continue
		}
		if id, err := strconv.ParseUint(g.Name, 10, 64); err == nil {
			ids = append(ids, uint(id))
		}
	}
	if len(ids) == 0 {
		return
	}

	byID := map[uint]string{}
	var keys []models.AuthKey
	if err := models.DB.WithContext(ctx).
		Select("id", "name").
		Where("id IN ?", ids).
		Find(&keys).Error; err == nil {
		for _, k := range keys {
			if name := strings.TrimSpace(k.Name); name != "" {
				byID[k.ID] = name
			}
		}
	}
	merged := make([]GroupStat, 0, len(res.ByKey))
	index := map[string]int{}
	for _, g := range res.ByKey {
		if id, err := strconv.ParseUint(g.Name, 10, 64); err == nil {
			g.Name = cmp.Or(byID[uint(id)], g.Name)
		}
		if at, ok := index[g.Name]; ok {
			merged[at] = mergeGroupStats(merged[at], g)
			continue
		}
		index[g.Name] = len(merged)
		merged = append(merged, g)
	}
	sortGroupStats(merged)
	res.ByKey = merged
}

// P95 无法精确合并：它由原始样本的最近秩算出，合并后需要全部样本才能重算，
// 而分组里只留了分位值。此处取两者较大值作为**上界**，宁可略保守也不谎报。
func mergeGroupStats(a, b GroupStat) GroupStat {
	aSuccess := a.Success

	a.Total += b.Total
	a.Success += b.Success
	a.Error += b.Error
	a.Running += b.Running
	a.Prompt += b.Prompt
	a.Completion += b.Completion
	a.TotalTokens += b.TotalTokens
	a.Cached += b.Cached
	a.Retries += b.Retries
	a.Cost += b.Cost

	a.updateRates()

	a.AvgTps = weightedMean(a.AvgTps, aSuccess, b.AvgTps, b.Success)
	a.AvgFirstChunkMs = weightedMean(a.AvgFirstChunkMs, aSuccess, b.AvgFirstChunkMs, b.Success)
	a.AvgProxyMs = weightedMean(a.AvgProxyMs, aSuccess, b.AvgProxyMs, b.Success)

	if b.MaxTps > a.MaxTps {
		a.MaxTps = b.MaxTps
	}
	if b.P95FirstChunkMs > a.P95FirstChunkMs {
		a.P95FirstChunkMs = b.P95FirstChunkMs
	}
	return a
}

// weightedMean 按计数加权平均。两组计数都为 0 时返回 0 而非 NaN。
func weightedMean(a float64, aCount int64, b float64, bCount int64) float64 {
	total := aCount + bCount
	if total <= 0 {
		return 0
	}
	return (a*float64(aCount) + b*float64(bCount)) / float64(total)
}

package service

import (
	"encoding/json"
	"fmt"
	"math"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/atopos31/llmio/consts"
	"github.com/atopos31/llmio/models"
	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
)

func useStatsDB(t *testing.T, filename string, model any) {
	t.Helper()
	path := filepath.Join(t.TempDir(), filename)
	db, err := gorm.Open(sqlite.Open(path), &gorm.Config{})
	requireNoError(t, err)
	t.Cleanup(func() {
		if sqlDB, err := db.DB(); err == nil {
			_ = sqlDB.Close()
		}
	})
	requireNoError(t, db.AutoMigrate(model))
	prev := models.DB
	models.DB = db
	t.Cleanup(func() { models.DB = prev })
}

func setupStatsDB(t *testing.T) {
	t.Helper()
	useStatsDB(t, "stats.db", &models.ChatLog{})
}

func statsBaseTime() time.Time {
	return time.Date(2026, 9, 29, 10, 0, 0, 0, time.UTC)
}

func requireStat[T any](t *testing.T, field string, got, want T) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("%s：期望 %#v，实得 %#v", field, want, got)
	}
}

func requireStatNear(t *testing.T, field string, got, want, tolerance float64) {
	t.Helper()
	if diff := math.Abs(got - want); math.IsNaN(diff) || diff > tolerance {
		t.Fatalf("%s：期望 %v（容差 %g），实得 %v", field, want, tolerance, got)
	}
}

func logAt(id uint, ts time.Time, status string) models.ChatLog {
	return models.ChatLog{
		ID:            id,
		CreatedAt:     ts,
		Status:        status,
		Name:          "gpt-4o",
		ProviderName:  "prov-a",
		ProviderModel: "gpt-4o-2024",
		Currency:      "CNY",
	}
}

func TestResolveBucket(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		granularity string
		span, want  time.Duration
	}{
		{BucketAuto, time.Minute, 5 * time.Minute},
		{"", time.Minute, 5 * time.Minute},
		{"auto", time.Hour, 5 * time.Minute},
		{"auto", 30 * 24 * time.Hour, 12 * time.Hour},
		{"auto", 365 * 24 * time.Hour, 7 * 24 * time.Hour},
		{"auto", 600 * 24 * time.Hour, 7 * 24 * time.Hour},
		{"auto", 0, 5 * time.Minute},
	} {
		got, err := ResolveBucket(tc.granularity, tc.span)
		requireNoError(t, err)
		requireStat(t, tc.granularity+tc.span.String(), got, tc.want)
	}
	for _, name := range []string{"3m", "1y"} {
		if _, err := ResolveBucket(name, time.Hour); err == nil {
			t.Errorf("应拒绝档位 %q", name)
		}
	}
}

func TestBucketLadderIsSingleSourceOfTruth(t *testing.T) {
	t.Parallel()
	expected := map[string]time.Duration{
		"5m":  5 * time.Minute,
		"15m": 15 * time.Minute,
		"30m": 30 * time.Minute,
		"1h":  time.Hour,
		"2h":  2 * time.Hour,
		"6h":  6 * time.Hour,
		"12h": 12 * time.Hour,
		"1d":  24 * time.Hour,
		"7d":  7 * 24 * time.Hour,
	}
	names := BucketGranularities()
	requireStat(t, "档位数量", len(names), len(bucketLadder))
	for i, s := range bucketLadder {
		requireStat(t, "阶梯名称", names[i], s.name)
		got, err := ResolveBucket(s.name, time.Hour)
		requireNoError(t, err)
		requireStat(t, s.name, got, s.d)
		requireStat(t, s.name, got, expected[s.name])
		delete(expected, s.name)
		if i > 0 && bucketLadder[i-1].d >= s.d {
			t.Fatalf("阶梯未严格升序：%v", bucketLadder)
		}
	}
	requireStat(t, "缺失档位", len(expected), 0)
}

func TestPercentile(t *testing.T) {
	t.Parallel()
	sorted := []float64{1, 2, 3, 4, 5, 6, 7, 8, 9, 10}

	requireStat(t, "空切片", Percentile(nil, 0.5), 0)
	requireStat(t, "单项", Percentile([]float64{42}, 0.5), 42)
	for _, tc := range []struct{ p, want float64 }{
		{-1, 1},
		{0, 1},
		{1, 10},
		{2, 10},
		{0.50, 5},
		{0.90, 9},
		{0.95, 9},
		{0.99, 9},
	} {
		requireStat(t, fmt.Sprint(tc.p), Percentile(sorted, tc.p), tc.want)
	}
}

func TestSortFloats(t *testing.T) {
	t.Parallel()
	v := []float64{3, 1, 2}
	SortFloats(v)
	requireStat(t, "升序", v, []float64{1, 2, 3})
}

func TestParseStatusCode(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		in     string
		want   int
		wantOK bool
	}{
		{name: "标准前缀", in: `status: 429, body: {}`, want: 429, wantOK: true},
		{name: "无逗号", in: `status: 500`, want: 500, wantOK: true},
		{name: "多余空格", in: `status:    402, body: {}`, want: 402, wantOK: true},
		{name: "前导空白", in: `  status: 401, body: {}`, want: 401, wantOK: true},
		{name: "更多位数不匹配（只取 3 位锚定）", in: `status: 5000`, wantOK: false},
		{name: "非行首不匹配", in: `upstream said status: 500`, wantOK: false},
		{name: "JSON body 不误命中", in: `status: 200, body: {"status":500}`, want: 200, wantOK: true},
		{name: "纯文本无状态码", in: `All retry failed, trace ID: abc`, wantOK: false},
		{name: "空串", in: ``, wantOK: false},
		{name: "只有 status 无数字", in: `status: abc`, wantOK: false},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := ParseStatusCode(tc.in)
			requireStat(t, "状态码有效", ok, tc.wantOK)
			requireStat(t, "状态码", got, tc.want)
		})
	}
}

func TestClassifyError(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name     string
		in       string
		wantCode string
		wantType string
	}{
		{name: "402 余额不足", in: `status: 402, body: {"error":"Insufficient Balance"}`, wantCode: "402", wantType: "余额不足"},
		{name: "429 限流", in: `status: 429, body: rate limited`, wantCode: "429", wantType: "限流"},
		{name: "401 鉴权", in: `status: 401, body: unauthorized`, wantCode: "401", wantType: "鉴权失败"},
		{name: "403 无权限", in: `status: 403, body: forbidden`, wantCode: "403", wantType: "无权限"},
		{name: "404 未找到", in: `status: 404, body: not found`, wantCode: "404", wantType: "上游未找到"},
		{name: "400 请求无效", in: `status: 400, body: bad`, wantCode: "400", wantType: "请求无效"},
		{name: "408 超时", in: `status: 408, body: request timeout`, wantCode: "timeout", wantType: "超时"},
		{name: "500 上游 5xx", in: `status: 500, body: boom`, wantCode: "5xx", wantType: "上游 5xx"},
		{name: "502 上游 5xx", in: `status: 502, body: bad gateway`, wantCode: "5xx", wantType: "上游 5xx"},
		{name: "503 上游 5xx", in: `status: 503, body: unavailable`, wantCode: "5xx", wantType: "上游 5xx"},
		{name: "504 上游 5xx", in: `status: 504, body: timeout`, wantCode: "5xx", wantType: "上游 5xx"},
		{name: "未列出的 5xx 走区间兜底", in: `status: 599, body: weird`, wantCode: "5xx", wantType: "上游 5xx"},
		{name: "未列出的 4xx 走区间兜底", in: `status: 418, body: teapot`, wantCode: "4xx", wantType: "上游 4xx"},
		{name: "200 且正文命中业务错误样本", in: `status: 200, body: response matched provider error sample "x"`, wantCode: "upstream-body", wantType: "上游业务错误"},
		{name: "200 且无正文特征归其他", in: `status: 200, body: fine`, wantCode: "other", wantType: "其他错误"},
		{name: "重试耗尽", in: `All retry failed, trace ID: abc123`, wantCode: "exhausted", wantType: "重试耗尽"},
		{name: "业务错误样本", in: `response matched provider error sample "quota"`, wantCode: "upstream-body", wantType: "上游业务错误"},
		{name: "超时", in: `context deadline exceeded`, wantCode: "timeout", wantType: "超时"},
		{name: "客户端断开（裸 cancel）", in: `context canceled`, wantCode: "client-cancel", wantType: "客户端断开"},
		{name: "客户端断开（英式拼写）", in: `context cancelled`, wantCode: "client-cancel", wantType: "客户端断开"},
		{name: "客户端断开压过重试耗尽外壳", in: `All retry failed: context canceled, trace ID: abc123`, wantCode: "client-cancel", wantType: "客户端断开"},
		{name: "客户端断开（P2 新文案）", in: `[response_stream] canceled by client or intermediary proxy`, wantCode: "client-cancel", wantType: "客户端断开"},
		{name: "超时不被断开规则抢走", in: `context deadline exceeded while awaiting headers`, wantCode: "timeout", wantType: "超时"},
		{name: "超时（timed out）", in: `request timed out`, wantCode: "timeout", wantType: "超时"},
		{name: "超时（timeout 通用）", in: `i/o timeout`, wantCode: "timeout", wantType: "超时"},
		{name: "拨号超时优先归超时", in: `dial tcp 1.2.3.4:443: i/o timeout`, wantCode: "timeout", wantType: "超时"},
		{name: "网络-连接被拒", in: `dial tcp: connection refused`, wantCode: "network", wantType: "网络错误"},
		{name: "网络-连接重置", in: `read: connection reset by peer`, wantCode: "network", wantType: "网络错误"},
		{name: "网络-DNS", in: `dial tcp: lookup api.example.com: no such host`, wantCode: "network", wantType: "网络错误"},
		{name: "网络-断管", in: `write: broken pipe`, wantCode: "network", wantType: "网络错误"},
		{name: "网络-EOF", in: `unexpected EOF`, wantCode: "network", wantType: "网络错误"},
		{name: "网络-裸 EOF", in: `EOF`, wantCode: "network", wantType: "网络错误"},
		{name: "完全无特征归其他", in: `something inexplicable happened`, wantCode: "other", wantType: "其他错误"},
		{name: "空串归其他", in: ``, wantCode: "other", wantType: "其他错误"},
		{name: "错误文本大写也命中", in: `CONTEXT DEADLINE EXCEEDED`, wantCode: "timeout", wantType: "超时"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			class, sample := ClassifyError(tc.in)
			requireStat(t, "分类", class, ErrorClass{tc.wantType, tc.wantCode})
			requireStat(t, "原文", sample, tc.in)
		})
	}
}

func TestClassifyErrorTruncatesSample(t *testing.T) {
	t.Parallel()
	big := strings.Repeat("x", 800)
	class, sample := ClassifyError(`status: 500, body: ` + big)
	requireStat(t, "错误码", class.Code, "5xx")
	requireStat(t, "截断后长度", len([]rune(sample)), errorRawLimit+1)
	requireStat(t, "省略号", strings.HasSuffix(sample, "…"), true)
}

func TestTruncate(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		in   string
		max  int
		want string
	}{
		{name: "max<=0 返回空", in: "abcdef", max: 0, want: ""},
		{name: "max 为负返回空", in: "abcdef", max: -5, want: ""},
		{name: "短于上限原样返回", in: "abc", max: 10, want: "abc"},
		{name: "恰好等于上限原样返回", in: "abcde", max: 5, want: "abcde"},
		{name: "超过上限截断并加省略号", in: "abcdefg", max: 5, want: "abcde…"},
		{name: "多字节字符按 rune 截断", in: "中文测试内容", max: 3, want: "中文测…"},
		{name: "空串", in: "", max: 5, want: ""},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			requireStat(t, "Truncate", Truncate(tc.in, tc.max), tc.want)
		})
	}
}

func TestCost(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                                    string
		prompt, cached, completion              int64
		inputPrice, cacheReadPrice, outputPrice float64
		want                                    float64
	}{
		{"三档分别计价", 1_000_000, 200_000, 500_000, 2, 0.5, 4, 3.7},
		{"无缓存读", 1_000_000, 0, 1_000_000, 1, 1, 1, 2},
		{"缓存超过输入", 100_000, 200_000, 0, 100, 1, 0, 0.2},
		{"全零", 0, 0, 0, 0, 0, 0, 0},
		{"负数单价", 1_000_000, 0, 0, -1, 0, 0, -1},
	} {
		var l models.ChatLog
		l.PromptTokens = tc.prompt
		l.CompletionTokens = tc.completion
		l.PromptTokensDetails.CachedTokens = tc.cached
		l.InputPrice = tc.inputPrice
		l.CacheReadPrice = tc.cacheReadPrice
		l.OutputPrice = tc.outputPrice
		requireStatNear(t, tc.name, Cost(l), tc.want, 1e-9)
	}
}

func TestStatsFilterMatch(t *testing.T) {
	t.Parallel()
	base := time.Date(2026, 9, 29, 12, 0, 0, 0, time.UTC)
	log := logAt(1, base, consts.StatusSuccess)
	log.UserAgent = "claude-cli/1.0"
	log.AuthKeyID = 7

	tests := []struct {
		name string
		f    StatsFilter
		want bool
	}{
		{name: "空筛选全通过", f: StatsFilter{}, want: true},
		{name: "From 之前被排除", f: StatsFilter{From: base.Add(time.Second)}, want: false},
		{name: "恰在 From 上保留", f: StatsFilter{From: base}, want: true},
		{name: "恰在 To 上排除", f: StatsFilter{To: base}, want: false},
		{name: "To 之后被排除", f: StatsFilter{To: base.Add(-time.Second)}, want: false},
		{name: "落在窗口内保留", f: StatsFilter{From: base.Add(-time.Hour), To: base.Add(time.Hour)}, want: true},
		{name: "状态命中", f: StatsFilter{Statuses: []string{consts.StatusSuccess}}, want: true},
		{name: "状态多值其一命中", f: StatsFilter{Statuses: []string{consts.StatusError, consts.StatusSuccess}}, want: true},
		{name: "状态未命中", f: StatsFilter{Statuses: []string{consts.StatusError}}, want: false},
		{name: "状态不做子串匹配", f: StatsFilter{Statuses: []string{"succ"}}, want: false},
		{name: "供应商精确命中", f: StatsFilter{Providers: []string{"prov-a"}}, want: true},
		{name: "供应商多值其一命中", f: StatsFilter{Providers: []string{"zzz", "prov-a"}}, want: true},
		{name: "供应商前缀不再命中", f: StatsFilter{Providers: []string{"prov"}}, want: false},
		{name: "供应商未命中", f: StatsFilter{Providers: []string{"other"}}, want: false},
		{name: "模型精确命中", f: StatsFilter{Models: []string{"gpt-4o-2024"}}, want: true},
		{name: "模型前缀不再命中", f: StatsFilter{Models: []string{"gpt-4o"}}, want: false},
		{name: "模型同名不同后缀不命中", f: StatsFilter{Models: []string{"gpt-4o-mini"}}, want: false},
		{name: "模型未命中", f: StatsFilter{Models: []string{"claude"}}, want: false},
		{name: "请求名精确命中", f: StatsFilter{Names: []string{"gpt-4o"}}, want: true},
		{name: "请求名前缀不再命中", f: StatsFilter{Names: []string{"gpt"}}, want: false},
		{name: "请求名未命中", f: StatsFilter{Names: []string{"llama"}}, want: false},
		{name: "UA 精确命中", f: StatsFilter{UserAgents: []string{"claude-cli/1.0"}}, want: true},
		{name: "UA 前缀不再命中", f: StatsFilter{UserAgents: []string{"claude"}}, want: false},
		{name: "UA 未命中", f: StatsFilter{UserAgents: []string{"curl"}}, want: false},
		{name: "KeyID 命中", f: StatsFilter{KeyIDs: []uint{7}}, want: true},
		{name: "KeyID 多值其一命中", f: StatsFilter{KeyIDs: []uint{1, 7}}, want: true},
		{name: "KeyID 未命中", f: StatsFilter{KeyIDs: []uint{99}}, want: false},
		{name: "KeyID 为 0 时未命中非 0 日志", f: StatsFilter{KeyIDs: []uint{0}}, want: false},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			requireStat(t, tc.name, tc.f.match(&log), tc.want)
		})
	}
}

func TestStatsFilterMatchAdminKeyID(t *testing.T) {
	t.Parallel()
	l := logAt(1, time.Now(), consts.StatusSuccess)
	l.AuthKeyID = 0
	if !(&StatsFilter{KeyIDs: []uint{0}}).match(&l) {
		t.Fatal("KeyID 0（admin）应可被显式选中")
	}
}

func TestContainsExact(t *testing.T) {
	t.Parallel()
	values := []string{"a", "b"}
	requireStat(t, "命中", matchesAny(values, "b"), true)
	requireStat(t, "子串", matchesAny(values, "ab"), false)
	requireStat(t, "前缀", matchesAny([]string{"gpt"}, "gpt-4o"), false)
	requireStat(t, "空集合不包含元素", slices.Contains([]string(nil), "a"), false)
	requireStat(t, "未指定时不筛选", matchesAny(nil, "a"), true)
}

func hourlyStats(logs ...models.ChatLog) StatsResult {
	return AggregateWithBucket(logs, StatsFilter{}, time.Hour)
}

func TestAggregateKPI(t *testing.T) {
	t.Parallel()
	base := statsBaseTime()
	mk := func(status string, prompt, cached, completion int64, retry int, cur string) models.ChatLog {
		l := logAt(1, base, status)
		l.PromptTokens = prompt
		l.CompletionTokens = completion
		l.TotalTokens = prompt + completion
		l.PromptTokensDetails = models.PromptTokensDetails{CachedTokens: cached}
		l.Retry = retry
		l.Currency = cur
		return l
	}

	logs := []models.ChatLog{
		mk(consts.StatusSuccess, 100, 40, 50, 0, ""),
		mk(consts.StatusSuccess, 200, 10, 100, 1, "CNY"),
		mk(consts.StatusError, 300, 0, 60, 2, "CNY"),
		mk(consts.StatusRunning, 400, 100, 0, 0, "CNY"),
		mk("weird", 50, 0, 0, 0, "CNY"),
	}

	kpi := hourlyStats(logs...).KPI
	requireStat(t, "Total", kpi.Total, 5)
	requireStat(t, "Success", kpi.Success, 2)
	requireStat(t, "Failed", kpi.Failed, 1)
	requireStat(t, "Running", kpi.Running, 1)
	requireStat(t, "Finished", kpi.Finished, 3)
	requireStatNear(t, "SuccessRate（按已完成请求）", kpi.SuccessRate, 2.0/3.0*100, 1e-9)
	requireStat(t, "PromptTokens", kpi.PromptTokens, 1050)
	requireStat(t, "CompletionTokens", kpi.CompletionTokens, 210)
	requireStat(t, "CachedTokens", kpi.CachedTokens, 150)
	requireStatNear(t, "CacheHitRate", kpi.CacheHitRate, 150.0/1050.0*100, 1e-9)
	requireStat(t, "TotalRetries", kpi.TotalRetries, 3)
	requireStat(t, "首个非空 Currency", kpi.Currency, "CNY")
}

func TestAggregateMixedCurrency(t *testing.T) {
	t.Parallel()
	base := statsBaseTime()
	mk := func(id uint, cur string, priced bool) models.ChatLog {
		l := logAt(id, base.Add(time.Duration(id)*time.Hour), consts.StatusSuccess)
		l.Currency = cur
		l.Name = fmt.Sprintf("alias-%d", id)
		l.ProviderName = fmt.Sprintf("prov-%d", id%2)
		l.ProviderModel = fmt.Sprintf("model-%d", id%2)
		l.UserAgent = fmt.Sprintf("ua-%d", id%2)
		l.AuthKeyID = id % 2
		if priced {
			l.PromptTokens = 1000
			l.CompletionTokens = 200
			l.TotalTokens = 1200
			l.PromptTokensDetails = models.PromptTokensDetails{CachedTokens: 100}
			l.InputPrice = 3
			l.CacheReadPrice = 0.3
			l.OutputPrice = 15
			l.Tps = 12
			l.FirstChunkTime = 150 * time.Millisecond
		}
		return l
	}

	cases := []struct {
		name         string
		logs         []models.ChatLog
		wantMixed    bool
		wantCurrency string
	}{
		{"全空零成本", []models.ChatLog{mk(1, "", false), mk(2, "", false)}, false, ""},
		{"全空但有非零成本仍不混币且 Currency 为空", []models.ChatLog{mk(1, "", true), mk(2, "", false)}, false, ""},
		{"空串零成本不影响同币种判断", []models.ChatLog{mk(1, "", false), mk(2, "CNY", true)}, false, "CNY"},
		{"同一非空币种不混币", []models.ChatLog{mk(1, "CNY", true), mk(2, "CNY", true)}, false, "CNY"},
		{"空串非零成本在前遇 CNY 标记混币", []models.ChatLog{mk(1, "", true), mk(2, "CNY", true)}, true, "CNY"},
		{"USD 在前遇空串非零成本标记混币", []models.ChatLog{mk(1, "USD", true), mk(2, "", true)}, true, "USD"},
		{"不同已知币种标记混币", []models.ChatLog{mk(1, "CNY", true), mk(2, "USD", true), mk(3, "CNY", true)}, true, "CNY"},
		{"未知非零币种与已知混用标记混币", []models.ChatLog{mk(1, "CNY", true), mk(2, "JPY", true)}, true, "CNY"},
		{"单一未知非零币种不混币", []models.ChatLog{mk(1, "JPY", true), mk(2, "JPY", true)}, false, "JPY"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res := hourlyStats(tc.logs...)
			requireStat(t, "MixedCurrency", res.KPI.MixedCurrency, tc.wantMixed)
			requireStat(t, "Currency", res.KPI.Currency, tc.wantCurrency)
			var wantCost float64
			for _, l := range tc.logs {
				wantCost += Cost(l)
			}
			requireStatNear(t, "KPI.Cost 应保留既有数值", res.KPI.Cost, wantCost, 1e-12)

			refLogs := append([]models.ChatLog(nil), tc.logs...)
			for i := range refLogs {
				refLogs[i].Currency = tc.wantCurrency
			}
			ref := hourlyStats(refLogs...)
			if ref.KPI.MixedCurrency {
				t.Fatalf("参考样本不应标记混币：%+v", ref.KPI)
			}
			res.GeneratedAt = 0
			ref.GeneratedAt = 0
			res.KPI.MixedCurrency = false
			if !reflect.DeepEqual(res, ref) {
				t.Fatalf("除 mixedCurrency 外字段不得变化\nres=%+v\nref=%+v", res, ref)
			}
		})
	}
}

func TestKPIMixedCurrencyJSONTag(t *testing.T) {
	t.Parallel()
	b, err := json.Marshal(KPI{MixedCurrency: true})
	requireNoError(t, err)
	if !strings.Contains(string(b), `"mixedCurrency":true`) {
		t.Fatalf("KPI JSON 应包含 mixedCurrency 字段：%s", b)
	}
}

func TestAggregateSuccessRateZeroDenominator(t *testing.T) {
	t.Parallel()
	logs := []models.ChatLog{
		logAt(1, time.Now(), consts.StatusRunning),
		logAt(2, time.Now(), consts.StatusRunning),
	}
	res := hourlyStats(logs...)

	requireStat(t, "Finished", res.KPI.Finished, 0)
	requireStat(t, "无已完成请求时的成功率", res.KPI.SuccessRate, 0)
	requireStat(t, "无输入时的缓存命中率", res.KPI.CacheHitRate, 0)
	requireStat(t, "平均重试次数", res.KPI.AvgRetries, 0)
}

func TestAggregateEmptyInput(t *testing.T) {
	t.Parallel()
	res := hourlyStats()

	requireStat(t, "总数", res.KPI.Total, 0)
	requireStat(t, "趋势", res.Trend, []TrendPoint{})
	requireStat(t, "错误趋势", res.ErrorTrend, []TrendPoint{})
	requireStat(t, "错误", res.Errors, []ErrorGroup{})
	for _, groups := range [][]GroupStat{res.ByModel, res.ByProvider, res.ByModelProvider, res.ByProviderModel, res.ByKey, res.ByName, res.ByUserAgent} {
		requireStat(t, "分组", groups, []GroupStat{})
	}
	for _, board := range [][]LogRow{res.TopTps, res.Slowest, res.RecentError} {
		requireStat(t, "排行榜", board, []LogRow{})
	}
	requireStat(t, "空首包", res.Latency.FirstChunk, LatencyStat{Histogram: &Histogram{
		Edges: firstChunkHistogramEdges, Counts: make([]int64, len(firstChunkHistogramEdges)),
	}})
	requireStat(t, "空 TPS", res.Latency.Tps, LatencyStat{})
	requireStat(t, "空代理", res.Latency.Proxy, LatencyStat{})
	requireStat(t, "桶宽", res.BucketMs, time.Hour.Milliseconds())
}

func TestAggregateTrendBuckets(t *testing.T) {
	t.Parallel()
	base := statsBaseTime()
	mk := func(offset time.Duration, status string, tokens int64, tps float64, fc time.Duration) models.ChatLog {
		l := logAt(1, base.Add(offset), status)
		l.TotalTokens = tokens
		l.PromptTokens = tokens / 2
		l.CompletionTokens = tokens - l.PromptTokens
		l.Tps = tps
		l.FirstChunkTime = fc
		return l
	}

	logs := []models.ChatLog{
		mk(0, consts.StatusSuccess, 100, 10, 100*time.Millisecond),
		mk(time.Minute, consts.StatusError, 50, 0, 0),
		mk(2*time.Hour+2*time.Minute, consts.StatusSuccess, 200, 20, 300*time.Millisecond),
	}

	res := hourlyStats(logs...)

	requireHourlyTotals(t, res.Trend, base.UnixMilli(), 2, 0, 1)
	first := res.Trend[0]
	requireStat(t, "桶 1 成功数", first.Success, 1)
	requireStat(t, "桶 1 失败数", first.Error, 1)
	requireStat(t, "桶 1 Tokens", first.Tokens, 150)
	requireStat(t, "桶 1 Prompt", first.Prompt, 75)
	requireStat(t, "桶 1 Completion", first.Completion, 75)
	requireStat(t, "桶 1 缓存读", first.Cached, 0)
	requireStatNear(t, "桶 1 平均 TPS (10+0)/2", first.AvgTps, 5, 1e-9)
	requireStatNear(t, "桶 1 平均首包 (100+0)/2 ms", first.AvgFirstChunkMs, 50, 1e-9)
	requireStat(t, "空桶 Tokens", res.Trend[1].Tokens, 0)
	requireStat(t, "空桶 Cost", res.Trend[1].Cost, 0)
	requireStat(t, "桶 3 成功数", res.Trend[2].Success, 1)
}

func TestAggregateTrendCostPinnedByThreeTierPricing(t *testing.T) {
	t.Parallel()
	base := statsBaseTime()
	l := logAt(1, base, consts.StatusSuccess)
	l.PromptTokens = 1000
	l.PromptTokensDetails = models.PromptTokensDetails{CachedTokens: 400}
	l.CompletionTokens = 200
	l.InputPrice = 3
	l.CacheReadPrice = 0.3
	l.OutputPrice = 15

	res := AggregateWithBucket([]models.ChatLog{l}, StatsFilter{}, time.Hour)
	if len(res.Trend) != 1 {
		t.Fatalf("应只有 1 个桶，实得 %d", len(res.Trend))
	}
	want := (600*3 + 400*0.3 + 200*15) / 1e6 // = 0.00522
	requireStatNear(t, "桶 Cost（三档计价）", res.Trend[0].Cost, want, 1e-12)
	if res.KPI.Currency != "CNY" {
		t.Fatalf("KPI.Currency 应为 CNY，实得 %q", res.KPI.Currency)
	}
}

func TestAggregateGroupsSortedByTotalThenName(t *testing.T) {
	t.Parallel()
	base := time.Now()
	mk := func(name, provider string, status string) models.ChatLog {
		l := logAt(1, base, status)
		l.Name = name
		l.ProviderName = provider
		l.PromptTokens = 100
		l.CompletionTokens = 20
		l.TotalTokens = 120
		l.PromptTokensDetails = models.PromptTokensDetails{CachedTokens: 10}
		l.Tps = 5
		l.FirstChunkTime = 200 * time.Millisecond
		l.ProxyTime = 400 * time.Millisecond
		return l
	}

	logs := []models.ChatLog{
		mk("beta", "p1", consts.StatusSuccess),
		mk("beta", "p1", consts.StatusError),
		mk("alpha", "p2", consts.StatusSuccess),
		mk("alpha", "p2", consts.StatusSuccess),
		mk("gamma", "p3", consts.StatusRunning),
	}

	res := hourlyStats(logs...)

	requireStat(t, "分组数", len(res.ByName), 3)
	for i, name := range []string{"alpha", "beta", "gamma"} {
		requireStat(t, "分组顺序", res.ByName[i].Name, name)
	}
	requireStat(t, "alpha", res.ByName[0], GroupStat{
		Name: "alpha", Total: 2, Success: 2, SuccessRate: 100,
		Prompt: 200, Completion: 40, TotalTokens: 240, Cached: 20, CacheHitRate: 10,
		AvgTps: 5, MaxTps: 5, AvgFirstChunkMs: 200, P95FirstChunkMs: 200, AvgProxyMs: 400,
	})
	requireStat(t, "beta.SuccessRate", res.ByName[1].SuccessRate, 50)
	requireStat(t, "gamma", res.ByName[2], GroupStat{
		Name: "gamma", Total: 1, Running: 1, Prompt: 100, Completion: 20,
		TotalTokens: 120, Cached: 10, CacheHitRate: 10, MaxTps: 5,
	})
}

func requireGroupTotals(t *testing.T, dimension string, groups []GroupStat, want map[string]int64) {
	t.Helper()
	got := make(map[string]int64, len(groups))
	for _, g := range groups {
		got[g.Name] = g.Total
	}
	if len(groups) != len(want) || !reflect.DeepEqual(got, want) {
		t.Fatalf("%s 分组期望 %v，实得 %+v", dimension, want, groups)
	}
}

func requireJointGroup(t *testing.T, groups []GroupStat, model, provider string) GroupStat {
	t.Helper()
	for _, g := range groups {
		if g.Model == model && g.Provider == provider {
			return g
		}
	}
	t.Fatalf("缺少 %s × %s：%+v", model, provider, groups)
	return GroupStat{}
}

func TestAggregateByNameProvider(t *testing.T) {
	t.Parallel()
	base := time.Now()
	mk := func(name, provider string, tps float64, fc time.Duration) models.ChatLog {
		l := logAt(1, base, consts.StatusSuccess)
		l.Name, l.ProviderModel, l.ProviderName = name, name+"-v1", provider
		l.Tps = tps
		l.FirstChunkTime = fc
		return l
	}

	logs := []models.ChatLog{
		mk("claude", "快上游", 40, 300*time.Millisecond),
		mk("claude", "快上游", 60, 500*time.Millisecond),
		mk("claude", "慢上游", 10, 3*time.Second),
		mk("gpt", "快上游", 5, time.Second),
	}
	res := hourlyStats(logs...)
	joint := res.ByModelProvider
	requireStat(t, "联合分组数", len(joint), 3)
	fast := requireJointGroup(t, joint, "claude", "快上游")
	requireStat(t, "请求名 · 提供商", fast.Name, "claude · 快上游")
	requireStat(t, "claude×快上游 请求数", fast.Total, 2)
	requireStat(t, "claude×快上游 平均 TPS", fast.AvgTps, 50)
	slow := requireJointGroup(t, joint, "claude", "慢上游")
	requireStat(t, "claude×慢上游 请求数", slow.Total, 1)
	requireStat(t, "claude×慢上游 平均 TPS", slow.AvgTps, 10)
	requireGroupTotals(t, "byName", res.ByName, map[string]int64{"claude": 3, "gpt": 1})
	requireGroupTotals(t, "byProvider", res.ByProvider, map[string]int64{"快上游": 3, "慢上游": 1})

	logs[0].ProviderModel = "claude-sonnet-4"
	logs[1].ProviderModel = "claude-sonnet-4-5"
	reRouted := AggregateWithBucket(logs[:2], StatsFilter{}, time.Hour)
	requireGroupTotals(t, "同一请求名下的不同上游模型", reRouted.ByModelProvider, map[string]int64{"claude · 快上游": 2})
}

func TestAggregateByProviderModel(t *testing.T) {
	t.Parallel()
	base := time.Now()
	mk := func(providerModel, provider string, total int64) models.ChatLog {
		l := logAt(1, base, consts.StatusSuccess)
		l.ProviderModel, l.ProviderName = providerModel, provider
		l.TotalTokens = total
		l.PromptTokens = total
		return l
	}

	logs := []models.ChatLog{
		mk("gpt-4o", "openai", 10),
		mk("gpt-4o-mini", "openai", 20),
		mk("claude-sonnet", "anthropic", 40),
		mk("claude-sonnet", "proxy-a", 80),
	}
	res := hourlyStats(logs...)

	requireStat(t, "模型供应商分组数", len(res.ByProviderModel), 4)
	joint := requireJointGroup(t, res.ByProviderModel, "claude-sonnet", "anthropic")
	requireStat(t, "上游模型 · 提供商", joint.Name, "claude-sonnet · anthropic")
	requireStat(t, "claude-sonnet×anthropic 请求数", joint.Total, 1)
	requireStat(t, "claude-sonnet×anthropic tokens", joint.TotalTokens, 40)
	proxy := requireJointGroup(t, res.ByProviderModel, "claude-sonnet", "proxy-a")
	requireStat(t, "claude-sonnet×proxy-a tokens", proxy.TotalTokens, 80)

	sumByModel := map[string]int64{}
	sumByProvider := map[string]int64{}
	for _, g := range res.ByProviderModel {
		sumByModel[g.Model] += g.TotalTokens
		sumByProvider[g.Provider] += g.TotalTokens
	}
	for _, tc := range []struct {
		name   string
		groups []GroupStat
		joint  map[string]int64
	}{
		{"byModel", res.ByModel, sumByModel},
		{"byProvider", res.ByProvider, sumByProvider},
	} {
		sums := map[string]int64{}
		for _, g := range tc.groups {
			sums[g.Name] += g.TotalTokens
		}
		requireStat(t, tc.name, tc.joint, sums)
	}
	blank := hourlyStats(mk("m1", "", 5))
	requireStat(t, "空供应商", len(blank.ByProviderModel), 1)
	requireJointGroup(t, blank.ByProviderModel, "m1", "-")
}

func TestAggregateByModelUsesProviderModel(t *testing.T) {
	t.Parallel()
	mk := func(name, providerModel string) models.ChatLog {
		l := logAt(1, time.Now(), consts.StatusSuccess)
		l.Name, l.ProviderModel = name, providerModel
		return l
	}
	logs := []models.ChatLog{
		mk("chat", "gpt-4o"),
		mk("chat", "gpt-4o-mini"),
		mk("chat", "claude-sonnet"),
	}
	res := hourlyStats(logs...)

	requireGroupTotals(t, "按上游模型名（前缀同名不能合并）", res.ByModel, map[string]int64{
		"gpt-4o":        1,
		"gpt-4o-mini":   1,
		"claude-sonnet": 1,
	})
	requireGroupTotals(t, "按请求名", res.ByName, map[string]int64{"chat": 3})

	drill := AggregateWithBucket(logs, StatsFilter{Models: []string{"gpt-4o"}}, time.Hour)
	requireGroupTotals(t, "按模型下钻", drill.ByModel, map[string]int64{"gpt-4o": 1})
	byName := AggregateWithBucket(logs, StatsFilter{Names: []string{"chat"}}, time.Hour)
	requireStat(t, "按请求名下钻", byName.KPI.Total, 3)
	wrong := AggregateWithBucket(logs, StatsFilter{Models: []string{"chat"}}, time.Hour)
	requireStat(t, "按模型下钻", wrong.KPI.Total, 0)
}

func TestAggregateModelProviderFieldsOnlyOnJoint(t *testing.T) {
	t.Parallel()
	res := hourlyStats(logAt(1, time.Now(), consts.StatusSuccess))
	requireStat(t, "联合分组数", len(res.ByModelProvider), 1)
	requireJointGroup(t, res.ByModelProvider, "gpt-4o", "prov-a")
	for _, groups := range [][]GroupStat{res.ByModel, res.ByProvider} {
		requireStat(t, "分组数", len(groups), 1)
		requireJointGroup(t, groups, "", "")
	}
}

func TestAggregateJointLabelDashesEmptyParts(t *testing.T) {
	t.Parallel()
	var logs []models.ChatLog
	for _, tc := range []struct{ name, provider string }{
		{"", "p"},
		{"m", ""},
		{"", ""},
	} {
		l := logAt(1, statsBaseTime(), consts.StatusSuccess)
		l.Name, l.ProviderName, l.ProviderModel = tc.name, tc.provider, tc.name+"-v1"
		logs = append(logs, l)
	}
	requireGroupTotals(t, "空名联合分组", hourlyStats(logs...).ByModelProvider, map[string]int64{
		"- · p": 1,
		"m · -": 1,
		"- · -": 1,
	})
	blank := hourlyStats(logs[2])
	for _, g := range [][]GroupStat{blank.ByName, blank.ByProvider, blank.ByUserAgent} {
		requireGroupTotals(t, "空名称", g, map[string]int64{"-": 1})
	}
}

func TestAggregateByKeyLabels(t *testing.T) {
	t.Parallel()
	a := logAt(1, time.Now(), consts.StatusSuccess)
	a.AuthKeyID = 0 // admin
	b := logAt(2, time.Now(), consts.StatusSuccess)
	b.AuthKeyID = 42

	res := AggregateWithBucket([]models.ChatLog{a, b}, StatsFilter{}, time.Hour)

	requireGroupTotals(t, "AuthKeyID 0 和 42", res.ByKey, map[string]int64{"admin": 1, "42": 1})
}

func TestAggregateErrors(t *testing.T) {
	t.Parallel()
	base := statsBaseTime()
	mkErr := func(id uint, ts time.Time, provider, name, errText string) models.ChatLog {
		l := logAt(id, ts, consts.StatusError)
		l.ProviderName = provider
		l.Name, l.ProviderModel = name, name
		l.Error = errText
		return l
	}

	logs := []models.ChatLog{
		mkErr(1, base, "p1", "gpt", `status: 429, body: rate limited`),
		mkErr(2, base, "p2", "claude", `status: 429, body: rate limited`),
		mkErr(3, base.Add(time.Hour), "p1", "gpt", `status: 402, body: insufficient balance`),
		logAt(4, base, consts.StatusSuccess),
	}

	res := hourlyStats(logs...)

	if len(res.Errors) != 2 {
		t.Fatalf("应有 2 个错误类别，实得 %d", len(res.Errors))
	}
	first, second := res.Errors[0], res.Errors[1]
	requireStat(t, "按数量降序的首个错误码", first.Code, "429")
	requireStat(t, "429 数量", first.Count, 2)
	requireStat(t, "第二个错误码", second.Code, "402")
	requireStat(t, "402 数量", second.Count, 1)
	requireStat(t, "429 受影响供应商数", len(first.Providers), 2)
	requireStat(t, "429 受影响模型数", len(first.Models), 2)
	requireStat(t, "429 样本数", len(first.Samples), 2)
	requireStat(t, "首个样本的日志 ID", first.Samples[0].ID, 1)
	if first.Samples[0].Error == "" {
		t.Fatal("样本应保留错误文本")
	}
	requireStat(t, "错误趋势桶数", len(res.ErrorTrend), 2)
	requireStat(t, "错误趋势只填 Error 字段（首桶）", res.ErrorTrend[0], TrendPoint{Ts: base.UnixMilli(), Error: 2})
	requireStat(t, "错误趋势第二桶", res.ErrorTrend[1], TrendPoint{Ts: base.Add(time.Hour).UnixMilli(), Error: 1})
}

func TestAggregateErrorTrendObservedWindow(t *testing.T) {
	t.Parallel()
	base := statsBaseTime()
	logs := []models.ChatLog{
		logAt(1, base.Add(4*time.Hour), consts.StatusSuccess),
		logAt(2, base.Add(3*time.Hour), consts.StatusError),
		logAt(3, base.Add(2*time.Hour), consts.StatusRunning),
		logAt(4, base.Add(time.Hour), consts.StatusError),
		logAt(5, base, consts.StatusSuccess),
	}
	res := hourlyStats(logs...)
	requireHourlyTotals(t, res.Trend, base.UnixMilli(), 1, 1, 1, 1, 1)
	want := []TrendPoint{
		{Ts: base.Add(time.Hour).UnixMilli(), Error: 1},
		{Ts: base.Add(2 * time.Hour).UnixMilli()},
		{Ts: base.Add(3 * time.Hour).UnixMilli(), Error: 1},
	}
	if !slices.Equal(res.ErrorTrend, want) {
		t.Fatalf("错误趋势只补首末错误之间的空桶：期望 %+v，实得 %+v", want, res.ErrorTrend)
	}
}

func TestAggregateErrorSampleCap(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		n       int
		message string
		groups  int
	}{
		{10, "status: 500, body: boom", 1},
		{7, "status: 429, body: rate limited", topGroupLimit},
	} {
		logs := make([]models.ChatLog, tc.n)
		for i := range logs {
			l := logAt(uint(i+1), statsBaseTime(), consts.StatusError)
			l.Error = tc.message
			if tc.groups > 1 {
				l.ProviderName = fmt.Sprintf("prov-%d", i+1)
				l.ProviderModel = fmt.Sprintf("model-%d", i+1)
				l.Name = l.ProviderModel
			}
			logs[i] = l
		}
		groups := hourlyStats(logs...).Errors
		requireStat(t, "错误类别数", len(groups), 1)
		requireStat(t, "错误计数", groups[0].Count, int64(tc.n))
		requireStat(t, "样本上限", len(groups[0].Samples), maxErrorSamples)
		requireStat(t, "受影响供应商数", len(groups[0].Providers), tc.groups)
		requireStat(t, "受影响模型数", len(groups[0].Models), tc.groups)
	}
}

func TestAggregateErrorsSameCountStableByCode(t *testing.T) {
	t.Parallel()
	base := time.Now()
	logs := []models.ChatLog{
		logAt(1, base, consts.StatusError),
		logAt(2, base, consts.StatusError),
	}
	logs[0].Error = `status: 500, body: x`
	logs[1].Error = `status: 401, body: y`

	for i := 0; i < 20; i++ {
		res := hourlyStats(logs...)
		if len(res.Errors) != 2 || res.Errors[0].Code != "401" || res.Errors[1].Code != "5xx" {
			t.Fatalf("第 %d 次同数量应按 code 排为 401、5xx，实得 %+v", i+1, res.Errors)
		}
	}
}

func TestAggregateLatency(t *testing.T) {
	t.Parallel()
	base := time.Now()
	logs := make([]models.ChatLog, 0, 12)
	for i := 1; i <= 10; i++ {
		l := logAt(uint(i), base, consts.StatusSuccess)
		l.FirstChunkTime = time.Duration(i*100) * time.Millisecond
		l.Tps = float64(i * 10)
		l.ProxyTime = time.Duration(i) * time.Second
		logs = append(logs, l)
	}
	for i := 11; i <= 12; i++ {
		l := logAt(uint(i), base, consts.StatusError)
		l.FirstChunkTime = 9 * time.Second
		l.Tps = 999
		l.ProxyTime = 9 * time.Second
		logs = append(logs, l)
	}

	res := hourlyStats(logs...)

	fc := res.Latency.FirstChunk
	if fc.Histogram == nil || fc.Histogram.Total != 10 {
		t.Fatalf("首包直方图应只含 10 条成功请求，实得 %+v", fc.Histogram)
	}

	requireStatNear(t, "首包 P50 (s)", fc.P50, 0.5, 1e-9)
	requireStatNear(t, "首包 P90 (s)", fc.P90, 0.9, 1e-9)
	requireStatNear(t, "首包 P95 (s)", fc.P95, 0.9, 1e-9)
	requireStatNear(t, "首包 P99 (s)", fc.P99, 0.9, 1e-9)
	requireStatNear(t, "首包 Max (s)", fc.Max, 1, 1e-9)
	requireStatNear(t, "首包 Avg (s)", fc.Avg, 0.55, 1e-9)
	requireStatNear(t, "TPS 均值", res.Latency.Tps.Avg, 55, 1e-9)
	requireStat(t, "TPS 最大值", res.Latency.Tps.Max, 100)
	requireStatNear(t, "代理耗时均值 (ms)", res.Latency.Proxy.Avg, 5500, 1e-9)
	if res.Latency.Tps.Histogram != nil || res.Latency.Proxy.Histogram != nil {
		t.Fatal("tps/proxy 不应携带直方图")
	}
}

func TestAggregateFirstChunkHistogram(t *testing.T) {
	t.Parallel()
	base := statsBaseTime()
	fcs := []time.Duration{0, 500 * time.Millisecond, 1500 * time.Millisecond, time.Second * 60, time.Second * 120}
	logs := firstChunkLogs(len(fcs), func(i int) int { return int(fcs[i].Milliseconds()) })
	for i := range 2 {
		l := logAt(uint(len(fcs)+i+1), base, consts.StatusError)
		l.FirstChunkTime = 999 * time.Millisecond
		logs = append(logs, l)
	}
	counts := make([]int64, len(firstChunkHistogramEdges))
	counts[0], counts[1], counts[2], counts[len(counts)-1] = 1, 1, 1, 2
	requireStat(t, "首包直方图", hourlyStats(logs...).Latency.FirstChunk.Histogram, &Histogram{
		Total: int64(len(fcs)), Edges: firstChunkHistogramEdges, Counts: counts,
	})
}

func firstChunkLogs(n int, millis func(int) int) []models.ChatLog {
	base := statsBaseTime()
	logs := make([]models.ChatLog, n)
	for i := range logs {
		logs[i] = logAt(uint(i+1), base, consts.StatusSuccess)
		logs[i].FirstChunkTime = time.Duration(millis(i)) * time.Millisecond
	}
	return logs
}

func TestAggregateGroupP95Reservoir(t *testing.T) {
	t.Parallel()
	small := firstChunkLogs(100, func(i int) int { return i + 1 })
	requireStat(t, "小组精确 P95", hourlyStats(small...).ByName[0].P95FirstChunkMs, 95)
	logs := firstChunkLogs(5000, func(i int) int { return (i*37)%2900 + 1 })
	p95 := hourlyStats(logs...).ByName[0].P95FirstChunkMs
	requireStat(t, "可复现", hourlyStats(logs...).ByName[0].P95FirstChunkMs, p95)
}

func TestAggregateKPILatencyBounded(t *testing.T) {
	t.Parallel()
	small := firstChunkLogs(100, func(i int) int { return (i + 1) * 10 })
	requireStat(t, "小样本 KPI P95", hourlyStats(small...).Latency.FirstChunk.P95, 0.95)
	logs := firstChunkLogs(50_000, func(i int) int { return i%3000 + 1 })
	a := newStatsAccumulator(StatsFilter{}, time.Hour)
	samples := make([]float64, len(logs))
	for i := range logs {
		a.add(&logs[i])
		samples[i] = float64(logs[i].FirstChunkTime.Milliseconds())
	}
	for _, pool := range []reservoirP95{a.byName.item(logs[0].Name).p95Samples, a.first.res} {
		requireStat(t, "采样 seen", pool.seen, len(logs))
		requireStat(t, "采样上限", len(pool.sample), reservoirP95K)
	}
	SortFloats(samples)
	exact := Percentile(samples, 0.95)
	res := a.result(StatsFilter{}, false)
	fc := res.Latency.FirstChunk
	requireStat(t, "全量直方图", fc.Histogram.Total, int64(len(logs)))
	requireStatNear(t, "分组 P95", res.ByName[0].P95FirstChunkMs, exact, exact*0.1)
	requireStatNear(t, "KPI P95", fc.P95, 2.8505, 2.8505*0.1)
}

func requireLeaderboardIDs(t *testing.T, board string, rows []LogRow, want ...uint) {
	t.Helper()
	ids := make([]uint, len(rows))
	for i, row := range rows {
		ids[i] = row.ID
	}
	requireStat(t, board, ids, want)
}

func TestAggregateLeaderboards(t *testing.T) {
	t.Parallel()
	base := statsBaseTime()
	mk := func(id uint, offset time.Duration, status string, tps float64, fc time.Duration) models.ChatLog {
		l := logAt(id, base.Add(offset), status)
		l.Tps = tps
		l.FirstChunkTime = fc
		l.CompletionTokens = 123
		l.PromptTokens = 456
		return l
	}

	logs := []models.ChatLog{
		mk(1, 0, consts.StatusSuccess, 10, 300*time.Millisecond),
		mk(2, time.Minute, consts.StatusSuccess, 50, 100*time.Millisecond),
		mk(3, 2*time.Minute, consts.StatusSuccess, 30, 200*time.Millisecond),
		mk(4, 3*time.Minute, consts.StatusError, 999, 900*time.Millisecond),
	}

	res := hourlyStats(logs...)

	requireLeaderboardIDs(t, "成功请求 TPS 降序", res.TopTps, 2, 3, 1)
	requireLeaderboardIDs(t, "首包耗时降序", res.Slowest, 1, 3, 2)
	requireLeaderboardIDs(t, "最近错误按时间倒序", res.RecentError, 4)
	row := res.TopTps[0]
	if row.CompletionToken != 123 || row.PromptToken != 456 {
		t.Fatalf("榜上行 token 字段不符：%+v", row)
	}
	if row.Model == "" || row.Provider == "" || row.KeyName == "" {
		t.Fatalf("榜上行应带模型/供应商/Key 名：%+v", row)
	}
}

func TestAggregateLeaderboardTieOrder(t *testing.T) {
	t.Parallel()
	base := statsBaseTime()
	firstK := []uint{1, 2, 3, 4, 5, 6, 7, 8, 9, 10}
	increasing := make([]float64, 25)
	for i := range increasing {
		increasing[i] = float64(i + 1)
	}
	for _, tc := range []struct {
		scores []float64
		want   []uint
	}{
		{increasing, []uint{25, 24, 23, 22, 21, 20, 19, 18, 17, 16}},
		{[]float64{5, 5, 5, 5, 9, 9, 9, 9, 9, 9, 1, 3}, []uint{5, 6, 7, 8, 9, 10, 1, 2, 3, 4}},
		{[]float64{7, 7, 7, 7, 7, 7, 7, 7, 7, 7, 7, 7}, firstK},
	} {
		logs := make([]models.ChatLog, len(tc.scores))
		for i, score := range tc.scores {
			logs[i] = logAt(uint(i+1), base.Add(time.Duration(i+1)*time.Second), consts.StatusSuccess)
			logs[i].Tps = score
		}
		res := hourlyStats(logs...)
		requireStat(t, "TPS 榜上限", len(res.TopTps), leaderboardLimit)
		requireLeaderboardIDs(t, "TPS 并列", res.TopTps, tc.want...)
		requireLeaderboardIDs(t, "首包并列", res.Slowest, firstK...)
	}
	errors := make([]models.ChatLog, 12)
	for i := range errors {
		errors[i] = logAt(uint(i+1), base, consts.StatusError)
		errors[i].Error = "status: 500, body: boom"
	}
	requireLeaderboardIDs(t, "同刻错误", hourlyStats(errors...).RecentError, firstK...)
}

func TestAggregateAppliesFilter(t *testing.T) {
	t.Parallel()
	base := time.Now()
	keep := logAt(1, base, consts.StatusSuccess)
	keep.ProviderName = "target"
	drop := logAt(2, base, consts.StatusSuccess)
	drop.ProviderName = "other"

	res := AggregateWithBucket([]models.ChatLog{keep, drop}, StatsFilter{Providers: []string{"target"}}, time.Hour)
	requireStat(t, "筛选后总数", res.KPI.Total, 1)
	requireGroupTotals(t, "供应商筛选", res.ByProvider, map[string]int64{"target": 1})
}

func TestAggregateResolvesBucketFromFilter(t *testing.T) {
	t.Parallel()
	base := time.Date(2026, 9, 29, 0, 0, 0, 0, time.UTC)
	res := Aggregate(nil, StatsFilter{
		From:        base,
		To:          base.Add(30 * 24 * time.Hour),
		Granularity: "6h",
	})
	requireStat(t, "BucketMs (6h)", res.BucketMs, (6 * time.Hour).Milliseconds())
	requireStat(t, "Range.From", res.Range.From, base.UnixMilli())
	requireStat(t, "Range.To", res.Range.To, base.Add(30*24*time.Hour).UnixMilli())
}

func TestAggregateZeroRangeIsZero(t *testing.T) {
	t.Parallel()
	res := hourlyStats()
	if res.Range.From != 0 || res.Range.To != 0 {
		t.Fatalf("零值时间应表示为 0，实得 %+v", res.Range)
	}
}

func TestDurationToMs(t *testing.T) {
	t.Parallel()
	for d, want := range map[time.Duration]float64{
		0:                       0,
		time.Nanosecond:         1e-6,
		time.Millisecond:        1,
		1500 * time.Millisecond: 1500,
		time.Second:             1000,
		10 * time.Second:        10000,
	} {
		requireStat(t, d.String(), durationToMs(d), want)
	}
}

func TestBucketStart(t *testing.T) {
	t.Parallel()
	ts := statsBaseTime().Add(37*time.Minute + 42*time.Second)
	for step, want := range map[time.Duration]time.Time{time.Hour: statsBaseTime(), 0: ts, -time.Hour: ts} {
		requireStat(t, step.String(), bucketStart(ts, step), want)
	}
}

func requireHourlyTotals(t *testing.T, points []TrendPoint, start int64, totals ...int64) {
	t.Helper()
	requireStat(t, "小时桶数", len(points), len(totals))
	for i, total := range totals {
		requireStat(t, "小时桶起点", points[i].Ts, start+int64(i)*time.Hour.Milliseconds())
		requireStat(t, "小时桶总数", points[i].Total, total)
	}
}

func TestNormalizeTrendSeries(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		in     []TrendPoint
		bucket time.Duration
	}{
		{"空切片原样返回", nil, time.Hour},
		{"bucket<=0 原样返回", []TrendPoint{{Ts: 1}, {Ts: 2}}, 0},
		{"桶宽不足 1ms 原样返回", []TrendPoint{{Ts: 1}, {Ts: 2}}, 500 * time.Microsecond},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := normalizeTrendSeries(slices.Clone(tc.in), tc.bucket, 0, 0)
			requireStat(t, tc.name, got, tc.in)
		})
	}

	step := time.Hour.Milliseconds()
	point := func(hour, total int64) TrendPoint {
		return TrendPoint{Ts: hour * step, Total: total}
	}
	for _, tc := range []struct {
		name                  string
		in                    []TrendPoint
		start, end, wantStart int64
		totals                []int64
	}{
		{"中间补齐", []TrendPoint{point(0, 1), point(3, 2)}, 0, 0, 0, []int64{1, 0, 0, 2}},
		{"相邻", []TrendPoint{point(0, 0), point(1, 0)}, 0, 0, 0, []int64{0, 0}},
		{"两端补齐", []TrendPoint{point(10, 1), point(12, 1)}, 8 * step, 14 * step, 8 * step, []int64{0, 0, 1, 0, 1, 0, 0}},
		{"收窄不丢数据", []TrendPoint{point(10, 1), point(12, 2)}, 11 * step, 12 * step, 10 * step, []int64{1, 0, 2}},
		{"错位对齐", []TrendPoint{point(10, 1)}, 9*step - 1, 10 * step, 9 * step, []int64{0, 1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := normalizeTrendSeries(tc.in, time.Hour, tc.start, tc.end)
			requireHourlyTotals(t, got, tc.wantStart, tc.totals...)
		})
	}
}

func TestFillTrendWindow(t *testing.T) {
	t.Parallel()
	step := time.Hour.Milliseconds()
	window := StatsFilter{From: time.UnixMilli(8 * step), To: time.UnixMilli(14 * step)}
	observed := []TrendPoint{{Ts: 10 * step, Total: 1}}
	for _, tc := range []struct {
		name   string
		filter StatsFilter
		res    StatsResult
	}{
		{"触顶", window, StatsResult{BucketMs: step, Trend: observed, Truncated: true}},
		{"没有数据", window, StatsResult{BucketMs: step}},
		{"缺少两端", StatsFilter{}, StatsResult{BucketMs: step, Trend: observed}},
		{"缺起点", StatsFilter{To: window.To}, StatsResult{BucketMs: step, Trend: observed}},
		{"缺终点", StatsFilter{From: window.From}, StatsResult{BucketMs: step, Trend: observed}},
		{"桶宽非法", window, StatsResult{Trend: observed}},
		{"窗口颠倒", StatsFilter{From: window.To, To: window.From}, StatsResult{BucketMs: step, Trend: observed}},
	} {
		want := slices.Clone(tc.res.Trend)
		fillTrendWindow(&tc.res, tc.filter)
		requireStat(t, tc.name, tc.res.Trend, want)
	}
	for _, errors := range [][]TrendPoint{nil, {{Ts: 11 * step, Error: 1}}} {
		res := StatsResult{BucketMs: step, Trend: observed, ErrorTrend: errors}
		fillTrendWindow(&res, window)
		requireHourlyTotals(t, res.Trend, 8*step, 0, 0, 1, 0, 0, 0)
		if errors == nil {
			requireStat(t, "无错误不补桶", res.ErrorTrend, nil)
			continue
		}
		requireStat(t, "错误序列桶数", len(res.ErrorTrend), len(res.Trend))
		for i, point := range res.ErrorTrend {
			requireStat(t, "横轴", point.Ts, res.Trend[i].Ts)
		}
		requireStat(t, "实际错误", res.ErrorTrend[3], errors[0])
	}
	from := time.Unix(0, 0)
	to := from.Add(time.Duration(maxTrendFill+50) * time.Hour)
	last := TrendPoint{Ts: to.Add(-time.Hour).UnixMilli(), Total: 1}
	res := StatsResult{BucketMs: step, Trend: []TrendPoint{last}}
	fillTrendWindow(&res, StatsFilter{From: from, To: to})
	requireStat(t, "超长窗口桶数", len(res.Trend), maxTrendFill)
	requireStat(t, "保留末桶", res.Trend[maxTrendFill-1], last)
}

func TestKeyLabel(t *testing.T) {
	t.Parallel()
	requireStat(t, "keyLabel(0)", keyLabel(0), "admin")
	requireStat(t, "keyLabel(7)", keyLabel(7), "7")
}

func TestUnixMilliOrZero(t *testing.T) {
	t.Parallel()
	requireStat(t, "零值时间", unixMilliOrZero(time.Time{}), 0)
	now := time.Date(2026, 9, 29, 0, 0, 0, 0, time.UTC)
	requireStat(t, "非零时间戳", unixMilliOrZero(now), now.UnixMilli())
}

func TestRatioMeanMaxOf(t *testing.T) {
	t.Parallel()
	requireStat(t, "分母为零", ratio(5, 0), 0)
	requireStat(t, "分母为负", ratio(5, -1), 0)
	requireStat(t, "ratio(1, 4)", ratio(1, 4), 0.25)
	requireStat(t, "分子为零", ratio(0, 4), 0)
	d := newLatencyDigest(false)
	requireStat(t, "空切片均值和最大值", d.result(), LatencyStat{})
	for _, v := range []float64{1, 2, 3} {
		d.add(v)
	}
	got := d.result()
	requireStat(t, "均值", got.Avg, 2)
	requireStat(t, "最大值", got.Max, 3)
}

func TestHead(t *testing.T) {
	t.Parallel()
	requireStat(t, "nil", head([]int(nil), 5), []int{})
	requireStat(t, "不足上限", head([]int{1, 2}, 5), []int{1, 2})
	big := []int{1, 2, 3, 4, 5}
	got := head(big, 2)
	requireStat(t, "截取", got, []int{1, 2})
	got[0] = 99
	requireStat(t, "原数组", big[0], 1)
}

func TestBump(t *testing.T) {
	t.Parallel()
	var items []CountItem
	for _, tc := range []struct {
		name string
		want []CountItem
	}{
		{"a", []CountItem{{"a", 1}}},
		{"a", []CountItem{{"a", 2}}},
		{"b", []CountItem{{"a", 2}, {"b", 1}}},
		{"", []CountItem{{"a", 2}, {"b", 1}, {"-", 1}}},
	} {
		items = bump(items, tc.name)
		requireStat(t, tc.name, items, tc.want)
	}
}

func TestTopN(t *testing.T) {
	t.Parallel()
	items := []CountItem{{"b", 1}, {"a", 3}, {"d", 3}, {"c", 2}}
	requireStat(t, "并列排序", topN(items, 3), []CountItem{{"a", 3}, {"d", 3}, {"c", 2}})
	requireStat(t, "不足上限", topN([]CountItem{{"x", 1}}, 5), []CountItem{{"x", 1}})
}

func insertStatsLogs(t *testing.T, rows ...models.ChatLog) {
	t.Helper()
	for i := range rows {
		requireNoError(t, models.DB.Create(&rows[i]).Error)
	}
}

func setStatsScanLimit(t *testing.T, limit int) {
	t.Helper()
	prev := StatsScanLimit
	StatsScanLimit = limit
	t.Cleanup(func() { StatsScanLimit = prev })
}

func loadStatsLogs(t *testing.T, f StatsFilter, wantTruncated bool) []models.ChatLog {
	t.Helper()
	logs, truncated, err := LoadChatLogs(t.Context(), f)
	requireNoError(t, err)
	requireStat(t, "LoadChatLogs 截断标记", truncated, wantTruncated)
	return logs
}

func computeTestStats(t *testing.T, f StatsFilter, wantTruncated bool) *StatsResult {
	t.Helper()
	res, truncated, err := ComputeStats(t.Context(), f)
	requireNoError(t, err)
	requireStat(t, "ComputeStats 截断标记", truncated, wantTruncated)
	return res
}

func TestLoadChatLogsNewestFirst(t *testing.T) {
	for _, tc := range []struct {
		name    string
		rows    int
		limit   int
		wantIDs []uint
	}{
		{"无筛选按 created_at 倒序", 3, StatsScanLimit, []uint{3, 2, 1}},
		{"截断保留最新记录", 4, 2, []uint{4, 3}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			setupStatsDB(t)
			setStatsScanLimit(t, tc.limit)
			base := statsBaseTime()
			for i := 1; i <= tc.rows; i++ {
				insertStatsLogs(t, logAt(uint(i), base.Add(time.Duration(i)*time.Minute), consts.StatusSuccess))
			}
			logs := loadStatsLogs(t, StatsFilter{}, tc.rows > tc.limit)
			requireStat(t, "返回日志数", len(logs), len(tc.wantIDs))
			for i, id := range tc.wantIDs {
				if logs[i].ID != id || (i > 0 && !logs[i-1].CreatedAt.After(logs[i].CreatedAt)) {
					t.Fatalf("按 created_at 倒序期望 ID %v，第 %d 行实得 ID %d 时间 %v", tc.wantIDs, i+1, logs[i].ID, logs[i].CreatedAt)
				}
			}
		})
	}
}

func TestLoadChatLogsFilters(t *testing.T) {
	setupStatsDB(t)
	base := statsBaseTime()
	seed := []models.ChatLog{
		{CreatedAt: base.Add(1 * time.Minute), Status: consts.StatusSuccess, Name: "gpt-4o", ProviderName: "prov-a", ProviderModel: "m-a", UserAgent: "ua-a", AuthKeyID: 1, Currency: "CNY"},
		{CreatedAt: base.Add(2 * time.Minute), Status: consts.StatusError, Name: "claude", ProviderName: "prov-b", ProviderModel: "m-b", UserAgent: "ua-b", AuthKeyID: 2, Currency: "CNY"},
		{CreatedAt: base.Add(3 * time.Minute), Status: consts.StatusRunning, Name: "gpt-4o", ProviderName: "prov-a", ProviderModel: "m-a", UserAgent: "ua-a", AuthKeyID: 0, Currency: "CNY"},
	}
	insertStatsLogs(t, seed...)

	tests := []struct {
		name  string
		f     StatsFilter
		wantN int
	}{
		{name: "按状态", f: StatsFilter{Statuses: []string{consts.StatusError}}, wantN: 1},
		{name: "按状态多值", f: StatsFilter{Statuses: []string{consts.StatusError, consts.StatusRunning}}, wantN: 2},
		{name: "按供应商精确", f: StatsFilter{Providers: []string{"prov-a"}}, wantN: 2},
		{name: "按供应商多值（OR）", f: StatsFilter{Providers: []string{"prov-a", "prov-b"}}, wantN: 3},
		{name: "按模型精确", f: StatsFilter{Models: []string{"m-b"}}, wantN: 1},
		{name: "按请求名精确", f: StatsFilter{Names: []string{"gpt-4o"}}, wantN: 2},
		{name: "按 UA 精确", f: StatsFilter{UserAgents: []string{"ua-b"}}, wantN: 1},
		{name: "供应商前缀不命中", f: StatsFilter{Providers: []string{"prov"}}, wantN: 0},
		{name: "模型前缀不命中", f: StatsFilter{Models: []string{"m"}}, wantN: 0},
		{name: "请求名前缀不命中", f: StatsFilter{Names: []string{"gpt"}}, wantN: 0},
		{name: "UA 前缀不命中", f: StatsFilter{UserAgents: []string{"ua"}}, wantN: 0},
		{name: "按 KeyID", f: StatsFilter{KeyIDs: []uint{2}}, wantN: 1},
		{name: "按 KeyID 多值", f: StatsFilter{KeyIDs: []uint{2, 0}}, wantN: 2},
		{name: "按窗口 From", f: StatsFilter{From: base.Add(150 * time.Second)}, wantN: 1},
		{name: "按窗口 To（右开）", f: StatsFilter{To: base.Add(2 * time.Minute)}, wantN: 1},
		{name: "按窗口 From+To", f: StatsFilter{From: base.Add(90 * time.Second), To: base.Add(150 * time.Second)}, wantN: 1},
		{name: "混合筛选无结果", f: StatsFilter{Providers: []string{"prov-a"}, Statuses: []string{consts.StatusError}}, wantN: 0},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			logs := loadStatsLogs(t, tc.f, false)
			requireStat(t, "匹配日志数", len(logs), tc.wantN)
			requireStat(t, "内存筛选", Aggregate(seed, tc.f).KPI.Total, int64(tc.wantN))
		})
	}
}

func TestComputeStats(t *testing.T) {
	setupStatsDB(t)
	base := statsBaseTime()
	ok := logAt(1, base, consts.StatusSuccess)
	ok.PromptTokens = 100
	ok.CompletionTokens = 50
	ok.TotalTokens = 150
	ok.InputPrice = 1
	bad := logAt(2, base.Add(time.Minute), consts.StatusError)
	bad.Error = `status: 429, body: rate limited`
	bad.Currency = "CNY"

	insertStatsLogs(t, ok, bad)
	res := computeTestStats(t, StatsFilter{}, false)
	if res.KPI.Total != 2 || res.KPI.Success != 1 || res.KPI.Failed != 1 {
		t.Fatalf("KPI 不符：%+v", res.KPI)
	}
	if res.KPI.SuccessRate != 50 {
		t.Fatalf("成功率应为 50，实得 %v", res.KPI.SuccessRate)
	}
	if len(res.Errors) != 1 || res.Errors[0].Code != "429" {
		t.Fatalf("错误归类不符：%+v", res.Errors)
	}
}

func TestComputeStatsFillsTrendWindow(t *testing.T) {
	setupStatsDB(t)
	base := statsBaseTime()
	insertStatsLogs(t,
		logAt(1, base, consts.StatusSuccess),
		logAt(2, base.Add(time.Minute), consts.StatusError),
	)
	f := StatsFilter{From: base, To: base.Add(4 * time.Hour), Granularity: "1h"}
	res := computeTestStats(t, f, false)
	requireHourlyTotals(t, res.Trend, base.UnixMilli(), 2, 0, 0, 0)
	if len(res.ErrorTrend) != 4 || res.ErrorTrend[1].Error != 0 {
		t.Fatalf("错误序列应补到同一窗口：%+v", res.ErrorTrend)
	}

	setStatsScanLimit(t, 1)
	res = computeTestStats(t, f, true)
	if len(res.Trend) != 1 {
		t.Fatalf("触顶时不该补零，want 1 个桶，got %d：%+v", len(res.Trend), res.Trend)
	}
}

func TestComputeStatsPropagatesDBError(t *testing.T) {
	setupStatsDB(t)
	requireNoError(t, models.DB.Exec("DROP TABLE chat_logs").Error)

	if _, _, err := ComputeStats(t.Context(), StatsFilter{}); err == nil {
		t.Fatal("表不存在时 ComputeStats 应返回错误")
	}
	if _, _, err := LoadChatLogs(t.Context(), StatsFilter{}); err == nil {
		t.Fatal("表不存在时 LoadChatLogs 应返回错误")
	}
}

func setupStatsKeys(t *testing.T, keys ...models.AuthKey) []models.AuthKey {
	t.Helper()
	requireNoError(t, models.DB.AutoMigrate(&models.AuthKey{}))
	for i := range keys {
		requireNoError(t, models.DB.Create(&keys[i]).Error)
	}
	return keys
}

func TestResolveKeyGroups(t *testing.T) {
	setupStatsDB(t)
	ctx := t.Context()
	keys := setupStatsKeys(t,
		models.AuthKey{Name: "  前端项目  ", Key: "k1"}, // 带空白，应被 trim
		models.AuthKey{Name: "后端项目", Key: "k2"},
		models.AuthKey{Name: "   ", Key: "k3"}, // 空名，应保留 ID
	)
	blank := keyLabel(keys[2].ID)
	res := StatsResult{ByKey: []GroupStat{
		{Name: "admin"},
		{Name: "-"},
		{Name: keyLabel(keys[0].ID)},
		{Name: blank},
		{Name: "999999"},
	}}
	resolveKeyGroups(ctx, &res)
	requireGroupTotals(t, "密钥解析", res.ByKey, map[string]int64{
		"admin": 0, "-": 0, "前端项目": 0, blank: 0, "999999": 0,
	})
}

func TestResolveKeyGroupsNoIDs(t *testing.T) {
	setupStatsDB(t)
	res := StatsResult{ByKey: []GroupStat{{Name: "admin"}, {Name: "-"}}}
	resolveKeyGroups(t.Context(), &res)
	requireStat(t, "无数字 ID 保持顺序", res.ByKey, []GroupStat{{Name: "admin"}, {Name: "-"}})
}

func TestResolveKeyGroupsQueryErrorKeepsIDs(t *testing.T) {
	setupStatsDB(t)
	setupStatsKeys(t)
	requireNoError(t, models.DB.Exec("DROP TABLE auth_keys").Error)
	res := StatsResult{ByKey: []GroupStat{{Name: "7"}}}
	resolveKeyGroups(t.Context(), &res)
	requireStat(t, "查询失败保留 ID", res.ByKey, []GroupStat{{Name: "7"}})
}

func TestComputeStatsResolvesKeyGroups(t *testing.T) {
	setupStatsDB(t)
	keys := setupStatsKeys(t, models.AuthKey{Name: "报表项目", Key: "sk-test"})
	l := logAt(1, time.Now(), consts.StatusSuccess)
	l.AuthKeyID = keys[0].ID
	insertStatsLogs(t, l)

	res := computeTestStats(t, StatsFilter{}, false)
	if len(res.ByKey) != 1 || res.ByKey[0].Name != "报表项目" {
		t.Fatalf("ByKey 应解析为名称：%+v", res.ByKey)
	}
}

func TestResolveKeyGroupsMergesSameName(t *testing.T) {
	setupStatsDB(t)
	ctx := t.Context()

	keys := setupStatsKeys(t,
		models.AuthKey{Name: "同一项目", Key: "k-a"},
		models.AuthKey{Name: "同一项目", Key: "k-b"},
	)

	res := &StatsResult{ByKey: []GroupStat{
		{
			Name:  keyLabel(keys[0].ID),
			Total: 3, Success: 2, Error: 1, Prompt: 100, Completion: 10,
			TotalTokens: 110, Cached: 40, Retries: 1, Cost: 1.5,
			AvgTps: 10, AvgFirstChunkMs: 100, AvgProxyMs: 200, MaxTps: 30, P95FirstChunkMs: 300,
		},
		{
			Name:  keyLabel(keys[1].ID),
			Total: 5, Success: 4, Error: 1, Prompt: 300, Completion: 30,
			TotalTokens: 330, Cached: 60, Retries: 2, Cost: 2.5,
			AvgTps: 20, AvgFirstChunkMs: 200, AvgProxyMs: 400, MaxTps: 50, P95FirstChunkMs: 250,
		},
	}}
	resolveKeyGroups(ctx, res)

	requireStat(t, "同名分组合并", res.ByKey, []GroupStat{{
		Name: "同一项目", Total: 8, Success: 6, Error: 2, SuccessRate: 75,
		Prompt: 400, Completion: 40, TotalTokens: 440, Cached: 100, CacheHitRate: 25,
		Retries: 3, Cost: 4, MaxTps: 50, P95FirstChunkMs: 300,
		AvgTps: 100.0 / 6, AvgFirstChunkMs: 1000.0 / 6, AvgProxyMs: 2000.0 / 6,
	}})
}

func TestResolveKeyGroupsKeepsDistinctNames(t *testing.T) {
	setupStatsDB(t)
	ctx := t.Context()

	keys := setupStatsKeys(t,
		models.AuthKey{Name: "甲项目", Key: "k0"},
		models.AuthKey{Name: "乙项目", Key: "k1"},
	)

	res := &StatsResult{ByKey: []GroupStat{
		{Name: keyLabel(keys[0].ID), Total: 1},
		{Name: keyLabel(keys[1].ID), Total: 2},
	}}
	resolveKeyGroups(ctx, res)

	requireStat(t, "不同项目按总量排序", res.ByKey, []GroupStat{
		{Name: "乙项目", Total: 2},
		{Name: "甲项目", Total: 1},
	})
}

func TestWeightedMean(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name           string
		a, b           float64
		aCount, bCount int64
		want           float64
	}{
		{name: "等权", a: 10, b: 20, aCount: 1, bCount: 1, want: 15},
		{name: "按计数加权", a: 10, b: 20, aCount: 1, bCount: 3, want: 17.5},
		{name: "b 计数为 0 时取 a", a: 7, b: 99, aCount: 5, bCount: 0, want: 7},
		{name: "a 计数为 0 时取 b", a: 99, b: 7, aCount: 0, bCount: 5, want: 7},
		{name: "两组都为 0 时返回 0 而非 NaN", a: 5, b: 5, aCount: 0, bCount: 0, want: 0},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := weightedMean(tc.a, tc.aCount, tc.b, tc.bCount)
			requireStatNear(t, "weightedMean", got, tc.want, 1e-9)
		})
	}
}

func TestMergeGroupStatsTakesLargerMaxima(t *testing.T) {
	t.Parallel()
	a := GroupStat{Name: "x", Success: 1, MaxTps: 10, P95FirstChunkMs: 100}
	b := GroupStat{Name: "x", Success: 1, MaxTps: 99, P95FirstChunkMs: 999}
	got := mergeGroupStats(a, b)

	requireStat(t, "MaxTps 较大值", got.MaxTps, 99)
	requireStat(t, "P95 上界", got.P95FirstChunkMs, 999)
}

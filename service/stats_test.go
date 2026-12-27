package service

import (
	"encoding/json"
	"fmt"
	"math"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/atopos31/llmio/consts"
	"github.com/atopos31/llmio/models"
)

func setupStatsDB(t *testing.T) {
	t.Helper()
	setupServiceDB(t, &models.ChatLog{})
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

func timedLog(id uint, at time.Time, status string, tps float64, first time.Duration) models.ChatLog {
	l := logAt(id, at, status)
	l.Tps = tps
	l.FirstChunkTime = first
	return l
}

func statsUsage(prompt, cached, completion int64) models.Usage {
	return models.Usage{
		PromptTokens:        prompt,
		CompletionTokens:    completion,
		TotalTokens:         prompt + completion,
		PromptTokensDetails: models.PromptTokensDetails{CachedTokens: cached},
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
	check := func(name, input string, code int, valid bool) {
		t.Run(name, func(t *testing.T) {
			got, ok := ParseStatusCode(input)
			requireStat(t, "状态码有效", ok, valid)
			requireStat(t, "状态码", got, code)
		})
	}
	check("标准前缀", `status: 429, body: {}`, 429, true)
	check("无逗号", `status: 500`, 500, true)
	check("多余空格", `status:    402, body: {}`, 402, true)
	check("前导空白", `  status: 401, body: {}`, 401, true)
	check("更多位数不匹配（只取 3 位锚定）", `status: 5000`, 0, false)
	check("非行首不匹配", `upstream said status: 500`, 0, false)
	check("JSON body 不误命中", `status: 200, body: {"status":500}`, 200, true)
	check("纯文本无状态码", `All retry failed, trace ID: abc`, 0, false)
	check("空串", ``, 0, false)
	check("只有 status 无数字", `status: abc`, 0, false)
}

func TestClassifyError(t *testing.T) {
	t.Parallel()
	check := func(name, input, code, kind string) {
		t.Run(name, func(t *testing.T) {
			class, sample := ClassifyError(input)
			requireStat(t, "分类", class, ErrorClass{Type: kind, Code: code})
			requireStat(t, "原文", sample, input)
		})
	}
	check("402 余额不足", `status: 402, body: {"error":"Insufficient Balance"}`, "402", "余额不足")
	check("429 限流", `status: 429, body: rate limited`, "429", "限流")
	check("401 鉴权", `status: 401, body: unauthorized`, "401", "鉴权失败")
	check("403 无权限", `status: 403, body: forbidden`, "403", "无权限")
	check("404 未找到", `status: 404, body: not found`, "404", "上游未找到")
	check("400 请求无效", `status: 400, body: bad`, "400", "请求无效")
	check("408 超时", `status: 408, body: request timeout`, "timeout", "超时")
	check("500 上游 5xx", `status: 500, body: boom`, "5xx", "上游 5xx")
	check("502 上游 5xx", `status: 502, body: bad gateway`, "5xx", "上游 5xx")
	check("503 上游 5xx", `status: 503, body: unavailable`, "5xx", "上游 5xx")
	check("504 上游 5xx", `status: 504, body: timeout`, "5xx", "上游 5xx")
	check("未列出的 5xx 走区间兜底", `status: 599, body: weird`, "5xx", "上游 5xx")
	check("未列出的 4xx 走区间兜底", `status: 418, body: teapot`, "4xx", "上游 4xx")
	check("200 且正文命中业务错误样本", `status: 200, body: response matched provider error sample "x"`, "upstream-body", "上游业务错误")
	check("200 且无正文特征归其他", `status: 200, body: fine`, "other", "其他错误")
	check("重试耗尽", `All retry failed, trace ID: abc123`, "exhausted", "重试耗尽")
	check("业务错误样本", `response matched provider error sample "quota"`, "upstream-body", "上游业务错误")
	check("超时", `context deadline exceeded`, "timeout", "超时")
	check("客户端断开（裸 cancel）", `context canceled`, "client-cancel", "客户端断开")
	check("客户端断开（英式拼写）", `context cancelled`, "client-cancel", "客户端断开")
	check("客户端断开压过重试耗尽外壳", `All retry failed: context canceled, trace ID: abc123`, "client-cancel", "客户端断开")
	check("客户端断开（P2 新文案）", `[response_stream] canceled by client or intermediary proxy`, "client-cancel", "客户端断开")
	check("超时不被断开规则抢走", `context deadline exceeded while awaiting headers`, "timeout", "超时")
	check("超时（timed out）", `request timed out`, "timeout", "超时")
	check("超时（timeout 通用）", `i/o timeout`, "timeout", "超时")
	check("拨号超时优先归超时", `dial tcp 1.2.3.4:443: i/o timeout`, "timeout", "超时")
	check("网络-连接被拒", `dial tcp: connection refused`, "network", "网络错误")
	check("网络-连接重置", `read: connection reset by peer`, "network", "网络错误")
	check("网络-DNS", `dial tcp: lookup api.example.com: no such host`, "network", "网络错误")
	check("网络-断管", `write: broken pipe`, "network", "网络错误")
	check("网络-EOF", `unexpected EOF`, "network", "网络错误")
	check("网络-裸 EOF", `EOF`, "network", "网络错误")
	check("完全无特征归其他", `something inexplicable happened`, "other", "其他错误")
	check("空串归其他", ``, "other", "其他错误")
	check("错误文本大写也命中", `CONTEXT DEADLINE EXCEEDED`, "timeout", "超时")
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
	check := func(name, input string, limit int, want string) {
		t.Run(name, func(t *testing.T) {
			requireStat(t, "Truncate", Truncate(input, limit), want)
		})
	}
	check("max<=0 返回空", "abcdef", 0, "")
	check("max 为负返回空", "abcdef", -5, "")
	check("短于上限原样返回", "abc", 10, "abc")
	check("恰好等于上限原样返回", "abcde", 5, "abcde")
	check("超过上限截断并加省略号", "abcdefg", 5, "abcde…")
	check("多字节字符按 rune 截断", "中文测试内容", 3, "中文测…")
	check("空串", "", 5, "")
}

func setStatsRates(l *models.ChatLog, input, cacheRead, output float64) {
	l.InputPrice = input
	l.CacheReadPrice = cacheRead
	l.OutputPrice = output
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
		l := models.ChatLog{Usage: statsUsage(tc.prompt, tc.cached, tc.completion)}
		setStatsRates(&l, tc.inputPrice, tc.cacheReadPrice, tc.outputPrice)
		requireStatNear(t, tc.name, Cost(l), tc.want, 1e-9)
	}
}

func TestStatsFilterMatch(t *testing.T) {
	t.Parallel()
	base := time.Date(2026, 9, 29, 12, 0, 0, 0, time.UTC)
	log := logAt(1, base, consts.StatusSuccess)
	log.UserAgent = "claude-cli/1.0"
	log.AuthKeyID = 7

	check := func(name string, filter StatsFilter, want bool) {
		t.Run(name, func(t *testing.T) {
			requireStat(t, name, filter.match(&log), want)
		})
	}
	check("空筛选全通过", StatsFilter{}, true)
	check("From 之前被排除", StatsFilter{From: base.Add(time.Second)}, false)
	check("恰在 From 上保留", StatsFilter{From: base}, true)
	check("恰在 To 上排除", StatsFilter{To: base}, false)
	check("To 之后被排除", StatsFilter{To: base.Add(-time.Second)}, false)
	check("落在窗口内保留", StatsFilter{From: base.Add(-time.Hour), To: base.Add(time.Hour)}, true)
	check("状态命中", StatsFilter{Statuses: []string{consts.StatusSuccess}}, true)
	check("状态多值其一命中", StatsFilter{Statuses: []string{consts.StatusError, consts.StatusSuccess}}, true)
	check("状态未命中", StatsFilter{Statuses: []string{consts.StatusError}}, false)
	check("状态不做子串匹配", StatsFilter{Statuses: []string{"succ"}}, false)
	check("供应商精确命中", StatsFilter{Providers: []string{"prov-a"}}, true)
	check("供应商多值其一命中", StatsFilter{Providers: []string{"zzz", "prov-a"}}, true)
	check("供应商前缀不再命中", StatsFilter{Providers: []string{"prov"}}, false)
	check("供应商未命中", StatsFilter{Providers: []string{"other"}}, false)
	check("模型精确命中", StatsFilter{Models: []string{"gpt-4o-2024"}}, true)
	check("模型前缀不再命中", StatsFilter{Models: []string{"gpt-4o"}}, false)
	check("模型同名不同后缀不命中", StatsFilter{Models: []string{"gpt-4o-mini"}}, false)
	check("模型未命中", StatsFilter{Models: []string{"claude"}}, false)
	check("请求名精确命中", StatsFilter{Names: []string{"gpt-4o"}}, true)
	check("请求名前缀不再命中", StatsFilter{Names: []string{"gpt"}}, false)
	check("请求名未命中", StatsFilter{Names: []string{"llama"}}, false)
	check("UA 精确命中", StatsFilter{UserAgents: []string{"claude-cli/1.0"}}, true)
	check("UA 前缀不再命中", StatsFilter{UserAgents: []string{"claude"}}, false)
	check("UA 未命中", StatsFilter{UserAgents: []string{"curl"}}, false)
	check("KeyID 命中", StatsFilter{KeyIDs: []uint{7}}, true)
	check("KeyID 多值其一命中", StatsFilter{KeyIDs: []uint{1, 7}}, true)
	check("KeyID 未命中", StatsFilter{KeyIDs: []uint{99}}, false)
	check("KeyID 为 0 时未命中非 0 日志", StatsFilter{KeyIDs: []uint{0}}, false)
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
		l.Usage = statsUsage(prompt, cached, completion)
		l.Retry = retry
		l.Currency = cur
		return l
	}

	kpi := hourlyStats(
		mk(consts.StatusSuccess, 100, 40, 50, 0, ""),
		mk(consts.StatusSuccess, 200, 10, 100, 1, "CNY"),
		mk(consts.StatusError, 300, 0, 60, 2, "CNY"),
		mk(consts.StatusRunning, 400, 100, 0, 0, "CNY"),
		mk("weird", 50, 0, 0, 0, "CNY"),
	).KPI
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
	requireStat(t, "平均重试按全部请求", kpi.AvgRetries, 0.6)
	requireStat(t, "首个非空 Currency", kpi.Currency, "CNY")
}

func TestAggregateMetricScopes(t *testing.T) {
	t.Parallel()
	base := statsBaseTime()
	logs := []models.ChatLog{
		timedLog(1, base, consts.StatusSuccess, 10, 1250*time.Microsecond),
		timedLog(2, base, consts.StatusError, 80, 2*time.Millisecond),
		timedLog(3, base, consts.StatusRunning, 30, 5*time.Millisecond),
	}
	for i := range logs {
		logs[i].ProxyTime = time.Duration(i+1) * time.Millisecond
		logs[i].Usage = statsUsage(4, 1, 2)
		logs[i].Retry = i
	}
	res := hourlyStats(logs...)
	requireStat(t, "全部请求的趋势", res.Trend, []TrendPoint{{
		Ts: base.UnixMilli(), Total: 3, Success: 1, Error: 1, Running: 1,
		Prompt: 12, Completion: 6, Tokens: 18, Cached: 3, AvgTps: 40, AvgFirstChunkMs: 2.75,
	}})
	requireStat(t, "首包分布 (s)", res.Latency.FirstChunk.Avg, 0.00125)
	requireStat(t, "首包榜单 (ms)", res.Slowest[0].FirstChunkMs, 1.25)
	requireStat(t, "代理分布 (ms)", res.Latency.Proxy.Avg, 1)
	requireStat(t, "KPI 成功率", res.KPI.SuccessRate, 50)
	requireStat(t, "KPI 缓存命中率", res.KPI.CacheHitRate, 25)
	metrics := GroupStat{
		Total: 3, Success: 1, Error: 1, Running: 1, SuccessRate: 50,
		Prompt: 12, Completion: 6, TotalTokens: 18, Cached: 3, CacheHitRate: 25,
		AvgTps: 10, MaxTps: 80, AvgFirstChunkMs: 1.25, P95FirstChunkMs: 1.25,
		AvgProxyMs: 1, Retries: 3,
	}
	for _, tc := range []struct {
		groups []GroupStat
		name   string
		model  string
	}{
		{res.ByModel, "gpt-4o-2024", ""},
		{res.ByProvider, "prov-a", ""},
		{res.ByKey, "admin", ""},
		{res.ByName, "gpt-4o", ""},
		{res.ByUserAgent, "-", ""},
		{res.ByModelProvider, "gpt-4o · prov-a", "gpt-4o"},
		{res.ByProviderModel, "gpt-4o-2024 · prov-a", "gpt-4o-2024"},
	} {
		want := metrics
		want.Name = tc.name
		if tc.model != "" {
			want.Model, want.Provider = tc.model, "prov-a"
		}
		requireStat(t, tc.name, tc.groups, []GroupStat{want})
	}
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
			l.Usage = statsUsage(1000, 100, 200)
			setStatsRates(&l, 3, 0.3, 15)
			l.Tps = 12
			l.FirstChunkTime = 150 * time.Millisecond
		}
		return l
	}

	check := func(name string, mixed bool, currency string, wantCost float64, logs ...models.ChatLog) {
		t.Run(name, func(t *testing.T) {
			res := hourlyStats(logs...)
			requireStat(t, "MixedCurrency", res.KPI.MixedCurrency, mixed)
			requireStat(t, "Currency", res.KPI.Currency, currency)
			requireStatNear(t, "KPI.Cost 应保留既有数值", res.KPI.Cost, wantCost, 1e-12)

			refLogs := slices.Clone(logs)
			for i := range refLogs {
				refLogs[i].Currency = currency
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
	check("全空零成本", false, "", 0, mk(1, "", false), mk(2, "", false))
	check("全空但有非零成本仍不混币且 Currency 为空", false, "", 0.00573, mk(1, "", true), mk(2, "", false))
	check("空串零成本不影响同币种判断", false, "CNY", 0.00573, mk(1, "", false), mk(2, "CNY", true))
	check("同一非空币种不混币", false, "CNY", 0.01146, mk(1, "CNY", true), mk(2, "CNY", true))
	check("空串非零成本在前遇 CNY 标记混币", true, "CNY", 0.01146, mk(1, "", true), mk(2, "CNY", true))
	check("USD 在前遇空串非零成本标记混币", true, "USD", 0.01146, mk(1, "USD", true), mk(2, "", true))
	check("不同已知币种标记混币", true, "CNY", 0.01719, mk(1, "CNY", true), mk(2, "USD", true), mk(3, "CNY", true))
	check("未知非零币种与已知混用标记混币", true, "CNY", 0.01146, mk(1, "CNY", true), mk(2, "JPY", true))
	check("单一未知非零币种不混币", false, "JPY", 0.01146, mk(1, "JPY", true), mk(2, "JPY", true))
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
	res := hourlyStats(
		logAt(1, time.Now(), consts.StatusRunning),
		logAt(2, time.Now(), consts.StatusRunning),
	)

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
		l := timedLog(1, base.Add(offset), status, tps, fc)
		l.Usage = statsUsage(tokens/2, 0, tokens-tokens/2)
		return l
	}

	res := hourlyStats(
		mk(0, consts.StatusSuccess, 100, 10, 100*time.Millisecond),
		mk(time.Minute, consts.StatusError, 50, 0, 0),
		mk(2*time.Hour+2*time.Minute, consts.StatusSuccess, 200, 20, 300*time.Millisecond),
	)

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
	l := logAt(1, statsBaseTime(), consts.StatusSuccess)
	l.Usage = statsUsage(1000, 400, 200)
	setStatsRates(&l, 3, 0.3, 15)

	res := hourlyStats(l)
	requireStat(t, "趋势桶数", len(res.Trend), 1)
	want := (600*3 + 400*0.3 + 200*15) / 1e6 // = 0.00522
	requireStatNear(t, "桶 Cost（三档计价）", res.Trend[0].Cost, want, 1e-12)
	requireStat(t, "KPI.Currency", res.KPI.Currency, "CNY")
}

func TestAggregateGroupsSortedByTotalThenName(t *testing.T) {
	t.Parallel()
	base := time.Now()
	mk := func(name, provider string, status string) models.ChatLog {
		l := timedLog(1, base, status, 5, 200*time.Millisecond)
		l.Name = name
		l.ProviderName = provider
		l.Usage = statsUsage(100, 10, 20)
		l.ProxyTime = 400 * time.Millisecond
		return l
	}

	res := hourlyStats(
		mk("beta", "p1", consts.StatusSuccess),
		mk("beta", "p1", consts.StatusError),
		mk("alpha", "p2", consts.StatusSuccess),
		mk("alpha", "p2", consts.StatusSuccess),
		mk("gamma", "p3", consts.StatusRunning),
	)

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

func routedLog(name, model, provider string) models.ChatLog {
	l := logAt(1, statsBaseTime(), consts.StatusSuccess)
	l.Name, l.ProviderModel, l.ProviderName = name, model, provider
	return l
}

func TestAggregateByNameProvider(t *testing.T) {
	t.Parallel()
	mk := func(name, provider string, tps float64, first time.Duration) models.ChatLog {
		l := routedLog(name, name+"-v1", provider)
		l.Tps, l.FirstChunkTime = tps, first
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
	reRouted := hourlyStats(logs[:2]...)
	requireGroupTotals(t, "同一请求名下的不同上游模型", reRouted.ByModelProvider, map[string]int64{"claude · 快上游": 2})
}

func providerModelLogs() []models.ChatLog {
	logs := []models.ChatLog{
		routedLog("chat", "gpt-4o", "openai"),
		routedLog("chat", "gpt-4o-mini", "openai"),
		routedLog("chat", "claude-sonnet", "anthropic"),
		routedLog("chat", "claude-sonnet", "proxy-a"),
	}
	for i, tokens := range []int64{10, 20, 40, 80} {
		logs[i].Usage = statsUsage(tokens, 0, 0)
	}
	return logs
}

func TestAggregateByProviderModel(t *testing.T) {
	t.Parallel()
	res := hourlyStats(providerModelLogs()...)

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
	tokensByName := func(groups []GroupStat) map[string]int64 {
		sums := map[string]int64{}
		for _, g := range groups {
			sums[g.Name] += g.TotalTokens
		}
		return sums
	}
	requireStat(t, "byModel", sumByModel, tokensByName(res.ByModel))
	requireStat(t, "byProvider", sumByProvider, tokensByName(res.ByProvider))
}

func TestAggregateByModelUsesProviderModel(t *testing.T) {
	t.Parallel()
	logs := providerModelLogs()[:3]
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

func TestAggregateJointLabelDashesEmptyParts(t *testing.T) {
	t.Parallel()
	logs := []models.ChatLog{
		routedLog("", "", "p"),
		routedLog("m", "m1", ""),
		routedLog("", "", ""),
	}
	logs[1].Usage = statsUsage(5, 0, 0)
	emptyProvider := hourlyStats(logs[1])
	requireStat(t, "空供应商", len(emptyProvider.ByProviderModel), 1)
	requireJointGroup(t, emptyProvider.ByProviderModel, "m1", "-")
	requireGroupTotals(t, "空名联合分组", hourlyStats(logs...).ByModelProvider, map[string]int64{
		"- · p": 1,
		"m · -": 1,
		"- · -": 1,
	})
	blank := hourlyStats(logs[2])
	for _, g := range [][]GroupStat{blank.ByName, blank.ByModel, blank.ByProvider, blank.ByUserAgent} {
		requireGroupTotals(t, "空名称", g, map[string]int64{"-": 1})
	}
}

func TestAggregateByKeyLabels(t *testing.T) {
	t.Parallel()
	a := logAt(1, time.Now(), consts.StatusSuccess)
	a.AuthKeyID = 0 // admin
	b := logAt(2, time.Now(), consts.StatusSuccess)
	b.AuthKeyID = 42

	res := hourlyStats(a, b)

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

	res := hourlyStats(
		mkErr(1, base, "p1", "gpt", `status: 429, body: rate limited`),
		mkErr(2, base, "p2", "claude", `status: 429, body: rate limited`),
		mkErr(3, base.Add(time.Hour), "p1", "gpt", `status: 402, body: insufficient balance`),
		logAt(4, base, consts.StatusSuccess),
	)

	requireStat(t, "错误类别数", len(res.Errors), 2)
	first, second := res.Errors[0], res.Errors[1]
	requireStat(t, "按数量降序的首个错误码", first.Code, "429")
	requireStat(t, "429 数量", first.Count, 2)
	requireStat(t, "第二个错误码", second.Code, "402")
	requireStat(t, "402 数量", second.Count, 1)
	requireStat(t, "429 供应商", first.Providers, []CountItem{{"p1", 1}, {"p2", 1}})
	requireStat(t, "429 模型", first.Models, []CountItem{{"claude", 1}, {"gpt", 1}})
	requireStat(t, "429 样本", first.Samples, []ErrorSample{
		{ID: 1, CreatedAt: base.UnixMilli(), Error: "status: 429, body: rate limited"},
		{ID: 2, CreatedAt: base.UnixMilli(), Error: "status: 429, body: rate limited"},
	})
	requireStat(t, "错误趋势只填 Ts 与 Error", res.ErrorTrend, []TrendPoint{
		{Ts: base.UnixMilli(), Error: 2},
		{Ts: base.Add(time.Hour).UnixMilli(), Error: 1},
	})
}

func TestAggregateErrorTrendObservedWindow(t *testing.T) {
	t.Parallel()
	base := statsBaseTime()
	res := hourlyStats(
		logAt(1, base.Add(4*time.Hour), consts.StatusSuccess),
		logAt(2, base.Add(3*time.Hour), consts.StatusError),
		logAt(3, base.Add(2*time.Hour), consts.StatusRunning),
		logAt(4, base.Add(time.Hour), consts.StatusError),
		logAt(5, base, consts.StatusSuccess),
	)
	requireHourlyTotals(t, res.Trend, base.UnixMilli(), 1, 1, 1, 1, 1)
	want := []TrendPoint{
		{Ts: base.Add(time.Hour).UnixMilli(), Error: 1},
		{Ts: base.Add(2 * time.Hour).UnixMilli()},
		{Ts: base.Add(3 * time.Hour).UnixMilli(), Error: 1},
	}
	requireStat(t, "错误趋势只补首末错误之间的空桶", res.ErrorTrend, want)
}

func TestAggregateErrorSampleCap(t *testing.T) {
	t.Parallel()
	check := func(n int, message string, distinct bool, wantGroups int) {
		t.Helper()
		logs := make([]models.ChatLog, n)
		for i := range logs {
			l := logAt(uint(i+1), statsBaseTime(), consts.StatusError)
			l.Error = message
			if distinct {
				l.ProviderName = fmt.Sprintf("prov-%d", i+1)
				l.ProviderModel = fmt.Sprintf("model-%d", i+1)
				l.Name = l.ProviderModel
			}
			logs[i] = l
		}
		groups := hourlyStats(logs...).Errors
		requireStat(t, "错误类别数", len(groups), 1)
		requireStat(t, "错误计数", groups[0].Count, int64(n))
		requireStat(t, "样本上限", len(groups[0].Samples), maxErrorSamples)
		requireStat(t, "受影响供应商数", len(groups[0].Providers), wantGroups)
		requireStat(t, "受影响模型数", len(groups[0].Models), wantGroups)
	}
	check(10, "status: 500, body: boom", false, 1)
	check(7, "status: 429, body: rate limited", true, topGroupLimit)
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
		l := timedLog(uint(i), base, consts.StatusSuccess, float64(i*10), time.Duration(i*100)*time.Millisecond)
		l.ProxyTime = time.Duration(i) * time.Second
		logs = append(logs, l)
	}
	for i := 11; i <= 12; i++ {
		l := timedLog(uint(i), base, consts.StatusError, 999, 9*time.Second)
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
	for i := range logs {
		a.add(&logs[i])
	}
	for _, pool := range []reservoirP95{a.byName.item(logs[0].Name).p95Samples, a.first.res} {
		requireStat(t, "采样 seen", pool.seen, len(logs))
		requireStat(t, "采样上限", len(pool.sample), reservoirP95K)
	}
	const exactP95Millis = 2844.0
	res := a.result(StatsFilter{}, false)
	fc := res.Latency.FirstChunk
	requireStat(t, "全量直方图", fc.Histogram.Total, int64(len(logs)))
	requireStatNear(t, "分组 P95", res.ByName[0].P95FirstChunkMs, exactP95Millis, exactP95Millis*0.1)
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
		l := timedLog(id, base.Add(offset), status, tps, fc)
		l.CompletionTokens = 123
		l.PromptTokens = 456
		return l
	}

	res := hourlyStats(
		mk(1, 0, consts.StatusSuccess, 10, 300*time.Millisecond),
		mk(2, time.Minute, consts.StatusSuccess, 50, 100*time.Millisecond),
		mk(3, 2*time.Minute, consts.StatusSuccess, 30, 200*time.Millisecond),
		mk(4, 3*time.Minute, consts.StatusError, 999, 900*time.Millisecond),
	)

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
	check := func(scores []float64, want []uint) {
		t.Helper()
		logs := make([]models.ChatLog, len(scores))
		for i, score := range scores {
			logs[i] = logAt(uint(i+1), base.Add(time.Duration(i+1)*time.Second), consts.StatusSuccess)
			logs[i].Tps = score
		}
		res := hourlyStats(logs...)
		requireStat(t, "TPS 榜上限", len(res.TopTps), leaderboardLimit)
		requireLeaderboardIDs(t, "TPS 并列", res.TopTps, want...)
		requireLeaderboardIDs(t, "首包并列", res.Slowest, firstK...)
	}
	check(increasing, []uint{25, 24, 23, 22, 21, 20, 19, 18, 17, 16})
	check([]float64{5, 5, 5, 5, 9, 9, 9, 9, 9, 9, 1, 3}, []uint{5, 6, 7, 8, 9, 10, 1, 2, 3, 4})
	check([]float64{7, 7, 7, 7, 7, 7, 7, 7, 7, 7, 7, 7}, firstK)
	// 榜满后替换末位、插入中间、追平边界，先到的同分项仍然在前。
	check([]float64{3, 1, 4, 1, 5, 9, 2, 6, 5, 3, 5, 8, 9, 3, 4},
		[]uint{6, 13, 12, 8, 5, 9, 11, 3, 15, 1})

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
	unchanged := func(name string, in []TrendPoint, bucket time.Duration) {
		t.Run(name, func(t *testing.T) {
			got := normalizeTrendSeries(slices.Clone(in), bucket, 0, 0)
			requireStat(t, name, got, in)
		})
	}
	unchanged("空切片原样返回", nil, time.Hour)
	unchanged("bucket<=0 原样返回", []TrendPoint{{Ts: 1}, {Ts: 2}}, 0)
	unchanged("桶宽不足 1ms 原样返回", []TrendPoint{{Ts: 1}, {Ts: 2}}, 500*time.Microsecond)

	step := time.Hour.Milliseconds()
	point := func(hour, total int64) TrendPoint {
		return TrendPoint{Ts: hour * step, Total: total}
	}
	check := func(name string, in []TrendPoint, start, end, wantStart int64, totals []int64) {
		t.Run(name, func(t *testing.T) {
			got := normalizeTrendSeries(in, time.Hour, start, end)
			requireHourlyTotals(t, got, wantStart, totals...)
		})
	}
	check("中间补齐", []TrendPoint{point(0, 1), point(3, 2)}, 0, 0, 0, []int64{1, 0, 0, 2})
	check("相邻", []TrendPoint{point(0, 0), point(1, 0)}, 0, 0, 0, []int64{0, 0})
	check("两端补齐", []TrendPoint{point(10, 1), point(12, 1)}, 8*step, 14*step, 8*step, []int64{0, 0, 1, 0, 1, 0, 0})
	check("收窄不丢数据", []TrendPoint{point(10, 1), point(12, 2)}, 11*step, 12*step, 10*step, []int64{1, 0, 2})
	check("错位对齐", []TrendPoint{point(10, 1)}, 9*step-1, 10*step, 9*step, []int64{0, 1})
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

func TestAggregateErrorNameCounts(t *testing.T) {
	t.Parallel()
	var counts nameCounts
	requireStat(t, "nil", counts.top(5), []CountItem{})
	counts = make(nameCounts)
	for _, tc := range []struct {
		name string
		want []CountItem
	}{
		{"a", []CountItem{{"a", 1}}},
		{"a", []CountItem{{"a", 2}}},
		{"b", []CountItem{{"a", 2}, {"b", 1}}},
		{"", []CountItem{{"a", 2}, {"-", 1}, {"b", 1}}},
	} {
		counts.add(tc.name)
		requireStat(t, tc.name, counts.top(5), tc.want)
	}
	counts = nameCounts{"b": 1, "a": 3, "d": 3, "c": 2}
	got := counts.top(3)
	requireStat(t, "并列排序与截取", got, []CountItem{{"a", 3}, {"d", 3}, {"c", 2}})
	got[0].Count = 99
	requireStat(t, "截取不影响后续结果", counts.top(2), []CountItem{{"a", 3}, {"d", 3}})
	requireStat(t, "不足上限", nameCounts{"x": 1}.top(5), []CountItem{{"x", 1}})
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
	check := func(name string, rows, limit int, truncated bool, wantIDs ...uint) {
		t.Run(name, func(t *testing.T) {
			setupStatsDB(t)
			setStatsScanLimit(t, limit)
			base := statsBaseTime()
			for i := 1; i <= rows; i++ {
				insertStatsLogs(t, logAt(uint(i), base.Add(time.Duration(i)*time.Minute), consts.StatusSuccess))
			}
			logs := loadStatsLogs(t, StatsFilter{}, truncated)
			requireStat(t, "返回日志数", len(logs), len(wantIDs))
			for i, id := range wantIDs {
				if logs[i].ID != id || (i > 0 && !logs[i-1].CreatedAt.After(logs[i].CreatedAt)) {
					t.Fatalf("按 created_at 倒序期望 ID %v，第 %d 行实得 ID %d 时间 %v", wantIDs, i+1, logs[i].ID, logs[i].CreatedAt)
				}
			}
		})
	}
	check("无筛选按 created_at 倒序", 3, StatsScanLimit, false, 3, 2, 1)
	check("截断保留最新记录", 4, 2, true, 4, 3)
}

func TestLoadChatLogsFilters(t *testing.T) {
	setupStatsKeys(t)
	base := statsBaseTime()
	row := func(id uint, status, name, suffix string, key uint) models.ChatLog {
		l := logAt(id, base.Add(time.Duration(id)*time.Minute), status)
		l.Name, l.ProviderName, l.ProviderModel = name, "prov-"+suffix, "m-"+suffix
		l.UserAgent, l.AuthKeyID = "ua-"+suffix, key
		return l
	}
	seed := []models.ChatLog{
		row(1, consts.StatusSuccess, "gpt-4o", "a", 1),
		row(2, consts.StatusError, "claude", "b", 2),
		row(3, consts.StatusRunning, "gpt-4o", "a", 0),
	}
	insertStatsLogs(t, seed...)

	check := func(name string, filter StatsFilter, want int) {
		t.Run(name, func(t *testing.T) {
			assertSameStats(t, filter, want, false)
			requireStat(t, "内存筛选", Aggregate(seed, filter).KPI.Total, int64(want))
		})
	}
	check("按状态", StatsFilter{Statuses: []string{consts.StatusError}}, 1)
	check("按状态多值", StatsFilter{Statuses: []string{consts.StatusError, consts.StatusRunning}}, 2)
	check("按供应商精确", StatsFilter{Providers: []string{"prov-a"}}, 2)
	check("按供应商多值（OR）", StatsFilter{Providers: []string{"prov-a", "prov-b"}}, 3)
	check("按模型精确", StatsFilter{Models: []string{"m-b"}}, 1)
	check("按请求名精确", StatsFilter{Names: []string{"gpt-4o"}}, 2)
	check("按 UA 精确", StatsFilter{UserAgents: []string{"ua-b"}}, 1)
	check("供应商前缀不命中", StatsFilter{Providers: []string{"prov"}}, 0)
	check("模型前缀不命中", StatsFilter{Models: []string{"m"}}, 0)
	check("请求名前缀不命中", StatsFilter{Names: []string{"gpt"}}, 0)
	check("UA 前缀不命中", StatsFilter{UserAgents: []string{"ua"}}, 0)
	check("按 KeyID", StatsFilter{KeyIDs: []uint{2}}, 1)
	check("按 KeyID 多值", StatsFilter{KeyIDs: []uint{2, 0}}, 2)
	check("按窗口 From", StatsFilter{From: base.Add(150 * time.Second)}, 1)
	check("按窗口 To（右开）", StatsFilter{To: base.Add(2 * time.Minute)}, 1)
	check("按窗口 From+To", StatsFilter{From: base.Add(90 * time.Second), To: base.Add(150 * time.Second)}, 1)
	check("混合筛选无结果", StatsFilter{Providers: []string{"prov-a"}, Statuses: []string{consts.StatusError}}, 0)
}

func TestComputeStats(t *testing.T) {
	setupStatsDB(t)
	base := statsBaseTime()
	ok := logAt(1, base, consts.StatusSuccess)
	ok.Usage = statsUsage(100, 0, 50)
	ok.InputPrice = 1
	bad := logAt(2, base.Add(time.Minute), consts.StatusError)
	bad.Error = `status: 429, body: rate limited`

	insertStatsLogs(t, ok, bad)
	res := assertSameStats(t, StatsFilter{}, 2, false)
	requireStat(t, "成功数", res.KPI.Success, 1)
	requireStat(t, "失败数", res.KPI.Failed, 1)
	requireStat(t, "成功率", res.KPI.SuccessRate, 50)
	requireStat(t, "错误类别数", len(res.Errors), 1)
	requireStat(t, "错误码", res.Errors[0].Code, "429")

	f := StatsFilter{From: base, To: base.Add(4 * time.Hour), Granularity: "1h"}
	res = assertSameStats(t, f, 2, false)
	requireHourlyTotals(t, res.Trend, base.UnixMilli(), 2, 0, 0, 0)
	requireStat(t, "错误序列桶数", len(res.ErrorTrend), 4)
	for i, p := range res.Trend {
		requireStat(t, "错误桶", res.ErrorTrend[i], TrendPoint{Ts: p.Ts, Error: p.Error})
	}

	setStatsScanLimit(t, 1)
	res = assertSameStats(t, f, 1, true)
	requireHourlyTotals(t, res.Trend, base.UnixMilli(), 1)
	requireStat(t, "触顶只保留最新错误", res.ErrorTrend, []TrendPoint{{Ts: base.UnixMilli(), Error: 1}})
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

func setupStatsKeys(t *testing.T, names ...string) []models.AuthKey {
	t.Helper()
	setupStatsDB(t)
	requireNoError(t, models.DB.AutoMigrate(&models.AuthKey{}))
	keys := make([]models.AuthKey, len(names))
	for i, name := range names {
		keys[i] = models.AuthKey{Name: name, Key: fmt.Sprintf("test-key-%d", i)}
		requireNoError(t, models.DB.Create(&keys[i]).Error)
	}
	return keys
}

func resolvedKeyGroups(t *testing.T, groups []GroupStat) []GroupStat {
	t.Helper()
	res := StatsResult{ByKey: groups}
	resolveKeyGroups(t.Context(), &res)
	return res.ByKey
}

func TestResolveKeyGroups(t *testing.T) {
	keys := setupStatsKeys(t, "  前端项目  ", "后端项目", "   ")
	blank := fmt.Sprint(keys[2].ID)
	groups := resolvedKeyGroups(t, []GroupStat{
		{Name: "admin"},
		{Name: "-"},
		{Name: fmt.Sprint(keys[0].ID)},
		{Name: blank},
		{Name: "999999"},
	})
	requireGroupTotals(t, "密钥解析", groups, map[string]int64{
		"admin": 0, "-": 0, "前端项目": 0, blank: 0, "999999": 0,
	})
}

func TestResolveKeyGroupsNoIDs(t *testing.T) {
	setupStatsDB(t)
	groups := resolvedKeyGroups(t, []GroupStat{{Name: "admin"}, {Name: "-"}})
	requireStat(t, "无数字 ID 保持顺序", groups, []GroupStat{{Name: "admin"}, {Name: "-"}})
}

func TestResolveKeyGroupsQueryErrorKeepsIDs(t *testing.T) {
	setupStatsKeys(t)
	requireNoError(t, models.DB.Exec("DROP TABLE auth_keys").Error)
	groups := resolvedKeyGroups(t, []GroupStat{{Name: "7"}})
	requireStat(t, "查询失败保留 ID", groups, []GroupStat{{Name: "7"}})
}

func TestComputeStatsResolvesKeyGroups(t *testing.T) {
	keys := setupStatsKeys(t, "报表项目")
	l := logAt(1, time.Now(), consts.StatusSuccess)
	l.AuthKeyID = keys[0].ID
	insertStatsLogs(t, l)

	res := assertSameStats(t, StatsFilter{}, 1, false)
	requireGroupTotals(t, "密钥名", res.ByKey, map[string]int64{"报表项目": 1})
}

func TestResolveKeyGroupsMergesSameName(t *testing.T) {

	keys := setupStatsKeys(t, "同一项目", "同一项目")

	groups := resolvedKeyGroups(t, []GroupStat{
		{
			Name:  fmt.Sprint(keys[0].ID),
			Total: 3, Success: 2, Error: 1, Prompt: 100, Completion: 10,
			TotalTokens: 110, Cached: 40, Retries: 1, Cost: 1.5,
			AvgTps: 10, AvgFirstChunkMs: 100, AvgProxyMs: 200, MaxTps: 30, P95FirstChunkMs: 300,
		},
		{
			Name:  fmt.Sprint(keys[1].ID),
			Total: 5, Success: 4, Error: 1, Prompt: 300, Completion: 30,
			TotalTokens: 330, Cached: 60, Retries: 2, Cost: 2.5,
			AvgTps: 20, AvgFirstChunkMs: 200, AvgProxyMs: 400, MaxTps: 50, P95FirstChunkMs: 250,
		},
	})

	requireStat(t, "同名分组合并", groups, []GroupStat{{
		Name: "同一项目", Total: 8, Success: 6, Error: 2, SuccessRate: 75,
		Prompt: 400, Completion: 40, TotalTokens: 440, Cached: 100, CacheHitRate: 25,
		Retries: 3, Cost: 4, MaxTps: 50, P95FirstChunkMs: 300,
		AvgTps: 100.0 / 6, AvgFirstChunkMs: 1000.0 / 6, AvgProxyMs: 2000.0 / 6,
	}})
}

func TestResolveKeyGroupsKeepsDistinctNames(t *testing.T) {

	keys := setupStatsKeys(t, "甲项目", "乙项目")

	groups := resolvedKeyGroups(t, []GroupStat{
		{Name: fmt.Sprint(keys[0].ID), Total: 1},
		{Name: fmt.Sprint(keys[1].ID), Total: 2},
	})

	requireStat(t, "不同项目按总量排序", groups, []GroupStat{
		{Name: "乙项目", Total: 2},
		{Name: "甲项目", Total: 1},
	})
}

func TestWeightedMean(t *testing.T) {
	t.Parallel()
	check := func(name string, a, b float64, aCount, bCount int64, want float64) {
		t.Run(name, func(t *testing.T) {
			got := weightedMean(a, aCount, b, bCount)
			requireStatNear(t, "weightedMean", got, want, 1e-9)
		})
	}
	check("等权", 10, 20, 1, 1, 15)
	check("按计数加权", 10, 20, 1, 3, 17.5)
	check("b 计数为 0 时取 a", 7, 99, 5, 0, 7)
	check("a 计数为 0 时取 b", 99, 7, 0, 5, 7)
	check("两组都为 0 时返回 0 而非 NaN", 5, 5, 0, 0, 0)
}

func TestMergeGroupStatsTakesLargerMaxima(t *testing.T) {
	t.Parallel()
	a := GroupStat{Name: "x", Success: 1, MaxTps: 10, P95FirstChunkMs: 100}
	b := GroupStat{Name: "x", Success: 1, MaxTps: 99, P95FirstChunkMs: 999}
	got := mergeGroupStats(a, b)

	requireStat(t, "MaxTps 较大值", got.MaxTps, 99)
	requireStat(t, "P95 上界", got.P95FirstChunkMs, 999)
}

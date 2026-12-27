package service

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/atopos31/llmio/consts"
	"github.com/atopos31/llmio/models"
	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
)

// ---------------------------------------------------------------------------
// 测试辅助
// ---------------------------------------------------------------------------

func openTempSQLite(t *testing.T, filename string, model any) *gorm.DB {
	t.Helper()
	path := filepath.Join(t.TempDir(), filename)
	db, err := gorm.Open(sqlite.Open(path), &gorm.Config{})
	if err != nil {
		t.Fatalf("open %s: %v", filename, err)
	}
	// 必须先关连接再让 t.TempDir 清理：Windows 上文件被占用时清理会失败。
	// t.Cleanup 为 LIFO，此处注册晚于 TempDir，因此会先于它执行。
	t.Cleanup(func() {
		if sqlDB, err := db.DB(); err == nil {
			_ = sqlDB.Close()
		}
	})
	if err := db.AutoMigrate(model); err != nil {
		t.Fatalf("migrate %s: %v", filename, err)
	}
	return db
}

func setupStatsDB(t *testing.T) {
	t.Helper()
	db := openTempSQLite(t, "stats.db", &models.ChatLog{})
	prev := models.DB
	models.DB = db
	t.Cleanup(func() { models.DB = prev })
}

func statsBaseTime() time.Time {
	return time.Date(2026, 9, 29, 10, 0, 0, 0, time.UTC)
}

func requireStat[T comparable](t *testing.T, field string, got, want T) {
	t.Helper()
	if got != want {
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

// ---------------------------------------------------------------------------
// 分桶
// ---------------------------------------------------------------------------

func TestResolveBucket(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name        string
		granularity string
		span        time.Duration
		want        time.Duration
		wantErr     bool
	}{
		// span/60 <= 5m 时取最小档位
		{name: "auto 极小跨度取最小档", granularity: BucketAuto, span: time.Minute, want: 5 * time.Minute},
		{name: "auto 空字符串等同 auto", granularity: "", span: time.Minute, want: 5 * time.Minute},
		// 1h 的跨度 → want=1m → 首个 >= 1m 的档位是 5m
		{name: "auto 一小时跨度", granularity: "auto", span: time.Hour, want: 5 * time.Minute},
		// 30d → want=12h → 首个 >= 12h 的是 12h
		{name: "auto 30 天跨度落到 12h", granularity: "auto", span: 30 * 24 * time.Hour, want: 12 * time.Hour},
		// 365d → want=146h，仍能被最大档 7d(168h) 覆盖，由阶梯内命中
		{name: "auto 超长跨度落到最大档", granularity: "auto", span: 365 * 24 * time.Hour, want: 7 * 24 * time.Hour},
		// 600d → want=240h > 168h，阶梯全部不足，走兜底返回最大档
		{name: "auto 跨度超出最大档覆盖范围时走兜底", granularity: "auto", span: 600 * 24 * time.Hour, want: 7 * 24 * time.Hour},
		// 零跨度 → want=0 → 取最小档位
		{name: "auto 零跨度取最小档", granularity: "auto", span: 0, want: 5 * time.Minute},

		// 显式档位
		{name: "显式 5m", granularity: "5m", span: time.Hour, want: 5 * time.Minute},
		{name: "显式 15m", granularity: "15m", span: time.Hour, want: 15 * time.Minute},
		{name: "显式 30m", granularity: "30m", span: time.Hour, want: 30 * time.Minute},
		{name: "显式 1h", granularity: "1h", span: time.Hour, want: time.Hour},
		{name: "显式 2h（auto 之外单独可达，本实现与阶梯同集）", granularity: "2h", span: time.Hour, want: 2 * time.Hour},
		{name: "显式 6h", granularity: "6h", span: time.Hour, want: 6 * time.Hour},
		{name: "显式 12h", granularity: "12h", span: time.Hour, want: 12 * time.Hour},
		{name: "显式 1d", granularity: "1d", span: time.Hour, want: 24 * time.Hour},
		{name: "显式 7d", granularity: "7d", span: time.Hour, want: 7 * 24 * time.Hour},

		{name: "非法档位报错", granularity: "3m", span: time.Hour, wantErr: true},
		{name: "空档位以外的乱值报错", granularity: "1y", span: time.Hour, wantErr: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := ResolveBucket(tc.granularity, tc.span)
			if (err != nil) != tc.wantErr {
				t.Fatalf("ResolveBucket(%q, %v) = (%v, %v)，wantErr=%v", tc.granularity, tc.span, got, err, tc.wantErr)
			}
			if !tc.wantErr {
				requireStat(t, "分桶宽度", got, tc.want)
			}
		})
	}
}

// TestBucketLadderIsSingleSourceOfTruth 守住"显式档位与 auto 阶梯同集合"这条约定。
// 若哪天有人只往其中一处加档位，本测试会红。
func TestBucketLadderIsSingleSourceOfTruth(t *testing.T) {
	t.Parallel()

	names := BucketGranularities()
	if len(names) != len(bucketLadder) {
		t.Fatalf("BucketGranularities 长度 %d 与阶梯 %d 不一致", len(names), len(bucketLadder))
	}
	if len(bucketByName) != len(bucketLadder) {
		t.Fatalf("档位名重复：map 有 %d 项，阶梯有 %d 项", len(bucketByName), len(bucketLadder))
	}
	for i, s := range bucketLadder {
		if names[i] != s.name {
			t.Fatalf("第 %d 项名称不符：%q != %q", i, names[i], s.name)
		}
		if got, ok := bucketByName[s.name]; !ok || got != s.d {
			t.Fatalf("档位 %q 未正确登记：%v %v", s.name, got, ok)
		}
		if i > 0 && bucketLadder[i-1].d >= s.d {
			t.Fatalf("阶梯必须严格升序：%v >= %v", bucketLadder[i-1].d, s.d)
		}
	}
}

// ---------------------------------------------------------------------------
// 分位数
// ---------------------------------------------------------------------------

func TestPercentile(t *testing.T) {
	t.Parallel()

	sorted := []float64{1, 2, 3, 4, 5, 6, 7, 8, 9, 10}

	tests := []struct {
		name string
		in   []float64
		p    float64
		want float64
	}{
		// 最近秩：idx = floor((n-1)*p)，非插值
		{name: "空切片返回 0", in: nil, p: 0.5, want: 0},
		{name: "p=0 取首项", in: sorted, p: 0, want: 1},
		{name: "p 为负也取首项", in: sorted, p: -1, want: 1},
		{name: "p=1 取末项", in: sorted, p: 1, want: 10},
		{name: "p 大于 1 也取末项", in: sorted, p: 2, want: 10},
		{name: "P50 of 10 项 = idx 4", in: sorted, p: 0.50, want: 5},
		{name: "P90 of 10 项 = idx 8", in: sorted, p: 0.90, want: 9},
		{name: "P95 of 10 项 = idx 8", in: sorted, p: 0.95, want: 9},
		{name: "P99 of 10 项 = idx 8", in: sorted, p: 0.99, want: 9},
		{name: "单项切片任意 p", in: []float64{42}, p: 0.5, want: 42},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := Percentile(tc.in, tc.p); got != tc.want {
				t.Fatalf("want %v, got %v", tc.want, got)
			}
		})
	}
}

func TestSortFloats(t *testing.T) {
	t.Parallel()
	v := []float64{3, 1, 2}
	SortFloats(v)
	if v[0] != 1 || v[1] != 2 || v[2] != 3 {
		t.Fatalf("未升序：%v", v)
	}
}

// ---------------------------------------------------------------------------
// 错误归类
// ---------------------------------------------------------------------------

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
		// JSON 体中 "status":500 的引号在冒号前，不应误命中
		{name: "JSON body 不误命中", in: `status: 200, body: {"status":500}`, want: 200, wantOK: true},
		{name: "纯文本无状态码", in: `All retry failed, trace ID: abc`, wantOK: false},
		{name: "空串", in: ``, wantOK: false},
		{name: "只有 status 无数字", in: `status: abc`, wantOK: false},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, ok := ParseStatusCode(tc.in)
			if ok != tc.wantOK {
				t.Fatalf("wantOK %v, got %v (value %d)", tc.wantOK, ok, got)
			}
			if ok && got != tc.want {
				t.Fatalf("want %d, got %d", tc.want, got)
			}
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
		// 结构化状态码优先
		{name: "402 余额不足", in: `status: 402, body: {"error":"Insufficient Balance"}`, wantCode: "402", wantType: "余额不足"},
		{name: "429 限流", in: `status: 429, body: rate limited`, wantCode: "429", wantType: "限流"},
		{name: "401 鉴权", in: `status: 401, body: unauthorized`, wantCode: "401", wantType: "鉴权失败"},
		{name: "403 无权限", in: `status: 403, body: forbidden`, wantCode: "403", wantType: "无权限"},
		{name: "404 未找到", in: `status: 404, body: not found`, wantCode: "404", wantType: "上游未找到"},
		{name: "400 请求无效", in: `status: 400, body: bad`, wantCode: "400", wantType: "请求无效"},
		{name: "408 超时", in: `status: 408, body: request timeout`, wantCode: "timeout", wantType: "超时"},

		// 5xx 映射与区间兜底
		{name: "500 上游 5xx", in: `status: 500, body: boom`, wantCode: "5xx", wantType: "上游 5xx"},
		{name: "502 上游 5xx", in: `status: 502, body: bad gateway`, wantCode: "5xx", wantType: "上游 5xx"},
		{name: "503 上游 5xx", in: `status: 503, body: unavailable`, wantCode: "5xx", wantType: "上游 5xx"},
		{name: "504 上游 5xx", in: `status: 504, body: timeout`, wantCode: "5xx", wantType: "上游 5xx"},
		{name: "未列出的 5xx 走区间兜底", in: `status: 599, body: weird`, wantCode: "5xx", wantType: "上游 5xx"},
		{name: "未列出的 4xx 走区间兜底", in: `status: 418, body: teapot`, wantCode: "4xx", wantType: "上游 4xx"},

		// 状态码无对应类别时回落到正文规则（如 200 但正文含业务错误）
		{name: "200 且正文命中业务错误样本", in: `status: 200, body: response matched provider error sample "x"`, wantCode: "upstream-body", wantType: "上游业务错误"},
		{name: "200 且无正文特征归其他", in: `status: 200, body: fine`, wantCode: "other", wantType: "其他错误"},

		// 无状态码时的正文规则，顺序即优先级
		{name: "重试耗尽", in: `All retry failed, trace ID: abc123`, wantCode: "exhausted", wantType: "重试耗尽"},
		{name: "业务错误样本", in: `response matched provider error sample "quota"`, wantCode: "upstream-body", wantType: "上游业务错误"},
		{name: "超时", in: `context deadline exceeded`, wantCode: "timeout", wantType: "超时"},
		// 客户端断开必须排在"重试耗尽"之前：cancel 收尾的错误常带 All retry failed
		// 外壳，根因是对端先跑了，不能归成重试耗尽
		{name: "客户端断开（裸 cancel）", in: `context canceled`, wantCode: "client-cancel", wantType: "客户端断开"},
		{name: "客户端断开（英式拼写）", in: `context cancelled`, wantCode: "client-cancel", wantType: "客户端断开"},
		{name: "客户端断开压过重试耗尽外壳", in: `All retry failed: context canceled, trace ID: abc123`, wantCode: "client-cancel", wantType: "客户端断开"},
		{name: "客户端断开（P2 新文案）", in: `[response_stream] canceled by client or intermediary proxy`, wantCode: "client-cancel", wantType: "客户端断开"},
		// 防串位：deadline 类错误不含 cancel 串，仍归超时
		{name: "超时不被断开规则抢走", in: `context deadline exceeded while awaiting headers`, wantCode: "timeout", wantType: "超时"},
		{name: "超时（timed out）", in: `request timed out`, wantCode: "timeout", wantType: "超时"},
		{name: "超时（timeout 通用）", in: `i/o timeout`, wantCode: "timeout", wantType: "超时"},
		// 拨号超时同时含"网络"与"超时"特征，必须归为超时（顺序保证）
		{name: "拨号超时优先归超时", in: `dial tcp 1.2.3.4:443: i/o timeout`, wantCode: "timeout", wantType: "超时"},
		{name: "网络-连接被拒", in: `dial tcp: connection refused`, wantCode: "network", wantType: "网络错误"},
		{name: "网络-连接重置", in: `read: connection reset by peer`, wantCode: "network", wantType: "网络错误"},
		{name: "网络-DNS", in: `dial tcp: lookup api.example.com: no such host`, wantCode: "network", wantType: "网络错误"},
		{name: "网络-断管", in: `write: broken pipe`, wantCode: "network", wantType: "网络错误"},
		{name: "网络-EOF", in: `unexpected EOF`, wantCode: "network", wantType: "网络错误"},
		{name: "网络-裸 EOF", in: `EOF`, wantCode: "network", wantType: "网络错误"},

		{name: "完全无特征归其他", in: `something inexplicable happened`, wantCode: "other", wantType: "其他错误"},
		{name: "空串归其他", in: ``, wantCode: "other", wantType: "其他错误"},

		// 大小写不敏感
		{name: "错误文本大写也命中", in: `CONTEXT DEADLINE EXCEEDED`, wantCode: "timeout", wantType: "超时"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			class, sample := ClassifyError(tc.in)
			if class.Code != tc.wantCode {
				t.Fatalf("code: want %q, got %q", tc.wantCode, class.Code)
			}
			if class.Type != tc.wantType {
				t.Fatalf("type: want %q, got %q", tc.wantType, class.Type)
			}
			// 样本必须是原文的前缀（未超长时即原文）
			if len(tc.in) <= errorRawLimit && sample != tc.in {
				t.Fatalf("短文本样本应与原文一致：want %q, got %q", tc.in, sample)
			}
		})
	}
}

func TestClassifyErrorTruncatesSample(t *testing.T) {
	t.Parallel()

	big := strings.Repeat("x", 800)
	class, sample := ClassifyError(`status: 500, body: ` + big)
	if class.Code != "5xx" {
		t.Fatalf("want 5xx, got %q", class.Code)
	}
	if sample == "" {
		t.Fatal("样本不应为空")
	}
	if len([]rune(sample)) != errorRawLimit+1 { // +1 是省略号
		t.Fatalf("样本应截断到 %d 个字符加省略号，实得 %d", errorRawLimit, len([]rune(sample)))
	}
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
		// 按 rune 截断，不能切出无效 UTF-8
		{name: "多字节字符按 rune 截断", in: "中文测试内容", max: 3, want: "中文测…"},
		{name: "空串", in: "", max: 5, want: ""},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			requireStat(t, "Truncate", Truncate(tc.in, tc.max), tc.want)
		})
	}
}

// ---------------------------------------------------------------------------
// 计费
// ---------------------------------------------------------------------------

func TestCost(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name                                    string
		prompt, cached, completion              int64
		inputPrice, cacheReadPrice, outputPrice float64
		want                                    float64
	}{
		{
			name:           "三档分别计价",
			prompt:         1_000_000,
			cached:         200_000,
			completion:     500_000,
			inputPrice:     2,
			cacheReadPrice: 0.5,
			outputPrice:    4,
			want:           3.7, // (800000*2 + 200000*0.5 + 500000*4) / 1e6
		},
		{
			name:           "无缓存读",
			prompt:         1_000_000,
			completion:     1_000_000,
			inputPrice:     1,
			cacheReadPrice: 1,
			outputPrice:    1,
			want:           2,
		},
		{
			// 缓存 token 数大于 prompt 是数据异常，不能让非缓存部分变成负数
			name:           "缓存超过输入时非缓存部分钳到 0",
			prompt:         100_000,
			cached:         200_000,
			inputPrice:     100,
			cacheReadPrice: 1,
			want:           0.2, // 非缓存钳到 0：0*100 + 200000*1 = 200000 → 0.2
		},
		{name: "全零", want: 0},
		{
			name:       "负数单价",
			prompt:     1_000_000,
			inputPrice: -1,
			want:       -1,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			log := models.ChatLog{
				Usage: models.Usage{
					PromptTokens:        tc.prompt,
					CompletionTokens:    tc.completion,
					PromptTokensDetails: models.PromptTokensDetails{CachedTokens: tc.cached},
				},
				InputPrice:     tc.inputPrice,
				CacheReadPrice: tc.cacheReadPrice,
				OutputPrice:    tc.outputPrice,
			}
			requireStatNear(t, "Cost", Cost(log), tc.want, 1e-9)
		})
	}
}

// ---------------------------------------------------------------------------
// 筛选
// ---------------------------------------------------------------------------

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

		// 窗口为左闭右开
		{name: "From 之前被排除", f: StatsFilter{From: base.Add(time.Second)}, want: false},
		{name: "恰在 From 上保留", f: StatsFilter{From: base}, want: true},
		{name: "恰在 To 上排除", f: StatsFilter{To: base}, want: false},
		{name: "To 之后被排除", f: StatsFilter{To: base.Add(-time.Second)}, want: false},
		{name: "落在窗口内保留", f: StatsFilter{From: base.Add(-time.Hour), To: base.Add(time.Hour)}, want: true},

		// 状态精确匹配
		{name: "状态命中", f: StatsFilter{Statuses: []string{consts.StatusSuccess}}, want: true},
		{name: "状态多值其一命中", f: StatsFilter{Statuses: []string{consts.StatusError, consts.StatusSuccess}}, want: true},
		{name: "状态未命中", f: StatsFilter{Statuses: []string{consts.StatusError}}, want: false},
		{name: "状态不做子串匹配", f: StatsFilter{Statuses: []string{"succ"}}, want: false},

		// 供应商 / 模型 / 请求名 / UA 全部精确匹配，与 /api/logs 同口径。
		{name: "供应商精确命中", f: StatsFilter{Providers: []string{"prov-a"}}, want: true},
		{name: "供应商多值其一命中", f: StatsFilter{Providers: []string{"zzz", "prov-a"}}, want: true},
		{name: "供应商前缀不再命中", f: StatsFilter{Providers: []string{"prov"}}, want: false},
		{name: "供应商未命中", f: StatsFilter{Providers: []string{"other"}}, want: false},

		{name: "模型精确命中", f: StatsFilter{Models: []string{"gpt-4o-2024"}}, want: true},
		// 前缀不串味：筛 gpt-4o 带不进 gpt-4o-mini，也带不进 gpt-4o-2024
		{name: "模型前缀不再命中", f: StatsFilter{Models: []string{"gpt-4o"}}, want: false},
		{name: "模型同名不同后缀不命中", f: StatsFilter{Models: []string{"gpt-4o-mini"}}, want: false},
		{name: "模型未命中", f: StatsFilter{Models: []string{"claude"}}, want: false},

		{name: "请求名精确命中", f: StatsFilter{Names: []string{"gpt-4o"}}, want: true},
		{name: "请求名前缀不再命中", f: StatsFilter{Names: []string{"gpt"}}, want: false},
		{name: "请求名未命中", f: StatsFilter{Names: []string{"llama"}}, want: false},

		{name: "UA 精确命中", f: StatsFilter{UserAgents: []string{"claude-cli/1.0"}}, want: true},
		{name: "UA 前缀不再命中", f: StatsFilter{UserAgents: []string{"claude"}}, want: false},
		{name: "UA 未命中", f: StatsFilter{UserAgents: []string{"curl"}}, want: false},

		// KeyID 精确匹配，且 0（admin）可被显式选中
		{name: "KeyID 命中", f: StatsFilter{KeyIDs: []uint{7}}, want: true},
		{name: "KeyID 多值其一命中", f: StatsFilter{KeyIDs: []uint{1, 7}}, want: true},
		{name: "KeyID 未命中", f: StatsFilter{KeyIDs: []uint{99}}, want: false},
		{name: "KeyID 为 0 时未命中非 0 日志", f: StatsFilter{KeyIDs: []uint{0}}, want: false},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := tc.f.match(log); got != tc.want {
				t.Fatalf("want %v, got %v", tc.want, got)
			}
		})
	}
}

func TestStatsFilterMatchAdminKeyID(t *testing.T) {
	t.Parallel()
	l := logAt(1, time.Now(), consts.StatusSuccess)
	l.AuthKeyID = 0
	if !(StatsFilter{KeyIDs: []uint{0}}).match(l) {
		t.Fatal("KeyID 0（admin）应可被显式选中")
	}
}

func TestContainsExact(t *testing.T) {
	t.Parallel()

	if !containsExact([]string{"a", "b"}, "b") {
		t.Fatal("containsExact 应命中")
	}
	if containsExact([]string{"a", "b"}, "ab") {
		t.Fatal("containsExact 不应做子串匹配")
	}
	if containsExact([]string{"gpt"}, "gpt-4o") {
		t.Fatal("containsExact 不应让筛选词带进前缀同名的取值")
	}
	if containsExact(nil, "a") {
		t.Fatal("nil 切片不应命中")
	}
}

// ---------------------------------------------------------------------------
// 聚合
// ---------------------------------------------------------------------------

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
		// 未知状态：只计入 Total，不计入任何分项
		mk("weird", 50, 0, 0, 0, "CNY"),
	}

	kpi := AggregateWithBucket(logs, StatsFilter{}, time.Hour).KPI
	requireStat(t, "Total", kpi.Total, 5)
	requireStat(t, "Success", kpi.Success, 2)
	requireStat(t, "Failed", kpi.Failed, 1)
	requireStat(t, "Running", kpi.Running, 1)
	// Finished 排除 running 与未知状态
	requireStat(t, "Finished", kpi.Finished, 3)
	requireStatNear(t, "SuccessRate（按已完成请求）", kpi.SuccessRate, 2.0/3.0*100, 1e-9)
	requireStat(t, "PromptTokens", kpi.PromptTokens, 1050)
	requireStat(t, "CompletionTokens", kpi.CompletionTokens, 210)
	requireStat(t, "CachedTokens", kpi.CachedTokens, 150)
	requireStatNear(t, "CacheHitRate", kpi.CacheHitRate, 150.0/1050.0*100, 1e-9)
	requireStat(t, "TotalRetries", kpi.TotalRetries, 3)
	requireStat(t, "首个非空 Currency", kpi.Currency, "CNY")
}

// TestAggregateMixedCurrency 表驱动钉住混币判定：不同非空币种（含非零未知币种），
// 以及空币种且 Cost != 0 的行遇到任意非空币种均标记 mixedCurrency；同时兼容旧客户端，
// 保留既有 Currency（首个非空值）与 Cost，除 mixedCurrency 外其余字段保持不变。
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
			t.Parallel()
			res := AggregateWithBucket(tc.logs, StatsFilter{}, time.Hour)
			requireStat(t, "MixedCurrency", res.KPI.MixedCurrency, tc.wantMixed)
			requireStat(t, "Currency", res.KPI.Currency, tc.wantCurrency)
			var wantCost float64
			for _, l := range tc.logs {
				wantCost += Cost(l)
			}
			requireStatNear(t, "KPI.Cost 应保留既有数值", res.KPI.Cost, wantCost, 1e-12)

			// 兼容检查：把参考日志统一为期望币种后，除 mixedCurrency 外所有字段必须一致。
			refLogs := append([]models.ChatLog(nil), tc.logs...)
			for i := range refLogs {
				refLogs[i].Currency = tc.wantCurrency
			}
			ref := AggregateWithBucket(refLogs, StatsFilter{}, time.Hour)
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
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if !strings.Contains(string(b), `"mixedCurrency":true`) {
		t.Fatalf("KPI JSON 应包含 mixedCurrency 字段：%s", b)
	}
}

func TestAggregateSuccessRateZeroDenominator(t *testing.T) {
	t.Parallel()

	// 全部在途：分母为 0，成功率与重试率都必须返回 0 而不是 NaN
	logs := []models.ChatLog{
		logAt(1, time.Now(), consts.StatusRunning),
		logAt(2, time.Now(), consts.StatusRunning),
	}
	res := AggregateWithBucket(logs, StatsFilter{}, time.Hour)

	requireStat(t, "Finished", res.KPI.Finished, 0)
	requireStat(t, "无已完成请求时的成功率", res.KPI.SuccessRate, 0)
	requireStat(t, "无输入时的缓存命中率", res.KPI.CacheHitRate, 0)
	requireStat(t, "平均重试次数", res.KPI.AvgRetries, 0)
}

func TestAggregateEmptyInput(t *testing.T) {
	t.Parallel()

	res := AggregateWithBucket(nil, StatsFilter{}, time.Hour)

	if res.KPI.Total != 0 {
		t.Fatalf("Total want 0, got %d", res.KPI.Total)
	}
	// 所有集合都必须是非 nil 的空切片，保证 JSON 序列化为 [] 而不是 null
	if res.Trend == nil || res.ByModel == nil || res.ByProvider == nil ||
		res.ByModelProvider == nil || res.ByProviderModel == nil ||
		res.ByKey == nil || res.ByName == nil || res.ByUserAgent == nil ||
		res.Errors == nil || res.ErrorTrend == nil ||
		res.TopTps == nil || res.Slowest == nil || res.RecentError == nil {
		t.Fatal("空输入的集合应为非 nil 空切片")
	}
	if res.Latency.FirstChunk.Histogram == nil || res.Latency.FirstChunk.Histogram.Counts == nil {
		t.Fatal("首包直方图应为非 nil（空输入也回全零桶），避免前端拿到 null")
	}
	requireStat(t, "空输入首包平均值", res.Latency.FirstChunk.Avg, 0)
	requireStat(t, "空输入首包最大值", res.Latency.FirstChunk.Max, 0)
	if res.Latency.Tps.Histogram != nil || res.Latency.Proxy.Histogram != nil {
		t.Fatal("tps/proxy 不应下发直方图（全量样本已从契约移除）")
	}
	if res.BucketMs <= 0 {
		t.Fatalf("BucketMs 应已被解析，实得 %d", res.BucketMs)
	}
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
		// 桶 1（10:00）
		mk(0, consts.StatusSuccess, 100, 10, 100*time.Millisecond),
		mk(time.Minute, consts.StatusError, 50, 0, 0),
		// 跳过 11:00 这一桶，用于验证空桶补齐
		mk(2*time.Hour+2*time.Minute, consts.StatusSuccess, 200, 20, 300*time.Millisecond),
	}

	res := AggregateWithBucket(logs, StatsFilter{}, time.Hour)

	requireHourlyTotals(t, res.Trend, base.UnixMilli(), 2, 0, 1)
	first := res.Trend[0]
	requireStat(t, "桶 1 成功数", first.Success, 1)
	requireStat(t, "桶 1 失败数", first.Error, 1)
	requireStat(t, "桶 1 Tokens", first.Tokens, 150)
	requireStat(t, "桶 1 Prompt", first.Prompt, 75)
	requireStat(t, "桶 1 Completion", first.Completion, 75)
	// 缓存读单列，供 Token 构成图拆出"非缓存输入"
	requireStat(t, "桶 1 缓存读", first.Cached, 0)
	requireStatNear(t, "桶 1 平均 TPS (10+0)/2", first.AvgTps, 5, 1e-9)
	requireStatNear(t, "桶 1 平均首包 (100+0)/2 ms", first.AvgFirstChunkMs, 50, 1e-9)
	requireStat(t, "空桶 Tokens", res.Trend[1].Tokens, 0)
	requireStat(t, "空桶 Cost", res.Trend[1].Cost, 0)
	requireStat(t, "桶 3 成功数", res.Trend[2].Success, 1)
}

// TestAggregateTrendCostPinnedByThreeTierPricing 钉死"桶成本按费用计"的口径：
// 非缓存输入 × input_price + 缓存读 × cache_read_price + 输出 × output_price，
// 除以 1e6。曾经 dashboard 原实现把 Σ单价 当成本，量纲错误——这条用例防它回潮。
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
	// 币种在 KPI 层，桶内不带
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
		// beta 2 条（1 成功 1 失败）
		mk("beta", "p1", consts.StatusSuccess),
		mk("beta", "p1", consts.StatusError),
		// 同 Total 时按名称升序，alpha 在前
		mk("alpha", "p2", consts.StatusSuccess),
		mk("alpha", "p2", consts.StatusSuccess),
		// gamma 1 条
		mk("gamma", "p3", consts.StatusRunning),
	}

	res := AggregateWithBucket(logs, StatsFilter{}, time.Hour)

	if len(res.ByName) != 3 {
		t.Fatalf("应有 3 个分组，实得 %d", len(res.ByName))
	}
	if res.ByName[0].Name != "alpha" || res.ByName[1].Name != "beta" || res.ByName[2].Name != "gamma" {
		t.Fatalf("分组排序不符：%s,%s,%s", res.ByName[0].Name, res.ByName[1].Name, res.ByName[2].Name)
	}

	alpha := res.ByName[0]
	requireStat(t, "alpha.Total", alpha.Total, 2)
	requireStat(t, "alpha.Success", alpha.Success, 2)
	requireStat(t, "alpha.Error", alpha.Error, 0)
	requireStat(t, "alpha.SuccessRate", alpha.SuccessRate, 100)
	requireStat(t, "alpha.TotalTokens", alpha.TotalTokens, 240)
	requireStat(t, "alpha.Cached", alpha.Cached, 20)
	requireStatNear(t, "alpha.CacheHitRate (20/200)", alpha.CacheHitRate, 10, 1e-9)
	requireStat(t, "alpha.AvgTps", alpha.AvgTps, 5)
	requireStat(t, "alpha.MaxTps", alpha.MaxTps, 5)
	requireStatNear(t, "alpha.AvgFirstChunkMs", alpha.AvgFirstChunkMs, 200, 1e-9)
	requireStatNear(t, "alpha.AvgProxyMs", alpha.AvgProxyMs, 400, 1e-9)
	requireStat(t, "beta.SuccessRate", res.ByName[1].SuccessRate, 50)

	// 只有 running 的分组：成功数为 0，均值类字段应保持 0 而不是除零
	gamma := res.ByName[2]
	if gamma.AvgTps != 0 || gamma.AvgFirstChunkMs != 0 || gamma.AvgProxyMs != 0 {
		t.Fatalf("无成功请求的分组均值应为 0：%+v", gamma)
	}
	// 分组内无成功请求 → 成功率分母为 0 → 0
	if gamma.SuccessRate != 0 {
		t.Fatalf("gamma 成功率应为 0，实得 %v", gamma.SuccessRate)
	}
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

// 联合维度（请求名 × 提供商）要能回答"同一个请求名的几家提供商谁快"。
//
// 两个边际分布都答不了：byName 把同一请求名的多家提供商混成一行，
// byProvider 又把同一提供商的多个请求名混成一行。因此这里断言的是
// **联合**分布的分量，而不是它恰好等于某个边际分布。
func TestAggregateByNameProvider(t *testing.T) {
	t.Parallel()

	base := time.Now()
	mk := func(name, provider string, tps float64, fc time.Duration) models.ChatLog {
		l := logAt(1, base, consts.StatusSuccess)
		// 上游模型名与请求名刻意不同：联合维度按请求名分，
		// 同名之外的上游 id 不该把一行拆成两行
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
	res := AggregateWithBucket(logs, StatsFilter{}, time.Hour)
	joint := res.ByModelProvider
	if len(joint) != 3 {
		t.Fatalf("应有 3 行（claude×2 + gpt×1），实得 %d：%+v", len(joint), joint)
	}
	// 分量字段必须原样保留：前端要按请求名把各家提供商归成一组，光有行名拆不回来。
	fast := requireJointGroup(t, joint, "claude", "快上游")
	requireStat(t, "请求名 · 提供商", fast.Name, "claude · 快上游")
	requireStat(t, "claude×快上游 请求数", fast.Total, 2)
	requireStat(t, "claude×快上游 平均 TPS", fast.AvgTps, 50)
	slow := requireJointGroup(t, joint, "claude", "慢上游")
	requireStat(t, "claude×慢上游 请求数", slow.Total, 1)
	requireStat(t, "claude×慢上游 平均 TPS", slow.AvgTps, 10)
	requireGroupTotals(t, "byName", res.ByName, map[string]int64{"claude": 3, "gpt": 1})
	requireGroupTotals(t, "byProvider", res.ByProvider, map[string]int64{"快上游": 3, "慢上游": 1})

	// 上游模型名不参与联合分组：同一个请求名换了模型 id，仍是同一行。
	logs[0].ProviderModel = "claude-sonnet-4"
	logs[1].ProviderModel = "claude-sonnet-4-5"
	reRouted := AggregateWithBucket(logs[:2], StatsFilter{}, time.Hour)
	requireGroupTotals(t, "同一请求名下的不同上游模型", reRouted.ByModelProvider, map[string]int64{"claude · 快上游": 2})
}

// 供应商×上游模型的联合分布：两个边际各自抹平另一半，只有联合看得清
// "哪家供应商的哪个上游模型在吃 token"。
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
		// 同一家供应商的两个上游模型：按模型要拆成两行
		mk("gpt-4o", "openai", 10),
		mk("gpt-4o-mini", "openai", 20),
		// 同一个上游模型经由两家供应商：按供应商要拆成两行
		mk("claude-sonnet", "anthropic", 40),
		mk("claude-sonnet", "proxy-a", 80),
	}
	res := AggregateWithBucket(logs, StatsFilter{}, time.Hour)

	if len(res.ByProviderModel) != 4 {
		t.Fatalf("应有 4 行，实得 %d：%+v", len(res.ByProviderModel), res.ByProviderModel)
	}
	joint := requireJointGroup(t, res.ByProviderModel, "claude-sonnet", "anthropic")
	requireStat(t, "上游模型 · 提供商", joint.Name, "claude-sonnet · anthropic")
	requireStat(t, "claude-sonnet×anthropic 请求数", joint.Total, 1)
	requireStat(t, "claude-sonnet×anthropic tokens", joint.TotalTokens, 40)
	proxy := requireJointGroup(t, res.ByProviderModel, "claude-sonnet", "proxy-a")
	requireStat(t, "claude-sonnet×proxy-a tokens", proxy.TotalTokens, 80)

	// 边际一致性：联合分布按任一分量求和，必须等于对应的边际分布。
	// 对不上就是分桶串了行，下钻对账会少数。
	sumByModel := map[string]int64{}
	sumByProvider := map[string]int64{}
	for _, g := range res.ByProviderModel {
		sumByModel[g.Model] += g.TotalTokens
		sumByProvider[g.Provider] += g.TotalTokens
	}
	checkMarginal := func(dimension string, sums map[string]int64, groups []GroupStat) {
		t.Helper()
		want := map[string]int64{}
		for _, g := range groups {
			want[g.Name] += g.TotalTokens
		}
		if !reflect.DeepEqual(sums, want) {
			t.Fatalf("%s tokens 不一致：联合=%v 边际=%v", dimension, sums, want)
		}
	}
	checkMarginal("byModel", sumByModel, res.ByModel)
	checkMarginal("byProvider", sumByProvider, res.ByProvider)

	// provider_name 为空的行归 "-"：与其它分组的兜底一致，不能凭空丢行
	blank := AggregateWithBucket([]models.ChatLog{mk("m1", "", 5)}, StatsFilter{}, time.Hour)
	if len(blank.ByProviderModel) != 1 || blank.ByProviderModel[0].Provider != "-" {
		t.Fatalf("空供应商应归 \"-\"：%+v", blank.ByProviderModel)
	}
}

// 模型维度与请求名维度必须各自独立：同一个请求名（别名）可以路由到多个
// 上游模型，两者混成一列就把这个信息丢了。
func TestAggregateByModelUsesProviderModel(t *testing.T) {
	t.Parallel()

	mk := func(name, providerModel string) models.ChatLog {
		l := logAt(1, time.Now(), consts.StatusSuccess)
		l.Name, l.ProviderModel = name, providerModel
		return l
	}
	logs := []models.ChatLog{
		// 同一个请求名路由到两个上游模型；后者与前者只差一个后缀
		mk("chat", "gpt-4o"),
		mk("chat", "gpt-4o-mini"),
		mk("chat", "claude-sonnet"),
	}
	res := AggregateWithBucket(logs, StatsFilter{}, time.Hour)

	requireGroupTotals(t, "按上游模型名（前缀同名不能合并）", res.ByModel, map[string]int64{
		"gpt-4o":        1,
		"gpt-4o-mini":   1,
		"claude-sonnet": 1,
	})
	requireGroupTotals(t, "按请求名", res.ByName, map[string]int64{"chat": 3})

	// 下钻契约：点分组名筛选，结果恰为该组。这是「按模型下钻显示无数据」
	// 的直接判据——分组按什么分，筛选就按什么列，两者必须同一列。
	drill := AggregateWithBucket(logs, StatsFilter{Models: []string{"gpt-4o"}}, time.Hour)
	if len(drill.ByModel) != 1 || drill.ByModel[0].Name != "gpt-4o" || drill.ByModel[0].Total != 1 {
		t.Fatalf("按模型分组名下钻应恰好回到该组：%+v", drill.ByModel)
	}
	drillByName := AggregateWithBucket(logs, StatsFilter{Names: []string{"chat"}}, time.Hour)
	if drillByName.KPI.Total != 3 {
		t.Fatalf("按请求名分组名下钻应为该组 3 条：%+v", drillByName.ByModel)
	}

	// 反方向：拿另一个维度的名字去点，必须是空表而不是"静默带出别的行"
	wrong := AggregateWithBucket(logs, StatsFilter{Models: []string{"chat"}}, time.Hour)
	if wrong.KPI.Total != 0 {
		t.Fatalf("用请求名去筛上游模型维度应为 0 条：%+v", wrong.KPI)
	}
}

// 其余维度不该带上这两个身份字段——它们只在联合分布（请求名·提供商）里
// 有意义，到处都填会让前端以为别的维度也能按它归组。
func TestAggregateModelProviderFieldsOnlyOnJoint(t *testing.T) {
	t.Parallel()

	l := logAt(1, time.Now(), consts.StatusSuccess)
	res := AggregateWithBucket([]models.ChatLog{l}, StatsFilter{}, time.Hour)

	for _, g := range res.ByModelProvider {
		// 第一个分量是**请求名**（logAt: name=gpt-4o），不是上游模型名（gpt-4o-2024）
		if g.Model != "gpt-4o" || g.Provider != "prov-a" {
			t.Fatalf("联合分布应带上分量（请求名，不是上游模型名）：%+v", g)
		}
	}
	for _, g := range res.ByModel {
		if g.Model != "" || g.Provider != "" {
			t.Fatalf("byModel 不应带分量：%+v", g)
		}
	}
	for _, g := range res.ByProvider {
		if g.Model != "" || g.Provider != "" {
			t.Fatalf("byProvider 不应带分量：%+v", g)
		}
	}
}

// 空名走与其它维度同一套兜底，否则联合分布会出现「 · 快上游」这种行名。
func TestAggregateJointLabelDashesEmptyParts(t *testing.T) {
	t.Parallel()

	mk := func(name, provider string) models.ChatLog {
		l := logAt(1, time.Now(), consts.StatusSuccess)
		l.Name, l.ProviderModel, l.ProviderName = name, name+"-v1", provider
		return l
	}
	res := AggregateWithBucket([]models.ChatLog{
		mk("", "p"),
		mk("m", ""),
		mk("", ""),
	}, StatsFilter{}, time.Hour)

	requireGroupTotals(t, "空名联合分组", res.ByModelProvider, map[string]int64{
		"- · p": 1,
		"m · -": 1,
		"- · -": 1,
	})
}

func TestAggregateGroupEmptyNameBecomesDash(t *testing.T) {
	t.Parallel()

	l := logAt(1, time.Now(), consts.StatusSuccess)
	l.Name = ""
	l.ProviderName = ""
	l.UserAgent = ""
	res := AggregateWithBucket([]models.ChatLog{l}, StatsFilter{}, time.Hour)

	for _, g := range [][]GroupStat{res.ByName, res.ByProvider, res.ByUserAgent} {
		if len(g) != 1 || g[0].Name != "-" {
			t.Fatalf("空名称分组应归一为 %q，实得 %+v", "-", g)
		}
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
		// 受影响模型按上游模型名统计；这里请求名与它同名，只测计数与截断
		l.Name, l.ProviderModel = name, name
		l.Error = errText
		return l
	}

	// rate 类 2 条（不同供应商/模型），balance 类 1 条，且 rate 类样本数上限为 3
	logs := []models.ChatLog{
		mkErr(1, base, "p1", "gpt", `status: 429, body: rate limited`),
		mkErr(2, base, "p2", "claude", `status: 429, body: rate limited`),
		mkErr(3, base.Add(time.Hour), "p1", "gpt", `status: 402, body: insufficient balance`),
		// 成功请求不应进入错误分析
		logAt(4, base, consts.StatusSuccess),
	}

	res := AggregateWithBucket(logs, StatsFilter{}, time.Hour)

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
	res := AggregateWithBucket(logs, StatsFilter{}, time.Hour)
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

	base := time.Now()
	logs := make([]models.ChatLog, 0, 10)
	for i := 1; i <= 10; i++ {
		l := logAt(uint(i), base, consts.StatusError)
		l.Error = `status: 500, body: boom`
		logs = append(logs, l)
	}

	res := AggregateWithBucket(logs, StatsFilter{}, time.Hour)
	requireStat(t, "错误类别数", len(res.Errors), 1)
	requireStat(t, "样本上限", len(res.Errors[0].Samples), maxErrorSamples)
	requireStat(t, "错误计数", res.Errors[0].Count, 10)
}

func TestAggregateErrorGroupTopN(t *testing.T) {
	t.Parallel()

	// 构造 7 个不同供应商的同类错误，验证受影响供应商被截断到 topGroupLimit
	base := time.Now()
	logs := make([]models.ChatLog, 0, 7)
	for i := 1; i <= 7; i++ {
		l := logAt(uint(i), base, consts.StatusError)
		l.Error = `status: 429, body: rate limited`
		l.ProviderName = fmt.Sprintf("prov-%d", i)
		l.Name, l.ProviderModel = fmt.Sprintf("model-%d", i), fmt.Sprintf("model-%d", i)
		logs = append(logs, l)
	}

	res := AggregateWithBucket(logs, StatsFilter{}, time.Hour)
	requireStat(t, "错误类别数", len(res.Errors), 1)
	requireStat(t, "受影响供应商上限", len(res.Errors[0].Providers), topGroupLimit)
	requireStat(t, "受影响模型上限", len(res.Errors[0].Models), topGroupLimit)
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

	// 数量相同时按 code 升序，保证结果稳定（不随 map 迭代顺序变化）
	for i := 0; i < 20; i++ {
		res := AggregateWithBucket(logs, StatsFilter{}, time.Hour)
		if len(res.Errors) != 2 || res.Errors[0].Code != "401" || res.Errors[1].Code != "5xx" {
			t.Fatalf("第 %d 次同数量应按 code 排为 401、5xx，实得 %+v", i+1, res.Errors)
		}
	}
}

func TestAggregateLatency(t *testing.T) {
	t.Parallel()

	base := time.Now()
	// 10 条成功样本，首包 0.1s..1.0s、TPS 10..100、代理耗时 1s..10s
	logs := make([]models.ChatLog, 0, 12)
	for i := 1; i <= 10; i++ {
		l := logAt(uint(i), base, consts.StatusSuccess)
		l.FirstChunkTime = time.Duration(i*100) * time.Millisecond
		l.Tps = float64(i * 10)
		l.ProxyTime = time.Duration(i) * time.Second
		logs = append(logs, l)
	}
	// 失败请求给极端值，以证明它们被排除
	for i := 11; i <= 12; i++ {
		l := logAt(uint(i), base, consts.StatusError)
		l.FirstChunkTime = 9 * time.Second
		l.Tps = 999
		l.ProxyTime = 9 * time.Second
		logs = append(logs, l)
	}

	res := AggregateWithBucket(logs, StatsFilter{}, time.Hour)

	fc := res.Latency.FirstChunk
	if fc.Histogram == nil || fc.Histogram.Total != 10 {
		t.Fatalf("首包直方图应只含 10 条成功请求，实得 %+v", fc.Histogram)
	}

	// 最近秩：n=10 时 idx = floor(9*p)。
	// P50→idx4=0.5s；P90/P95/P99→idx8=0.9s（小样本下三者会收敛到同一秩，这是该定义的正确行为）
	requireStatNear(t, "首包 P50 (s)", fc.P50, 0.5, 1e-9)
	requireStatNear(t, "首包 P90 (s)", fc.P90, 0.9, 1e-9)
	requireStatNear(t, "首包 P95 (s)", fc.P95, 0.9, 1e-9)
	requireStatNear(t, "首包 P99 (s)", fc.P99, 0.9, 1e-9)
	requireStatNear(t, "首包 Max (s)", fc.Max, 1, 1e-9)
	requireStatNear(t, "首包 Avg (s)", fc.Avg, 0.55, 1e-9)
	requireStatNear(t, "TPS 均值", res.Latency.Tps.Avg, 55, 1e-9)
	requireStat(t, "TPS 最大值", res.Latency.Tps.Max, 100)
	requireStatNear(t, "代理耗时均值 (ms)", res.Latency.Proxy.Avg, 5500, 1e-9)
	// tps/proxy 不应有直方图
	if res.Latency.Tps.Histogram != nil || res.Latency.Proxy.Histogram != nil {
		t.Fatal("tps/proxy 不应携带直方图")
	}
}

func TestAggregateFirstChunkHistogram(t *testing.T) {
	t.Parallel()

	base := statsBaseTime()
	fcs := []time.Duration{0, 500 * time.Millisecond, 1500 * time.Millisecond, time.Second * 60, time.Second * 120}
	wantIdx := []int{0, 1, 2, len(firstChunkHistogramEdges) - 1, len(firstChunkHistogramEdges) - 1}

	logs := make([]models.ChatLog, 0, len(fcs))
	for i, fc := range fcs {
		l := logAt(uint(i+1), base, consts.StatusSuccess)
		l.FirstChunkTime = fc
		logs = append(logs, l)
	}
	for i := 0; i < 2; i++ {
		l := logAt(uint(len(fcs)+i+1), base, consts.StatusError)
		l.FirstChunkTime = 999 * time.Millisecond
		logs = append(logs, l)
	}

	h := AggregateWithBucket(logs, StatsFilter{}, time.Hour).Latency.FirstChunk.Histogram
	if h == nil {
		t.Fatal("firstChunk 直方图不应为 nil")
	}
	if h.Total != int64(len(fcs)) {
		t.Fatalf("total 应为 %d，实得 %d", len(fcs), h.Total)
	}
	var sum int64
	for _, c := range h.Counts {
		sum += c
	}
	if sum != h.Total {
		t.Fatalf("counts 之和应等于 total：sum=%d total=%d", sum, h.Total)
	}
	if len(h.Counts) != len(firstChunkHistogramEdges) || len(h.Edges) != len(firstChunkHistogramEdges) {
		t.Fatalf("edges/counts 长度应为 %d，实得 edges=%d counts=%d", len(firstChunkHistogramEdges), len(h.Edges), len(h.Counts))
	}
	for i, want := range wantIdx {
		if h.Counts[want] == 0 {
			t.Fatalf("fc=%v 应落在桶 %d（边界 %v），该桶为空：%+v", fcs[i], want, h.Edges, h.Counts)
		}
	}
	if h.Counts[len(firstChunkHistogramEdges)-1] != 2 {
		t.Fatalf("末桶应收 60s/120s 两条，实得 %d", h.Counts[len(firstChunkHistogramEdges)-1])
	}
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

func largeLatencyLogs() []models.ChatLog {
	return firstChunkLogs(50_000, func(i int) int { return i%3000 + 1 })
}

// TestAggregateGroupP95Reservoir 钉住采样契约：≤K 逐位一致、>K 截到池且有界偏差、固定播种可复现。
func TestAggregateGroupP95Reservoir(t *testing.T) {
	t.Parallel()

	t.Run("小组精确（≤K 逐位一致）", func(t *testing.T) {
		t.Parallel()

		logs := firstChunkLogs(100, func(i int) int { return i + 1 })
		res := AggregateWithBucket(logs, StatsFilter{}, time.Hour)
		// 最近秩：idx = floor(99*0.95) = 94 → 95ms
		if got := res.ByName[0].P95FirstChunkMs; got != 95 {
			t.Fatalf("小组 P95 应精确等于 95ms，实得 %v", got)
		}
	})

	t.Run("大组截到 K 且 P95 有界偏差", func(t *testing.T) {
		t.Parallel()

		logs := largeLatencyLogs()
		res := AggregateWithBucket(logs, StatsFilter{}, time.Hour)
		got := res.ByName[0].P95FirstChunkMs

		a := newGroupAcc()
		it := a.item("probe")
		samples := make([]float64, len(logs))
		for i, l := range logs {
			a.count(it, l, 0)
			samples[i] = float64(l.FirstChunkTime.Milliseconds())
		}
		requireStat(t, "大组采样 seen", it.p95Samples.seen, 50_000)
		if len(it.p95Samples.sample) != reservoirP95K {
			t.Fatalf("采样池应截到 K=%d，实得 %d", reservoirP95K, len(it.p95Samples.sample))
		}

		SortFloats(samples)
		exact := Percentile(samples, 0.95)
		if got < exact*0.9 || got > exact*1.1 {
			t.Fatalf("大组 P95 应接近真值 %v（±10%%），实得 %v", exact, got)
		}
	})

	t.Run("同一输入确定性可复现", func(t *testing.T) {
		t.Parallel()

		logs := firstChunkLogs(5000, func(i int) int { return (i*37)%2900 + 1 })
		p1 := AggregateWithBucket(logs, StatsFilter{}, time.Hour).ByName[0].P95FirstChunkMs
		p2 := AggregateWithBucket(logs, StatsFilter{}, time.Hour).ByName[0].P95FirstChunkMs
		if p1 != p2 {
			t.Fatalf("固定播种下 P95 应可复现：%v != %v", p1, p2)
		}
	})
}

// TestAggregateKPILatencyBounded KPI 延迟分位改为有界样本后的契约：
// 小样本逐位精确、大样本仍在真值 ±10% 内，且聚合内存不再随行数线性增长。
func TestAggregateKPILatencyBounded(t *testing.T) {
	t.Parallel()

	// 小样本（≤K）：KPI P95 必须与最近秩全量完全一致。
	small := firstChunkLogs(100, func(i int) int { return (i + 1) * 10 })
	secs := make([]float64, 0, len(small))
	for _, l := range small {
		secs = append(secs, durationToMs(l.FirstChunkTime)/1000)
	}
	SortFloats(secs)
	want := Percentile(secs, 0.95)
	if got := AggregateWithBucket(small, StatsFilter{}, time.Hour).Latency.FirstChunk.P95; got != want {
		t.Fatalf("小样本 KPI P95 应精确等于 %v，实得 %v", want, got)
	}

	// 大样本（>K）：采样估计仍应在 ±10% 内。
	big := largeLatencyLogs()
	first := AggregateWithBucket(big, StatsFilter{}, time.Hour).Latency.FirstChunk
	if first.Histogram == nil || first.Histogram.Total != int64(len(big)) {
		t.Fatalf("大样本首包直方图应计入全部 %d 条而非采样池大小，实得 %+v", len(big), first.Histogram)
	}
	got := first.P95
	// 真值：1..3000ms 均匀，P95 ≈ 2850.5ms → 秒
	exact := 2.8505
	if got < exact*0.9 || got > exact*1.1 {
		t.Fatalf("大样本 KPI P95 应接近真值 %v（±10%%），实得 %v", exact, got)
	}
}

func requireLeaderboardIDs(t *testing.T, board string, rows []LogRow, want ...uint) {
	t.Helper()
	if len(rows) != len(want) {
		t.Fatalf("%s 应有 %d 条，实得 %d：%+v", board, len(want), len(rows), rows)
	}
	for i, id := range want {
		if rows[i].ID != id {
			t.Fatalf("%s 第 %d 位应为 ID %d，实得 %d（预期顺序 %v）", board, i+1, id, rows[i].ID, want)
		}
	}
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
		// 失败请求不应进入 TPS/最慢榜，但应进入最近错误榜
		mk(4, 3*time.Minute, consts.StatusError, 999, 900*time.Millisecond),
	}

	res := AggregateWithBucket(logs, StatsFilter{}, time.Hour)

	requireLeaderboardIDs(t, "成功请求 TPS 降序", res.TopTps, 2, 3, 1)
	requireLeaderboardIDs(t, "首包耗时降序", res.Slowest, 1, 3, 2)
	requireLeaderboardIDs(t, "最近错误按时间倒序", res.RecentError, 4)
	// 榜上行需带齐展示字段
	row := res.TopTps[0]
	if row.CompletionToken != 123 || row.PromptToken != 456 {
		t.Fatalf("榜上行 token 字段不符：%+v", row)
	}
	if row.Model == "" || row.Provider == "" || row.KeyName == "" {
		t.Fatalf("榜上行应带模型/供应商/Key 名：%+v", row)
	}
}

func TestAggregateLeaderboardLimit(t *testing.T) {
	t.Parallel()

	base := time.Now()
	logs := make([]models.ChatLog, 0, 25)
	for i := 1; i <= 25; i++ {
		l := logAt(uint(i), base.Add(time.Duration(i)*time.Second), consts.StatusSuccess)
		l.Tps = float64(i)
		logs = append(logs, l)
	}

	res := AggregateWithBucket(logs, StatsFilter{}, time.Hour)
	requireStat(t, "TPS 榜上限", len(res.TopTps), leaderboardLimit)
	requireStat(t, "最慢榜上限", len(res.Slowest), leaderboardLimit)
}

// TestAggregateLeaderboardTieOrder 分数并列时按原始行序排序与保留，
// 与原实现 SliceStable 全量排序逐行一致。
func TestAggregateLeaderboardTieOrder(t *testing.T) {
	t.Parallel()

	base := statsBaseTime()
	firstK := make([]uint, leaderboardLimit)
	for i := range firstK {
		firstK[i] = uint(i + 1)
	}
	for _, tc := range []struct {
		name   string
		scores []float64
		want   []uint
	}{
		{
			name:   "并列分数按原始行序取前 K",
			scores: []float64{5, 5, 5, 5, 9, 9, 9, 9, 9, 9, 1, 3},
			want:   []uint{5, 6, 7, 8, 9, 10, 1, 2, 3, 4},
		},
		{
			name:   "全部并列时保留先到的 K 行",
			scores: []float64{7, 7, 7, 7, 7, 7, 7, 7, 7, 7, 7, 7},
			want:   firstK,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			logs := make([]models.ChatLog, len(tc.scores))
			for i, score := range tc.scores {
				logs[i] = logAt(uint(i+1), base.Add(time.Duration(i+1)*time.Second), consts.StatusSuccess)
				logs[i].Tps = score
			}
			res := AggregateWithBucket(logs, StatsFilter{}, time.Hour)
			requireLeaderboardIDs(t, "TPS 并列", res.TopTps, tc.want...)
		})
	}

	t.Run("同刻错误按原始行序取前 K", func(t *testing.T) {
		t.Parallel()

		logs := make([]models.ChatLog, 0, 12)
		for i := uint(1); i <= 12; i++ {
			l := logAt(i, base, consts.StatusError) // 同一时刻，只剩行序可分
			l.Error = "status: 500, body: boom"
			logs = append(logs, l)
		}
		res := AggregateWithBucket(logs, StatsFilter{}, time.Hour)
		requireLeaderboardIDs(t, "同刻错误", res.RecentError, firstK...)
	})
}

func TestAggregateAppliesFilter(t *testing.T) {
	t.Parallel()

	base := time.Now()
	keep := logAt(1, base, consts.StatusSuccess)
	keep.ProviderName = "target"
	drop := logAt(2, base, consts.StatusSuccess)
	drop.ProviderName = "other"

	res := AggregateWithBucket([]models.ChatLog{keep, drop}, StatsFilter{Providers: []string{"target"}}, time.Hour)
	if res.KPI.Total != 1 {
		t.Fatalf("筛选后应只剩 1 条，实得 %d", res.KPI.Total)
	}
	if len(res.ByProvider) != 1 || res.ByProvider[0].Name != "target" {
		t.Fatalf("分组应只含 target：%+v", res.ByProvider)
	}
}

func TestAggregateResolvesBucketFromFilter(t *testing.T) {
	t.Parallel()

	// 走 Aggregate（而非 AggregateWithBucket），验证档位解析被串起来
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

	// 未指定范围时，Range 应报 0，而不是 time.Time{}.UnixMilli() 的巨负值
	res := AggregateWithBucket(nil, StatsFilter{}, time.Hour)
	if res.Range.From != 0 || res.Range.To != 0 {
		t.Fatalf("零值时间应表示为 0，实得 %+v", res.Range)
	}
}

// ---------------------------------------------------------------------------
// 内部工具
// ---------------------------------------------------------------------------

func TestDurationToMs(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		in   time.Duration
		want float64
	}{
		{name: "零", in: 0, want: 0},
		{name: "1 纳秒", in: time.Nanosecond, want: 1e-6},
		{name: "1 毫秒", in: time.Millisecond, want: 1},
		{name: "1500 毫秒", in: 1500 * time.Millisecond, want: 1500},
		{name: "1 秒", in: time.Second, want: 1000},
		// 恒按纳秒换算，不引入"大数即纳秒"的猜测
		{name: "大值不触发猜测分支", in: 10 * time.Second, want: 10000},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			requireStat(t, "durationToMs", durationToMs(tc.in), tc.want)
		})
	}
}

func TestBucketStart(t *testing.T) {
	t.Parallel()

	ts := time.Date(2026, 9, 29, 10, 37, 42, 0, time.UTC)

	got := bucketStart(ts, time.Hour)
	want := statsBaseTime()
	if !got.Equal(want) {
		t.Fatalf("want %v, got %v", want, got)
	}

	// bucket<=0 时原样返回，避免 Truncate 除零
	if !bucketStart(ts, 0).Equal(ts) {
		t.Fatal("bucket<=0 应原样返回时间")
	}
	if !bucketStart(ts, -time.Hour).Equal(ts) {
		t.Fatal("负 bucket 应原样返回时间")
	}
}

func requireHourlyTotals(t *testing.T, points []TrendPoint, start int64, totals ...int64) {
	t.Helper()
	if len(points) != len(totals) {
		t.Fatalf("期望 %d 个小时桶，实得 %d：%+v", len(totals), len(points), points)
	}
	for i, total := range totals {
		ts := start + int64(i)*time.Hour.Milliseconds()
		if points[i].Ts != ts || points[i].Total != total {
			t.Fatalf("第 %d 个桶应为 Ts=%d Total=%d，实得 %+v", i+1, ts, total, points[i])
		}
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
		// 步长会是 0，循环不会前进；档位阶梯产不出这种桶，但不能因此卡死
		{"桶宽不足 1ms 原样返回", []TrendPoint{{Ts: 1}, {Ts: 2}}, 500 * time.Microsecond},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := normalizeTrendSeries(slices.Clone(tc.in), tc.bucket, 0, 0)
			if !reflect.DeepEqual(got, tc.in) {
				t.Fatalf("期望原样返回 %#v，实得 %#v", tc.in, got)
			}
		})
	}

	step := time.Hour.Milliseconds()
	for _, tc := range []struct {
		name       string
		in         []TrendPoint
		start, end int64
		wantStart  int64
		totals     []int64
	}{
		{
			name:   "补齐中间空桶",
			in:     []TrendPoint{{Ts: 0, Total: 1}, {Ts: 3 * step, Total: 2}},
			totals: []int64{1, 0, 0, 2},
		},
		{
			name:   "首尾相邻时不补桶",
			in:     []TrendPoint{{Ts: 0}, {Ts: step}},
			totals: []int64{0, 0},
		},
		{
			name:  "窗口两端都补到边界",
			in:    []TrendPoint{{Ts: 10 * step, Total: 1}, {Ts: 12 * step, Total: 1}},
			start: 8 * step, end: 14 * step,
			wantStart: 8 * step,
			totals:    []int64{0, 0, 1, 0, 1, 0, 0},
		},
		{
			name:  "窗口收窄到观测区间之内时不丢数据",
			in:    []TrendPoint{{Ts: 10 * step, Total: 1}, {Ts: 12 * step, Total: 2}},
			start: 11 * step, end: 12 * step,
			wantStart: 10 * step,
			totals:    []int64{1, 0, 2},
		},
		{
			name: "错位的窗口端点被对齐到桶格",
			in:   []TrendPoint{{Ts: 10 * step, Total: 1}},
			// 端点比桶格早 1ms：不对齐就会每一步都踩空，把唯一的数据点漏掉
			start: 9*step - 1, end: 10 * step,
			wantStart: 9 * step,
			totals:    []int64{0, 1},
		},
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
	reversed := StatsFilter{From: window.To, To: window.From}
	observed := TrendPoint{Ts: 10 * step, Total: 1}
	result := func() StatsResult {
		return StatsResult{BucketMs: step, Trend: []TrendPoint{observed}}
	}
	truncated := result()
	truncated.Truncated = true
	invalid := result()
	invalid.BucketMs = 0
	for _, tc := range []struct {
		name   string
		filter StatsFilter
		res    StatsResult
	}{
		{"触顶时不补", window, truncated},
		{"没有数据时不补", window, StatsResult{BucketMs: step}},
		{"缺窗口端点时不补", StatsFilter{}, result()},
		{"桶宽非法时不补", window, invalid},
		{"窗口颠倒时不补", reversed, result()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			want := slices.Clone(tc.res.Trend)
			fillTrendWindow(&tc.res, tc.filter)
			if !slices.Equal(tc.res.Trend, want) {
				t.Fatalf("应保留观测区间 %+v，实得 %+v", want, tc.res.Trend)
			}
		})
	}

	t.Run("补到窗口两端", func(t *testing.T) {
		res := result()
		fillTrendWindow(&res, window)
		// 查询是 created_at < to，14:00 那一桶里不可能有数据，因此只补到 13:00。
		requireHourlyTotals(t, res.Trend, 8*step, 0, 0, 1, 0, 0, 0)
	})

	t.Run("错误序列与请求序列补到同一窗口", func(t *testing.T) {
		res := result()
		res.ErrorTrend = []TrendPoint{{Ts: 11 * step, Error: 1}}
		fillTrendWindow(&res, window)
		requireHourlyTotals(t, res.Trend, 8*step, 0, 0, 1, 0, 0, 0)
		requireStat(t, "错误序列桶数", len(res.ErrorTrend), len(res.Trend))
		for i, point := range res.ErrorTrend {
			if point.Ts != res.Trend[i].Ts {
				t.Fatalf("第 %d 个桶横轴不一致：%+v / %+v", i+1, res.Trend, res.ErrorTrend)
			}
		}
	})

	t.Run("超长窗口只补最近一段", func(t *testing.T) {
		from := time.Unix(0, 0)
		to := from.Add(time.Duration(maxTrendFill+50) * time.Hour)
		last := TrendPoint{Ts: to.Add(-time.Hour).UnixMilli(), Total: 1}
		res := StatsResult{BucketMs: step, Trend: []TrendPoint{last}}
		fillTrendWindow(&res, StatsFilter{From: from, To: to})
		requireStat(t, "超长窗口桶数", len(res.Trend), maxTrendFill)
	})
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

	// 分母为 0（含负）时返回 0，避免 NaN/Inf 进入 JSON
	requireStat(t, "分母为零", ratio(5, 0), 0)
	requireStat(t, "分母为负", ratio(5, -1), 0)
	requireStat(t, "ratio(1, 4)", ratio(1, 4), 0.25)
	requireStat(t, "分子为零", ratio(0, 4), 0)
	requireStat(t, "空切片均值", mean(nil), 0)
	requireStat(t, "mean([1 2 3])", mean([]float64{1, 2, 3}), 2)
	requireStat(t, "空切片最大值", maxOf(nil), 0)
	requireStat(t, "maxOf([1 2 3])", maxOf([]float64{1, 2, 3}), 3)
}

func TestHead(t *testing.T) {
	t.Parallel()

	// len <= n 时返回原切片
	full := []int{1, 2}
	if got := head(full, 5); len(got) != 2 {
		t.Fatalf("want 2, got %d", len(got))
	}
	// len > n 时截断，且不共享底层数组（避免后续修改互相影响）
	big := []int{1, 2, 3, 4, 5}
	got := head(big, 2)
	if len(got) != 2 || got[0] != 1 || got[1] != 2 {
		t.Fatalf("want [1 2], got %v", got)
	}
	got[0] = 99
	if big[0] != 1 {
		t.Fatal("head 应复制而非共享底层数组")
	}
}

func TestBump(t *testing.T) {
	t.Parallel()

	items := bump(nil, "a")
	if len(items) != 1 || items[0].Name != "a" || items[0].Count != 1 {
		t.Fatalf("首次插入不符：%+v", items)
	}
	items = bump(items, "a")
	if items[0].Count != 2 {
		t.Fatalf("同项应累加，实得 %+v", items)
	}
	items = bump(items, "b")
	if len(items) != 2 {
		t.Fatalf("新项应追加，实得 %+v", items)
	}
	// 空名归一为 "-"
	items = bump(items, "")
	if items[2].Name != "-" {
		t.Fatalf("空名应归一为 %q，实得 %+v", "-", items)
	}
}

func TestTopN(t *testing.T) {
	t.Parallel()

	items := []CountItem{
		{Name: "b", Count: 1},
		{Name: "a", Count: 3},
		{Name: "d", Count: 3},
		{Name: "c", Count: 2},
	}
	got := topN(items, 3)
	if len(got) != 3 {
		t.Fatalf("want 3, got %d", len(got))
	}
	// 计数降序；同计数按名称升序
	if got[0].Name != "a" || got[1].Name != "d" || got[2].Name != "c" {
		t.Fatalf("排序不符：%+v", got)
	}

	// n 大于长度时全量返回
	all := topN([]CountItem{{Name: "x", Count: 1}}, 5)
	if len(all) != 1 {
		t.Fatalf("want 1, got %d", len(all))
	}
}

// ---------------------------------------------------------------------------
// 数据库接入
// ---------------------------------------------------------------------------

func insertStatsLogs(t *testing.T, rows ...models.ChatLog) {
	t.Helper()
	for i := range rows {
		if err := models.DB.Create(&rows[i]).Error; err != nil {
			t.Fatalf("seed log %d (ID %d): %v", i, rows[i].ID, err)
		}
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
	logs, truncated, err := LoadChatLogs(context.Background(), f)
	if err != nil {
		t.Fatalf("LoadChatLogs(%+v): %v", f, err)
	}
	requireStat(t, "LoadChatLogs 截断标记", truncated, wantTruncated)
	return logs
}

func computeTestStats(t *testing.T, f StatsFilter, wantTruncated bool) *StatsResult {
	t.Helper()
	res, truncated, err := ComputeStats(context.Background(), f)
	if err != nil {
		t.Fatalf("ComputeStats(%+v): %v", f, err)
	}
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
		// 精确匹配的下钻契约：前缀不再串味，否则点分组名会带出别的行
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
	// 只在窗口开头留两条记录，窗口其余时段没有请求——正是需要补零的情形
	insertStatsLogs(t,
		logAt(1, base, consts.StatusSuccess),
		logAt(2, base.Add(time.Minute), consts.StatusError),
	)
	f := StatsFilter{From: base, To: base.Add(4 * time.Hour), Granularity: "1h"}
	res := computeTestStats(t, f, false)
	// 窗口 10:00..14:00 按 1h 分桶，14:00 那一桶里不可能有数据，因此补到 13:00
	requireHourlyTotals(t, res.Trend, base.UnixMilli(), 2, 0, 0, 0)
	// 错误序列同样补到窗口两端，两个图共用一条横轴
	if len(res.ErrorTrend) != 4 || res.ErrorTrend[1].Error != 0 {
		t.Fatalf("错误序列应补到同一窗口：%+v", res.ErrorTrend)
	}

	// 扫描触顶时退回只补观测区间：窗内老年份没被读到，补零会把"没看"说成"没有请求"
	setStatsScanLimit(t, 1)
	res = computeTestStats(t, f, true)
	if len(res.Trend) != 1 {
		t.Fatalf("触顶时不该补零，want 1 个桶，got %d：%+v", len(res.Trend), res.Trend)
	}
}

func TestComputeStatsPropagatesDBError(t *testing.T) {
	setupStatsDB(t)

	// 通过删表制造真实的查询失败。
	// 注意不要用 models.DB = nil：gorm 在 nil 接收者上会 panic 而不是返回 error，
	// 那不是这条错误分支要覆盖的情形。
	if err := models.DB.Exec("DROP TABLE chat_logs").Error; err != nil {
		t.Fatalf("drop table: %v", err)
	}

	if _, _, err := ComputeStats(context.Background(), StatsFilter{}); err == nil {
		t.Fatal("表不存在时 ComputeStats 应返回错误")
	}
	if _, _, err := LoadChatLogs(context.Background(), StatsFilter{}); err == nil {
		t.Fatal("表不存在时 LoadChatLogs 应返回错误")
	}
}

// ---------------------------------------------------------------------------
// 分组名称解析
// ---------------------------------------------------------------------------

func setupStatsKeys(t *testing.T, keys ...models.AuthKey) []models.AuthKey {
	t.Helper()
	if err := models.DB.AutoMigrate(&models.AuthKey{}); err != nil {
		t.Fatalf("migrate auth_keys: %v", err)
	}
	for i := range keys {
		if err := models.DB.Create(&keys[i]).Error; err != nil {
			t.Fatalf("seed key %d (%q): %v", i, keys[i].Name, err)
		}
	}
	return keys
}

func TestResolveKeyGroups(t *testing.T) {
	setupStatsDB(t)
	ctx := context.Background()
	keys := setupStatsKeys(t,
		models.AuthKey{Name: "  前端项目  ", Key: "k1"}, // 带空白，应被 trim
		models.AuthKey{Name: "后端项目", Key: "k2"},
		models.AuthKey{Name: "   ", Key: "k3"}, // 空名，应保留 ID
	)
	idOf := keys[0].ID
	blankID := keys[2].ID

	res := &StatsResult{
		ByKey: []GroupStat{
			{Name: "admin"}, // 0 → 保持
			{Name: "-"},     // 未知 → 保持
			{Name: strconv.FormatUint(uint64(idOf), 10)},    // 解析为名称
			{Name: strconv.FormatUint(uint64(blankID), 10)}, // 空名 → 保留 ID
			{Name: "999999"}, // 查不到 → 保留 ID
		},
	}
	resolveKeyGroups(ctx, res)

	// 合并后按总量降序、同量按名称排序，因此不能靠下标断言，改为按集合比较
	requireGroupTotals(t, "密钥解析", res.ByKey, map[string]int64{
		"admin":                                 0,
		"-":                                     0,
		"前端项目":                                  0,
		strconv.FormatUint(uint64(blankID), 10): 0,
		"999999":                                0,
	})
}

func TestResolveKeyGroupsNoIDs(t *testing.T) {
	setupStatsDB(t)

	// 只有 admin 与 "-" 时不需要查库，直接返回
	res := &StatsResult{ByKey: []GroupStat{{Name: "admin"}, {Name: "-"}}}
	resolveKeyGroups(context.Background(), res)

	if res.ByKey[0].Name != "admin" || res.ByKey[1].Name != "-" {
		t.Fatalf("不应改动：%+v", res.ByKey)
	}
}

func TestResolveKeyGroupsQueryErrorKeepsIDs(t *testing.T) {
	setupStatsDB(t)

	// 先建表再删表：setupStatsDB 只迁移了 chat_logs，
	// 直接 DROP 一张不存在的表会报错，掩盖了要测的分支
	setupStatsKeys(t)
	// 删表让查询失败：应保留 ID 而不是让统计整体失败
	if err := models.DB.Exec("DROP TABLE auth_keys").Error; err != nil {
		t.Fatalf("drop: %v", err)
	}
	res := &StatsResult{ByKey: []GroupStat{{Name: "7"}}}
	resolveKeyGroups(context.Background(), res)

	if res.ByKey[0].Name != "7" {
		t.Fatalf("查询失败时应保留 ID，实得 %q", res.ByKey[0].Name)
	}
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

// 多个 AuthKey 可以是同一个项目（轮换密钥但沿用项目名）。
// 若不合并，图上会出现两行同名标签，读者无法理解为什么同名却分开统计。
func TestResolveKeyGroupsMergesSameName(t *testing.T) {
	setupStatsDB(t)
	ctx := context.Background()

	keys := setupStatsKeys(t,
		models.AuthKey{Name: "同一项目", Key: "k-a"},
		models.AuthKey{Name: "同一项目", Key: "k-b"},
	)

	res := &StatsResult{ByKey: []GroupStat{
		{
			Name:  strconv.FormatUint(uint64(keys[0].ID), 10),
			Total: 3, Success: 2, Error: 1, Prompt: 100, Completion: 10,
			TotalTokens: 110, Cached: 40, Retries: 1, Cost: 1.5,
			AvgTps: 10, AvgFirstChunkMs: 100, AvgProxyMs: 200, MaxTps: 30, P95FirstChunkMs: 300,
		},
		{
			Name:  strconv.FormatUint(uint64(keys[1].ID), 10),
			Total: 5, Success: 4, Error: 1, Prompt: 300, Completion: 30,
			TotalTokens: 330, Cached: 60, Retries: 2, Cost: 2.5,
			AvgTps: 20, AvgFirstChunkMs: 200, AvgProxyMs: 400, MaxTps: 50, P95FirstChunkMs: 250,
		},
	}}
	resolveKeyGroups(ctx, res)

	if len(res.ByKey) != 1 {
		t.Fatalf("同名分组应合并为 1 组，实得 %d：%+v", len(res.ByKey), res.ByKey)
	}
	g := res.ByKey[0]
	requireStat(t, "解析后的项目名", g.Name, "同一项目")
	requireStat(t, "合并 Total", g.Total, 8)
	requireStat(t, "合并 Success", g.Success, 6)
	requireStat(t, "合并 Error", g.Error, 2)
	requireStat(t, "合并 Prompt", g.Prompt, 400)
	requireStat(t, "合并 Completion", g.Completion, 40)
	requireStat(t, "合并 TotalTokens", g.TotalTokens, 440)
	requireStat(t, "合并 Cached", g.Cached, 100)
	requireStat(t, "合并重试次数", g.Retries, 3)
	requireStatNear(t, "合并成本", g.Cost, 4, 1e-9)
	// 比率必须从合并后的计数重算，不能对两个比率取平均
	requireStatNear(t, "重算成功率 6/(6+2)", g.SuccessRate, 75, 1e-9)
	requireStatNear(t, "重算缓存命中率 100/400", g.CacheHitRate, 25, 1e-9)
	// 均值按成功数加权：(10*2 + 20*4)/6 = 16.67
	requireStatNear(t, "加权平均 TPS", g.AvgTps, 100.0/6, 1e-9)
	requireStatNear(t, "加权平均首包 (ms)", g.AvgFirstChunkMs, 1000.0/6, 1e-9)
	requireStatNear(t, "加权平均代理耗时 (ms)", g.AvgProxyMs, 2000.0/6, 1e-9)
	requireStat(t, "合并 TPS 峰值", g.MaxTps, 50)
	requireStat(t, "P95 无法精确合并，取上界", g.P95FirstChunkMs, 300)
}

func TestResolveKeyGroupsKeepsDistinctNames(t *testing.T) {
	setupStatsDB(t)
	ctx := context.Background()

	keys := setupStatsKeys(t,
		models.AuthKey{Name: "甲项目", Key: "k0"},
		models.AuthKey{Name: "乙项目", Key: "k1"},
	)

	res := &StatsResult{ByKey: []GroupStat{
		{Name: strconv.FormatUint(uint64(keys[0].ID), 10), Total: 1},
		{Name: strconv.FormatUint(uint64(keys[1].ID), 10), Total: 2},
	}}
	resolveKeyGroups(ctx, res)

	if len(res.ByKey) != 2 {
		t.Fatalf("不同名不应合并，实得 %d", len(res.ByKey))
	}
	// 按总量降序：乙项目(2) 在前
	if res.ByKey[0].Name != "乙项目" || res.ByKey[1].Name != "甲项目" {
		t.Fatalf("排序不符：%+v", res.ByKey)
	}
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
			t.Parallel()
			got := weightedMean(tc.a, tc.aCount, tc.b, tc.bCount)
			requireStatNear(t, "weightedMean", got, tc.want, 1e-9)
		})
	}
}

// 峰值取两者较大值，两个方向都要覆盖：
// 上例会命中 MaxTps 分支，但 P95 恰好是 a 更大（if 体未执行）。
func TestMergeGroupStatsTakesLargerMaxima(t *testing.T) {
	t.Parallel()

	a := GroupStat{Name: "x", Success: 1, MaxTps: 10, P95FirstChunkMs: 100}
	b := GroupStat{Name: "x", Success: 1, MaxTps: 99, P95FirstChunkMs: 999}
	got := mergeGroupStats(a, b)

	requireStat(t, "MaxTps 较大值", got.MaxTps, 99)
	requireStat(t, "P95 上界", got.P95FirstChunkMs, 999)
}

package service

import (
	"fmt"
	"testing"
	"time"

	"github.com/atopos31/llmio/consts"
	"github.com/atopos31/llmio/models"
)

// seedStatsRows 造一批形状接近线上的行：状态、模型、提供商、UA 都有多值，
// 单价与 token 非零，失败行带错误文本。
func seedStatsRows(t *testing.T, n int) time.Time {
	t.Helper()
	base := statsBaseTime()
	rows := make([]models.ChatLog, n)
	for i := range n {
		l := logAt(0, base.Add(time.Duration(i)*time.Minute), consts.StatusSuccess)
		switch i % 5 {
		case 2:
			l.Status = consts.StatusError
			l.Error = `status: 429, body: rate limited`
		case 4:
			l.Status = consts.StatusRunning
		}
		l.Name = fmt.Sprintf("model-%d", i%3)
		l.ProviderName = fmt.Sprintf("provider-%d", i%2)
		l.ProviderModel = fmt.Sprintf("pm-%d", i%3)
		l.UserAgent = fmt.Sprintf("ua-%d", i%4)
		l.Style = consts.StyleOpenAI
		l.UpstreamStyle = consts.StyleOpenAI
		l.ProxyTime = time.Duration(100+i) * time.Millisecond
		l.FirstChunkTime = time.Duration(50+i%40) * time.Millisecond
		l.Tps = float64(20 + i%30)
		l.Size = 1000 + i
		l.Retry = i % 3
		l.Backup = i%7 == 0
		l.Usage = statsUsage(100, 10, 50)
		setStatsRates(&l, 1.5, 0.5, 4)
		rows[i] = l
	}
	requireNoError(t, models.DB.CreateInBatches(rows, 50).Error)
	return base
}

// GORM 独立解码完整行，核对手写 Scan 的列顺序、空值与截断边界。
func TestComputeStatsMatchesGORM(t *testing.T) {
	setupStatsDB(t)
	base := seedStatsRows(t, 120)

	f := StatsFilter{
		From:        base.Add(-time.Hour),
		To:          base.Add(4 * time.Hour),
		Granularity: "1h",
	}

	for _, limit := range []int{StatsScanLimit, 120, 119} {
		setStatsScanLimit(t, limit)
		assertSameStats(t, f, min(120, limit), limit < 120)
	}
}

func assertSameStats(t *testing.T, f StatsFilter, count int, truncated bool) *StatsResult {
	t.Helper()
	got := computeTestStats(t, f, truncated)
	var logs []models.ChatLog
	requireNoError(t, statsLogsQuery(models.DB, f).Find(&logs).Error)
	requireStat(t, "GORM 多读一条探测截断", len(logs) > StatsScanLimit, truncated)
	requireStat(t, "GORM 行数", min(len(logs), StatsScanLimit), count)
	requireStat(t, "流式行数", got.KPI.Total, int64(count))
	a := newStatsAccumulator(f)
	for i := range logs {
		if i > 0 && logs[i].CreatedAt.After(logs[i-1].CreatedAt) {
			t.Fatalf("日志未按时间倒序：%v 排在 %v 之后", logs[i].CreatedAt, logs[i-1].CreatedAt)
		}
		if i < count {
			a.add(&logs[i])
		}
	}
	requireStatsResult(t, got, a.result(truncated))
	return got
}

func requireStatsResult(t *testing.T, got *StatsResult, want StatsResult) {
	t.Helper()
	resolveKeyGroups(t.Context(), &want)
	want.GeneratedAt = got.GeneratedAt
	requireStat(t, "统计结果", *got, want)
}

func TestComputeStatsResetsNullableFields(t *testing.T) {
	setupStatsDB(t)
	requireNoError(t, models.DB.Exec(`INSERT INTO chat_logs (created_at, status, error, retry) VALUES
		('2026-09-29 10:00:00', 'success', NULL, NULL),
		('2026-09-29 10:15:00', 'error', 'status: 429, body: rate limited', 2)`).Error)
	latest := logAt(9, statsBaseTime().Add(20*time.Minute), consts.StatusSuccess)
	latest.PromptTokensDetails.CachedTokens = 27
	insertStatsLogs(t, latest)
	f := StatsFilter{From: statsBaseTime().Add(-time.Hour), To: statsBaseTime().Add(time.Hour)}
	got := assertSameStats(t, f, 3, false)
	requireStat(t, "混合失败行", got.KPI.Failed, 1)
	requireStat(t, "NULL 不沿用上一行", got.KPI.CachedTokens, 27)
}

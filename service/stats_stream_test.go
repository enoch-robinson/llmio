package service

import (
	"encoding/json"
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
	rows := make([]models.ChatLog, 0, n)
	for i := range n {
		status := consts.StatusSuccess
		errText := ""
		switch i % 5 {
		case 2:
			status = consts.StatusError
			errText = `status: 429, body: rate limited`
		case 4:
			status = consts.StatusRunning
		}
		rows = append(rows, models.ChatLog{
			Name:           fmt.Sprintf("model-%d", i%3),
			ProviderName:   fmt.Sprintf("provider-%d", i%2),
			ProviderModel:  fmt.Sprintf("pm-%d", i%3),
			Status:         status,
			UserAgent:      fmt.Sprintf("ua-%d", i%4),
			Style:          consts.StyleOpenAI,
			UpstreamStyle:  consts.StyleOpenAI,
			CreatedAt:      base.Add(time.Duration(i) * time.Minute),
			ProxyTime:      time.Duration(100+i) * time.Millisecond,
			FirstChunkTime: time.Duration(50+i%40) * time.Millisecond,
			Tps:            float64(20 + i%30),
			Size:           1000 + i,
			Retry:          i % 3,
			Backup:         i%7 == 0,
			Error:          errText,
			Usage: models.Usage{
				PromptTokens:        100,
				CompletionTokens:    50,
				TotalTokens:         150,
				PromptTokensDetails: models.PromptTokensDetails{CachedTokens: 10},
			},
			InputPrice:     1.5,
			OutputPrice:    4,
			CacheReadPrice: 0.5,
			Currency:       "CNY",
		})
	}
	requireNoError(t, models.DB.CreateInBatches(rows, 50).Error)
	return base
}

// ComputeStats 现在走流式读，LoadChatLogs + Aggregate 走切片读。两条路必须
// 逐字段给出**完全相同**的结果——否则"省内存"就成了"悄悄换了口径"。
func TestComputeStatsMatchesAggregatePath(t *testing.T) {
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
	logs := loadStatsLogs(t, f, truncated)
	requireStat(t, "GORM 行数", len(logs), count)
	requireStat(t, "流式行数", got.KPI.Total, int64(count))
	want := Aggregate(logs, f)
	want.Truncated = truncated
	fillTrendWindow(&want, f)
	resolveKeyGroups(t.Context(), &want)
	got.GeneratedAt = 0
	want.GeneratedAt = 0
	gotJSON, err := json.Marshal(got)
	requireNoError(t, err)
	wantJSON, err := json.Marshal(&want)
	requireNoError(t, err)
	requireStat(t, "直读与 GORM 对照", string(gotJSON), string(wantJSON))
	return got
}

// 老库里的历史行可能是整片 NULL（tps / token / 单价 / 时段都是后加的列）。
// 直读 Scan 必须与 GORM 一样把它们当零值——否则分析页在老库上直接 500。
func TestComputeStatsToleratesLegacyNullColumns(t *testing.T) {
	setupStatsDB(t)

	// 除了必备的几列，其余一律留 NULL，模拟十几代迁移之前写下的行
	for _, ts := range []string{"2026-09-29 10:00:00", "2026-09-29 10:05:00", "2026-09-29 10:10:00"} {
		if err := models.DB.Exec(`INSERT INTO chat_logs
			(created_at, name, provider_name, provider_model, status, user_agent, auth_key_id, retry,
			 proxy_time, first_chunk_time, tps, prompt_tokens, completion_tokens, total_tokens,
			 prompt_tokens_details, input_price, output_price, cache_read_price, currency, error)
			VALUES (?, 'legacy', 'p', 'pm', 'success', NULL, NULL, NULL, NULL, NULL, NULL,
			        NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL)`, ts).Error; err != nil {
			t.Fatalf("seed legacy row: %v", err)
		}
	}

	// 再混一条正常的失败行：确认 NULL 与有值的行混在一起也一致
	if err := models.DB.Exec(`INSERT INTO chat_logs
		(created_at, name, provider_name, provider_model, status, error, retry)
		VALUES ('2026-09-29 10:15:00', 'legacy', 'p', 'pm', 'error', 'status: 429, body: rate limited', 2)`).Error; err != nil {
		t.Fatalf("seed error row: %v", err)
	}

	f := StatsFilter{From: statsBaseTime().Add(-time.Hour), To: statsBaseTime().Add(time.Hour)}
	got := assertSameStats(t, f, 4, false)
	requireStat(t, "混合失败行", got.KPI.Failed, 1)

	latest := logAt(9, statsBaseTime().Add(20*time.Minute), consts.StatusSuccess)
	latest.PromptTokensDetails.CachedTokens = 27
	insertStatsLogs(t, latest)
	got = assertSameStats(t, f, 5, false)
	requireStat(t, "NULL 不沿用上一行", got.KPI.CachedTokens, 27)
}

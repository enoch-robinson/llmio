package service

import (
	"context"
	"database/sql"
	"encoding/json"

	"github.com/atopos31/llmio/models"
)

// COALESCE 把历史行里的 NULL 收成零值：老库里 tps / token / 单价 / 用户代理都
// 可能是 NULL（这些列都是后加的，AutoMigrate 不给存量行填默认值），而直接 Scan
// 到 string/float64 遇到 NULL 会报错。GORM 那边是自己把 NULL 落成零值，两边口径
// 必须一致——由 TestComputeStatsToleratesLegacyNullColumns 与
// TestComputeStatsMatchesAggregatePath 逐字段比对保证。
const statsLogColumns = `id, created_at,
	COALESCE(name, ''), COALESCE(provider_name, ''), COALESCE(provider_model, ''),
	COALESCE(user_agent, ''), COALESCE(status, ''),
	COALESCE(auth_key_id, 0), COALESCE(retry, 0),
	COALESCE(proxy_time, 0), COALESCE(first_chunk_time, 0), COALESCE(tps, 0),
	COALESCE(currency, ''),
	COALESCE(prompt_tokens, 0), COALESCE(completion_tokens, 0), COALESCE(total_tokens, 0),
	COALESCE(prompt_tokens_details, ''),
	COALESCE(input_price, 0), COALESCE(output_price, 0), COALESCE(cache_read_price, 0),
	COALESCE(error, '')`

// scanStatsLogRow 把一行直接扫进 models.ChatLog。
//
// 不用 gorm 的 ScanRows：它每行都走一遍反射找字段、分配中间值，实测比直接
// Scan 慢一倍多（90k 行：12.7 µs/行 → 约 5 µs/行）。分析页一次要过几万行，
// 这个差距在 100m CPU 的容器上就是几十秒。
func scanStatsLogRow(rows *sql.Rows, l *models.ChatLog) error {
	*l = models.ChatLog{}
	var details string
	if err := rows.Scan(
		&l.ID, &l.CreatedAt, &l.Name, &l.ProviderName, &l.ProviderModel, &l.UserAgent, &l.Status,
		&l.AuthKeyID, &l.Retry, &l.ProxyTime, &l.FirstChunkTime, &l.Tps, &l.Currency,
		&l.PromptTokens, &l.CompletionTokens, &l.TotalTokens,
		&details,
		&l.InputPrice, &l.OutputPrice, &l.CacheReadPrice,
		&l.Error,
	); err != nil {
		return err
	}
	// 缓存命中数存在 JSON 列里（gorm serializer:json）。解析失败按零值处理：
	// 统计少算几个缓存 token 远好过整页报错。
	if details != "" {
		_ = json.Unmarshal([]byte(details), &l.PromptTokensDetails)
	}
	return nil
}

func ComputeStats(ctx context.Context, f StatsFilter) (*StatsResult, bool, error) {
	rows, err := statsLogsQuery(models.DB.WithContext(ctx), f).Select(statsLogColumns).Rows()
	if err != nil {
		return nil, false, err
	}
	bucket, _ := ResolveBucket(f.Granularity, f.To.Sub(f.From))
	a := newStatsAccumulator(f, bucket)
	truncated, err := a.scan(rows)
	if err != nil {
		return nil, false, err
	}
	res := a.result(f, truncated)
	resolveKeyGroups(ctx, &res)
	return &res, truncated, nil
}

func (a *statsAccumulator) scan(rows *sql.Rows) (bool, error) {
	defer rows.Close()
	var l models.ChatLog
	for i := 0; rows.Next(); i++ {
		if i >= StatsScanLimit {
			return true, nil
		}
		if err := scanStatsLogRow(rows, &l); err != nil {
			return false, err
		}
		a.add(&l)
	}
	return false, rows.Err()
}

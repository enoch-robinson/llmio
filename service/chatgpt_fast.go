package service

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/atopos31/llmio/consts"
	"github.com/atopos31/llmio/models"
)

type FastStats struct {
	Requests        int64   `json:"requests"`
	FastRequests    int64   `json:"fast_requests"`
	Verified        int64   `json:"verified"`
	Downgraded      int64   `json:"downgraded"`
	FastTokens      int64   `json:"fast_tokens"`
	FastFirstMS     float64 `json:"fast_first_ms"`
	StandardFirstMS float64 `json:"standard_first_ms"`
	FastTPS         float64 `json:"fast_tps"`
	StandardTPS     float64 `json:"standard_tps"`
}

type speedAverage struct {
	first, tps   float64
	nFirst, nTPS int
}

func (a *speedAverage) add(first time.Duration, tps float64) {
	if first > 0 {
		a.nFirst++
		a.first += (float64(first)/float64(time.Millisecond) - a.first) / float64(a.nFirst)
	}
	if tps > 0 {
		a.nTPS++
		a.tps += (tps - a.tps) / float64(a.nTPS)
	}
}

// Only include retained attempts with explicit speed accounting from this
// grant. Historical rows without tier data aren't evidence of Standard speed.
func ChatGPTFastStats(ctx context.Context, authorizedAt, now time.Time) (FastStats, error) {
	var stats FastStats
	since := now.Add(-24 * time.Hour)
	if authorizedAt.After(since) {
		since = authorizedAt
	}
	rows, err := models.DB.WithContext(ctx).Model(&models.ChatLog{}).
		Select("created_at, status, bridge_notes, COALESCE(first_chunk_time,0), COALESCE(tps,0), COALESCE(total_tokens,0)").
		Where("upstream_style = ? AND created_at >= ? AND status IN ? AND bridge_notes IS NOT NULL",
			consts.StyleChatGPT, since.UTC().Add(-24*time.Hour), []string{consts.StatusSuccess, consts.StatusError}).Rows()
	if err != nil {
		return stats, err
	}
	defer rows.Close()
	var fast, standard speedAverage
	for rows.Next() {
		var at time.Time
		var status, raw string
		var first time.Duration
		var tps float64
		var tokens int64
		if err := rows.Scan(&at, &status, &raw, &first, &tps, &tokens); err != nil {
			return FastStats{}, err
		}
		if at.Before(since) || at.After(now) {
			continue
		}
		notes := strings.Split(raw, ",")
		requested := slices.Contains(notes, "tier_request_fast")
		if !requested && !slices.Contains(notes, "tier_request_default") {
			continue
		}
		stats.Requests++
		if requested {
			stats.FastRequests++
			// A fallback attempt may itself fail or omit the actual tier.
			if slices.Contains(notes, "tier_actual_default") {
				stats.Downgraded++
			}
		}
		if slices.Contains(notes, "tier_actual_fast") {
			stats.FastTokens += max(0, tokens)
			if requested && status == consts.StatusSuccess {
				stats.Verified++
			}
			if status == consts.StatusSuccess {
				fast.add(first, tps)
			}
		} else if status == consts.StatusSuccess && slices.Contains(notes, "tier_actual_default") {
			standard.add(first, tps)
		}
	}
	stats.FastFirstMS, stats.FastTPS = fast.first, fast.tps
	stats.StandardFirstMS, stats.StandardTPS = standard.first, standard.tps
	return stats, rows.Err()
}

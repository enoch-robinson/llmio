package service

import (
	"cmp"
	"context"
	"encoding/json"
	"maps"
	"slices"
	"time"

	"github.com/atopos31/llmio/consts"
	"github.com/atopos31/llmio/models"
	"gorm.io/gorm"
)

type ChatGPTModelUsage struct {
	Name     string `json:"name"`
	Requests int64  `json:"requests"`
	Tokens   int64  `json:"tokens"`
}

type ChatGPTPeriod struct {
	Hours              int                 `json:"hours"`
	Since              time.Time           `json:"since"`
	Requests           int64               `json:"requests"`
	Reported           int64               `json:"reported"`
	Input              int64               `json:"input"`
	Output             int64               `json:"output"`
	Cached             int64               `json:"cached"`
	CacheReportedInput int64               `json:"cache_reported_input"`
	Models             []ChatGPTModelUsage `json:"models"`
}

func chatGPTSince(authorizedAt, now time.Time, hours int) time.Time {
	since := now.Add(-time.Duration(hours) * time.Hour)
	if authorizedAt.After(since) {
		return authorizedAt
	}
	return since
}

// SQLite stores wall-clock timestamps with offsets. Use an indexed coarse
// bound, then compare instants, including after a server timezone change.
func chatGPTAttempts(ctx context.Context, since time.Time) *gorm.DB {
	return models.DB.WithContext(ctx).Model(&models.ChatLog{}).
		Where("upstream_style = ? AND created_at >= ? AND status IN ?", consts.StyleChatGPT,
			since.UTC().Add(-24*time.Hour), []string{consts.StatusSuccess, consts.StatusError})
}

func chatGPTCacheRead(details []byte, input int64) (int64, bool) {
	var d struct {
		CachedTokens    *int64          `json:"cached_tokens"`
		CacheUnreported json.RawMessage `json:"cache_unreported"`
	}
	if input <= 0 || json.Unmarshal(details, &d) != nil || d.CachedTokens == nil {
		return 0, false
	}
	if d.CacheUnreported != nil && string(d.CacheUnreported) != "false" {
		return 0, false
	}
	cached := *d.CachedTokens
	return cached, cached >= 0 && cached <= input
}

// ChatGPTUsage summarizes retained, completed gateway attempts, not plan limits.
// Include failures with usage. Never load prompts, outputs, keys or error text.
func ChatGPTUsage(ctx context.Context, authorizedAt, now time.Time) ([]ChatGPTPeriod, error) {
	periods := []ChatGPTPeriod{{Hours: 5}, {Hours: 168}}
	for i := range periods {
		p := &periods[i]
		p.Since = chatGPTSince(authorizedAt, now, p.Hours)

	}
	rows, err := chatGPTAttempts(ctx, periods[1].Since).
		Select("created_at, provider_model, prompt_tokens, completion_tokens, prompt_tokens_details").Rows()
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	byModel := [2]map[string]ChatGPTModelUsage{{}, {}}
	for rows.Next() {
		var at time.Time
		var name string
		var input, output int64
		var details []byte
		if err := rows.Scan(&at, &name, &input, &output, &details); err != nil {
			return nil, err
		}
		if at.Before(periods[1].Since) || at.After(now) {
			continue
		}
		input, output = max(0, input), max(0, output)
		cached, cacheReported := chatGPTCacheRead(details, input)
		for i := range periods {
			p := &periods[i]
			if at.Before(p.Since) {
				continue
			}
			p.Requests++
			if input > 0 || output > 0 {
				p.Reported++
			}
			p.Input += input
			p.Output += output
			if cacheReported {
				p.CacheReportedInput += input
				p.Cached += cached
			}
			model := byModel[i][name]
			model.Name = name
			model.Requests++
			model.Tokens += input + output
			byModel[i][name] = model
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for i := range periods {
		p := &periods[i]
		p.Models = slices.AppendSeq([]ChatGPTModelUsage{}, maps.Values(byModel[i]))
		slices.SortFunc(p.Models, func(a, b ChatGPTModelUsage) int {
			return cmp.Or(cmp.Compare(b.Tokens, a.Tokens), cmp.Compare(a.Name, b.Name))
		})
		p.Models = p.Models[:min(5, len(p.Models))]
	}
	return periods, nil
}

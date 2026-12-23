package service

import (
	"cmp"
	"context"
	"encoding/json"
	"slices"
	"time"

	"github.com/atopos31/llmio/consts"
	"github.com/atopos31/llmio/models"
)

type ChatGPTModelUsage struct {
	Name     string `json:"name"`
	Requests int64  `json:"requests"`
	Tokens   int64  `json:"tokens"`
}

type ChatGPTPeriod struct {
	Hours    int                 `json:"hours"`
	Since    time.Time           `json:"since"`
	Requests int64               `json:"requests"`
	Reported int64               `json:"reported"`
	Input    int64               `json:"input"`
	Output   int64               `json:"output"`
	Cached   int64               `json:"cached"`
	Models   []ChatGPTModelUsage `json:"models"`
}

// ChatGPTUsage summarizes retained, completed gateway attempts, not plan limits.
// Include failures with usage. Never load prompts, outputs, keys or error text.
func ChatGPTUsage(ctx context.Context, authorizedAt, now time.Time) ([]ChatGPTPeriod, error) {
	periods := []ChatGPTPeriod{{Hours: 5}, {Hours: 168}}
	for i := range periods {
		p := &periods[i]
		p.Since = now.Add(-time.Duration(p.Hours) * time.Hour)
		if authorizedAt.After(p.Since) {
			p.Since = authorizedAt
		}
		p.Models = []ChatGPTModelUsage{}
	}
	// SQLite stores wall-clock timestamps with offsets. Use an indexed coarse
	// bound, then compare instants, including after a server timezone change.
	rows, err := models.DB.WithContext(ctx).Model(&models.ChatLog{}).
		Select("created_at, provider_model, prompt_tokens, completion_tokens, prompt_tokens_details").
		Where("upstream_style = ? AND created_at >= ? AND status IN ?", consts.StyleChatGPT,
			periods[1].Since.UTC().Add(-24*time.Hour), []string{consts.StatusSuccess, consts.StatusError}).Rows()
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
		var cached int64
		var d models.PromptTokensDetails
		if json.Unmarshal(details, &d) == nil {
			cached = min(input, max(0, d.CachedTokens))
		}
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
			p.Cached += cached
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
		for _, model := range byModel[i] {
			p.Models = append(p.Models, model)
		}
		slices.SortFunc(p.Models, func(a, b ChatGPTModelUsage) int {
			return cmp.Or(cmp.Compare(b.Tokens, a.Tokens), cmp.Compare(a.Name, b.Name))
		})
		p.Models = p.Models[:min(5, len(p.Models))]
	}
	return periods, nil
}

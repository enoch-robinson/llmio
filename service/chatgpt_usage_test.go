package service

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/atopos31/llmio/consts"
	"github.com/atopos31/llmio/models"
)

func TestChatGPTUsage(t *testing.T) {
	db := setupChatGPTSetupDB(t)
	requireNoError(t, db.AutoMigrate(&models.ChatLog{}))
	now := time.Date(2026, 1, 15, 12, 30, 0, 0, time.UTC)
	row := func(age time.Duration, input int64) models.ChatLog {
		return models.ChatLog{
			CreatedAt:     now.Add(-age).In(time.FixedZone("UTC+8", 8*3600)),
			UpstreamStyle: consts.StyleChatGPT, ProviderModel: "a", Status: consts.StatusSuccess,
			Usage: models.Usage{PromptTokens: input, CompletionTokens: 3,
				PromptTokensDetails: models.PromptTokensDetails{CachedTokens: 4}},
		}
	}
	h := time.Hour
	rows := []models.ChatLog{row(5*h, 8), row(6*h, 25), row(168*h, 6), row(169*h, 10),
		row(h, 15), row(h, 100), row(-h, 100), row(h, 100)}
	rows[1].ProviderModel = "b"
	rows[1].Status = consts.StatusError
	rows[4].Usage = models.Usage{}
	rows[5].UpstreamStyle = consts.StyleOpenAI
	rows[7].Status = consts.StatusRunning
	requireNoError(t, db.Create(&rows).Error)
	get := func(age time.Duration) []ChatGPTPeriod {
		t.Helper()
		p, err := ChatGPTUsage(t.Context(), now.Add(-age), now)
		if err != nil || len(p) != 2 {
			t.Fatalf("periods=%+v err=%v", p, err)
		}
		return p
	}
	p := get(200 * h)
	if a := p[0]; a.Requests != 2 || a.Reported != 1 || a.Input != 8 || a.Cached != 4 || a.Output != 3 || a.Models[0].Tokens != 11 {
		t.Fatalf("5h: %+v", a)
	}
	if b := p[1]; b.Requests != 4 || b.Reported != 3 || b.Input != 39 || b.Cached != 12 || b.Output != 9 || b.Models[0].Name != "b" {
		t.Fatalf("7d: %+v", b)
	}
	if b := get(5 * h)[1]; b.Requests != 2 || !b.Since.Equal(now.Add(-5*h)) {
		t.Fatalf("authorization boundary: %+v", b)
	}
	if b := get(0)[1]; b.Requests != 0 || b.Models == nil {
		t.Fatalf("new account: %+v", b)
	}
	for _, name := range []string{"z", "j", "i", "h", "g", "f"} {
		item := row(time.Minute, 2)
		item.PromptTokensDetails.CachedTokens = 2
		item.ProviderModel = name
		requireNoError(t, db.Create(&item).Error)
	}
	if b := get(time.Minute)[1]; b.Requests != 6 || b.Input != 12 || b.Cached != 12 ||
		len(b.Models) != 5 || b.Models[0].Name != "f" || b.Models[4].Name != "j" {
		t.Fatalf("ranking must not truncate totals or double-count cached input: %+v", b)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := ChatGPTUsage(ctx, now.Add(-h), now); err == nil {
		t.Fatal("interrupted query reported as a valid empty window")
	}
}

func TestChatGPTUsageCacheMetering(t *testing.T) {
	db := setupChatGPTSetupDB(t)
	requireNoError(t, db.AutoMigrate(&models.ChatLog{}))
	now := time.Date(2026, 1, 15, 12, 30, 0, 0, time.UTC)
	add := func(age time.Duration, status string, input int64, details any) {
		t.Helper()
		row := models.ChatLog{
			CreatedAt: now.Add(-age), UpstreamStyle: consts.StyleChatGPT, ProviderModel: "a", Status: status,
			Usage: models.Usage{PromptTokens: input, CompletionTokens: 1},
		}
		requireNoError(t, db.Create(&row).Error)
		requireNoError(t, db.Model(&row).UpdateColumn("prompt_tokens_details", details).Error)
	}
	for _, details := range []any{
		nil, `null`, `{}`, `{`, `{"cached_tokens":null}`, `{"cached_tokens":"0"}`,
		`{"cache_write_tokens":3}`, `{"cached_tokens":0,"cache_unreported":true}`,
		`{"cached_tokens":3,"cache_unreported":true}`, `{"cached_tokens":-1}`, `{"cached_tokens":11}`,
		`{"cached_tokens":0,"cache_unreported":null}`, `{"cached_tokens":0,"cache_unreported":"false"}`,
	} {
		add(time.Hour, consts.StatusSuccess, 10, details)
	}
	add(time.Hour, consts.StatusSuccess, 0, `{"cached_tokens":1}`)
	add(6*time.Hour, consts.StatusSuccess, 30, `{"cached_tokens":0}`)
	add(7*time.Hour, consts.StatusError, 60, `{"cached_tokens":25,"cache_unreported":false}`)

	periods, err := ChatGPTUsage(t.Context(), now.Add(-24*time.Hour), now)
	requireNoError(t, err)
	if len(periods) != 2 {
		t.Fatalf("periods=%+v", periods)
	}
	for i, want := range []struct{ input, reported, metered, cached int64 }{
		{130, 14, 0, 0},
		{220, 16, 90, 25},
	} {
		p := periods[i]
		data, err := json.Marshal(p)
		requireNoError(t, err)
		var wire struct {
			CacheReportedInput *int64 `json:"cache_reported_input"`
		}
		requireNoError(t, json.Unmarshal(data, &wire))
		if wire.CacheReportedInput == nil || *wire.CacheReportedInput != want.metered || p.Cached != want.cached ||
			p.Input != want.input || p.Reported != want.reported || p.Output != want.reported {
			t.Errorf("unexpected cache metering: %s", data)
		}
	}
}

func TestChatGPTUsageKeepsDispatchTime(t *testing.T) {
	start := time.Now().Add(-time.Hour)
	id, err := BeginLog(models.ChatLog{CreatedAt: start, UpstreamStyle: consts.StyleChatGPT})
	requireNoError(t, err)
	defer AbandonLog(id)
	if row, ok := theRecorder.get(id); !ok || !row.CreatedAt.Equal(start) {
		t.Fatal("slow response would move into the next authorization")
	}
}

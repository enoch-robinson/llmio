package service

import (
	"context"
	"testing"
	"time"

	"github.com/atopos31/llmio/consts"
	"github.com/atopos31/llmio/models"
)

func TestChatGPTUsage(t *testing.T) {
	db := setupChatGPTSetupDB(t)
	if err := db.AutoMigrate(&models.ChatLog{}); err != nil {
		t.Fatal(err)
	}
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
	if err := db.Create(&rows).Error; err != nil {
		t.Fatal(err)
	}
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
		item.ProviderModel = name
		if err := db.Create(&item).Error; err != nil {
			t.Fatal(err)
		}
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

func TestChatGPTUsageKeepsDispatchTime(t *testing.T) {
	start := time.Now().Add(-time.Hour)
	id, err := BeginLog(models.ChatLog{CreatedAt: start, UpstreamStyle: consts.StyleChatGPT})
	if err != nil {
		t.Fatal(err)
	}
	defer AbandonLog(id)
	if row, ok := theRecorder.get(id); !ok || !row.CreatedAt.Equal(start) {
		t.Fatal("slow response would move into the next authorization")
	}
}

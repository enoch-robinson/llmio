package service

import (
	"testing"
	"time"

	"github.com/atopos31/llmio/consts"
	"github.com/atopos31/llmio/models"
)

func TestChatGPTFastFallbackCacheDiagnostic(t *testing.T) {
	notes := NewBridgeNotes()
	ctx := notes.tierContext(t.Context(), "fast", false)
	notes.recordCache(models.CacheDiagnostic{SessionHeaderApplied: true, ExplicitBreakpoints: 2})
	first := notes.subscriptionResult()

	notes.tierContext(ctx, "default", true)
	blocked := notes.subscriptionResult()
	if blocked.cache != nil || blocked.tierNotes("") != "tier_request_fast,tier_actual_unknown,tier_fallback" {
		t.Fatalf("fallback before dispatch: notes=%q cache=%+v", blocked.tierNotes(""), blocked.cache)
	}

	retry := models.CacheDiagnostic{SkipReason: "missing_key"}
	notes.recordCache(retry)
	if got := notes.subscriptionResult().cache; got == nil || *got != retry {
		t.Fatalf("fallback after dispatch: %+v", got)
	}
	if first.cache == nil || !first.cache.SessionHeaderApplied || first.cache.ExplicitBreakpoints != 2 || blocked.cache != nil {
		t.Fatal("dispatch changed an earlier diagnostic snapshot")
	}
}

func TestChatGPTFastStats(t *testing.T) {
	db := setupChatGPTSetupDB(t)
	requireNoError(t, db.AutoMigrate(&models.ChatLog{}))
	now := time.Date(2026, 1, 15, 12, 30, 0, 0, time.UTC)
	row := func(age time.Duration, notes string, ms int) models.ChatLog {
		return models.ChatLog{
			CreatedAt:     now.Add(-age).In(time.FixedZone("UTC-8", -8*3600)),
			UpstreamStyle: consts.StyleChatGPT, Status: consts.StatusSuccess, BridgeNotes: notes,
			FirstChunkTime: time.Duration(ms) * time.Millisecond, Tps: float64(ms) / 2,
			Usage: models.Usage{TotalTokens: 3},
		}
	}
	h := time.Hour
	const fast = "tier_request_fast,tier_actual_fast"
	rows := []models.ChatLog{
		row(25*h, fast, 500), row(-h, fast, 500), row(h, "", 500),
		row(h, fast, 500), row(h, fast, 500), row(h, fast, 500),
		row(24*h, fast, 20), row(h, fast, 40),
		row(h, "tier_request_default,tier_actual_default", 80),
		row(h, "tier_request_fast,tier_actual_default,tier_downgraded", 120),
		row(h, "tier_request_fast,tier_actual_unknown,tier_fallback", 500),
	}
	rows[3].UpstreamStyle = consts.StyleOpenAI
	rows[4].Status = consts.StatusRunning
	rows[5].Status = consts.StatusError
	requireNoError(t, db.Create(&rows).Error)
	want := FastStats{Requests: 6, FastRequests: 5, Verified: 2, Downgraded: 1, FastTokens: 9,
		FastFirstMS: 30, FastTPS: 15, StandardFirstMS: 100, StandardTPS: 50}
	if got, err := ChatGPTFastStats(t.Context(), now.Add(-48*h), now); err != nil || got != want {
		t.Fatalf("24h: %+v err=%v", got, err)
	}
	if got, err := ChatGPTFastStats(t.Context(), now, now); err != nil || got != (FastStats{}) {
		t.Fatalf("new authorization: %+v err=%v", got, err)
	}
}

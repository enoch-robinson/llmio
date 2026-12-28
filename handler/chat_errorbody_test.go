package handler

import (
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/atopos31/llmio/consts"
	"github.com/atopos31/llmio/models"
)

func largeCompletionBody(contentLen int) string {
	return `{"id":"1","object":"chat.completion","model":"test-model","choices":[{"index":0,"finish_reason":"stop","message":{"role":"assistant","content":"` +
		strings.Repeat("x", contentLen) +
		`"}}],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`
}

func checkRelayResponse(t *testing.T, status int, contentType, body, matcher, retry string, wantStatus int) models.ChatLog {
	t.Helper()
	up := relayServer(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", contentType)
		if retry != "" {
			w.Header().Set("Retry-After", retry)
		}
		w.WriteHeader(status)
		io.WriteString(w, body)
	})
	setupErrorBodyDB(t, up.URL, matcher)
	w := doChatRequest(t)
	if wantStatus == 0 {
		if w.Code < 500 {
			t.Fatalf("expected matcher failure, got %d", w.Code)
		}
	} else if w.Code != wantStatus {
		t.Fatalf("HTTP %d, want %d", w.Code, wantStatus)
	}
	if retry != "" && w.Header().Get("Retry-After") != retry {
		t.Errorf("retry=%q", w.Header().Get("Retry-After"))
	}
	if w.Code >= 300 {
		return waitRelayLog(t, consts.StatusError)
	}
	if w.Body.String() != body {
		t.Errorf("response changed: got %d bytes, want %d", w.Body.Len(), len(body))
	}
	return waitRelayLog(t, consts.StatusSuccess)
}

func TestErrorMatcherMatchesSampleInPrefixOfLargeBody(t *testing.T) {
	body := strings.Replace(largeCompletionBody(200_000), `"content":"x`, `"content":"quota exceeded x`, 1)
	log := checkRelayResponse(t, 200, "application/json", body, "quota exceeded", "", 0)
	if !strings.Contains(log.Error, "response matched provider error sample") || !strings.Contains(log.Error, "quota exceeded") {
		t.Fatalf("missing sample in error: %.200q", log.Error)
	}
}

func TestErrorMatcherIgnoresSampleBeyondPrefixAndForwardsBodyIntact(t *testing.T) {
	const pad = 70_000
	body := strings.Replace(largeCompletionBody(pad+10_000), strings.Repeat("x", pad), strings.Repeat("x", pad-1)+"quota exceeded", 1)
	checkRelayResponse(t, 200, "application/json", body, "quota exceeded", "", 200)
}

func TestNon200ErrorBodyCappedAtLimit(t *testing.T) {
	log := checkRelayResponse(t, 429, "text/html", strings.Repeat("e", 5<<20), "", "", 429)
	if !strings.HasPrefix(log.Error, "status: 429, body: ") {
		t.Fatalf("unexpected error: %.40q", log.Error)
	}
	if len(log.Error) > 1<<20+512 {
		t.Fatalf("oversized error: %d bytes", len(log.Error))
	}
}

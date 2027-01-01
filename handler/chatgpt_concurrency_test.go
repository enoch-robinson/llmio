package handler

import (
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/atopos31/llmio/internal/chatgpt"
	"github.com/atopos31/llmio/middleware"
	"github.com/gin-gonic/gin"
)

const chatGPTConcurrencyPath = "/api/chatgpt/concurrency"

func TestChatGPTConcurrencyRoute(t *testing.T) {
	_, m := setupChatGPTSetupHandlerDB(t)
	old := chatgpt.Default
	t.Cleanup(func() { chatgpt.Default = old })
	register := func(manager *chatgpt.Manager, admin bool) *gin.Engine {
		chatgpt.Default = manager
		router := gin.New()
		RegisterChatGPT(router, router.Group("/api", middleware.Auth("administrator")), admin)
		return router
	}
	for _, router := range []*gin.Engine{register(nil, true), register(m, false)} {
		w := serveRequest(router, jsonRequest(t, http.MethodPut, chatGPTConcurrencyPath, nil))
		if w.Code != http.StatusNotFound {
			t.Fatalf("concurrency route without manager or admin: HTTP %d", w.Code)
		}
	}
	router := register(m, true)
	for _, key := range []string{"", "device"} {
		req := jsonRequest(t, http.MethodPut, chatGPTConcurrencyPath, nil)
		if key != "" {
			req.Header.Set("Authorization", "Bearer "+key)
		}
		if w := serveRequest(router, req); w.Code != http.StatusUnauthorized {
			t.Fatalf("non-admin concurrency update: HTTP %d", w.Code)
		}
	}

	reject := func(name string, body any, message string) {
		t.Helper()
		req := jsonRequest(t, http.MethodPut, chatGPTConcurrencyPath, body)
		req.Header.Set("Authorization", "Bearer administrator")
		w := serveRequest(router, req)
		if got := checkEnvelope(t, name, w, 200, 400, nil); got != message || strings.Contains(w.Body.String(), "PRIVATE") {
			t.Fatalf("%s: unexpected response: %s", name, w.Body)
		}
		if w.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("%s: missing no-store", name)
		}
	}
	valid := gin.H{
		"authorized_at": "2026-01-15T12:30:00Z", "concurrency": 0, "fast_concurrency": 0,
		"device_concurrency": 0, "queue_size": 1, "queue_seconds": 1024,
	}
	reject("disconnected", valid, "ChatGPT authorization changed")
	const invalid = "Invalid ChatGPT concurrency settings"
	for key := range valid {
		body := maps.Clone(valid)
		delete(body, key)
		reject("missing "+key, body, invalid)
		body[key] = nil
		reject("null "+key, body, invalid)
		body[key] = "PRIVATE"
		reject("invalid "+key, body, invalid)
	}
	for _, tc := range []struct {
		key   string
		value any
	}{
		{"authorized_at", time.Time{}}, {"authorized_at", 123},
		{"concurrency", -1}, {"fast_concurrency", 1025}, {"device_concurrency", 1.5},
		{"queue_size", 0}, {"queue_seconds", 1025}, {"queue_seconds", true}, {"extra", "PRIVATE"},
	} {
		body := maps.Clone(valid)
		body[tc.key] = tc.value
		reject(tc.key, body, invalid)
	}
	raw := string(marshalJSON(t, valid))
	reject("malformed", []byte(`{"authorized_at":"PRIVATE"`), invalid)
	reject("trailing JSON", []byte(raw+` {}`), invalid)
	reject("oversized", []byte(raw+strings.Repeat(" ", 4096)), invalid)
}

func checkChatGPTConcurrency(t *testing.T, request func(string, string, string, any) *httptest.ResponseRecorder, authorizedAt time.Time) {
	t.Helper()
	const admin = "administrator"
	want := map[string]int{
		"concurrency": 1024, "fast_concurrency": 0, "device_concurrency": 3,
		"queue_size": 1, "queue_seconds": 17,
	}
	body := gin.H{"authorized_at": authorizedAt}
	for key, value := range want {
		body[key] = value
	}
	if w := request("PUT", chatGPTConcurrencyPath, "device", body); w.Code != http.StatusUnauthorized {
		t.Fatalf("device concurrency update: HTTP %d", w.Code)
	}
	w := request("PUT", chatGPTConcurrencyPath, admin, body)
	var saved map[string]int
	checkEnvelope(t, "update concurrency", w, 200, 200, &saved)
	if !maps.Equal(saved, want) || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("unexpected concurrency response: %v, Cache-Control=%q", saved, w.Header().Get("Cache-Control"))
	}

	body["concurrency"] = 0
	body["authorized_at"] = authorizedAt.Add(-time.Second)
	w = request("PUT", chatGPTConcurrencyPath, admin, body)
	if msg := checkEnvelope(t, "stale authorization", w, 200, 400, nil); msg != "ChatGPT authorization changed" {
		t.Fatalf("unexpected authorization error: %q", msg)
	}
	body["authorized_at"] = authorizedAt
	delete(body, "fast_concurrency")
	checkEnvelope(t, "partial update", request("PUT", chatGPTConcurrencyPath, admin, body), 200, 400, nil)
	var status struct {
		Settings map[string]int `json:"concurrency_settings"`
	}
	checkEnvelope(t, "saved concurrency", request("GET", "/api/chatgpt", admin, nil), 200, 200, &status)
	if !maps.Equal(status.Settings, want) {
		t.Fatalf("saved settings = %v, want %v", status.Settings, want)
	}
}

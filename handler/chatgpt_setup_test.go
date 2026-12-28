package handler

import (
	"bytes"
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/atopos31/llmio/internal/chatgpt"
	"github.com/atopos31/llmio/models"
	"github.com/atopos31/llmio/service"
	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

func setupChatGPTSetupHandlerDB(t *testing.T) (*gorm.DB, *chatgpt.Manager) {
	t.Helper()
	setupHandlerDB(t, &models.Provider{}, &models.Model{}, &models.ModelWithProvider{}, &models.AuthKey{})
	db := models.DB
	service.InvalidateModelRouteCache()
	service.InvalidateAuthKeyCache()
	t.Cleanup(service.InvalidateModelRouteCache)
	t.Cleanup(service.InvalidateAuthKeyCache)
	t.Setenv("LLMIO_CREDENTIAL_ENCRYPTION_KEY", base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{5}, 32)))
	t.Setenv("LLMIO_CREDENTIAL_ENCRYPTION_KEY_FILE", "")
	t.Setenv("LLMIO_CHATGPT_DISABLED", "")
	m, err := chatgpt.Open(db, true)
	requireNoError(t, err)
	return db, m
}

func rejectChatGPTSetup(t *testing.T, h gin.HandlerFunc, body, message string) *httptest.ResponseRecorder {
	t.Helper()
	req := jsonRequest(t, http.MethodPost, "/api/chatgpt/setup", []byte(body))
	w := callHandler(h, req)
	got := checkEnvelope(t, req.RequestURI, w, 200, 400, nil)
	if got != message {
		t.Fatalf("setup error: want %q, got %q, body=%s", message, got, w.Body)
	}
	return w
}

func TestSetupChatGPTRejectsInvalidInputWithFixedMessages(t *testing.T) {
	_, m := setupChatGPTSetupHandlerDB(t)
	h := SetupChatGPT(m)
	const stamp = "2026-01-15T12:30:00Z"
	for _, tc := range []struct{ name, body, message string }{
		{"identical fast model", `{"upstream":"gpt-5","model":"personal","fast_model":"personal","device":"test"}`, "Invalid model name"},
		{"invalid fast model", `{"upstream":"gpt-5","model":"personal","fast_model":" SECRET","device":"test"}`, "Invalid model name"},
		{"invalid subscription capability", `{"upstream":"gpt-5","model":"personal","device":"test","capabilities":{"image":"SECRET"}}`, "Invalid request body"},
		{"malformed json", `{"upstream":"gpt-5","model":"SECRET-MARKER"`, "Invalid request body"},
		{"invalid upstream", `{"upstream":" gpt-5","model":"personal","device":"SECRET-DEVICE","authorized_at":"` + stamp + `"}`, "Invalid upstream model"},
		{"invalid model", `{"upstream":"gpt-5","model":"SECRET-MODEL\n","device":"laptop","authorized_at":"` + stamp + `"}`, "Invalid model name"},
		{"invalid device", `{"upstream":"gpt-5","model":"personal","device":"SECRET-DEVICE\n","authorized_at":"` + stamp + `"}`, "Invalid device name"},
		{"invalid authorized_at", `{"upstream":"gpt-5","model":"personal","device":"laptop","authorized_at":"SECRET-TIME"}`, "Invalid authorized_at"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := rejectChatGPTSetup(t, h, tc.body, tc.message)
			got := w.Body.String()
			if strings.Contains(got, "SECRET") {
				t.Fatalf("error response echoed request data: %s", got)
			}
			if w.Header().Get("Cache-Control") != "no-store" {
				t.Fatalf("Cache-Control = %q", w.Header().Get("Cache-Control"))
			}
		})
	}
}

func TestSetupChatGPTRequiresCurrentAuthorizationAndDoesNotWrite(t *testing.T) {
	db, m := setupChatGPTSetupHandlerDB(t)
	h := SetupChatGPT(m)
	stamp := time.Now().UTC().Format(time.RFC3339Nano)
	raw := `{"upstream":"gpt-5-codex","model":"personal-code","device":"laptop","authorized_at":"` + stamp + `"}`
	w := rejectChatGPTSetup(t, h, raw, "ChatGPT authorization or model is unavailable")
	got := w.Body.String()
	if strings.Contains(got, "sk-llmio-") {
		t.Fatalf("error response returned a key: %s", got)
	}
	for _, table := range []any{&models.Model{}, &models.ModelWithProvider{}, &models.AuthKey{}} {
		var count int64
		requireNoError(t, db.Model(table).Count(&count).Error)
		checkHandlerValue(t, "unexpected setup rows", count, int64(0))
	}
	rejectChatGPTSetup(t, SetupChatGPT(nil), raw, "ChatGPT is unavailable")
}

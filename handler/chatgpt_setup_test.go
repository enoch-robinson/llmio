package handler

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/atopos31/llmio/internal/chatgpt"
	"github.com/atopos31/llmio/models"
	"github.com/atopos31/llmio/service"
	"github.com/gin-gonic/gin"
	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
)

func setupChatGPTSetupHandlerDB(t *testing.T) (*gorm.DB, *chatgpt.Manager) {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "chatgpt-setup-handler.db")), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(&models.Provider{}, &models.Model{}, &models.ModelWithProvider{}, &models.AuthKey{}); err != nil {
		t.Fatal(err)
	}
	prev := models.DB
	models.DB = db
	service.InvalidateModelRouteCache()
	service.InvalidateAuthKeyCache()
	t.Cleanup(func() {
		service.InvalidateModelRouteCache()
		service.InvalidateAuthKeyCache()
		models.DB = prev
		if sqlDB, err := db.DB(); err == nil {
			_ = sqlDB.Close()
		}
	})
	t.Setenv("LLMIO_CREDENTIAL_ENCRYPTION_KEY", base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{5}, 32)))
	t.Setenv("LLMIO_CREDENTIAL_ENCRYPTION_KEY_FILE", "")
	t.Setenv("LLMIO_CHATGPT_DISABLED", "")
	m, err := chatgpt.Open(db, true)
	if err != nil {
		t.Fatal(err)
	}
	return db, m
}

func postSetupChatGPT(t *testing.T, h gin.HandlerFunc, body string) *httptest.ResponseRecorder {
	t.Helper()
	gin.SetMode(gin.TestMode)
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodPost, "/api/chatgpt/setup", strings.NewReader(body))
	c.Request.Header.Set("Content-Type", "application/json")
	h(c)
	return w
}

func TestSetupChatGPTRejectsInvalidInputWithFixedMessages(t *testing.T) {
	_, m := setupChatGPTSetupHandlerDB(t)
	h := SetupChatGPT(m)
	authorizedAt := time.Now().UTC().Format(time.RFC3339Nano)

	body := func(v any) string {
		raw, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	cases := []struct {
		name    string
		body    string
		message string
	}{
		{
			name:    "identical fast model",
			body:    `{"upstream":"gpt-5","model":"personal","fast_model":"personal","device":"test"}`,
			message: "Invalid model name",
		},
		{
			name:    "invalid fast model",
			body:    `{"upstream":"gpt-5","model":"personal","fast_model":" SECRET","device":"test"}`,
			message: "Invalid model name",
		},
		{
			name:    "invalid subscription capability",
			body:    `{"upstream":"gpt-5","model":"personal","device":"test","capabilities":{"image":"SECRET"}}`,
			message: "Invalid request body",
		},
		{
			name:    "malformed json",
			body:    `{"upstream":"gpt-5","model":"SECRET-MARKER"`,
			message: "Invalid request body",
		},
		{
			name: "invalid upstream",
			body: body(map[string]string{
				"upstream": " gpt-5", "model": "personal", "device": "SECRET-DEVICE", "authorized_at": authorizedAt,
			}),
			message: "Invalid upstream model",
		},
		{
			name: "invalid model",
			body: body(map[string]string{
				"upstream": "gpt-5", "model": "SECRET-MODEL\n", "device": "laptop", "authorized_at": authorizedAt,
			}),
			message: "Invalid model name",
		},
		{
			name: "invalid device",
			body: body(map[string]string{
				"upstream": "gpt-5", "model": "personal", "device": "SECRET-DEVICE\n", "authorized_at": authorizedAt,
			}),
			message: "Invalid device name",
		},
		{
			name: "invalid authorized_at",
			body: body(map[string]string{
				"upstream": "gpt-5", "model": "personal", "device": "laptop", "authorized_at": "SECRET-TIME",
			}),
			message: "Invalid authorized_at",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w := postSetupChatGPT(t, h, tc.body)
			got := w.Body.String()
			if !strings.Contains(got, `"code":400`) || !strings.Contains(got, tc.message) {
				t.Fatalf("unexpected response: %s", got)
			}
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
	raw, err := json.Marshal(map[string]string{
		"upstream":      "gpt-5-codex",
		"model":         "personal-code",
		"device":        "laptop",
		"authorized_at": time.Now().UTC().Format(time.RFC3339Nano),
	})
	if err != nil {
		t.Fatal(err)
	}
	w := postSetupChatGPT(t, h, string(raw))
	got := w.Body.String()
	if !strings.Contains(got, `"code":400`) || !strings.Contains(got, "ChatGPT authorization or model is unavailable") {
		t.Fatalf("unexpected response: %s", got)
	}
	if strings.Contains(got, "sk-llmio-") {
		t.Fatalf("error response returned a key: %s", got)
	}
	var modelCount, routeCount, keyCount int64
	if err := db.Model(&models.Model{}).Count(&modelCount).Error; err != nil || modelCount != 0 {
		t.Fatalf("models = %d err=%v", modelCount, err)
	}
	if err := db.Model(&models.ModelWithProvider{}).Count(&routeCount).Error; err != nil || routeCount != 0 {
		t.Fatalf("routes = %d err=%v", routeCount, err)
	}
	if err := db.Model(&models.AuthKey{}).Count(&keyCount).Error; err != nil || keyCount != 0 {
		t.Fatalf("keys = %d err=%v", keyCount, err)
	}

	w = postSetupChatGPT(t, SetupChatGPT(nil), string(raw))
	if !strings.Contains(w.Body.String(), `"code":400`) || !strings.Contains(w.Body.String(), "ChatGPT is unavailable") {
		t.Fatalf("nil manager response: %s", w.Body.String())
	}
}

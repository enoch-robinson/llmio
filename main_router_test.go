package main

import (
	"net/http/httptest"
	"testing"

	"github.com/atopos31/llmio/internal/testdb"
	"github.com/atopos31/llmio/models"
	"github.com/atopos31/llmio/service"
	"github.com/gin-gonic/gin"
)

func TestRouterAdminTokenIsolation(t *testing.T) {
	t.Setenv("LLMIO_ALLOW_ADMIN_TOKEN_INFERENCE", "false")
	db := testdb.Open(t, ":memory:")
	t.Cleanup(service.InvalidateAuthKeyCache)
	testdb.Use(t, db, &models.AuthKey{})
	service.InvalidateAuthKeyCache()
	router := newRouter("console")
	for _, tc := range []struct {
		method, path, header, value string
		want                        int
	}{
		{"GET", "/api/version", "Authorization", "Bearer console", 200},
		{"GET", "/api/v1/models", "Authorization", "Bearer console", 401},
		{"GET", "/api/v1/model/org/model", "Authorization", "Bearer console", 401},
		{"GET", "/v1/discovery/responses/model/info", "Authorization", "Bearer console", 401},
		{"GET", "/v1/discovery/chat/model/info", "Authorization", "Bearer console", 401},
		{"GET", "/openai/v1/discovery/chat/native/model/info", "Authorization", "Bearer console", 401},
		{"GET", "/anthropic/v1/discovery/model/info", "Authorization", "Bearer console", 401},
		{"GET", "/anthropic/v1/discovery/native/model/info", "x-api-key", "console", 401},
		{"GET", "/openai/v1/models", "Authorization", "Bearer console", 401},
		{"POST", "/v1/messages/count_tokens", "x-api-key", "console", 401},
		{"POST", "/anthropic/v1/messages", "Authorization", "Bearer console", 401},
		{"GET", "/gemini/v1beta/models", "x-goog-api-key", "console", 401},
	} {
		req := httptest.NewRequest(tc.method, tc.path, nil)
		req.Header.Set(tc.header, tc.value)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != tc.want {
			t.Errorf("%s: got %d, want %d", tc.path, rec.Code, tc.want)
		}
	}
}

func TestAdminRateLimitScope(t *testing.T) {
	t.Setenv("LLMIO_ADMIN_AUTH_FAIL_LIMIT", "1")
	t.Setenv("LLMIO_ADMIN_AUTH_FAIL_WINDOW", "1m")
	t.Setenv("LLMIO_TRUSTED_PROXIES", "192.0.2.1")
	router := newRouter("console")
	for _, tc := range []struct {
		path, ip, token string
		want            int
	}{
		{"/api/version", "203.0.113.1", "wrong", 401},
		{"/api/version", "203.0.113.1", "console", 429},
		{"/api/version", "203.0.113.2", "console", 200},
		{"/api/v1/models", "203.0.113.1", "console", 401},
		{"/v1/models", "203.0.113.1", "console", 401},
	} {
		req := httptest.NewRequest("GET", tc.path, nil)
		req.RemoteAddr = "192.0.2.1:8080"
		req.Header.Set("X-Forwarded-For", tc.ip)
		req.Header.Set("X-LLMIO-Admin-Token", tc.token)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != tc.want || (tc.want == 429 && rec.Header().Get("Retry-After") == "") {
			t.Fatalf("%s: got %d, want %d with retry guidance for 429", tc.path, rec.Code, tc.want)
		}
	}
}

func TestRouterRegistersOpenCodeModelsRoute(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, route := range newRouter("admin-token").Routes() {
		if route.Method == "GET" && route.Path == "/api/models/opencode/:id" {
			return
		}
	}
	t.Fatal("GET /api/models/opencode/:id is not registered")
}

package handler

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/atopos31/llmio/consts"
	"github.com/atopos31/llmio/models"
	"github.com/atopos31/llmio/service"
	"github.com/tidwall/gjson"
)

func TestChatRouteEmptyPoolStatus(t *testing.T) {
	var calls atomic.Int32
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusBadGateway)
	}))
	defer up.Close()
	setupErrstageDB(t, up.URL)
	if err := models.DB.AutoMigrate(&models.ChatIO{}); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, strategy string
		weight         int
		enabled        bool
		status         int
	}{
		{"disabled", consts.BalancerLottery, 0, false, 500},
		{"zero lottery", consts.BalancerLottery, 0, true, 503},
		{"negative rotor", consts.BalancerRotor, -1, true, 503},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := models.DB.Model(&models.Model{}).Where("name = ?", "m-test").Update("strategy", tc.strategy).Error; err != nil {
				t.Fatal(err)
			}
			if err := models.DB.Model(&models.ModelWithProvider{}).Where("provider_model = ?", "test-model").Updates(map[string]any{"weight": tc.weight, "status": tc.enabled, "structured_output": false}).Error; err != nil {
				t.Fatal(err)
			}
			service.InvalidateModelRouteCache()
			w := doChatRequest(t)
			if w.Code != tc.status || gjson.Get(w.Body.String(), "code").Int() != int64(tc.status) || w.Header().Get("Retry-After") != "" {
				t.Errorf("HTTP %d: %s", w.Code, w.Body.String())
			}
		})
	}
	const structured = `{"model":"m-test","messages":[{"role":"user","content":"hi"}],"response_format":{"type":"json_object"}}`
	if w := gatewayRequest(ChatCompletionsHandler, structured); w.Code != 500 || !strings.Contains(w.Body.String(), "not provider for model") {
		t.Errorf("unsupported capability: HTTP %d: %s", w.Code, w.Body.String())
	}
	flushAsyncLogs(t)
	var n int64
	if err := models.DB.Model(&models.ChatLog{}).Where("status = ?", consts.StatusError).Count(&n).Error; err != nil || n != 4 {
		t.Fatalf("expected one failure log per request: %d err=%v", n, err)
	}
	if err := models.DB.Model(&models.ModelWithProvider{}).Where("provider_model = ?", "test-model").Update("weight", 1).Error; err != nil {
		t.Fatal(err)
	}
	pool, err := service.ProvidersWithMetaBymodelsName(t.Context(), consts.StyleOpenAI, service.Before{Model: "m-test"})
	if err != nil || len(pool.WeightItems) != 1 {
		t.Fatalf("route did not recover after correcting weight without cache invalidation: %v", err)
	}
	if err := models.DB.Where("name = ?", "m-test").Delete(&models.Model{}).Error; err != nil {
		t.Fatal(err)
	}
	service.InvalidateModelRouteCache()
	if w := doChatRequest(t); w.Code != 500 || !strings.Contains(w.Body.String(), "not found model") {
		t.Errorf("unknown model: HTTP %d: %s", w.Code, w.Body.String())
	}
	if calls.Load() != 0 {
		t.Fatalf("unexpected upstream requests: %d", calls.Load())
	}
}

func TestChatRouteEmptyPoolProtected(t *testing.T) {
	cfg := setupPrivacy(t, "http://127.0.0.1:1")
	if err := models.DB.Model(&models.ModelWithProvider{}).Where("provider_model = ?", "test-model").Update("weight", 0).Error; err != nil {
		t.Fatal(err)
	}
	publish(t, cfg)
	w := gatewayRequest(ChatCompletionsHandler, sampleChat)
	if w.Code != 503 || gjson.Get(w.Body.String(), "error.type").Str != "privacy_unavailable" || w.Header().Get("Cache-Control") != "no-store" || strings.Contains(w.Body.String(), "m-test") {
		t.Fatalf("protected empty pool: HTTP %d: %s", w.Code, w.Body.String())
	}
	flushAsyncLogs(t)
	var n int64
	if err := models.DB.Model(&models.ChatLog{}).Count(&n).Error; err != nil || n != 0 {
		t.Fatalf("unexpected ordinary logs: %d err=%v", n, err)
	}
}

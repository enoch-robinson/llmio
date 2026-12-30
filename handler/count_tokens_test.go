package handler

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/atopos31/llmio/middleware"
	"github.com/atopos31/llmio/models"
	"github.com/gin-gonic/gin"
)

func setupCountTokensDB(t *testing.T) {
	t.Helper()
	setupHandlerDB(t, &models.Config{})
	InvalidateCountTokensConfig()
	t.Cleanup(InvalidateCountTokensConfig)
}

func TestCountTokensConfigCache(t *testing.T) {
	setupCountTokensDB(t)
	ctx := context.Background()

	if _, found, err := loadCountTokensConfig(ctx); found || err != nil {
		t.Fatalf("缺配置行应 found=false err=nil，实得 found=%v err=%v", found, err)
	}
	if err := models.SaveConfigValue(ctx, models.KeyAnthropicCountTokens, `{"base_url":"https://a.example.com","api_key":"sk-a","version":"2023-01-01"}`); err != nil {
		t.Fatalf("SaveConfigValue: %v", err)
	}
	cfg, found, err := loadCountTokensConfig(ctx)
	if !found || err != nil {
		t.Fatalf("写入后应读到配置，实得 found=%v err=%v", found, err)
	}
	if cfg.BaseURL != "https://a.example.com" || cfg.APIKey != "sk-a" || cfg.Version != "2023-01-01" {
		t.Fatalf("读到错误配置: %+v", cfg)
	}

	// 绕过失效钩子直接改库：TTL 内仍命中旧缓存
	if err := models.SaveConfigValue(ctx, models.KeyAnthropicCountTokens, `{"base_url":"https://b.example.com","api_key":"sk-b","version":"2024-01-01"}`); err != nil {
		t.Fatalf("SaveConfigValue: %v", err)
	}
	if cfg, _, _ := loadCountTokensConfig(ctx); cfg.BaseURL != "https://a.example.com" {
		t.Fatalf("TTL 内应命中旧缓存，实得 %+v", cfg)
	}

	InvalidateCountTokensConfig()
	if cfg, _, _ := loadCountTokensConfig(ctx); cfg.BaseURL != "https://b.example.com" || cfg.APIKey != "sk-b" {
		t.Fatalf("失效后应读到新配置，实得 %+v", cfg)
	}
}

func TestCountTokensConfigParseError(t *testing.T) {
	setupCountTokensDB(t)
	ctx := context.Background()

	if err := models.SaveConfigValue(ctx, models.KeyAnthropicCountTokens, `{broken`); err != nil {
		t.Fatalf("SaveConfigValue: %v", err)
	}
	_, found, err := loadCountTokensConfig(ctx)
	if found || err == nil {
		t.Fatalf("坏 JSON 应 found=false 且报错，实得 found=%v err=%v", found, err)
	}
	var perr *parseConfigError
	if !errors.As(err, &perr) {
		t.Fatalf("错误应可解包为 parseConfigError，实得 %T", err)
	}
	// 坏配置不入缓存，修好后立即可读
	if err := models.SaveConfigValue(ctx, models.KeyAnthropicCountTokens, `{"base_url":"https://c.example.com"}`); err != nil {
		t.Fatalf("SaveConfigValue: %v", err)
	}
	cfg, found, err := loadCountTokensConfig(ctx)
	if !found || err != nil || cfg.BaseURL != "https://c.example.com" {
		t.Fatalf("修好后应立即可读，实得 found=%v err=%v cfg=%+v", found, err, cfg)
	}
}

func TestCountTokensHandlerMissingConfig(t *testing.T) {
	setupCountTokensDB(t)

	req := httptest.NewRequest(http.MethodPost, "/v1/messages/count_tokens", nil)
	checkEnvelope(t, req.RequestURI, callHandler(CountTokens, req), 200, 404, nil)
}

func TestCountTokensCredentialBoundary(t *testing.T) {
	up := relayServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Api-Key") != "provider-key" || r.Header.Get("Authorization") != "" ||
			r.Header.Get("X-Goog-Api-Key") != "" || r.Header.Get(middleware.AdminTokenHeader) != "" {
			t.Error("count request crossed the provider credential boundary")
		}
		body, err := io.ReadAll(r.Body)
		if err != nil || string(body) != testBody || r.URL.Path != "/messages/count_tokens" {
			t.Error("unexpected count request")
		}
		w.Header().Set("X-Counter", "ok")
		io.WriteString(w, "{\"input_tokens\":12}")
	})
	setupCountTokensDB(t)
	insertFixture(t, &models.Config{Key: models.KeyAnthropicCountTokens, Value: string(marshalJSON(t, models.AnthropicCountTokens{BaseURL: up.URL, APIKey: "provider-key"}))})
	w := gatewayRequest(func(c *gin.Context) {
		h := c.Request.Header
		h.Set("Authorization", "Bearer client")
		h.Set("X-Api-Key", "client")
		h.Set("X-Goog-Api-Key", "client")
		h.Set(middleware.AdminTokenHeader, "console")
		CountTokens(c)
		if h.Get("X-Api-Key") != "client" || h.Get(middleware.AdminTokenHeader) != "console" {
			t.Error("incoming headers modified")
		}
	}, testBody)
	if w.Code != 200 || w.Header().Get("X-Counter") != "ok" || w.Body.String() != "{\"input_tokens\":12}" {
		t.Fatalf("invalid count response (HTTP %d)", w.Code)
	}
}

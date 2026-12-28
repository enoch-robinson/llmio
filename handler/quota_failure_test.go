package handler

import (
	"os"
	"strings"
	"testing"

	"github.com/atopos31/llmio/quota"
	"github.com/gin-gonic/gin"
)

func TestQuotaEndpoints500WhenConfigUnreadable(t *testing.T) {
	for _, tc := range []struct {
		method, path string
		handler      gin.HandlerFunc
	}{
		{"GET", "/config", GetQuotaConfig},
		{"POST", "/run", RunQuotaSources},
		{"POST", "/sources/a/refresh", quotaID(RefreshQuotaSource, "a")},
	} {
		t.Run(tc.path, func(t *testing.T) {
			withTempQuotaStore(t)
			requireNoError(t, os.WriteFile(quotaStore.Path(), []byte("{不是 JSON"), 0o600))
			msg := checkAPI(t, tc.handler, tc.method, quotaPath+tc.path, nil, 500, nil)
			if !strings.Contains(msg, "不是合法 JSON") {
				t.Fatalf("未报告配置损坏: %s", msg)
			}
		})
	}
}

func TestQuotaWrites500WhenConfigUnwritable(t *testing.T) {
	for _, tc := range []struct {
		method, path string
		handler      gin.HandlerFunc
		body         any
	}{
		{"POST", "/sources", UpsertQuotaSource, quota.Source{ID: "new", Name: "新的", Type: quota.TypeHTTP, URL: "https://new"}},
		{"PUT", "/sources", UpsertQuotaSource, quota.Source{ID: "a", Name: "改名", Type: quota.TypeHTTP, URL: "https://a2"}},
		{"DELETE", "/sources/a", quotaID(DeleteQuotaSource, "a"), nil},
		{"PUT", "/config", UpdateQuotaConfig, map[string]any{"refreshInterval": 300, "warningAt": 70}},
	} {
		t.Run(tc.method+tc.path, func(t *testing.T) {
			withTempQuotaStore(t, quota.Source{ID: "a", Name: "A", Type: quota.TypeHTTP, URL: "https://a"})
			// 占住 .tmp 只让写盘失败，读配置仍然成功，Windows 上也有效。
			requireNoError(t, os.Mkdir(quotaStore.Path()+".tmp", 0o755))
			msg := checkAPI(t, tc.handler, tc.method, quotaPath+tc.path, tc.body, 500, nil)
			if !strings.Contains(msg, "写入配额配置失败") {
				t.Fatalf("未报告写盘失败: %s", msg)
			}
		})
	}
}

func TestUpdateQuotaConfig(t *testing.T) {
	withTempQuotaStore(t)
	checkAPI(t, UpdateQuotaConfig, "PUT", quotaPath+"/config", map[string]any{
		"refreshInterval": 300, "warningAt": 70,
	}, 200, nil)
	cfg, err := quotaStore.Load()
	requireNoError(t, err)
	checkHandlerValue(t, "刷新间隔", cfg.RefreshInterval, 300)
	checkHandlerValue(t, "告警阈值", cfg.WarningAt, 70)
	for _, body := range []string{
		`{"refreshInterval":-1,"warningAt":70}`,
		`{"refreshInterval":60,"warningAt":101}`,
		"nope",
	} {
		t.Run(body, func(t *testing.T) {
			checkAPI(t, UpdateQuotaConfig, "PUT", quotaPath+"/config", []byte(body), 400, nil)
		})
	}
}

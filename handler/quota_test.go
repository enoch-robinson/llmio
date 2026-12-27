package handler

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/atopos31/llmio/common"
	"github.com/atopos31/llmio/quota"
	"github.com/atopos31/llmio/service"
	"github.com/gin-gonic/gin"
)

const quotaPath = "/api/quota"

func withTempQuotaStore(t *testing.T, sources ...quota.Source) {
	t.Helper()
	prev := quotaStore
	quotaStore = service.NewQuotaStore(filepath.Join(t.TempDir(), "quota.config.json"))
	t.Cleanup(func() { quotaStore = prev })
	for _, src := range sources {
		_, err := quotaStore.UpsertSource(src, false)
		requireNoError(t, err)
	}
}

func quotaID(h gin.HandlerFunc, id string) gin.HandlerFunc {
	return func(c *gin.Context) {
		withPathParam(c, "id", id)
		h(c)
	}
}

func TestGetQuotaConfig(t *testing.T) {
	withTempQuotaStore(t)
	var data map[string]any
	checkAPI(t, GetQuotaConfig, "GET", quotaPath+"/config", nil, 200, &data)
	for _, k := range []string{"config", "builtins", "configPath", "writeEnabled", "defaultRefresh", "defaultWarning"} {
		if _, has := data[k]; !has {
			t.Fatalf("缺少字段 %q", k)
		}
	}
	if builtins, ok := data["builtins"].([]any); !ok || len(builtins) == 0 {
		t.Fatal("builtins 应为非空数组")
	}
}

const quotaTestKey = "sk-abcdefghijklmn"

func checkMaskedQuota(t *testing.T, h gin.HandlerFunc, method, path string, body any) {
	t.Helper()
	c, w := jsonCtx(t, method, quotaPath+path, body)
	h(c)
	if strings.Contains(w.Body.String(), quotaTestKey) || !strings.Contains(w.Body.String(), "****") {
		t.Fatal("响应必须打码且不得包含明文密钥")
	}
	var resp common.Response
	decodeEnvelope(t, w, &resp)
	checkHandlerValue(t, "code", resp.Code, 200)
}

func TestGetQuotaConfigMasksSecret(t *testing.T) {
	withTempQuotaStore(t, quota.Source{ID: "s", Type: quota.TypeHTTP, URL: "https://x", APIKey: quotaTestKey})
	checkMaskedQuota(t, GetQuotaConfig, "GET", "/config", nil)
}

func TestUpsertQuotaSourceCreate(t *testing.T) {
	withTempQuotaStore(t)
	checkMaskedQuota(t, UpsertQuotaSource, "POST", "/sources", quota.Source{
		Name: "源一", Type: quota.TypeHTTP, URL: "https://x", APIKey: quotaTestKey,
	})
	cfg, err := quotaStore.Load()
	requireNoError(t, err)
	checkHandlerValue(t, "落盘源数", len(cfg.Sources), 1)
}

func TestQuotaWritesBlockedWhenReadOnly(t *testing.T) {
	t.Setenv("LLMIO_QUOTA_ALLOW_WRITE", "false")
	withTempQuotaStore(t)
	for _, tc := range []struct {
		method, path string
		handler      gin.HandlerFunc
	}{
		{"POST", "/sources", UpsertQuotaSource},
		{"DELETE", "/sources/x", quotaID(DeleteQuotaSource, "x")},
		{"PUT", "/config", UpdateQuotaConfig},
	} {
		t.Run(tc.path, func(t *testing.T) {
			c, w := jsonCtx(t, tc.method, quotaPath+tc.path, gin.H{"upstreamId": 1, "refreshInterval": 60})
			tc.handler(c)
			var resp common.Response
			decodeEnvelope(t, w, &resp)
			checkHandlerValue(t, "HTTP", w.Code, 403)
			checkHandlerValue(t, "业务码", resp.Code, 403)
		})
	}
}

func TestTestQuotaSourceAllowedWhenReadOnly(t *testing.T) {
	t.Setenv("LLMIO_QUOTA_ALLOW_WRITE", "false")
	withTempQuotaStore(t)
	var got service.TestResult
	checkAPI(t, TestQuotaSource, "POST", quotaPath+"/test", quota.Source{
		ID: "t", Type: quota.TypeHTTP, URL: "http://127.0.0.1:1/x",
	}, 200, &got)
	if got.OK || got.Error == "" {
		t.Fatal("只读模式允许试跑，但连不上应报告采集失败")
	}
}

func TestUpsertQuotaSourceValidationIs400(t *testing.T) {
	for _, tc := range []struct {
		name, path, body string
		handler          gin.HandlerFunc
	}{
		{"缺 URL", "/sources", `{"name":"坏的","type":"http"}`, UpsertQuotaSource},
		{"未知适配器", "/sources", `{"type":"builtin","builtin":"nope"}`, UpsertQuotaSource},
		{"保存坏 JSON", "/sources", "{不是 json", UpsertQuotaSource},
		{"试跑坏 JSON", "/test", "nope", TestQuotaSource},
	} {
		t.Run(tc.name, func(t *testing.T) {
			withTempQuotaStore(t)
			checkAPI(t, tc.handler, "POST", quotaPath+tc.path, []byte(tc.body), 400, nil)
		})
	}
}

func TestUpsertQuotaSourceDuplicateIs400(t *testing.T) {
	withTempQuotaStore(t)
	body := quota.Source{ID: "dup", Name: "A", Type: quota.TypeHTTP, URL: "https://a"}
	checkAPI(t, UpsertQuotaSource, "PUT", quotaPath+"/sources", body, 200, nil)
	checkAPI(t, UpsertQuotaSource, "POST", quotaPath+"/sources", body, 400, nil)
}

func TestDeleteQuotaSource(t *testing.T) {
	withTempQuotaStore(t, quota.Source{ID: "s", Type: quota.TypeHTTP, URL: "https://x"})
	checkAPI(t, quotaID(DeleteQuotaSource, "s"), "DELETE", quotaPath+"/sources/s", nil, 200, nil)
	checkAPI(t, quotaID(DeleteQuotaSource, "nope"), "DELETE", quotaPath+"/sources/nope", nil, 404, nil)
}

func quotaBuiltin(t *testing.T, id string) quota.Source {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"is_available":true,"balance_infos":[{"currency":"CNY","total_balance":7}]}`))
	}))
	t.Cleanup(srv.Close)
	return quota.Source{ID: id, Name: id, Type: quota.TypeBuiltin, Builtin: "deepseek", BaseURL: srv.URL, Enabled: true}
}

func TestRunQuotaSourcesParsesForceAndIDs(t *testing.T) {
	a, b := quotaBuiltin(t, "a"), quotaBuiltin(t, "b")
	for _, tc := range []struct {
		query  string
		ids    []string
		cached bool
	}{
		{"", []string{"a", "b"}, false},
		{"?ids=%20a%20%2C%2C%20b%20", []string{"a", "b"}, true},
		{"?ids=b", []string{"b"}, true},
		{"?force=true", []string{"a", "b"}, false},
	} {
		t.Run(tc.query, func(t *testing.T) {
			withTempQuotaStore(t, a, b)
			if tc.query != "" {
				checkAPI(t, RunQuotaSources, "POST", quotaPath+"/run", nil, 200, nil)
			}
			var got service.RunAllResult
			checkAPI(t, RunQuotaSources, "POST", quotaPath+"/run"+tc.query, nil, 200, &got)
			checkHandlerValue(t, "源数", len(got.Sources), len(tc.ids))
			for i, src := range got.Sources {
				checkHandlerValue(t, "id", src.ID, tc.ids[i])
				checkHandlerValue(t, "成功", src.OK, true)
				checkHandlerValue(t, "缓存", src.Cached, tc.cached)
			}
		})
	}
}

func TestRefreshQuotaSource(t *testing.T) {
	withTempQuotaStore(t, quotaBuiltin(t, "a"))
	checkAPI(t, quotaID(RefreshQuotaSource, "  "), "POST", quotaPath+"/sources//refresh", nil, 400, nil)
	var got service.RunAllResult
	checkAPI(t, quotaID(RefreshQuotaSource, "a"), "POST", quotaPath+"/sources/a/refresh", nil, 200, &got)
	checkHandlerValue(t, "成功源数", got.Summary.OKSources, 1)
}

func TestTestQuotaSource(t *testing.T) {
	withTempQuotaStore(t)
	var got service.TestResult
	src := quotaBuiltin(t, "")
	checkAPI(t, TestQuotaSource, "POST", quotaPath+"/test", gin.H{
		"type": "builtin", "builtin": "deepseek", "baseUrl": src.BaseURL,
	}, 200, &got)
	checkHandlerValue(t, "试跑", got.OK, true)
	cfg, err := quotaStore.Load()
	requireNoError(t, err)
	checkHandlerValue(t, "试跑落盘源数", len(cfg.Sources), 0)
}

func TestSplitIDs(t *testing.T) {
	for _, tc := range []struct {
		in   string
		want []string
	}{
		{"", nil},
		{"   ", nil},
		{"a", []string{"a"}},
		{"a,b", []string{"a", "b"}},
		{" a ,, b ", []string{"a", "b"}},
		{",a,", []string{"a"}},
	} {
		checkHandlerValue(t, tc.in, splitCSV(tc.in), tc.want)
	}
}

func TestIsQuotaInputError(t *testing.T) {
	checkHandlerValue(t, "nil", isQuotaInputError(nil), false)
	for _, msg := range []string{
		"HTTP 类型需要填写 url",
		"未知内置适配器：nope",
		"未知数据源类型：???",
		"「国家超算」需要账号会话，请在 env 里配置 SCNET_USER",
		"数据源 id 已存在：x",
		"数据源 id 重复：x",
	} {
		checkHandlerValue(t, msg, isQuotaInputError(errors.New(msg)), true)
	}
	checkHandlerValue(t, "写盘失败", isQuotaInputError(errors.New("写入配额配置失败: permission denied")), false)
}

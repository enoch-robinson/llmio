package service

import (
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/atopos31/llmio/quota"
)

func checkQuotaError(t *testing.T, err error, want string) {
	t.Helper()
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("错误应包含 %q，实得 %v", want, err)
	}
}

func TestStoreLoadErrorsPropagate(t *testing.T) {
	s := newTestStore(t)
	requireNoError(t, os.WriteFile(s.Path(), []byte("{不是 JSON"), 0o600))
	const broken = "不是合法 JSON"
	_, err := s.SafeConfig()
	checkQuotaError(t, err, broken)
	_, err = s.RunAll(t.Context(), false, nil)
	checkQuotaError(t, err, broken)
	_, err = s.RefreshSource(t.Context(), "x")
	checkQuotaError(t, err, broken)
	_, err = s.UpsertSource(quota.Source{Type: quota.TypeHTTP, URL: "https://x"}, false)
	checkQuotaError(t, err, broken)
	_, err = s.RemoveSource("x")
	checkQuotaError(t, err, broken)

	invalid := s.TestSource(t.Context(), quota.Source{Type: quota.TypeHTTP})
	if invalid.OK || !strings.Contains(invalid.Error, "url") {
		t.Fatalf("应先报校验错误: %#v", invalid)
	}
	valid := s.TestSource(t.Context(), deepseekSource(t, "x", nil))
	if valid.OK || !strings.Contains(valid.Error, broken) {
		t.Fatalf("配置损坏应报错: %#v", valid)
	}
}

func TestToHTTPConfigWithAuth(t *testing.T) {
	src := quota.Source{
		ID: "h", Name: "H", URL: "https://x", Method: "POST",
		Query:     map[string]any{"page": "1"},
		Headers:   map[string]any{"X-A": "1"},
		Body:      map[string]any{"k": 1},
		Auth:      &quota.HTTPAuth{Type: "bearer", Header: "Authorization"},
		ItemsPath: "d.items", Map: map[string]any{"used": "u"},
		Constants: map[string]any{"unit": "CNY"},
		Timeout:   7,
	}
	got := toHTTPConfig(src)
	quotaEqual(t, "URL", got.URL, "https://x")
	quotaEqual(t, "method", got.Method, "POST")
	quotaEqual(t, "timeout", got.TimeoutMs, 7000)
	quotaEqual(t, "query", got.Query.(map[string]any)["page"], "1")
	quotaEqual(t, "auth", got.Auth.Type, "bearer")
	quotaEqual(t, "header", got.Auth.Header, "Authorization")
	quotaEqual(t, "items path", got.ItemsPath, "d.items")
	quotaEqual(t, "unit", got.Constants["unit"], "CNY")
}

func TestToBuiltinConfig(t *testing.T) {
	src := quota.Source{
		ID: "b", Name: "B", Builtin: "custom", BaseURL: "https://x", APIKey: "k",
		Path: "/p", Method: "GET", Query: map[string]any{"a": "1"},
		Headers: map[string]any{"X": "1"}, ItemsPath: "rows", Map: map[string]any{"used": "u"},
		Timeout: 5, Env: map[string]string{"K": "V"},
	}
	got := toBuiltinConfig(src)
	quotaEqual(t, "builtin", got.BuiltinID, "custom")
	quotaEqual(t, "path", got.Path, "/p")
	quotaEqual(t, "timeout", got.TimeoutMs, 5000)
	quotaEqual(t, "env", got.Env["K"], "V")
	quotaEqual(t, "id", got.ID, "b")
	quotaEqual(t, "name", got.Name, "B")
	quotaEqual(t, "query", got.Query.(map[string]any)["a"], "1")
}

func TestSourceTimeout(t *testing.T) {
	fallback := 9 * time.Second
	quotaEqual(t, "默认超时", quota.SourceTimeout(quota.Source{}, fallback), fallback)
	quotaEqual(t, "指定超时", quota.SourceTimeout(quota.Source{Timeout: 3}, fallback), 3*time.Second)
}

func TestBuiltinHelpers(t *testing.T) {
	keys, needs := builtinLoginEnvKeys("scnet")
	if !needs || len(keys) == 0 {
		t.Fatalf("scnet 应需要登录并给出 env 键: %v %v", keys, needs)
	}
	for _, id := range []string{"deepseek", "nope"} {
		_, needs := builtinLoginEnvKeys(id)
		quotaEqual(t, id, needs, false)
	}
}

func TestNewQuotaStoreDefaultPath(t *testing.T) {
	t.Setenv("LLMIO_QUOTA_CONFIG", "/tmp/x.json")
	quotaEqual(t, "空 path", NewQuotaStore("").Path(), "/tmp/x.json")
	quotaEqual(t, "空白 path", NewQuotaStore("  ").Path(), "/tmp/x.json")
	quotaEqual(t, "显式 path", NewQuotaStore("/custom/p.json").Path(), "/custom/p.json")
}

func TestStoreSaveInvalidConfig(t *testing.T) {
	s := newTestStore(t)
	err := s.Save(&quota.Config{Sources: []quota.Source{{ID: "x", Type: "???"}}})
	checkQuotaError(t, err, "未知数据源类型")
}

func TestStoreUpsertNewWithExistingIDRejected(t *testing.T) {
	s := newTestStore(t, quota.Source{ID: "dup", Type: quota.TypeHTTP, URL: "https://a"})
	_, err := s.UpsertSource(quota.Source{ID: "dup", Type: quota.TypeHTTP, URL: "https://b"}, true)
	checkQuotaError(t, err, "已存在")
}

func TestStoreUpsertWithoutIDAppends(t *testing.T) {
	s := newTestStore(t, quota.Source{Type: quota.TypeHTTP, URL: "https://a"})
	cfg := loadQuota(t, s)
	if len(cfg.Sources) != 1 || !strings.HasPrefix(cfg.Sources[0].ID, "src-") {
		t.Fatalf("应生成 id 并追加: %#v", cfg.Sources)
	}
}

func TestStoreRunAllEmptyConfig(t *testing.T) {
	res := runQuota(t, newTestStore(t), false)
	quotaEqual(t, "空结果", len(res.Sources), 0)
	quotaEqual(t, "空摘要", res.Summary.TotalSources, 0)
	quotaEqual(t, "默认间隔", res.RefreshInterval, quota.DefaultRefreshInterval)
}

func TestFetchRowsUnknownType(t *testing.T) {
	_, _, err := newTestStore(t).fetchRows(t.Context(), quota.Source{Type: "???"})
	checkQuotaError(t, err, "未知数据源类型")
}

func TestFetchRowsHTTPWithAuth(t *testing.T) {
	url := quotaStub(t, `{"items":[{"used":1,"total":4}]}`, func(r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer sk-abcdefghij" {
			t.Error("鉴权头不符")
		}
		if r.URL.Path != "/usage" {
			t.Errorf("路径不符: %q", r.URL.Path)
		}
	})
	raw, _, err := newTestStore(t).fetchRows(t.Context(), quota.Source{
		ID: "h", Type: quota.TypeHTTP, URL: url + "/usage", APIKey: "sk-abcdefghij",
		Auth: &quota.HTTPAuth{Type: "bearer"}, ItemsPath: "items",
	})
	requireNoError(t, err)
	if raw == nil {
		t.Fatal("应带回原始行")
	}
}

func TestFetchRowsScriptNoOutput(t *testing.T) {
	_, _, err := newTestStore(t).fetchRows(t.Context(), quota.Source{
		ID: "scr", Type: quota.TypeScript, ScriptSource: `var x = 1;`,
	})
	if err == nil {
		t.Fatal("脚本无产出应报错")
	}
}

func TestFetchRowsScriptWarningSurfaces(t *testing.T) {
	raw, warning, err := newTestStore(t).fetchRows(t.Context(), quota.Source{
		ID: "scr", Type: quota.TypeScript,
		ScriptSource: `console.log(JSON.stringify({used: 2, total: 8}))`,
	})
	requireNoError(t, err)
	if raw == nil {
		t.Fatal("应带回值")
	}
	if !strings.Contains(warning, "取值来自") {
		t.Fatalf("应提示取值来源，实得 %q", warning)
	}
}

func TestRunSourcePerSourceWarningAt(t *testing.T) {
	s := newTestStore(t)
	balance := deepseekSource(t, "d", nil)
	balance.WarningAt = 1
	usage := quota.Source{
		ID: "h", Type: quota.TypeHTTP, Enabled: true, WarningAt: 20,
		URL: quotaStub(t, `{"used":1,"total":4}`, nil),
	}
	requireNoError(t, s.Save(&quota.Config{WarningAt: 80, Sources: []quota.Source{balance, usage}}))
	res := runQuota(t, s, false)
	quotaEqual(t, "仅余额也应成功", res.Summary.OKSources, 2)
	quotaEqual(t, "源级阈值", res.Summary.Worst.Status, quota.StatusWarning)
	quotaEqual(t, "试跑源级阈值", s.TestSource(t.Context(), usage).Status, quota.StatusWarning)
	usage.WarningAt = 0
	quotaEqual(t, "试跑全局阈值", s.TestSource(t.Context(), usage).Status, quota.StatusOK)
}

func TestStoreRemoveSourceKeepsOthers(t *testing.T) {
	s := newTestStore(t,
		quota.Source{ID: "a", Name: "A", Type: quota.TypeHTTP, URL: "https://a"},
		quota.Source{ID: "b", Name: "B", Type: quota.TypeHTTP, URL: "https://b"},
	)
	ok, err := s.RemoveSource("a")
	requireNoError(t, err)
	quotaEqual(t, "删除成功", ok, true)
	cfg := loadQuota(t, s)
	quotaEqual(t, "剩余源数", len(cfg.Sources), 1)
	quotaEqual(t, "保留其他源", cfg.Sources[0].ID, "b")
}

func TestRunSourceNormalizeFailure(t *testing.T) {
	src := quota.Source{
		ID: "u", Name: "认不出", Type: quota.TypeHTTP, Enabled: true,
		URL:       quotaStub(t, `{"items":[{"foo":"bar"}]}`, nil),
		ItemsPath: "items", Map: map[string]any{"label": "foo"},
	}
	s := newTestStore(t, src)
	run := runQuota(t, s, false).Sources[0]
	trial := s.TestSource(t.Context(), src)
	for _, tc := range []struct {
		name    string
		ok      bool
		status  quota.Status
		message string
	}{
		{"采集", run.OK, run.Status, run.Error},
		{"试跑", trial.OK, trial.Status, trial.Error},
	} {
		quotaEqual(t, tc.name, tc.ok, false)
		quotaEqual(t, tc.name, tc.status, quota.StatusUnknown)
		if !strings.Contains(tc.message, "没有任何可识别的余量数值") {
			t.Fatalf("%s 未说明认不出余量: %q", tc.name, tc.message)
		}
	}
	if trial.RawValue == nil {
		t.Fatal("归一失败时仍应带回原始值供排查")
	}
	quotaEqual(t, "失败不写缓存", len(s.cache), 0)
}

func TestTestSourceLoginTypeFillsEnvKeys(t *testing.T) {
	res := newTestStore(t).TestSource(t.Context(), quota.Source{
		ID: "sc", Type: quota.TypeBuiltin, Builtin: "scnet", BaseURL: "http://127.0.0.1:1",
	})
	if res.OK || res.Error == "" || strings.Contains(res.Error, "未知数据源类型") {
		t.Fatalf("应报缺账号口令而非未知类型: %q", res.Error)
	}
}

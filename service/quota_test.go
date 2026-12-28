package service

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/atopos31/llmio/quota"
)

func quotaEqual[T comparable](t *testing.T, field string, got, want T) {
	t.Helper()
	if got != want {
		t.Fatalf("%s = %v，期望 %v", field, got, want)
	}
}

func TestSortSourceResults(t *testing.T) {
	rs := []SourceResult{
		{Name: "zeta", OK: false},
		{Name: "beta", OK: true},
		{Name: "alpha", OK: true},
		{Name: "yankee", OK: false},
	}
	SortSourceResults(rs)
	for i, want := range []string{"alpha", "beta", "yankee", "zeta"} {
		quotaEqual(t, "名称排序", rs[i].Name, want)
	}
}

func TestBuildSummary(t *testing.T) {
	quotaEqual(t, "空结果", BuildSummary(nil), QuotaSummary{})
	empty := BuildSummary([]SourceResult{{ID: "a", Name: "A", OK: true}})
	quotaEqual(t, "成功但无条目", empty, QuotaSummary{TotalSources: 1, OKSources: 1})

	t.Run("失败源不计入条目与最差", func(t *testing.T) {
		sum := BuildSummary([]SourceResult{
			{ID: "bad", Name: "挂了的", OK: false, Status: quota.StatusExhausted,
				Items: []quota.Item{{ID: "x", Status: quota.StatusExhausted, Percent: new(99.0)}}},
			{ID: "good", Name: "好的", OK: true, Status: quota.StatusOK,
				Items: []quota.Item{{ID: "y", Label: "余额", Status: quota.StatusOK, Percent: new(10.0)}}},
		})
		if sum.Worst == nil || sum.Worst.ID != "y" {
			t.Fatalf("最差应取自成功源: %#v", sum.Worst)
		}
		quotaEqual(t, "条目数", sum.TotalItems, 1)
		quotaEqual(t, "成功源", sum.OKSources, 1)
		quotaEqual(t, "失败源", sum.FailSources, 1)
		quotaEqual(t, "源总数", sum.TotalSources, 2)
	})
	t.Run("取状态最差的跨源条目", func(t *testing.T) {
		sum := BuildSummary([]SourceResult{
			{ID: "a", Name: "A", OK: true, Items: []quota.Item{
				{ID: "a1", Status: quota.StatusOK, Percent: new(5.0)},
				{ID: "a2", Status: quota.StatusWarning, Percent: new(85.0)},
			}},
			{ID: "b", Name: "B", OK: true, Items: []quota.Item{
				{ID: "b1", Status: quota.StatusExhausted, Percent: new(100.0)},
			}},
		})
		if sum.Worst == nil || sum.Worst.ID != "b1" {
			t.Fatalf("应取 exhausted 那条: %#v", sum.Worst)
		}
		quotaEqual(t, "来源 ID", sum.Worst.SourceID, "b")
		quotaEqual(t, "来源名称", sum.Worst.SourceName, "B")
	})
	for _, tc := range []struct {
		name          string
		first, second quota.Item
		want          string
	}{
		{"状态相同比百分比",
			quota.Item{ID: "lo", Status: quota.StatusWarning, Percent: new(81.0)},
			quota.Item{ID: "hi", Status: quota.StatusWarning, Percent: new(95.0)}, "hi"},
		{"缺百分比时取先遇到的",
			quota.Item{ID: "first", Status: quota.StatusUnknown},
			quota.Item{ID: "second", Status: quota.StatusUnknown}, "first"},
		{"先遇到更差条目",
			quota.Item{ID: "bad", Status: quota.StatusExhausted, Percent: new(100.0)},
			quota.Item{ID: "good", Status: quota.StatusOK, Percent: new(1.0)}, "bad"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sum := BuildSummary([]SourceResult{{OK: true, Items: []quota.Item{tc.first, tc.second}}})
			if sum.Worst == nil || sum.Worst.ID != tc.want {
				t.Fatalf("期望 %s，得到 %#v", tc.want, sum.Worst)
			}
			if tc.first.Percent == nil && sum.Worst.Percent != nil {
				t.Fatal("缺百分比时应为 nil")
			}
		})
	}
}

func newTestStore(t *testing.T, sources ...quota.Source) *QuotaStore {
	t.Helper()
	s := NewQuotaStore(filepath.Join(t.TempDir(), "quota.config.json"))
	for _, src := range sources {
		_, err := s.UpsertSource(src, false)
		requireNoError(t, err)
	}
	return s
}

func loadQuota(t *testing.T, s *QuotaStore) *quota.Config {
	t.Helper()
	cfg, err := s.Load()
	requireNoError(t, err)
	return cfg
}

func runQuota(t *testing.T, s *QuotaStore, force bool, ids ...string) *RunAllResult {
	t.Helper()
	res, err := s.RunAll(t.Context(), force, ids)
	requireNoError(t, err)
	return res
}

func TestStoreUpsertAndRemove(t *testing.T) {
	s := newTestStore(t)
	const key = "sk-abcdefghijklmn"
	src := quota.Source{ID: "s1", Name: "源一", Type: quota.TypeHTTP, URL: "https://x", APIKey: key}
	got, err := s.UpsertSource(src, true)
	requireNoError(t, err)
	if !quota.IsMasked(got.APIKey) {
		t.Fatal("返回值应掩码")
	}
	if loadQuota(t, s).Sources[0].APIKey != key {
		t.Fatal("落盘应为明文")
	}
	_, err = s.UpsertSource(quota.Source{ID: "s1", Type: quota.TypeHTTP, URL: "https://y"}, true)
	checkQuotaError(t, err, "已存在")

	src.Name = "改名了"
	src.APIKey = quota.MaskSecret(key)
	_, err = s.UpsertSource(src, false)
	requireNoError(t, err)
	saved := loadQuota(t, s).Sources[0]
	if saved.APIKey != key {
		t.Fatal("掩码应还原为已保存的密钥")
	}
	quotaEqual(t, "更新名称", saved.Name, src.Name)

	_, err = s.UpsertSource(quota.Source{ID: "bad", Type: quota.TypeHTTP}, false)
	checkQuotaError(t, err, "url")
	for _, item := range loadQuota(t, s).Sources {
		if item.ID == "bad" {
			t.Fatal("校验失败的数据源不应被保存")
		}
	}
	ok, err := s.RemoveSource("s1")
	requireNoError(t, err)
	quotaEqual(t, "删除成功", ok, true)
	quotaEqual(t, "剩余源数", len(loadQuota(t, s).Sources), 0)
	ok, err = s.RemoveSource("nope")
	requireNoError(t, err)
	quotaEqual(t, "删除不存在的源", ok, false)
}

func TestStoreSaveValidates(t *testing.T) {
	err := newTestStore(t).Save(&quota.Config{Sources: []quota.Source{{ID: "x", Type: quota.TypeHTTP}}})
	checkQuotaError(t, err, "url")
}

func TestStoreConcurrentEdits(t *testing.T) {
	s := newTestStore(t)
	start := make(chan struct{})
	done := make(chan error, 2)
	go func() {
		<-start
		_, err := s.UpdateConfig(300, 72)
		done <- err
	}()
	go func() {
		<-start
		_, err := s.UpsertSource(quota.Source{ID: "added", Type: quota.TypeHTTP, URL: "https://example.org"}, true)
		done <- err
	}()
	close(start)
	first, second := <-done, <-done
	requireNoError(t, first)
	requireNoError(t, second)
	cfg := loadQuota(t, s)
	quotaEqual(t, "刷新间隔", cfg.RefreshInterval, 300)
	quotaEqual(t, "告警阈值", cfg.WarningAt, 72)
	quotaEqual(t, "新增数据源", len(cfg.Sources), 1)
}

func TestStoreInvalidate(t *testing.T) {
	s := newTestStore(t)
	s.cache["a"] = cachedResult{data: SourceResult{ID: "a"}}
	s.cache["b"] = cachedResult{data: SourceResult{ID: "b"}}
	s.Invalidate("a")
	_, a := s.cache["a"]
	_, b := s.cache["b"]
	quotaEqual(t, "清除 a", a, false)
	quotaEqual(t, "保留 b", b, true)
	s.Invalidate("")
	quotaEqual(t, "清空全部", len(s.cache), 0)
}

func TestCacheTTLFloor(t *testing.T) {
	s := newTestStore(t)
	quotaEqual(t, "下限", s.cacheTTL(&quota.Config{RefreshInterval: 1}), MinCacheTTL)
	quotaEqual(t, "配置值", s.cacheTTL(&quota.Config{RefreshInterval: 300}), 300*time.Second)
}

func TestStoreCacheOnlyStoresCurrentSuccess(t *testing.T) {
	s := newTestStore(t)
	s.sequence = 1
	s.Invalidate("a")
	s.store(1, SourceResult{ID: "a", OK: true})
	s.store(2, SourceResult{ID: "bad"})
	quotaEqual(t, "失效或失败的结果不入缓存", len(s.cache), 0)
	s.store(3, SourceResult{ID: "a", Name: "new", OK: true})
	s.store(2, SourceResult{ID: "a", Name: "old", OK: true})
	quotaEqual(t, "保留较新成功结果", s.cache["a"].data.Name, "new")
}

func TestStoreCachedRespectsForceAndTTL(t *testing.T) {
	s := newTestStore(t)
	now := time.Now()
	s.cache["a"] = cachedResult{ts: now, data: SourceResult{ID: "a", OK: true, Name: "A"}}
	_, ok := s.cached("a", time.Minute, now, true)
	quotaEqual(t, "强制忽略缓存", ok, false)
	got, ok := s.cached("a", time.Minute, now, false)
	quotaEqual(t, "有效命中", ok, true)
	quotaEqual(t, "命中标记", got.Cached, true)
	for _, age := range []time.Duration{time.Second, 2 * time.Second} {
		_, ok = s.cached("a", time.Second, now.Add(age), false)
		quotaEqual(t, "过期 "+age.String(), ok, false)
	}
}

func quotaStub(t *testing.T, body string, inspect func(*http.Request)) string {
	t.Helper()
	var called atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called.Store(true)
		if inspect != nil {
			inspect(r)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(func() {
		srv.Close()
		if inspect != nil && !called.Load() {
			t.Error("未收到待检查的上游请求")
		}
	})
	return srv.URL
}

func deepseekSource(t *testing.T, id string, hits *atomic.Int32) quota.Source {
	t.Helper()
	var count func(*http.Request)
	if hits != nil {
		count = func(*http.Request) { hits.Add(1) }
	}
	url := quotaStub(t, `{"is_available":true,"balance_infos":[{"currency":"CNY","total_balance":12.5}]}`, count)
	return quota.Source{ID: id, Name: "DeepSeek", Type: quota.TypeBuiltin, Builtin: "deepseek", BaseURL: url, Enabled: true}
}

func TestStoreRunAllEndToEnd(t *testing.T) {
	s := newTestStore(t, deepseekSource(t, "d", nil))
	quotaEqual(t, "落盘启用", loadQuota(t, s).Sources[0].Enabled, true)
	res := runQuota(t, s, false)
	quotaEqual(t, "源数", len(res.Sources), 1)
	src := res.Sources[0]
	if !src.OK {
		t.Fatalf("应成功: %s", src.Error)
	}
	if len(src.Items) != 1 || src.Items[0].Remaining == nil || *src.Items[0].Remaining != 12.5 {
		t.Fatalf("条目不符: %#v", src.Items)
	}
	quotaEqual(t, "成功源", res.Summary.OKSources, 1)
	quotaEqual(t, "条目数", res.Summary.TotalItems, 1)
	if res.Summary.Worst == nil || res.Summary.Worst.SourceName != "DeepSeek" {
		t.Fatalf("worst 应带来源名: %#v", res.Summary.Worst)
	}
	quotaEqual(t, "刷新间隔", res.RefreshInterval, quota.DefaultRefreshInterval)
	quotaEqual(t, "告警阈值", res.WarningAt, quota.DefaultWarningAt)
}

func TestStoreRunAllSkipsDisabled(t *testing.T) {
	s := newTestStore(t)
	on := deepseekSource(t, "on", nil)
	off := on
	off.ID, off.Enabled = "off", false
	requireNoError(t, s.Save(&quota.Config{Sources: []quota.Source{on, off}}))
	res := runQuota(t, s, false)
	quotaEqual(t, "启用源数", len(res.Sources), 1)
	quotaEqual(t, "启用 ID", res.Sources[0].ID, "on")
}

func TestStoreRunAllWithIDsFilter(t *testing.T) {
	s := newTestStore(t)
	a := deepseekSource(t, "a", nil)
	b := a
	b.ID = "b"
	requireNoError(t, s.Save(&quota.Config{Sources: []quota.Source{a, b}}))
	res := runQuota(t, s, false, "b")
	quotaEqual(t, "过滤后源数", len(res.Sources), 1)
	quotaEqual(t, "指定 ID", res.Sources[0].ID, "b")
}

func TestStoreRunAllUsesCacheThenForce(t *testing.T) {
	var hits atomic.Int32
	s := newTestStore(t, deepseekSource(t, "d", &hits))
	for _, tc := range []struct {
		name          string
		force, cached bool
		hits          int32
	}{
		{"首次实取", false, false, 1},
		{"命中缓存", false, true, 1},
		{"强制实取", true, false, 2},
	} {
		res := runQuota(t, s, tc.force)
		quotaEqual(t, tc.name, hits.Load(), tc.hits)
		quotaEqual(t, tc.name, res.Sources[0].Cached, tc.cached)
	}
}

func TestStoreLateResultAfterEdit(t *testing.T) {
	started, resume := make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(resume) })
	url := quotaStub(t, `{"balance_infos":[{"currency":"CNY","total_balance":14}]}`, func(*http.Request) {
		close(started)
		<-resume
	})
	defer release()
	s := newTestStore(t, quota.Source{ID: "d", Name: "before", Type: quota.TypeBuiltin, Builtin: "deepseek", BaseURL: url, Enabled: true})
	done := make(chan *RunAllResult, 1)
	go func() {
		res, err := s.RunAll(t.Context(), false, nil)
		if err != nil {
			t.Error(err)
		}
		done <- res
	}()
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("旧请求未到达上游")
	}
	next := deepseekSource(t, "d", nil)
	_, err := s.UpsertSource(next, false)
	requireNoError(t, err)
	quotaEqual(t, "强刷", runQuota(t, s, true).Sources[0].Name, next.Name)
	release()
	if old := <-done; old == nil || len(old.Sources) != 1 || !old.Sources[0].OK {
		t.Fatal("旧请求须成功返回才能验证缓存写入顺序")
	}
	got := runQuota(t, s, false).Sources[0]
	quotaEqual(t, "缓存命中", got.Cached, true)
	quotaEqual(t, "缓存来源", got.Name, next.Name)
}

func TestStoreRunAllRecordsFailure(t *testing.T) {
	s := newTestStore(t, quota.Source{
		ID: "bad", Name: "坏源", Type: quota.TypeHTTP, URL: "http://127.0.0.1:1/x", Enabled: true,
	})
	res := runQuota(t, s, false)
	src := res.Sources[0]
	if src.OK || src.Status != quota.StatusUnknown || src.Error == "" {
		t.Fatalf("应记录失败: %#v", src)
	}
	if res.Summary.FailSources != 1 || res.Summary.Worst != nil {
		t.Fatalf("摘要应反映失败且无 worst: %#v", res.Summary)
	}
}

func TestStoreRefreshSourceFailure(t *testing.T) {
	for _, tc := range []struct {
		name     string
		age      time.Duration
		wantHits int32
		cached   bool
	}{
		{"有效旧值", time.Second, 1, true},
		{"过期重试", time.Hour, 2, false},
		{"冷启动重试", 0, 2, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var hits atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				hits.Add(1)
				w.WriteHeader(http.StatusBadGateway)
			}))
			defer srv.Close()
			target := quota.Source{ID: "target", Type: quota.TypeHTTP, Enabled: true, URL: srv.URL}
			peer := target
			peer.ID = "peer"
			s := newTestStore(t, target, peer)
			s.store(1, SourceResult{ID: peer.ID, Name: peer.ID, OK: true})
			if tc.age != 0 {
				s.cache[target.ID] = cachedResult{
					ts:   time.Now().Add(-tc.age),
					data: SourceResult{ID: target.ID, Name: target.ID, OK: true, UpdatedAt: 123},
				}
			}
			res, err := s.RefreshSource(t.Context(), target.ID)
			requireNoError(t, err)
			quotaEqual(t, "实取次数", hits.Load(), tc.wantHits)
			quotaEqual(t, "源数", len(res.Sources), 2)
			other, got := res.Sources[0], res.Sources[1]
			if other.ID != peer.ID || !other.Cached || !other.OK {
				t.Fatalf("其他源应复用缓存: %+v", other)
			}
			quotaEqual(t, "目标", got.ID, target.ID)
			quotaEqual(t, "回退缓存", got.Cached, tc.cached)
			quotaEqual(t, "回退成功", got.OK, tc.cached)
			if tc.cached {
				quotaEqual(t, "保留旧值时间", got.UpdatedAt, 123)
				quotaEqual(t, "回退摘要", res.Summary.FailSources, 0)
			} else if got.Error == "" || res.Summary.FailSources != 1 {
				t.Fatalf("重试失败应可见: %+v", res)
			}
		})
	}
}

func TestStoreRefreshSource(t *testing.T) {
	var hits atomic.Int32
	s := newTestStore(t, deepseekSource(t, "d", &hits))
	runQuota(t, s, false)
	before := hits.Load()
	res, err := s.RefreshSource(t.Context(), "d")
	requireNoError(t, err)
	quotaEqual(t, "只实取一次", hits.Load(), before+1)
	quotaEqual(t, "刷新成功", res.Sources[0].OK, true)
	quotaEqual(t, "汇总命中新值", res.Sources[0].Cached, true)
}

func TestStoreTestSource(t *testing.T) {
	s := newTestStore(t)
	src := deepseekSource(t, "t", nil)
	src.Enabled = false
	res := s.TestSource(t.Context(), src)
	if !res.OK || res.DurationMs < 0 {
		t.Fatalf("试跑应成功且耗时非负: %+v", res)
	}
	quotaEqual(t, "试跑条目", len(res.Items), 1)
	quotaEqual(t, "试跑缓存", len(s.cache), 0)
	quotaEqual(t, "试跑落盘", len(loadQuota(t, s).Sources), 0)
}

func TestStoreTestSourceFailure(t *testing.T) {
	for _, tc := range []struct {
		name string
		src  quota.Source
		want string
	}{
		{"缺 URL", quota.Source{ID: "x", Type: quota.TypeHTTP}, "url"},
		{"连不上", quota.Source{ID: "x", Type: quota.TypeHTTP, URL: "http://127.0.0.1:1/x"}, ""},
		{"脚本无产出", quota.Source{ID: "scr", Type: quota.TypeScript, ScriptSource: `console.log("没有 JSON")`}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res := newTestStore(t).TestSource(t.Context(), tc.src)
			if res.OK || res.Error == "" || !strings.Contains(res.Error, tc.want) {
				t.Fatalf("试跑应报错: %#v", res)
			}
			quotaEqual(t, "失败状态", res.Status, quota.StatusUnknown)
			if res.RawValue != nil || res.Warning != "" {
				t.Fatal("采集前或采集失败不应回显原始值或来源")
			}
		})
	}
}

func TestStoreTestSourceBackfillsMaskedSecret(t *testing.T) {
	const key = "sk-realkey12345"
	url := quotaStub(t, `{"used":1,"total":4}`, func(r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+key {
			t.Error("未带上已保存的真实密钥")
		}
	})
	src := quota.Source{ID: "h", Type: quota.TypeHTTP, URL: url, APIKey: key}
	s := newTestStore(t, src)
	src.APIKey = quota.MaskSecret(key)
	if res := s.TestSource(t.Context(), src); !res.OK {
		t.Fatalf("试跑应成功: %s", res.Error)
	}
}

func TestStoreTestSourceScript(t *testing.T) {
	res := newTestStore(t).TestSource(t.Context(), quota.Source{
		ID: "scr", Type: quota.TypeScript,
		ScriptSource: `output({used: 3, total: 12, unit: "CREDITS"})`,
	})
	if !res.OK {
		t.Fatalf("脚本试跑应成功: %s", res.Error)
	}
	if len(res.Items) != 1 || res.Items[0].Percent == nil || *res.Items[0].Percent != 25 {
		t.Fatalf("脚本产出归一不符: %#v", res.Items)
	}
}

func TestSafeConfigMasksSecrets(t *testing.T) {
	const key = "sk-abcdefghijklmn"
	s := newTestStore(t, quota.Source{ID: "s", Type: quota.TypeHTTP, URL: "https://x", APIKey: key})
	cfg, err := s.SafeConfig()
	requireNoError(t, err)
	if !quota.IsMasked(cfg.Sources[0].APIKey) {
		t.Fatal("下发配置里的密钥必须掩码")
	}
	raw, err := os.ReadFile(s.Path())
	requireNoError(t, err)
	if !strings.Contains(string(raw), key) {
		t.Fatal("SafeConfig 不应改动磁盘上的配置")
	}
}

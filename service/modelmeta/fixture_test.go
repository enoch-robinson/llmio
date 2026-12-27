package modelmeta

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// 语料为 2026-10-06 从真实端点裁剪的原始条目。
const (
	fixtureModelsDev = "modelsdev_fragment.json"
	fixtureLiteLLM   = "litellm_fragment.json"
)

// testFetchedAt 是固定的"抓取时刻"。用常量而不是 time.Now()：缓存新鲜度
// 判定、陈旧兜底的测试都要拿它当锚点，用 now 会让这些测试随运行时间漂。
var testFetchedAt = time.Date(2026, 10, 6, 12, 0, 0, 0, time.UTC)

func readFixture(t *testing.T, name string) []byte {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatalf("读语料 %s: %v", name, err)
	}
	return raw
}

func decodeFixture[T any](t *testing.T, body []byte) map[string]T {
	t.Helper()
	var raw map[string]T
	if err := json.Unmarshal(body, &raw); err != nil {
		t.Fatalf("解码 %T: %v", raw, err)
	}
	return raw
}

func modelsDevCatalog(t *testing.T) *Catalog {
	t.Helper()
	return parseModelsDev(decodeFixture[modelsDevProvider](t, readFixture(t, fixtureModelsDev)), testFetchedAt)
}

func liteLLMCatalog(t *testing.T) *Catalog {
	t.Helper()
	return parseLiteLLM(decodeFixture[json.RawMessage](t, readFixture(t, fixtureLiteLLM)), testFetchedAt)
}

func findEntry(cat *Catalog, provider, model string) *Entry {
	for i, e := range cat.entries {
		if e.Provider == provider && e.Model == model {
			return &cat.entries[i]
		}
	}
	return nil
}

func entryOf(t *testing.T, cat *Catalog, provider, model string) Entry {
	t.Helper()
	e := findEntry(cat, provider, model)
	if e == nil {
		t.Fatalf("语料里没有 %s / %s", provider, model)
	}
	return *e
}

func hasEntry(cat *Catalog, provider, model string) bool {
	return findEntry(cat, provider, model) != nil
}

type stubDoer struct {
	status int
	body   []byte
	err    error

	gotURL      string
	gotHeaders  http.Header
	gotDeadline time.Time
}

func (s *stubDoer) Do(req *http.Request) (*http.Response, error) {
	s.gotURL = req.URL.String()
	s.gotHeaders = req.Header.Clone()
	s.gotDeadline, _ = req.Context().Deadline()
	if s.err != nil {
		return nil, s.err
	}
	status := s.status
	if status == 0 {
		status = http.StatusOK
	}
	return &http.Response{
		StatusCode: status,
		Body:       io.NopCloser(bytes.NewReader(s.body)),
		Header:     make(http.Header),
	}, nil
}

// ctxBlockingBody 模拟"响应头已返回但响应体永远不结束"的上游；Read 只等请求
// context 被取消，用来证明总 timeout 覆盖完整响应体读取阶段。
type ctxBlockingBody struct {
	ctx context.Context
}

func (b *ctxBlockingBody) Read([]byte) (int, error) {
	<-b.ctx.Done()
	return 0, b.ctx.Err()
}

func (b *ctxBlockingBody) Close() error { return nil }

type ctxBodyDoer struct{}

func (ctxBodyDoer) Do(req *http.Request) (*http.Response, error) {
	return &http.Response{
		StatusCode: http.StatusOK,
		Body:       &ctxBlockingBody{ctx: req.Context()},
		Header:     make(http.Header),
	}, nil
}

// fakeSource 是一个可控的 Source：成功时给一份装好的索引，失败时给错误。
type fakeSource struct {
	name string
	cat  *Catalog
	err  error

	unblock chan struct{}
	fetches atomic.Int64
}

func (f *fakeSource) Name() string { return f.name }

func (f *fakeSource) Fetch(context.Context) (*Catalog, error) {
	f.fetches.Add(1)
	if f.unblock != nil {
		<-f.unblock
	}
	if f.err != nil {
		return nil, f.err
	}
	return f.cat, nil
}

func (f *fakeSource) fetchCount() int { return int(f.fetches.Load()) }

func managerAt(now time.Time, first Source, others ...Source) *Manager {
	m := NewManager(append([]Source{first}, others...)...)
	m.now = func() time.Time { return now }
	return m
}

func cachedManager(first *Catalog, others ...*Catalog) *Manager {
	sources := make([]Source, 0, len(others))
	for _, cat := range others {
		sources = append(sources, &fakeSource{name: cat.Source, cat: cat})
	}
	m := managerAt(testFetchedAt.Add(time.Hour), &fakeSource{name: first.Source, cat: first}, sources...)
	m.SetCatalog(first)
	for _, cat := range others {
		m.SetCatalog(cat)
	}
	return m
}

func fullTestManager(t *testing.T) *Manager {
	t.Helper()
	return cachedManager(modelsDevCatalog(t), liteLLMCatalog(t))
}

func checkNoFetch(t *testing.T, m *Manager, phase string, sources ...*fakeSource) {
	t.Helper()
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, src := range sources {
		check(t, phase+" "+src.name+" 抓取次数", src.fetchCount(), 0)
		check(t, phase+" "+src.name+" 后台刷新", m.sources[src.name].inflight, false)
	}
}

func checkStrings(t *testing.T, field string, got, want []string) {
	t.Helper()
	if (got == nil) != (want == nil) || len(got) != len(want) {
		t.Errorf("%s = %#v，期望 %#v", field, got, want)
		return
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("%s[%d] = %q，期望 %q", field, i, got[i], want[i])
		}
	}
}

func check[T comparable](t *testing.T, field string, got, want T) {
	t.Helper()
	if got != want {
		t.Errorf("%s = %#v，期望 %#v", field, got, want)
	}
}

func checkPtr[T comparable](t *testing.T, field string, got, want *T) {
	t.Helper()
	switch {
	case got != nil && want != nil:
		check(t, field, *got, *want)
	case got != nil:
		t.Errorf("%s = %v，期望 nil", field, *got)
	case want != nil:
		t.Errorf("%s = nil，期望 %v", field, *want)
	}
}

func value[T any](t *testing.T, p *T) T {
	t.Helper()
	if p == nil {
		t.Fatalf("期望非 nil 的 %T", p)
	}
	return *p
}

func (m *Manager) sourceError(name string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if state := m.sources[name]; state != nil {
		return state.lastErr
	}
	return nil
}

const emptyData = `{"data":[]}`

func fetchSample(t *testing.T, name string, body []byte, url string, timeout time.Duration, count int) *Catalog {
	t.Helper()
	stub := &stubDoer{status: http.StatusOK, body: body}
	src := remoteSource{name, stub}
	check(t, "Name", src.Name(), name)
	cat, err := src.Fetch(t.Context())
	if err != nil {
		t.Fatalf("%s Fetch: %v", name, err)
	}
	check(t, "URL", stub.gotURL, url)
	check(t, "Accept", stub.gotHeaders.Get("Accept"), "application/json")
	check(t, "Authorization", stub.gotHeaders.Get("Authorization"), "")
	check(t, "Cookie", stub.gotHeaders.Get("Cookie"), "")
	if stub.gotDeadline.IsZero() {
		t.Error("Fetch 未设置总超时")
	} else if left := time.Until(stub.gotDeadline); left <= 0 || left > timeout {
		t.Errorf("超时剩余 %v，期望 (0, %v]", left, timeout)
	}
	check(t, "Source", cat.Source, name)
	check(t, "EntryCount", cat.EntryCount, count)
	return cat
}

func checkFetchErrors(t *testing.T, name string, status int, empty, malformed string, network error) {
	t.Helper()
	emptyMessage := "empty model catalog"
	if empty == emptyData {
		emptyMessage = "empty payload"
	}
	for _, tc := range []struct {
		label   string
		doer    *stubDoer
		message string
		cause   error
	}{
		{"状态码不是 200", &stubDoer{status: status, body: []byte(empty)}, fmt.Sprintf("status code %d", status), nil},
		{"载荷为空", &stubDoer{body: []byte(empty)}, emptyMessage, nil},
		{"网络错误", &stubDoer{err: network}, network.Error(), network},
		{"载荷不是合法 JSON", &stubDoer{body: []byte(malformed)}, "decode", nil},
		{"响应体超过上限", &stubDoer{body: bytes.Repeat([]byte(" "), maxResponseBytes+1)}, "response body too large", errResponseTooLarge},
	} {
		t.Run(tc.label, func(t *testing.T) {
			_, err := (remoteSource{name, tc.doer}).Fetch(t.Context())
			if err == nil {
				t.Fatal("期望报错")
			}
			if !strings.Contains(err.Error(), tc.message) {
				t.Errorf("err = %q，期望包含 %q", err, tc.message)
			}
			if tc.cause != nil && !errors.Is(err, tc.cause) {
				t.Errorf("err = %v，期望 errors.Is(%v)", err, tc.cause)
			}
		})
	}
	t.Run("总超时覆盖响应体读取", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
		defer cancel()
		src := remoteSource{name, ctxBodyDoer{}}
		if _, err := src.Fetch(ctx); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("读取阻塞响应体：%v，期望超时", err)
		}
	})
}

func checkFailedRefresh(t *testing.T, stale *Catalog, body []byte, cause error) {
	t.Helper()
	name := stale.Source
	m := managerAt(stale.FetchedAt.Add(time.Hour), remoteSource{name, &stubDoer{body: body}})
	m.SetCatalog(stale)
	got, err := m.Refresh(t.Context(), name)
	if err == nil || cause != nil && !errors.Is(err, cause) {
		t.Fatalf("%s Refresh 应失败，err=%v，期望原因=%v", name, err, cause)
	}
	if got != stale {
		t.Error("刷新失败应返回旧快照")
	}
	if cached, err := m.Catalog(t.Context(), name); err != nil || cached != stale {
		t.Errorf("刷新失败后旧快照被覆盖：cat=%p err=%v", cached, err)
	}
	if m.sourceError(name) == nil {
		t.Error("刷新失败应记录 lastErr")
	}
}

func checkPrices(t *testing.T, entry Entry, input, cacheRead, output *float64) {
	t.Helper()
	checkPtr(t, entry.Model+" InputPrice", entry.InputPrice, input)
	checkPtr(t, entry.Model+" CacheReadPrice", entry.CacheReadPrice, cacheRead)
	checkPtr(t, entry.Model+" OutputPrice", entry.OutputPrice, output)
}

package modelmeta

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"
)

// waitUntil 轮询一个条件，超时就失败。用于等后台 goroutine 的效果，
// 不用固定 sleep——固定 sleep 在慢机器上会假失败。
func waitUntil(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(2 * time.Millisecond)
	}
	t.Fatalf("等待超时：%s", what)
}

func TestManagerCatalogUnknownSource(t *testing.T) {
	m := NewManager(&fakeSource{name: SourceModelsDev})
	if _, err := m.Catalog(context.Background(), "no-such-source"); !errors.Is(err, ErrUnknownSource) {
		t.Errorf("err = %v，期望 %v", err, ErrUnknownSource)
	}
}

func TestManagerCatalogFreshServesCache(t *testing.T) {
	src := &fakeSource{name: SourceModelsDev, cat: modelsDevCatalog(t)}
	m := managerAt(testFetchedAt.Add(time.Hour), src)
	m.SetCatalog(src.cat)

	cat, err := m.Catalog(context.Background(), SourceModelsDev)
	if err != nil {
		t.Fatalf("Catalog: %v", err)
	}
	if cat != src.cat {
		t.Error("新鲜缓存该原样返回")
	}
	// 新鲜就不该去打扰上游。
	checkNoFetch(t, m, "新鲜缓存", src)
}

func TestManagerCatalogNoCacheReturnsImmediately(t *testing.T) {
	src := &fakeSource{name: SourceModelsDev, cat: modelsDevCatalog(t), unblock: make(chan struct{})}
	m := managerAt(testFetchedAt, src)

	done := make(chan error, 1)
	go func() {
		_, err := m.Catalog(context.Background(), SourceModelsDev)
		done <- err
	}()

	select {
	case err := <-done:
		if !errors.Is(err, ErrCatalogPreparing) {
			t.Errorf("err = %v，期望 %v", err, ErrCatalogPreparing)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("没有缓存时 Catalog 阻塞了——它必须立刻返回，抓取在后台跑")
	}

	close(src.unblock)
}

func TestManagerKickDeduplicates(t *testing.T) {
	src := &fakeSource{name: SourceModelsDev, cat: modelsDevCatalog(t), unblock: make(chan struct{})}
	m := managerAt(testFetchedAt, src)

	for i := 0; i < 5; i++ {
		if _, err := m.Catalog(context.Background(), SourceModelsDev); !errors.Is(err, ErrCatalogPreparing) {
			t.Fatalf("第 %d 次调用 err = %v，期望 %v", i+1, err, ErrCatalogPreparing)
		}
	}

	// 等第一次抓取真的跑起来，再多打几次。
	waitUntil(t, "第一次抓取开始", func() bool { return src.fetchCount() == 1 })
	for i := 0; i < 5; i++ {
		_, _ = m.Catalog(context.Background(), SourceModelsDev)
	}
	time.Sleep(50 * time.Millisecond)
	if got := src.fetchCount(); got != 1 {
		t.Errorf("抓取起了 %d 次，期望 1 次", got)
	}

	// 放开之后缓存就填上了，之后走的是缓存。
	close(src.unblock)
	waitUntil(t, "抓取完成并写进缓存", func() bool {
		cat, err := m.Catalog(context.Background(), SourceModelsDev)
		return err == nil && cat != nil
	})
}

func TestManagerRefreshKeepsStaleOnError(t *testing.T) {
	stale := modelsDevCatalog(t)
	stale.FetchedAt = testFetchedAt.Add(-72 * time.Hour)

	src := &fakeSource{name: SourceModelsDev, err: errors.New("network down")}
	m := managerAt(testFetchedAt, src)
	m.SetCatalog(stale)

	cat, err := m.Refresh(context.Background(), SourceModelsDev)
	if err == nil {
		t.Fatal("抓取失败该返回错误")
	}
	if cat != stale {
		t.Error("抓取失败该把旧缓存返回给调用方")
	}
	// 缓存槽里也还是旧的。
	if got, err := m.Catalog(context.Background(), SourceModelsDev); err != nil || got != stale {
		t.Errorf("Catalog = (%v, %v)，期望旧缓存", got, err)
	}
}

func TestManagerRefreshReplacesOnSuccess(t *testing.T) {
	old := modelsDevCatalog(t)
	old.FetchedAt = testFetchedAt.Add(-72 * time.Hour)
	fresh := modelsDevCatalog(t)
	fresh.FetchedAt = testFetchedAt
	fresh.EntryCount = 999 // 故意改一个可见的标记

	src := &fakeSource{name: SourceModelsDev, cat: fresh, err: errors.New("first failure")}
	m := managerAt(testFetchedAt, src)
	m.SetCatalog(old)
	if _, err := m.Refresh(t.Context(), SourceModelsDev); err == nil || m.sourceError(SourceModelsDev) == nil {
		t.Fatal("首次刷新应记录失败")
	}
	src.err = nil

	cat, err := m.Refresh(context.Background(), SourceModelsDev)
	if err != nil {
		t.Fatalf("Refresh: %v", err)
	}
	if cat != fresh {
		t.Fatal("成功后该换成新抓的")
	}

	if m.sourceError(SourceModelsDev) != nil {
		t.Error("成功后该清掉上次的错误")
	}
}

func TestManagerRefreshUnknownSource(t *testing.T) {
	m := NewManager(&fakeSource{name: SourceModelsDev})
	if _, err := m.Refresh(context.Background(), "nope"); !errors.Is(err, ErrUnknownSource) {
		t.Errorf("err = %v，期望 %v", err, ErrUnknownSource)
	}
}

func TestManagerInvalidate(t *testing.T) {
	src := &fakeSource{name: SourceModelsDev, cat: modelsDevCatalog(t)}
	m := managerAt(testFetchedAt, src)
	m.SetCatalog(src.cat)

	m.Invalidate(SourceModelsDev)

	// 丢掉之后就该重新抓：抓取会卡在网络的 Source 上也不该阻塞这次调用。
	if _, err := m.Catalog(context.Background(), SourceModelsDev); !errors.Is(err, ErrCatalogPreparing) {
		t.Errorf("err = %v，期望 %v", err, ErrCatalogPreparing)
	}
}

func TestSetCatalogNilIsNoop(t *testing.T) {
	cat := modelsDevCatalog(t)
	m := cachedManager(cat)
	m.SetCatalog(nil)

	got, err := m.Catalog(context.Background(), SourceModelsDev)
	if err != nil || got != cat {
		t.Errorf("Catalog = (%v, %v)，期望原有缓存还在", got, err)
	}
}

func TestNewManagerRegistersSources(t *testing.T) {
	a := &fakeSource{name: SourceModelsDev}
	b := &fakeSource{name: SourceModelsDev}
	m := NewManager(a, b)
	if m.sources[SourceModelsDev].source != b {
		t.Error("同名来源应以后注册的为准")
	}
	if len(m.sources) != 1 {
		t.Errorf("注册了 %d 个源，期望 1 个（同名覆盖）", len(m.sources))
	}
}

func TestManagerConcurrentCatalog(t *testing.T) {
	cat := modelsDevCatalog(t)
	src := &fakeSource{name: SourceModelsDev, cat: cat}
	m := managerAt(testFetchedAt, src)
	m.SetCatalog(cat)

	var wg sync.WaitGroup
	for range 16 {
		wg.Go(func() {
			for j := 0; j < 20; j++ {
				if _, err := m.Catalog(context.Background(), SourceModelsDev); err != nil {
					t.Errorf("Catalog: %v", err)
					return
				}
			}
		})
	}
	wg.Wait()
}

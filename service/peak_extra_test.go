package service

import (
	"context"
	"errors"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/atopos31/llmio/models"
	"gorm.io/gorm"
)

func TestSavePeakCalendarFailures(t *testing.T) {
	for _, op := range []string{"create", "update", "query"} {
		t.Run(op, func(t *testing.T) {
			setupPeakDB(t)
			ctx := t.Context()
			cfg := models.DefaultPeakCalendar()
			name := "test:fail-" + op
			fail := func(tx *gorm.DB) { tx.AddError(errors.New(name)) }
			switch op {
			case "create":
				cb := models.DB.Callback().Create()
				requireNoError(t, cb.Before("gorm:create").Register(name, fail))
				t.Cleanup(func() { cb.Remove(name) })
			case "update":
				requireNoError(t, SavePeakCalendar(ctx, cfg))
				cb := models.DB.Callback().Update()
				requireNoError(t, cb.Before("gorm:update").Register(name, fail))
				t.Cleanup(func() { cb.Remove(name) })
			case "query":
				requireNoError(t, models.DB.Exec("DROP TABLE configs").Error)
			}
			if err := SavePeakCalendar(ctx, cfg); err == nil {
				t.Fatal("保存失败应返回错误")
			}
		})
	}
}

func TestSyncHolidaysSaveFailurePropagates(t *testing.T) {
	setupPeakDB(t)
	requireNoError(t, models.DB.Exec("DROP TABLE configs").Error)
	if _, _, err := SyncHolidays(t.Context(), 2026, holidayFixture); err == nil {
		t.Fatal("持久化失败时同步应返回错误")
	}
}

func withHolidayFS(t *testing.T, f fstest.MapFS) {
	t.Helper()
	prev := embeddedHolidayFS
	embeddedHolidayFS = f
	t.Cleanup(func() { embeddedHolidayFS = prev })
}

func TestEmbeddedHolidayYearsSkipsNonYearEntries(t *testing.T) {
	withHolidayFS(t, fstest.MapFS{
		"holidays/2026.json":  {Data: []byte(`{"year":2026,"days":[{"date":"2026-01-01","isOffDay":true}]}`)},
		"holidays/README.txt": {Data: []byte("not a year")},
		// 必须带 fs.ModeDir，否则 fstest 不会把它当成目录
		"holidays/sub": {Mode: fs.ModeDir | 0o755},
	})

	requireStat(t, "只识别年份", EmbeddedHolidayYears(), []int{2026})
}

func TestEmbeddedHolidayYearsMissingDir(t *testing.T) {
	withHolidayFS(t, fstest.MapFS{})

	requireStat(t, "目录不存在", EmbeddedHolidayYears(), nil)
}

func TestLoadEmbeddedHolidaysInvalidData(t *testing.T) {
	for _, body := range []string{"{not json", "{\"year\":2026,\"days\":[]}"} {
		withHolidayFS(t, fstest.MapFS{"holidays/2026.json": {Data: []byte(body)}})
		if _, _, err := LoadEmbeddedHolidays(2026); err == nil {
			t.Errorf("应拒绝 %q", body)
		}
	}
}

func TestFetchHolidaysFromRemoteInvalidSources(t *testing.T) {
	for _, sources := range [][]string{nil, {"://no-scheme/%d.json"}} {
		withHolidaySources(t, sources...)
		if _, _, err := FetchHolidaysFromRemote(t.Context(), 2026); err == nil {
			t.Errorf("应拒绝无效数据源 %v", sources)
		}
	}
}

func TestFetchHolidaysFromRemoteFallsThroughMirrors(t *testing.T) {
	// 首个镜像 404，第二个可用 → 应回退到第二个
	failing := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	}))
	defer failing.Close()

	ok := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"year":2026,"days":[{"date":"2026-05-01","name":"劳动节","isOffDay":true}]}`))
	}))
	defer ok.Close()

	withHolidaySources(t, failing.URL+"/%d.json", ok.URL+"/%d.json")

	days, source, err := FetchHolidaysFromRemote(t.Context(), 2026)
	requireNoError(t, err)
	requireStat(t, "第二个镜像", len(days), 1)
	requireStat(t, "镜像数据", days[0].Date, "2026-05-01")
	requireStat(t, "来源", strings.Contains(source, ok.URL), true)
}

func TestFetchHolidaysFromRemoteTruncatedBody(t *testing.T) {
	// 声明了 100 字节但只发一部分就断开 → io.ReadAll 报错
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "100")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"year":2026,"days":[`)) // 远少于 100 字节
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		// 提前关闭连接制造不完整读取
		if hj, ok := w.(http.Hijacker); ok {
			conn, _, err := hj.Hijack()
			if err == nil {
				_ = conn.Close()
			}
		}
	}))
	defer srv.Close()

	withHolidaySources(t, srv.URL+"/%d.json")

	if _, _, err := FetchHolidaysFromRemote(t.Context(), 2026); err == nil {
		t.Fatal("响应体被截断时应报错")
	}
}

func TestFetchHolidaysFromRemoteContextCancelledStopsEarly(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Error("已取消的请求不应访问镜像")
	}))
	defer srv.Close()
	withHolidaySources(t, srv.URL+"/%d.json", srv.URL+"/%d.json")
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, _, err := FetchHolidaysFromRemote(ctx, 2026)
	requireStat(t, "立即取消", errors.Is(err, context.Canceled), true)
}

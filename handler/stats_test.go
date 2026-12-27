package handler

import (
	"encoding/json"
	"net/http"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/atopos31/llmio/consts"
	"github.com/atopos31/llmio/models"
	"github.com/atopos31/llmio/service"
	"github.com/gin-gonic/gin"
	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
)

func TestMain(m *testing.M) {
	gin.SetMode(gin.TestMode)
	m.Run()
}

func newCtx(t *testing.T, rawQuery string) *gin.Context {
	t.Helper()
	c, _ := jsonCtx(t, http.MethodGet, "/api/metrics/stats?"+rawQuery, nil)
	return c
}

func setupHandlerDB(t *testing.T, tables ...any) {
	t.Helper()
	if len(tables) == 0 {
		tables = []any{&models.ChatLog{}}
	}
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "handler.db")), &gorm.Config{})
	requireNoError(t, err)
	prev := models.DB
	t.Cleanup(func() {
		models.DB = prev
		flushAsyncLogs(t)
		if sqlDB, err := db.DB(); err == nil {
			_ = sqlDB.Close()
		}
	})
	requireNoError(t, db.AutoMigrate(tables...))
	models.DB = db
}

func checkHandlerValue[T any](t *testing.T, field string, got, want T) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("%s: got %#v, want %#v", field, got, want)
	}
}

func TestParseFlexibleTime(t *testing.T) {
	t.Parallel()
	midnight := time.Date(2026, 9, 29, 0, 0, 0, 0, time.Local)
	local := time.Date(2026, 9, 29, 10, 30, 0, 0, time.Local)
	for _, tc := range []struct {
		in   string
		want time.Time
	}{
		{"170000000", time.Unix(170000000, 0)},
		{"1700000000", time.Unix(1700000000, 0)},
		{"1700000000000", time.UnixMilli(1700000000000)},
		{"17000000000", time.UnixMilli(17000000000)},
		{"2026-09-29T10:00:00Z", time.Date(2026, 9, 29, 10, 0, 0, 0, time.UTC)},
		{"2026-09-29", midnight},
		{"2026-09-29 10:30:00", local},
		{"2026-09-29T10:30:00", local},
		{"2026-09-29 10:30", local},
		{"  1700000000  ", time.Unix(1700000000, 0)},
	} {
		got, err := parseFlexibleTime(tc.in)
		requireNoError(t, err)
		checkHandlerValue(t, tc.in, got, tc.want)
	}
	for _, in := range []string{"17000000000000", "99999999999999999999999999", "", "   ", "not-a-time", "2026-13-99"} {
		if _, err := parseFlexibleTime(in); err == nil {
			t.Errorf("应拒绝时间 %q", in)
		}
	}
}

func TestIsAllDigits(t *testing.T) {
	t.Parallel()
	for _, in := range []string{"0", "1234567890"} {
		checkHandlerValue(t, in, isAllDigits(in), true)
	}
	for _, in := range []string{"", "12a", "-123", "1.5", " 12"} {
		checkHandlerValue(t, in, isAllDigits(in), false)
	}
}

func TestSplitCSV(t *testing.T) {
	t.Parallel()
	for in, want := range map[string][]string{
		"": nil, "   ": nil, ",,": nil,
		"a":       {"a"},
		"a,b,c":   {"a", "b", "c"},
		" a , b ": {"a", "b"},
		"a,,b":    {"a", "b"},
		"a b":     {"a b"},
	} {
		checkHandlerValue(t, in, splitCSV(in), want)
	}
}

func TestParseUintCSV(t *testing.T) {
	t.Parallel()
	for in, want := range map[string][]uint{
		"":        nil,
		"7":       {7},
		"0,42":    {0, 42},
		" 1 , 2 ": {1, 2},
	} {
		got, err := parseUintCSV(in)
		requireNoError(t, err)
		checkHandlerValue(t, in, got, want)
	}
	for _, in := range []string{"abc", "-1"} {
		if _, err := parseUintCSV(in); err == nil {
			t.Errorf("应拒绝 key_id %q", in)
		}
	}
}

func TestParseStatsFilterDefaults(t *testing.T) {
	t.Parallel()
	for _, query := range []string{"", "to=1700000000&from=%20"} {
		f, err := parseStatsFilter(newCtx(t, query))
		requireNoError(t, err)
		if query != "" {
			checkHandlerValue(t, "to", f.To, time.Unix(1700000000, 0))
		}
		checkHandlerValue(t, query, f, service.StatsFilter{From: f.To.Add(-defaultStatsWindow), To: f.To})
	}
}

func TestParseStatsFilterAllParams(t *testing.T) {
	t.Parallel()
	q := "from=1700000000&to=1700086400&granularity=1h" +
		"&status=success,error&provider=p1,p2&model=m1&name=n1&ua=ua1&key_id=0,3"
	f, err := parseStatsFilter(newCtx(t, q))
	requireNoError(t, err)
	checkHandlerValue(t, q, f, service.StatsFilter{
		From: time.Unix(1700000000, 0), To: time.Unix(1700086400, 0), Granularity: "1h",
		Statuses: []string{"success", "error"}, Providers: []string{"p1", "p2"},
		Models: []string{"m1"}, Names: []string{"n1"}, UserAgents: []string{"ua1"}, KeyIDs: []uint{0, 3},
	})
}

func TestParseStatsFilterErrors(t *testing.T) {
	t.Parallel()
	for _, q := range []string{
		"to=garbage", "from=garbage", "from=1700086400&to=1700000000",
		"from=1700000000&to=1700000000", "granularity=3m", "key_id=abc",
	} {
		if _, err := parseStatsFilter(newCtx(t, q)); err == nil {
			t.Errorf("应拒绝 %q", q)
		}
	}
}

func TestParseStatsFilterAcceptsAllGranularities(t *testing.T) {
	t.Parallel()
	for _, g := range service.BucketGranularities() {
		_, err := parseStatsFilter(newCtx(t, "from=1700000000&to=1700086400&granularity="+g))
		requireNoError(t, err)
	}
}

func TestStatsHandler(t *testing.T) {
	setupHandlerDB(t)
	base := time.Now().Add(-time.Hour).Truncate(time.Minute)
	rows := []models.ChatLog{
		{CreatedAt: base, Status: consts.StatusSuccess, Name: "gpt-4o", ProviderName: "p1", Currency: "CNY"},
		{CreatedAt: base.Add(time.Minute), Status: consts.StatusError, Name: "claude", ProviderName: "p2", Error: "status: 429, body: rate limited", Currency: "CNY"},
	}
	for i := range rows {
		requireNoError(t, models.DB.Create(&rows[i]).Error)
	}
	var data struct {
		KPI    struct{ Total, Success, Failed int64 }
		Errors []struct {
			Code  string
			Count int64
		}
		BucketMs  int64
		Truncated bool
	}
	checkAPI(t, Stats, http.MethodGet, "/api/metrics/stats?granularity=1h", nil, 200, &data)
	checkHandlerValue(t, "KPI", data.KPI, struct{ Total, Success, Failed int64 }{2, 1, 1})
	checkHandlerValue(t, "bucketMs", data.BucketMs, time.Hour.Milliseconds())
	checkHandlerValue(t, "truncated", data.Truncated, false)
	checkHandlerValue(t, "错误分类数", len(data.Errors), 1)
	checkHandlerValue(t, "错误码", data.Errors[0].Code, "429")
	checkHandlerValue(t, "错误数", data.Errors[0].Count, 1)
}

func TestStatsLiveCountIndependentOfHistory(t *testing.T) {
	setupHandlerDB(t)
	const id = 333
	requireNoError(t, service.BeginLogAt(id, models.ChatLog{Name: "live"}))
	t.Cleanup(func() { service.AbandonLog(id) })
	for _, want := range []int{1, 0} {
		var data struct {
			LiveInFlight *int
			KPI          service.KPI
		}
		checkAPI(t, Stats, http.MethodGet, "/api/metrics/stats?from=1&to=60", nil, 200, &data)
		checkHandlerValue(t, "实时在途", data.LiveInFlight, &want)
		checkHandlerValue(t, "历史总数", data.KPI.Total, 0)
		checkHandlerValue(t, "历史在途", data.KPI.Running, 0)
		service.AbandonLog(id)
	}
}

func TestStatsHandlerBadRequest(t *testing.T) {
	setupHandlerDB(t)
	checkAPI(t, Stats, http.MethodGet, "/api/metrics/stats?granularity=bogus", nil, 400, nil)
}

func TestStatsHandlerInternalError(t *testing.T) {
	setupHandlerDB(t)
	requireNoError(t, models.DB.Exec("DROP TABLE chat_logs").Error)
	msg := checkAPI(t, Stats, http.MethodGet, "/api/metrics/stats", nil, 500, nil)
	if !strings.Contains(msg, "Failed to compute stats") {
		t.Fatal(msg)
	}
}

func TestStatsGranularitiesHandler(t *testing.T) {
	t.Parallel()
	var data []string
	checkAPI(t, StatsGranularities, http.MethodGet, "/api/metrics/granularities", nil, 200, &data)
	checkHandlerValue(t, "档位", data, service.BucketGranularities())
	checkHandlerValue(t, "首档", data[0], "5m")
}

func TestStatsFilterJSONTagsUnchanged(t *testing.T) {
	t.Parallel()
	b, err := json.Marshal(service.KPI{})
	requireNoError(t, err)
	var fields map[string]json.RawMessage
	requireNoError(t, json.Unmarshal(b, &fields))
	for _, key := range []string{"total", "success", "successRate", "promptTokens", "cost", "currency"} {
		if fields[key] == nil {
			t.Errorf("KPI 缺少字段 %q：%s", key, b)
		}
	}
}

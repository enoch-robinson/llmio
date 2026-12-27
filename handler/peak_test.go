package handler

import (
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/atopos31/llmio/models"
	"github.com/atopos31/llmio/service"
	"github.com/gin-gonic/gin"
)

func setupPeakHandlerDB(t *testing.T) {
	t.Helper()
	setupPeakHandlerDBWithMode(t, syntheticSQLite)
}

func setupPeakHandlerDBWithMode(t *testing.T, mode testDBMode) {
	t.Helper()
	setupHandlerDBWithMode(t, mode, &models.Config{}, &models.ModelWithProvider{}, &models.Provider{})
	service.InvalidatePeakCalendar()
	t.Cleanup(service.InvalidatePeakCalendar)
}

func offlineHolidays(t *testing.T) {
	t.Helper()
	prev := service.HolidaySourceURLs
	service.HolidaySourceURLs = []string{"http://127.0.0.1:1/%d.json"}
	t.Cleanup(func() { service.HolidaySourceURLs = prev })
}

const (
	calendarPath = "/api/peak-calendar"
	previewPath  = calendarPath + "/preview"
	syncPath     = calendarPath + "/holidays/sync"
)

func TestGetPeakCalendarHandler(t *testing.T) {
	setupPeakHandlerDB(t)
	var got models.PeakCalendar
	checkAPI(t, GetPeakCalendar, http.MethodGet, calendarPath, nil, 200, &got)
	if got.Timezone == "" || len(got.Weekdays) == 0 || got.DateOverrides == nil {
		t.Fatalf("默认日历缺少时区、工作日或日期覆盖表：%+v", got)
	}
}

func TestUpdatePeakCalendarHandler(t *testing.T) {
	setupPeakHandlerDB(t)

	if warm := service.GetPeakCalendar(t.Context()); warm.Timezone == "UTC" {
		t.Fatal("前置条件不成立：默认日历不该已经是 UTC")
	}

	body := models.PeakCalendar{
		Timezone:      "UTC",
		Weekdays:      []int{1, 3, 5},
		DateOverrides: map[string]string{"2026-10-10": models.DateOverrideWork},
	}
	var saved, loaded models.PeakCalendar
	checkAPI(t, UpdatePeakCalendar, http.MethodPut, calendarPath, body, 200, &saved)
	checkAPI(t, GetPeakCalendar, http.MethodGet, calendarPath, nil, 200, &loaded)
	checkHandlerValue(t, "保存响应", saved, body)
	checkHandlerValue(t, "重新读取", loaded, body)
}

func TestUpdatePeakCalendarHandlerSaveError(t *testing.T) {
	setupPeakHandlerDBWithMode(t, defaultSQLite)
	requireNoError(t, models.DB.Exec("DROP TABLE configs").Error)
	checkAPI(t, UpdatePeakCalendar, http.MethodPut, calendarPath, models.DefaultPeakCalendar(), 500, nil)
}

func TestPeakHandlerInvalidRequests(t *testing.T) {
	setupPeakHandlerDB(t)
	offlineHolidays(t)
	for _, body := range []any{[]byte("{not json"), models.PeakCalendar{Timezone: "Mars/Olympus"}} {
		checkAPI(t, UpdatePeakCalendar, http.MethodPut, calendarPath, body, 400, nil)
	}
	invalid := models.PeakTerms{Periods: []models.PeakPeriod{{Name: "坏", Start: "99:99", End: "10:00"}}}
	for _, body := range []any{[]byte("{"), invalid} {
		checkAPI(t, PreviewPeakTerms, http.MethodPost, previewPath, body, 400, nil)
	}
	for _, days := range []string{"0", "-1", "32", "abc"} {
		checkAPI(t, PreviewPeakTerms, http.MethodPost, previewPath+"?days="+days, models.DefaultPeakTerms(), 400, nil)
	}
	for _, year := range []string{"1999", "2101", "abc"} {
		checkAPI(t, SyncPeakHolidays, http.MethodPost, syncPath+"?year="+year, nil, 400, nil)
	}
}

func checkPeakValidation(t *testing.T, err error, want string) {
	t.Helper()
	if want == "" {
		requireNoError(t, err)
	} else if err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("错误信息应含 %q，实得 %v", want, err)
	}
}

func TestValidatePeakTerms(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		enabled    bool
		start, end string
		days       []int
		want       string
	}{
		{true, "08:00", "20:00", nil, ""},
		{true, "25:00", "20:00", nil, "start"},
		{true, "08:00", "abc", nil, "end"},
		{true, "08:00", "08:00", nil, "same"},
		{true, "08:00", "20:00", []int{7}, "weekday 7 out of range"},
		{false, "08:00", "08:00", nil, "same"},
	} {
		period := models.PeakPeriod{Name: "ok", Start: tc.start, End: tc.end, Days: tc.days, Multiplier: 1}
		terms := models.PeakTerms{Enabled: tc.enabled, Periods: []models.PeakPeriod{period}}
		checkPeakValidation(t, validatePeakTerms(terms), tc.want)
	}
}

func TestValidatePeakCalendar(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		zone, date, override string
		weekday              int
		want                 string
	}{
		{"Asia/Shanghai", "2026-10-10", "work", 1, ""},
		{"Asia/Shanghai", "2026-10-10", "work", -1, "weekday -1 out of range"},
		{"Asia/Shanghai", "2026/10/01", "rest", 1, "invalid date override key"},
		{"Asia/Shanghai", "2026-10-01", "holiday", 1, "invalid date override for"},
		{"Mars/Olympus", "2026-10-10", "work", 1, "invalid timezone"},
		{"", "2026-10-10", "work", 1, ""},
	} {
		cal := models.PeakCalendar{
			Timezone: tc.zone, Weekdays: []int{tc.weekday, 2, 3, 4, 5},
			DateOverrides: map[string]string{tc.date: tc.override},
		}
		checkPeakValidation(t, validatePeakCalendar(cal), tc.want)
	}
}

func previewPoints(t *testing.T, cal models.PeakCalendar, query string, periods ...models.PeakPeriod) []service.SchedulePoint {
	t.Helper()
	setupPeakHandlerDB(t)
	requireNoError(t, service.SavePeakCalendar(t.Context(), cal))
	var data struct {
		Timezone string
		Points   []service.SchedulePoint
	}
	terms := models.PeakTerms{Enabled: true, Periods: periods}
	checkAPI(t, PreviewPeakTerms, http.MethodPost, previewPath+query, terms, 200, &data)
	checkHandlerValue(t, "时区", data.Timezone, cal.Timezone)
	for i := 1; i < len(data.Points); i++ {
		checkHandlerValue(t, "相邻时段", data.Points[i].Start, data.Points[i-1].End)
	}
	return data.Points
}

func TestPreviewPeakTermsHandler(t *testing.T) {
	points := previewPoints(t, models.DefaultPeakCalendar(), "?days=1",
		models.PeakPeriod{Name: "夜间", Start: "00:00", End: "08:00", Multiplier: 0.25},
		models.PeakPeriod{Name: "白天", Start: "08:00", End: "24:00", Multiplier: 1},
	)
	if len(points) < 2 || points[len(points)-1].End-points[0].Start < (23*time.Hour).Milliseconds() {
		t.Fatalf("预览未覆盖全天两时段：%+v", points)
	}
	byName := map[string]float64{}
	for _, p := range points {
		byName[p.Period] = p.Multiplier
	}
	checkHandlerValue(t, "时段乘数", byName, map[string]float64{"夜间": 0.25, "白天": 1})
}

func TestPreviewPeakTermsHandlerUsesSavedCalendar(t *testing.T) {
	cal := models.DefaultPeakCalendar()
	cal.Weekdays = []int{0, 1, 2, 3, 4, 5, 6}
	points := previewPoints(t, cal, "", models.PeakPeriod{
		Name: "全天", Start: "00:00", End: "24:00", Multiplier: 1.5, Workday: new(true),
	})
	checkHandlerValue(t, "整周合并", len(points), 1)
	checkHandlerValue(t, "整周乘数", points[0].Multiplier, 1.5)
	checkHandlerValue(t, "每天都是工作日", points[0].Workday, true)
}

type syncResult struct {
	Year, Count int
	Source      string
	Calendar    models.PeakCalendar
}

func TestSyncPeakHolidaysHandler(t *testing.T) {
	setupPeakHandlerDB(t)
	offlineHolidays(t)
	var data syncResult
	msg := checkAPI(t, SyncPeakHolidays, http.MethodPost, syncPath+"?year=2026", nil, 200, &data)
	checkHandlerValue(t, "消息", msg, "synced")
	checkHandlerValue(t, "年份", data.Year, 2026)
	if data.Count == 0 || !strings.HasPrefix(data.Source, "bundled:") {
		t.Fatalf("应同步内置数据：%+v", data)
	}
	for _, cal := range []models.PeakCalendar{data.Calendar, service.GetPeakCalendar(t.Context())} {
		checkHandlerValue(t, "调休日", cal.DateOverrides["2026-10-10"], models.DateOverrideWork)
	}
}

func TestSyncPeakHolidaysHandlerDefaultYear(t *testing.T) {
	setupPeakHandlerDB(t)

	srv := relayServer(t, func(w http.ResponseWriter, r *http.Request) {
		year := strings.TrimSuffix(filepath.Base(r.URL.Path), ".json")
		_, _ = w.Write([]byte(`{"year":` + year + `,"days":[{"date":"` + year + `-01-01","name":"元旦","isOffDay":true}]}`))
	})

	prev := service.HolidaySourceURLs
	service.HolidaySourceURLs = []string{srv.URL + "/%d.json"}
	t.Cleanup(func() { service.HolidaySourceURLs = prev })

	var data syncResult
	checkAPI(t, SyncPeakHolidays, http.MethodPost, syncPath, nil, 200, &data)
	checkHandlerValue(t, "默认年份", data.Year, time.Now().Year())
	checkHandlerValue(t, "覆盖数", data.Count, 1)
}

func TestSyncPeakHolidaysHandlerUpstreamFailure(t *testing.T) {
	setupPeakHandlerDB(t)
	offlineHolidays(t)
	msg := checkAPI(t, SyncPeakHolidays, http.MethodPost, syncPath+"?year=2020", nil, 502, nil)
	if !strings.Contains(msg, "Failed to sync holidays") {
		t.Fatal(msg)
	}
}

func TestUpdateConfigByKeyInvalidatesPeakCache(t *testing.T) {
	setupPeakHandlerDB(t)
	checkAPI(t, GetPeakCalendar, http.MethodGet, calendarPath, nil, 200, nil)
	cfg := models.DefaultPeakCalendar()
	cfg.Timezone = "UTC"
	req := jsonRequest(t, http.MethodPut, "/api/config/"+models.KeyPeakCalendar, gin.H{"value": string(marshalJSON(t, cfg))})
	w := callHandler(UpdateConfigByKey, req, gin.Param{Key: "key", Value: models.KeyPeakCalendar})
	checkEnvelope(t, req.RequestURI, w, 200, 200, nil)
	checkHandlerValue(t, "缓存失效", service.GetPeakCalendar(t.Context()).Timezone, "UTC")
}

func associationPeakBody(providerModel string, multiplier float64) map[string]any {
	return map[string]any{
		"model_id": 1, "provider_id": 2, "provider_name": providerModel, "weight": 1,
		"peak": map[string]any{
			"enabled": true,
			"periods": []map[string]any{
				{"name": "夜间", "start": "00:30", "end": "08:30", "multiplier": multiplier},
			},
		},
	}
}

func requireAssociationPeak(t *testing.T, row models.ModelWithProvider, providerModel string, multiplier float64) {
	t.Helper()
	if row.ProviderModel != providerModel {
		t.Fatalf("关联 %d 的上游模型名为 %q，期望 %q", row.ID, row.ProviderModel, providerModel)
	}
	if row.Peak == nil || !row.Peak.Enabled || len(row.Peak.Periods) != 1 {
		t.Fatalf("关联 %d 的峰谷条款不符：%+v", row.ID, row.Peak)
	}
	period := row.Peak.Periods[0]
	if period.Name != "夜间" || period.Start != "00:30" || period.End != "08:30" || period.Multiplier != multiplier {
		t.Fatalf("关联 %d 的峰谷时段不符：%+v", row.ID, period)
	}
}

func TestModelProviderRejectsInvalidPeakTerms(t *testing.T) {
	setupPeakHandlerDB(t)
	seed := createAssociation(t, associationPeakBody("original", 0.25))
	for _, tc := range []struct {
		name       string
		enabled    bool
		start, end string
		days       []int
	}{
		{"invalid start", true, "25:00", "08:00", nil},
		{"invalid end", true, "08:00", "24:01", nil},
		{"same time", true, "08:00", "08:00", nil},
		{"invalid weekday", true, "08:00", "20:00", []int{7}},
		{"disabled", false, "08:00", "08:00", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			terms := models.PeakTerms{Enabled: tc.enabled, Periods: []models.PeakPeriod{
				{Start: tc.start, End: tc.end, Days: tc.days, Multiplier: 2},
			}}
			fields := map[string]any{"model_id": 1, "provider_id": 2, "provider_name": "changed", "weight": 7, "peak": terms}
			checkAPI(t, PreviewPeakTerms, http.MethodPost, previewPath, terms, 400, nil)
			t.Run("POST", func(t *testing.T) {
				postAssociation(t, fields, 400, nil)
				var count int64
				requireNoError(t, models.DB.Model(&models.ModelWithProvider{}).Count(&count).Error)
				if count != 1 {
					t.Fatalf("拒绝创建后应只有原关联，实得 %d 条", count)
				}
			})
			t.Run("PUT", func(t *testing.T) {
				row := updateAssociation(t, seed.ID, fields, 400)
				requireAssociationPeak(t, row, "original", 0.25)
				if row.Weight != 1 {
					t.Fatalf("拒绝更新后权重变为 %d", row.Weight)
				}
			})
		})
	}
}

func TestModelProviderPeakCompatibility(t *testing.T) {
	setupPeakHandlerDB(t)
	created := createAssociation(t, map[string]any{"model_id": 1, "provider_id": 2, "provider_name": "plain", "peak": nil})
	if storedAssociation(t, created.ID).Peak != nil {
		t.Fatal("创建时 peak 为 null 不应生成条款")
	}

	legacy := models.PeakTerms{Enabled: true, Periods: []models.PeakPeriod{
		{Start: "08:00", End: "08:00", Multiplier: 2},
	}}
	overnight := models.PeakTerms{Enabled: true, Periods: []models.PeakPeriod{
		{Start: "22:00", End: "06:00", Multiplier: 0.5},
	}}
	for _, replacement := range []*models.PeakTerms{nil, &overnight} {
		seed := models.ModelWithProvider{ModelID: 1, ProviderID: 2, Weight: 3, Peak: &legacy}
		insertFixture(t, &seed)
		row := updateAssociation(t, seed.ID, map[string]any{"peak": replacement}, http.StatusOK)
		checkHandlerValue(t, "替换旧峰谷条款", row.Peak, replacement)
		checkHandlerValue(t, "省略权重", row.Weight, 3)
	}
}

func TestCreateModelProviderKeepsPeakTerms(t *testing.T) {
	setupPeakHandlerDB(t)

	created := createAssociation(t, associationPeakBody("gpt-4o", 0.25))
	requireAssociationPeak(t, storedAssociation(t, created.ID), "gpt-4o", 0.25)
}

func TestUpdateModelProviderKeepsPeakTerms(t *testing.T) {
	setupPeakHandlerDB(t)

	seed := models.ModelWithProvider{ModelID: 1, ProviderID: 2, ProviderModel: "gpt-4o"}
	insertFixture(t, &seed)
	row := updateAssociation(t, seed.ID, associationPeakBody("gpt-4o-mini", 1.5), http.StatusOK)
	requireAssociationPeak(t, row, "gpt-4o-mini", 1.5)
}

func TestUpdateModelProviderClearsPeakTerms(t *testing.T) {
	setupPeakHandlerDB(t)
	for _, fields := range []map[string]any{{"weight": 1}, {"peak": nil}} {
		seed := models.ModelWithProvider{
			ModelID: 1, ProviderID: 2, ProviderModel: "gpt-4o", Weight: 2,
			Peak: &models.PeakTerms{Enabled: true, Periods: []models.PeakPeriod{
				{Name: "夜间", Start: "00:30", End: "08:30", Multiplier: 0.25},
			}},
		}
		insertFixture(t, &seed)
		row := updateAssociation(t, seed.ID, fields, http.StatusOK)
		if row.Peak != nil {
			t.Fatalf("更新 %v 后仍保留旧条款：%+v", fields, row.Peak)
		}
	}
}

package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/atopos31/llmio/consts"
	"github.com/atopos31/llmio/middleware"
	"github.com/atopos31/llmio/models"
	"github.com/atopos31/llmio/privacy"
	"github.com/atopos31/llmio/service"
	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
)

func TestPrivacyProxyBindingAndRedirect(t *testing.T) {
	var proxyCalls, direct atomic.Int32
	trap := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { direct.Add(1); w.WriteHeader(500) }))
	defer trap.Close()
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		proxyCalls.Add(1)
		b, _ := io.ReadAll(r.Body)
		if !strings.HasPrefix(r.RequestURI, trap.URL+"/") || !bytes.Contains(b, []byte(privacy.Prefix)) {
			t.Errorf("unexpected proxy target or body: %s %s", r.RequestURI, b)
		}
		capture := fmt.Sprint(r.URL, r.Header, string(b))
		if strings.Contains(capture, sampleAddress) || strings.Contains(capture, "caller-secret") {
			t.Error("caller data at proxy")
		}
		http.Redirect(w, r, trap.URL+"/other", 302)
	}))
	defer proxy.Close()
	cfg := setupPrivacy(t, trap.URL)
	var provider models.Provider
	if err := models.DB.First(&provider).Error; err != nil {
		t.Fatal(err)
	}
	if err := models.DB.Model(&provider).Update("proxy", proxy.URL).Error; err != nil {
		t.Fatal(err)
	}
	dest, err := service.PrivacyDestinations(models.DB)
	if err != nil || len(dest) != 1 || dest[0].ProxyHash == "" {
		t.Fatal("missing proxy binding")
	}
	dest[0].Domain = "bound"
	cfg.Destinations = dest
	cfg.Policies[0].Domains = []string{"bound"}
	publish(t, cfg)
	w := gatewayRequest(ChatCompletionsHandler, sampleChat)
	if w.Code < 400 || proxyCalls.Load() != 1 || direct.Load() != 0 {
		t.Fatalf("status=%d proxy=%d direct=%d", w.Code, proxyCalls.Load(), direct.Load())
	}
	if err := models.DB.Model(&provider).Update("proxy", "").Error; err != nil {
		t.Fatal(err)
	}
	service.InvalidateModelRouteCache()
	w = gatewayRequest(ChatCompletionsHandler, sampleChat)
	if w.Code != 503 || direct.Load() != 0 || proxyCalls.Load() != 1 {
		t.Fatal("sent after proxy change", w.Code)
	}
}

func TestPrivacyLegacyDetectorsDoNotAffectDispatch(t *testing.T) {
	const legacy = "confidential-omega project-4821 sk-example-0123456789 password is synthetic"
	body := fmt.Sprintf(exitMessages, legacy+" "+sampleAddress)
	path := filepath.Join(t.TempDir(), "detector")
	socket, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	defer socket.Close()
	t.Setenv("LLMIO_PRIVACY_SOCKET", path)
	var calls atomic.Int32
	worker := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		io.Copy(io.Discard, r.Body)
		c, _, err := w.(http.Hijacker).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		c.Close()
	})}
	go worker.Serve(socket)
	defer worker.Close()
	var sent atomic.Int32
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sent.Add(1)
		raw, _ := io.ReadAll(r.Body)
		if bytes.Contains(raw, []byte(sampleAddress)) || !strings.HasPrefix(gjson.GetBytes(raw, "messages.0.content").Str, legacy+" "+privacy.Prefix) {
			t.Error("expected only the parsed mailbox to be masked")
		}
		io.WriteString(w, `{"choices":[{"message":{"content":"ok"}}]}`)
	}))
	defer up.Close()
	cfg := setupPrivacy(t, up.URL)
	cfg.Policies[0].Rules = []privacy.Rule{{Kind: "PROJECT", Word: "confidential-omega"}, {Kind: "CASE", Pattern: `project-[0-9]+`}}
	cfg.Policies[0].Actions = map[string]privacy.Action{"PROJECT": {Action: "block"}, "CASE": {Action: "block"}}
	cfg.Policies[0].NER = "required"
	publish(t, cfg)
	w := gatewayRequest(ChatCompletionsHandler, body)
	if w.Code != 200 || sent.Load() != 1 || calls.Load() != 0 {
		t.Fatal("legacy required NER affected dispatch", w.Code)
	}
	cfg.Policies[0].NER = "optional"
	cfg.Policies[0].Retention = "sanitized"
	publish(t, cfg)
	w = gatewayRequest(ChatCompletionsHandler, body)
	if w.Code != 200 || sent.Load() != 2 || calls.Load() != 0 {
		t.Fatal("optional NER", w.Code)
	}
	waitFor(t, "optional processing", func() bool { return len(service.RunningLogs()) == 0 })
	flushAsyncLogs(t)
	var event models.PrivacyEvent
	if err := models.DB.Where("trace = ?", w.Header().Get("X-LLMIO-Trace")).First(&event).Error; err != nil || event.Partial || event.Masked != 1 || gjson.Get(event.Counts, "EMAIL").Int() != 1 {
		t.Fatal("unexpected parsed audit", err)
	}
	var rows []models.ChatIO
	if err := models.DB.Find(&rows).Error; err != nil || len(rows) != 1 {
		t.Fatal("missing sanitized projection", err)
	}
	for _, raw := range []string{"confidential-omega", "project-4821", "sk-example-0123456789", sampleAddress, privacy.Prefix} {
		if bytes.Contains(rows[0].Input, []byte(raw)) {
			t.Error("sensitive data in stored projection")
		}
	}
}

func TestPrivacyPlaintextFallback(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		tag := gjson.GetBytes(raw, "messages.0.content").Str
		fmt.Fprintf(w, `{"choices":[{"message":{"content":"%s secret@example.org"}}]}`, tag)
	}))
	defer up.Close()
	cfg := setupPrivacy(t, up.URL)
	cfg.Policies[0].Retention = "sanitized"
	publish(t, cfg)
	if err := service.SaveLogCompressPolicy(t.Context(), &models.LogCompressPolicy{Enabled: true}); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := service.SaveLogCompressPolicy(t.Context(), service.DefaultLogCompressPolicy()); err != nil {
			t.Error(err)
		}
	}()
	w := gatewayRequest(ChatCompletionsHandler, sampleChat)
	if w.Code != 200 || !strings.Contains(w.Body.String(), sampleAddress) {
		t.Fatalf("client %d", w.Code)
	}
	waitFor(t, "plain log", func() bool { return len(service.RunningLogs()) == 0 })
	flushAsyncLogs(t)
	var kind, text string
	if err := models.DB.Raw("SELECT typeof(input),input FROM chat_ios").Row().Scan(&kind, &text); err != nil || kind != "text" || strings.Contains(text, "@") || !strings.Contains(text, "[REDACTED]") {
		t.Fatalf("plaintext input: %s %s %v", kind, text, err)
	}
	var row models.ChatIO
	if err := models.DB.First(&row).Error; err != nil || strings.Contains(row.OfString, "@") || strings.Count(row.OfString, "[REDACTED]") != 2 {
		t.Fatalf("output: %v %s", err, row.OfString)
	}
}

func TestPrivacyTruncatedStream(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		tag := gjson.GetBytes(raw, "messages.0.content").Str
		if len(tag) < 10 {
			t.Error("missing marker")
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprintf(w, "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"ok%s\"}}]}\n\n", tag[:10])
		w.(http.Flusher).Flush()
		io.WriteString(w, `data: {"choices":[{"delta":{"content":"alice@company.cn`)
	}))
	defer up.Close()
	publish(t, setupPrivacy(t, up.URL))
	w := gatewayRequest(ChatCompletionsHandler, strings.Replace(sampleChat, `"model"`, `"stream":true,"model"`, 1))
	if !strings.Contains(w.Body.String(), "ok") || strings.Contains(w.Body.String(), "alice") || strings.Contains(w.Body.String(), privacy.Prefix) {
		t.Fatalf("partial event exposed: %s", w.Body.String())
	}
	flushAsyncLogs(t)
	var event models.PrivacyEvent
	if err := models.DB.First(&event).Error; err != nil || event.Outcome != "stream_failed" {
		t.Fatalf("expected failed stream %s %v", event.Outcome, err)
	}
}

func TestPrivacySlowReaderCancel(t *testing.T) {
	stopped := make(chan struct{})
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer close(stopped)
		raw, _ := io.ReadAll(r.Body)
		tag := gjson.GetBytes(raw, "messages.0.content").Str
		w.Header().Set("Content-Type", "text/event-stream")
		for r.Context().Err() == nil {
			if _, err := fmt.Fprintf(w, "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"%s%s\"}}]}\n\n", tag, strings.Repeat("x", 8192)); err != nil {
				return
			}
			w.(http.Flusher).Flush()
		}
	}))
	defer up.Close()
	publish(t, setupPrivacy(t, up.URL))
	r := gin.New()
	r.POST("/", func(c *gin.Context) {
		c.Request = c.Request.WithContext(context.WithValue(c.Request.Context(), consts.ContextKeyAllowAllModel, true))
		ChatCompletionsHandler(c)
	})
	gw := httptest.NewServer(r)
	defer gw.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, "POST", gw.URL, strings.NewReader(strings.Replace(sampleChat, `"model"`, `"stream":true,"model"`, 1)))
	res, err := gw.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	b := make([]byte, 160)
	if _, err := io.ReadFull(res.Body, b); err != nil || !bytes.Contains(b, []byte(sampleAddress)) {
		t.Fatalf("stream: %v %s", err, b)
	}
	running, _ := json.Marshal(service.RunningLogs())
	if bytes.Contains(running, []byte(sampleAddress)) || bytes.Contains(running, []byte(privacy.Prefix)) {
		t.Fatal("exposed inflight data")
	}
	cancel()
	res.Body.Close()
	select {
	case <-stopped:
	case <-time.After(5 * time.Second):
		t.Fatal("upstream not canceled")
	}
	waitFor(t, "lease release", func() bool {
		protectedTraffic.mu.Lock()
		defer protectedTraffic.mu.Unlock()
		return protectedTraffic.used == 0 && len(protectedTraffic.keys) == 0
	})
}

func TestPrivacyStatsRecentInspections(t *testing.T) {
	setupPrivacy(t, "http://localhost:1234")
	r := gin.New()
	RegisterPrivacy(r.Group("/api"), true)
	stats := func() gjson.Result {
		t.Helper()
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest("GET", "/api/privacy/stats", nil))
		if w.Code != 200 {
			t.Fatal(w.Code)
		}
		return gjson.Get(w.Body.String(), "data")
	}
	if s := stats(); s.Get("inspect_samples").Int() != 0 || s.Get("inspect_p99_us").Exists() {
		t.Fatalf("invented p99: %s", s.Raw)
	}
	now := time.Now()
	events := []models.PrivacyEvent{{Trace: "old", CreatedAt: now.AddDate(0, 0, -9), InspectUS: 900000}}
	for i := int64(1); i <= 100; i++ {
		events = append(events, models.PrivacyEvent{Trace: fmt.Sprint(i), CreatedAt: now, InspectUS: i})
	}
	if err := models.DB.CreateInBatches(events, 32).Error; err != nil {
		t.Fatal(err)
	}
	s := stats()
	for k, want := range map[string]int64{"checked": 100, "inspect_samples": 100, "inspect_p50_us": 50, "inspect_p95_us": 95, "inspect_p99_us": 99, "audit_lost": int64(service.AuditLost()), "log_queue_drops": int64(service.LogQueueDrops()), "log_write_failures": int64(service.LogWriteFailures())} {
		if !s.Get(k).Exists() || s.Get(k).Int() != want {
			t.Errorf("%s=%s want %d", k, s.Get(k), want)
		}
	}
}

func TestPrivacyAnalysis(t *testing.T) {
	setupPrivacy(t, "http://localhost:1234")
	r := gin.New()
	RegisterPrivacy(r.Group("/api"), true)
	get := func(path string) gjson.Result {
		t.Helper()
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest("GET", "/api/privacy/"+path, nil))
		if w.Code != 200 {
			t.Fatal(path, w.Code)
		}
		return gjson.Get(w.Body.String(), "data")
	}
	now := time.Now().Add(-time.Minute)
	rows := []models.PrivacyEvent{
		{Trace: "old", Model: "m", CreatedAt: now.AddDate(0, 0, -9), Counts: `{"SECRET":12}`},
		{Trace: "other", Model: "n", CreatedAt: now, InspectUS: 1300},
	}
	for i := range 101 {
		rows = append(rows, models.PrivacyEvent{Trace: fmt.Sprint(i), CreatedAt: now, Model: "m", ProviderID: 3, KeyID: 2, AssociationID: 4, Counts: "{}", InspectUS: 100})
	}
	rows[2].Counts = `{"SECRET":3,"EMAIL":1}`
	rows[2].InspectUS = 1000
	rows[2].Outcome = "privacy_blocked"
	rows[3].Counts = `{"EMAIL":3}`
	rows[3].InspectUS = 99
	if err := models.DB.CreateInBatches(rows, 32).Error; err != nil {
		t.Fatal(err)
	}
	for group, label := range map[string]string{"model": "m", "provider_id": "3", "key_id": "2", "association_id": "4"} {
		s := get("stats?model=m&group=" + group)
		if s.Get("ranking.0.label").String() != label {
			t.Fatal(s)
		}
		for k, want := range map[string]int64{"checked": 101, "sensitive": 2, "blocked": 1, "ranking.0.checked": 101, "kinds.0.hits": 4, "kinds.1.hits": 3, "fast": 1, "medium": 99, "slow": 1, "peak": 1000, "inspect_samples": 101} {
			if s.Get(k).Int() != want {
				t.Fatal(k, s)
			}
		}
	}
	if rank := get("stats?days=7&group=key_id&only=ranking"); rank.Get("0.checked").Int() != 101 || rank.Get("0.label").String() != "2" {
		t.Fatal(rank)
	}
	page := get("events?days=7&model=m")
	if page.Get("#").Int() != 100 || page.Get("99.trace").String() != "1" {
		t.Fatal("unstable order")
	}
	if tail := get("events?days=7&model=m&before=1"); tail.Get("#").Int() != 1 || tail.Get("0.trace").String() != "0" {
		t.Fatal(tail)
	}
	if s := get("stats?slow=1&model=m"); s.Get("checked").Int() != 1 || s.Get("inspect_p50_us").Int() != 1000 {
		t.Fatal(s)
	}
	if s := get("stats?days=30&model=m&group=model"); s.Get("checked").Int() != 102 || s.Get("daily.#").Int() != 31 {
		t.Fatal(s)
	}
}

func TestAuditRollupMatchesSQL(t *testing.T) {
	setupPrivacy(t, "http://localhost:1234")
	r := gin.New()
	RegisterPrivacy(r.Group("/api"), true)
	now := time.Now().Truncate(time.Hour).Add(-100 * time.Minute)
	write := func(id int, when time.Time) {
		t.Helper()
		ev := models.PrivacyEvent{Trace: fmt.Sprint(id), CreatedAt: when, Model: fmt.Sprint(id % 3), ProviderID: uint(id % 4), KeyID: uint(id % 31), AssociationID: uint(id % 25), Protocol: "test", Counts: `{"EMAIL":2,"SECRET":1}`, Partial: id%2 == 0, Masked: id % 7, Restored: id % 3, InspectUS: int64(id * 64)}
		if id%5 == 0 {
			ev.Outcome = "privacy_uninspectable"
		}
		if id%3 == 0 {
			ev.Counts = "null"
			ev.Outcome = "privacy_blocked"
		}
		if err := models.DB.Create(&ev).Error; err != nil {
			t.Fatal(err)
		}
	}
	get := func(q string) string {
		t.Helper()
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest("GET", "/api/privacy/stats?"+q, nil))
		if w.Code != 200 {
			t.Fatal(w.Code)
		}
		return gjson.Get(w.Body.String(), "data").Raw
	}
	compare := func(end time.Time) {
		t.Helper()
		for _, group := range []string{"model", "key_id", "association_id", "provider_id", ""} {
			q := "days=7&group=" + group + "&until=" + url.QueryEscape(end.Format(time.RFC3339Nano))
			// Every row has this protocol; an explicit filter forces the SQL path.
			a, b := get(q), get(q+"&protocol=test")
			if a != b {
				t.Fatalf("%s: rollup differs from SQL\n%s\n%s", group, a, b)
			}
		}
	}
	for i := range 36 {
		write(i, now.Add(-time.Minute))
	}
	write(41, now.AddDate(0, 0, -7))
	compare(now)
	compare(now.Add(time.Second))
	write(42, now.Add(-time.Second))
	write(43, now.Add(3*time.Minute))
	compare(now.Add(2 * time.Minute))
	compare(now.Add(4 * time.Minute))
	compare(now.Add(-time.Second))
	compare(now.Add(time.Hour))
	if err := models.DB.Where("created_at <= ?", now.Add(-time.Minute)).Delete(&models.PrivacyEvent{}).Error; err != nil {
		t.Fatal(err)
	}
	compare(now.Add(time.Hour))
	if err := models.DB.Where("1=1").Delete(&models.PrivacyEvent{}).Error; err != nil {
		t.Fatal(err)
	}
	compare(now.Add(time.Hour))
}

func TestPrivacyDetailsWithoutIO(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if !bytes.Contains(body, []byte(sampleAddress)) {
			t.Error("observe changed input")
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"choices":[{"message":{"content":"ok"}}],"usage":{"total_tokens":3}}`)
	}))
	defer up.Close()
	cfg := setupPrivacy(t, up.URL)
	cfg.Policies[0].Mode = "observe"
	cfg.Audit = privacy.AuditSettings{Level: "context"}
	publish(t, cfg)
	w := gatewayRequest(func(c *gin.Context) {
		c.Request = c.Request.WithContext(context.WithValue(c.Request.Context(), consts.ContextKeyAuthKeyIOLog, false))
		ChatCompletionsHandler(c)
	}, sampleChat)
	if w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	flushAsyncLogs(t)
	var n int64
	if err := models.DB.Model(&models.ChatIO{}).Count(&n).Error; err != nil || n != 0 {
		t.Fatal(err, n)
	}
	var ev models.PrivacyEvent
	if err := models.DB.First(&ev).Error; err != nil || bytes.Contains(ev.Details, []byte("alice")) || ev.Enforced {
		t.Fatal(err, ev)
	}
	r := gin.New()
	RegisterPrivacy(r.Group("/api"), true)
	get := func(q string) gjson.Result {
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest("GET", "/api/privacy/events"+q, nil))
		if w.Code != 200 || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatal(w.Code)
		}
		return gjson.Get(w.Body.String(), "data.0")
	}
	q := "?trace=" + ev.Trace
	if get("").Get("details").Exists() || get(q).Get("details.0.path").String() != "/messages/0/content" {
		t.Fatal(get(q))
	}
	mark := func(index int, value bool, code int) {
		t.Helper()
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest("PUT", fmt.Sprintf("/api/privacy/events/%s/feedback/%d", ev.Trace, index), strings.NewReader(fmt.Sprintf(`{"false_positive":%t}`, value))))
		if w.Code != code || bytes.Contains(w.Body.Bytes(), []byte("alice")) {
			t.Fatal(w.Code)
		}
	}
	mark(100, true, 400)
	mark(0, true, 200)
	if !get(q).Get("false_positives.0").Exists() || get("?feedback=1").Get("trace").String() != ev.Trace {
		t.Fatal("missing feedback")
	}
	mark(0, false, 200)
	if get("?feedback=1").Exists() {
		t.Fatal("feedback not removed")
	}
	mark(0, true, 200)
	if err := models.DB.Model(&ev).Update("details_until", time.Now().Add(-time.Minute)).Error; err != nil {
		t.Fatal(err)
	}
	mark(0, false, 404)
	if row := get(q); row.Get("false_positives").Exists() || row.Get("details").Exists() || !row.Get("counts").Exists() {
		t.Fatal(row)
	}
}

func TestPrivacyOriginal(t *testing.T) {
	cfg := setupPrivacy(t, "http://localhost:1234")
	cfg.Audit = privacy.AuditSettings{Level: "original", Context: 3, OriginalHours: 1}
	publish(t, cfg)
	p := service.PrivacyEngine().Match(42, "m-test")
	p.Trace = "original-test"
	raw := `{"messages":[{"role":"user","content":"这是邮箱 alice@example.org 请确认收到"},{"role":"user","content":"other@example.org"},{"role":"user","content":"third@example.org"}]}`
	out, err := p.Inspect(t.Context(), []byte(raw))
	if err != nil || bytes.Contains(out, []byte("alice")) {
		t.Fatal(err)
	}
	p.ReleaseInput()
	service.RecordPrivacy(p, "m-test", "openai", "ok", time.Millisecond)
	flushAsyncLogs(t)
	var ev models.PrivacyEvent
	if err = models.DB.First(&ev).Error; err != nil || ev.OriginalCount != 3 || len(ev.OriginalCipher) == 0 || bytes.Contains(ev.OriginalCipher, []byte("alice")) || bytes.Contains(ev.Details, []byte("alice")) {
		t.Fatal("expected ciphertext and masked metadata", err)
	}
	if ev.OriginalUntil.Sub(ev.CreatedAt) != time.Hour {
		t.Fatal(ev.OriginalUntil)
	}
	router := gin.New()
	RegisterPrivacy(router.Group("/api", middleware.Auth("admin-test")), true)
	get := func(path string, auth bool, code int) string {
		t.Helper()
		w := httptest.NewRecorder()
		req := httptest.NewRequest("GET", "/api/privacy/events"+path, nil)
		if auth {
			req.Header.Set("Authorization", "Bearer admin-test")
		}
		router.ServeHTTP(w, req)
		if w.Code != code || auth && w.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("%s: %d", path, w.Code)
		}
		return w.Body.String()
	}
	path := "/original-test/original/"
	for _, q := range []string{"", "?trace=original-test"} {
		if strings.Contains(get(q, true, 200), "alice") {
			t.Fatal("leaked original via event query")
		}
	}
	get(path+"0", false, 401)
	get(path+"3", true, 404)
	response := get(path+"0", true, 200)
	data := gjson.Get(response, "data")
	if data.Get("before").Str != "邮箱 " || data.Get("match").Str != "alice@example.org" || data.Get("after").Str != " 请确" || strings.Contains(response, "other@example.org") {
		t.Fatal("wrong snippet")
	}
	post := func(body string, auth bool, code int) string {
		t.Helper()
		w := httptest.NewRecorder()
		req := httptest.NewRequest("POST", "/api/privacy/events/original-test/originals", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		if auth {
			req.Header.Set("Authorization", "Bearer admin-test")
		}
		router.ServeHTTP(w, req)
		if w.Code != code || auth && w.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("batch: got %d (cache %q), want %d", w.Code, w.Header().Get("Cache-Control"), code)
		}
		if code != 200 && strings.Contains(w.Body.String(), "@example.org") {
			t.Fatal("partial originals returned on failure")
		}
		return w.Body.String()
	}
	const batch = `{"indices":[2,0]}`
	post(batch, false, 401)
	for _, body := range []string{
		``, `{}`, `{"indices":[]}`, `{"indices":[null]}`, `{"indices":[1,1]}`,
		`{"indices":[-1]}`, `{"indices":[100]}`, `{"indices":[0.5]}`, `{"indices":["0"]}`,
		`{"indices":[0],"extra":true}`, batch + `{}`, batch + strings.Repeat(" ", 4096),
		`{"indices":[` + strings.Repeat("0,", 100) + `1]}`,
	} {
		post(body, true, 400)
	}
	post(`{"indices":[0,99]}`, true, 404)
	selected := post(batch, true, 200)
	items := gjson.Get(selected, "data").Array()
	if len(items) != 2 || items[0].Get("match").Str != "third@example.org" || items[1].Raw != data.Raw || strings.Contains(selected, "other@example.org") {
		t.Fatal("wrong original selection or order")
	}
	if err = models.DB.Model(&ev).Update("details_until", time.Now().Add(-time.Minute)).Error; err != nil {
		t.Fatal(err)
	}
	post(batch, true, 404)
	if err = models.DB.Model(&ev).Update("details_until", time.Now().Add(time.Hour)).Error; err != nil {
		t.Fatal(err)
	}
	if err = models.DB.Model(&ev).Update("original_until", time.Now().Add(2*time.Hour)).Error; err != nil {
		t.Fatal(err)
	}
	get(path+"0", true, 503)
	post(batch, true, 503)
	if err = models.DB.Model(&ev).Update("original_until", time.Now().Add(-time.Minute)).Error; err != nil {
		t.Fatal(err)
	}
	get(path+"0", true, 404)
	post(batch, true, 404)
	masked := get("?trace=original-test", true, 200)
	if gjson.Get(masked, "data.0.original_count").Exists() || !gjson.Get(masked, "data.0.details.0").Exists() {
		t.Fatal("expiry failed")
	}
}

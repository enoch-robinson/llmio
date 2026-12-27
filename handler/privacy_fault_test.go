package handler

import (
	"bytes"
	"context"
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
	trap := privacyUpstream(t, func(w http.ResponseWriter, _ privacyRequest) { w.WriteHeader(500) })
	proxy := privacyUpstream(t, func(w http.ResponseWriter, r privacyRequest) {
		if !strings.HasPrefix(r.RequestURI, trap.URL+"/") || !strings.Contains(r.body, privacy.Prefix) {
			t.Error("unexpected proxy target or missing marker")
		}
		checkAbsent(t, "proxy URL, headers and body", fmt.Sprint(r.URL, r.Header, r.body), sampleAddress, "caller-secret")
		http.Redirect(w, r.Request, trap.URL+"/other", 302)
	})
	cfg := setupPrivacy(t, trap.URL)
	var provider models.Provider
	requireNoError(t, models.DB.First(&provider).Error)
	requireNoError(t, models.DB.Model(&provider).Update("proxy", proxy.URL).Error)
	dest, err := service.PrivacyDestinations(models.DB)
	if err != nil || len(dest) != 1 || dest[0].ProxyHash == "" {
		t.Fatal("missing proxy binding")
	}
	dest[0].Domain = "bound"
	cfg.Destinations = dest
	cfg.Policies[0].Domains = []string{"bound"}
	publish(t, cfg)
	w := gatewayRequest(ChatCompletionsHandler, sampleChat)
	if w.Code < 400 || proxy.calls.Load() != 1 || trap.calls.Load() != 0 {
		t.Fatalf("status=%d proxy=%d direct=%d", w.Code, proxy.calls.Load(), trap.calls.Load())
	}
	requireNoError(t, models.DB.Model(&provider).Update("proxy", "").Error)
	service.InvalidateModelRouteCache()
	w = gatewayRequest(ChatCompletionsHandler, sampleChat)
	if w.Code != 503 || trap.calls.Load() != 0 || proxy.calls.Load() != 1 {
		t.Fatal("sent after proxy change", w.Code)
	}
}

func TestPrivacyLegacyDetectorsDoNotAffectDispatch(t *testing.T) {
	const legacy = "confidential-omega project-4821 sk-example-0123456789 password is synthetic"
	body := fmt.Sprintf(exitMessages, legacy+" "+sampleAddress)
	path := filepath.Join(t.TempDir(), "detector")
	socket, err := net.Listen("unix", path)
	requireNoError(t, err)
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
	up := privacyUpstream(t, func(w http.ResponseWriter, r privacyRequest) {
		if strings.Contains(r.body, sampleAddress) || !strings.HasPrefix(r.get(chatProtocol.inputPath).Str, legacy+" "+privacy.Prefix) {
			t.Error("expected only the parsed mailbox to be masked")
		}
		io.WriteString(w, `{"choices":[{"message":{"content":"ok"}}]}`)
	})
	cfg := setupPrivacy(t, up.URL)
	cfg.Policies[0].Rules = []privacy.Rule{{Kind: "PROJECT", Word: "confidential-omega"}, {Kind: "CASE", Pattern: `project-[0-9]+`}}
	cfg.Policies[0].Actions = map[string]privacy.Action{"PROJECT": {Action: "block"}, "CASE": {Action: "block"}}
	send := func(ner string, sent int32) *httptest.ResponseRecorder {
		t.Helper()
		cfg.Policies[0].NER = ner
		publish(t, cfg)
		w := gatewayRequest(ChatCompletionsHandler, body)
		checkGateway(t, ner, w, 200, "")
		checkCalls(t, ner, sent, up)
		if calls.Load() != 0 {
			t.Fatalf("%s: unexpected detector call", ner)
		}
		return w
	}
	send("required", 1)
	cfg.Policies[0].Retention = "sanitized"
	w := send("optional", 2)
	waitRelayLogs(t)
	event := relayAudit(t, w.Header().Get("X-LLMIO-Trace"))
	if event.Partial || event.Masked != 1 || gjson.Get(event.Counts, "EMAIL").Int() != 1 {
		t.Fatal("unexpected parsed audit")
	}
	row := privacyRows[models.ChatIO](t, models.DB, 1)[0]
	checkAbsent(t, "stored input", string(row.Input), "confidential-omega", "project-4821", "sk-example-0123456789", sampleAddress, privacy.Prefix)
}

func TestPrivacyPlaintextFallback(t *testing.T) {
	cfg := storedChat(t, `{"choices":[{"message":{"content":"%s secret@example.org"}}]}`)
	publish(t, cfg)
	requireNoError(t, service.SaveLogCompressPolicy(t.Context(), &models.LogCompressPolicy{Enabled: true}))
	defer func() {
		if err := service.SaveLogCompressPolicy(t.Context(), service.DefaultLogCompressPolicy()); err != nil {
			t.Error(err)
		}
	}()
	row := checkStoredChat(t, "plaintext fallback")
	var kind, text string
	if err := models.DB.Raw("SELECT typeof(input),input FROM chat_ios WHERE log_id = ?", row.LogId).Row().Scan(&kind, &text); err != nil || kind != "text" || strings.Contains(text, "@") || !strings.Contains(text, "[REDACTED]") {
		t.Fatalf("unsafe fallback input: storage=%s read error=%v", kind, err)
	}
	if strings.Contains(row.OfString, "@") || strings.Count(row.OfString, "[REDACTED]") != 2 {
		t.Fatal("expected two output redactions")
	}
}

func TestPrivacyTruncatedStream(t *testing.T) {
	w := sampleStream(t, func(w http.ResponseWriter, tag string) {
		if len(tag) < 10 {
			t.Error("missing marker")
			return
		}
		writeFrame(w, fmt.Sprintf("data: "+chatProtocol.delta+"\n\n", "ok"+tag[:10]))
		io.WriteString(w, `data: {"choices":[{"delta":{"content":"alice@company.cn`)
	})
	checkGateway(t, "truncated stream", w, 200, "ok", "alice", privacy.Prefix)
	flushAsyncLogs(t)
	var event models.PrivacyEvent
	if err := models.DB.First(&event).Error; err != nil || event.Outcome != "stream_failed" {
		t.Fatalf("expected stream_failed audit: err=%v", err)
	}
}

func TestPrivacySlowReaderCancel(t *testing.T) {
	stopped := make(chan struct{})
	up := privacyUpstream(t, func(w http.ResponseWriter, r privacyRequest) {
		writeSlowStream(w, r, r.get(chatProtocol.inputPath).Str, stopped)
	})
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
	res := readSlowStream(t, ctx, gw, "", sampleAddress, sampleAddress)
	defer res.Body.Close()
	checkAbsent(t, "inflight", relayJSON(t, service.RunningLogs()), sampleAddress, privacy.Prefix)
	cancel()
	res.Body.Close()
	select {
	case <-stopped:
	case <-time.After(5 * time.Second):
		t.Fatal("upstream not canceled")
	}
	waitPrivacyRelease(t)
}

func privacyData(t *testing.T, router http.Handler, path string) gjson.Result {
	t.Helper()
	req := httptest.NewRequest("GET", "/api/privacy/"+path, nil)
	w := serveRequest(router, req)
	if w.Code != 200 || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("%s: HTTP %d, Cache-Control %q", path, w.Code, w.Header().Get("Cache-Control"))
	}
	return gjson.GetBytes(w.Body.Bytes(), "data")
}

func TestPrivacyStatsRecentInspections(t *testing.T) {
	setupPrivacy(t, "http://localhost:1234")
	r := privacyRouter()
	if s := privacyData(t, r, "stats"); s.Get("inspect_samples").Int() != 0 || s.Get("inspect_p99_us").Exists() {
		t.Fatal("unexpected samples or p99 for an empty history")
	}
	now := time.Now()
	events := []models.PrivacyEvent{{Trace: "old", CreatedAt: now.AddDate(0, 0, -9), InspectUS: 900000}}
	for i := int64(1); i <= 100; i++ {
		events = append(events, models.PrivacyEvent{Trace: fmt.Sprint(i), CreatedAt: now, InspectUS: i})
	}
	requireNoError(t, models.DB.CreateInBatches(events, 32).Error)
	s := privacyData(t, r, "stats")
	for k, want := range map[string]int64{"checked": 100, "inspect_samples": 100, "inspect_p50_us": 50, "inspect_p95_us": 95, "inspect_p99_us": 99, "audit_lost": int64(service.AuditLost()), "log_queue_drops": int64(service.LogQueueDrops()), "log_write_failures": int64(service.LogWriteFailures())} {
		if !s.Get(k).Exists() || s.Get(k).Int() != want {
			t.Errorf("%s=%s want %d", k, s.Get(k), want)
		}
	}
}

func TestPrivacyAnalysis(t *testing.T) {
	setupPrivacy(t, "http://localhost:1234")
	r := privacyRouter()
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
	requireNoError(t, models.DB.CreateInBatches(rows, 32).Error)
	for group, label := range map[string]string{"model": "m", "provider_id": "3", "key_id": "2", "association_id": "4"} {
		s := privacyData(t, r, "stats?model=m&group="+group)
		if s.Get("ranking.0.label").String() != label {
			t.Fatalf("unexpected ranking label for %s", group)
		}
		for k, want := range map[string]int64{"checked": 101, "sensitive": 2, "blocked": 1, "ranking.0.checked": 101, "kinds.0.hits": 4, "kinds.1.hits": 3, "fast": 1, "medium": 99, "slow": 1, "peak": 1000, "inspect_samples": 101} {
			if s.Get(k).Int() != want {
				t.Fatalf("%s: %s=%d, want %d", group, k, s.Get(k).Int(), want)
			}
		}
	}
	if rank := privacyData(t, r, "stats?days=7&group=key_id&only=ranking"); rank.Get("0.checked").Int() != 101 || rank.Get("0.label").String() != "2" {
		t.Fatal("incorrect 7-day key ranking")
	}
	page := privacyData(t, r, "events?days=7&model=m")
	if page.Get("#").Int() != 100 || page.Get("99.trace").String() != "1" {
		t.Fatal("unstable order")
	}
	if tail := privacyData(t, r, "events?days=7&model=m&before=1"); tail.Get("#").Int() != 1 || tail.Get("0.trace").String() != "0" {
		t.Fatal("unexpected tail size or last trace")
	}
	if s := privacyData(t, r, "stats?slow=1&model=m"); s.Get("checked").Int() != 1 || s.Get("inspect_p50_us").Int() != 1000 {
		t.Fatal("unexpected slow count or latency median")
	}
	if s := privacyData(t, r, "stats?days=30&model=m&group=model"); s.Get("checked").Int() != 102 || s.Get("daily.#").Int() != 31 {
		t.Fatal("unexpected 30-day count or daily buckets")
	}
}

func TestAuditRollupMatchesSQL(t *testing.T) {
	setupPrivacy(t, "http://localhost:1234")
	r := privacyRouter()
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
		requireNoError(t, models.DB.Create(&ev).Error)
	}
	get := func(q string) string {
		t.Helper()
		return privacyData(t, r, "stats?"+q).Raw
	}
	compare := func(end time.Time) {
		t.Helper()
		for _, group := range []string{"model", "key_id", "association_id", "provider_id", ""} {
			q := "days=7&group=" + group + "&until=" + url.QueryEscape(end.Format(time.RFC3339Nano))
			// Every row has this protocol; an explicit filter forces the SQL path.
			a, b := get(q), get(q+"&protocol=test")
			if a != b {
				t.Fatalf("%s until %s: rollup differs from SQL (%d vs %d bytes)", group, end, len(a), len(b))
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
	requireNoError(t, models.DB.Where("created_at <= ?", now.Add(-time.Minute)).Delete(&models.PrivacyEvent{}).Error)
	compare(now.Add(time.Hour))
	requireNoError(t, models.DB.Where("1=1").Delete(&models.PrivacyEvent{}).Error)
	compare(now.Add(time.Hour))
}

func TestPrivacyDetailsWithoutIO(t *testing.T) {
	up := privacyUpstream(t, func(w http.ResponseWriter, r privacyRequest) {
		if !strings.Contains(r.body, sampleAddress) {
			t.Error("observe changed input")
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"choices":[{"message":{"content":"ok"}}],"usage":{"total_tokens":3}}`)
	})
	cfg := setupPrivacy(t, up.URL)
	cfg.Policies[0].Mode = "observe"
	cfg.Audit = privacy.AuditSettings{Level: "context"}
	publish(t, cfg)
	w := gatewayRequest(func(c *gin.Context) {
		c.Request = c.Request.WithContext(context.WithValue(c.Request.Context(), consts.ContextKeyAuthKeyIOLog, false))
		ChatCompletionsHandler(c)
	}, sampleChat)
	checkGateway(t, "observe without IO", w, 200, "")
	waitRelayLogs(t)
	trace := w.Header().Get("X-LLMIO-Trace")
	checkPrivacyChatLog(t, trace, false)
	checkNoRows(t, &models.ChatIO{})
	ev := relayAudit(t, trace)
	if bytes.Contains(ev.Details, []byte("alice")) || ev.Enforced {
		t.Fatal("unsafe or enforced observe audit")
	}
	r := privacyRouter()
	get := func(q string) gjson.Result {
		t.Helper()
		return privacyData(t, r, "events"+q).Get("0")
	}
	q := "?trace=" + ev.Trace
	if get("").Get("details").Exists() || get(q).Get("details.0.path").String() != "/messages/0/content" {
		t.Fatal("details should only be available by trace at the inspected path")
	}
	mark := func(index int, value bool, code int) {
		t.Helper()
		w := serveRequest(r, httptest.NewRequest("PUT", fmt.Sprintf("/api/privacy/events/%s/feedback/%d", ev.Trace, index), strings.NewReader(fmt.Sprintf(`{"false_positive":%t}`, value))))
		checkGateway(t, fmt.Sprintf("feedback index=%d value=%t", index, value), w, code, "", "alice")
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
	requireNoError(t, models.DB.Model(&ev).Update("details_until", time.Now().Add(-time.Minute)).Error)
	mark(0, false, 404)
	if row := get(q); row.Get("false_positives").Exists() || row.Get("details").Exists() || !row.Get("counts").Exists() {
		t.Fatal("expired details or feedback visible, or counts missing")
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
	router := privacyRouter(middleware.Auth("admin-test"))
	request := func(req *http.Request, auth bool, code int) string {
		t.Helper()
		if auth {
			req.Header.Set("Authorization", "Bearer admin-test")
		}
		w := serveRequest(router, req)
		if w.Code != code || auth && w.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("%s %s auth=%t: got %d (cache %q), want %d", req.Method, req.RequestURI, auth, w.Code, w.Header().Get("Cache-Control"), code)
		}
		return w.Body.String()
	}
	get := func(path string, auth bool, code int) string {
		t.Helper()
		return request(httptest.NewRequest("GET", "/api/privacy/events"+path, nil), auth, code)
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
		req := jsonRequest(t, "POST", "/api/privacy/events/original-test/originals", []byte(body))
		response := request(req, auth, code)
		if code != 200 && strings.Contains(response, "@example.org") {
			t.Fatal("partial originals returned on failure")
		}
		return response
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
	requireNoError(t, models.DB.Model(&ev).Update("details_until", time.Now().Add(-time.Minute)).Error)
	post(batch, true, 404)
	requireNoError(t, models.DB.Model(&ev).Update("details_until", time.Now().Add(time.Hour)).Error)
	requireNoError(t, models.DB.Model(&ev).Update("original_until", time.Now().Add(2*time.Hour)).Error)
	get(path+"0", true, 503)
	post(batch, true, 503)
	requireNoError(t, models.DB.Model(&ev).Update("original_until", time.Now().Add(-time.Minute)).Error)
	get(path+"0", true, 404)
	post(batch, true, 404)
	masked := get("?trace=original-test", true, 200)
	if gjson.Get(masked, "data.0.original_count").Exists() || !gjson.Get(masked, "data.0.details.0").Exists() {
		t.Fatal("expiry failed")
	}
}

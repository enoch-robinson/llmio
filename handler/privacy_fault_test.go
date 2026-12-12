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
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/atopos31/llmio/consts"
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

func TestPrivacyWorkerDisconnect(t *testing.T) {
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
		if bytes.Contains(raw, []byte(sampleAddress)) {
			t.Error("rule check bypassed")
		}
		io.WriteString(w, `{"choices":[{"message":{"content":"ok"}}]}`)
	}))
	defer up.Close()
	cfg := setupPrivacy(t, up.URL)
	cfg.Policies[0].NER = "required"
	publish(t, cfg)
	w := gatewayRequest(ChatCompletionsHandler, sampleChat)
	if w.Code != 503 || sent.Load() != 0 || calls.Load() == 0 {
		t.Fatal("required NER did not fail closed", w.Code)
	}
	cfg.Policies[0].NER = "optional"
	cfg.Policies[0].Retention = "sanitized"
	publish(t, cfg)
	w = gatewayRequest(ChatCompletionsHandler, sampleChat)
	if w.Code != 200 || sent.Load() != 1 {
		t.Fatal("optional NER", w.Code)
	}
	waitFor(t, "optional processing", func() bool { return len(service.RunningLogs()) == 0 })
	flushAsyncLogs(t)
	var event models.PrivacyEvent
	var rows int64
	if err := models.DB.Where("trace = ?", w.Header().Get("X-LLMIO-Trace")).First(&event).Error; err != nil || !event.Partial {
		t.Fatal("partial missing", err)
	}
	if err := models.DB.Model(&models.ChatIO{}).Count(&rows).Error; err != nil || rows != 0 {
		t.Fatal("stored incomplete projection", err)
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

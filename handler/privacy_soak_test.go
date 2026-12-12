//go:build linux && privacysoak

package handler

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/atopos31/llmio/consts"
	"github.com/atopos31/llmio/models"
	"github.com/atopos31/llmio/service"
	"github.com/gin-gonic/gin"
)

// This file also runs against the unmodified baseline. Only the setup hook
// varies between builds. Use one fresh test process and database per phase.
func TestGatewaySoak(t *testing.T) {
	mode := os.Getenv("LLMIO_SOAK_MODE")
	if mode == "" {
		t.Skip("run via tools/privacy/soak.py")
	}
	readNumber := func(key string, min, max int) int {
		n, err := strconv.Atoi(os.Getenv("LLMIO_SOAK_" + key))
		if err != nil || n < min || n > max {
			t.Fatal("invalid", key)
		}
		return n
	}
	workers := readNumber("WORKERS", 1, 128)
	warm := time.Duration(readNumber("WARM", 1, 60)) * time.Second
	period := time.Duration(readNumber("SECONDS", 1, 600)) * time.Second
	rate := readNumber("RATE", 0, 1000000)
	ctx := context.WithValue(t.Context(), consts.ContextKeyAllowAllModel, true)
	var upstream atomic.Int64
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, err := io.Copy(io.Discard, r.Body); err != nil {
			w.WriteHeader(400)
			return
		}
		upstream.Add(1)
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"choices":[{"message":{"content":"ok"}}],"usage":{"total_tokens":3}}`)
	}))
	defer up.Close()
	models.Init(ctx, filepath.Join(t.TempDir(), "soak.db"))
	db, err := models.DB.DB()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	p := models.Provider{Name: "stub", Type: "openai", Config: `{"base_url":"` + up.URL + `","api_key":"test"}`}
	m := models.Model{Name: "model", MaxRetry: 1, TimeOut: 10}
	for _, v := range []any{&p, &m} {
		if err := models.DB.Create(v).Error; err != nil {
			t.Fatal(err)
		}
	}
	link := models.ModelWithProvider{ModelID: m.ID, ProviderID: p.ID, ProviderModel: "test", Weight: 1, Status: new(true)}
	if err := models.DB.Create(&link).Error; err != nil {
		t.Fatal(err)
	}
	service.InvalidateModelRouteCache()
	configureSoak(t, mode)
	engine := gin.New()
	engine.POST("/v1/chat/completions", ChatCompletionsHandler)
	plain := []byte(`{"model":"model","messages":[{"role":"user","content":"`)
	plain = append(plain, bytes.Repeat([]byte("the quick brown fox jumped over the lazy dog. "), 180)...)
	plain = append(plain[:8192-4], `"}]}`...)
	hit := bytes.Replace(plain, []byte("brown fox jumpe"), []byte("demo@company.cn"), 1)
	if len(hit) != 8192 || bytes.Equal(hit, plain) {
		t.Fatal("corpus")
	}
	var seq, fail atomic.Int64
	var usage0, usage1 syscall.Rusage
	var mem0, mem1 runtime.MemStats
	// Preallocate exact latency storage for up to four million requests.
	samples := make([][]int64, workers)
	for i := range samples {
		samples[i] = make([]int64, 0, 1+4000000/workers)
	}
	var wg sync.WaitGroup
	var calls atomic.Int64
	start := time.Now().Add(warm)
	end := start.Add(period)
	var schedule atomic.Int64
	for i := range workers {
		wg.Go(func() {
			for {
				at := time.Now()
				if !at.Before(end) && rate == 0 {
					return
				}
				measured := !at.Before(start)
				if measured && rate > 0 {
					at = start.Add(time.Duration((schedule.Add(1) - 1) * int64(time.Second) / int64(rate)))
					if !at.Before(end) {
						return
					}
					time.Sleep(time.Until(at))
				}
				raw := plain
				if seq.Add(1)%10 == 0 {
					raw = hit
				}
				w := httptest.NewRecorder()
				engine.ServeHTTP(w, httptest.NewRequestWithContext(ctx, "POST", "/v1/chat/completions", bytes.NewReader(raw)))
				if w.Code != 200 {
					fail.Add(1)
				}
				if measured {
					elapsed := time.Since(at).Microseconds()
					s := samples[i]
					if len(s) == cap(s) {
						fail.Add(1)
						return
					}
					samples[i] = append(s, elapsed)
					calls.Add(1)
				}
			}
		})
	}
	time.Sleep(time.Until(start))
	runtime.ReadMemStats(&mem0)
	if err := syscall.Getrusage(syscall.RUSAGE_SELF, &usage0); err != nil {
		t.Fatal(err)
	}
	wg.Wait()
	elapsed := time.Since(start)
	runtime.ReadMemStats(&mem1)
	if err := syscall.Getrusage(syscall.RUSAGE_SELF, &usage1); err != nil {
		t.Fatal(err)
	}
	// Wait on the writer's pending counter first. RunningLogs snapshots all
	// inflight records and can otherwise copy several MiB every 10 ms during
	// a checkpoint. A late usage consumer may still need one more flush.
	drainStart := time.Now()
	deadline, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	drained := false
	for deadline.Err() == nil {
		if err := service.FlushLogWriter(deadline); err != nil {
			break
		}
		if len(service.RunningLogs()) == 0 {
			drained = true
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	drainTime := time.Since(drainStart)
	// Retain the original 60 s failure threshold, but still emit the phase
	// and its persistence evidence so the remaining comparisons can run.
	if !drained || drainTime > time.Minute {
		t.Errorf("writer drain exceeded 60s: %s (complete=%t)", drainTime, drained)
	}
	count := func(table string) int64 {
		var n int64
		if err := models.DB.Table(table).Count(&n).Error; err != nil {
			t.Fatal(err)
		}
		return n
	}
	logs := count("chat_logs")
	var tokens int64
	if err := models.DB.Raw("SELECT COALESCE(SUM(total_tokens),0) FROM chat_logs").Row().Scan(&tokens); err != nil {
		t.Fatal(err)
	}
	var audits int64
	if mode == "enforce" {
		audits = count("privacy_events")
	}
	n := calls.Load()
	if n == 0 {
		t.Fatal("no timed requests")
	}
	latency := make([]int64, 0, n)
	for _, s := range samples {
		latency = append(latency, s...)
	}
	slices.Sort(latency)
	cpu := usage1.Utime.Nano() + usage1.Stime.Nano() - usage0.Utime.Nano() - usage0.Stime.Nano()
	result := map[string]any{
		"mode": mode, "workers": workers, "procs": runtime.GOMAXPROCS(0), "warm_s": warm.Seconds(), "duration_s": elapsed.Seconds(), "drain_s": drainTime.Seconds(), "drained": drained, "offered": rate,
		"n": n, "total": seq.Load(), "http_errors": fail.Load(), "upstream": upstream.Load(), "tokens": tokens, "logs": logs, "audits": audits, "audit_lost": soakAuditLost(),
		"qps": float64(n) / elapsed.Seconds(), "p50_us": latency[n/2], "p95_us": latency[n*95/100], "p99_us": latency[n*99/100],
		"allocs": float64(mem1.Mallocs-mem0.Mallocs) / float64(n), "bytes": (mem1.TotalAlloc - mem0.TotalAlloc) / uint64(n), "gc": mem1.NumGC - mem0.NumGC, "peak_kib": usage1.Maxrss, "cpu_ns": cpu / n,
		"sqlite": models.JournalMode, "clean_sha": fmt.Sprintf("%x", sha256.Sum256(plain)), "hit_sha": fmt.Sprintf("%x", sha256.Sum256(hit)),
	}
	raw, err := json.Marshal(result)
	if err != nil {
		t.Fatal(err)
	}
	fmt.Printf("SOAK %s\n", raw)
	if mode == "enforce" && audits+int64(soakAuditLost()) != seq.Load() {
		t.Error("unaccounted audit loss")
	}
	if rate > 0 && n != int64(rate)*int64(period/time.Second) {
		t.Error("missed scheduled requests")
	}
	if fail.Load() != 0 || upstream.Load() != seq.Load() || logs != seq.Load() || tokens != 3*seq.Load() || mode == "enforce" && audits != seq.Load() {
		t.Error("request or persistence loss")
	}
}

package handler

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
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

// Real loopback upstream and SQLite log writer; deliberately no external network.
func BenchmarkGatewayPrivacy(b *testing.B) {
	for _, mode := range []string{"off", "enforce"} {
		b.Run(mode, func(b *testing.B) { benchmarkGateway(b, mode) })
	}
}
func benchmarkGateway(b *testing.B, mode string) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"choices":[{"message":{"content":"ok"}}],"usage":{"total_tokens":3}}`)
	}))
	defer up.Close()
	ctx := context.Background()
	models.Init(ctx, filepath.Join(b.TempDir(), "bench.db"))
	p := models.Provider{Name: "stub", Type: "openai", Config: `{"base_url":"` + up.URL + `","api_key":"test"}`}
	m := models.Model{Name: "model", MaxRetry: 1, TimeOut: 10}
	for _, r := range []any{&p, &m} {
		if err := models.DB.Create(r).Error; err != nil {
			b.Fatal(err)
		}
	}
	if err := models.DB.Create(&models.ModelWithProvider{ModelID: m.ID, ProviderID: p.ID, ProviderModel: "test", Weight: 1, Status: new(true)}).Error; err != nil {
		b.Fatal(err)
	}
	service.InvalidateModelRouteCache()
	cfg := privacy.Default()
	cfg.Policies[0].Personal = true
	cfg.Policies[0].Mode = mode
	if _, err := service.PublishPrivacy(models.DB, cfg, 0, 0); err != nil {
		b.Fatal(err)
	}
	lost := service.AuditLost()
	engine := gin.New()
	engine.POST("/v1/chat/completions", ChatCompletionsHandler)
	ctx = context.WithValue(ctx, consts.ContextKeyAllowAllModel, true)
	input := bytes.Repeat([]byte("the quick brown fox jumped over the lazy dog. "), 178)
	clean := append(append([]byte(`{"model":"model","messages":[{"role":"user","content":"`), input...), `"}]}`...)
	hit := bytes.Replace(clean, []byte("brown fox"), []byte("demo@company.cn"), 1)
	samples := make([]int64, min(1<<16, b.N))
	var countSamples atomic.Uint64
	// Optionally schedule a fixed offered load instead of running flat out.
	// Delay is included when workers cannot keep up with the offered rate.
	rate, err := strconv.Atoi(os.Getenv("LLMIO_BENCH_QPS"))
	if os.Getenv("LLMIO_BENCH_QPS") != "" && (err != nil || rate < 1) {
		b.Fatal("invalid LLMIO_BENCH_QPS")
	}
	var next atomic.Int64
	b.ReportAllocs()
	b.ResetTimer()
	epoch := time.Now()
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			i := next.Add(1) - 1
			body := clean
			if i%10 == 0 {
				body = hit
			}
			var start time.Time
			if rate > 0 {
				start = epoch.Add(time.Duration(i * int64(time.Second) / int64(rate)))
				time.Sleep(time.Until(start))
			} else {
				start = time.Now()
			}
			w := httptest.NewRecorder()
			engine.ServeHTTP(w, httptest.NewRequestWithContext(ctx, "POST", "/v1/chat/completions", bytes.NewReader(body)))
			if n := countSamples.Add(1); n <= uint64(len(samples)) {
				samples[n-1] = time.Since(start).Nanoseconds()
			}
			if w.Code != 200 {
				b.Errorf("HTTP %d", w.Code)
				return
			}
		}
	})
	b.StopTimer()
	slices.Sort(samples)
	b.ReportMetric(float64(samples[99*len(samples)/100])/1000, "µs-p99")
	deadline := time.Now().Add(30 * time.Second)
	for len(service.RunningLogs()) > 0 {
		if time.Now().After(deadline) {
			b.Fatal("inflight logs")
		}
		time.Sleep(5 * time.Millisecond)
	}
	sqlDB, _ := models.DB.DB()
	defer sqlDB.Close()
	if service.AuditLost() != lost {
		b.Fatal("audit loss")
	}
	if err := service.FlushLogWriter(ctx); err != nil {
		b.Fatal(err)
	}
	var count int64
	models.DB.Model(&models.ChatLog{}).Count(&count)
	if count != int64(b.N) {
		b.Fatal("dropped logs", count, b.N)
	}
	if mode == "enforce" {
		models.DB.Model(&models.PrivacyEvent{}).Count(&count)
		if count != int64(b.N) {
			b.Fatal("dropped audits", count, b.N)
		}
	}
}

// BenchmarkGatewayPrivacyParallel keeps GOMAXPROCS constant while varying
// the number of concurrent callers. Use -cpu=4 for 32 and 128 workers.
func BenchmarkGatewayPrivacyParallel(b *testing.B) {
	for _, n := range []int{8, 32} {
		for _, mode := range []string{"off", "enforce"} {
			b.Run(fmt.Sprintf("%dx/%s", n, mode), func(b *testing.B) {
				b.SetParallelism(n)
				benchmarkGateway(b, mode)
			})
		}
	}
}

// The first Read releases exactly one complete, visible text event. The
// channel orders the ready timestamp before the first downstream Flush.
type timedFrames struct {
	first []byte
	rest  *bytes.Reader
	ready chan time.Time
}

func (r *timedFrames) Read(b []byte) (int, error) {
	if r.first == nil {
		return r.rest.Read(b)
	}
	n := copy(b, r.first)
	r.first = nil
	r.ready <- time.Now()
	return n, nil
}

type timedWriter struct {
	gin.ResponseWriter
	ready <-chan time.Time
	first time.Duration
}

func (w *timedWriter) Flush() {
	w.ResponseWriter.Flush()
	if w.ready != nil {
		at := time.Now()
		w.first = at.Sub(<-w.ready)
		w.ready = nil
	}
}

// BenchmarkGatewayFirstFlush includes the pump, privacy stream transformer,
// log pipe and a real TCP flush. It excludes upstream wait and inference.
func BenchmarkGatewayFirstFlush(b *testing.B) {
	for _, mode := range []string{"off", "enforce"} {
		b.Run(mode, func(b *testing.B) {
			cfg := privacy.Default()
			cfg.Policies[0].Personal = true
			cfg.Policies[0].Mode = "enforce"
			e, err := privacy.Compile(cfg, 1)
			if err != nil {
				b.Fatal(err)
			}
			plan := e.Match(42, "m")
			masked, err := plan.Inspect(b.Context(), []byte(`{"text":"demo@example.org"}`))
			if err != nil {
				b.Fatal(err)
			}
			plan.Activate(masked)
			tag := gjson.GetBytes(masked, "text").Str
			if !strings.HasPrefix(tag, privacy.Prefix) {
				b.Fatal("missing mapping")
			}
			frame := func(text string) string {
				return fmt.Sprintf("data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":%q}}]}\n\n", text)
			}
			first := []byte(frame("first"))
			var rest bytes.Buffer
			for i := 1; i < 2000; i++ {
				switch {
				case i%125 == 1:
					rest.WriteString(frame(tag[:10]))
				case i%125 == 2:
					rest.WriteString(frame(tag[10:]))
				default:
					rest.WriteString(frame("ok"))
				}
			}
			rest.WriteString("data: [DONE]\n\n")
			type result struct {
				first    time.Duration
				err      error
				restored int
			}
			done := make(chan result, 1)
			r := gin.New()
			r.GET("/", func(c *gin.Context) {
				ready := make(chan time.Time, 1)
				reader := &timedFrames{first, bytes.NewReader(rest.Bytes()), ready}
				w := &timedWriter{ResponseWriter: c.Writer, ready: ready}
				w.Header().Set("Content-Type", "text/event-stream")
				var transform *privacy.Stream
				p := *plan
				var pipe *service.LogPipe
				if mode == "enforce" {
					transform = p.Stream(w)
					pipe = service.NewProtectedLogPipe()
				} else {
					pipe = service.NewLogPipe()
				}
				drained := make(chan struct{})
				go func() { io.Copy(io.Discard, pipe); close(drained) }()
				err := forwardChunks(w, reader, pipe, true, true, transform)
				pipe.CloseWithError(err)
				<-drained
				done <- result{w.first, err, p.Restored}
			})
			server := httptest.NewServer(r)
			defer server.Close()
			client := server.Client()
			samples := make([]time.Duration, b.N)
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				resp, err := client.Get(server.URL)
				if err != nil {
					b.Fatal(err)
				}
				data, err := io.ReadAll(resp.Body)
				resp.Body.Close()
				result := <-done
				if err != nil || result.err != nil || result.first <= 0 || !bytes.HasPrefix(data, first) || !bytes.HasSuffix(data, []byte("data: [DONE]\n\n")) || mode == "enforce" && (result.restored != 16 || bytes.Count(data, []byte("demo@example.org")) != 16) {
					b.Fatalf("invalid stream: read=%v result=%+v", err, result)
				}
				samples[i] = result.first
			}
			b.StopTimer()
			slices.Sort(samples)
			b.ReportMetric(float64(samples[99*len(samples)/100])/1000, "µs-first-p99")
		})
	}
}

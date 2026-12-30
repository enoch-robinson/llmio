package handler

import (
	"bytes"
	"fmt"
	"io"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/atopos31/llmio/service"
	"github.com/gin-gonic/gin"
)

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

func BenchmarkGatewayFirstFlush(b *testing.B) {
	frame := func(text string) string {
		return fmt.Sprintf("data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":%q}}]}\n\n", text)
	}
	first := []byte(frame("first"))
	var rest bytes.Buffer
	for i := 1; i < 2000; i++ {
		rest.WriteString(frame("ok"))
	}
	rest.WriteString("data: [DONE]\n\n")
	type result struct {
		first time.Duration
		err   error
	}
	done := make(chan result, 1)
	r := gin.New()
	r.GET("/", func(c *gin.Context) {
		ready := make(chan time.Time, 1)
		reader := &timedFrames{first, bytes.NewReader(rest.Bytes()), ready}
		w := &timedWriter{ResponseWriter: c.Writer, ready: ready}
		w.Header().Set("Content-Type", "text/event-stream")
		pipe := service.NewLogPipe()
		drained := make(chan struct{})
		go func() { io.Copy(io.Discard, pipe); close(drained) }()
		err := forwardChunks(w, reader, pipe, true, true)
		pipe.CloseWithError(err)
		<-drained
		done <- result{w.first, err}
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
		if err != nil || result.err != nil || result.first <= 0 || !bytes.HasPrefix(data, first) || !bytes.HasSuffix(data, []byte("data: [DONE]\n\n")) {
			b.Fatalf("invalid stream: read=%v result=%+v", err, result)
		}
		samples[i] = result.first
	}
	b.StopTimer()
	slices.Sort(samples)
	b.ReportMetric(float64(samples[99*len(samples)/100])/1000, "µs-first-p99")
}

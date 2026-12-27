package handler

import (
	"bufio"
	"bytes"
	"context"
	"database/sql"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/atopos31/llmio/consts"
	"github.com/atopos31/llmio/middleware"
	"github.com/atopos31/llmio/models"
	"github.com/atopos31/llmio/service"
	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

// 流式转发路径的端到端用例：真实 http.Server 跑 llmio，客户端按到达时刻读 body。
// httptest.Recorder 看不出 net/http 的写缓冲与 chunked 编码，流式行为要以真连接为准。

func relayRequest(t *testing.T, body string) (*http.Response, time.Time) {
	t.Helper()
	prevMode := gin.Mode()
	gin.SetMode(gin.ReleaseMode)
	t.Cleanup(func() { gin.SetMode(prevMode) })
	r := gin.New()
	r.Use(middleware.AccessLog())
	r.Use(func(c *gin.Context) {
		c.Request = c.Request.WithContext(context.WithValue(c.Request.Context(), consts.ContextKeyAllowAllModel, true))
		c.Next()
	})
	r.POST("/v1/chat/completions", ChatCompletionsHandler)
	srv := relayServer(t, r.ServeHTTP)
	req, err := http.NewRequest(http.MethodPost, srv.URL+"/v1/chat/completions", strings.NewReader(body))
	requireNoError(t, err)
	req.Header.Set("Content-Type", "application/json")
	t0 := time.Now()
	res, err := http.DefaultClient.Do(req)
	requireNoError(t, err)
	t.Cleanup(func() { _ = res.Body.Close() })
	return res, t0
}

func sseFrame(i int) string {
	return "data: {\"id\":\"c\",\"object\":\"chat.completion.chunk\",\"model\":\"test-model\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"tok " + strconv.Itoa(i) + " \"},\"finish_reason\":null}]}\n\n"
}

func writeFrame(w http.ResponseWriter, frame string) {
	io.WriteString(w, frame)
	w.(http.Flusher).Flush()
}

func sseUpstream(t *testing.T, contentType string, chunks int, delay func(int) time.Duration) *httptest.Server {
	t.Helper()
	return relayServer(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", contentType)
		w.(http.Flusher).Flush()
		for i := range chunks {
			writeFrame(w, sseFrame(i))
			time.Sleep(delay(i))
		}
		writeFrame(w, "data: [DONE]\n\n")
	})
}

func TestErrorMatcherStreamDoesNotStall(t *testing.T) {
	upstream := sseUpstream(t, "application/json", 60, func(int) time.Duration { return 25 * time.Millisecond })
	setupErrorBodyDB(t, upstream.URL, "quota exceeded")
	res, start := relayRequest(t, relayStreamRequest)
	reader := bufio.NewReader(res.Body)
	_, err := reader.Peek(1)
	requireNoError(t, err)
	if first := time.Since(start); first > 800*time.Millisecond {
		t.Fatalf("first byte after %v", first)
	}
	total, err := io.ReadAll(reader)
	requireNoError(t, err)
	var want strings.Builder
	for i := range 60 {
		want.WriteString(sseFrame(i))
	}
	want.WriteString("data: [DONE]\n\n")
	if res.StatusCode != 200 || string(total) != want.String() {
		t.Fatalf("HTTP %d: got %d bytes want %d", res.StatusCode, len(total), want.Len())
	}
	waitRelayLog(t, consts.StatusSuccess)
}

func TestErrorMatcherStreamStillCatchesErrorBody(t *testing.T) {
	checkStreamError(t, `{"error":{"message":"quota exceeded for this key"}}`, "")
}

func TestErrorMatcherStreamCatchesSplitErrorBody(t *testing.T) {
	checkStreamError(t, `{"error":{"message":"quota `, `exceeded"}}`)
}

func checkStreamError(t *testing.T, first, last string) {
	t.Helper()
	upstream := relayServer(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, first)
		if last != "" {
			w.(http.Flusher).Flush()
			time.Sleep(50 * time.Millisecond)
			io.WriteString(w, last)
		}
	})
	setupErrorBodyDB(t, upstream.URL, "quota exceeded")
	res, _ := relayRequest(t, relayStreamRequest)
	body, err := io.ReadAll(res.Body)
	requireNoError(t, err)
	if res.StatusCode < 500 {
		t.Fatalf("expected matcher failure, got %d: %.120q", res.StatusCode, body)
	}
	waitRelayLog(t, consts.StatusError)
}

func withHeartbeat(t *testing.T, d time.Duration) {
	t.Helper()
	prev := streamHeartbeatIdle
	streamHeartbeatIdle = d
	t.Cleanup(func() { streamHeartbeatIdle = prev })
}

// 上游中途静默超过阈值：客户端在静默期内收到注释帧；日志只记上游字节。
func TestStreamHeartbeatOnUpstreamSilence(t *testing.T) {
	withHeartbeat(t, 100*time.Millisecond)
	upstream := sseUpstream(t, "text/event-stream", 5, func(i int) time.Duration {
		if i == 1 {
			return 600 * time.Millisecond
		}
		return 0
	})
	upstreamBytes := len("data: [DONE]\n\n")
	for i := range 5 {
		upstreamBytes += len(sseFrame(i))
	}
	setupErrorBodyDB(t, upstream.URL, "")
	res, t0 := relayRequest(t, relayStreamRequest)
	heartbeats := 0
	var heartbeatAt time.Duration
	var lastData time.Duration
	br := bufio.NewReader(res.Body)
	buf := make([]byte, 4096)
	for {
		n, err := br.Read(buf)
		if n > 0 {
			now := time.Since(t0)
			if bytes.Contains(buf[:n], []byte(": keep-alive")) {
				heartbeats++
				if heartbeatAt == 0 {
					heartbeatAt = now // 记第一次：后面每 100ms 还会再来
				}
				if lastData == 0 || now-lastData < 50*time.Millisecond {
					t.Fatalf("心跳不该在上游正说话时插进来: now=%v lastData=%v", now, lastData)
				}
			} else {
				lastData = now
			}
		}
		if err != nil {
			break
		}
	}
	if heartbeats == 0 {
		t.Fatalf("上游静默 600ms、阈值 100ms，客户端应收到心跳")
	}
	if heartbeatAt > 250*time.Millisecond {
		t.Fatalf("第一次心跳应在静默后约 100ms 到达，实得 %v", heartbeatAt)
	}
	if heartbeats < 3 {
		t.Fatalf("静默 600ms 期间应持续心跳（每 100ms 一次），实得 %d 次", heartbeats)
	}

	// 心跳不是上游说的话：日志里的体量只能含上游字节
	log := waitRelayLog(t, consts.StatusSuccess)
	// Size 是逐行长度之和（不含换行），必然小于字节数；有 心跳混进去的话会大于
	if log.Size >= upstreamBytes {
		t.Fatalf("日志体量不应包含心跳帧: size=%d upstreamBytes=%d", log.Size, upstreamBytes)
	}
}

// 上游一直在说话（间隔小于阈值）：一个心跳都不该发。
func TestStreamNoHeartbeatWhenUpstreamBusy(t *testing.T) {
	withHeartbeat(t, 300*time.Millisecond)
	upstream := sseUpstream(t, "text/event-stream", 10, func(int) time.Duration { return 50 * time.Millisecond })
	checkNoHeartbeat(t, upstream, relayStreamRequest)
}

func TestNonStreamNeverHeartbeats(t *testing.T) {
	withHeartbeat(t, 50*time.Millisecond)
	upstream := relayServer(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		time.Sleep(300 * time.Millisecond)
		io.WriteString(w, largeCompletionBody(10))
	})
	checkNoHeartbeat(t, upstream, strings.Replace(relayStreamRequest, "true", "false", 1))
}

func checkNoHeartbeat(t *testing.T, upstream *httptest.Server, request string) {
	t.Helper()
	setupErrorBodyDB(t, upstream.URL, "")
	res, _ := relayRequest(t, request)
	body, err := io.ReadAll(res.Body)
	requireNoError(t, err)
	if bytes.Contains(body, []byte("keep-alive")) {
		t.Fatalf("unexpected heartbeat: %q", body)
	}
	waitRelayLog(t, consts.StatusSuccess)
}

// 客户端在上游静默期断开：心跳写失败让转发侧立刻退出并记成客户端断开，
// 而不是挂着等上游下一句。
func TestHeartbeatDetectsClientGoneDuringSilence(t *testing.T) {
	withHeartbeat(t, 50*time.Millisecond)
	upstream := relayServer(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		writeFrame(w, sseFrame(0))
		time.Sleep(2 * time.Second)
		io.WriteString(w, "data: [DONE]\n\n")
	})
	setupErrorBodyDB(t, upstream.URL, "")
	res, _ := relayRequest(t, relayStreamRequest)
	br := bufio.NewReader(res.Body)
	buf := make([]byte, 4096)
	for {
		n, err := br.Read(buf)
		requireNoError(t, err)
		if bytes.Contains(buf[:n], []byte(": keep-alive")) {
			break
		}
	}
	res.Body.Close() // 客户端跑了

	log := waitRelayLog(t, consts.StatusError)
	if !strings.HasPrefix(log.Error, "[response_stream]") {
		t.Fatalf("应记成 response_stream 阶段错误，实得 %q", log.Error)
	}
}

// ---------------------------------------------------------------------------
// 日志协程与转发解耦
// ---------------------------------------------------------------------------

// 日志侧迟迟不读：只要没超过缓冲，转发不等它。
func TestForwardDoesNotWaitForLogger(t *testing.T) {
	checkLogPipe(t, 100, 180, false, 0)
}

func TestSlowLoggerDoesNotJitterClient(t *testing.T) {
	checkLogPipe(t, 200, 180, true, 150*time.Millisecond)
}

func TestLoggerBackpressureIsLossless(t *testing.T) {
	checkLogPipe(t, service.LogPipeBuffer+50, 64, true, 0)
}

func checkLogPipe(t *testing.T, chunks, size int, concurrent bool, delay time.Duration) {
	t.Helper()
	log := service.NewLogPipe()
	done := make(chan int64, 1)
	consume := func() {
		time.Sleep(delay)
		n, err := io.Copy(io.Discard, log)
		if err != nil {
			t.Error(err)
		}
		done <- n
	}
	if concurrent {
		go consume()
	}
	w := &discardResp{}
	start := time.Now()
	err := forwardChunks(w, &countBody{n: chunks, size: size}, log, true, false, nil)
	elapsed := time.Since(start)
	log.CloseWithError(err)
	if !concurrent {
		consume()
	}
	logged := <-done
	if err != nil || logged != int64(chunks*size) || w.total != chunks*size {
		t.Fatalf("client=%d log=%d want=%d err=%v", w.total, logged, chunks*size, err)
	}
	if chunks < service.LogPipeBuffer && elapsed > 100*time.Millisecond {
		t.Fatalf("forwarding waited for logger: %v", elapsed)
	}
}

// countBody 吐 n 段、每段 size 字节、以换行结尾的 body。
type countBody struct {
	n, size, i int
}

func (b *countBody) Read(p []byte) (int, error) {
	if b.i >= b.n {
		return 0, io.EOF
	}
	b.i++
	for j := 0; j < b.size; j++ {
		p[j] = 'x'
	}
	p[b.size-1] = '\n'
	return b.size, nil
}

// discardResp 只数字数的 ResponseWriter。
type discardResp struct {
	gin.ResponseWriter
	total int
}

func (w *discardResp) Write(p []byte) (int, error) { w.total += len(p); return len(p), nil }
func (w *discardResp) Flush()                      {}

// ---------------------------------------------------------------------------
// TimeOut=0 / MaxRetry=0：历史行不再秒挂
// ---------------------------------------------------------------------------

func TestSetupModelDBCleanupWaitsForProducer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		t.Cleanup(func() {
			if n := service.RunningLogCount(); n != 0 {
				t.Errorf("cleanup returned with %d log producers still running", n)
			}
		})
		checkRelayLogsOnCleanup(t)
		const id = 1
		requireNoError(t, service.BeginLogAt(id, models.ChatLog{Name: "cleanup"}))
		time.AfterFunc(time.Millisecond, func() { service.AbandonLog(id) })
	})
}

func TestSetupModelDBCleanupDrainsAsyncLogs(t *testing.T) {
	entered := make(chan struct{})
	release := make(chan struct{})
	written := make(chan struct{})
	var releaseOnce sync.Once
	releaseWriter := func() { releaseOnce.Do(func() { close(release) }) }
	t.Cleanup(releaseWriter)
	var safety *time.Timer
	t.Cleanup(func() {
		if safety != nil {
			safety.Stop()
		}
	})

	var sqlDB *sql.DB
	if !t.Run("child", func(t *testing.T) {
		setupModelDB(t, "https://example.invalid", 30, 1, "cleanup", defaultSQLite)
		db := models.DB
		var err error
		sqlDB, err = db.DB()
		requireNoError(t, err)
		var enterOnce, writeOnce sync.Once
		if err := db.Callback().Create().Before("gorm:create").Register("test:block-chat-log", func(tx *gorm.DB) {
			if tx.Statement.Schema == nil || tx.Statement.Schema.Name != "ChatLog" {
				return
			}
			enterOnce.Do(func() { close(entered) })
			<-release
		}); err != nil {
			t.Fatal(err)
		}
		if err := db.Callback().Create().After("gorm:create").Register("test:observe-chat-log", func(tx *gorm.DB) {
			if tx.Statement.Schema == nil || tx.Statement.Schema.Name != "ChatLog" || tx.Error != nil {
				return
			}
			writeOnce.Do(func() { close(written) })
		}); err != nil {
			t.Fatal(err)
		}
		// Safety net so a failure before the normal release cannot leave the
		// writer blocked past the cleanup timeout.
		safety = time.AfterFunc(2*time.Second, releaseWriter)

		id, err := service.BeginLog(models.ChatLog{Name: "cleanup"})
		requireNoError(t, err)
		service.RecordLog(context.Background(), time.Now(), io.NopCloser(strings.NewReader("")),
			func(context.Context, io.Reader, bool, time.Time, bool) (*models.ChatLog, *models.OutputUnion, error) {
				return &models.ChatLog{Status: consts.StatusSuccess}, nil, nil
			}, id, service.Before{}, false, nil)
		select {
		case <-entered:
		case <-time.After(5 * time.Second):
			releaseWriter()
			t.Fatal("async log writer did not start")
		}
		// Keep the writer pending while cleanup begins; setupModelDB's cleanup
		// must flush it before closing the connection and removing TempDir.
		time.AfterFunc(100*time.Millisecond, releaseWriter)
	}) {
		return
	}
	if err := sqlDB.Ping(); err == nil {
		t.Fatal("cleanup left database connection open")
	}
	select {
	case <-written:
	default:
		t.Fatal("async log write did not complete successfully before database close")
	}
}

func TestTimeOutZeroMeansNoBudget(t *testing.T) {
	upstream := relayServer(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		time.Sleep(300 * time.Millisecond)
		io.WriteString(w, sseFrame(0)+"data: [DONE]\n\n")
	})
	checkLegacyModel(t, upstream.URL, 0, 1, "m-to0")
}

func TestMaxRetryZeroIsSingleAttempt(t *testing.T) {
	upstream := sseUpstream(t, "text/event-stream", 3, func(int) time.Duration { return time.Millisecond })
	checkLegacyModel(t, upstream.URL, 30, 0, "m-mr0")
}

func checkLegacyModel(t *testing.T, url string, timeout, retries int, model string) {
	t.Helper()
	setupModelDB(t, url, timeout, retries, model, syntheticSQLite)
	res, _ := relayRequest(t, strings.Replace(relayStreamRequest, "m-test", model, 1))
	body, err := io.ReadAll(res.Body)
	requireNoError(t, err)
	if res.StatusCode != http.StatusOK || !bytes.Contains(body, []byte("data: [DONE]")) {
		t.Fatalf("model=%s HTTP %d: %.120q", model, res.StatusCode, body)
	}
	waitRelayLog(t, consts.StatusSuccess)
}

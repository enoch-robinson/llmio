package handler

import (
	"bufio"
	"bytes"
	"context"
	"database/sql"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/atopos31/llmio/consts"
	"github.com/atopos31/llmio/middleware"
	"github.com/atopos31/llmio/models"
	"github.com/atopos31/llmio/service"
	"github.com/gin-gonic/gin"
	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
)

// 流式转发路径的端到端用例：真实 http.Server 跑 llmio，客户端按到达时刻读 body。
// httptest.Recorder 看不出 net/http 的写缓冲与 chunked 编码，流式行为要以真连接为准。

// serveLLMIO 起一个只挂聊天路由的真实服务，鉴权上下文放行全部模型。
func serveLLMIO(t *testing.T) *httptest.Server {
	t.Helper()
	gin.SetMode(gin.ReleaseMode)
	r := gin.New()
	r.Use(middleware.AccessLog())
	r.Use(func(c *gin.Context) {
		c.Request = c.Request.WithContext(context.WithValue(c.Request.Context(), consts.ContextKeyAllowAllModel, true))
		c.Next()
	})
	r.POST("/v1/chat/completions", ChatCompletionsHandler)
	r.POST("/v1/messages", Messages)
	srv := httptest.NewServer(r)
	t.Cleanup(srv.Close)
	return srv
}

// streamRequest 发一个流式请求，返回已收到响应头的响应与请求发出的时刻。
func streamRequest(t *testing.T, base, path, body string) (*http.Response, time.Time) {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, base+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	t0 := time.Now()
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = res.Body.Close() })
	return res, t0
}

// readArrivals 从 t0 起计时读完 body，返回首字节时刻（相对 t0）、到达间隔的最大值与全文。
// 首字节从请求发出算起而不是从收到响应头算起：响应头本身可能被憋住，那正是要量的东西。
func readArrivals(r io.Reader, t0 time.Time) (first, maxGap time.Duration, total string) {
	br := bufio.NewReader(r)
	buf := make([]byte, 4096)
	var last time.Duration
	var sb strings.Builder
	n := 0
	for {
		m, err := br.Read(buf)
		if m > 0 {
			now := time.Since(t0)
			if n == 0 {
				first = now
			}
			if n > 0 && now-last > maxGap {
				maxGap = now - last
			}
			last = now
			n++
			sb.Write(buf[:m])
		}
		if err != nil {
			return first, maxGap, sb.String()
		}
	}
}

// 上游：按固定间隔吐 OpenAI 风格 SSE 帧的假上游。
func sseUpstream(t *testing.T, contentType string, chunks int, gap time.Duration) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", contentType)
		w.WriteHeader(http.StatusOK)
		fl, _ := w.(http.Flusher)
		fl.Flush()
		for i := 0; i < chunks; i++ {
			_, _ = w.Write([]byte(`data: {"id":"c","object":"chat.completion.chunk","model":"test-model","choices":[{"index":0,"delta":{"content":"tok ` + itoa(i) + ` "},"finish_reason":null}]}` + "\n\n"))
			fl.Flush()
			time.Sleep(gap)
		}
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
		fl.Flush()
	}))
	t.Cleanup(srv.Close)
	return srv
}

func itoa(i int) string {
	if i == 0 {
		return "0"
	}
	var b [20]byte
	p := len(b)
	for i > 0 {
		p--
		b[p] = byte('0' + i%10)
		i /= 10
	}
	return string(b[p:])
}

func countLogs(t *testing.T, status string) (int64, error) {
	t.Helper()
	return gorm.G[models.ChatLog](models.DB).Where("status = ?", status).Count(context.Background(), "id")
}

// 流式上游没标 text/event-stream 且配了 ErrorMatcher：不得按 64KB 读满把流憋住。
// 旧路径客户端首字节要等到上游 EOF（这里整流 1.5s，总量远小于 64KB）。
func TestErrorMatcherStreamDoesNotStall(t *testing.T) {
	upstream := sseUpstream(t, "application/json", 60, 25*time.Millisecond)
	setupErrorBodyDB(t, upstream.URL, "quota exceeded")

	res, t0 := streamRequest(t, serveLLMIO(t).URL, "/v1/chat/completions",
		`{"model":"m-test","stream":true,"messages":[{"role":"user","content":"hi"}]}`)
	first, _, total := readArrivals(res.Body, t0)
	if res.StatusCode != http.StatusOK {
		t.Fatalf("status=%d body=%.200q", res.StatusCode, total)
	}
	if first > 800*time.Millisecond {
		t.Fatalf("首字节应随采样窗口（≈200ms）到达，实得 %v", first)
	}
	var want strings.Builder
	for i := range 60 {
		want.WriteString(sseFrame(i))
	}
	want.WriteString("data: [DONE]\n\n")
	if total != want.String() {
		t.Fatalf("流应逐字节完整转发，期望 %d 字节，实得 %d 字节", want.Len(), len(total))
	}
	// RecordLog 是后台协程且用包级 DB，等它落库完成再让 Cleanup 收走临时库
	waitFor(t, "success 日志落库", func() bool {
		n, err := countLogs(t, consts.StatusSuccess)
		return err == nil && n > 0
	})
}

// 流式 + 200 + 小 JSON 错误体 + ErrorMatcher：仍要识别为错误并落 error 日志。
func TestErrorMatcherStreamStillCatchesErrorBody(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"error":{"message":"quota exceeded for this key"}}`))
	}))
	t.Cleanup(upstream.Close)
	setupErrorBodyDB(t, upstream.URL, "quota exceeded")

	res, _ := streamRequest(t, serveLLMIO(t).URL, "/v1/chat/completions",
		`{"model":"m-test","stream":true,"messages":[{"role":"user","content":"hi"}]}`)
	body, _ := io.ReadAll(res.Body)
	if res.StatusCode < 500 {
		t.Fatalf("错误体应被识别并使请求失败（5xx），实得 %d body=%.120q", res.StatusCode, body)
	}
	waitFor(t, "error 日志落库", func() bool {
		n, err := countLogs(t, consts.StatusError)
		return err == nil && n > 0
	})
}

// 流式 + 200 + 错误体 + ErrorMatcher，上游把错误体分成两段写（首读只拿到半截）：
// 收尾窗口要把样本收齐，仍然识别。
func TestErrorMatcherStreamCatchesSplitErrorBody(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		fl, _ := w.(http.Flusher)
		_, _ = w.Write([]byte(`{"error":{"message":"quota `))
		fl.Flush()
		time.Sleep(50 * time.Millisecond)
		_, _ = w.Write([]byte(`exceeded"}}`))
	}))
	t.Cleanup(upstream.Close)
	setupErrorBodyDB(t, upstream.URL, "quota exceeded")

	res, _ := streamRequest(t, serveLLMIO(t).URL, "/v1/chat/completions",
		`{"model":"m-test","stream":true,"messages":[{"role":"user","content":"hi"}]}`)
	body, _ := io.ReadAll(res.Body)
	if res.StatusCode < 500 {
		t.Fatalf("分两段到达的错误体也应识别，实得 %d body=%.120q", res.StatusCode, body)
	}
}

// ---------------------------------------------------------------------------
// 心跳：上游静默时给客户端发 SSE 注释
// ---------------------------------------------------------------------------

// sseFrame 一帧测试用的 OpenAI 风格 SSE。
func sseFrame(i int) string {
	return "data: {\"id\":\"c\",\"object\":\"chat.completion.chunk\",\"model\":\"test-model\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"tok " + itoa(i) + " \"},\"finish_reason\":null}]}\n\n"
}

// pausedUpstream 吐 chunks 帧，在第 pauseAfter 帧之后静默 pause。
// 返回上游与它实际发出的字节数。
func pausedUpstream(t *testing.T, chunks, pauseAfter int, pause time.Duration) (*httptest.Server, int) {
	t.Helper()
	var want int
	for i := 0; i < chunks; i++ {
		want += len(sseFrame(i))
	}
	want += len("data: [DONE]\n\n")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		fl, _ := w.(http.Flusher)
		for i := 0; i < chunks; i++ {
			_, _ = w.Write([]byte(sseFrame(i)))
			fl.Flush()
			if i == pauseAfter {
				time.Sleep(pause)
			}
		}
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
		fl.Flush()
	}))
	t.Cleanup(srv.Close)
	return srv, want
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
	upstream, upstreamBytes := pausedUpstream(t, 5, 1, 600*time.Millisecond)
	setupErrorBodyDB(t, upstream.URL, "")

	res, t0 := streamRequest(t, serveLLMIO(t).URL, "/v1/chat/completions",
		`{"model":"m-test","stream":true,"messages":[{"role":"user","content":"hi"}]}`)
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
	waitFor(t, "success 日志落库", func() bool {
		n, err := countLogs(t, consts.StatusSuccess)
		return err == nil && n > 0
	})
	log, err := gorm.G[models.ChatLog](models.DB).Where("status = ?", consts.StatusSuccess).First(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	// Size 是逐行长度之和（不含换行），必然小于字节数；有 心跳混进去的话会大于
	if log.Size >= upstreamBytes {
		t.Fatalf("日志体量不应包含心跳帧: size=%d upstreamBytes=%d", log.Size, upstreamBytes)
	}
}

// 上游一直在说话（间隔小于阈值）：一个心跳都不该发。
func TestStreamNoHeartbeatWhenUpstreamBusy(t *testing.T) {
	withHeartbeat(t, 300*time.Millisecond)
	upstream := sseUpstream(t, "text/event-stream", 10, 50*time.Millisecond)
	setupErrorBodyDB(t, upstream.URL, "")

	res, _ := streamRequest(t, serveLLMIO(t).URL, "/v1/chat/completions",
		`{"model":"m-test","stream":true,"messages":[{"role":"user","content":"hi"}]}`)
	_, _, total := readArrivals(res.Body, time.Now())
	if strings.Contains(total, ": keep-alive") {
		t.Fatalf("上游没静默就不该发心跳:\n%s", total)
	}
	waitFor(t, "success 日志落库", func() bool {
		n, err := countLogs(t, consts.StatusSuccess)
		return err == nil && n > 0
	})
}

// 非流式请求永远不发心跳：注释帧会混进客户端期待的完整 JSON 体。
func TestNonStreamNeverHeartbeats(t *testing.T) {
	withHeartbeat(t, 50*time.Millisecond)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		time.Sleep(300 * time.Millisecond)
		_, _ = w.Write([]byte(largeCompletionBody(10)))
	}))
	t.Cleanup(upstream.Close)
	setupErrorBodyDB(t, upstream.URL, "")

	res, _ := streamRequest(t, serveLLMIO(t).URL, "/v1/chat/completions",
		`{"model":"m-test","stream":false,"messages":[{"role":"user","content":"hi"}]}`)
	body, _ := io.ReadAll(res.Body)
	if strings.Contains(string(body), "keep-alive") {
		t.Fatalf("非流式响应不该有心跳: %q", body)
	}
	waitFor(t, "success 日志落库", func() bool {
		n, err := countLogs(t, consts.StatusSuccess)
		return err == nil && n > 0
	})
}

// 客户端在上游静默期断开：心跳写失败让转发侧立刻退出并记成客户端断开，
// 而不是挂着等上游下一句。
func TestHeartbeatDetectsClientGoneDuringSilence(t *testing.T) {
	withHeartbeat(t, 50*time.Millisecond)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		fl, _ := w.(http.Flusher)
		_, _ = w.Write([]byte(sseFrame(0)))
		fl.Flush()
		time.Sleep(2 * time.Second) // 静默足够久：旧实现会一直挂在这里
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
	}))
	t.Cleanup(upstream.Close)
	setupErrorBodyDB(t, upstream.URL, "")

	res, _ := streamRequest(t, serveLLMIO(t).URL, "/v1/chat/completions",
		`{"model":"m-test","stream":true,"messages":[{"role":"user","content":"hi"}]}`)
	br := bufio.NewReader(res.Body)
	buf := make([]byte, 4096)
	for {
		n, err := br.Read(buf)
		if err != nil {
			t.Fatal(err)
		}
		if bytes.Contains(buf[:n], []byte(": keep-alive")) {
			break
		}
	}
	res.Body.Close() // 客户端跑了

	waitFor(t, "error 日志落库", func() bool {
		n, err := countLogs(t, consts.StatusError)
		return err == nil && n > 0
	})
	log, err := gorm.G[models.ChatLog](models.DB).Where("status = ?", consts.StatusError).First(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(log.Error, "[response_stream]") {
		t.Fatalf("应记成 response_stream 阶段错误，实得 %q", log.Error)
	}
}

// ---------------------------------------------------------------------------
// 日志协程与转发解耦
// ---------------------------------------------------------------------------

// 日志侧迟迟不读：只要没超过缓冲，转发不等它。
func TestForwardDoesNotWaitForLogger(t *testing.T) {
	body := &countBody{n: 100, size: 180} // 100 段 < LogPipeBuffer
	log := service.NewLogPipe()
	w := &discardResp{}
	t0 := time.Now()
	if err := forwardResponse(w, body, log, true, false); err != nil {
		t.Fatal(err)
	}
	if d := time.Since(t0); d > 100*time.Millisecond {
		t.Fatalf("没人读日志也不该拖住转发，实耗 %v", d)
	}
	log.CloseWithError(nil)
	var got bytes.Buffer
	_, _ = io.Copy(&got, log)
	if got.Len() != 100*180 {
		t.Fatalf("日志侧应收到全部字节: %d", got.Len())
	}
	if w.total != 100*180 {
		t.Fatalf("客户端应收到全部字节: %d", w.total)
	}
}

// 日志侧每段慢一拍（模拟 GC/抢占）：客户端的到达节奏不该跟着抖。
func TestSlowLoggerDoesNotJitterClient(t *testing.T) {
	const n = 200 // 小于 LogPipeBuffer，缓冲吃掉日志侧的慢
	body := &countBody{n: n, size: 180}
	log := service.NewLogPipe()
	done := make(chan struct{})
	go func() {
		defer close(done)
		time.Sleep(150 * time.Millisecond) // 日志协程整体晚开工
		_, _ = io.Copy(io.Discard, log)
	}()
	w := &discardResp{}
	t0 := time.Now()
	if err := forwardResponse(w, body, log, true, false); err != nil {
		t.Fatal(err)
	}
	if d := time.Since(t0); d > 100*time.Millisecond {
		t.Fatalf("日志协程晚开工 150ms，转发应照常完成（旧 io.Pipe 会 1:1 等待），实耗 %v", d)
	}
	log.CloseWithError(nil)
	<-done
}

// 日志侧彻底落后（超过缓冲）：写端阻塞形成背压，但不丢字节。
func TestLoggerBackpressureIsLossless(t *testing.T) {
	const n = service.LogPipeBuffer + 50
	body := &countBody{n: n, size: 64}
	log := service.NewLogPipe()
	w := &discardResp{}
	done := make(chan struct{})
	go func() {
		defer close(done)
		var got bytes.Buffer
		_, _ = io.Copy(&got, log)
		if got.Len() != n*64 {
			t.Errorf("日志侧丢字节: %d", got.Len())
		}
	}()
	if err := forwardResponse(w, body, log, true, false); err != nil {
		t.Fatal(err)
	}
	log.CloseWithError(nil)
	<-done
	if w.total != n*64 {
		t.Fatalf("客户端丢字节: %d", w.total)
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

func setupModelDB(t *testing.T, baseURL string, timeOut, maxRetry int, model string) {
	t.Helper()
	path := t.TempDir() + "/model.db"
	db, err := gorm.Open(sqlite.Open(path), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(&models.Provider{}, &models.Model{}, &models.ModelWithProvider{}, &models.ChatLog{}, &models.Config{}); err != nil {
		t.Fatal(err)
	}
	p := models.Provider{Name: "p", Type: consts.StyleOpenAI, Config: `{"base_url":"` + baseURL + `","api_key":"k"}`}
	if err := db.Create(&p).Error; err != nil {
		t.Fatal(err)
	}
	m := models.Model{Name: model, MaxRetry: maxRetry, TimeOut: timeOut, Strategy: consts.BalancerDefault}
	if err := db.Create(&m).Error; err != nil {
		t.Fatal(err)
	}
	en := true
	if err := db.Create(&models.ModelWithProvider{ModelID: m.ID, ProviderID: p.ID, ProviderModel: "u", Status: &en, Weight: 1}).Error; err != nil {
		t.Fatal(err)
	}
	prev := models.DB
	models.DB = db
	service.InvalidateModelRouteCache()
	// 先排空异步日志写入器再关连接，最后才轮到 t.TempDir 删除目录。
	t.Cleanup(func() {
		models.DB = prev
		flushAsyncLogs(t)
		if sqlDB, err := db.DB(); err == nil {
			_ = sqlDB.Close()
		}
		service.InvalidateModelRouteCache()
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
		setupModelDB(t, "https://example.invalid", 30, 1, "cleanup")
		db := models.DB
		var err error
		sqlDB, err = db.DB()
		if err != nil {
			t.Fatal(err)
		}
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
		// writer blocked past flushAsyncLogs' timeout.
		safety = time.AfterFunc(2*time.Second, releaseWriter)

		id, err := service.BeginLog(models.ChatLog{Name: "cleanup"})
		if err != nil {
			t.Fatal(err)
		}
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

// 历史行里的 TimeOut=0 视为不限时：time.NewTimer(0) 会立即到点，旧实现 1ms 内 500。
func TestTimeOutZeroMeansNoBudget(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		time.Sleep(300 * time.Millisecond) // 比 0 秒预算长得多
		_, _ = w.Write([]byte(sseFrame(0) + "data: [DONE]\n\n"))
	}))
	t.Cleanup(upstream.Close)
	setupModelDB(t, upstream.URL, 0, 1, "m-to0")

	res, _ := streamRequest(t, serveLLMIO(t).URL, "/v1/chat/completions",
		`{"model":"m-to0","stream":true,"messages":[{"role":"user","content":"hi"}]}`)
	body, _ := io.ReadAll(res.Body)
	if res.StatusCode != http.StatusOK || !strings.Contains(string(body), "data: [DONE]") {
		t.Fatalf("TimeOut=0 应照常转发，实得 %d body=%.120q", res.StatusCode, body)
	}
	waitFor(t, "success 日志落库", func() bool {
		n, err := countLogs(t, consts.StatusSuccess)
		return err == nil && n > 0
	})
}

// 历史行里的 MaxRetry=0 按一次尝试算：range 0 一次都不迭代，旧实现直接 "All retry failed"。
func TestMaxRetryZeroIsSingleAttempt(t *testing.T) {
	upstream := sseUpstream(t, "text/event-stream", 3, time.Millisecond)
	setupModelDB(t, upstream.URL, 30, 0, "m-mr0")

	res, _ := streamRequest(t, serveLLMIO(t).URL, "/v1/chat/completions",
		`{"model":"m-mr0","stream":true,"messages":[{"role":"user","content":"hi"}]}`)
	body, _ := io.ReadAll(res.Body)
	if res.StatusCode != http.StatusOK || !strings.Contains(string(body), "data: [DONE]") {
		t.Fatalf("MaxRetry=0 应至少试一次，实得 %d body=%.120q", res.StatusCode, body)
	}
	waitFor(t, "success 日志落库", func() bool {
		n, err := countLogs(t, consts.StatusSuccess)
		return err == nil && n > 0
	})
}

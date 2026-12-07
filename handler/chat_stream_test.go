package handler

import (
	"bufio"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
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

// 流式转发路径的端到端用例：真实 http.Server 跑 llmio，客户端按到达时刻读 body。
// httptest.Recorder 看不出 net/http 的写缓冲与 chunked 编码，流式行为要以真连接为准。

// serveLLMIO 起一个只挂聊天路由的真实服务，鉴权上下文放行全部模型。
func serveLLMIO(t *testing.T) *httptest.Server {
	t.Helper()
	gin.SetMode(gin.ReleaseMode)
	r := gin.New()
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
	if !strings.Contains(total, "data: [DONE]") || !strings.Contains(total, "tok 59 ") {
		t.Fatalf("流应完整转发，实得 %d 字节", len(total))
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

// sseFrame 一帧测试用的 OpenAI 风格 SSE。
func sseFrame(i int) string {
	return "data: {\"id\":\"c\",\"object\":\"chat.completion.chunk\",\"model\":\"test-model\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"tok " + itoa(i) + " \"},\"finish_reason\":null}]}\n\n"
}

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
	t.Cleanup(service.InvalidateModelRouteCache)
	t.Cleanup(func() { models.DB = prev })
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

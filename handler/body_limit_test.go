package handler

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/atopos31/llmio/consts"
	"github.com/atopos31/llmio/service"
	"github.com/gin-gonic/gin"
)

// Content-Length 已超限时应在读 body 之前就拒绝，不能先读掉最多 32 MB 再报错。
func TestChatHandlerRejectsDeclaredOversizedBodyWithoutReading(t *testing.T) {
	gin.SetMode(gin.TestMode)
	fr := &readProbe{}
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	c.Request.Body = io.NopCloser(fr)
	c.Request.ContentLength = maxChatBodyBytes + 1

	chatHandler(c, service.BeforerOpenAI, service.ProcesserOpenAI, consts.StyleOpenAI)
	if w.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("status = %d, want %d", w.Code, http.StatusRequestEntityTooLarge)
	}
	if fr.read {
		t.Fatal("声明超限后仍读取了请求体")
	}
}

type readProbe struct{ read bool }

func (r *readProbe) Read([]byte) (int, error) {
	r.read = true
	return 0, io.ErrUnexpectedEOF
}

// readChatBody 的预分配只是性能优化，读出的字节与错误必须与 io.ReadAll 相同。
func TestReadChatBodyMatchesReadAll(t *testing.T) {
	for _, size := range []int{0, 1, 4 << 10, 1 << 20} {
		body := bytes.Repeat([]byte("x"), size)
		for _, hint := range []int64{0, int64(size)} {
			got, err := readChatBody(bytes.NewReader(body), hint)
			if err != nil {
				t.Fatalf("size=%d hint=%d: %v", size, hint, err)
			}
			if !bytes.Equal(got, body) {
				t.Fatalf("size=%d hint=%d: 内容不一致", size, hint)
			}
		}
	}

	// 超限时错误必须仍是 *http.MaxBytesError，调用方靠 errors.As 判 413。
	req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(strings.Repeat("x", 128)))
	limited := http.MaxBytesReader(httptest.NewRecorder(), req.Body, 64)
	if _, err := readChatBody(limited, req.ContentLength); err == nil {
		t.Fatal("超限应返回错误")
	} else if _, ok := err.(*http.MaxBytesError); !ok {
		t.Fatalf("错误类型 = %T, want *http.MaxBytesError", err)
	}
}

// 超限直接 413；不触库，无需初始化数据库。
func TestChatHandlerRejectsOversizedBody(t *testing.T) {
	gin.SetMode(gin.TestMode)
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions",
		bytes.NewReader(make([]byte, maxChatBodyBytes+1)))
	chatHandler(c, service.BeforerOpenAI, service.ProcesserOpenAI, consts.StyleOpenAI)
	if w.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("status = %d, want %d", w.Code, http.StatusRequestEntityTooLarge)
	}
}

func TestEventLoggingLimits(t *testing.T) {
	gin.SetMode(gin.TestMode)
	router := gin.New()
	router.POST("/event_logging", EventLogging)

	t.Run("正常批次回计数", func(t *testing.T) {
		w := postEvents(t, router, eventLoggingBody(2))
		if w.Code != http.StatusOK {
			t.Fatalf("status = %d, want %d", w.Code, http.StatusOK)
		}
		got := decodeCounts(t, w)
		if got.Accepted != 2 || got.Rejected != 0 {
			t.Fatalf("accepted=%d rejected=%d, want 2/0", got.Accepted, got.Rejected)
		}
	})

	t.Run("超上限截断并回 rejected", func(t *testing.T) {
		w := postEvents(t, router, eventLoggingBody(maxEventLoggingEvents+5))
		if w.Code != http.StatusOK {
			t.Fatalf("status = %d, want %d", w.Code, http.StatusOK)
		}
		got := decodeCounts(t, w)
		if got.Accepted != maxEventLoggingEvents || got.Rejected != 5 {
			t.Fatalf("accepted=%d rejected=%d, want %d/5", got.Accepted, got.Rejected, maxEventLoggingEvents)
		}
	})

	// 未鉴权端点 + 无上限解码是外部可直接触发的内存放大点
	// body 必须是合法 JSON：非法 JSON 会先吃到 SyntaxError 走 BadRequest，撞不上字节闸门
	t.Run("超大 body 返回 413", func(t *testing.T) {
		pad := bytes.Repeat([]byte("a"), maxEventLoggingBodyBytes+4096)
		body := append(append([]byte(`{"pad":"`), pad...), '"', '}')
		w := postEvents(t, router, body)
		if w.Code != http.StatusRequestEntityTooLarge {
			t.Fatalf("status = %d, want %d", w.Code, http.StatusRequestEntityTooLarge)
		}
	})
}

type eventCounts struct {
	Accepted int `json:"accepted_count"`
	Rejected int `json:"rejected_count"`
}

func postEvents(t *testing.T, router *gin.Engine, body []byte) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/event_logging", bytes.NewReader(body))
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	return w
}

func decodeCounts(t *testing.T, w *httptest.ResponseRecorder) eventCounts {
	t.Helper()
	var got eventCounts
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	return got
}

func eventLoggingBody(n int) []byte {
	var buf bytes.Buffer
	if err := json.NewEncoder(&buf).Encode(EventLoggingRequest{Events: make([]EventLoggingEvent, n)}); err != nil {
		panic(err)
	}
	return buf.Bytes()
}

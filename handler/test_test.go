package handler

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/atopos31/llmio/consts"
	"github.com/atopos31/llmio/models"
	"github.com/gin-gonic/gin"
)

// 这一组测试钉住两处"测试端点与真实转发不是同一条路"的地方：
//
//	连通性测试（ProviderTestHandler）与能力测试（TestReactHandler）
//
// 两者的结论只有在上游收到的请求与真实流量一致时才有意义。能力测试此前只给
// SDK 配了 base_url 与 api_key，自定义头与代理都没带——在强制自定义头的上游
// （如 opencode）上必然失败。

// setupTestHandlerDB 建一张只含 Provider 与 ModelWithProvider 的库：
// 两个测试端点都只读这两张表。
func setupTestHandlerDB(t *testing.T, providerType, providerConfig, proxy string, customerHeaders map[string]string, withHeader bool) {
	t.Helper()

	setupHandlerDB(t, &models.Provider{}, &models.ModelWithProvider{})

	provider := models.Provider{Name: "prov-test", Type: providerType, Config: providerConfig, Proxy: proxy}
	insertFixture(t, &provider)
	association := models.ModelWithProvider{
		ProviderModel:   "test-model",
		ProviderID:      provider.ID,
		WithHeader:      &withHeader,
		CustomerHeaders: customerHeaders,
	}
	insertFixture(t, &association)
}

func probeRequest(h gin.HandlerFunc, admin string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, "/test/1", nil)
	req.Header.Set("X-From-Client", "1")
	if admin != "" {
		req.Header.Set("X-LLMIO-Admin-Token", admin)
	}
	return callHandler(h, req, idParam("1"))
}

func probeUpstream(t *testing.T, contentType, reply string, custom map[string]string, forward bool) <-chan http.Header {
	t.Helper()
	first := make(chan http.Header, 1)
	upstream := relayServer(t, func(w http.ResponseWriter, r *http.Request) {
		select {
		case first <- r.Header.Clone():
		default:
		}
		w.Header().Set("Content-Type", contentType)
		fmt.Fprint(w, reply)
	})
	setupTestHandlerDB(t, consts.StyleOpenAI,
		fmt.Sprintf(`{"base_url":%q,"api_key":"sk-provider"}`, upstream.URL), "", custom, forward)
	return first
}

func connectivityHeaders(t *testing.T, custom map[string]string, forward bool, admin string) http.Header {
	t.Helper()
	first := probeUpstream(t, "application/json", `{"ok":true}`, custom, forward)
	w := probeRequest(ProviderTestHandler, admin)
	if w.Code != http.StatusOK {
		t.Fatalf("状态码 = %d，响应 = %s", w.Code, w.Body)
	}
	select {
	case got := <-first:
		return got
	default:
		t.Fatal("上游没有收到任何请求")
		return nil
	}
}

func reactHeaders(t *testing.T, custom map[string]string, forward bool, admin string) http.Header {
	t.Helper()
	first := probeUpstream(t, "text/event-stream", sseChunk("test-model"), custom, forward)
	w := probeRequest(TestReactHandler, admin)
	if body := w.Body.String(); !strings.Contains(body, "event:start") {
		t.Errorf("SSE 响应应以 start 事件开头，实际 %q", body)
	}
	select {
	case got := <-first:
		return got
	case <-time.After(5 * time.Second):
		t.Fatal("上游在 5 秒内没有收到能力测试的请求")
		return nil
	}
}

func customProbeHeaders() map[string]string {
	return map[string]string{
		"X-Opencode-Session": "{{session}}",
		"X-Provider-Tag":     "abc",
		"Authorization":      "Bearer should-be-overwritten",
	}
}

// assertCustomHeaders 断言这套请求头符合真实转发的语义。
// wantSession 是 {{session}} 应当渲染成的固定测试会话值——两个端点各自一个。
func assertCustomHeaders(t *testing.T, got http.Header, wantSession string) {
	t.Helper()

	if v := got.Get("X-Opencode-Session"); v != wantSession {
		t.Errorf("自定义头未送达上游：X-Opencode-Session = %q，期望 %q", v, wantSession)
	}
	// 与 provider.BuildReq 的次序一致：配置里的 api_key 覆盖同名自定义头
	if v := got.Get("Authorization"); v != "Bearer sk-provider" {
		t.Errorf("Authorization = %q，期望配置里的 api_key 覆盖自定义头", v)
	}
	if v := got.Get("X-Provider-Tag"); v != "abc" {
		t.Errorf("X-Provider-Tag = %q", v)
	}
}

func TestProviderTestHandlerSendsCustomHeaders(t *testing.T) {
	got := connectivityHeaders(t, customProbeHeaders(), false, "")
	assertCustomHeaders(t, got, "llmio-connectivity-test")
	// with_header 为假时不得透传入站请求头
	if got.Get("X-From-Client") != "" {
		t.Error("with_header 为假时不应把客户端请求头透传给上游")
	}
}

func TestProviderTestHandlerForwardsIncomingHeadersWhenEnabled(t *testing.T) {
	headers := connectivityHeaders(t, nil, true, "")
	if got := headers.Get("X-From-Client"); got != "1" {
		t.Errorf("with_header 为真时应透传入站请求头，实际 %q", got)
	}
}

// sseChunk 一个"没有工具调用"的完整流：能力测试因此走完检查并报工具调用次数异常。
// 这里要的不是它的结论，而是它发出去的那个请求长什么样。
func sseChunk(model string) string {
	chunks := []string{
		fmt.Sprintf(`{"id":"c1","object":"chat.completion.chunk","created":1,"model":%q,"choices":[{"index":0,"delta":{"role":"assistant","content":"ok"},"finish_reason":null}]}`, model),
		fmt.Sprintf(`{"id":"c1","object":"chat.completion.chunk","created":1,"model":%q,"choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}`, model),
	}
	return "data: " + strings.Join(chunks, "\n\ndata: ") + "\n\ndata: [DONE]\n\n"
}

func TestTestReactHandlerSendsCustomHeaders(t *testing.T) {
	got := reactHeaders(t, customProbeHeaders(), false, "")
	assertCustomHeaders(t, got, "llmio-react-test")
}

func TestTestReactHandlerRejectsNonOpenAIStyle(t *testing.T) {
	setupTestHandlerDB(t, consts.StyleAnthropic, `{"base_url":"http://example.invalid"}`, "", nil, false)

	w := probeRequest(TestReactHandler, "")

	if body := w.Body.String(); !strings.Contains(body, "该测试仅支持 OpenAI 类型") {
		t.Errorf("非 OpenAI 类型应明确拒绝，实际 %q", body)
	}
}

func TestFindChatModelRejectsConflictingHeaders(t *testing.T) {
	setupTestHandlerDB(t, consts.StyleOpenAI, `{}`, "", map[string]string{"X-Test": "first", "x-test": "second"}, false)
	if _, err := FindChatModel(t.Context(), "1"); err == nil {
		t.Fatal("probe must reject conflicting headers")
	}
}

// 断言 FindChatModel 把自定义头与透传开关一并取出——两个端点都靠它拿配置。
func TestFindChatModelCarriesHeaderConfig(t *testing.T) {
	setupTestHandlerDB(t, consts.StyleOpenAI, `{"base_url":"http://example.invalid","api_key":"k"}`, "http://proxy.invalid:8080",
		map[string]string{"X-Tag": "v"}, true)

	chatModel, err := FindChatModel(t.Context(), "1")
	if err != nil {
		t.Fatalf("FindChatModel: %v", err)
	}
	if chatModel.CustomerHeaders["X-Tag"] != "v" {
		t.Errorf("CustomerHeaders = %v", chatModel.CustomerHeaders)
	}
	if chatModel.WithHeader == nil || !*chatModel.WithHeader {
		t.Error("WithHeader 未取出")
	}
	if chatModel.Proxy != "http://proxy.invalid:8080" {
		t.Errorf("Proxy = %q", chatModel.Proxy)
	}

	// ChatModel 的 JSON 形态是前端契约的一部分，字段名错了前端会静默拿不到值
	raw, err := json.Marshal(chatModel)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	for _, key := range []string{`"with_header"`, `"customer_headers"`, `"proxy"`} {
		if !strings.Contains(string(raw), key) {
			t.Errorf("序列化结果缺少 %s：%s", key, raw)
		}
	}
}

func assertAdminTokenStripped(t *testing.T, got http.Header) {
	t.Helper()
	if leaked := got.Get("X-LLMIO-Admin-Token"); leaked != "" {
		t.Fatalf("leaked X-LLMIO-Admin-Token=%q to upstream", leaked)
	}
	if v := got.Get("X-From-Client"); v != "1" {
		t.Errorf("X-From-Client = %q, want 1", v)
	}
}

func TestProviderTestHandlerStripsAdminTokenHeader(t *testing.T) {
	assertAdminTokenStripped(t, connectivityHeaders(t, nil, true, "console-admin-secret"))
}

func TestTestReactHandlerStripsAdminTokenHeader(t *testing.T) {
	assertAdminTokenStripped(t, reactHeaders(t, nil, true, "console-admin-secret"))
}

package handler

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/atopos31/llmio/consts"
	"github.com/atopos31/llmio/middleware"
	"github.com/atopos31/llmio/models"
	"github.com/atopos31/llmio/privacy"
	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
	"gorm.io/gorm"
)

const (
	exitTicket = "d7966e5b234f1f02b7abc88fe6d13744"
	exitAuth   = "Authorization: Bearer "
	exitCaller = "caller-only-41d7"
	exitError  = "upstream-only-8adc"
)

const sampleAddress = "alice@company.cn"
const sampleChat = `{"model":"m-test","messages":[{"role":"user","content":"alice@company.cn"}]}`

const countExitRoute = "/anthropic/v1/messages/count_tokens"

type gatewayProtocol struct {
	style, route       string
	handler            gin.HandlerFunc
	request, inputPath string
	reply, outputPath  string
	delta, deltaPath   string
	sampleReply        string
}

const exitMessages = `{"model":"m-test","messages":[{"role":"user","content":%q}]}`

var (
	chatProtocol = gatewayProtocol{consts.StyleOpenAI, "/v1/chat/completions", ChatCompletionsHandler, exitMessages, "messages.0.content",
		`{"choices":[{"index":0,"message":{"role":"assistant","content":%q},"finish_reason":"stop"}],"usage":{"prompt_tokens":4,"completion_tokens":3,"total_tokens":7}}`, "choices.0.message.content",
		`{"choices":[{"index":0,"delta":{"content":%q}}]}`, "choices.0.delta.content",
		`{"choices":[{"message":{"content":"%s"}}],"usage":{"total_tokens":3}}`}
	messagesProtocol = gatewayProtocol{consts.StyleAnthropic, "/anthropic/v1/messages", Messages, exitMessages, "messages.0.content",
		`{"type":"message","role":"assistant","content":[{"type":"text","text":%q}],"stop_reason":"end_turn","usage":{"input_tokens":4,"output_tokens":3}}`, "content.0.text",
		`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":%q}}`, "delta.text",
		`{"content":[{"type":"text","text":"%s"}],"usage":{"input_tokens":3}}`}
	responsesProtocol = gatewayProtocol{consts.StyleOpenAIRes, "/openai/v1/responses", ResponsesHandler, `{"model":"m-test","input":%q}`, "input",
		`{"output":[{"type":"message","content":[{"type":"output_text","text":%q}]}],"usage":{"total_tokens":7}}`, "output.0.content.0.text",
		`{"type":"response.output_text.delta","output_index":0,"content_index":0,"delta":%q}`, "delta",
		`{"output":[{"type":"message","content":[{"type":"output_text","text":"%s"}]}],"usage":{"total_tokens":3}}`}
	geminiProtocol = gatewayProtocol{consts.StyleGemini, "/gemini/v1beta/models/*modelAction", GeminiGenerateContentHandler, `{"contents":[{"role":"user","parts":[{"text":%q}]}]}`, "contents.0.parts.0.text",
		`{"candidates":[{"content":{"parts":[{"text":%q}]}}],"usageMetadata":{"totalTokenCount":7}}`, "candidates.0.content.parts.0.text",
		`{"candidates":[{"index":0,"content":{"parts":[{"text":%q}]}}]}`, "candidates.0.content.parts.0.text",
		`{"candidates":[{"content":{"parts":[{"text":"%s"}]}}],"usageMetadata":{"totalTokenCount":3}}`}
	decisionsProtocol = gatewayProtocol{consts.StyleOpenAIDecisions, "/openai/v1/decisions", DecisionsHandler, `{"model":"m-test","input":%q,"questions":[{"type":"predicate","instructions":"Refund?"}]}`, "input",
		`{"answers":[{"type":"refusal","refusal":%q}],"usage":{"total_tokens":7}}`, "answers.0.refusal", "", "",
		`{"answers":[{"type":"refusal","refusal":"%s"}],"usage":{"total_tokens":3}}`}
	countProtocol = gatewayProtocol{style: "count_tokens", route: countExitRoute, handler: CountTokens, request: exitMessages, inputPath: "messages.0.content", sampleReply: `{"input_tokens":3,"echo":"%s"}`}
)

var gatewayMatrix = []gatewayProtocol{chatProtocol, messagesProtocol, geminiProtocol, responsesProtocol, decisionsProtocol, countProtocol}

type exitRoute struct {
	name             string
	client, upstream gatewayProtocol
}

var exitRoutes = []exitRoute{
	{consts.StyleOpenAI, chatProtocol, chatProtocol},
	{"openai_to_anthropic", chatProtocol, messagesProtocol},
	{"anthropic_to_openai", messagesProtocol, chatProtocol},
	{consts.StyleAnthropic, messagesProtocol, messagesProtocol},
	{consts.StyleOpenAIRes, responsesProtocol, responsesProtocol},
	{consts.StyleGemini, geminiProtocol, geminiProtocol},
	{consts.StyleOpenAIDecisions, decisionsProtocol, decisionsProtocol},
}

func (p gatewayProtocol) sampleServer(t *testing.T, reply func(http.ResponseWriter, string)) *privacyPeer {
	t.Helper()
	return privacyUpstream(t, func(w http.ResponseWriter, r privacyRequest) {
		tag := r.get(p.inputPath).Str
		if !strings.HasPrefix(tag, privacy.Prefix) || strings.Contains(r.body, sampleAddress) || strings.Contains(fmt.Sprint(r.Header), "caller-secret") {
			t.Error("unsafe outbound payload or headers")
			return
		}
		reply(w, tag)
	})
}

func (p gatewayProtocol) setup(t *testing.T, url string) privacy.Config {
	t.Helper()
	cfg := setupPrivacyScope(t, url, "expanded", syntheticSQLite)
	if p.style == "count_tokens" {
		configureCounter(t, url, "test")
	} else {
		requireNoError(t, models.DB.Model(&models.Provider{}).Where("type = ?", consts.StyleOpenAI).Update("type", p.style).Error)
	}
	return cfg
}

func gatewayContext(ctx context.Context) context.Context {
	ctx = context.WithValue(ctx, consts.ContextKeyAllowAllModel, true)
	ctx = context.WithValue(ctx, consts.ContextKeyAuthKeyID, uint(42))
	return context.WithValue(ctx, consts.ContextKeyAuthKeyIOLog, true)
}

func gatewayRequest(f gin.HandlerFunc, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequestWithContext(gatewayContext(context.Background()), "POST", "/", strings.NewReader(body))
	for _, k := range []string{"User-Agent", "Cookie", "X-Trace", "Baggage", "X-Forwarded-For", "X-Api-Key", "Authorization"} {
		req.Header.Set(k, "caller-secret")
	}
	return callHandler(f, req, gin.Param{Key: "modelAction", Value: "m-test:generateContent"})
}

func (p gatewayProtocol) payload(text string, stream bool) string {
	body := fmt.Sprintf(p.request, text)
	if stream && p.style != consts.StyleGemini {
		return `{"stream":true,` + body[1:]
	}
	return body
}

func (p gatewayProtocol) send(router *gin.Engine, text string, stream bool) *httptest.ResponseRecorder {
	path := p.route
	if p.style == consts.StyleGemini {
		action := "generateContent"
		if stream {
			action = "streamGenerateContent"
		}
		path = strings.Replace(path, "*modelAction", "m-test:"+action, 1)
	}
	return exitRequest(router, path, p.payload(text, stream))
}

func exitRequest(router *gin.Engine, path, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest("POST", path+"?debug="+exitCaller, strings.NewReader(body))
	for _, name := range []string{"Authorization", "User-Agent", "Cookie", "X-Session-Id", "Baggage", "X-Forwarded-For", "X-Api-Key", "X-Goog-Api-Key"} {
		req.Header.Set(name, exitCaller)
	}
	return serveRequest(router, req)
}

func (p gatewayProtocol) router() *gin.Engine {
	router := gin.New()
	router.Use(middleware.AccessLog())
	router.POST(p.route, func(c *gin.Context) {
		c.Request = c.Request.WithContext(gatewayContext(c.Request.Context()))
		p.handler(c)
	})
	admin := router.Group("/api", middleware.Auth("admin"))
	RegisterPrivacy(admin, true)
	admin.GET("/logs", GetRequestLogs)
	admin.GET("/io/:id", GetChatIO)
	return router
}

type privacyPeer struct {
	*httptest.Server
	calls atomic.Int32
}

type privacyRequest struct {
	*http.Request
	body    string
	attempt int32
}

func privacyUpstream(t *testing.T, respond func(http.ResponseWriter, privacyRequest)) *privacyPeer {
	t.Helper()
	peer := new(privacyPeer)
	peer.Server = relayServer(t, func(w http.ResponseWriter, r *http.Request) {
		attempt := peer.calls.Add(1)
		raw, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("upstream attempt %d: read request: %v", attempt, err)
			w.WriteHeader(500)
			return
		}
		respond(w, privacyRequest{r, string(raw), attempt})
	})
	return peer
}

func (r privacyRequest) get(path string) gjson.Result {
	return gjson.Get(r.body, path)
}

func (r privacyRequest) text(field string) string {
	v := r.get(field)
	if v.IsArray() {
		return v.Get("0.text").Str
	}
	return v.Str
}

func (r privacyRequest) stream() bool {
	return r.get("stream").Bool() || strings.HasSuffix(r.URL.Path, ":streamGenerateContent")
}

func (r privacyRequest) checkExit(t *testing.T, where, field string) string {
	t.Helper()
	checkPrivateExit(t, where, fmt.Sprint(r.Method, r.Host, r.RequestURI, r.Header, r.body, r.Trailer))
	text := r.text(field)
	if !strings.Contains(text, exitAuth+privacy.Prefix) {
		t.Errorf("missing marker at %s (%s), attempt %d", where, field, r.attempt)
	}
	return text
}

func sampleStream(t *testing.T, reply func(http.ResponseWriter, string)) *httptest.ResponseRecorder {
	t.Helper()
	up := chatProtocol.sampleServer(t, func(w http.ResponseWriter, tag string) {
		w.Header().Set("Content-Type", "text/event-stream")
		reply(w, tag)
	})
	publish(t, setupPrivacy(t, up.URL))
	return gatewayRequest(ChatCompletionsHandler, chatProtocol.payload(sampleAddress, true))
}

func storedChat(t *testing.T, reply string) privacy.Config {
	t.Helper()
	up := privacyUpstream(t, func(w http.ResponseWriter, r privacyRequest) {
		fmt.Fprintf(w, reply, r.get(chatProtocol.inputPath).Str)
	})
	cfg := setupPrivacy(t, up.URL)
	cfg.Policies[0].Retention = "sanitized"
	return cfg
}

func checkPrivacyChatLog(t *testing.T, trace string, wantIO bool) models.ChatLog {
	t.Helper()
	if trace == "" {
		t.Fatal("missing chat trace")
	}
	log := privacyRows[models.ChatLog](t, models.DB.Where("trace_id = ?", trace), 1)[0]
	if log.Status != consts.StatusSuccess || log.ChatIO != wantIO {
		t.Fatalf("chat log %d: status=%s IO=%t, want success IO=%t", log.ID, log.Status, log.ChatIO, wantIO)
	}
	return log
}

func checkStoredChat(t *testing.T, mode string) models.ChatIO {
	t.Helper()
	w := gatewayRequest(ChatCompletionsHandler, sampleChat)
	checkGateway(t, mode, w, 200, sampleAddress)
	waitRelayLogs(t)
	log := checkPrivacyChatLog(t, w.Header().Get("X-LLMIO-Trace"), true)
	return privacyRows[models.ChatIO](t, models.DB.Where("log_id = ?", log.ID), 1)[0]
}

func writeSlowStream(w http.ResponseWriter, r privacyRequest, text string, stopped chan struct{}) {
	defer close(stopped)
	w.Header().Set("Content-Type", "text/event-stream")
	frame := fmt.Sprintf("data: "+chatProtocol.delta+"\n\n", text+strings.Repeat("x", 8192))
	for r.Context().Err() == nil {
		if _, err := io.WriteString(w, frame); err != nil {
			return
		}
		w.(http.Flusher).Flush()
	}
}

func readSlowStream(t *testing.T, ctx context.Context, gw *httptest.Server, path, input, want string) *http.Response {
	t.Helper()
	req, err := http.NewRequestWithContext(ctx, "POST", gw.URL+path, strings.NewReader(chatProtocol.payload(input, true)))
	requireNoError(t, err)
	res, err := gw.Client().Do(req)
	requireNoError(t, err)
	prefix := make([]byte, 160)
	if _, err = io.ReadFull(res.Body, prefix); err != nil || res.StatusCode != 200 || !bytes.Contains(prefix, []byte(want)) {
		res.Body.Close()
		t.Fatalf("slow stream prefix: HTTP %d restored=%t err=%v", res.StatusCode, bytes.Contains(prefix, []byte(want)), err)
	}
	return res
}

func checkAbsent(t *testing.T, where, data string, forbidden ...string) {
	t.Helper()
	for i, marker := range forbidden {
		if strings.Contains(data, marker) {
			t.Errorf("%s: exposed marker #%d", where, i+1)
		}
	}
}

func checkPrivateExit(t *testing.T, where, data string) {
	t.Helper()
	checkAbsent(t, where, data, exitTicket, exitCaller, exitError)
}

func checkGateway(t *testing.T, where string, w *httptest.ResponseRecorder, status int, required string, forbidden ...string) string {
	t.Helper()
	body := w.Body.String()
	if w.Code != status {
		t.Fatalf("%s: HTTP %d, want %d", where, w.Code, status)
	}
	if required != "" && !strings.Contains(body, required) {
		t.Fatalf("%s: missing required text", where)
	}
	checkAbsent(t, where, body, forbidden...)
	return body
}

type exitStep struct {
	name              string
	code              int
	outcome           string
	attempts, tickets int
}

func (step exitStep) checkReply(t *testing.T, w *httptest.ResponseRecorder) string {
	t.Helper()
	body := checkGateway(t, step.name, w, step.code, "")
	if n := strings.Count(body, exitTicket); n != step.tickets {
		t.Fatalf("%s: restored=%d, want %d", step.name, n, step.tickets)
	}
	checkPrivateExit(t, step.name, fmt.Sprint(w.Header(), strings.ReplaceAll(body, exitTicket, "")))
	return body
}

func checkBilling(t *testing.T, log models.ChatLog, status string, wantIO bool) {
	t.Helper()
	if log.Status != status || log.ChatIO != wantIO || status == consts.StatusSuccess && log.TotalTokens != 7 {
		t.Errorf("log %d: backup=%t status match=%t IO=%t tokens=%d, want %s IO=%t", log.ID, log.Backup, log.Status == status, log.ChatIO, log.TotalTokens, status, wantIO)
	}
}

func checkCalls(t *testing.T, where string, want int32, peers ...*privacyPeer) {
	t.Helper()
	for i, peer := range peers {
		if got := peer.calls.Load(); got != want {
			t.Fatalf("%s: peer %d calls=%d, want %d", where, i+1, got, want)
		}
	}
}

func checkNoRows(t *testing.T, tables ...any) {
	t.Helper()
	for _, table := range tables {
		var n int64
		requireNoError(t, models.DB.Model(table).Count(&n).Error)
		if n != 0 {
			t.Fatalf("unexpected %T rows: %d", table, n)
		}
	}
}

func privacyRows[T any](t *testing.T, db *gorm.DB, want int) []T {
	t.Helper()
	var rows []T
	requireNoError(t, db.Find(&rows).Error)
	if len(rows) != want {
		t.Fatalf("%T: got %d rows, want %d", rows, len(rows), want)
	}
	return rows
}

func (p gatewayProtocol) checkAudit(t *testing.T, ev models.PrivacyEvent, outcome string, attempts int) {
	t.Helper()
	if ev.Protocol != p.style || ev.KeyID != 42 || ev.Outcome != outcome || ev.Attempts != attempts {
		t.Errorf("audit %s/%s: protocol match=%t key match=%t outcome match=%t attempts=%d want %d",
			p.style, outcome, ev.Protocol == p.style, ev.KeyID == 42, ev.Outcome == outcome, ev.Attempts, attempts)
	}
}

func checkExitAdmin(t *testing.T, router *gin.Engine, path, expected string) string {
	t.Helper()
	req := httptest.NewRequest("GET", "/api/"+path, nil)
	req.Header.Set("Authorization", "Bearer admin")
	w := serveRequest(router, req)
	view, _, _ := strings.Cut(path, "?")
	checkPrivateExit(t, view, fmt.Sprint(w.Header(), w.Body.String()))
	return checkGateway(t, view, w, 200, expected, privacy.Prefix)
}

func checkProjection(t *testing.T, row models.ChatIO, logID uint, forbidden ...string) {
	t.Helper()
	body := string(row.Input) + row.OfString + strings.Join(row.OfStringArray, "")
	if row.LogId != logID || !strings.Contains(body, "[REDACTED]") {
		t.Errorf("stored IO: log=%d want %d redacted=%t", row.LogId, logID, strings.Contains(body, "[REDACTED]"))
	}
	checkAbsent(t, "decoded SQLite IO", body, forbidden...)
}

func checkStoredExit(t *testing.T, router *gin.Engine, logID uint) models.ChatIO {
	t.Helper()
	row := privacyRows[models.ChatIO](t, models.DB, 1)[0]
	checkProjection(t, row, logID, exitTicket, exitCaller, exitError, privacy.Prefix)
	checkExitAdmin(t, router, fmt.Sprintf("io/%d", row.LogId), "[REDACTED]")
	return row
}

package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/atopos31/llmio/balancers"
	"github.com/atopos31/llmio/consts"
	"github.com/atopos31/llmio/middleware"
	"github.com/atopos31/llmio/models"
	"github.com/atopos31/llmio/privacy"
	"github.com/atopos31/llmio/service"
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

func checkPrivateExit(t *testing.T, where, data string) {
	t.Helper()
	for _, v := range []string{exitTicket, exitCaller, exitError} {
		if strings.Contains(data, v) {
			t.Errorf("plaintext at %s", where)
		}
	}
}

type exitProtocol struct {
	style, route       string
	handler            gin.HandlerFunc
	request, inputPath string
	reply, outputPath  string
	delta, deltaPath   string
}

const exitMessages = `{"model":"m-test","messages":[{"role":"user","content":%q}]}`

var generationExits = []exitProtocol{
	{consts.StyleOpenAI, "/v1/chat/completions", ChatCompletionsHandler, exitMessages, "messages.0.content",
		`{"choices":[{"index":0,"message":{"role":"assistant","content":%q},"finish_reason":"stop"}],"usage":{"prompt_tokens":4,"completion_tokens":3,"total_tokens":7}}`, "choices.0.message.content",
		`{"choices":[{"index":0,"delta":{"content":%q}}]}`, "choices.0.delta.content"},
	{consts.StyleAnthropic, "/anthropic/v1/messages", Messages, exitMessages, "messages.0.content",
		`{"type":"message","role":"assistant","content":[{"type":"text","text":%q}],"stop_reason":"end_turn","usage":{"input_tokens":4,"output_tokens":3}}`, "content.0.text",
		`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":%q}}`, "delta.text"},
	{consts.StyleOpenAIRes, "/openai/v1/responses", ResponsesHandler, `{"model":"m-test","input":%q}`, "input",
		`{"output":[{"type":"message","content":[{"type":"output_text","text":%q}]}],"usage":{"total_tokens":7}}`, "output.0.content.0.text",
		`{"type":"response.output_text.delta","output_index":0,"content_index":0,"delta":%q}`, "delta"},
	{consts.StyleGemini, "/gemini/v1beta/models/*modelAction", GeminiGenerateContentHandler, `{"contents":[{"role":"user","parts":[{"text":%q}]}]}`, "contents.0.parts.0.text",
		`{"candidates":[{"content":{"parts":[{"text":%q}]}}],"usageMetadata":{"totalTokenCount":7}}`, "candidates.0.content.parts.0.text",
		`{"candidates":[{"index":0,"content":{"parts":[{"text":%q}]}}]}`, "candidates.0.content.parts.0.text"},
	{consts.StyleOpenAIDecisions, "/openai/v1/decisions", DecisionsHandler, `{"model":"m-test","input":%q,"questions":[{"type":"predicate","instructions":"Refund?"}]}`, "input",
		`{"answers":[{"type":"refusal","refusal":%q}],"usage":{"total_tokens":7}}`, "answers.0.refusal", "", ""},
}

func exitRequest(router *gin.Engine, path, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest("POST", path+"?debug="+exitCaller, strings.NewReader(body))
	for _, name := range []string{"Authorization", "User-Agent", "Cookie", "X-Session-Id", "Baggage", "X-Forwarded-For", "X-Api-Key", "X-Goog-Api-Key"} {
		req.Header.Set(name, exitCaller)
	}
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	return w
}

func exitRouter(path string, handler gin.HandlerFunc) *gin.Engine {
	router := gin.New()
	router.Use(middleware.AccessLog())
	router.POST(path, func(c *gin.Context) {
		ctx := context.WithValue(c.Request.Context(), consts.ContextKeyAllowAllModel, true)
		ctx = context.WithValue(ctx, consts.ContextKeyAuthKeyIOLog, true)
		c.Request = c.Request.WithContext(context.WithValue(ctx, consts.ContextKeyAuthKeyID, uint(42)))
		handler(c)
	})
	admin := router.Group("/api", middleware.Auth("admin"))
	RegisterPrivacy(admin, true)
	admin.GET("/logs", GetRequestLogs)
	admin.GET("/io/:id", GetChatIO)
	return router
}

func checkExitAdmin(t *testing.T, router *gin.Engine, path, expected string) {
	t.Helper()
	w := httptest.NewRecorder()
	req := httptest.NewRequest("GET", "/api/"+path, nil)
	req.Header.Set("Authorization", "Bearer admin")
	router.ServeHTTP(w, req)
	checkPrivateExit(t, path, fmt.Sprint(w.Header(), w.Body.String()))
	if w.Code != 200 || !strings.Contains(w.Body.String(), expected) || strings.Contains(w.Body.String(), privacy.Prefix) {
		t.Errorf("incomplete management view %s: %d", path, w.Code)
	}
}

func exitInput(raw []byte, field string) string {
	v := gjson.GetBytes(raw, field)
	if v.IsArray() {
		return v.Get("0.text").Str
	}
	return v.Str
}

func captureExitRequest(t *testing.T, where string, r *http.Request, field string) []byte {
	t.Helper()
	raw, err := io.ReadAll(r.Body)
	if err != nil {
		t.Error(err)
	}
	checkPrivateExit(t, where, fmt.Sprint(r.Method, r.Host, r.RequestURI, r.Header, string(raw), r.Trailer))
	if !strings.Contains(exitInput(raw, field), exitAuth+privacy.Prefix) {
		t.Errorf("missing marker at %s (%s)", where, field)
	}
	return raw
}

type exitRoute struct {
	name             string
	client, upstream exitProtocol
}

func exitRoutes() []exitRoute {
	var routes []exitRoute
	for _, client := range generationExits {
		for _, up := range generationExits {
			name := client.style
			if client.style != up.style {
				if !(client.style == consts.StyleOpenAI && up.style == consts.StyleAnthropic ||
					client.style == consts.StyleAnthropic && up.style == consts.StyleOpenAI) {
					continue
				}
				name += "_to_" + up.style
			}
			routes = append(routes, exitRoute{name, client, up})
		}
	}
	return routes
}

// Capture real process descriptors, including output from the router, database
// and background writer. Never change the parent's global logger or file handles.
func TestPrivacyExitMatrix(t *testing.T) {
	scope := os.Getenv("LLMIO_TEST_EXIT_CHILD")
	if scope == "" {
		for _, mode := range []string{"expanded", "focused"} {
			t.Run(mode, func(t *testing.T) { captureExitMatrix(t, mode) })
		}
		return
	}
	gin.SetMode(gin.ReleaseMode)
	t.Setenv("DB_COMPRESS", "true")
	for _, tc := range exitRoutes() {
		t.Run(tc.name, func(t *testing.T) { checkGenerationExits(t, tc.client, tc.upstream, scope) })
	}
	if scope == "expanded" {
		t.Run("count_tokens", checkCountExits)
		t.Run("locked_writer_cancel", checkLockedWriterCancel)
	}
}

func captureExitMatrix(t *testing.T, scope string) {
	// Each scope has its own watchdog for serial SQLite migrations.
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestPrivacyExitMatrix$", "-test.v")
	cmd.Env = append(os.Environ(), "LLMIO_TEST_EXIT_CHILD="+scope)
	output, err := cmd.CombinedOutput()
	checkPrivateExit(t, "stdout/stderr", string(output))
	if ctx.Err() != nil {
		t.Fatalf("exit matrix child exceeded its total budget: %v", ctx.Err())
	}
	if err != nil || !bytes.Contains(output, []byte("falling back to backup")) || !bytes.Contains(output, []byte("/v1/chat/completions")) {
		if t.Failed() {
			t.Fatal("child failed; output withheld")
		}
		t.Fatalf("incomplete capture: %v\n%s", err, output)
	}
	for _, tc := range exitRoutes() {
		if !bytes.Contains(output, []byte(tc.client.route)) || !bytes.Contains(output, []byte("--- PASS: TestPrivacyExitMatrix/"+tc.name+" ")) {
			t.Fatal("missing child capture", tc.name)
		}
		t.Logf("%s: proxy, primary, backup, client, inflight, process logs, decoded IO and management clean", tc.name)
	}
	if scope == "focused" {
		return
	}
	if !bytes.Contains(output, []byte(countExitRoute)) || !bytes.Contains(output, []byte("--- PASS: TestPrivacyExitMatrix/count_tokens ")) {
		t.Fatal("missing count capture")
	}
	if !bytes.Contains(output, []byte("--- PASS: TestPrivacyExitMatrix/locked_writer_cancel ")) {
		t.Fatal("missing concurrent fault capture")
	}
	t.Log("slow reader canceled under SQLite lock; busy=1 pack_errors=1 billing=2 audit=2 sanitized TEXT=1")
	t.Log("count_tokens: count-only response, malformed upstream, redirect, block, revocation and audit clean")
}

func checkGenerationExits(t *testing.T, tc, up exitProtocol, scope string) {
	bridged := tc.style != up.style
	var primaryCalls, proxyCalls, backupCalls atomic.Int32
	var rateLimited atomic.Bool
	primary := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		primaryCalls.Add(1)
		captureExitRequest(t, "primary", r, up.inputPath)
		w.Header().Set("X-Internal", exitError)
		if rateLimited.Load() {
			http.Error(w, exitError+" "+exitTicket, 429)
			return
		}
		http.Error(w, exitError+" "+exitTicket, 502)
	}))
	defer primary.Close()
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		proxyCalls.Add(1)
		body := captureExitRequest(t, "proxy", r, up.inputPath)
		if !strings.HasPrefix(r.RequestURI, primary.URL+"/") {
			t.Error("wrong proxy target")
			w.WriteHeader(400)
			return
		}
		req := r.Clone(r.Context())
		req.RequestURI = ""
		req.Body = io.NopCloser(bytes.NewReader(body))
		res, err := primary.Client().Transport.RoundTrip(req)
		if err != nil {
			t.Error(err)
			w.WriteHeader(502)
			return
		}
		defer res.Body.Close()
		w.Header().Set("X-Internal", res.Header.Get("X-Internal"))
		w.WriteHeader(res.StatusCode)
		io.Copy(w, res.Body)
	}))
	defer proxy.Close()
	readyForBody := make(chan struct{})
	pause := func(w http.ResponseWriter, r *http.Request) {
		w.(http.Flusher).Flush()
		select {
		case <-r.Context().Done():
		case <-time.After(5 * time.Second):
			t.Error("inflight check timed out")
		case <-readyForBody:
		}
	}
	backup := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		attempt := backupCalls.Add(1)
		body := captureExitRequest(t, "backup", r, up.inputPath)
		w.Header().Set("X-Internal", exitError)
		if attempt == 3 {
			// A successful HTTP status must not release an embedded error.
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprintf(w, `{"error":{"message":"%s %s"}}`, exitError, exitTicket)
			return
		}
		if attempt == 2 {
			if tc.style == consts.StyleOpenAIDecisions {
				http.Error(w, exitError+" "+exitTicket, 422)
				return
			}
			if !gjson.GetBytes(body, "stream").Bool() && !strings.HasSuffix(r.URL.Path, ":streamGenerateContent") {
				t.Error("stream lost during failover")
			}
			// End in a partial error after a valid marker split across two events.
			_, tag, ok := strings.Cut(exitInput(body, up.inputPath), exitAuth)
			if !ok || len(tag) < 10 {
				t.Error("missing split marker")
				return
			}
			w.Header().Set("Content-Type", "text/event-stream")
			if bridged {
				pause(w, r)
			}
			for _, chunk := range []string{"accepted " + tag[:9], tag[9:]} {
				fmt.Fprintf(w, "data: "+up.delta+"\n\n", chunk)
				w.(http.Flusher).Flush()
			}
			io.WriteString(w, `data: {"error":{"message":"`+exitError+" "+exitTicket)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(200)
		w.(http.Flusher).Flush()
		if !bridged {
			pause(w, r)
		}
		fmt.Fprintf(w, up.reply, exitInput(body, up.inputPath))
	}))
	defer backup.Close()
	cfg := setupPrivacyScope(t, primary.URL, scope)
	db := models.DB
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(db.AutoMigrate(&models.AuthKey{}))
	var link models.ModelWithProvider
	must(db.First(&link).Error)
	must(db.Model(&models.Model{}).Where("id = ?", link.ModelID).Update("max_retry", 2).Error)
	must(db.Model(&models.Provider{}).Where("id = ?", link.ProviderID).Updates(map[string]any{"proxy": proxy.URL, "type": up.style}).Error)
	alt := models.Provider{Name: "backup", Type: up.style, Config: `{"base_url":"` + backup.URL + `","api_key":"sk-test"}`}
	must(db.Create(&alt).Error)
	must(db.Create(&models.ModelWithProvider{ModelID: link.ModelID, ProviderID: alt.ID, ProviderModel: "backup-model", Weight: 1, Status: new(true), Backup: new(true)}).Error)
	cfg.Policies[0].Retention = "sanitized"
	publish(t, cfg)

	router := exitRouter(tc.route, tc.handler)
	send := func(stream bool) *httptest.ResponseRecorder {
		path := tc.route
		raw := fmt.Sprintf(tc.request, strings.Repeat("safe filler ", 160)+"\n"+exitAuth+exitTicket)
		if tc.style == consts.StyleGemini {
			action := "generateContent"
			if stream {
				action = "streamGenerateContent"
			}
			path = strings.Replace(path, "*modelAction", "m-test:"+action, 1)
		} else if stream {
			raw = `{"stream":true,` + raw[1:]
		}
		return exitRequest(router, path, raw)
	}
	// Non-streaming bridges consume the whole response before registering
	// the inflight log. Pause the SSE attempt for those routes instead.
	sendChecked := func(stream, pause bool) *httptest.ResponseRecorder {
		if !pause {
			return send(stream)
		}
		done := make(chan *httptest.ResponseRecorder, 1)
		go func() { done <- send(stream) }()
		waitFor(t, "backup inflight", func() bool {
			for _, row := range service.RunningLogs() {
				if row.Backup && row.Status == consts.StatusRunning {
					return true
				}
			}
			return false
		})
		inflight, err := json.Marshal(service.RunningLogs())
		must(err)
		checkPrivateExit(t, "inflight", string(inflight))
		checkExitAdmin(t, router, "logs", "backup-model")
		close(readyForBody)
		return <-done
	}
	success := sendChecked(false, !bridged)
	if success.Code != 200 || strings.Count(success.Body.String(), exitTicket) != 1 || !strings.HasSuffix(gjson.Get(success.Body.String(), tc.outputPath).Str, exitAuth+exitTicket) || strings.Contains(success.Body.String(), privacy.Prefix) {
		t.Fatal("missing authorized restoration", success.Code)
	}
	checkPrivateExit(t, "authorized response", fmt.Sprint(success.Header(), strings.ReplaceAll(success.Body.String(), exitTicket, "")))
	if bridged {
		waitFor(t, "completed non-streaming log", func() bool { return len(service.RunningLogs()) == 0 })
	}
	broken := sendChecked(tc.delta != "", bridged)
	brokenOutcome := "stream_failed"
	if tc.style == consts.StyleOpenAIDecisions {
		brokenOutcome = "failed"
		checkPrivateExit(t, "decision input error", fmt.Sprint(broken.Header(), broken.Body.String()))
		if broken.Code != 422 || gjson.Get(broken.Body.String(), "error.type").Str != "upstream_rejected_input" {
			t.Fatal("invalid decision error", broken.Code)
		}
	} else {
		var text strings.Builder
		for line := range strings.SplitSeq(broken.Body.String(), "\n") {
			if data, ok := strings.CutPrefix(line, "data: "); ok {
				text.WriteString(gjson.Get(data, tc.deltaPath).Str)
			}
		}
		if broken.Code != 200 || text.String() != "accepted "+exitTicket || strings.Contains(broken.Body.String(), privacy.Prefix) || strings.Count(broken.Body.String(), exitTicket) != 1 {
			t.Fatal("wrong split marker restoration before stream failure", broken.Code)
		}
		checkPrivateExit(t, "broken stream", fmt.Sprint(broken.Header(), strings.ReplaceAll(broken.Body.String(), exitTicket, "")))
		if bridged && (strings.Contains(broken.Body.String(), "[DONE]") || strings.Contains(broken.Body.String(), "message_stop")) {
			t.Error("bridge synthesized success after a truncated error")
		}
	}
	failed := send(false)
	checkPrivateExit(t, "embedded error", fmt.Sprint(failed.Header(), failed.Body.String()))
	if failed.Code != 502 || gjson.Get(failed.Body.String(), "error.type").Str != "privacy_restore_failed" {
		t.Fatal("expected a generic gateway error", failed.Code)
	}
	if primaryCalls.Load() != 3 || proxyCalls.Load() != 3 || backupCalls.Load() != 3 {
		t.Fatal("missing capture before blocking")
	}
	// Finish the prior phase before publishing a new policy. Lock contention
	// is exercised separately by checkLockedWriterCancel.
	if err := service.FlushLogWriter(t.Context()); err != nil {
		t.Fatal(err)
	}
	cfg.Policies[0].Actions = map[string]privacy.Action{"TOKEN": {Action: "block"}}
	publish(t, cfg)
	blocked := send(false)
	checkPrivateExit(t, "blocked response", fmt.Sprint(blocked.Header(), blocked.Body.String()))
	if blocked.Code != 400 || !strings.Contains(blocked.Body.String(), "privacy_blocked") || primaryCalls.Load() != 3 || proxyCalls.Load() != 3 || backupCalls.Load() != 3 {
		t.Fatalf("status=%d primary=%d proxy=%d backup=%d", blocked.Code, primaryCalls.Load(), proxyCalls.Load(), backupCalls.Load())
	}
	waitFor(t, "terminal logs", func() bool { return len(service.RunningLogs()) == 0 })
	flushAsyncLogs(t)
	var logs []models.ChatLog
	var events []models.PrivacyEvent
	var ios []models.ChatIO
	must(db.Find(&logs).Error)
	must(db.Find(&events).Error)
	must(db.Find(&ios).Error)
	if len(events) != 4 || len(logs) != 6 {
		t.Fatalf("audit=%d billing=%d", len(events), len(logs))
	}
	data, err := json.Marshal([]any{events, logs})
	must(err)
	checkPrivateExit(t, "billing and audit", string(data))
	var successID uint
	for _, row := range logs {
		if row.Style != tc.style || row.UpstreamStyle != up.style {
			t.Errorf("unexpected route %q to %q", row.Style, row.UpstreamStyle)
		}
		if row.Backup && row.TraceID == success.Header().Get("X-LLMIO-Trace") {
			successID = row.ID
			if row.Status != consts.StatusSuccess || row.TotalTokens != 7 || !row.ChatIO {
				t.Error("backup usage or IO missing")
			}
		} else if row.Status != consts.StatusError || row.ChatIO {
			t.Errorf("failed attempt: backup=%t status=%s io=%t", row.Backup, row.Status, row.ChatIO)
		}
	}
	for _, expected := range []struct {
		response *httptest.ResponseRecorder
		outcome  string
		attempts int
	}{
		{success, "ok", 2}, {broken, brokenOutcome, 2}, {failed, "privacy_restore_failed", 2}, {blocked, "privacy_blocked", 0},
	} {
		trace := expected.response.Header().Get("X-LLMIO-Trace")
		if trace == "" {
			t.Fatal("missing trace")
		}
		checkExitAdmin(t, router, "privacy/events?trace="+trace, `"outcome":"`+expected.outcome+`"`)
		var event models.PrivacyEvent
		must(db.Where("trace = ?", trace).First(&event).Error)
		if event.Protocol != tc.style || event.KeyID != 42 {
			t.Errorf("unexpected protocol/key: %s/%d", event.Protocol, event.KeyID)
		}
		if event.Attempts != expected.attempts {
			t.Errorf("%s attempts=%d", expected.outcome, event.Attempts)
		}
	}
	checkExitAdmin(t, router, "logs", success.Header().Get("X-LLMIO-Trace"))
	if len(ios) != 1 || ios[0].LogId != successID {
		t.Fatalf("expected IO only for successful backup, got %d rows", len(ios))
	}
	var storage string
	must(db.Raw("SELECT typeof(input) FROM chat_ios WHERE log_id = ?", successID).Row().Scan(&storage))
	if storage != "blob" || !strings.Contains(ios[0].OfString, "[REDACTED]") {
		t.Error("expected compressed input and sanitized output")
	}
	for _, row := range ios {
		body := string(row.Input) + row.OfString + strings.Join(row.OfStringArray, "")
		checkPrivateExit(t, "decoded SQLite IO", body)
		if !strings.Contains(body, "[REDACTED]") || strings.Contains(body, privacy.Prefix) {
			t.Error("unsafe projection")
		}
		checkExitAdmin(t, router, fmt.Sprintf("io/%d", row.LogId), "[REDACTED]")
	}

	if bridged || tc.style != consts.StyleOpenAI {
		return
	}
	// Run inside the isolated child so open circuits cannot affect other test databases.

	rateLimited.Store(true)
	must(db.Model(&models.Model{}).Where("id = ?", link.ModelID).Updates(map[string]any{"max_retry": balancers.MaxFailures + 1, "breaker": true}).Error)
	service.InvalidateModelRouteCache()
	cfg.Policies[0].Actions = nil
	publish(t, cfg)
	startPrimary, startBackup := primaryCalls.Load(), backupCalls.Load()
	for i := range 2 {
		w := send(false)
		if w.Code != 200 || strings.Count(w.Body.String(), exitTicket) != 1 || strings.Contains(w.Body.String(), exitError) {
			t.Fatalf("request %d: status=%d primary=%d backup=%d", i, w.Code, primaryCalls.Load()-startPrimary, backupCalls.Load()-startBackup)
		}
		checkPrivateExit(t, "breaker response", fmt.Sprint(w.Header(), strings.ReplaceAll(w.Body.String(), exitTicket, "")))
		if primaryCalls.Load()-startPrimary != int32(balancers.MaxFailures) || backupCalls.Load()-startBackup != int32(i+1) {
			t.Fatal("expected only eligible backup after circuit opened")
		}
	}
	// Revoke the backup while the primary is still open. The previously
	// successful cached route must not override this narrower policy.
	cfg.Policies[0].Associations = []uint{link.ID}
	publish(t, cfg)
	w := send(false)
	checkPrivateExit(t, "exhausted pool", fmt.Sprint(w.Header(), w.Body.String()))
	if w.Code != 503 || backupCalls.Load() != startBackup+2 || primaryCalls.Load() != startPrimary+int32(balancers.MaxFailures) {
		t.Error("no permitted provider: expected zero dispatches and 503", w.Code)
	}
}

const countExitRoute = "/anthropic/v1/messages/count_tokens"

// The dedicated counter has no proxy/backup pool, billing row or message
// restoration. Only a single validated count may leave the gateway.
func checkCountExits(t *testing.T) {
	var calls, redirected atomic.Int32
	trap := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		redirected.Add(1)
		w.WriteHeader(500)
	}))
	defer trap.Close()
	cases := []struct {
		name, body string
		code       int
		outcome    string
	}{
		{"success", `{"input_tokens":7,"echo":"` + exitTicket + `","debug":"` + exitError + `"}`, 200, "ok"},
		{"redirect", "", 502, "privacy_restore_failed"},
		{"broken", `{"input_tokens":7,"note":"` + exitError, 502, "privacy_restore_failed"},
		{"embedded error", `{"input_tokens":7,"error":{"message":"` + exitTicket + `"}}`, 502, "privacy_restore_failed"},
		{"error envelope", `{"type":"error","input_tokens":7}`, 502, "privacy_restore_failed"},
		{"failed status", `{"input_tokens":7,"status":"failed"}`, 502, "privacy_restore_failed"},
		{"missing", `{"usage":{"input_tokens":7}}`, 502, "privacy_restore_failed"},
		{"string", `{"input_tokens":"7"}`, 502, "privacy_restore_failed"},
		{"fraction", `{"input_tokens":-0.5}`, 502, "privacy_restore_failed"},
		{"overflow", `{"input_tokens":18446744073709551617}`, 502, "privacy_restore_failed"},
		{"duplicate", `{"input_tokens":7,"input\u005ftokens":9}`, 502, "privacy_restore_failed"},
	}
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		idx := int(calls.Add(1)) - 1
		captureExitRequest(t, "count_tokens", r, "messages.0.content")
		if idx >= len(cases) || r.URL.Path != "/messages/count_tokens" || r.URL.RawQuery != "" {
			t.Error("unexpected count request")
			w.WriteHeader(500)
			return
		}
		w.Header().Set("X-Internal", exitError)
		if cases[idx].name == "redirect" {
			http.Redirect(w, r, trap.URL+"/?debug="+exitError, 307)
			return
		}
		io.WriteString(w, cases[idx].body)
	}))
	defer up.Close()
	cfg := setupPrivacy(t, up.URL)
	db := models.DB
	if err := db.Create(&models.Config{Key: models.KeyAnthropicCountTokens, Value: `{"base_url":"` + up.URL + `","api_key":"test"}`}).Error; err != nil {
		t.Fatal(err)
	}
	InvalidateCountTokensConfig()
	t.Cleanup(InvalidateCountTokensConfig)
	cfg.Destinations = []privacy.Destination{{Protocol: "count_tokens", BaseURL: up.URL, Domain: "counter"}}
	cfg.Policies[0].Domains = []string{"counter"}
	cfg.Policies[0].Retention = "sanitized"
	publish(t, cfg)
	router := exitRouter(countExitRoute, CountTokens)
	check := func(name string, code int, outcome string, attempts int) {
		t.Helper()
		w := exitRequest(router, countExitRoute, fmt.Sprintf(exitMessages, exitAuth+exitTicket))
		checkPrivateExit(t, name, fmt.Sprint(w.Header(), w.Body.String()))
		trace := w.Header().Get("X-LLMIO-Trace")
		if trace == "" || w.Code != code || strings.Contains(w.Body.String(), privacy.Prefix) {
			t.Errorf("%s: HTTP %d, want %d", name, w.Code, code)
		}
		if code == 200 && w.Body.String() != `{"input_tokens":7}` || code != 200 && gjson.Get(w.Body.String(), "error.type").Str != outcome {
			t.Errorf("%s: expected only count or safe error", name)
		}
		flushAsyncLogs(t)
		var ev models.PrivacyEvent
		if err := db.Where("trace = ?", trace).First(&ev).Error; err != nil || ev.Outcome != outcome || ev.Protocol != "count_tokens" || ev.KeyID != 42 || ev.Attempts != attempts || ev.Restored != 0 {
			t.Errorf("%s: audit outcome=%q attempts=%d err=%v", name, ev.Outcome, ev.Attempts, err)
		}
		checkExitAdmin(t, router, "privacy/events?trace="+trace, trace)
	}
	for _, tc := range cases {
		check(tc.name, tc.code, tc.outcome, 1)
	}
	cfg.Policies[0].Actions = map[string]privacy.Action{"TOKEN": {Action: "block"}}
	publish(t, cfg)
	check("blocked", 400, "privacy_blocked", 0)
	cfg.Policies[0].Actions = nil
	cfg.Destinations = nil
	publish(t, cfg)
	check("revoked", 503, "privacy_unavailable", 0)
	var events []models.PrivacyEvent
	if err := db.Find(&events).Error; err != nil || len(events) != len(cases)+2 {
		t.Fatalf("counter audit count=%d err=%v", len(events), err)
	}
	data, err := json.Marshal(events)
	if err != nil {
		t.Fatal(err)
	}
	checkPrivateExit(t, "counter audit", string(data))
	if calls.Load() != int32(len(cases)) || redirected.Load() != 0 || len(service.RunningLogs()) != 0 {
		t.Fatalf("count requests=%d redirect=%d", calls.Load(), redirected.Load())
	}
	for _, model := range []any{&models.ChatLog{}, &models.ChatIO{}} {
		var n int64
		if err := db.Model(model).Count(&n).Error; err != nil || n != 0 {
			t.Fatalf("counter wrote %T: n=%d err=%v", model, n, err)
		}
	}
}

// 两个请求共享同一个真实写入器：让慢读流保持在途，另一条大输入触发
// 写锁等待。只有客户端取消、上游退出且额度已归还后才放行写入器。
// 压缩块写入一直失败，重试必须先回滚，再仅用已脱敏的输入落 TEXT。
func checkLockedWriterCancel(t *testing.T) {
	ctx, stop := context.WithTimeout(t.Context(), 8*time.Second)
	defer stop()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	await := func(ch <-chan struct{}, what string) {
		t.Helper()
		select {
		case <-ch:
		case <-ctx.Done():
			t.Fatal("timeout: " + what)
		}
	}
	stopped := make(chan struct{})
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body := captureExitRequest(t, "concurrent upstream", r, "messages.0.content")
		text := exitInput(body, "messages.0.content")
		if !gjson.GetBytes(body, "stream").Bool() {
			fmt.Fprintf(w, `{"choices":[{"message":{"content":%q}}],"usage":{"total_tokens":7}}`, text)
			return
		}
		defer close(stopped)
		w.Header().Set("Content-Type", "text/event-stream")
		frame := fmt.Sprintf("data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":%q}}]}\n\n", text+strings.Repeat("x", 8192))
		for r.Context().Err() == nil {
			if _, err := io.WriteString(w, frame); err != nil {
				return
			}
			w.(http.Flusher).Flush()
		}
	}))
	defer up.Close()
	cfg := setupPrivacy(t, up.URL)
	cfg.Policies[0].Retention = "sanitized"
	publish(t, cfg)
	db := models.DB
	must(db.AutoMigrate(&models.BlockGroup{}, &models.Block{}))
	// 在组插入之后拒绝块索引，连同已经写入的组一并回滚。
	must(db.Exec(`CREATE TRIGGER fail_compressed_index BEFORE INSERT ON blocks BEGIN SELECT RAISE(ABORT,'injected block failure'); END`).Error)
	busy, resume := make(chan struct{}), make(chan struct{})
	// A deadline should fail the test, not release the blocked writer before
	// the assertions. Always unblock it on early exits, before fixture cleanup.
	resumeWriter := sync.OnceFunc(func() { close(resume) })
	defer resumeWriter()
	var busyCount, packErrors atomic.Int32
	must(db.Callback().Create().After("gorm:create").Register("test:compression_busy", func(tx *gorm.DB) {
		if tx.Error == nil {
			return
		}
		if strings.Contains(tx.Error.Error(), "injected block failure") {
			packErrors.Add(1)
		}
		if service.IsBusyErr(tx.Error) && busyCount.Add(1) == 1 {
			close(busy)
			<-resume
		}
	}))
	const route = "/v1/chat/completions"
	router := exitRouter(route, ChatCompletionsHandler)
	gw := httptest.NewServer(router)
	defer gw.Close()
	clientCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	payload := fmt.Sprintf(exitMessages, exitAuth+exitTicket)
	req, err := http.NewRequestWithContext(clientCtx, "POST", gw.URL+route, strings.NewReader(`{"stream":true,`+payload[1:]))
	must(err)
	res, err := gw.Client().Do(req)
	must(err)
	defer res.Body.Close()
	prefix := make([]byte, 160)
	_, err = io.ReadFull(res.Body, prefix)
	must(err)
	if res.StatusCode != 200 || !bytes.Contains(prefix, []byte(exitTicket)) {
		t.Fatal("stream was not restored")
	}
	streamTrace := res.Header.Get("X-LLMIO-Trace")

	pool, err := db.DB()
	must(err)
	pool.SetMaxOpenConns(2)
	lock, err := pool.Conn(ctx)
	must(err)
	defer lock.Close()
	_, err = lock.ExecContext(ctx, "BEGIN IMMEDIATE")
	must(err)
	defer lock.ExecContext(context.Background(), "ROLLBACK")
	_, err = pool.ExecContext(ctx, "PRAGMA busy_timeout=5")
	must(err)
	fill := strings.Repeat("safe filler ", 1024) + "\n"
	ok := exitRequest(router, route, fmt.Sprintf(exitMessages, fill+exitAuth+exitTicket))
	okTrace := ok.Header().Get("X-LLMIO-Trace")
	if ok.Code != 200 || okTrace == "" || streamTrace == "" || okTrace == streamTrace || gjson.Get(ok.Body.String(), "choices.0.message.content").Str != fill+exitAuth+exitTicket {
		t.Fatal("missing successful response while locked", ok.Code)
	}
	await(busy, "SQLITE_BUSY")
	cancel()
	res.Body.Close()
	await(stopped, "upstream cancellation")
	waitFor(t, "lease release before writer recovery", func() bool {
		protectedTraffic.mu.Lock()
		defer protectedTraffic.mu.Unlock()
		return protectedTraffic.used == 0 && len(protectedTraffic.keys) == 0
	})
	running := service.RunningLogs()
	inflight := make(map[string]bool)
	for _, row := range running {
		inflight[row.TraceID] = true
	}
	if len(running) != 2 || !inflight[streamTrace] || !inflight[okTrace] || ctx.Err() != nil {
		t.Fatalf("inflight while locked=%d stream=%s:%t completed=%s:%t busy=%d ctx=%v",
			len(running), streamTrace, inflight[streamTrace], okTrace, inflight[okTrace], busyCount.Load(), ctx.Err())
	}
	raw, err := json.Marshal(running)
	must(err)
	checkPrivateExit(t, "locked writer inflight", string(raw))
	_, err = lock.ExecContext(ctx, "ROLLBACK")
	must(err)
	resumeWriter()
	must(service.FlushLogWriter(ctx))
	var logs []models.ChatLog
	var events []models.PrivacyEvent
	var ios []models.ChatIO
	must(db.Find(&logs).Error)
	must(db.Find(&events).Error)
	must(db.Find(&ios).Error)
	t.Logf("busy=%d pack_errors=%d billing=%d audit=%d io=%d", busyCount.Load(), packErrors.Load(), len(logs), len(events), len(ios))
	if len(logs) != 2 || len(events) != 2 || len(ios) != 1 || busyCount.Load() != 1 || packErrors.Load() != 1 || len(service.RunningLogs()) != 0 {
		t.Fatal("missing or duplicate records after recovery")
	}
	want := map[string]string{streamTrace: "stream_failed", okTrace: "ok"}
	for _, event := range events {
		if event.Attempts != 1 || event.Outcome != want[event.Trace] {
			t.Error("wrong terminal audit", event.Outcome)
		}
	}
	for _, row := range logs {
		delete(want, row.TraceID)
		switch row.TraceID {
		case streamTrace:
			if row.Status != consts.StatusError || row.ChatIO {
				t.Error("canceled stream retained IO or marked successful")
			}
		case okTrace:
			if row.Status != consts.StatusSuccess || !row.ChatIO || row.TotalTokens != 7 || row.ID != ios[0].LogId {
				t.Error("wrong success billing")
			}
		default:
			t.Fatal("unrecognized trace")
		}
	}
	if len(want) != 0 {
		t.Fatal("missing billing trace")
	}
	var storage, input string
	var groups, blocks int
	must(db.Raw("SELECT typeof(input),input,(SELECT count(*) FROM block_groups),(SELECT count(*) FROM blocks) FROM chat_ios").Row().Scan(&storage, &input, &groups, &blocks))
	// 日志投影还会遮盖 Authorization 后的认证方案，出站请求只替换令牌。
	wantText := fill + "Authorization: [REDACTED] [REDACTED]"
	if storage != "text" || groups != 0 || blocks != 0 || gjson.Get(input, "messages.0.content").Str != wantText || gjson.Get(ios[0].OfString, "choices.0.message.content").Str != wantText {
		t.Fatalf("incorrect fallback: storage=%s groups=%d blocks=%d", storage, groups, blocks)
	}
	raw, err = json.Marshal([]any{logs, events})
	must(err)
	checkPrivateExit(t, "recovered records", string(raw)+input+ios[0].OfString)
	checkExitAdmin(t, router, fmt.Sprintf("io/%d", ios[0].LogId), "[REDACTED]")
}

package handler

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/atopos31/llmio/balancers"
	"github.com/atopos31/llmio/consts"
	"github.com/atopos31/llmio/models"
	"github.com/atopos31/llmio/privacy"
	"github.com/atopos31/llmio/service"
	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
	"gorm.io/gorm"
)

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
	for _, tc := range exitRoutes {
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
		sites := regexp.MustCompile(`privacy(_[a-z_]+)?_test\.go:[0-9]+:|--- FAIL: TestPrivacyExitMatrix/[a-z0-9_/-]+`)
		t.Fatalf("incomplete child capture: %v; failures: %s", err, sites.FindAll(output, -1))
	}
	check := func(name, route string) {
		t.Helper()
		if !bytes.Contains(output, []byte(route)) || !bytes.Contains(output, []byte("--- PASS: TestPrivacyExitMatrix/"+name+" ")) {
			t.Fatal("missing child capture", name)
		}
	}
	for _, tc := range exitRoutes {
		check(tc.name, tc.client.route)
	}
	if scope == "expanded" {
		check("count_tokens", countExitRoute)
		check("locked_writer_cancel", chatProtocol.route)
	}
}

func checkGenerationExits(t *testing.T, tc, up gatewayProtocol, scope string) {
	bridged := tc.style != up.style
	var rateLimited atomic.Bool
	primary := privacyUpstream(t, func(w http.ResponseWriter, r privacyRequest) {
		r.checkExit(t, "primary", up.inputPath)
		w.Header().Set("X-Internal", exitError)
		code := 502
		if rateLimited.Load() {
			code = 429
		}
		http.Error(w, exitError+" "+exitTicket, code)
	})
	proxy := privacyUpstream(t, func(w http.ResponseWriter, r privacyRequest) {
		r.checkExit(t, "proxy", up.inputPath)
		if !strings.HasPrefix(r.RequestURI, primary.URL+"/") {
			t.Error("wrong proxy target")
			w.WriteHeader(400)
			return
		}
		req := r.Clone(r.Context())
		req.RequestURI = ""
		req.Body = io.NopCloser(strings.NewReader(r.body))
		res, err := primary.Client().Transport.RoundTrip(req)
		if err != nil {
			t.Error("proxy round trip failed")
			w.WriteHeader(502)
			return
		}
		defer res.Body.Close()
		w.Header().Set("X-Internal", res.Header.Get("X-Internal"))
		w.WriteHeader(res.StatusCode)
		io.Copy(w, res.Body)
	})
	readyForBody := make(chan struct{})
	pause := func(w http.ResponseWriter, r privacyRequest) {
		w.(http.Flusher).Flush()
		select {
		case <-r.Context().Done():
		case <-time.After(5 * time.Second):
			t.Error("inflight check timed out")
		case <-readyForBody:
		}
	}
	backup := privacyUpstream(t, func(w http.ResponseWriter, r privacyRequest) {
		text := r.checkExit(t, "backup", up.inputPath)
		w.Header().Set("X-Internal", exitError)
		if r.attempt == 3 {
			// A successful HTTP status must not release an embedded error.
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprintf(w, `{"error":{"message":"%s %s"}}`, exitError, exitTicket)
			return
		}
		if r.attempt == 2 {
			if tc.style == consts.StyleOpenAIDecisions {
				http.Error(w, exitError+" "+exitTicket, 422)
				return
			}
			if !r.stream() {
				t.Error("stream lost during failover")
			}
			// End in a partial error after a valid marker split across two events.
			_, tag, ok := strings.Cut(text, exitAuth)
			if !ok || len(tag) < 10 {
				t.Error("missing split marker")
				return
			}
			w.Header().Set("Content-Type", "text/event-stream")
			if bridged {
				pause(w, r)
			}
			for _, chunk := range []string{"accepted " + tag[:9], tag[9:]} {
				writeFrame(w, fmt.Sprintf("data: "+up.delta+"\n\n", chunk))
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
		fmt.Fprintf(w, up.reply, text)
	})
	cfg := setupPrivacyScope(t, primary.URL, scope, syntheticSQLite)
	db := models.DB
	requireNoError(t, db.AutoMigrate(&models.AuthKey{}))
	link := relayLink(t)
	requireNoError(t, db.Model(&models.Model{}).Where("id = ?", link.ModelID).Update("max_retry", 2).Error)
	requireNoError(t, db.Model(&models.Provider{}).Where("id = ?", link.ProviderID).Updates(map[string]any{"proxy": proxy.URL, "type": up.style}).Error)
	alt := models.Provider{Name: "backup", Type: up.style, Config: `{"base_url":"` + backup.URL + `","api_key":"sk-test"}`}
	requireNoError(t, db.Create(&alt).Error)
	requireNoError(t, db.Create(&models.ModelWithProvider{ModelID: link.ModelID, ProviderID: alt.ID, ProviderModel: "backup-model", Weight: 1, Status: new(true), Backup: new(true)}).Error)
	cfg.Policies[0].Retention = "sanitized"
	publish(t, cfg)

	router := tc.router()
	input := strings.Repeat("safe filler ", 160) + "\n" + exitAuth + exitTicket
	send := func(stream, pause bool) *httptest.ResponseRecorder {
		if !pause {
			return tc.send(router, input, stream)
		}
		done := make(chan *httptest.ResponseRecorder, 1)
		go func() { done <- tc.send(router, input, stream) }()
		waitFor(t, "backup inflight", func() bool {
			return slices.ContainsFunc(service.RunningLogs(), func(row models.ChatLog) bool {
				return row.Backup && row.Status == consts.StatusRunning
			})
		})
		checkPrivateExit(t, "inflight", relayJSON(t, service.RunningLogs()))
		checkExitAdmin(t, router, "logs", "backup-model")
		close(readyForBody)
		return <-done
	}

	type observation struct {
		step  exitStep
		trace string
	}
	var observed []observation
	record := func(step exitStep, w *httptest.ResponseRecorder) string {
		t.Helper()
		observed = append(observed, observation{step, w.Header().Get("X-LLMIO-Trace")})
		return step.checkReply(t, w)
	}
	// Non-streaming bridges consume the whole response before registering
	// the inflight log. Pause the SSE attempt for those routes instead.
	success := send(false, !bridged)
	successTrace := success.Header().Get("X-LLMIO-Trace")
	body := record(exitStep{"authorized response", 200, "ok", 2, 1}, success)
	if !strings.HasSuffix(gjson.Get(body, tc.outputPath).Str, exitAuth+exitTicket) || strings.Contains(body, privacy.Prefix) {
		t.Fatal("missing authorized restoration")
	}
	if bridged {
		waitRelayLogs(t)
	}
	if tc.style == consts.StyleOpenAIDecisions {
		body = record(exitStep{"decision input error", 422, "failed", 2, 0}, send(false, false))
		if gjson.Get(body, "error.type").Str != "upstream_rejected_input" {
			t.Fatal("invalid decision error")
		}
	} else {
		body = record(exitStep{"broken stream", 200, "stream_failed", 2, 1}, send(true, bridged))
		if streamRoundtripText(t, body, tc.deltaPath) != "accepted "+exitTicket || strings.Contains(body, privacy.Prefix) {
			t.Fatal("wrong split marker restoration before stream failure")
		}
		if bridged {
			checkAbsent(t, "truncated bridge", body, "[DONE]", "message_stop")
		}
	}
	body = record(exitStep{"embedded error", 502, "privacy_restore_failed", 2, 0}, send(false, false))
	if gjson.Get(body, "error.type").Str != "privacy_restore_failed" {
		t.Fatal("expected a generic gateway error")
	}
	checkCalls(t, "before block", 3, primary, proxy, backup)
	// Finish the prior phase before publishing a new policy. Lock contention
	// is exercised separately by checkLockedWriterCancel.
	waitRelayLogs(t)
	cfg.Policies[0].Actions = map[string]privacy.Action{"TOKEN": {Action: "block"}}
	publish(t, cfg)
	body = record(exitStep{"blocked response", 400, "privacy_blocked", 0, 0}, send(false, false))
	if !strings.Contains(body, "privacy_blocked") {
		t.Fatal("missing block reason")
	}
	checkCalls(t, "after block", 3, primary, proxy, backup)
	waitRelayLogs(t)
	logs := privacyRows[models.ChatLog](t, db, 6)
	events := privacyRows[models.PrivacyEvent](t, db, 4)
	checkPrivateExit(t, "billing and audit", relayJSON(t, []any{events, logs}))
	var successID uint
	for _, row := range logs {
		if row.Style != tc.style || row.UpstreamStyle != up.style {
			t.Errorf("unexpected route for log %d: want %s to %s", row.ID, tc.style, up.style)
		}
		if row.Backup && row.TraceID == successTrace {
			successID = row.ID
			checkBilling(t, row, consts.StatusSuccess, true)
		} else {
			checkBilling(t, row, consts.StatusError, false)
		}
	}
	for _, o := range observed {
		tc.checkAudit(t, relayAudit(t, o.trace), o.step.outcome, o.step.attempts)
		checkExitAdmin(t, router, "privacy/events?trace="+o.trace, `"outcome":"`+o.step.outcome+`"`)
	}
	checkExitAdmin(t, router, "logs", successTrace)
	row := checkStoredExit(t, router, successID)
	var storage string
	requireNoError(t, db.Raw("SELECT typeof(input) FROM chat_ios WHERE log_id = ?", successID).Row().Scan(&storage))
	if storage != "blob" || !strings.Contains(row.OfString, "[REDACTED]") {
		t.Error("expected compressed input and sanitized output")
	}

	if bridged || tc.style != consts.StyleOpenAI {
		return
	}
	// Run inside the isolated child so open circuits cannot affect other test databases.

	rateLimited.Store(true)
	requireNoError(t, db.Model(&models.Model{}).Where("id = ?", link.ModelID).Updates(map[string]any{"max_retry": balancers.MaxFailures + 1, "breaker": true}).Error)
	service.InvalidateModelRouteCache()
	cfg.Policies[0].Actions = nil
	publish(t, cfg)
	wantPrimary := int32(3 + balancers.MaxFailures)
	for i := range 2 {
		step := exitStep{name: fmt.Sprintf("breaker request %d", i), code: 200, tickets: 1}
		body := step.checkReply(t, send(false, false))
		checkAbsent(t, step.name, body, exitError)
		checkCalls(t, step.name+" primary", wantPrimary, primary)
		checkCalls(t, step.name+" backup", int32(4+i), backup)
	}
	// Revoke the backup while the primary is still open. The previously
	// successful cached route must not override this narrower policy.
	cfg.Policies[0].Associations = []uint{link.ID}
	publish(t, cfg)
	exitStep{name: "exhausted pool", code: 503}.checkReply(t, send(false, false))
	checkCalls(t, "exhausted primary", wantPrimary, primary)
	checkCalls(t, "revoked backup", 5, backup)
}

// The dedicated counter has no proxy/backup pool, billing row or message
// restoration. Only a single validated count may leave the gateway.
func checkCountExits(t *testing.T) {
	trap := privacyUpstream(t, func(w http.ResponseWriter, _ privacyRequest) { w.WriteHeader(500) })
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
	up := privacyUpstream(t, func(w http.ResponseWriter, r privacyRequest) {
		idx := int(r.attempt) - 1
		r.checkExit(t, "count_tokens", countProtocol.inputPath)
		if idx >= len(cases) || r.URL.Path != "/messages/count_tokens" || r.URL.RawQuery != "" {
			t.Error("unexpected count request")
			w.WriteHeader(500)
			return
		}
		w.Header().Set("X-Internal", exitError)
		if cases[idx].name == "redirect" {
			http.Redirect(w, r.Request, trap.URL+"/?debug="+exitError, 307)
			return
		}
		io.WriteString(w, cases[idx].body)
	})
	cfg := countProtocol.setup(t, up.URL)
	db := models.DB
	t.Cleanup(InvalidateCountTokensConfig)
	cfg.Destinations = []privacy.Destination{{Protocol: "count_tokens", BaseURL: up.URL, Domain: "counter"}}
	cfg.Policies[0].Domains = []string{"counter"}
	cfg.Policies[0].Retention = "sanitized"
	publish(t, cfg)
	router := countProtocol.router()
	check := func(step exitStep) {
		t.Run(step.name, func(t *testing.T) {
			w := countProtocol.send(router, exitAuth+exitTicket, false)
			body := step.checkReply(t, w)
			checkAbsent(t, step.name, body, privacy.Prefix)
			if step.code == 200 && body != `{"input_tokens":7}` || step.code != 200 && gjson.Get(body, "error.type").Str != step.outcome {
				t.Errorf("%s: expected only count or safe error", step.name)
			}
			flushAsyncLogs(t)
			trace := w.Header().Get("X-LLMIO-Trace")
			ev := relayAudit(t, trace)
			countProtocol.checkAudit(t, ev, step.outcome, step.attempts)
			if ev.Restored != 0 {
				t.Errorf("%s: count restored %d values", step.name, ev.Restored)
			}
			checkExitAdmin(t, router, "privacy/events?trace="+trace, trace)
		})
	}
	for _, tc := range cases {
		check(exitStep{tc.name, tc.code, tc.outcome, 1, 0})
	}
	cfg.Policies[0].Actions = map[string]privacy.Action{"TOKEN": {Action: "block"}}
	publish(t, cfg)
	check(exitStep{"blocked", 400, "privacy_blocked", 0, 0})
	cfg.Policies[0].Actions = nil
	cfg.Destinations = nil
	publish(t, cfg)
	check(exitStep{"revoked", 503, "privacy_unavailable", 0, 0})
	events := privacyRows[models.PrivacyEvent](t, db, len(cases)+2)
	checkPrivateExit(t, "counter audit", relayJSON(t, events))
	if up.calls.Load() != int32(len(cases)) || trap.calls.Load() != 0 || len(service.RunningLogs()) != 0 {
		t.Fatalf("count requests=%d redirect=%d", up.calls.Load(), trap.calls.Load())
	}
	checkNoRows(t, &models.ChatLog{}, &models.ChatIO{})
}

// 两个请求共享同一个真实写入器：让慢读流保持在途，另一条大输入触发
// 写锁等待。只有客户端取消、上游退出且额度已归还后才放行写入器。
// 压缩块写入一直失败，重试必须先回滚，再仅用已脱敏的输入落 TEXT。
func checkLockedWriterCancel(t *testing.T) {
	ctx, stop := context.WithTimeout(t.Context(), 8*time.Second)
	defer stop()
	await := func(ch <-chan struct{}, what string) {
		t.Helper()
		select {
		case <-ch:
		case <-ctx.Done():
			t.Fatal("timeout: " + what)
		}
	}
	stopped := make(chan struct{})
	up := privacyUpstream(t, func(w http.ResponseWriter, r privacyRequest) {
		text := r.checkExit(t, "concurrent upstream", chatProtocol.inputPath)
		if !r.get("stream").Bool() {
			fmt.Fprintf(w, `{"choices":[{"message":{"content":%q}}],"usage":{"total_tokens":7}}`, text)
			return
		}
		writeSlowStream(w, r, text, stopped)
	})
	cfg := setupPrivacy(t, up.URL)
	cfg.Policies[0].Retention = "sanitized"
	publish(t, cfg)
	db := models.DB
	requireNoError(t, db.AutoMigrate(&models.BlockGroup{}, &models.Block{}))
	// 在组插入之后拒绝块索引，连同已经写入的组一并回滚。
	requireNoError(t, db.Exec(`CREATE TRIGGER fail_compressed_index BEFORE INSERT ON blocks BEGIN SELECT RAISE(ABORT,'injected block failure'); END`).Error)
	busy, resume := make(chan struct{}), make(chan struct{})
	// A deadline should fail the test, not release the blocked writer before
	// the assertions. Always unblock it on early exits, before fixture cleanup.
	resumeWriter := sync.OnceFunc(func() { close(resume) })
	defer resumeWriter()
	var busyCount, packErrors atomic.Int32
	requireNoError(t, db.Callback().Create().After("gorm:create").Register("test:compression_busy", func(tx *gorm.DB) {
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
	route := chatProtocol.route
	router := chatProtocol.router()
	streamDone := make(chan struct{})
	gw := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer close(streamDone)
		router.ServeHTTP(w, r)
	}))
	defer gw.Close()
	clientCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	res := readSlowStream(t, clientCtx, gw, route, exitAuth+exitTicket, exitTicket)
	defer res.Body.Close()
	streamTrace := res.Header.Get("X-LLMIO-Trace")

	pool, err := db.DB()
	requireNoError(t, err)
	pool.SetMaxOpenConns(2)
	lock, err := pool.Conn(ctx)
	requireNoError(t, err)
	defer lock.Close()
	_, err = lock.ExecContext(ctx, "BEGIN IMMEDIATE")
	requireNoError(t, err)
	defer lock.ExecContext(context.Background(), "ROLLBACK")
	_, err = pool.ExecContext(ctx, "PRAGMA busy_timeout=5")
	requireNoError(t, err)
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
	waitPrivacyRelease(t)
	running := service.RunningLogs()
	inflight := make(map[string]bool)
	for _, row := range running {
		inflight[row.TraceID] = true
	}
	if len(running) != 2 || !inflight[streamTrace] || !inflight[okTrace] || ctx.Err() != nil {
		t.Fatalf("inflight while locked=%d stream=%t completed=%t busy=%d ctx=%v",
			len(running), inflight[streamTrace], inflight[okTrace], busyCount.Load(), ctx.Err())
	}
	checkPrivateExit(t, "locked writer inflight", relayJSON(t, running))
	_, err = lock.ExecContext(ctx, "ROLLBACK")
	requireNoError(t, err)
	resumeWriter()
	await(streamDone, "stream handler completion")
	requireNoError(t, service.FlushLogWriter(ctx))
	logs := privacyRows[models.ChatLog](t, db, 2)
	events := privacyRows[models.PrivacyEvent](t, db, 2)
	ios := privacyRows[models.ChatIO](t, db, 1)
	t.Logf("busy=%d pack_errors=%d billing=%d audit=%d io=%d", busyCount.Load(), packErrors.Load(), len(logs), len(events), len(ios))
	if busyCount.Load() != 1 || packErrors.Load() != 1 || len(service.RunningLogs()) != 0 {
		t.Fatal("missing or duplicate records after recovery")
	}
	for _, want := range []struct {
		trace, outcome, status string
		keepIO                 bool
	}{
		{streamTrace, "stream_failed", consts.StatusError, false},
		{okTrace, "ok", consts.StatusSuccess, true},
	} {
		audit := slices.IndexFunc(events, func(e models.PrivacyEvent) bool { return e.Trace == want.trace })
		log := slices.IndexFunc(logs, func(l models.ChatLog) bool { return l.TraceID == want.trace })
		if audit < 0 || log < 0 {
			t.Fatalf("%s: missing audit or billing trace", want.outcome)
		}
		chatProtocol.checkAudit(t, events[audit], want.outcome, 1)
		checkBilling(t, logs[log], want.status, want.keepIO)
		if want.keepIO && logs[log].ID != ios[0].LogId {
			t.Error("wrong success IO association")
		}
	}
	var storage, input string
	var groups, blocks int
	requireNoError(t, db.Raw("SELECT typeof(input),input,(SELECT count(*) FROM block_groups),(SELECT count(*) FROM blocks) FROM chat_ios").Row().Scan(&storage, &input, &groups, &blocks))
	// 日志投影还会遮盖 Authorization 后的认证方案，出站请求只替换令牌。
	wantText := fill + "Authorization: [REDACTED] [REDACTED]"
	if storage != "text" || groups != 0 || blocks != 0 || gjson.Get(input, "messages.0.content").Str != wantText || gjson.Get(ios[0].OfString, "choices.0.message.content").Str != wantText {
		t.Fatalf("incorrect fallback: storage=%s groups=%d blocks=%d", storage, groups, blocks)
	}
	checkPrivateExit(t, "recovered records", relayJSON(t, []any{logs, events})+input+ios[0].OfString)
	checkExitAdmin(t, router, fmt.Sprintf("io/%d", ios[0].LogId), "[REDACTED]")
}

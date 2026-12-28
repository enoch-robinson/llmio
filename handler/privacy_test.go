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
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/atopos31/llmio/consts"
	"github.com/atopos31/llmio/middleware"
	"github.com/atopos31/llmio/models"
	"github.com/atopos31/llmio/privacy"
	"github.com/atopos31/llmio/service"
	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
)

func privacyRouter(auth ...gin.HandlerFunc) *gin.Engine {
	r := gin.New()
	RegisterPrivacy(r.Group("/api", auth...), true)
	return r
}

func privacyPreview(t *testing.T, router http.Handler, body gin.H) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest("POST", "/api/privacy/preview", bytes.NewReader(marshalJSON(t, body)))
	return serveRequest(router, req)
}

func relayJSON(t *testing.T, value any) string {
	t.Helper()
	return string(marshalJSON(t, value))
}

func waitPrivacyRelease(t *testing.T) {
	t.Helper()
	waitFor(t, "protected response consumers", func() bool {
		protectedTraffic.mu.Lock()
		defer protectedTraffic.mu.Unlock()
		return protectedTraffic.used == 0 && len(protectedTraffic.keys) == 0
	})
}

func relayAudit(t *testing.T, trace string) models.PrivacyEvent {
	t.Helper()
	if trace == "" {
		t.Fatal("missing trace")
	}
	var ev models.PrivacyEvent
	requireNoError(t, models.DB.Where("trace = ?", trace).First(&ev).Error)
	return ev
}

func relayLink(t *testing.T) models.ModelWithProvider {
	t.Helper()
	var link models.ModelWithProvider
	requireNoError(t, models.DB.First(&link).Error)
	return link
}

func relayBackup(t *testing.T, url, name, style string, link models.ModelWithProvider) models.ModelWithProvider {
	t.Helper()
	alt := models.Provider{Name: name, Type: style, Config: `{"base_url":"` + url + `","api_key":"testing"}`}
	requireNoError(t, models.DB.Create(&alt).Error)
	link.ProviderID = alt.ID
	link.Weight = 1
	link.Status = new(true)
	link.Backup = new(true)
	requireNoError(t, models.DB.Create(&link).Error)
	return link
}

func configureCounter(t *testing.T, url, key string) {
	t.Helper()
	requireNoError(t, models.DB.Create(&models.Config{
		Key:   models.KeyAnthropicCountTokens,
		Value: `{"base_url":"` + url + `","api_key":"` + key + `"}`,
	}).Error)
	InvalidateCountTokensConfig()
}

func setupPrivacy(t *testing.T, url string) privacy.Config {
	t.Helper()
	return setupPrivacyScope(t, url, "expanded", defaultSQLite)
}

func setupPrivacyScope(t *testing.T, url, scope string, mode testDBMode) privacy.Config {
	t.Helper()
	setupErrstageDB(t, url, mode)
	db := models.DB
	requireNoError(t, db.AutoMigrate(&models.PrivacyEvent{}, &models.PrivacyRevision{}, &models.ChatIO{}))
	key := filepath.Join(t.TempDir(), "privacy.key")
	requireNoError(t, os.WriteFile(key, bytes.Repeat([]byte{8}, 32), 0600))
	t.Setenv("LLMIO_PRIVACY_KEY_FILE", key)
	requireNoError(t, service.InitPrivacy(db, true))
	t.Cleanup(func() {
		// Wait for the producer before flushing the writer. The usage reader
		// can still be preparing a row when the HTTP handler has returned.
		waitPrivacyRelease(t)
		flushAsyncLogs(t)
		if n := len(service.RunningLogs()); n != 0 {
			t.Errorf("%d unfinished logs after flush", n)
		}
		if err := db.Exec("DELETE FROM privacy_revisions").Error; err != nil {
			t.Error(err)
		}
		if err := service.InitPrivacy(db, true); err != nil {
			t.Error(err)
		}
		InvalidateCountTokensConfig()
	})
	cfg := privacy.Default()
	if scope == "expanded" {
		cfg.Policies[0].Personal = true
		cfg.Policies[0].CredentialScope = scope
	} else if scope != "focused" || cfg.Policies[0].CredentialScope != scope || cfg.Policies[0].Personal {
		t.Fatalf("unexpected default privacy scope: %q personal=%t", cfg.Policies[0].CredentialScope, cfg.Policies[0].Personal)
	}
	cfg.Policies[0].Mode = "enforce"
	return cfg
}

func publish(t *testing.T, cfg privacy.Config) {
	t.Helper()
	_, err := service.PublishPrivacy(models.DB, cfg, service.PrivacyEngine().Version, 0)
	requireNoError(t, err)
}

func TestPrivacyGateway(t *testing.T) {
	for _, tc := range gatewayMatrix {
		t.Run(tc.style, func(t *testing.T) {
			up := tc.sampleServer(t, func(w http.ResponseWriter, tag string) {
				w.Header().Set("X-Unsafe", "server-secret")
				w.Header().Set("Content-Type", "application/json")
				fmt.Fprintf(w, tc.sampleReply, tag)
			})
			publish(t, tc.setup(t, up.URL))
			w := gatewayRequest(tc.handler, tc.payload(sampleAddress, false))
			body := checkGateway(t, "client", w, 200, "", privacy.Prefix)
			if w.Header().Get("X-Unsafe") != "" || tc.style != "count_tokens" && !strings.Contains(body, sampleAddress) {
				t.Fatal("unsafe header or missing restoration")
			}
			waitRelayLogs(t)
			var ev models.PrivacyEvent
			requireNoError(t, models.DB.First(&ev).Error)
			tc.checkAudit(t, ev, "ok", 1)
			if ev.Masked != 1 || gjson.GetBytes(ev.Profile, "personal_ns").Int() <= 0 {
				t.Fatal("expected one mask and a personal inspection timing")
			}
			var logs []models.ChatLog
			requireNoError(t, models.DB.Find(&logs).Error)
			if tc.style != "count_tokens" && (len(logs) != 1 || logs[0].TraceID != ev.Trace || logs[0].ChatIO || logs[0].TotalTokens != 3) {
				t.Fatalf("wrong trace, IO or token usage: logs=%d", len(logs))
			}
			checkAbsent(t, "billing and audit", relayJSON(t, []any{logs, ev}), "caller-secret", sampleAddress, privacy.Prefix, "server-secret")
		})
	}
}

func TestPrivacyLimitsAndErrors(t *testing.T) {
	up := privacyUpstream(t, func(w http.ResponseWriter, r privacyRequest) {
		w.WriteHeader(502)
		io.WriteString(w, "upstream-secret alice@company.cn")
	})
	cfg := setupPrivacy(t, up.URL)
	for _, tc := range []struct {
		action string
		calls  int32
	}{{"block", 0}, {"trusted_only", 0}, {"mask", 1}} {
		cfg.Policies[0].Actions = map[string]privacy.Action{"EMAIL": {Action: tc.action, Domains: []string{"private"}}}
		publish(t, cfg)
		w := gatewayRequest(ChatCompletionsHandler, sampleChat)
		if w.Code < 400 {
			t.Fatalf("%s: HTTP %d, expected refusal", tc.action, w.Code)
		}
		checkAbsent(t, tc.action, w.Body.String(), "secret", sampleAddress)
		checkCalls(t, tc.action, tc.calls, up)
	}
	flushAsyncLogs(t)
	log := privacyRows[models.ChatLog](t, models.DB, 1)[0]
	if log.ChatIO || strings.Contains(log.Error, "secret") {
		t.Fatal("retained IO or upstream error secret")
	}
}

func TestPrivacyManagement(t *testing.T) {
	cfg := setupPrivacy(t, "http://localhost:1234")
	cfg.Policies[0].Allow = map[string][]string{"SECRET": {"confidential-omega"}}
	r := privacyRouter(middleware.Auth("admin"))
	run := func(method, path string, content gin.H, auth string, code int) string {
		t.Helper()
		var raw string
		if content != nil {
			raw = relayJSON(t, content)
		}
		req := httptest.NewRequest(method, "/api/privacy/"+path, strings.NewReader(raw))
		req.Header.Set("Authorization", "Bearer "+auth)
		req.Header.Set("If-Match", `"0"`)
		return checkGateway(t, method+" "+path, serveRequest(r, req), code, "", "confidential-omega")
	}
	run("GET", "policies", nil, "not-admin", 401)
	preview := run("POST", "preview", gin.H{"config": cfg, "sample": "confidential-omega"}, "admin", 200)
	if gjson.Get(preview, "data.masked").Exists() || gjson.Get(preview, "data.sanitized_log_allowed").Exists() || gjson.Get(preview, "data.action").Str != "pass" {
		t.Fatal("unexpected body in preview")
	}
	run("POST", "validate", gin.H{"config": gin.H{"policies": []gin.H{{"name": "test", "mode": "off", "retention": "sanitized"}}, "retention_days": 30}}, "admin", 400)
	preview = run("POST", "preview", gin.H{"config": cfg, "sample": `[{"api_key":"ghp_mYk9rZnuQ9","password":"synthetic-password"},{"api_key":"ghp_mYk9rZnuQ9"}]`}, "admin", 200)
	if strings.Contains(preview, "ghp_mYk9rZnuQ9") || strings.Contains(preview, "synthetic-password") || gjson.Get(preview, "data.masked_credentials.API_KEY").Int() != 1 || gjson.Get(preview, "data.masked_credentials.SECRET").Int() != 1 {
		t.Error("preview lost exact credential categories or exposed a value")
	}
	const ticket = "e15d0f79be7927c512bbcd0d71ea420c"
	preview = run("POST", "preview", gin.H{"config": cfg, "document": true, "sample": `{"password":"` + ticket + `","note":"confidential-omega"}`}, "admin", 200)
	if strings.Contains(preview, ticket) || gjson.Get(preview, "data.masked").Exists() || gjson.Get(preview, "data.changes.0.path").Str != "/password" {
		t.Fatal("document preview lost location or exposed body")
	}
	body := gin.H{"config": cfg}
	run("PUT", "policies/current", body, "admin", 200)
	run("PUT", "policies/current", body, "admin", 409)
	run("GET", "policies", nil, "admin", 200)
	var row models.PrivacyRevision
	if err := models.DB.First(&row).Error; err != nil || bytes.Contains(row.Payload, []byte("confidential-omega")) {
		t.Fatal("not encrypted")
	}
	if service.InitPrivacy(models.DB, false) == nil {
		t.Fatal("accepted missing TOKEN")
	}
	publish(t, privacy.Default())
	if _, err := service.PublishPrivacy(models.DB, privacy.Config{}, 2, 1); err != nil || !service.PrivacyEngine().Active() {
		t.Fatal("rollback", err)
	}
	plan := service.PrivacyEngine().Match(1, "test")
	if out, err := plan.Inspect(t.Context(), []byte(`{"ticket":"`+ticket+`","password":"private-value"}`)); err != nil || gjson.GetBytes(out, "ticket").Str != ticket || !strings.HasPrefix(gjson.GetBytes(out, "password").Str, privacy.Prefix) || bytes.Contains(out, []byte("private-value")) {
		t.Fatal("rollback did not apply parser-only policy", err)
	}
}

func TestPrivacyTrustedBridgeAndBackup(t *testing.T) {
	var attempts atomic.Int32
	direct := privacyUpstream(t, func(w http.ResponseWriter, _ privacyRequest) { w.WriteHeader(500) })
	cfg := setupPrivacy(t, direct.URL)
	var model models.Model
	requireNoError(t, models.DB.First(&model).Error)
	requireNoError(t, models.DB.Model(&model).Update("max_retry", 4).Error)
	for _, backup := range []bool{false, true} {
		upstream := privacyUpstream(t, func(w http.ResponseWriter, r privacyRequest) {
			attempts.Add(1)
			if !strings.Contains(r.body, sampleAddress) || strings.Contains(r.body, "sk-example-0123456789") {
				t.Error("bad trust projection")
			}
			if !backup {
				w.WriteHeader(500)
				io.WriteString(w, sampleAddress)
				return
			}
			token := r.text(chatProtocol.inputPath)
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprintf(w, `{"id":"m","type":"message","role":"assistant","model":"test","content":[{"type":"text","text":%q}],"stop_reason":"end_turn","usage":{"input_tokens":5,"output_tokens":3}}`, token)
		})
		provider := models.Provider{Name: fmt.Sprintf("internal-%v", backup), Type: consts.StyleAnthropic, Config: `{"base_url":"` + upstream.URL + `","api_key":"testing"}`}
		requireNoError(t, models.DB.Create(&provider).Error)
		link := models.ModelWithProvider{ModelID: model.ID, ProviderID: provider.ID, ProviderModel: "test", Weight: 1, Status: new(true), Backup: new(backup)}
		requireNoError(t, models.DB.Create(&link).Error)
		cfg.Destinations = append(cfg.Destinations, privacy.Destination{Provider: provider.ID, Protocol: provider.Type, Domain: "internal", BaseURL: upstream.URL})
	}
	cfg.Policies[0].Actions = map[string]privacy.Action{"EMAIL": {Action: "trusted_only", Domains: []string{"internal"}}}
	publish(t, cfg)
	w := gatewayRequest(ChatCompletionsHandler, fmt.Sprintf(exitMessages, sampleAddress+"\nAuthorization: Bearer sk-example-0123456789"))
	checkGateway(t, "trusted bridge", w, 200, "sk-example-0123456789")
	checkCalls(t, "untrusted provider", 0, direct)
	if attempts.Load() != 2 {
		t.Fatalf("trusted attempts=%d, want 2", attempts.Load())
	}
}

func TestPrivacyGatewayStream(t *testing.T) {
	w := sampleStream(t, func(w http.ResponseWriter, tag string) {
		if len(tag) < 11 {
			t.Error("marker too short to split")
			return
		}
		for _, part := range []string{tag[:1], tag[1:11], tag[11:]} {
			writeFrame(w, fmt.Sprintf("data: "+chatProtocol.delta+"\n\n", part))
		}
		io.WriteString(w, "data: {\"choices\":[],\"usage\":{\"total_tokens\":11}}\n\ndata: [DONE]\n\n")
	})
	checkGateway(t, "split SSE", w, 200, sampleAddress, privacy.Prefix)
	if w.Header().Get("Cache-Control") != "no-store" {
		t.Error("SSE response is cacheable")
	}
	waitFor(t, "usage", func() bool {
		var l models.ChatLog
		return models.DB.Limit(1).Find(&l).Error == nil && l.TotalTokens == 11 && !l.ChatIO
	})
}

func TestPrivacyRerouteAndRevocation(t *testing.T) {
	up := privacyUpstream(t, func(w http.ResponseWriter, r privacyRequest) {
		if strings.Contains(r.body, sampleAddress) || strings.Contains(r.body, "private-ticket") || r.get("model").Str != "test-model" {
			t.Error("wrong rerouted model or unmasked input")
		}
		io.WriteString(w, `{"choices":[],"usage":{"total_tokens":1}}`)
	})
	cfg := setupPrivacy(t, up.URL)
	cfg.Policies[0].Bind.Models = []string{"external"}
	cfg.Policies[0].Secrets = false
	cfg.Policies[0].RouteTo = "m-test"
	cfg.Policies = append(cfg.Policies, privacy.Policy{Name: "target", Mode: "enforce", Bind: privacy.Binding{Models: []string{"m-test"}}, Secrets: true})
	publish(t, cfg)
	raw := strings.Replace(fmt.Sprintf(exitMessages, sampleAddress+"\nAuthorization: Bearer private-ticket"), "m-test", "external", 1)
	denied := gatewayRequest(func(c *gin.Context) {
		ctx := context.WithValue(c.Request.Context(), consts.ContextKeyAllowAllModel, false)
		c.Request = c.Request.WithContext(context.WithValue(ctx, consts.ContextKeyAllowModels, []string{"external"}))
		ChatCompletionsHandler(c)
	}, raw)
	if denied.Code != 403 || gjson.Get(denied.Body.String(), "error.type").Str != "model_forbidden" || up.calls.Load() != 0 {
		t.Fatalf("unauthorized reroute: status=%d calls=%d", denied.Code, up.calls.Load())
	}
	flushAsyncLogs(t)
	event := relayAudit(t, denied.Header().Get("X-LLMIO-Trace"))
	if event.Outcome != "model_forbidden" || event.Model != "external" || event.Attempts != 0 {
		t.Fatalf("denied reroute: incorrect outcome, model or attempts (%d)", event.Attempts)
	}
	w := gatewayRequest(ChatCompletionsHandler, raw)
	checkGateway(t, "authorized reroute", w, 200, "")
	checkCalls(t, "authorized reroute", 1, up)
	old := service.PrivacyEngine().Match(42, "external")
	ctx, cancel, err := service.DispatchContext(t.Context(), old)
	requireNoError(t, err)
	defer cancel()
	publish(t, privacy.Default())
	waitFor(t, "revocation", func() bool { return ctx.Err() != nil })
	if _, _, err = service.DispatchContext(t.Context(), old); err == nil {
		t.Fatal("stale plan permitted")
	}
}

func TestPrivacyMetadataOnly(t *testing.T) {
	up := privacyUpstream(t, func(w http.ResponseWriter, r privacyRequest) {
		fmt.Fprintf(w, `{"choices":[{"message":{"content":"%s output@company.cn"}}],"usage":{"total_tokens":3}}`, r.get(chatProtocol.inputPath).Str)
	})
	cfg := setupPrivacy(t, up.URL)
	for _, mode := range []string{"observe", "enforce"} {
		cfg.Policies[0].Mode = mode
		publish(t, cfg)
		w := gatewayRequest(ChatCompletionsHandler, sampleChat)
		checkGateway(t, mode, w, 200, sampleAddress)
		waitRelayLogs(t)
		checkPrivacyChatLog(t, w.Header().Get("X-LLMIO-Trace"))
	}
}

func TestPrivacyExtraBodyAndRedirect(t *testing.T) {
	trap := privacyUpstream(t, func(http.ResponseWriter, privacyRequest) {})
	up := privacyUpstream(t, func(w http.ResponseWriter, r privacyRequest) {
		if strings.Contains(r.body, "@") || !strings.Contains(r.body, "REDACTED") || r.Header.Get("Cookie") != "" {
			t.Error("extra body or cookies leaked")
		}
		http.Redirect(w, r.Request, trap.URL, 307)
	})
	cfg := setupPrivacy(t, up.URL)
	link := relayLink(t)
	link.ExtraBody = map[string]any{"metadata": map[string]any{"note": "admin@company.cn"}}
	link.CustomerHeaders = map[string]string{"Cookie": "server-secret"}
	link.WithHeader = new(true)
	requireNoError(t, models.DB.Save(&link).Error)
	publish(t, cfg)
	w := gatewayRequest(ChatCompletionsHandler, sampleChat)
	if w.Code == 200 || up.calls.Load() == 0 || trap.calls.Load() != 0 {
		t.Fatalf("redirect status %d, sent=%v trap=%v", w.Code, up.calls.Load(), trap.calls.Load())
	}
}

func TestPrivacyHealingDropsAuthority(t *testing.T) {
	t.Run("expanded", func(t *testing.T) {
		checkHealingDropsAuthority(t, "expanded", sampleAddress, "deleted@company.cn", "deleted@")
	})
	t.Run("focused", func(t *testing.T) {
		checkHealingDropsAuthority(t, "focused", exitAuth+exitTicket, exitAuth+"removed-token", "removed-token")
	})
}

func checkHealingDropsAuthority(t *testing.T, scope, kept, removed, forbidden string) {
	service.InvalidateSelfHealPolicy()
	defer service.InvalidateSelfHealPolicy()
	var previous atomic.Value
	up := privacyUpstream(t, func(w http.ResponseWriter, r privacyRequest) {
		checkAbsent(t, "healing request", r.body, "@", exitTicket, forbidden)
		if r.attempt == 1 {
			previous.Store(r.get("top_k").Str)
			if !strings.Contains(r.get("top_k").Str, privacy.Prefix) {
				t.Error("missing initial parameter marker")
			}
			w.WriteHeader(http.StatusBadRequest)
			io.WriteString(w, `{"error":{"message":"Unrecognized request argument supplied: top_k"}}`)
			return
		}
		if r.get("top_k").Exists() {
			t.Error("parameter retained")
		}
		fmt.Fprintf(w, `{"choices":[{"message":{"content":"%s %s"}}],"usage":{"total_tokens":3}}`, r.get("messages.0.content").Str, previous.Load())
	})
	cfg := setupPrivacyScope(t, up.URL, scope, syntheticSQLite)
	publish(t, cfg)
	body := fmt.Sprintf(exitMessages, kept)
	w := gatewayRequest(ChatCompletionsHandler, strings.Replace(body, `"model"`, fmt.Sprintf(`"top_k":%q,"model"`, removed), 1))
	reply := checkGateway(t, scope, w, 200, kept, forbidden)
	if up.calls.Load() != 2 || !strings.Contains(reply, privacy.Prefix) {
		t.Fatalf("unexpected healing authority after %d attempts", up.calls.Load())
	}
}

func TestPrivacyMessagesToChat(t *testing.T) {
	up := privacyUpstream(t, func(w http.ResponseWriter, r privacyRequest) {
		if strings.Contains(r.body, "@") || !strings.Contains(r.body, privacy.Prefix) {
			t.Error("unsafe bridge request")
		}
		text := r.text(chatProtocol.inputPath)
		fmt.Fprintf(w, `{"id":"chatcmpl-m","model":"test","choices":[{"index":0,"message":{"role":"assistant","content":%q},"finish_reason":"stop"}],"usage":{"total_tokens":3}}`, text)
	})
	publish(t, setupPrivacy(t, up.URL))
	w := gatewayRequest(Messages, sampleChat)
	if w.Code != 200 || gjson.GetBytes(w.Body.Bytes(), "content.0.text").Str != sampleAddress {
		t.Fatalf("messages to chat: HTTP %d or incorrect restored field", w.Code)
	}
}

func TestPrivacyTrafficBudget(t *testing.T) {
	pool := privacyPool{total: 100, perKey: 60, keys: map[uint]int{}}
	first := pool.acquire(1, 40)
	if first == nil || pool.acquire(1, 21) != nil || !first.grow(20) {
		t.Fatal("per-key cap")
	}
	first.users.Add(1)
	first.release()
	if pool.acquire(2, 41) != nil {
		t.Fatal("early release while usage is still being read")
	}
	other := pool.acquire(2, 40)
	if other == nil {
		t.Fatal("one tenant excluded another")
	}
	if _, err := (&protectedReader{Reader: strings.NewReader("test"), lease: other}).Read(make([]byte, 8)); err != privacy.Unavailable {
		t.Fatal("missing response cap")
	}
	first.release()
	other.release()
	if len(pool.keys) != 0 || pool.used != 0 {
		t.Fatal("reservation leak")
	}
}

func TestCountTokensCredentialBoundary(t *testing.T) {
	up := relayServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Api-Key") != "provider-key" || r.Header.Get("Authorization") != "" ||
			r.Header.Get("X-Goog-Api-Key") != "" || r.Header.Get(middleware.AdminTokenHeader) != "" {
			t.Error("count request crossed the provider credential boundary")
		}
		io.WriteString(w, `{"input_tokens":12}`)
	})
	cfg := setupPrivacy(t, up.URL)
	configureCounter(t, up.URL, "provider-key")
	for _, protected := range []bool{false, true} {
		if protected {
			publish(t, cfg)
		}
		w := gatewayRequest(func(c *gin.Context) {
			h := c.Request.Header
			h.Set("Authorization", "Bearer client")
			h.Set("X-Api-Key", "client")
			h.Set("X-Goog-Api-Key", "client")
			h.Set(middleware.AdminTokenHeader, "console")
			CountTokens(c)
			if h.Get("X-Api-Key") != "client" || h.Get(middleware.AdminTokenHeader) != "console" {
				t.Error("incoming headers modified")
			}
		}, sampleChat)
		if w.Code != 200 || gjson.Get(w.Body.String(), "input_tokens").Int() != 12 {
			t.Fatalf("protected=%v: invalid count response (HTTP %d)", protected, w.Code)
		}
	}
}

func TestPrivacyCountEndpointRevokedDuringRead(t *testing.T) {
	up := privacyUpstream(t, func(w http.ResponseWriter, r privacyRequest) {
		io.WriteString(w, `{"input_tokens":12}`)
	})
	publish(t, countProtocol.setup(t, up.URL))
	w := gatewayRequest(func(c *gin.Context) {
		c.Request.Body = io.NopCloser(&invalidateReader{Reader: c.Request.Body})
		CountTokens(c)
	}, sampleChat)
	checkGateway(t, "revoked counter", w, 503, "")
	checkCalls(t, "revoked counter", 0, up)
	flushAsyncLogs(t)
	countProtocol.checkAudit(t, relayAudit(t, w.Header().Get("X-LLMIO-Trace")), "privacy_unavailable", 0)
}

type invalidateReader struct{ io.Reader }

func (r *invalidateReader) Read(b []byte) (int, error) {
	InvalidateCountTokensConfig()
	return r.Reader.Read(b)
}

func TestPrivacyFieldExceptionLifecycle(t *testing.T) {
	const public = "synth.public@example.org"
	up := privacyUpstream(t, func(w http.ResponseWriter, r privacyRequest) {
		if r.get("messages.0.content").Str != public || !strings.HasPrefix(r.get("messages.1.content").Str, privacy.Prefix) {
			t.Error("wrong field scope")
		}
		io.WriteString(w, `{"choices":[{"message":{"content":"ok"}}],"usage":{"total_tokens":1}}`)
	})
	cfg := setupPrivacy(t, up.URL)
	cfg.Policies[0].FieldAllow = []privacy.FieldException{
		{ID: "other", Path: "/note", Kind: "EMAIL", Value: "other@example.org"},
		{ID: "support", Path: "/messages/0/content", Kind: "EMAIL", Value: public},
	}
	publish(t, cfg)
	draft, v, err := service.PublicPrivacy(models.DB)
	visible, _ := json.Marshal(draft)
	if err != nil || bytes.Contains(visible, []byte("@")) {
		t.Fatal("exposed field value")
	}
	draft.Policies[0].FieldAllow = draft.Policies[0].FieldAllow[1:]
	draft.Policies[0].FieldAllow[0].Path = "/messages/1/content"
	if _, err := service.PublishPrivacy(models.DB, draft, v, 0); err != service.ErrRevision {
		t.Fatal("retargeted hidden exception", err)
	}
	draft.Policies[0].FieldAllow[0].Path = "/messages/0/content"
	publish(t, draft)
	requireNoError(t, service.InitPrivacy(models.DB, true))
	body := `{"model":"m-test","messages":[{"role":"system","content":"synth.public@example.org"},{"role":"user","content":"synth.public@example.org"}]}`
	w := gatewayRequest(ChatCompletionsHandler, body)
	checkGateway(t, "field exception", w, 200, "")
	draft, _, _ = service.PublicPrivacy(models.DB)
	w = privacyPreview(t, privacyRouter(), gin.H{"config": draft, "document": true, "sample": body})
	data := gjson.GetBytes(w.Body.Bytes(), "data")
	if w.Code != 200 || strings.Contains(w.Body.String(), public) || data.Get("counts.EMAIL").Int() != 1 ||
		data.Get("replacements").Int() != 1 || data.Get("changes.0.path").Str != "/messages/1/content" {
		t.Fatalf("field preview: HTTP %d, incorrect exception scope or exposed value", w.Code)
	}
}

func TestPrivacyImageDecisionAudit(t *testing.T) {
	up := privacyUpstream(t, func(w http.ResponseWriter, r privacyRequest) {
		if strings.Contains(r.body, sampleAddress) || !strings.Contains(r.body, "private.png") {
			t.Error("incorrect upstream body")
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"choices":[{"message":{"content":"ok"}}],"usage":{"total_tokens":3}}`)
	})
	cfg := setupPrivacy(t, up.URL)
	requireNoError(t, models.DB.Model(&models.ModelWithProvider{}).Where("id=1").Update("image", true).Error)
	raw := `{"model":"m-test","messages":[{"role":"user","content":[{"type":"image_url","image_url":{"url":"https://example.org/private.png"}},{"type":"text","text":"alice@company.cn"}]}]}`
	router := privacyRouter()
	for _, tc := range []struct {
		allow   bool
		code    int
		outcome string
		calls   int32
	}{
		{false, 422, "privacy_uninspectable", 0},
		{true, 200, "ok", 1},
	} {
		if tc.allow {
			cfg.Policies[0].AllowUnchecked = []string{"image"}
		}
		preview := privacyPreview(t, router, gin.H{"config": cfg, "document": true, "sample": raw, "model": "m-test"})
		data := gjson.Get(preview.Body.String(), "data")
		if data.Get("issues.0.reason").Str != "image" || data.Get("partial").Bool() != tc.allow || (!tc.allow && data.Get("http_status").Int() != 422) || (tc.allow && data.Get("action").Str != "mask") || strings.Contains(preview.Body.String(), "private.png") || up.calls.Load() != 0 {
			t.Fatalf("image preview allow=%t: incorrect inspection or unexpected dispatch", tc.allow)
		}
		publish(t, cfg)
		w := gatewayRequest(ChatCompletionsHandler, raw)
		flushAsyncLogs(t)
		ev := relayAudit(t, w.Header().Get("X-LLMIO-Trace"))
		checkGateway(t, tc.outcome, w, tc.code, "")
		checkCalls(t, tc.outcome, tc.calls, up)
		if ev.Outcome != tc.outcome || ev.Model != "m-test" || ev.Partial != tc.allow || gjson.GetBytes(ev.Issues, "0.reason").Str != "image" || bytes.Contains(ev.Issues, []byte("private.png")) {
			t.Fatalf("image audit: want %s partial=%t", tc.outcome, tc.allow)
		}
	}
}

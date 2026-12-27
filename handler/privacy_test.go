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

func relayJSON(t *testing.T, value any) string {
	t.Helper()
	data, err := json.Marshal(value)
	requireNoError(t, err)
	return string(data)
}

func waitRelayLogs(t *testing.T) {
	t.Helper()
	waitFor(t, "terminal logs", func() bool { return len(service.RunningLogs()) == 0 })
	flushAsyncLogs(t)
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
	return setupPrivacyScope(t, url, "expanded")
}

func setupPrivacyScope(t *testing.T, url, scope string) privacy.Config {
	t.Helper()
	setupErrstageDB(t, url)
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
	if _, err := service.PublishPrivacy(models.DB, cfg, service.PrivacyEngine().Version, 0); err != nil {
		t.Fatal(err)
	}
}
func gatewayRequest(f gin.HandlerFunc, body string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	ctx := context.WithValue(context.Background(), consts.ContextKeyAllowAllModel, true)
	ctx = context.WithValue(ctx, consts.ContextKeyAuthKeyID, uint(42))
	ctx = context.WithValue(ctx, consts.ContextKeyAuthKeyIOLog, true)
	c.Request = httptest.NewRequestWithContext(ctx, "POST", "/", strings.NewReader(body))
	c.Params = gin.Params{{Key: "modelAction", Value: "m-test:generateContent"}}
	for _, k := range []string{"User-Agent", "Cookie", "X-Trace", "Baggage", "X-Forwarded-For", "X-Api-Key", "Authorization"} {
		c.Request.Header.Set(k, "caller-secret")
	}
	f(c)
	return w
}

const sampleAddress = "alice@company.cn"
const sampleChat = `{"model":"m-test","messages":[{"role":"user","content":"alice@company.cn"}]}`

func TestPrivacyGateway(t *testing.T) {
	for _, tc := range []struct {
		protocol              string
		handler               gin.HandlerFunc
		input, path, response string
	}{
		{consts.StyleOpenAI, ChatCompletionsHandler, sampleChat, "messages.0.content", `{"choices":[{"message":{"content":"%s"}}],"usage":{"total_tokens":3}}`},
		{consts.StyleAnthropic, Messages, sampleChat, "messages.0.content", `{"content":[{"type":"text","text":"%s"}],"usage":{"input_tokens":3}}`},
		{consts.StyleGemini, GeminiGenerateContentHandler, `{"contents":[{"role":"user","parts":[{"text":"alice@company.cn"}]}]}`, "contents.0.parts.0.text", `{"candidates":[{"content":{"parts":[{"text":"%s"}]}}],"usageMetadata":{"totalTokenCount":3}}`},
		{consts.StyleOpenAIRes, ResponsesHandler, `{"model":"m-test","input":"alice@company.cn"}`, "input", `{"output":[{"type":"message","content":[{"type":"output_text","text":"%s"}]}],"usage":{"total_tokens":3}}`},
		{consts.StyleOpenAIDecisions, DecisionsHandler, `{"model":"m-test","input":"alice@company.cn","questions":[{"type":"predicate","instructions":"Refund?"}]}`, "input", `{"answers":[{"type":"refusal","refusal":"%s"}],"usage":{"total_tokens":3}}`},
		{"count_tokens", CountTokens, sampleChat, "messages.0.content", `{"input_tokens":3,"echo":"%s"}`},
	} {
		t.Run(tc.protocol, func(t *testing.T) {
			up := relayServer(t, func(w http.ResponseWriter, r *http.Request) {
				raw, _ := io.ReadAll(r.Body)
				tag := gjson.GetBytes(raw, tc.path).Str
				if !strings.HasPrefix(tag, privacy.Prefix) || bytes.Contains(raw, []byte(sampleAddress)) || strings.Contains(fmt.Sprint(r.Header), "caller-secret") {
					t.Errorf("unsafe outbound: %s %s", raw, r.Header)
				}
				w.Header().Set("X-Unsafe", "server-secret")
				w.Header().Set("Content-Type", "application/json")
				fmt.Fprintf(w, tc.response, tag)
			})
			cfg := setupPrivacy(t, up.URL)
			if tc.protocol == "count_tokens" {
				configureCounter(t, up.URL, "test")
			} else {
				requireNoError(t, models.DB.Model(&models.Provider{}).Where("type = ?", consts.StyleOpenAI).Update("type", tc.protocol).Error)
			}
			publish(t, cfg)
			w := gatewayRequest(tc.handler, tc.input)
			if w.Code != 200 || w.Header().Get("X-Unsafe") != "" || strings.Contains(w.Body.String(), privacy.Prefix) || tc.protocol != "count_tokens" && !strings.Contains(w.Body.String(), sampleAddress) {
				t.Fatalf("client %d %s", w.Code, w.Body.String())
			}
			waitRelayLogs(t)
			var ev models.PrivacyEvent
			if err := models.DB.First(&ev).Error; err != nil || ev.Outcome != "ok" || ev.Attempts != 1 || ev.Masked != 1 || ev.KeyID != 42 || gjson.GetBytes(ev.Profile, "personal_ns").Int() <= 0 {
				t.Fatalf("audit %+v %v", ev, err)
			}
			var logs []models.ChatLog
			models.DB.Find(&logs)
			if tc.protocol != "count_tokens" && (len(logs) != 1 || logs[0].TraceID != ev.Trace || logs[0].ChatIO || logs[0].TotalTokens != 3) {
				t.Fatalf("logs %+v", logs)
			}
			b, _ := json.Marshal([]any{logs, ev})
			for _, s := range []string{"caller-secret", sampleAddress, privacy.Prefix, "server-secret"} {
				if bytes.Contains(b, []byte(s)) {
					t.Errorf("log exposure: %s", b)
				}
			}
		})
	}
}
func TestPrivacyLimitsAndErrors(t *testing.T) {
	var calls atomic.Int32
	up := relayServer(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.WriteHeader(502)
		io.WriteString(w, "upstream-secret alice@company.cn")
	})
	cfg := setupPrivacy(t, up.URL)
	for _, a := range []string{"block", "trusted_only", "mask"} {
		cfg.Policies[0].Actions = map[string]privacy.Action{"EMAIL": {Action: a, Domains: []string{"private"}}}
		publish(t, cfg)
		w := gatewayRequest(ChatCompletionsHandler, sampleChat)
		if w.Code < 400 || strings.Contains(w.Body.String(), "secret") || strings.Contains(w.Body.String(), sampleAddress) {
			t.Fatalf("%s %d %s", a, w.Code, w.Body.String())
		}
		if a != "mask" && calls.Load() != 0 {
			t.Fatal("unauthorized outbound")
		}
	}
	if calls.Load() != 1 {
		t.Fatal("expected one upstream failure")
	}
	flushAsyncLogs(t)
	var logs []models.ChatLog
	models.DB.Find(&logs)
	if len(logs) != 1 || logs[0].ChatIO || strings.Contains(logs[0].Error, "secret") {
		t.Fatalf("%+v", logs)
	}
}
func TestPrivacyManagement(t *testing.T) {
	cfg := setupPrivacy(t, "http://localhost:1234")
	cfg.Policies[0].Rules = []privacy.Rule{{Kind: "PROJECT", Word: "confidential-omega"}}
	cfg.Policies[0].HexCredentialFields = []string{"ticket"}
	r := gin.New()
	RegisterPrivacy(r.Group("/api", middleware.Auth("admin")), true)
	run := func(method, path, content, auth string, code int) string {
		t.Helper()
		req := httptest.NewRequest(method, "/api/privacy/"+path, strings.NewReader(content))
		req.Header.Set("Authorization", "Bearer "+auth)
		req.Header.Set("If-Match", `"0"`)
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		if w.Code != code || strings.Contains(w.Body.String(), "confidential-omega") {
			t.Fatalf("%d %s", w.Code, w.Body.String())
		}
		return w.Body.String()
	}
	run("GET", "policies", "", "not-admin", 401)
	b, _ := json.Marshal(map[string]any{"config": cfg, "sample": "confidential-omega"})
	preview := run("POST", "preview", string(b), "admin", 200)
	if !strings.Contains(preview, "REDACTED") || gjson.Get(preview, "data.action").Str != "pass" {
		t.Error("legacy word must only affect display")
	}
	b, _ = json.Marshal(map[string]any{"config": cfg, "sample": `[{"api_key":"ghp_mYk9rZnuQ9","password":"synthetic-password"},{"api_key":"ghp_mYk9rZnuQ9"}]`})
	preview = run("POST", "preview", string(b), "admin", 200)
	if strings.Contains(preview, "ghp_mYk9rZnuQ9") || strings.Contains(preview, "synthetic-password") || gjson.Get(preview, "data.masked_credentials.API_KEY").Int() != 1 || gjson.Get(preview, "data.masked_credentials.SECRET").Int() != 1 {
		t.Error("preview lost exact credential categories or exposed a value")
	}
	const ticket = "e15d0f79be7927c512bbcd0d71ea420c"
	b, _ = json.Marshal(map[string]any{"config": cfg, "sample": "ticket=" + ticket})
	preview = run("POST", "preview", string(b), "admin", 200)
	if strings.Contains(preview, ticket) || gjson.Get(preview, "data.masked_credentials.SECRET").Int() != 0 || gjson.Get(preview, "data.action").Str != "pass" {
		t.Error("legacy hex field must only affect display")
	}
	b, _ = json.Marshal(map[string]any{"config": cfg})
	run("PUT", "policies/current", string(b), "admin", 200)
	run("PUT", "policies/current", string(b), "admin", 409)
	run("GET", "policies", "", "admin", 200)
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
	var forbidden, attempts atomic.Int32
	direct := relayServer(t, func(w http.ResponseWriter, r *http.Request) { forbidden.Add(1); w.WriteHeader(500) })
	cfg := setupPrivacy(t, direct.URL)
	var model models.Model
	models.DB.First(&model)
	models.DB.Model(&model).Update("max_retry", 4)
	for _, backup := range []bool{false, true} {
		upstream := relayServer(t, func(w http.ResponseWriter, r *http.Request) {
			attempts.Add(1)
			raw, _ := io.ReadAll(r.Body)
			if !bytes.Contains(raw, []byte(sampleAddress)) || bytes.Contains(raw, []byte("sk-example-0123456789")) {
				t.Errorf("bad trust projection: %s", raw)
			}
			if !backup {
				w.WriteHeader(500)
				io.WriteString(w, sampleAddress)
				return
			}
			token := exitInput(raw, "messages.0.content")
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
	if w.Code != 200 || !strings.Contains(w.Body.String(), "sk-example-0123456789") || attempts.Load() != 2 || forbidden.Load() != 0 {
		t.Fatalf("%d %s attempts=%d unauthorized=%d", w.Code, w.Body.String(), attempts.Load(), forbidden.Load())
	}
}
func TestPrivacyGatewayStream(t *testing.T) {
	up := relayServer(t, func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		tag := gjson.GetBytes(raw, "messages.0.content").Str
		w.Header().Set("Content-Type", "text/event-stream")
		if !strings.HasPrefix(tag, privacy.Prefix) {
			t.Errorf("unmasked %s", raw)
			return
		}
		for _, part := range []string{tag[:1], tag[1:11], tag[11:]} {
			fmt.Fprintf(w, "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":%q}}]}\n\n", part)
			w.(http.Flusher).Flush()
		}
		io.WriteString(w, "data: {\"choices\":[],\"usage\":{\"total_tokens\":11}}\n\ndata: [DONE]\n\n")
	})
	cfg := setupPrivacy(t, up.URL)
	publish(t, cfg)
	w := gatewayRequest(ChatCompletionsHandler, strings.Replace(sampleChat, `"model"`, `"stream":true,"model"`, 1))
	if w.Code != 200 || !strings.Contains(w.Body.String(), sampleAddress) || strings.Contains(w.Body.String(), privacy.Prefix) || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("SSE %d %s", w.Code, w.Body.String())
	}
	waitFor(t, "usage", func() bool {
		var l models.ChatLog
		return models.DB.Limit(1).Find(&l).Error == nil && l.TotalTokens == 11 && !l.ChatIO
	})
}
func TestPrivacyRerouteAndRevocation(t *testing.T) {
	var calls atomic.Int32
	up := relayServer(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		raw, _ := io.ReadAll(r.Body)
		if bytes.Contains(raw, []byte(sampleAddress)) || bytes.Contains(raw, []byte("private-ticket")) || gjson.GetBytes(raw, "model").Str != "test-model" {
			t.Error(string(raw))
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
	if denied.Code != 403 || gjson.Get(denied.Body.String(), "error.type").Str != "model_forbidden" || calls.Load() != 0 {
		t.Fatalf("unauthorized reroute: status=%d calls=%d", denied.Code, calls.Load())
	}
	flushAsyncLogs(t)
	event := relayAudit(t, denied.Header().Get("X-LLMIO-Trace"))
	if event.Outcome != "model_forbidden" || event.Model != "external" || event.Attempts != 0 {
		t.Fatalf("denied reroute audit: %+v", event)
	}
	w := gatewayRequest(ChatCompletionsHandler, raw)
	if w.Code != 200 || calls.Load() != 1 {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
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

func TestPrivacyStoredCopies(t *testing.T) {
	up := relayServer(t, func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		content := gjson.GetBytes(raw, "messages.0.content").Str
		fmt.Fprintf(w, `{"choices":[{"message":{"content":"%s output@company.cn"}}],"usage":{"total_tokens":3}}`, content)
	})
	cfg := setupPrivacy(t, up.URL)
	for _, mode := range []string{"observe", "enforce"} {
		cfg.Policies[0].Mode = mode
		cfg.Policies[0].Retention = "sanitized"
		publish(t, cfg)
		w := gatewayRequest(ChatCompletionsHandler, sampleChat)
		if w.Code != 200 || !strings.Contains(w.Body.String(), sampleAddress) {
			t.Fatalf("reply %s", w.Body.String())
		}
		waitRelayLogs(t)
		var row models.ChatIO
		requireNoError(t, models.DB.Last(&row).Error)
		text := string(row.Input) + row.OfString
		if strings.Contains(text, "@") || strings.Contains(text, privacy.Prefix) || strings.Count(text, "[REDACTED]") < 3 {
			t.Fatalf("stored unsafe %s", text)
		}
	}
}
func TestPrivacyExtraBodyAndRedirect(t *testing.T) {
	var redirected atomic.Bool
	trap := relayServer(t, func(w http.ResponseWriter, r *http.Request) { redirected.Store(true) })
	var sent atomic.Bool
	up := relayServer(t, func(w http.ResponseWriter, r *http.Request) {
		sent.Store(true)
		raw, _ := io.ReadAll(r.Body)
		if bytes.Contains(raw, []byte("@")) || !bytes.Contains(raw, []byte("REDACTED")) || r.Header.Get("Cookie") != "" {
			t.Errorf("extra body or cookies leaked %s", raw)
		}
		http.Redirect(w, r, trap.URL, 307)
	})
	cfg := setupPrivacy(t, up.URL)
	link := relayLink(t)
	link.ExtraBody = map[string]any{"metadata": map[string]any{"note": "admin@company.cn"}}
	link.CustomerHeaders = map[string]string{"Cookie": "server-secret"}
	link.WithHeader = new(true)
	requireNoError(t, models.DB.Save(&link).Error)
	publish(t, cfg)
	w := gatewayRequest(ChatCompletionsHandler, sampleChat)
	if w.Code == 200 || !sent.Load() || redirected.Load() {
		t.Fatalf("redirect status %d, sent=%v trap=%v", w.Code, sent.Load(), redirected.Load())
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
	var attempts atomic.Int32
	var previous atomic.Value
	up := relayServer(t, func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		if bytes.Contains(raw, []byte("@")) || bytes.Contains(raw, []byte(exitTicket)) || bytes.Contains(raw, []byte(forbidden)) {
			t.Errorf("sensitive data: %s", raw)
		}
		if attempts.Add(1) == 1 {
			previous.Store(gjson.GetBytes(raw, "top_k").Str)
			if !strings.Contains(gjson.GetBytes(raw, "top_k").Str, privacy.Prefix) {
				t.Error("missing initial parameter marker")
			}
			w.WriteHeader(http.StatusBadRequest)
			io.WriteString(w, `{"error":{"message":"Unrecognized request argument supplied: top_k"}}`)
			return
		}
		if gjson.GetBytes(raw, "top_k").Exists() {
			t.Error("parameter retained")
		}
		fmt.Fprintf(w, `{"choices":[{"message":{"content":"%s %s"}}],"usage":{"total_tokens":3}}`, gjson.GetBytes(raw, "messages.0.content").Str, previous.Load())
	})
	cfg := setupPrivacyScope(t, up.URL, scope)
	publish(t, cfg)
	body := fmt.Sprintf(exitMessages, kept)
	w := gatewayRequest(ChatCompletionsHandler, strings.Replace(body, `"model"`, fmt.Sprintf(`"top_k":%q,"model"`, removed), 1))
	if w.Code != 200 || attempts.Load() != 2 || !strings.Contains(w.Body.String(), kept) || !strings.Contains(w.Body.String(), privacy.Prefix) || strings.Contains(w.Body.String(), forbidden) {
		t.Fatalf("unexpected authority: %d %d %s", attempts.Load(), w.Code, w.Body.String())
	}
}

func TestPrivacyMessagesToChat(t *testing.T) {
	up := relayServer(t, func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		if bytes.Contains(raw, []byte("@")) || !bytes.Contains(raw, []byte(privacy.Prefix)) {
			t.Errorf("bridge request %s", raw)
		}
		text := exitInput(raw, "messages.0.content")
		fmt.Fprintf(w, `{"id":"chatcmpl-m","model":"test","choices":[{"index":0,"message":{"role":"assistant","content":%q},"finish_reason":"stop"}],"usage":{"total_tokens":3}}`, text)
	})
	publish(t, setupPrivacy(t, up.URL))
	w := gatewayRequest(Messages, sampleChat)
	if w.Code != 200 || gjson.GetBytes(w.Body.Bytes(), "content.0.text").Str != sampleAddress {
		t.Fatalf("%d %s", w.Code, w.Body.String())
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
	var calls atomic.Int32
	up := relayServer(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		io.WriteString(w, `{"input_tokens":12}`)
	})
	cfg := setupPrivacy(t, up.URL)
	configureCounter(t, up.URL, "test")
	publish(t, cfg)
	w := gatewayRequest(func(c *gin.Context) {
		c.Request.Body = io.NopCloser(&invalidateReader{Reader: c.Request.Body})
		CountTokens(c)
	}, sampleChat)
	if w.Code != 503 || calls.Load() != 0 {
		t.Fatalf("revoked endpoint: HTTP %d calls=%d", w.Code, calls.Load())
	}
	flushAsyncLogs(t)
	var ev models.PrivacyEvent
	if err := models.DB.Where("trace = ?", w.Header().Get("X-LLMIO-Trace")).First(&ev).Error; err != nil || ev.Attempts != 0 || ev.Outcome != "privacy_unavailable" {
		t.Fatalf("revoked before dispatch: attempts=%d outcome=%q err=%v", ev.Attempts, ev.Outcome, err)
	}
}

type invalidateReader struct{ io.Reader }

func (r *invalidateReader) Read(b []byte) (int, error) {
	InvalidateCountTokensConfig()
	return r.Reader.Read(b)
}

func TestPrivacyFieldExceptionLifecycle(t *testing.T) {
	const public = "synth.public@example.org"
	up := relayServer(t, func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		if gjson.GetBytes(raw, "messages.0.content").Str != public || !strings.HasPrefix(gjson.GetBytes(raw, "messages.1.content").Str, privacy.Prefix) {
			t.Errorf("wrong field scope: %s", raw)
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
	if w.Code != 200 {
		t.Fatalf("forwarding: %d %s", w.Code, w.Body.String())
	}
	draft, _, _ = service.PublicPrivacy(models.DB)
	payload, _ := json.Marshal(map[string]any{"config": draft, "document": true, "sample": body})
	r := gin.New()
	RegisterPrivacy(r.Group("/api"), true)
	w = httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest("POST", "/api/privacy/preview", bytes.NewReader(payload)))
	if w.Code != 200 || strings.Contains(w.Body.String(), public) || gjson.Get(w.Body.String(), "data.counts.EMAIL").Int() != 1 || strings.Count(w.Body.String(), "REDACTED") != 2 {
		t.Fatalf("unsafe preview: %s", w.Body.String())
	}
}

func TestPrivacyImageDecisionAudit(t *testing.T) {
	var calls atomic.Int32
	up := relayServer(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		body, _ := io.ReadAll(r.Body)
		if bytes.Contains(body, []byte(sampleAddress)) || !bytes.Contains(body, []byte("private.png")) {
			t.Error("incorrect upstream body")
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"choices":[{"message":{"content":"ok"}}],"usage":{"total_tokens":3}}`)
	})
	cfg := setupPrivacy(t, up.URL)
	requireNoError(t, models.DB.Model(&models.ModelWithProvider{}).Where("id=1").Update("image", true).Error)
	raw := `{"model":"m-test","messages":[{"role":"user","content":[{"type":"image_url","image_url":{"url":"https://example.org/private.png"}},{"type":"text","text":"alice@company.cn"}]}]}`
	router := gin.New()
	RegisterPrivacy(router.Group("/api"), true)
	for _, allow := range []bool{false, true} {
		if allow {
			cfg.Policies[0].AllowUnchecked = []string{"image"}
		}
		payload, _ := json.Marshal(gin.H{"config": cfg, "document": true, "sample": raw, "model": "m-test"})
		preview := httptest.NewRecorder()
		router.ServeHTTP(preview, httptest.NewRequest("POST", "/api/privacy/preview", bytes.NewReader(payload)))
		data := gjson.Get(preview.Body.String(), "data")
		if data.Get("issues.0.reason").Str != "image" || data.Get("partial").Bool() != allow || (!allow && data.Get("http_status").Int() != 422) || (allow && data.Get("action").Str != "mask") || strings.Contains(preview.Body.String(), "private.png") || calls.Load() != 0 {
			t.Fatal(preview.Body.String())
		}
		publish(t, cfg)
		w := gatewayRequest(ChatCompletionsHandler, raw)
		flushAsyncLogs(t)
		ev := relayAudit(t, w.Header().Get("X-LLMIO-Trace"))
		if ev.Model != "m-test" || ev.Partial != allow || gjson.GetBytes(ev.Issues, "0.reason").Str != "image" || bytes.Contains(ev.Issues, []byte("private.png")) {
			t.Fatal(ev.Model, ev.Partial, string(ev.Issues))
		}
		if allow {
			if w.Code != 200 || ev.Outcome != "ok" || calls.Load() != 1 {
				t.Fatal(w.Code, w.Body.String(), ev.Outcome)
			}
		} else if w.Code != 422 || ev.Outcome != "privacy_uninspectable" || calls.Load() != 0 {
			t.Fatal(w.Code, ev.Outcome)
		}
	}
}

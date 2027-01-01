package handler

import (
	"bytes"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/atopos31/llmio/consts"
	"github.com/atopos31/llmio/internal/chatgpt"
	"github.com/atopos31/llmio/middleware"
	"github.com/atopos31/llmio/models"
	"github.com/atopos31/llmio/service"
	"github.com/gin-gonic/gin"
)

func countLogs(t *testing.T, status string) int64 {
	t.Helper()
	var n int64
	requireNoError(t, models.DB.Model(&models.ChatLog{}).Where("status = ?", status).Count(&n).Error)
	return n
}

func checkGatewaySuccesses(t *testing.T, want int64) {
	t.Helper()
	waitRelayLogs(t)
	if got := countLogs(t, consts.StatusSuccess); got != want {
		t.Fatalf("gateway success logs: got %d, want %d", got, want)
	}
}

type planMock func(*http.Request) (*http.Response, error)

func (f planMock) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

// Exercise both independent authentication boundaries and the real routing
// stack. No network, saved user login, or live subscription is used.
func TestChatGPTGateway(t *testing.T) {
	// The real middleware starts a process-wide key usage flusher that outlives
	// temporary handler databases. Isolate it and the mock default transport.
	if os.Getenv("LLMIO_TEST_CHATGPT_CHILD") == "" {
		for _, mode := range []string{"1", "local"} {
			cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestChatGPTGateway$")
			cmd.Env = append(os.Environ(), "LLMIO_TEST_CHATGPT_CHILD="+mode)
			if output, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("gateway subprocess %s: %v\n%s", mode, err, output)
			}
		}
		return
	}
	local := os.Getenv("LLMIO_TEST_CHATGPT_CHILD") == "local"
	setupModelDB(t, "https://example.invalid", 30, 1, "personal", syntheticSQLite)
	requireNoError(t, models.DB.AutoMigrate(&models.AuthKey{}))
	t.Setenv("LLMIO_CREDENTIAL_ENCRYPTION_KEY", base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{3}, 32)))
	t.Setenv("LLMIO_CREDENTIAL_ENCRYPTION_KEY_FILE", "")
	if local {
		t.Setenv("LLMIO_CREDENTIAL_ENCRYPTION_KEY", "")
	}
	m, err := chatgpt.OpenManaged(models.DB, true, t.TempDir())
	requireNoError(t, err)
	old, transport := chatgpt.Default, http.DefaultTransport
	t.Cleanup(func() { chatgpt.Default, http.DefaultTransport = old, transport; service.InvalidateAuthKeyCache() })
	chatgpt.Default = m
	router := gin.New()
	RegisterChatGPT(router, router.Group("/api", middleware.Auth("administrator")), true)
	router.GET("/api/models/opencode/:id", middleware.Auth("administrator"), GetOpenCodeModels)
	router.GET("/api/models/quickstart/:id", middleware.Auth("administrator"), GetQuickstartModels)
	auth := middleware.AuthOpenAI(middleware.AuthConfig{AdminToken: "administrator", AllowAdminTokenInference: true})
	router.POST("/v1/responses", auth, ResponsesHandler)
	router.GET("/v1/models", auth, OpenAIModelsHandler)
	discovery := router.Group("/v1/discovery", auth)
	RegisterOpenCodeDiscovery(discovery, "/responses", consts.StyleOpenAIRes)
	RegisterOpenCodeDiscovery(discovery, "/chat", consts.StyleOpenAI)
	router.POST("/v1/chat/completions", auth, ChatCompletionsHandler)
	request := func(method, path, key string, payload any) *httptest.ResponseRecorder {
		t.Helper()
		r := jsonRequest(t, method, path, marshalJSON(t, payload))
		if local {
			r.Host = "127.0.0.1:7070"
			r.RemoteAddr = "127.0.0.1:45678"
		}
		if key != "" {
			r.Header.Set("Authorization", "Bearer "+key)
		}
		w := serveRequest(router, r)
		if strings.Contains(w.Body.String(), "fake-access") || strings.Contains(w.Body.String(), "fake-refresh") {
			t.Fatal("credential returned")
		}
		return w
	}
	for _, key := range []string{"", "device"} {
		if w := request("GET", "/api/chatgpt/usage", key, nil); w.Code != 401 {
			t.Fatalf("unauthorized usage: %d", w.Code)
		}
		for _, path := range []string{"pair", "local", "setup"} {
			if w := request("POST", "/api/chatgpt/"+path, key, nil); w.Code != 401 {
				t.Fatalf("unauthorized %s: %d", path, w.Code)
			}
		}
	}
	post := func(path, key string, body any) map[string]string {
		w := request("POST", path, key, body)
		var out struct{ Data map[string]string }
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &out) != nil {
			t.Fatalf("%s failed: %d", path, w.Code)
		}
		return out.Data
	}
	var start map[string]string
	if local {
		start = post("/api/chatgpt/local", "administrator", nil)
		status := request("GET", "/api/chatgpt", "administrator", nil).Body.String()
		if !strings.Contains(status, `"key_mode":"auto"`) || !strings.Contains(status, `"local_pending":true`) || start["secret"] != "" {
			t.Fatal("unsafe or unavailable local login")
		}
	} else {
		if request("POST", "/api/chatgpt/local", "administrator", nil).Code != 403 {
			t.Fatal("remote loopback start")
		}
		pair := post("/api/chatgpt/pair", "administrator", nil)
		expiresAt, err := time.Parse(time.RFC3339Nano, pair["expires_at"])
		if err != nil || expiresAt.Before(time.Now().Add(4*time.Minute)) || expiresAt.After(time.Now().Add(6*time.Minute)) {
			t.Fatalf("pair expiry is not about five minutes ahead: %q (%v)", pair["expires_at"], err)
		}
		code := pair["code"]
		start = post("/oauth/chatgpt/start", "", gin.H{"code": code, "port": 1455})
	}
	u, err := url.Parse(start["url"])
	requireNoError(t, err)
	signing, err := rsa.GenerateKey(rand.Reader, 2048)
	requireNoError(t, err)
	encode := base64.RawURLEncoding.EncodeToString
	const issued = "oaiapp_1234567890abcdef"
	now := time.Now()
	claims, _ := json.Marshal(gin.H{"iss": "https://auth.openai.com", "aud": issued, "sub": "person", "iat": now.Unix(), "exp": now.Add(time.Hour).Unix(), "nonce": u.Query().Get("nonce")})
	parts := encode([]byte(`{"alg":"RS256","kid":"test"}`)) + "." + encode(claims)
	hash := sha256.Sum256([]byte(parts))
	sig, err := rsa.SignPKCS1v15(rand.Reader, signing, crypto.SHA256, hash[:])
	requireNoError(t, err)
	calls := 0
	var tiers []string
	rejectFast := false
	checkCache := false
	wantAffinity := false
	var sentSession, sentThread string
	var failure string
	restricted := false
	failSync := true
	rateLimited := false
	http.DefaultTransport = planMock(func(req *http.Request) (*http.Response, error) {
		var body string
		switch req.URL.String() {
		case "https://auth.openai.com/api/accounts/oauth/token":
			challenge := sha256.Sum256([]byte(req.PostFormValue("code_verifier")))
			if encode(challenge[:]) != u.Query().Get("code_challenge") {
				t.Fatal("PKCE mismatch")
			}
			body = `{"access_token":"fake-access","refresh_token":"fake-refresh","expires_in":3600,"scope":"openid email profile offline_access resource.invoke chatgpt.tokens.use.direct","token_type":"Bearer","id_token":"` + parts + "." + encode(sig) + `"}`
		case "https://auth.openai.com/.well-known/jwks.json":
			body = `{"keys":[{"kid":"test","alg":"RS256","kty":"RSA","use":"sig","n":"` + encode(signing.N.Bytes()) + `","e":"AQAB"}]}`
		case chatgpt.Base + "/models":
			if failSync {
				return &http.Response{StatusCode: 503, Header: make(http.Header), Body: http.NoBody}, nil
			}
			body = `{"models":[{"slug":"upstream","visibility":"list"}]}`
		case chatgpt.Base + "/responses":
			calls++
			raw, _ := io.ReadAll(req.Body)
			var data map[string]any
			if json.Unmarshal(raw, &data) != nil || data["store"] != false || data["stream"] != true || data["model"] != "upstream" || req.Header.Get("Authorization") != "Bearer fake-access" {
				t.Fatal("invalid upstream inference")
			}
			session, thread := req.Header.Get("session-id"), req.Header.Get("thread-id")
			if req.Header.Get("session_id") != "" || req.Header.Get("X-Opencode-Session") != "" || req.Header.Get("X-Client-Request-Id") != "" {
				t.Fatal("unexpected legacy or client headers on subscription request")
			}
			sentSession, sentThread = session, thread
			if wantAffinity {
				if len(session) != 64 || len(thread) != 64 {
					t.Fatal("expected scoped session-id and thread-id on subscription request")
				}
			} else if session != "" || thread != "" {
				t.Fatal("unexpected session headers in passthrough mode")
			}
			if checkCache && (!bytes.Contains(raw, []byte(`"prompt_cache_options":{"mode":"explicit"}`)) ||
				!bytes.Contains(raw, []byte(`"prompt_cache_breakpoint":{"mode":"explicit"}`)) ||
				data["prompt_cache_key"] != "test-prefix" || data["prompt_cache_retention"] != nil) {
				t.Fatal("subscription lost cache options or breakpoint, or forwarded legacy retention")
			}
			for _, field := range []string{"max_output_tokens", "max_tokens", "max_completion_tokens"} {
				if _, ok := data[field]; ok {
					t.Fatalf("subscription received %s", field)
				}
			}
			tier, _ := data["service_tier"].(string)
			tiers = append(tiers, tier)
			if failure == mixedUnavailable {
				return &http.Response{Request: req, StatusCode: 503, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(failure))}, nil
			}
			if failure == mixedPartial {
				r, w := io.Pipe()
				go func() {
					defer w.Close()
					_, _ = io.WriteString(w, mixedPartial)
					<-req.Context().Done()
				}()
				return &http.Response{Request: req, StatusCode: 200, Header: make(http.Header), Body: r}, nil
			}
			if failure == mixedFastLimit {
				return &http.Response{Request: req, StatusCode: 429, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(failure))}, nil
			}
			if failure == mixedTierRejected {
				return &http.Response{Request: req, StatusCode: 400, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(failure))}, nil
			}
			if rejectFast && tier == "fast" {
				if strings.HasPrefix(failure, `{"error":`) {
					return &http.Response{Request: req, StatusCode: 400, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(failure))}, nil
				}
				return &http.Response{Request: req, StatusCode: 400, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(`{"error":{"code":"unsupported_parameter","param":"service_tier","message":"PRIVATE"}}`))}, nil
			}
			if rateLimited {
				return &http.Response{Request: req, StatusCode: 429, Header: http.Header{"Retry-After": {"120"}}, Body: http.NoBody}, nil
			}
			if restricted {
				return &http.Response{Request: req, StatusCode: 403, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(`{"error":{"code":"subscription_sharing_user_not_eligible","message":"private"}}`))}, nil
			}
			body = `data: {"type":"response.completed","response":{"id":"resp_1","status":"completed","output":[],"usage":{"input_tokens":1,"input_tokens_details":{"cached_tokens":1},"output_tokens":2}}}` + "\n\n"
			if failure != "" {
				body = failure
			} else {
				body = "data: {\"type\":\"codex.rate_limits\",\"rate_limits\":{\"primary\":{\"window_minutes\":300,\"used_percent\":0}}}\r\n\r\n" + body
			}
		case "https://auth.openai.com/api/accounts/oauth/revoke":
		default:
			t.Fatalf("unexpected network destination: %s", req.URL.Host)
		}
		header := make(http.Header)
		if req.URL.String() == chatgpt.Base+"/responses" {
			header.Set("X-Codex-Secondary-Window-Minutes", "10080")
			header.Set("X-Codex-Secondary-Used-Percent", "36.2")
			header.Set("X-Codex-Secondary-Reset-At", strconv.FormatInt(time.Now().Add(time.Hour).Unix(), 10))
		}
		return &http.Response{Request: req, StatusCode: 200, Header: header, Body: io.NopCloser(strings.NewReader(body))}, nil
	})
	query := url.Values{"client_id": {issued}, "code": {"test-code"}, "state": {u.Query().Get("state")}}
	if local {
		failSync = false
		callback := u.Query().Get("redirect_uri")
		if !strings.HasPrefix(callback, "http://127.0.0.1:") || !strings.HasSuffix(callback, "/auth/callback") {
			t.Fatal("non-loopback callback")
		}
		client := http.Client{Transport: &http.Transport{DisableKeepAlives: true}, Timeout: 10 * time.Second}
		for _, tc := range []struct {
			query string
			code  int
		}{{"state=incorrect", 404}, {query.Encode(), 200}} {
			res, err := client.Get(callback + "?" + tc.query)
			if err != nil {
				t.Fatal("callback failed")
			}
			_, _ = io.Copy(io.Discard, res.Body)
			res.Body.Close()
			if res.StatusCode != tc.code || res.Header.Get("Cache-Control") != "no-store" {
				t.Fatalf("local callback HTTP %d", res.StatusCode)
			}
		}
		s := m.Status()
		if s.Pairing || !s.Connected || len(s.Models) != 1 {
			t.Fatal("local login or auto-sync failed")
		}
		payload := gin.H{"upstream": "upstream", "model": "personal-code", "device": "opencode", "authorized_at": s.AuthorizedAt.Add(-time.Second)}
		stale := request("POST", "/api/chatgpt/setup", "administrator", payload)
		checkEnvelope(t, "stale grant", stale, 200, 400, nil)
		payload["authorized_at"] = s.AuthorizedAt
		w := request("POST", "/api/chatgpt/setup", "administrator", payload)
		var out struct {
			Data struct {
				Key string
				ID  uint `json:"key_id"`
			}
		}
		if json.Unmarshal(w.Body.Bytes(), &out) != nil || out.Data.Key == "" || out.Data.ID == 0 || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatal("device setup failed")
		}
		catalog := request("GET", "/api/models/opencode/"+strconv.Itoa(int(out.Data.ID)), "administrator", nil).Body.String()
		if strings.Count(catalog, `"personal-code"`) != 2 || strings.Contains(catalog, out.Data.Key) {
			t.Fatal("bad device catalog")
		}
		if w := request("POST", "/v1/responses", out.Data.Key, gin.H{"model": "personal-code", "input": "hello"}); w.Code != 200 || calls != 1 {
			t.Fatalf("new device request HTTP %d", w.Code)
		}
		if w := request("POST", "/v1/responses", out.Data.Key, gin.H{"model": "personal", "input": "hello"}); w.Code == 200 || calls != 1 {
			t.Fatal("new key has unrelated permissions")
		}
		checkGatewaySuccesses(t, 1)
		payload["model"] = "personal-vision"
		for _, create := range []bool{true, false} {
			payload["device"] = "vision-" + strconv.FormatBool(create)
			payload["capabilities"] = gin.H{"image": create, "structured_output": create, "tool_call": !create}
			w := request("POST", "/api/chatgpt/setup", "administrator", payload)
			var device struct{ Data struct{ Key string } }
			if json.Unmarshal(w.Body.Bytes(), &device) != nil || device.Data.Key == "" {
				t.Fatalf("capability setup create=%t failed", create)
			}
			catalog := request("GET", "/v1/discovery/responses/model/info", device.Data.Key, nil).Body.String()
			for _, capability := range []string{`"supports_vision":true`, `"supports_response_schema":true`, `"supports_function_calling":false`} {
				if !strings.Contains(catalog, capability) {
					t.Errorf("create=%t catalog missing %s", create, capability)
				}
			}
		}
		testFastGateway(t, request, s.AuthorizedAt, out.Data.Key, &tiers, &rejectFast, &failure)
		testMixedGateway(t, router, request, s.ProviderID, out.Data.Key, &tiers, &failure)
		return
	}
	finish := gin.H{"secret": start["secret"], "query": query.Encode()}
	post("/oauth/chatgpt/finish", "", finish)
	if s := m.Status(); !s.Connected || s.Syncing || s.Status != "sync_failed" || len(s.Models) != 0 {
		t.Fatal("authorization and catalog failure not distinguished")
	}
	failSync = false
	if w := request("POST", "/api/chatgpt/sync", "administrator", nil); w.Code != 200 || !strings.Contains(w.Body.String(), `"status":"connected"`) {
		t.Fatal("manual synchronization did not restore the catalog")
	}
	if w := request("POST", "/oauth/chatgpt/finish", "", finish); w.Code != 403 {
		t.Fatal("callback replay")
	}
	s := m.Status()
	if !s.Connected || len(s.Models) != 1 {
		t.Fatal("authorization or sync failed")
	}
	requireNoError(t, models.DB.Model(&models.ModelWithProvider{}).Where("model_id = 1").Updates(map[string]any{"provider_id": s.ProviderID, "provider_model": "upstream", "tool_call": true}).Error)
	keyIDs := map[string]uint{}
	for _, key := range []string{"device", "second", "broad", "other"} {
		var allowed []string
		switch key {
		case "broad":
			// Full-model keys have no explicit model allowlist.
		case "other":
			allowed = []string{"unrelated"}
		default:
			allowed = []string{"personal"}
		}
		authKey := models.AuthKey{Name: key, Key: key, Models: allowed, Status: new(true), AllowAll: new(key == "broad")}
		requireNoError(t, models.DB.Create(&authKey).Error)
		keyIDs[key] = authKey.ID
	}
	service.InvalidateAuthKeyCache()
	for _, mode := range []string{"responses", "chat", "responses/native", "chat/native"} {
		for _, key := range []string{"device", "broad", "other", "administrator"} {
			list := request("GET", "/v1/discovery/"+mode+"/model/info", key, nil)
			want := mode != "chat/native" && (key == "device" || key == "broad")
			if list.Code != 200 || strings.Contains(list.Body.String(), `"model_name":"personal"`) != want {
				t.Fatalf("subscription discovery for %s (%s): %d %s", key, mode, list.Code, list.Body)
			}
		}
	}
	for _, key := range []string{"device", "broad", "other"} {
		path := "/api/models/opencode/" + strconv.Itoa(int(keyIDs[key]))
		w := request("GET", path+"?details=1", "administrator", nil)
		var preview struct {
			Native struct {
				Chat, Responses, Anthropic []string
				Metadata                   map[string]map[string]struct{ Tools bool }
			}
		}
		checkEnvelope(t, "subscription preview", w, 200, 200, &preview)
		native := preview.Native
		allowed := key != "other"
		if len(native.Chat) != 0 || len(native.Anthropic) != 0 || len(native.Metadata["chat"]) != 0 || len(native.Metadata["anthropic"]) != 0 ||
			(len(native.Responses) == 1 && native.Responses[0] == "personal") != allowed || native.Metadata["responses"]["personal"].Tools != allowed ||
			(!allowed && strings.Contains(w.Body.String(), "personal")) {
			t.Fatalf("unexpected subscription preview for %s: %s", key, w.Body.String())
		}
		openCode := request("GET", path, "administrator", nil)
		quickstart := request("GET", "/api/models/quickstart/"+strconv.Itoa(int(keyIDs[key])), "administrator", nil)
		if openCode.Code != 200 || quickstart.Code != 200 {
			t.Fatalf("%s catalog unavailable: %d %d", key, openCode.Code, quickstart.Code)
		}
		if key == "other" {
			if strings.Contains(openCode.Body.String(), `"personal"`) || strings.Contains(quickstart.Body.String(), `"personal"`) {
				t.Fatalf("restricted key discovered unrelated subscription: %s %s", openCode.Body.String(), quickstart.Body.String())
			}
			continue
		}
		if strings.Count(openCode.Body.String(), `"personal"`) != 2 || !strings.Contains(quickstart.Body.String(), `"personal"`) {
			t.Fatalf("%s catalog missing subscription: %s %s", key, openCode.Body.String(), quickstart.Body.String())
		}
	}
	input := gin.H{"model": "personal", "input": "hi", "stream": true, "max_output_tokens": 120243}
	readUsage := func(code int, data any) {
		t.Helper()
		w := request("GET", "/api/chatgpt/usage", "administrator", nil)
		if w.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("usage: HTTP %d Cache-Control=%q %s", w.Code, w.Header().Get("Cache-Control"), w.Body)
		}
		checkEnvelope(t, "ChatGPT usage", w, 200, code, data)
	}
	for _, removed := range []struct {
		method, path string
		body         any
	}{
		{"GET", "/api/chatgpt/quota", nil},
		{"POST", "/api/chatgpt/diagnostics", gin.H{"authorized_at": s.AuthorizedAt, "enabled": true}},
	} {
		if w := request(removed.method, removed.path, "administrator", removed.body); w.Code != http.StatusNotFound {
			t.Fatalf("removed endpoint %s %s: %d", removed.method, removed.path, w.Code)
		}
	}
	const forbiddenMessage = "ChatGPT requires an API key with full or explicit model access"
	if w := request("GET", "/v1/models", "administrator", nil); w.Code != 200 || strings.Contains(w.Body.String(), "personal") {
		t.Fatal("subscription visible to admin token")
	}
	if w := request("POST", "/v1/responses", "administrator", input); w.Code != 403 || !strings.Contains(w.Body.String(), `"type":"model_forbidden"`) || !strings.Contains(w.Body.String(), `"code":403`) || !strings.Contains(w.Body.String(), forbiddenMessage) || strings.Contains(w.Body.String(), `"trace_id":""`) {
		t.Fatalf("expected compatible permission error, got %d %.150s", w.Code, w.Body.String())
	}
	openRouter := gin.New()
	openRouter.GET("/v1/models", middleware.AuthOpenAI(middleware.AuthConfig{}), OpenAIModelsHandler)
	openRouter.POST("/v1/responses", middleware.AuthOpenAI(middleware.AuthConfig{}), ResponsesHandler)
	noKey := func(method, path string, payload any) *httptest.ResponseRecorder {
		t.Helper()
		return serveRequest(openRouter, jsonRequest(t, method, path, marshalJSON(t, payload)))
	}
	if w := noKey("GET", "/v1/models", nil); w.Code != 200 || strings.Contains(w.Body.String(), "personal") {
		t.Fatal("subscription visible without an API key")
	}
	if w := noKey("POST", "/v1/responses", input); w.Code != 403 || !strings.Contains(w.Body.String(), forbiddenMessage) {
		t.Fatalf("no-key subscription access: %d %.150s", w.Code, w.Body.String())
	}
	if w := request("GET", "/v1/models", "other", nil); w.Code != 200 || strings.Contains(w.Body.String(), "personal") {
		t.Fatal("restricted key discovered unrelated subscription")
	}
	if w := request("POST", "/v1/responses", "other", input); w.Code != 403 || calls != 0 {
		t.Fatalf("restricted key called unrelated subscription: %d %.150s", w.Code, w.Body.String())
	}
	if w := request("GET", "/v1/models", "broad", nil); w.Code != 200 || !strings.Contains(w.Body.String(), "personal") {
		t.Fatalf("full-model key cannot discover subscription: %d %.150s", w.Code, w.Body.String())
	}
	if w := request("POST", "/v1/responses", "device", gin.H{"model": "personal", "input": "hi", "previous_response_id": "private-id"}); w.Code != 400 || strings.Contains(w.Body.String(), "private-id") || calls != 0 {
		t.Fatal("unsupported stored conversation should fail before dispatch")
	}
	if w := request("POST", "/v1/responses", "broad", input); w.Code != 200 || !strings.Contains(w.Body.String(), "response.completed") || strings.Contains(w.Body.String(), "rate_limits") {
		t.Fatalf("full-model key cannot call subscription: %d %.150s", w.Code, w.Body.String())
	}
	for _, key := range []string{"device", "second"} {
		if w := request("GET", "/v1/models", key, nil); w.Code != 200 || !strings.Contains(w.Body.String(), "personal") {
			t.Fatalf("model discovery: %d %.140s", w.Code, w.Body.String())
		}
		w := request("POST", "/v1/responses", key, input)
		if w.Code != 200 || !strings.Contains(w.Body.String(), "response.completed") ||
			strings.Contains(w.Body.String(), "rate_limits") || w.Header().Get("X-Codex-Secondary-Used-Percent") != "" {
			t.Fatalf("device %s: %d: %.150s", key, w.Code, w.Body.String())
		}
	}
	checkGatewaySuccesses(t, 3)
	checkUsage := func(reported, input, output, cached int64) {
		t.Helper()
		var result struct {
			Periods []service.ChatGPTPeriod `json:"periods"`
		}
		readUsage(200, &result)
		if len(result.Periods) != 2 {
			t.Fatalf("expected both periods, got %d", len(result.Periods))
		}
		for _, p := range result.Periods {
			if p.Reported != reported || p.Input != input || p.Output != output || p.Cached != cached ||
				len(p.Models) != 1 || p.Models[0].Tokens != input+output {
				t.Fatalf("unexpected gateway totals: %+v", p)
			}
		}
	}
	checkUsage(3, 3, 6, 3)
	if calls != 3 {
		t.Fatalf("unexpected inference count after quota removal: %d", calls)
	}
	var usageRows []models.ChatLog
	requireNoError(t, models.DB.Where("status=?", consts.StatusSuccess).Find(&usageRows).Error)
	for _, row := range usageRows {
		if row.BridgeNotes != "dropped_max_output_tokens,tier_request_default,tier_actual_unknown" {
			t.Errorf("unexpected subscription notes: %q", row.BridgeNotes)
		}
		if row.Usage.PromptTokens != 1 || row.Usage.CompletionTokens != 2 || row.Usage.TotalTokens != 3 {
			t.Errorf("missing device usage for key %d", row.AuthKeyID)
		}
	}
	w := request("POST", "/v1/chat/completions", "second", gin.H{"model": "personal", "messages": []gin.H{{"role": "user", "content": "hi"}}, "max_tokens": 5, "max_completion_tokens": 10})
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"choices"`) {
		t.Fatalf("chat aggregation failed: %d %.150s", w.Code, w.Body.String())
	}
	// The ordinary association makes the model available to administrators
	// without expanding the scope of restricted device keys.
	paid := models.ModelWithProvider{ModelID: 1, ProviderID: 1, ProviderModel: "paid", Status: new(true), Weight: 1, ToolCall: new(true)}
	requireNoError(t, models.DB.Create(&paid).Error)
	service.InvalidateModelRouteCache()
	for _, key := range []string{"device", "broad", "administrator", "other"} {
		want := 1
		if key == "other" {
			want = 0
		}
		if w := request("GET", "/v1/models", key, nil); w.Code != 200 || strings.Count(w.Body.String(), `"id":"personal"`) != want {
			t.Errorf("incorrect mixed model visibility for %s", key)
		}
	}
	for _, style := range []string{consts.StyleOpenAI, consts.StyleChatGPT} {
		if list, err := service.ModelsByTypes(t.Context(), style); err != nil || len(list) != 1 || list[0].Name != "personal" {
			t.Errorf("mixed model missing from %s configuration options: count=%d err=%v", style, len(list), err)
		}
	}
	if w := request("POST", "/v1/responses", "other", input); w.Code != 403 || calls != 4 {
		t.Fatal("unauthorized mixed route")
	}
	requireNoError(t, models.DB.Delete(&paid).Error)
	service.InvalidateModelRouteCache()
	if w := request("GET", "/v1/models", "device", nil); w.Code != 200 || !strings.Contains(w.Body.String(), "personal") {
		t.Fatal("subscription not restored after removing paid association")
	}
	if list, err := service.ModelsByTypes(t.Context(), consts.StyleChatGPT); err != nil || len(list) != 1 || list[0].Name != "personal" {
		t.Fatal("standalone subscription missing from configuration options", err)
	}
	checkGatewaySuccesses(t, 4)
	beforeErrors := countLogs(t, consts.StatusError)
	failure = `data: {"type":"response.failed","response":{"status":"failed","error":{"code":"server_error"},"usage":{"input_tokens":13,"output_tokens":2}}}` + "\n\n"
	for _, path := range []string{"/v1/responses", "/v1/chat/completions"} {
		payload := gin.H{"model": "personal", "input": "hi"}
		if path == "/v1/chat/completions" {
			payload = gin.H{"model": "personal", "messages": []gin.H{{"role": "user", "content": "hi"}}}
		}
		if w := request("POST", path, "device", payload); w.Code != 502 {
			t.Errorf("%s failed aggregate HTTP %d", path, w.Code)
		}
	}
	if w := request("POST", "/v1/responses", "device", input); !strings.Contains(w.Body.String(), "response.failed") {
		t.Error("lost streamed failure")
	}
	checkGatewaySuccesses(t, 4)
	var failedRows []models.ChatLog
	requireNoError(t, models.DB.Where("status = ?", consts.StatusError).Find(&failedRows).Error)
	if got := int64(len(failedRows)) - beforeErrors; got < 3 {
		t.Fatalf("new gateway error logs: got %d, want at least 3", got)
	}
	metered := 0
	for _, row := range failedRows {
		if row.Usage.PromptTokens == 13 && row.Usage.CompletionTokens == 2 && row.Usage.TotalTokens == 15 {
			metered++
		}
	}
	if metered != 3 {
		t.Errorf("failed responses with usage: %d, want 3", metered)
	}
	checkUsage(7, 43, 14, 4)
	// A failed aggregate must release the subscription slot. Verify that
	// conversion can still deliver a subsequent successful tool call.
	failure = `data: {"type":"response.completed","response":{"id":"resp_tool","status":"completed","output":[{"id":"fc_1","type":"function_call","name":"list_files","call_id":"call_real","arguments":"{}"}],"usage":{"input_tokens":7,"output_tokens":3,"total_tokens":10}}}` + "\n\n"
	toolRequest := gin.H{"model": "personal", "messages": []gin.H{{"role": "user", "content": "list"}}, "tools": []gin.H{{"type": "function", "function": gin.H{"name": "list_files", "parameters": gin.H{"type": "object"}}}}}
	if w := request("POST", "/v1/chat/completions", "device", toolRequest); w.Code != 200 || !strings.Contains(w.Body.String(), `"id":"call_real"`) || !strings.Contains(w.Body.String(), `"finish_reason":"tool_calls"`) {
		t.Fatalf("tool call after failed aggregate: HTTP %d %.150s", w.Code, w.Body.String())
	}
	failure = ""
	restricted = true
	beforeDenied := calls
	for range 2 {
		if w := request("POST", "/v1/responses", "device", input); w.Code != 403 || strings.Contains(w.Body.String(), "private") {
			t.Errorf("restriction HTTP %d", w.Code)
		}
	}
	if calls != beforeDenied+1 || m.Status().Status != "restricted" {
		t.Error("restriction not enforced")
	}
	for _, key := range []string{"device", "broad"} {
		if w := request("GET", "/v1/models", key, nil); strings.Contains(w.Body.String(), "personal") {
			t.Errorf("restricted model still advertised to %s", key)
		}
	}
	restricted = false
	if err := m.Sync(t.Context()); err != nil || m.Status().Status != "connected" {
		t.Fatal("manual recovery failed", err)
	}
	lastSubscriptionLog := func() models.ChatLog {
		t.Helper()
		waitRelayLogs(t)
		var row models.ChatLog
		requireNoError(t, models.DB.Last(&row).Error)
		return row
	}
	partialEvent := `data: {"type":"response.incomplete","response":{"id":"resp_partial","status":"incomplete","incomplete_details":{"reason":"max_output_tokens"},"output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"partial"}]}],"usage":{"input_tokens":5,"output_tokens":2,"total_tokens":7}}}` + "\n\n"
	for _, stream := range []bool{false, true} {
		for _, chat := range []bool{false, true} {
			path := "/v1/responses"
			payload := gin.H{"model": "personal", "input": "hi", "stream": stream}
			if chat {
				path = "/v1/chat/completions"
				payload = gin.H{"model": "personal", "messages": []gin.H{{"role": "user", "content": "hi"}}, "stream": stream}
			}
			failure = partialEvent
			w := request("POST", path, "device", payload)
			text, terminal := `"text":"partial"`, `"status":"incomplete"`
			if chat {
				text, terminal = `"content":"partial"`, `"finish_reason":"length"`
			}
			if w.Code != 200 || !strings.Contains(w.Body.String(), text) || !strings.Contains(w.Body.String(), terminal) ||
				(!chat && !strings.Contains(w.Body.String(), `"incomplete_details":{"reason":"max_output_tokens"}`)) ||
				(chat && stream && !strings.Contains(w.Body.String(), "data: [DONE]")) {
				t.Errorf("lost partial result: %s stream=%t HTTP %d", path, stream, w.Code)
			}
			row := lastSubscriptionLog()
			if row.Status != consts.StatusError || row.Error != "[response_stream] response.incomplete: max_output_tokens" || row.TotalTokens != 7 {
				t.Errorf("%s stream=%t incomplete: %s %q tokens=%d", path, stream, row.Status, row.Error, row.TotalTokens)
			}
			failure = "event: response.completed\n" + `data: {"type":"response.failed","delta":1,"response":{"error":{"code":"server_error","message":"PRIVATE"},"usage":{"input_tokens":5,"output_tokens":2}}}` + "\n\n"
			w = request("POST", path, "device", payload)
			if strings.Contains(w.Body.String(), "PRIVATE") || strings.Contains(w.Body.String(), "[DONE]") ||
				(stream && (w.Code != 200 || !strings.Contains(w.Body.String(), `"error"`))) || (!stream && w.Code != 502) {
				t.Errorf("%s stream=%t conflicting failure: HTTP %d", path, stream, w.Code)
			}
			failed := lastSubscriptionLog()
			if failed.ID <= row.ID || failed.Status != consts.StatusError || strings.Contains(failed.Error, "PRIVATE") ||
				failed.PromptTokens != 5 || failed.CompletionTokens != 2 || failed.TotalTokens != 7 {
				t.Errorf("%s stream=%t conflicting failure log: %s usage=%+v", path, stream, failed.Status, failed.Usage)
			}
		}
	}
	previousID := lastSubscriptionLog().ID
	for _, tc := range []struct {
		details string
		cached  int64
		missing bool
	}{
		{`,"input_tokens_details":{"cached_tokens":0}`, 0, false},
		{`,"input_tokens_details":{"cached_tokens":7}`, 7, false},
		{"", 0, true},
	} {
		failure = `data: {"type":"response.completed","response":{"status":"completed","output":[],"usage":{"input_tokens":11,"output_tokens":2,"total_tokens":13` + tc.details + `}}}` + "\n\n"
		w := request("POST", "/v1/responses", "device", input)
		if w.Code != 200 || w.Body.String() != failure {
			t.Fatalf("implicit Responses stream changed: HTTP %d body=%q", w.Code, w.Body.String())
		}
		row := lastSubscriptionLog()
		d := row.PromptTokensDetails.CacheDiagnostic
		if row.ID <= previousID || row.Status != consts.StatusSuccess || row.UpstreamStyle != consts.StyleChatGPT ||
			d == nil || d.SessionPolicy != "passthrough" || d.SessionHeaderApplied || d.CacheMode != "implicit" {
			t.Fatalf("implicit Responses log: id=%d status=%s upstream=%s diagnostic=%+v", row.ID, row.Status, row.UpstreamStyle, d)
		}
		previousID = row.ID
		if row.PromptTokens != 11 || row.CompletionTokens != 2 || row.TotalTokens != 13 ||
			row.PromptTokensDetails.CachedTokens != tc.cached || row.PromptTokensDetails.CacheUnreported != tc.missing {
			t.Errorf("implicit Responses upstream=%s usage=%+v", tc.details, row.Usage)
		}
	}
	// The subscription can report total usage without saying whether any
	// input was cached. Check the serialized log, not just the client stream.
	checkCache = true
	for _, stream := range []bool{false, true} {
		if stream {
			checkChatGPTSessionAffinity(t, request, s.AuthorizedAt)
			wantAffinity = true
		}
		for _, path := range []string{"/v1/responses", "/v1/chat/completions"} {
			field := "input"
			if path == "/v1/chat/completions" {
				field = "messages"
			}
			payload := gin.H{
				"model": "personal", "stream": stream, "prompt_cache_key": "test-prefix",
				"prompt_cache_options": gin.H{"mode": "explicit"}, "prompt_cache_retention": "24h",
				field: []gin.H{{"role": "user", "content": []gin.H{
					{"type": "text", "text": "hi", "prompt_cache_breakpoint": gin.H{"mode": "explicit"}},
				}}},
			}
			for _, tc := range []struct {
				details string
				missing bool
				cached  int64
				write   string
				ttls    string
			}{
				{`{}`, true, 0, "", ""},
				{`null`, true, 0, "", ""},
				{"", true, 0, "", ""},
				{`{"cached_tokens":null}`, true, 0, "", ""},
				{`{"cached_tokens":0}`, false, 0, "", ""},
				{`{"cached_tokens":192000}`, false, 192000, "", ""},
				{`{"cache_write_tokens":0}`, true, 0, "0", ""},
				{`{"cached_tokens":192000,"cache_write_tokens":8,"cache_write_tokens_details":{"ttl_30m_tokens":8,"ttl_12h_tokens":0}}`, false, 192000, "8", `{"ttl_30m_tokens":8,"ttl_12h_tokens":0}`},
				{`{"cached_tokens":1,"cache_write_tokens":-1,"cache_write_tokens_details":{"ttl_30m_tokens":"bad","ttl_12h_tokens":2}}`, false, 1, "", `{"ttl_12h_tokens":2}`},
			} {
				details := ""
				if tc.details != "" {
					details = `,"input_tokens_details":` + tc.details
				}
				failure = `data: {"type":"response.completed","response":{"status":"completed","output":[],"usage":{"input_tokens":200000,"output_tokens":2006,"total_tokens":202006` + details + `}}}` + "\n\n"
				if w := request("POST", path, "device", payload); w.Code != 200 {
					t.Fatalf("%s stream=%t: HTTP %d", path, stream, w.Code)
				}
				row := lastSubscriptionLog()
				d := row.PromptTokensDetails.CacheDiagnostic
				if d == nil || d.SessionHeaderApplied != wantAffinity || !d.KeyPresent || !d.UpstreamKeyPresent || d.CacheMode != "explicit" || d.ExplicitBreakpoints != 1 || (d.SessionPolicy == "affinity") != wantAffinity {
					t.Fatalf("%s stream=%t cache diagnostic: %+v", path, stream, d)
				}
				encoded, err := json.Marshal(row.PromptTokensDetails)
				var logged map[string]json.RawMessage
				if err != nil || json.Unmarshal(encoded, &logged) != nil {
					t.Fatalf("invalid logged details: %s (%v)", encoded, err)
				}
				if string(logged["cache_write_tokens"]) != tc.write || string(logged["cache_write_tokens_details"]) != tc.ttls {
					t.Errorf("%s stream=%t upstream=%s logged=%s", path, stream, tc.details, encoded)
				}
				if row.PromptTokens != 200000 || row.CompletionTokens != 2006 || row.TotalTokens != 202006 ||
					row.PromptTokensDetails.CachedTokens != tc.cached ||
					row.PromptTokensDetails.CacheUnreported != tc.missing {
					t.Errorf("%s stream=%t upstream=%s usage=%+v", path, stream, tc.details, row.Usage)
				}
			}
		}
	}
	checkCache = false
	failure = ""
	sendSession := func(session, thread, openCode string) (string, string) {
		t.Helper()
		r := jsonRequest(t, "POST", "/v1/responses", marshalJSON(t, input))
		r.Header.Set("Authorization", "Bearer device")
		r.Header.Set("X-Client-Request-Id", "private-trace")
		for name, value := range map[string]string{"session-id": session, "thread-id": thread, "X-Opencode-Session": openCode} {
			if value != "" {
				r.Header.Set(name, value)
			}
		}
		if w := serveRequest(router, r); w.Code != http.StatusOK {
			t.Fatalf("affinity request: HTTP %d", w.Code)
		}
		d := lastSubscriptionLog().PromptTokensDetails.CacheDiagnostic
		if d == nil || d.KeyPresent || d.UpstreamKeyPresent || d.SessionHeaderApplied != wantAffinity {
			t.Fatal("session headers changed cache key presence or diagnostic")
		}
		return sentSession, sentThread
	}
	parent, root := sendSession("", "", "ses_parent")
	if parent != root {
		t.Fatal("OpenCode root session and thread should match")
	}
	if s, child := sendSession("ses_parent", "ses_child", "ses_other"); s != parent || child == root {
		t.Fatal("expected shared session affinity but a distinct child thread")
	}
	if s, thread := sendSession("", "", "ses_parent"); s != parent || thread != root {
		t.Fatal("OpenCode session changed across turns")
	}
	if os.Getenv("LLMIO_TEST_OPENCODE") == "1" {
		failure = openCodeCacheStream
		checkOpenCodeSubscriptionUsage(t, router)
		row := lastSubscriptionLog()
		d := row.PromptTokensDetails
		if row.PromptTokens != 30000 || d.CacheUnreported || d.CachedTokens != 28000 || d.CacheWriteTokens == nil || *d.CacheWriteTokens != 500 {
			t.Fatal("subscription log disagrees with OpenCode cache usage")
		}
		failure = ""
	}
	wantAffinity = false
	sendSession("invalid header", "", "")
	sendSession("", "", strings.Repeat("a", 65))
	for _, usage := range []bool{false, true} {
		payload := gin.H{"model": "personal", "messages": []gin.H{{"role": "user", "content": "hi"}}, "stream": true, "stream_options": gin.H{"include_usage": usage}}
		w := request("POST", "/v1/chat/completions", "device", payload)
		if w.Code != 200 || strings.Contains(w.Body.String(), `"usage":{`) != usage || strings.Contains(w.Body.String(), `"choices":[]`) != usage {
			t.Errorf("unexpected chat usage shape for include_usage=%t", usage)
		}
		if row := lastSubscriptionLog(); row.TotalTokens != 3 || row.PromptTokensDetails.CachedTokens != 1 {
			t.Errorf("lost internal usage for include_usage=%t: %+v", usage, row.Usage)
		}
	}
	for _, key := range []string{"device", "broad"} {
		if w := request("GET", "/v1/models", key, nil); w.Code != 200 || !strings.Contains(w.Body.String(), "personal") {
			t.Errorf("recovered model not advertised to %s", key)
		}
	}
	failure = `data: {"type":"response.incomplete","response":{"status":"incomplete","incomplete_details":{"reason":"not_for_logs"},"output":[],"usage":{"input_tokens":8,"output_tokens":1,"total_tokens":9}}}` + "\n\n"
	if w := request("POST", "/v1/responses", "device", input); w.Code != 200 {
		t.Fatalf("partial output: %d", w.Code)
	}
	if row := lastSubscriptionLog(); row.Status != consts.StatusError || row.Error != "[response_stream] response.incomplete: unknown" || row.TotalTokens != 9 {
		t.Errorf("partial result: %s %q tokens=%d", row.Status, row.Error, row.TotalTokens)
	}
	requireNoError(t, models.DB.Model(&models.ModelWithProvider{}).Where("model_id = 1").Update("fast_fallback", true).Error)
	service.InvalidateModelRouteCache()
	rejectFast = true
	beforeFast := calls
	failure = `data: {"type":"response.completed","response":{"id":"resp_private","status":"completed","service_tier":"default","output":[]}}` + "\n\n"
	fast := gin.H{"model": "personal", "input": "hi", "service_tier": "fast"}
	if w := request("POST", "/v1/responses", "device", fast); w.Code != 200 || calls != beforeFast+2 || strings.Contains(w.Body.String(), "PRIVATE") {
		t.Fatalf("Fast fallback HTTP %d calls=%d", w.Code, calls-beforeFast)
	}
	if row := lastSubscriptionLog(); row.BridgeNotes != "tier_request_fast,tier_actual_default,tier_fallback" {
		t.Errorf("fallback log notes=%q", row.BridgeNotes)
	}
	rejectFast = false
	failure = `data: {"type":"response.failed","response":{"status":"failed","error":{"code":"subscription_sharing_usage_limit_exceeded","message":"private","param":"not_for_logs"},"usage":{"input_tokens":8,"output_tokens":2}}}` + "\n\n"
	beforeQuota := calls
	for range 2 {
		w := request("POST", "/v1/responses", "device", fast)
		if w.Code != 429 || w.Header().Get("Retry-After") != "" || strings.Contains(w.Body.String(), "private") || strings.Contains(w.Body.String(), "not_for_logs") {
			t.Fatalf("unexpected quota response: HTTP %d", w.Code)
		}
	}
	if calls != beforeQuota+1 {
		t.Fatal("streamed quota failure did not pause dispatch")
	}
	if w := request("GET", "/v1/models", "device", nil); strings.Contains(w.Body.String(), "personal") {
		t.Error("paused subscription still advertised")
	}
	failure = ""
	if err := m.Sync(t.Context()); err != nil || m.Status().Status != "connected" {
		t.Fatal("explicit quota recheck failed", err)
	}
	beforeMixed := calls
	testMixedFallback(t, request, "hi", &failure)
	if calls != beforeMixed+2 {
		t.Fatal("expected two subscription POSTs before local Fast suspension")
	}
	checkChatGPTConcurrency(t, request, s.AuthorizedAt)
	beforeLimit := calls
	rateLimited = true
	for _, tc := range []struct {
		key    string
		status int
	}{{"broad", 429}, {"device", 429}, {"second", 429}} {
		if w := request("POST", "/v1/responses", tc.key, input); w.Code != tc.status || w.Header().Get("Retry-After") == "" {
			t.Fatalf("rate limit %s: %d %.160s", tc.key, w.Code, w.Body.String())
		}
	}
	if w := request("DELETE", "/api/chatgpt", "administrator", nil); w.Code != 200 {
		t.Fatal("logout failed")
	}
	readUsage(400, nil)
	if w := request("POST", "/v1/responses", "device", input); w.Code == 200 || calls != beforeLimit+1 {
		t.Fatal("request after disconnect")
	}
}

func checkChatGPTSessionAffinity(t *testing.T, request func(string, string, string, any) *httptest.ResponseRecorder, authorizedAt time.Time) {
	t.Helper()
	const path = "/api/chatgpt/session-affinity"
	query := path + "?authorized_at=" + url.QueryEscape(authorizedAt.Format(time.RFC3339Nano))
	for _, method := range []string{"GET", "POST"} {
		if w := request(method, query, "device", nil); w.Code != http.StatusUnauthorized {
			t.Fatalf("device access to %s affinity: %d", method, w.Code)
		}
	}
	var preview struct {
		Count    int
		Revision string
	}
	w := request("GET", query, "administrator", nil)
	checkEnvelope(t, "preview affinity", w, 200, 200, &preview)
	if preview.Count != 1 || preview.Revision == "" || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("invalid session affinity preview")
	}
	apply := func(stamp time.Time, revision string, confirm bool, code int) {
		t.Helper()
		w := request("POST", path, "administrator", gin.H{"authorized_at": stamp, "revision": revision, "confirm": confirm})
		var result struct{ Updated int }
		checkEnvelope(t, "enable affinity", w, 200, code, &result)
		if code == 200 && result.Updated != 1 {
			t.Fatal("expected exactly one changed subscription route")
		}
	}
	apply(authorizedAt, preview.Revision, false, 400)
	apply(authorizedAt.Add(-time.Second), preview.Revision, true, 400)
	apply(authorizedAt, "stale", true, 400)
	apply(authorizedAt, preview.Revision, true, 200)
	apply(authorizedAt, preview.Revision, true, 400)
	checkEnvelope(t, "updated affinity", request("GET", query, "administrator", nil), 200, 200, &preview)
	if preview.Count != 0 {
		t.Fatal("enabled route still in preview")
	}
}

func TestDisabledSubscriptionRemoval(t *testing.T) {
	setupModelDB(t, "https://example.invalid", 30, 1, "ordinary", defaultSQLite)
	old := chatgpt.Default
	chatgpt.Default = nil
	defer func() { chatgpt.Default = old }()
	p := models.Provider{Name: "plan", Type: consts.StyleChatGPT, Config: `{}`}
	requireNoError(t, models.DB.Create(&p).Error)
	for _, tc := range []struct {
		id   uint
		code int
	}{{p.ID, 400}, {1, 200}} {
		id := uintString(tc.id)
		req := jsonRequest(t, http.MethodDelete, "/api/providers", nil)
		w := callHandler(DeleteProvider, req, idParam(id))
		checkEnvelope(t, "delete provider "+id, w, 200, tc.code, nil)
	}
	var n int64
	if err := models.DB.Model(&models.Provider{}).Where("id=?", p.ID).Count(&n).Error; err != nil || n != 1 {
		t.Error("disabled subscription was deleted")
	}
}

func TestMixedRouteWrites(t *testing.T) {
	setupModelDB(t, "https://example.invalid", 30, 1, "ordinary", defaultSQLite)
	p := models.Provider{Name: "plan", Type: consts.StyleChatGPT, Config: `{}`}
	requireNoError(t, models.DB.Create(&p).Error)
	body := map[string]any{"model_id": 1, "provider_id": p.ID, "provider_name": "plan-model", "weight": 1}
	createAssociation(t, body)
	plan := models.Model{Name: "plan-only"}
	requireNoError(t, models.DB.Create(&plan).Error)
	route := models.ModelWithProvider{ModelID: plan.ID, ProviderID: p.ID, ProviderModel: "plan-model", Status: new(true)}
	requireNoError(t, service.CreateRoute(t.Context(), &route))
	backup := models.ModelWithProvider{ModelID: plan.ID, ProviderID: 1, ProviderModel: "paid", Backup: new(true), Status: new(true), Weight: 1}
	if err := service.CreateRoute(t.Context(), &backup); err != nil {
		t.Fatalf("paid backup on subscription: %v", err)
	}
	var saved models.ModelWithProvider
	if err := models.DB.First(&saved, backup.ID).Error; err != nil || saved.ModelID != plan.ID || saved.ProviderID != 1 || saved.Backup == nil || !*saved.Backup {
		t.Fatalf("paid backup not persisted: %v", err)
	}
	body["provider_name"] = "moved"
	req := jsonRequest(t, http.MethodPut, associationsPath, body)
	w := callHandler(UpdateModelProvider, req, idParam(uintString(route.ID)))
	checkEnvelope(t, "mixed move", w, 200, 200, nil)
	var rows []models.ModelWithProvider
	if err := models.DB.Where("model_id=1 AND provider_id=?", p.ID).Order("id").Find(&rows).Error; err != nil || len(rows) != 2 ||
		rows[0].ProviderModel != "plan-model" || rows[1].ID != route.ID || rows[1].ProviderModel != "moved" {
		t.Fatalf("mixed create/move not persisted: count=%d err=%v", len(rows), err)
	}
	if err := service.UpdateRoute(t.Context(), route.ID, models.ModelWithProvider{ModelID: 1, ProviderID: 1}); err != nil {
		t.Fatalf("ordinary provider move failed: %v", err)
	}
}

package handler

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/atopos31/llmio/consts"
	"github.com/atopos31/llmio/internal/chatgpt"
	"github.com/atopos31/llmio/models"
	"github.com/atopos31/llmio/privacy"
	"github.com/atopos31/llmio/service"
	"github.com/gin-gonic/gin"
)

const mixedUnavailable = `{"error":{"code":"server_error"}}`
const mixedFastLimit = `{"error":{"code":"fast_usage_limit_exceeded"}}`
const mixedTierRejected = `{"error":{"code":"unsupported_parameter","param":"service_tier"}}`
const mixedPartial = `data: {"type":"response.output_text.delta","delta":"already sent"}` + "\n\n"

func TestPrivacyMixedRoutesRetainReplayGuard(t *testing.T) {
	var primary, backup atomic.Int32
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/backup/") {
			backup.Add(1)
		} else {
			primary.Add(1)
		}
		w.WriteHeader(502)
		io.WriteString(w, `{"error":{"type":"upstream_error","message":"ChatGPT upstream response failed"}}`)
	}))
	defer up.Close()
	cfg := setupPrivacy(t, up.URL)
	var model models.Model
	var api models.Provider
	for _, row := range []any{&model, &api} {
		if err := models.DB.First(row).Error; err != nil {
			t.Fatal(err)
		}
	}
	if err := models.DB.Model(&model).Update("max_retry", 2).Error; err != nil {
		t.Fatal(err)
	}
	cfg.Destinations = []privacy.Destination{{Provider: api.ID, Protocol: api.Type, Domain: "internal", BaseURL: up.URL}}
	for _, typ := range []string{consts.StyleOpenAI, consts.StyleChatGPT} {
		p := models.Provider{Name: "extra-" + typ, Type: typ, Config: `{"base_url":"` + up.URL + `/backup","api_key":"test"}`}
		if err := models.DB.Create(&p).Error; err != nil {
			t.Fatal(err)
		}
		route := models.ModelWithProvider{ModelID: model.ID, ProviderID: p.ID, ProviderModel: "other", Weight: 1, Status: new(true), Backup: new(true)}
		if err := models.DB.Create(&route).Error; err != nil {
			t.Fatal(err)
		}
		if typ == consts.StyleOpenAI {
			cfg.Destinations = append(cfg.Destinations, privacy.Destination{Provider: p.ID, Protocol: typ, Domain: "internal", BaseURL: up.URL + "/backup"})
		}
	}
	cfg.Policies[0].Actions = map[string]privacy.Action{"EMAIL": {Action: "trusted_only", Domains: []string{"internal"}}}
	publish(t, cfg)
	w := gatewayRequest(ChatCompletionsHandler, fmt.Sprintf(exitMessages, sampleAddress))
	if w.Code < 400 || primary.Load() != 1 || backup.Load() != 0 {
		t.Fatalf("filtered mixed model: HTTP %d POSTs primary=%d backup=%d", w.Code, primary.Load(), backup.Load())
	}
}

type cancelAfterDelta struct {
	*httptest.ResponseRecorder
	cancel context.CancelFunc
}

func (w cancelAfterDelta) Flush() {
	w.ResponseRecorder.Flush()
	if strings.Contains(w.Body.String(), "already sent") {
		w.cancel()
	}
}

func testMixedGateway(t *testing.T, router http.Handler, request func(string, string, string, any) *httptest.ResponseRecorder, planID uint, restricted string, tiers *[]string, event *string) {
	var paidCalls atomic.Int32
	var failure atomic.Int32
	var expectStandard, expectStream atomic.Bool
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paidCalls.Add(1)
		var body gin.H
		wantTier := "priority"
		if expectStandard.Load() {
			wantTier = "default"
		}
		if json.NewDecoder(r.Body).Decode(&body) != nil || body["model"] != "paid-model" || body["service_tier"] != wantTier ||
			body["stream"] != expectStream.Load() || r.Header.Get("Authorization") != "Bearer paid-key" || r.Header.Get("ChatGPT-Account-ID") != "" {
			t.Error("ordinary API received incorrect credentials, model, stream or tier")
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/chat/completions":
			if r.Header.Get("Idempotency-Key") != "mixed-test" {
				t.Error("missing configured idempotency header")
			}
			if body["max_tokens"] != float64(17) || body["messages"] == nil {
				t.Error("missing original Chat parameters")
			}
			if body["top_k"] != nil {
				w.WriteHeader(400)
				if body["top_k"] == float64(8) {
					io.WriteString(w, "plain text: Unrecognized request argument supplied: top_k")
					return
				}
				io.WriteString(w, `{"error":{"message":["Unrecognized request argument supplied: top_k","fix it"]}}`)
				return
			}
			switch failure.Load() {
			case 1:
				w.WriteHeader(503)
				io.WriteString(w, `{"error":{"code":"server_error"},"choices":[{"message":{"content":"partial"}}],"usage":{"total_tokens":5}}`)
				return
			case 2:
				io.WriteString(w, `{"choices":[{"message":{"content":"matched text"}}],"usage":{"total_tokens":5}}`)
				return
			case 3:
				conn, _, err := w.(http.Hijacker).Hijack()
				if err != nil {
					t.Error(err)
					return
				}
				conn.Close() // accepted the POST but lost the response
				return
			case 4:
				http.Redirect(w, r, "/already-processed", http.StatusTemporaryRedirect)
				return
			case 5:
				w.WriteHeader(504)
				return
			case 6:
				w.WriteHeader(429)
				io.WriteString(w, `{"error":{"code":"rate_limit_exceeded"}}`)
				return
			case 7:
				http.Error(w, "Too Many Requests", http.StatusTooManyRequests)
				return
			case 8:
				w.WriteHeader(502)
				io.WriteString(w, `{"error":{"type":"upstream_error","message":"ChatGPT upstream response failed"}}`)
				return
			case 9:
				w.WriteHeader(http.StatusNotFound)
				io.WriteString(w, `{"error":{"code":"model_not_found","message":"paid model missing"}}`)
				return
			}
			w.WriteHeader(503)
			io.WriteString(w, mixedUnavailable)
		case "/responses":
			if body["max_output_tokens"] != float64(23) || body["input"] != "hello" || body["store"] != true {
				t.Error("subscription rewrites leaked into ordinary Responses request")
			}
			const completed = `{"id":"resp_paid","object":"response","status":"completed","output":[],"usage":{"input_tokens":7,"output_tokens":4,"total_tokens":11}}`
			if body["stream"] == true {
				w.Header().Set("Content-Type", "text/event-stream")
				io.WriteString(w, `data: {"type":"response.completed","response":`+completed+"}\n\n")
			} else {
				io.WriteString(w, completed)
			}
		default:
			t.Errorf("unexpected ordinary API path %s", r.URL.Path)
			w.WriteHeader(404)
		}
	}))
	defer api.Close()

	key := models.AuthKey{Name: "mixed", Key: "mixed-key", Status: new(true), AllowAll: new(true)}
	model := models.Model{Name: "mixed", MaxRetry: 2, TimeOut: 10, Strategy: consts.BalancerDefault}
	provider := models.Provider{Name: "ordinary", Type: consts.StyleOpenAI, ErrorMatcher: "matched text", Config: `{"base_url":"` + api.URL + `","api_key":"paid-key"}`}
	for _, row := range []any{&key, &model, &provider} {
		if err := models.DB.Create(row).Error; err != nil {
			t.Fatal(err)
		}
	}
	service.InvalidateAuthKeyCache()
	usage := func() service.ChatGPTPeriod {
		t.Helper()
		waitFor(t, "terminal gateway logs", func() bool { return len(service.RunningLogs()) == 0 })
		flushAsyncLogs(t)
		var result struct {
			Data struct {
				Periods []service.ChatGPTPeriod `json:"periods"`
			} `json:"data"`
		}
		w := request("GET", "/api/chatgpt/usage", "administrator", nil)
		if json.Unmarshal(w.Body.Bytes(), &result) != nil || len(result.Data.Periods) != 2 {
			t.Fatal("missing mixed gateway usage")
		}
		return result.Data.Periods[0]
	}
	prior := usage()
	paid := models.ModelWithProvider{ModelID: model.ID, ProviderID: provider.ID, ProviderModel: "paid-model", Status: new(true), Weight: 3,
		CustomerHeaders: map[string]string{"Idempotency-Key": "mixed-test"},
		InputPrice:      new(5.0), OutputPrice: new(9.0), Currency: "USD"}
	plan := models.ModelWithProvider{ModelID: model.ID, ProviderID: planID, ProviderModel: "upstream", Status: new(true), Weight: 7,
		InputPrice: new(31.0), OutputPrice: new(37.0)}
	if err := models.DB.Create([]*models.ModelWithProvider{&paid, &plan}).Error; err != nil {
		t.Fatal(err)
	}
	service.InvalidateModelRouteCache()
	menu := request("GET", "/api/models/opencode/"+strconv.Itoa(int(key.ID)), "administrator", nil)
	if menu.Code != 200 || strings.Count(menu.Body.String(), `"mixed"`) != 2 {
		t.Error("expected one mixed model entry in each OpenCode protocol menu")
	}
	// Alternate caller scopes against the exact same cache entry. Check weights
	// directly rather than making a probabilistic assertion about the lottery.
	all := context.WithValue(t.Context(), consts.ContextKeyAllowAllModel, true)
	device := context.WithValue(all, consts.ContextKeyAuthKeyID, key.ID)
	for _, ctx := range []context.Context{device, all, device} {
		pool, err := service.ProvidersWithMetaBymodelsName(ctx, consts.StyleOpenAI, service.Before{Model: model.Name})
		if err != nil || pool.WeightItems[paid.ID] != 3 || len(pool.BackupWeightItems) != 0 {
			t.Fatalf("ordinary primary weight: %v", err)
		}
		_, hasPlan := pool.WeightItems[plan.ID]
		if hasPlan != (ctx == device) || hasPlan && pool.WeightItems[plan.ID] != 7 {
			t.Fatalf("unexpected subscription weight for caller: %v", pool.WeightItems)
		}
	}
	if err := models.DB.Model(&plan).Update("backup", true).Error; err != nil {
		t.Fatal(err)
	}
	service.InvalidateModelRouteCache()
	check := func(path, token string, payload gin.H, status int, marker string, wantPaid int32, wantPlan int) {
		t.Helper()
		start, before := len(*tiers), paidCalls.Load()
		w := request("POST", path, token, payload)
		got := (*tiers)[start:]
		wantTier := "fast"
		if payload["service_tier"] == "default" {
			wantTier = "default"
		}
		if w.Code != status || !strings.Contains(w.Body.String(), marker) || paidCalls.Load()-before != wantPaid || len(got) != wantPlan ||
			(len(got) > 0 && got[0] != wantTier) {
			t.Errorf("%s want HTTP %d %q api=%d plan=%d; got HTTP %d api=%d plan tiers=%q", path, status, marker, wantPaid, wantPlan, w.Code, paidCalls.Load()-before, got)
		}
	}

	// Keep PreferDirect at its default with a native ordinary API in each direction.
	*event = ""
	chat := gin.H{"model": model.Name, "messages": []gin.H{{"role": "user", "content": "hello"}}, "max_tokens": 17, "stream": false, "service_tier": "priority"}
	check("/v1/chat/completions", key.Key, chat, 200, `"choices"`, 1, 1)
	for _, mode := range []int32{1, 2, 3, 4, 5, 8} {
		failure.Store(mode)
		check("/v1/chat/completions", key.Key, chat, 502, "", 1, 0)
	}
	failure.Store(4)
	check("/v1/chat/completions", "administrator", chat, 502, "", 1, 0)
	// A definite 400 supports same-route parameter healing. The second
	// response contains output and must still stop before switching channels.
	failure.Store(1)
	for _, k := range []int{7, 8} {
		chat["top_k"] = k
		check("/v1/chat/completions", key.Key, chat, 502, "", 2, 0)
	}
	delete(chat, "top_k")
	// The existing ordinary API policy reduces weight on 429; the primary
	// is still in the pool and must not be replaced by a backup.
	for _, mode := range []int32{6, 7} {
		failure.Store(mode)
		check("/v1/chat/completions", key.Key, chat, 429, "", 2, 0)
	}

	failure.Store(9)
	if err := models.DB.Model(&plan).Update("tier_policy", "standard").Error; err != nil {
		t.Fatal(err)
	}
	service.InvalidateModelRouteCache()
	check("/v1/chat/completions", key.Key, chat, 404, "paid model missing", 1, 0)
	if err := models.DB.Model(&plan).Update("tier_policy", "client").Error; err != nil {
		t.Fatal(err)
	}
	setRoutes := func(apiStyle string, planBackup bool) {
		t.Helper()
		if err := models.DB.Model(&provider).Update("type", apiStyle).Error; err != nil {
			t.Fatal(err)
		}
		if err := models.DB.Model(&paid).Update("backup", !planBackup).Error; err != nil {
			t.Fatal(err)
		}
		if err := models.DB.Model(&plan).Update("backup", planBackup).Error; err != nil {
			t.Fatal(err)
		}
		service.InvalidateModelRouteCache()
	}
	setRoutes(consts.StyleOpenAIRes, false)
	const responses = "/v1/responses"
	input := gin.H{"model": model.Name, "input": "hello", "max_output_tokens": 23, "stream": false, "store": true, "service_tier": "priority"}
	*event = mixedUnavailable
	check(responses, key.Key, input, 200, "resp_paid", 1, 1)

	if current := usage(); current.Input-prior.Input != 1 || current.Output-prior.Output != 2 {
		t.Errorf("subscription usage delta: got %d/%d, want 1/2", current.Input-prior.Input, current.Output-prior.Output)
	}
	var logs []models.ChatLog
	if err := models.DB.Where("name = ? AND status = ?", model.Name, consts.StatusSuccess).Order("id").Find(&logs).Error; err != nil || len(logs) != 2 {
		t.Errorf("mixed successes: %d err=%v", len(logs), err)
	}
	for _, row := range logs {
		if !row.Backup || row.AuthKeyID != key.ID {
			t.Errorf("wrong mixed backup or key attribution for %s", row.UpstreamStyle)
		}
		t.Logf("mixed %s -> %s: tokens=%d prices=%g/%g notes=%q", row.Style, row.UpstreamStyle, row.TotalTokens, row.InputPrice, row.OutputPrice, row.BridgeNotes)
	}
	if len(logs) == 2 {
		if row := logs[0]; row.Style != consts.StyleOpenAI || row.UpstreamStyle != consts.StyleChatGPT || row.ProviderModel != "upstream" ||
			row.InputPrice != 0 || row.OutputPrice != 0 || row.TotalTokens != 3 || !strings.Contains(row.BridgeNotes, "tier_request_fast") {
			t.Error("wrong Chat subscription attribution, tier, usage or price")
		}
		if row := logs[1]; row.Style != consts.StyleOpenAIRes || row.UpstreamStyle != row.Style || row.ProviderModel != paid.ProviderModel || row.ProviderName != provider.Name ||
			row.InputPrice != 5 || row.OutputPrice != 9 || row.Currency != "USD" || row.TotalTokens != 11 || row.BridgeNotes != "" {
			t.Error("wrong ordinary Responses attribution, tier, usage or price")
		}
	}

	*event = ""
	check(responses, "administrator", input, 200, "resp_paid", 1, 0)
	check(responses, restricted, input, 403, "", 0, 0)
	if err := models.DB.Model(&plan).Update("status", false).Error; err != nil {
		t.Fatal(err)
	}
	service.InvalidateModelRouteCache()
	check(responses, key.Key, input, 200, "resp_paid", 1, 0)
	if err := models.DB.Model(&plan).Update("status", true).Error; err != nil {
		t.Fatal(err)
	}
	service.InvalidateModelRouteCache()
	*event = mixedTierRejected
	check(responses, key.Key, input, 200, "resp_paid", 1, 1)

	const failed = `data: {"type":"response.failed","response":{"status":"failed","error":{"code":"server_error"},"usage":{"input_tokens":13,"output_tokens":2}}}` + "\n\n"
	*event = failed
	check(responses, key.Key, input, 502, "", 0, 1)
	input["stream"] = true
	*event = mixedPartial +
		`data: {"type":"response.failed","response":{"status":"failed","error":{"code":"server_error"}}}` + "\n\n"
	check(responses, key.Key, input, 200, "already sent", 0, 1)
	input["stream"] = false
	if err := models.DB.Model(&model).Update("max_retry", 1).Error; err != nil {
		t.Fatal(err)
	}
	service.InvalidateModelRouteCache()
	*event = mixedUnavailable
	check(responses, key.Key, input, 502, "", 0, 1)
	if err := models.DB.Model(&plan).Update("tier_policy", "standard").Error; err != nil {
		t.Fatal(err)
	}
	service.InvalidateModelRouteCache()
	check(responses, key.Key, input, 200, "resp_paid", 1, 0)
	if err := models.DB.Model(&plan).Update("tier_policy", "client").Error; err != nil {
		t.Fatal(err)
	}
	if err := models.DB.Model(&model).Updates(map[string]any{"max_retry": 2, "breaker": true}).Error; err != nil {
		t.Fatal(err)
	}
	service.InvalidateModelRouteCache()
	*event = mixedFastLimit
	check(responses, key.Key, input, 200, "resp_paid", 1, 1)
	// Local Fast admission failures must not open the standard route breaker.
	for range 6 {
		check(responses, key.Key, input, 200, "resp_paid", 1, 0)
	}
	setRoutes(consts.StyleOpenAI, true)
	check("/v1/chat/completions", key.Key, chat, 404, "paid model missing", 1, 0)
	setRoutes(consts.StyleOpenAIRes, false)
	if err := models.DB.Model(&model).Update("max_retry", 1).Error; err != nil {
		t.Fatal(err)
	}
	service.InvalidateModelRouteCache()
	check(responses, key.Key, input, 200, "resp_paid", 1, 0)
	input["service_tier"] = "default"
	*event = ""
	check(responses, key.Key, input, 200, "resp_1", 0, 1)
	// A real server failure counts towards the breaker even on the last try.
	*event = mixedUnavailable
	for range 5 {
		check(responses, key.Key, input, 502, "", 0, 1)
	}
	expectStandard.Store(true)
	check(responses, key.Key, input, 200, "resp_paid", 1, 0)
	// Use a fresh association for each breaker. The subscription always
	// streams upstream, even when the gateway aggregates for its caller.
	for _, stream := range []bool{false, true} {
		name := "mixed-terminal-" + strconv.FormatBool(stream)
		m := models.Model{Name: name, MaxRetry: 2, TimeOut: 10, Breaker: new(true)}
		if err := models.DB.Create(&m).Error; err != nil {
			t.Fatal(err)
		}
		links := []models.ModelWithProvider{
			{ModelID: m.ID, ProviderID: planID, ProviderModel: "upstream", Status: new(true), Weight: 1},
			{ModelID: m.ID, ProviderID: provider.ID, ProviderModel: "paid-model", Status: new(true), Weight: 1, Backup: new(true)},
		}
		if err := models.DB.Create(&links).Error; err != nil {
			t.Fatal(err)
		}
		service.InvalidateModelRouteCache()
		body := gin.H{"model": name, "input": "hello", "max_output_tokens": 23, "stream": stream, "store": true, "service_tier": "default"}
		status, marker := 502, ""
		serverFailure := failed
		if stream {
			status, marker = 200, "already sent"
			serverFailure = mixedPartial + failed
		}
		// A real completion without a tier must reset earlier failures.
		*event = serverFailure
		for range 4 {
			check(responses, key.Key, body, status, marker, 0, 1)
		}
		*event = ""
		check(responses, key.Key, body, 200, "resp_1", 0, 1)
		beforeFailures := usage()
		*event = serverFailure
		for range 4 {
			check(responses, key.Key, body, status, marker, 0, 1)
		}
		// A client error must neither trip the breaker nor erase failures.
		*event = `data: {"type":"response.failed","response":{"status":"failed","error":{"code":"invalid_request_error"}}}` + "\n\n"
		if stream {
			check(responses, key.Key, body, 200, "response.failed", 0, 1)
			// Interrupt an open stream after the client has received a delta.
			*event = mixedPartial
			start, hits := len(*tiers), paidCalls.Load()
			raw, _ := json.Marshal(body)
			ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
			req := httptest.NewRequestWithContext(ctx, "POST", responses, strings.NewReader(string(raw)))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Authorization", "Bearer "+key.Key)
			w := cancelAfterDelta{httptest.NewRecorder(), cancel}
			router.ServeHTTP(w, req)
			cause := ctx.Err()
			cancel()
			if cause != context.Canceled || len(*tiers) != start+1 || paidCalls.Load() != hits {
				t.Errorf("stream cancellation: cause=%v plan=%d api=%d", cause, len(*tiers)-start, paidCalls.Load()-hits)
			}
			*event = `data: {"type":"response.completed","response":{"status":"completed","output":42}}` + "\n\n"
			check(responses, key.Key, body, 200, "", 0, 1)
		} else {
			check(responses, key.Key, body, 400, "", 0, 1)
		}
		*event = serverFailure
		check(responses, key.Key, body, status, marker, 0, 1)
		// Only a new request can use the backup, even with retry budget left.
		expectStream.Store(stream)
		*event = ""
		backupMarker := "resp_paid"
		if stream {
			backupMarker = `data: {"type":"response.completed","response":{"id":"resp_paid"`
		}
		check(responses, key.Key, body, 200, backupMarker, 1, 0)
		expectStream.Store(false)
		if after := usage(); after.Input-beforeFailures.Input != 65 || after.Output-beforeFailures.Output != 10 {
			t.Errorf("%s: wrong failed response usage: %d/%d", name, after.Input-beforeFailures.Input, after.Output-beforeFailures.Output)
		}
	}
	expectStandard.Store(false)
	if err := models.DB.Model(&model).Update("breaker", false).Error; err != nil {
		t.Fatal(err)
	}
	service.InvalidateModelRouteCache()
	input["service_tier"] = "default"
	*event = strings.Replace(failed, "server_error", "subscription_sharing_usage_limit_exceeded", 1)
	check(responses, key.Key, input, 429, "", 0, 1)
	// A paused subscription must not consume the next request's only attempt.
	input["service_tier"] = "priority"
	check(responses, key.Key, input, 200, "resp_paid", 1, 0)

	// Responses-only routes remain discoverable, but must never receive a
	// Chat body, even when the subscription is filtered out before dispatch.
	if err := models.DB.Model(&paid).Update("tool_call", true).Error; err != nil {
		t.Fatal(err)
	}
	chat["tools"] = []gin.H{{"type": "function", "function": gin.H{"name": "sample"}}}
	for _, enabled := range []bool{true, false} {
		if err := models.DB.Model(&plan).Updates(map[string]any{"status": enabled, "tool_call": false}).Error; err != nil {
			t.Fatal(err)
		}
		service.InvalidateModelRouteCache()
		check("/v1/chat/completions", key.Key, chat, 503, "", 0, 0)
		delete(chat, "tools")
	}
}

func testProtectedMixedGateway(t *testing.T, request func(string, string, string, any) *httptest.ResponseRecorder, address string, event *string) {
	t.Helper()
	var hits atomic.Int32
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		var body gin.H
		err := json.NewDecoder(r.Body).Decode(&body)
		input, _ := body["input"].(string)
		if err != nil || input == "" || strings.Contains(input, address) || body["max_output_tokens"] != float64(23) {
			t.Error("ordinary backup did not receive the redacted original request")
		}
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"id":"resp_private","object":"response","status":"completed","output":[]}`)
	}))
	defer api.Close()
	p := models.Provider{Name: "protected backup", Type: consts.StyleOpenAIRes, Config: `{"base_url":"` + api.URL + `","api_key":"test"}`}
	if err := models.DB.Create(&p).Error; err != nil {
		t.Fatal(err)
	}
	link := models.ModelWithProvider{ModelID: 1, ProviderID: p.ID, ProviderModel: "ordinary", Weight: 1, Status: new(true), Backup: new(true)}
	if err := models.DB.Create(&link).Error; err != nil {
		t.Fatal(err)
	}
	if err := models.DB.Model(&models.Model{}).Where("id = 1").Update("max_retry", 2).Error; err != nil {
		t.Fatal(err)
	}
	service.InvalidateModelRouteCache()
	*event = mixedUnavailable
	w := request("POST", "/v1/responses", "device", gin.H{"model": "personal", "input": address, "max_output_tokens": 23})
	if w.Code != 200 || hits.Load() != 1 || w.Header().Get("Cache-Control") != "no-store" {
		t.Errorf("protected mixed route: HTTP %d API hits=%d", w.Code, hits.Load())
	}
	*event = mixedFastLimit
	for i, attempts := range []int{2, 1} {
		w := request("POST", "/v1/responses", "device", gin.H{"model": "personal", "input": address, "max_output_tokens": 23, "service_tier": "fast"})
		waitFor(t, "protected Fast audit", func() bool { return len(service.RunningLogs()) == 0 })
		flushAsyncLogs(t)
		var audit models.PrivacyEvent
		err := models.DB.Where("trace = ?", w.Header().Get("X-LLMIO-Trace")).First(&audit).Error
		if w.Code != 200 || hits.Load() != int32(i+2) || err != nil || audit.Attempts != attempts {
			t.Errorf("protected Fast %d: HTTP %d audit attempts=%d err=%v", i, w.Code, audit.Attempts, err)
		}
	}
	*event = ""
	// Hold the real credential mutation gate while a protected request waits
	// for its first token. Neither inference endpoint may receive a POST.
	if err := models.DB.Model(&models.Model{}).Where("id = 1").Update("time_out", 1).Error; err != nil {
		t.Fatal(err)
	}
	service.InvalidateModelRouteCache()
	testMixedAdmissionTimeout(t, request, &hits)
	if err := models.DB.Delete(&link).Error; err != nil {
		t.Fatal(err)
	}
	if err := models.DB.Model(&models.Model{}).Where("id = 1").Updates(map[string]any{"time_out": 30, "max_retry": 1}).Error; err != nil {
		t.Fatal(err)
	}
	service.InvalidateModelRouteCache()
}

func testMixedAdmissionTimeout(t *testing.T, request func(string, string, string, any) *httptest.ResponseRecorder, hits *atomic.Int32) {
	t.Helper()
	entered, release := make(chan struct{}), make(chan struct{})
	old := http.DefaultTransport
	http.DefaultTransport = planMock(func(r *http.Request) (*http.Response, error) {
		if r.URL.String() != "https://auth.openai.com/api/accounts/oauth/token" {
			t.Error("unexpected upstream call while waiting for credentials")
			return nil, io.ErrUnexpectedEOF
		}
		close(entered)
		<-release
		const body = `{"access_token":"fake-access","refresh_token":"fake-refresh","expires_in":3600,"token_type":"Bearer"}`
		return &http.Response{Header: make(http.Header), StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
	})
	done := make(chan error, 1)
	go func() { done <- chatgpt.Default.Refresh(t.Context()) }()
	defer func() {
		close(release)
		err := <-done
		http.DefaultTransport = old
		if err != nil {
			t.Errorf("mock refresh: %v", err)
		}
	}()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("refresh did not start")
	}
	before := hits.Load()
	w := request("POST", "/v1/responses", "device", gin.H{"model": "personal", "input": "hello"})
	flushAsyncLogs(t)
	var audit models.PrivacyEvent
	err := models.DB.Where("trace = ?", w.Header().Get("X-LLMIO-Trace")).First(&audit).Error
	if w.Code < 400 || hits.Load() != before || err != nil || audit.Attempts != 0 {
		t.Errorf("token wait: HTTP %d backup=%d attempts=%d err=%v", w.Code, hits.Load()-before, audit.Attempts, err)
	}
}

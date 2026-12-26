package handler

import (
	"encoding/json"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/atopos31/llmio/models"
	"github.com/atopos31/llmio/service"
	"github.com/gin-gonic/gin"
)

func testFastGateway(t *testing.T, request func(string, string, string, any) *httptest.ResponseRecorder, authorized time.Time, key string, tiers *[]string, reject *bool, event *string) {
	t.Helper()
	const completed = `data: {"type":"response.completed","response":{"id":"resp_speed","status":"completed","service_tier":"priority","output":[],"usage":{"input_tokens":2,"output_tokens":3,"total_tokens":5}}}` + "\n\n"
	// Exercise event-level usage in both protocols, including aggregation
	// where the returned response object has no usage field.
	*event = `data: {"type":"response.completed","response":{"id":"resp_speed","status":"completed","service_tier":"priority","output":[]},"usage":{"input_tokens":2,"output_tokens":3,"total_tokens":5}}` + "\n\n"
	assertCalls := func(w *httptest.ResponseRecorder, status int, start int, expected ...string) {
		t.Helper()
		got := (*tiers)[start:]
		if w.Code != status || len(got) != len(expected) || strings.Join(got, ",") != strings.Join(expected, ",") || strings.Contains(w.Body.String(), "PRIVATE") {
			t.Fatalf("HTTP %d tiers=%q, want %d %q", w.Code, got, status, expected)
		}
	}
	for _, path := range []string{"/v1/responses", "/v1/chat/completions"} {
		for _, stream := range []bool{true, false} {
			start := len(*tiers)
			body := gin.H{"model": "personal-code", "stream": stream, "service_tier": "priority"}
			if path == "/v1/responses" {
				body["input"] = "hi"
			} else {
				body["messages"] = []gin.H{{"role": "user", "content": "hi"}}
			}
			w := request("POST", path, key, body)
			assertCalls(w, 200, start, "fast")
			if !strings.Contains(w.Body.String(), `"service_tier"`) {
				t.Fatalf("%s stream=%t missing tier", path, stream)
			}
		}
	}
	check := func(model string, status int, expected ...string) {
		t.Helper()
		start := len(*tiers)
		w := request("POST", "/v1/responses", key, gin.H{"model": model, "input": "hi", "service_tier": "fast"})
		assertCalls(w, status, start, expected...)
	}
	*reject = true
	check("personal-code", 400, "fast")
	if err := models.DB.Model(&models.ModelWithProvider{}).Where("provider_model = ?", "upstream").Update("fast_fallback", true).Error; err != nil {
		t.Fatal(err)
	}
	service.InvalidateModelRouteCache()
	*event = strings.Replace(completed, `"priority"`, `"default"`, 1)
	check("personal-code", 200, "fast", "default")
	*reject = false
	check("personal-code", 200, "fast")
	*event = `data: {"type":"response.failed","response":{"error":{"code":"unsupported_parameter","param":"service_tier","message":"PRIVATE"}}}` + "\n\n"
	check("personal-code", 400, "fast")
	*reject = true
	*event = `data: {"type":"response.failed","response":{"error":{"code":"server_error"}}}` + "\n\n"
	check("personal-code", 502, "fast", "default")
	*reject = false
	*event = `data: {"type":"response.failed","response":{"service_tier":"fast","error":{"code":"server_error"},"usage":{"input_tokens":2,"output_tokens":3,"total_tokens":5}}}` + "\n\n"
	check("personal-code", 502, "fast")
	start := len(*tiers)
	assertCalls(request("POST", "/v1/chat/completions", key, gin.H{
		"model": "personal-code", "messages": []gin.H{{"role": "user", "content": "hi"}}, "service_tier": "fast", "stream": true,
	}), 200, start, "fast")
	*event = `data: {"type":"response.failed","response":{"service_tier":"default","error":{"code":"server_error"}}}` + "\n\n"
	check("personal-code", 502, "fast")
	*event = strings.Replace(completed, `"usage":`, "\"usage\":\ndata: ", 1)
	start = len(*tiers)
	assertCalls(request("POST", "/v1/responses", key, gin.H{
		"model": "personal-code", "input": "hi", "service_tier": "fast", "stream": true,
	}), 200, start, "fast")
	*reject = true
	*event = `{"error":{"code":"fast_usage_limit_exceeded"},"error":{"code":"unsupported_parameter","param":"service_tier"}}`
	check("personal-code", 400, "fast")
	*reject = false
	*event = completed
	waitFor(t, "Fast logs", func() bool { return len(service.RunningLogs()) == 0 })
	flushAsyncLogs(t)
	var stats struct {
		Data struct {
			Requests   int `json:"fast_requests"`
			Verified   int `json:"verified"`
			Downgraded int `json:"downgraded"`
			Tokens     int `json:"fast_tokens"`
		}
	}
	const admin = "administrator"
	const report = "/api/chatgpt/fast/stats"
	const probe = "/api/chatgpt/fast/test"
	if w := request("GET", report+"?authorized_at="+url.QueryEscape(authorized.Add(-time.Second).Format(time.RFC3339Nano)), admin, nil); !strings.Contains(w.Body.String(), `"code":400`) {
		t.Fatal("statistics visible to stale panel")
	}
	w := request("GET", report+"?authorized_at="+url.QueryEscape(authorized.Format(time.RFC3339Nano)), admin, nil)
	if json.Unmarshal(w.Body.Bytes(), &stats) != nil || stats.Data.Requests != 14 || stats.Data.Verified != 5 || stats.Data.Downgraded != 3 || stats.Data.Tokens != 35 {
		t.Fatalf("Fast stats: %+v", stats.Data)
	}
	start = len(*tiers)
	payload := gin.H{"upstream": "upstream", "authorized_at": authorized.Add(-time.Second), "confirm": true}
	if request("GET", report, key, nil).Code != 401 || request("POST", probe, key, payload).Code != 401 {
		t.Fatal("device accessed admin probe")
	}
	request("POST", probe, admin, payload)
	payload["authorized_at"], payload["confirm"] = authorized, false
	request("POST", probe, admin, payload)
	if len(*tiers) != start {
		t.Fatal("stale/unconfirmed probe dispatched")
	}
	payload["confirm"] = true
	w = request("POST", probe, admin, payload)
	assertCalls(w, 200, start, "fast")
	if !strings.Contains(w.Body.String(), `"fast_status":"verified"`) {
		t.Fatal("missing confirmed Fast status")
	}
	setup := gin.H{"upstream": "upstream", "authorized_at": authorized, "model": "standard", "fast_model": "explicit-alias", "device": "speed"}
	w = request("POST", "/api/chatgpt/setup", admin, setup)
	var device struct{ Data struct{ Key string } }
	if json.Unmarshal(w.Body.Bytes(), &device) != nil || device.Data.Key == "" {
		t.Fatal("failed to create dual model key")
	}
	key = device.Data.Key
	for _, mode := range []string{"chat", "responses"} {
		list := request("GET", "/v1/discovery/"+mode+"/model/info", key, nil).Body.String()
		if !strings.Contains(list, `"explicit-alias"`) || !strings.Contains(list, `"standard"`) || strings.Contains(list, "personal-code") {
			t.Fatal("wrong Fast discovery scope")
		}
	}
	check("standard", 400)
	start = len(*tiers)
	w = request("POST", "/v1/responses", key, gin.H{"model": "explicit-alias", "input": "hi"})
	assertCalls(w, 200, start, "fast")
	// Legacy extra_body may set a tier directly or via a JSON path. Neither
	// may mask an explicit conflict, or opt an unsuspecting client into Fast.
	for _, extra := range []string{`{"service_tier":"default"}`, `{"service_tier":"fast"}`, `{"service_tier.nested":true}`} {
		if err := models.DB.Model(&models.ModelWithProvider{}).Where("provider_model = ?", "upstream").Update("extra_body", extra).Error; err != nil {
			t.Fatal(err)
		}
		service.InvalidateModelRouteCache()
		check("standard", 400)
		start = len(*tiers)
		w = request("POST", "/v1/responses", key, gin.H{"model": "standard", "input": "hi"})
		assertCalls(w, 200, start, "default")
		start = len(*tiers)
		w = request("POST", "/v1/responses", key, gin.H{"model": "explicit-alias", "input": "hi", "service_tier": "default"})
		assertCalls(w, 400, start)
	}
}

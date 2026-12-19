package handler

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/atopos31/llmio/models"
	"github.com/atopos31/llmio/privacy"
	"github.com/atopos31/llmio/service"
	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
)

func TestPrivacyGuidancePublish(t *testing.T) {
	cfg := setupPrivacy(t, "http://localhost:1234")
	r := gin.New()
	RegisterPrivacy(r.Group("/api"), true)
	put := func(version string, body gin.H, want int) {
		t.Helper()
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest("PUT", "/api/privacy/policies/current", strings.NewReader(string(raw)))
		req.Header.Set("If-Match", `"`+version+`"`)
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		if w.Code != want || want == 428 && !strings.Contains(w.Body.String(), "supports_unchecked_domains") {
			t.Fatalf("want %d, got %d: %s", want, w.Code, w.Body.String())
		}
	}
	put("0", gin.H{"config": cfg}, 200)
	dest, err := service.PrivacyDestinations(models.DB)
	if err != nil || len(dest) == 0 {
		t.Fatal("missing test destination", err)
	}
	dest[0].Domain = "internal"
	cfg.Destinations = dest[:1]
	cfg.Policies = append(cfg.Policies, privacy.Policy{Name: "scoped", Mode: "enforce", AllowUnchecked: []string{"image"}, UncheckedDomains: []string{"internal"}})
	publish(t, cfg)
	cfg.Policies[1].UncheckedDomains = nil
	put("1", gin.H{"config": cfg}, 409)
	put("2", gin.H{"config": cfg}, 428)
	put("2", gin.H{"config": cfg, "supports_unchecked_domains": false}, 428)
	put("2", gin.H{"rollback": 1}, 428)
	put("2", gin.H{"config": cfg, "supports_unchecked_domains": true}, 200)
	put("3", gin.H{"rollback": 2}, 200)
	put("4", gin.H{"rollback": 1, "supports_unchecked_domains": true}, 200)
}

func TestPrivacyGuidanceGateway(t *testing.T) {
	cfg := setupPrivacy(t, "http://localhost:1234")
	cfg.Policies[0].Name = "never-return-policy"
	cfg.Policies[0].Actions = map[string]privacy.Action{"EMAIL": {Action: "block"}}
	publish(t, cfg)
	for _, tc := range []struct {
		body, reason string
		failure      *privacy.Failure
	}{
		{`{"model":"m-test","image_url":"https://private.invalid/image"}`, "image", privacy.Opaque},
		{`{"model":"m-test","previous_response_id":"private"}`, "reference", privacy.Opaque},
		{`{"model":"m-test","function":{"arguments":"private"}}`, "arguments", privacy.Opaque},
		{sampleChat, "", privacy.Blocked},
	} {
		w := gatewayRequest(ChatCompletionsHandler, tc.body)
		body := w.Body.String()
		e := gjson.Get(body, "error")
		trace := w.Header().Get("X-LLMIO-Trace")
		if w.Code != tc.failure.Status || e.Get("type").Str != tc.failure.Code || e.Get("message").Str != tc.failure.Code ||
			trace == "" || e.Get("trace_id").Str != trace || e.Get("reason").Str != tc.reason || e.Get("hint").Str == "" {
			t.Errorf("%s: HTTP %d %s", tc.reason, w.Code, body)
		}
		for _, bad := range []string{"private", "never-return-policy", "localhost", sampleAddress, "EMAIL", "/function", "previous_response_id"} {
			if strings.Contains(body, bad) {
				t.Errorf("leaked details: %s", body)
			}
		}
	}
}

func TestPrivacyGuidanceAllowlist(t *testing.T) {
	for _, failure := range []*privacy.Failure{privacy.Limit, privacy.Opaque} {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		a := beginInspection(c, "test", &privacy.Plan{Issues: []privacy.InspectionIssue{
			{Decision: "partial", Reason: "image"},
			{Decision: "reject", Reason: "never-return", Policy: "never-return", Path: "/never-return"},
		}})
		a.fail(c, failure)
		body := w.Body.String()
		if w.Code != failure.Status || strings.Contains(body, "never-return") || gjson.Get(body, "error.reason").Str == "image" ||
			failure == privacy.Limit && (gjson.Get(body, "error.reason").Exists() || gjson.Get(body, "error.hint").Str == "") {
			t.Error(body)
		}
	}
}

func TestPrivacyGuidancePreviewReject(t *testing.T) {
	cfg := setupPrivacy(t, "http://localhost:1234")
	cfg.Policies[0].AllowUnchecked = []string{"image"}
	cfg.Policies[0].UncheckedDomains = []string{"internal"}
	cfg.Destinations = []privacy.Destination{{Provider: 1, Domain: "internal", Protocol: "openai", BaseURL: "http://localhost:1234"}}
	cfg.Policies = append(cfg.Policies, privacy.Policy{Name: "route", Mode: "enforce", Bind: privacy.Binding{Providers: []uint{1}}})
	raw, err := json.Marshal(gin.H{"config": cfg, "model": "m-test", "document": true, "sample": `{"previous_response_id":"private"}`})
	if err != nil {
		t.Fatal(err)
	}
	w := gatewayRequest(previewPrivacy, string(raw))
	data := gjson.Get(w.Body.String(), "data")
	if w.Code != 200 || data.Get("action").Str != "unavailable" || data.Get("error_code").Str != privacy.Opaque.Code || data.Get("http_status").Int() != 422 {
		t.Fatalf("preflight rejection hidden: HTTP %d %s", w.Code, w.Body.String())
	}
}

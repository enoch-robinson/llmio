package handler

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/atopos31/llmio/consts"
	"github.com/atopos31/llmio/models"
	"github.com/atopos31/llmio/privacy"
	"github.com/atopos31/llmio/service"
	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
)

// Capture real outbound bytes on each side of a protocol-changing retry.
// A failed provider's tag must be useless even when it names the same value.
func TestPrivacyRouteFailover(t *testing.T) {
	const text = "common-marker alice@company.cn link-marker"
	var primaryCalls, backupCalls atomic.Int32
	var failedTag atomic.Value
	primary := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		primaryCalls.Add(1)
		raw, _ := io.ReadAll(r.Body)
		msg := gjson.GetBytes(raw, "messages.0.content").Str
		tag, rest, _ := strings.Cut(msg, " ")
		if !strings.HasPrefix(tag, privacy.Prefix) || rest != "alice@company.cn link-marker" {
			t.Error("primary did not apply exactly the baseline")
		}
		failedTag.Store(tag)
		w.WriteHeader(502)
	}))
	defer primary.Close()
	backup := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		backupCalls.Add(1)
		raw, _ := io.ReadAll(r.Body)
		msg := exitInput(raw, "messages.0.content")
		prev, _ := failedTag.Load().(string)
		if prev == "" || strings.Contains(msg, prev) || strings.Count(msg, privacy.Prefix) != 3 || strings.Contains(msg, "marker") || strings.Contains(msg, sampleAddress) {
			t.Error("backup received caller data or reused the failed mapping")
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"type":"message","role":"assistant","content":[{"type":"text","text":%q}],"usage":{"input_tokens":4,"output_tokens":3}}`, msg+" "+prev)
	}))
	defer backup.Close()
	cfg := setupPrivacy(t, primary.URL)
	db := models.DB
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	var link models.ModelWithProvider
	must(db.First(&link).Error)
	must(db.Model(&models.Model{}).Where("id=?", link.ModelID).Updates(map[string]any{"max_retry": 2, "prefer_direct": false}).Error)
	alt := models.Provider{Name: "backup", Type: consts.StyleAnthropic, Config: `{"base_url":"` + backup.URL + `","api_key":"testing"}`}
	must(db.Create(&alt).Error)
	other := models.ModelWithProvider{ModelID: link.ModelID, ProviderID: alt.ID, ProviderModel: "target", Weight: 1, Status: new(true), Backup: new(true)}
	must(db.Create(&other).Error)
	cfg.Policies = []privacy.Policy{
		{Name: "baseline", Mode: "enforce", Rules: []privacy.Rule{{Kind: "PROJECT", Word: "common-marker"}}},
		{Name: "provider", Mode: "enforce", Bind: privacy.Binding{Providers: []uint{alt.ID}, Keys: []uint{42}}, Personal: true, Rules: []privacy.Rule{{Kind: "PROJECT", Word: "common-marker"}}, Actions: map[string]privacy.Action{"PROJECT": {Action: "warn"}}},
		{Name: "link", Mode: "enforce", Bind: privacy.Binding{Associations: []uint{other.ID}, Models: []string{"m-test"}}, Rules: []privacy.Rule{{Kind: "CASE", Word: "link-marker"}}},
	}
	publish(t, cfg)
	raw := strings.Replace(sampleChat, sampleAddress, text, 1)
	w := gatewayRequest(ChatCompletionsHandler, raw)
	prev, _ := failedTag.Load().(string)
	if w.Code != 200 || gjson.Get(w.Body.String(), "choices.0.message.content").Str != text+" "+prev {
		t.Fatalf("HTTP %d: incorrect grants after failover", w.Code)
	}
	check := func(w *httptest.ResponseRecorder, outcome string, attempts, restored int) {
		t.Helper()
		waitFor(t, "completed logs", func() bool { return len(service.RunningLogs()) == 0 })
		flushAsyncLogs(t)
		var ev models.PrivacyEvent
		must(db.Where("trace=?", w.Header().Get("X-LLMIO-Trace")).First(&ev).Error)
		if ev.Outcome != outcome || ev.Attempts != attempts || ev.Restored != restored || ev.ProviderID != alt.ID || ev.AssociationID != other.ID {
			t.Errorf("outcome=%s attempts=%d restored=%d", ev.Outcome, ev.Attempts, ev.Restored)
		}
	}
	check(w, "ok", 2, 3)
	// The new backup policy must take effect even with a warm route cache.
	cfg.Policies[2].Actions = map[string]privacy.Action{"CASE": {Action: "block"}}
	publish(t, cfg)
	w = gatewayRequest(ChatCompletionsHandler, raw)
	if w.Code != 400 || primaryCalls.Load() != 2 || backupCalls.Load() != 1 {
		t.Fatalf("blocked retry HTTP %d, dispatched %d/%d", w.Code, primaryCalls.Load(), backupCalls.Load())
	}
	check(w, "privacy_blocked", 1, 0)
	var n int64
	must(db.Model(&models.ChatIO{}).Count(&n).Error)
	if n != 0 {
		t.Error("unexpected persisted body")
	}
}

func TestPrivacyCoverage(t *testing.T) {
	cfg := setupPrivacy(t, "https://example.org")
	db := models.DB
	if err := db.AutoMigrate(&models.AuthKey{}); err != nil {
		t.Fatal(err)
	}
	keys := []models.AuthKey{
		{Key: "sensitive-key", AllowAll: new(true)},
		{Key: "other", Models: []string{"other"}},
		{Key: "shared", Models: []string{"m-test"}},
	}
	if err := db.Create(&keys).Error; err != nil {
		t.Fatal(err)
	}
	cfg.Policies[0].Bind.Keys = []uint{keys[0].ID}
	publish(t, cfg)
	r := gin.New()
	RegisterPrivacy(r.Group("/api"), true)
	for _, tc := range []struct {
		scope, path string
		want        int64
	}{
		{"auth_key_ids", "1.enforce", 1},
		{"auth_key_ids", "2.total", 0},
		{"auth_key_ids", "3.total", 1},
		{"auth_key_ids", "3.enforce", 0},
		{"models", "1.conditional", 1},
		{"association_ids", "1.conditional", 1},
		{"provider_ids", "1.enforce", 0},
	} {
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest("GET", "/api/privacy/coverage?scope="+tc.scope, nil))
		body := w.Body.String()
		v := gjson.Get(body, "data.items."+tc.path)
		if w.Code != 200 || !v.Exists() || v.Int() != tc.want || strings.Contains(body, "sensitive-key") || strings.Contains(body, "sk-test") {
			t.Errorf("%s/%s: HTTP %d, got %v", tc.scope, tc.path, w.Code, v)
		}
	}
}

func TestPrivacyRouteBinding(t *testing.T) {
	var calls atomic.Int32
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		raw, _ := io.ReadAll(r.Body)
		v := gjson.GetBytes(raw, "messages.0.content").Str
		if !strings.HasPrefix(v, privacy.Prefix) {
			t.Error("provider-only policy skipped")
		}
		fmt.Fprintf(w, `{"choices":[{"message":{"content":%q}}],"usage":{"total_tokens":1}}`, v)
	}))
	defer up.Close()
	cfg := setupPrivacy(t, up.URL)
	var link models.ModelWithProvider
	if err := models.DB.First(&link).Error; err != nil {
		t.Fatal(err)
	}
	p := &cfg.Policies[0]
	p.Bind = privacy.Binding{Providers: []uint{link.ProviderID}, Associations: []uint{link.ID}}
	p.NoRestore = true
	publish(t, cfg)
	if err := service.InitPrivacy(models.DB, true); err != nil {
		t.Fatal(err)
	}
	w := gatewayRequest(ChatCompletionsHandler, sampleChat)
	if w.Code != 200 || !strings.Contains(w.Body.String(), privacy.Prefix) || strings.Contains(w.Body.String(), sampleAddress) {
		t.Errorf("route no_restore ignored: %d", w.Code)
	}
	p.Actions = map[string]privacy.Action{"EMAIL": {Action: "trusted_only", Domains: []string{"internal"}}}
	publish(t, cfg)
	w = gatewayRequest(ChatCompletionsHandler, sampleChat)
	if w.Code != 503 || calls.Load() != 1 {
		t.Error("unauthorized route received the request")
	}
	r := gin.New()
	RegisterPrivacy(r.Group("/api"), true)
	w = httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest("GET", "/api/privacy/policies", nil))
	if w.Code != 200 || gjson.Get(w.Body.String(), "data.routes.0.id").Uint() != uint64(link.ID) || strings.Contains(w.Body.String(), "sk-test") {
		t.Errorf("missing or unsafe route choices: %d", w.Code)
	}
	preview := func(id uint, action string) {
		t.Helper()
		payload, _ := json.Marshal(gin.H{"config": cfg, "sample": sampleChat, "model": "m-test", "document": true, "association_id": id})
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest("POST", "/api/privacy/preview", bytes.NewReader(payload)))
		if w.Code != 200 || gjson.Get(w.Body.String(), "data.action").Str != action || strings.Contains(w.Body.String(), sampleAddress) {
			t.Errorf("preview HTTP %d, action=%s want %s", w.Code, gjson.Get(w.Body.String(), "data.action").Str, action)
		}
	}
	checkSettings := func(id uint, action string) {
		t.Helper()
		payload, _ := json.Marshal(gin.H{"config": cfg, "settings_only": true, "model": "m-test", "association_id": id})
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest("POST", "/api/privacy/preview", bytes.NewReader(payload)))
		body := w.Body.String()
		if w.Code != 200 || gjson.Get(body, "data.action").Str != action || gjson.Get(body, "data.masked").Exists() ||
			(id != 0 && (gjson.Get(body, "data.restore_allowed").Type != gjson.False || gjson.Get(body, "data.policies.0").Str != p.Name)) {
			t.Errorf("settings preview HTTP %d, action=%s", w.Code, gjson.Get(body, "data.action").Str)
		}
	}
	checkSettings(0, "select_route")
	checkSettings(link.ID, "enforce")
	preview(0, "select_route")
	preview(link.ID, "unavailable")
	p.Actions = nil
	preview(link.ID, "mask")
	p.Bind.Associations = []uint{link.ID + 99}
	if _, err := service.PublishPrivacy(models.DB, cfg, 2, 0); err == nil {
		t.Fatal("published missing link")
	}
	if _, err := service.PublishPrivacy(models.DB, privacy.Config{}, 2, 1); err != nil {
		t.Fatal(err)
	}
	if service.PrivacyEngine().Match(42, "m-test") != nil {
		t.Fatal("generation binding applied to count_tokens")
	}
}

func TestPrivacyRouteAuditAndReassignment(t *testing.T) {
	cfg := setupPrivacy(t, "http://127.0.0.1:1")
	var link models.ModelWithProvider
	if err := models.DB.First(&link).Error; err != nil {
		t.Fatal(err)
	}
	p := &cfg.Policies[0]
	p.Bind = privacy.Binding{Providers: []uint{link.ProviderID}, Associations: []uint{link.ID}}
	p.Domains = []string{"private"}
	publish(t, cfg)
	w := gatewayRequest(ChatCompletionsHandler, sampleChat)
	if w.Code != 503 || w.Header().Get("X-LLMIO-Trace") == "" {
		t.Error("all destinations excluded without an audited refusal")
	}
	flushAsyncLogs(t)
	var event models.PrivacyEvent
	if err := models.DB.First(&event).Error; err != nil || event.Attempts != 0 || event.Outcome != "privacy_unavailable" {
		t.Error("missing zero-dispatch decision")
	}
	router := gin.New()
	router.PUT("/links/:id", UpdateModelProvider)
	w = httptest.NewRecorder()
	router.ServeHTTP(w, httptest.NewRequest("PUT", fmt.Sprintf("/links/%d", link.ID), strings.NewReader(fmt.Sprintf(`{"provider_id":%d,"model_id":%d}`, link.ProviderID+1, link.ModelID))))
	var saved models.ModelWithProvider
	if err := models.DB.First(&saved, link.ID).Error; err != nil || saved.ProviderID != link.ProviderID || gjson.Get(w.Body.String(), "code").Int() != 400 {
		t.Error("a published binding silently lost its provider")
	}
}

func TestPrivacyRouteRerouteAndScope(t *testing.T) {
	var calls atomic.Int32
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		raw, _ := io.ReadAll(r.Body)
		if bytes.Contains(raw, []byte(sampleAddress)) || bytes.Contains(raw, []byte("target-only")) || bytes.Count(raw, []byte(privacy.Prefix)) != 2 {
			t.Error("reroute lost a source or destination policy")
		}
		fmt.Fprintf(w, `{"choices":[{"message":{"content":%q}}],"usage":{"total_tokens":1}}`, gjson.GetBytes(raw, "messages.0.content").Str)
	}))
	defer up.Close()
	cfg := setupPrivacy(t, up.URL)
	var link models.ModelWithProvider
	if err := models.DB.First(&link).Error; err != nil {
		t.Fatal(err)
	}
	cfg.Policies[0].Bind.Models = []string{"alias"}
	cfg.Policies[0].RouteTo = "m-test"
	cfg.Policies = append(cfg.Policies, privacy.Policy{
		Name: "destination", Mode: "enforce", Bind: privacy.Binding{Models: []string{"m-test"}, Providers: []uint{link.ProviderID}},
		Rules: []privacy.Rule{{Kind: "SPECIAL", Word: "target-only"}},
	})
	publish(t, cfg)
	raw := strings.NewReplacer("m-test", "alias", sampleAddress, sampleAddress+" target-only").Replace(sampleChat)
	w := gatewayRequest(ChatCompletionsHandler, raw)
	if w.Code != 200 || calls.Load() != 1 || gjson.Get(w.Body.String(), "choices.0.message.content").Str != sampleAddress+" target-only" {
		t.Fatalf("rerouted HTTP %d, calls=%d", w.Code, calls.Load())
	}
	cfg.Policies[1].RouteTo = "alias"
	if _, err := service.PublishPrivacy(models.DB, cfg, 1, 0); err == nil {
		t.Error("route-bound redirect allowed")
	}
}

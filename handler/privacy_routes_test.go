package handler

import (
	"bufio"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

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
	const text = "192.0.2.1 alice@company.cn\nAuthorization: Bearer link-marker"
	var failedTag atomic.Value
	primary := privacyUpstream(t, func(w http.ResponseWriter, r privacyRequest) {
		msg := r.get(chatProtocol.inputPath).Str
		tag, rest, _ := strings.Cut(msg, " ")
		if !strings.HasPrefix(tag, privacy.Prefix) || rest != "alice@company.cn\nAuthorization: Bearer link-marker" {
			t.Error("primary did not apply exactly the baseline")
		}
		failedTag.Store(tag)
		w.WriteHeader(502)
	})
	backup := privacyUpstream(t, func(w http.ResponseWriter, r privacyRequest) {
		msg := r.text(messagesProtocol.inputPath)
		prev, _ := failedTag.Load().(string)
		if prev == "" || strings.Contains(msg, prev) || strings.Count(msg, privacy.Prefix) != 3 || strings.Contains(msg, "192.0.2.1") || strings.Contains(msg, "marker") || strings.Contains(msg, sampleAddress) {
			t.Error("backup received caller data or reused the failed mapping")
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"type":"message","role":"assistant","content":[{"type":"text","text":%q}],"usage":{"input_tokens":4,"output_tokens":3}}`, msg+" "+prev)
	})
	cfg := setupPrivacy(t, primary.URL)
	db := models.DB
	link := relayLink(t)
	requireNoError(t, db.Model(&models.Model{}).Where("id=?", link.ModelID).Updates(map[string]any{"max_retry": 2, "prefer_direct": false}).Error)
	other := relayBackup(t, backup.URL, "backup", consts.StyleAnthropic, models.ModelWithProvider{
		ModelID: link.ModelID, ProviderModel: "target",
	})
	cfg.Policies = []privacy.Policy{
		{Name: "baseline", Mode: "enforce", Infrastructure: true},
		{Name: "provider", Mode: "enforce", Bind: privacy.Binding{Providers: []uint{other.ProviderID}, Keys: []uint{42}}, Personal: true, Infrastructure: true, Actions: map[string]privacy.Action{"INFRA": {Action: "warn"}}},
		{Name: "link", Mode: "enforce", Bind: privacy.Binding{Associations: []uint{other.ID}, Models: []string{"m-test"}}, Secrets: true},
	}
	publish(t, cfg)
	raw := fmt.Sprintf(exitMessages, text)
	w := gatewayRequest(ChatCompletionsHandler, raw)
	prev, _ := failedTag.Load().(string)
	if w.Code != 200 || gjson.Get(w.Body.String(), "choices.0.message.content").Str != text+" "+prev {
		t.Fatalf("HTTP %d: incorrect grants after failover", w.Code)
	}
	check := func(w *httptest.ResponseRecorder, outcome string, attempts, restored int) {
		t.Helper()
		waitRelayLogs(t)
		ev := relayAudit(t, w.Header().Get("X-LLMIO-Trace"))
		if ev.Outcome != outcome || ev.Attempts != attempts || ev.Restored != restored || ev.ProviderID != other.ProviderID || ev.AssociationID != other.ID {
			t.Errorf("outcome=%s attempts=%d restored=%d", ev.Outcome, ev.Attempts, ev.Restored)
		}
	}
	check(w, "ok", 2, 3)
	// The new backup policy must take effect even with a warm route cache.
	cfg.Policies[2].Actions = map[string]privacy.Action{"TOKEN": {Action: "block"}}
	publish(t, cfg)
	w = gatewayRequest(ChatCompletionsHandler, raw)
	if w.Code != 400 || primary.calls.Load() != 2 || backup.calls.Load() != 1 {
		t.Fatalf("blocked retry HTTP %d, dispatched %d/%d", w.Code, primary.calls.Load(), backup.calls.Load())
	}
	check(w, "privacy_blocked", 1, 0)
	checkNoRows(t, &models.ChatIO{})
}

func TestPrivacyCoverage(t *testing.T) {
	cfg := setupPrivacy(t, "https://example.org")
	db := models.DB
	requireNoError(t, db.AutoMigrate(&models.AuthKey{}))
	keys := []models.AuthKey{
		{Key: "sensitive-key", AllowAll: new(true)},
		{Key: "other", Models: []string{"other"}},
		{Key: "shared", Models: []string{"m-test"}},
	}
	requireNoError(t, db.Create(&keys).Error)
	cfg.Policies[0].Bind.Keys = []uint{keys[0].ID}
	publish(t, cfg)
	r := privacyRouter()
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
		body := privacyResponse(t, r, httptest.NewRequest("GET", "/api/privacy/coverage?scope="+tc.scope, nil), 200, "sensitive-key", "sk-test")
		v := gjson.Get(body, "data.items."+tc.path)
		if !v.Exists() || v.Int() != tc.want {
			t.Errorf("%s/%s: got %v", tc.scope, tc.path, v)
		}
	}
}

func TestPrivacyRouteBinding(t *testing.T) {
	up := privacyUpstream(t, func(w http.ResponseWriter, r privacyRequest) {
		v := r.get(chatProtocol.inputPath).Str
		if !strings.HasPrefix(v, privacy.Prefix) {
			t.Error("provider-only policy skipped")
		}
		fmt.Fprintf(w, `{"choices":[{"message":{"content":%q}}],"usage":{"total_tokens":1}}`, v)
	})
	cfg := setupPrivacy(t, up.URL)
	link := relayLink(t)
	p := &cfg.Policies[0]
	p.Bind = privacy.Binding{Providers: []uint{link.ProviderID}, Associations: []uint{link.ID}}
	p.NoRestore = true
	publish(t, cfg)
	requireNoError(t, service.InitPrivacy(models.DB, true))
	w := gatewayRequest(ChatCompletionsHandler, sampleChat)
	if w.Code != 200 || !strings.Contains(w.Body.String(), privacy.Prefix) || strings.Contains(w.Body.String(), sampleAddress) {
		t.Errorf("route no_restore ignored: %d", w.Code)
	}
	p.Actions = map[string]privacy.Action{"EMAIL": {Action: "trusted_only", Domains: []string{"internal"}}}
	publish(t, cfg)
	w = gatewayRequest(ChatCompletionsHandler, sampleChat)
	if w.Code != 503 || up.calls.Load() != 1 {
		t.Error("unauthorized route received the request")
	}
	r := privacyRouter()
	w = serveRequest(r, httptest.NewRequest("GET", "/api/privacy/policies", nil))
	if w.Code != 200 || gjson.Get(w.Body.String(), "data.routes.0.id").Uint() != uint64(link.ID) || strings.Contains(w.Body.String(), "sk-test") {
		t.Errorf("missing or unsafe route choices: %d", w.Code)
	}
	preview := func(id uint, settings bool, action string) {
		t.Helper()
		body := gin.H{"config": cfg, "model": "m-test", "association_id": id, "settings_only": settings}
		if !settings {
			body["document"], body["sample"] = true, sampleChat
		}
		data := privacyPreview(t, r, body, sampleAddress)
		if data.Get("action").Str != action || data.Get("masked").Exists() ||
			settings && id != 0 && (data.Get("restore_allowed").Type != gjson.False || data.Get("policies.0").Str != p.Name) {
			t.Errorf("preview settings=%t action=%s want %s", settings, data.Get("action").Str, action)
		}
	}
	preview(0, true, "select_route")
	preview(link.ID, true, "enforce")
	preview(0, false, "select_route")
	preview(link.ID, false, "unavailable")
	p.Actions = nil
	preview(link.ID, false, "mask")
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
	link := relayLink(t)
	p := &cfg.Policies[0]
	p.Bind = privacy.Binding{Providers: []uint{link.ProviderID}, Associations: []uint{link.ID}}
	p.Domains = []string{"private"}
	publish(t, cfg)
	w := gatewayRequest(ChatCompletionsHandler, sampleChat)
	if w.Code != 503 || w.Header().Get("X-LLMIO-Trace") == "" {
		t.Error("all destinations excluded without an audited refusal")
	}
	flushAsyncLogs(t)
	chatProtocol.checkAudit(t, relayAudit(t, w.Header().Get("X-LLMIO-Trace")), "privacy_unavailable", 0)
	router := gin.New()
	router.PUT("/links/:id", UpdateModelProvider)
	path := fmt.Sprintf("/links/%d", link.ID)
	body := fmt.Sprintf(`{"provider_id":%d,"model_id":%d}`, link.ProviderID+1, link.ModelID)
	w = serveRequest(router, httptest.NewRequest("PUT", path, strings.NewReader(body)))
	checkEnvelope(t, path, w, 200, 400, nil)
	if saved := storedAssociation(t, link.ID); saved.ProviderID != link.ProviderID {
		t.Error("a published binding silently lost its provider")
	}
}

func TestPrivacyRouteRerouteAndScope(t *testing.T) {
	const text = sampleAddress + " 192.0.2.2\nAuthorization: Bearer alias-only"
	up := privacyUpstream(t, func(w http.ResponseWriter, r privacyRequest) {
		checkAbsent(t, "reroute", r.body, sampleAddress, "192.0.2.2", "alias-only")
		if strings.Count(r.body, privacy.Prefix) != 3 {
			t.Error("reroute lost a source or destination policy")
		}
		fmt.Fprintf(w, `{"choices":[{"message":{"content":%q}}],"usage":{"total_tokens":1}}`, r.get(chatProtocol.inputPath).Str)
	})
	cfg := setupPrivacy(t, up.URL)
	link := relayLink(t)
	cfg.Policies[0].Bind.Models = []string{"alias"}
	cfg.Policies[0].Secrets = false
	cfg.Policies[0].RouteTo = "m-test"
	cfg.Policies = append(cfg.Policies, privacy.Policy{
		Name: "destination", Mode: "enforce", Bind: privacy.Binding{Models: []string{"m-test"}, Providers: []uint{link.ProviderID}},
		Infrastructure: true,
	}, privacy.Policy{
		// alias 改投 m-test 时，源模型的 conditional 仍按实际线路的关联生效；
		// 这里关联属于 m-test，Bind.Models 写 alias 是合法的，不应被发布校验拒绝。
		Name: "source-route", Mode: "enforce", Bind: privacy.Binding{Models: []string{"alias"}, Associations: []uint{link.ID}},
		Secrets: true,
	})
	publish(t, cfg)
	raw := strings.Replace(fmt.Sprintf(exitMessages, text), "m-test", "alias", 1)
	w := gatewayRequest(ChatCompletionsHandler, raw)
	if w.Code != 200 || up.calls.Load() != 1 || gjson.Get(w.Body.String(), "choices.0.message.content").Str != text {
		t.Fatalf("rerouted HTTP %d, calls=%d", w.Code, up.calls.Load())
	}
	cfg.Policies[1].RouteTo = "alias"
	if _, err := service.PublishPrivacy(models.DB, cfg, 1, 0); err == nil {
		t.Error("route-bound redirect allowed")
	}
}

func TestModelOrderPreservesProtectedStream(t *testing.T) {
	proceed := make(chan struct{})
	up := privacyUpstream(t, func(w http.ResponseWriter, r privacyRequest) {
		tag := r.text(chatProtocol.inputPath)
		if !strings.HasPrefix(tag, privacy.Prefix) {
			t.Error("missing protected marker before reordering")
		}
		w.Header().Set("Content-Type", "text/event-stream")
		writeFrame(w, fmt.Sprintf("data: "+chatProtocol.delta+"\n\n", "first "))
		select {
		case <-proceed:
		case <-r.Context().Done():
			return
		case <-time.After(10 * time.Second):
			t.Error("model order update timed out")
			return
		}
		writeFrame(w, fmt.Sprintf("data: "+chatProtocol.delta+"\n\ndata: [DONE]\n\n", tag))
	})
	publish(t, setupPrivacy(t, up.URL))
	db := models.DB
	link := relayLink(t)
	other := models.Model{Name: "m-order-other", MaxRetry: 1, TimeOut: 5, Strategy: consts.BalancerDefault}
	requireNoError(t, db.Create(&other).Error)

	res, _ := relayRequest(t, chatProtocol.payload(sampleAddress, true))
	defer res.Body.Close()
	reader := bufio.NewReader(res.Body)
	first, err := reader.ReadString('\n')
	requireNoError(t, err)
	if res.StatusCode != 200 || streamRoundtripText(t, first, chatProtocol.deltaPath) != "first " {
		t.Fatalf("expected visible text before reordering: HTTP %d", res.StatusCode)
	}
	router := gin.New()
	router.PATCH("/models/order", UpdateModelOrder)
	req := jsonRequest(t, "PATCH", "/models/order", gin.H{"model_ids": []uint{other.ID, link.ModelID}})
	checkEnvelope(t, req.RequestURI, serveRequest(router, req), 200, 200, nil)
	close(proceed)
	body, err := io.ReadAll(reader)
	requireNoError(t, err)
	if streamRoundtripText(t, string(body), chatProtocol.deltaPath) != sampleAddress {
		t.Fatal("order update interrupted protected stream")
	}
	checkAbsent(t, "ordered stream", string(body), privacy.Prefix)
	var ordered []models.Model
	if err := db.Order("display_order DESC").Find(&ordered).Error; err != nil || len(ordered) < 2 || ordered[0].ID != other.ID || ordered[1].ID != link.ModelID {
		t.Fatalf("display order not saved: %v, %v", ordered, err)
	}
}

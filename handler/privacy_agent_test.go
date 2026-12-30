package handler

import (
	"fmt"
	"net/http"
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

func TestPrivacyAnalyzeStoredInput(t *testing.T) {
	cfg := setupPrivacy(t, "http://localhost:1234")
	r := privacyRouter(middleware.Auth("admin"))
	run := func(method, path, token string, status int) gjson.Result {
		t.Helper()
		req := jsonRequest(t, method, "/api/privacy/"+path, nil)
		req.Header.Set("Authorization", "Bearer "+token)
		body := privacyResponse(t, r, req, status, "private-key-name", "demo-only", "person@example.org", "response-only", "preview", "context\"")
		return gjson.Get(body, "data")
	}
	if v := run("GET", "status", "admin", 200).Get("version"); !v.Exists() || v.Int() != 0 {
		t.Fatal("unexpected initial version")
	}
	log := models.ChatLog{ChatIO: true}
	requireNoError(t, models.DB.Create(&log).Error)
	path := fmt.Sprintf("analyze/%d", log.ID)
	run("POST", path, "guest", 401)
	run("POST", path, "admin", 404)
	const input = `{"private-key-name":{"password":"demo-only"},"messages":[{"role":"user","content":"person@example.org person@example.org"}]}`
	row := models.ChatIO{LogId: log.ID, Input: models.BodyBytes(input)}
	row.OfString = `{"password":"response-only"}`
	requireNoError(t, models.DB.Create(&row).Error)
	first := run("POST", path, "admin", 200)
	if first.Get("findings.#").Int() != 2 || first.Get("findings.0.path").Str != "/*/password" || first.Get("findings.1.count").Int() != 2 || first.Get("partial").Bool() {
		t.Fatal("expected one credential and a repeated mailbox")
	}
	cfg.Policies[0].Mode = "off"
	publish(t, cfg)
	if run("GET", "status", "admin", 200).Get("version").Int() != 1 || run("POST", path, "admin", 200).Raw != first.Raw {
		t.Fatal("analysis depends on published policy")
	}
	checkNoRows(t, &models.PrivacyEvent{})
	var stored models.ChatIO
	requireNoError(t, models.DB.First(&stored, row.ID).Error)
	if string(stored.Input) != input {
		t.Fatal("analysis modified input")
	}
	requireNoError(t, models.DB.Delete(&log).Error)
	run("POST", path, "admin", 404)
}

func TestPrivacyAgentDefaults(t *testing.T) {
	const source = `const seed="test"; const token="if";`
	const result = "diff if gift latest test"
	const secret = "synthetic-agent-password"
	const args = `{"seed":"test","token":"if"}`
	var marker atomic.Value
	up := privacyUpstream(t, func(w http.ResponseWriter, r privacyRequest) {
		req := gjson.Parse(r.body)
		call := req.Get("messages.1.tool_calls.0")
		if req.Get("messages.#").Int() != 4 || req.Get("messages.0.content").Str != source ||
			call.Get("function.name").Str != "run" || call.Get("function.arguments").Str != args ||
			call.Get("id").Str != "first" || req.Get("messages.2.tool_call_id").Str != "first" ||
			req.Get("messages.2.content").Str != result || req.Get("tools.0.function.name").Str != "run" {
			t.Error("gateway changed development history or tool arguments")
		}
		line := req.Get("messages.3.content").Str
		tag := strings.TrimSuffix(strings.TrimPrefix(line, `const password="`), `";`)
		if line != `const password="`+tag+`";` || !strings.HasPrefix(tag, privacy.Prefix) || strings.Contains(r.body, secret) {
			t.Error("password not masked at dispatch")
		}
		marker.Store(tag)
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"choices":[{"message":{"role":"assistant","content":%q,"tool_calls":[{"id":"second","type":"function","function":{"name":"run","arguments":%q}}]}}],"usage":{"total_tokens":3}}`, tag, `{"password":"`+tag+`"}`)
	})
	cfg := setupPrivacyScope(t, up.URL, "focused", defaultSQLite)
	requireNoError(t, models.DB.Model(&models.ModelWithProvider{}).Where("id=1").Update("tool_call", true).Error)
	publish(t, cfg)
	body := fmt.Sprintf(`{"model":"m-test","messages":[
		{"role":"user","content":%q},
		{"role":"assistant","tool_calls":[{"id":"first","type":"function","function":{"name":"run","arguments":%q}}]},
		{"role":"tool","tool_call_id":"first","content":%q},
		{"role":"user","content":"const password=\"%s\";"}],
		"tools":[{"type":"function","function":{"name":"run","parameters":{"type":"object"}}}]}`, source, args, result, secret)
	w := gatewayRequest(ChatCompletionsHandler, body)
	msg := gjson.Get(w.Body.String(), "choices.0.message")
	if w.Code != 200 || up.calls.Load() != 1 || msg.Get("content").Str != secret {
		t.Fatalf("expected restored text after one dispatch: HTTP %d calls=%d", w.Code, up.calls.Load())
	}
	fn := msg.Get("tool_calls.0.function")
	if fn.Get("name").Str != "run" || gjson.Get(fn.Get("arguments").Str, "password").Str != marker.Load() ||
		strings.Count(w.Body.String(), secret) != 1 {
		t.Fatal("unauthorized tool must retain the original marker")
	}
}

func TestPrivacyAgentUncheckedImage(t *testing.T) {
	const imageURL = "https://example.org/private.png"
	const image = `{"model":"m-test","messages":[{"role":"user","content":[{"type":"image_url","image_url":{"url":"` + imageURL + `"}}]}]}`
	const text = `{"model":"m-test","messages":[{"role":"user","content":"ordinary text"}]}`
	var fail atomic.Bool
	server := func(backup bool) *privacyPeer {
		return privacyUpstream(t, func(w http.ResponseWriter, r privacyRequest) {
			content := r.get(chatProtocol.inputPath)
			if backup {
				if content.Get("0.image_url.url").Str != imageURL {
					t.Error("trusted route did not receive the image")
				}
				if fail.Load() {
					w.WriteHeader(502)
					return
				}
			} else {
				if content.Str != "ordinary text" || strings.Contains(r.body, imageURL) {
					t.Error("unexpected payload on public route")
				}
			}
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"choices":[{"message":{"content":"ok"}}],"usage":{"total_tokens":3}}`)
		})
	}
	primary, backup := server(false), server(true)
	cfg := setupPrivacy(t, primary.URL)
	db := models.DB
	main := relayLink(t)
	requireNoError(t, db.Model(&main).Update("image", true).Error)
	requireNoError(t, db.Model(&models.Model{}).Where("id=?", main.ModelID).Update("max_retry", 2).Error)
	link := relayBackup(t, backup.URL, "trusted", consts.StyleOpenAI, models.ModelWithProvider{
		ModelID: main.ModelID, ProviderModel: "trusted-model", Image: new(true),
	})
	cfg.Destinations = []privacy.Destination{{Provider: link.ProviderID, Protocol: consts.StyleOpenAI, BaseURL: backup.URL, Domain: "internal"}}
	cfg.Policies[0].AllowUnchecked = []string{"image"}
	cfg.Policies[0].UncheckedDomains = []string{"internal"}
	// A conditional policy normally postpones inspection until route selection.
	cfg.Policies = append(cfg.Policies, privacy.Policy{Name: "route", Mode: "enforce", Bind: privacy.Binding{Associations: []uint{link.ID}}, Secrets: true, AllowUnchecked: []string{"image"}})
	publish(t, cfg)
	router := privacyRouter()
	for _, tc := range []struct {
		id     uint
		action string
	}{{0, "select_route"}, {main.ID, "unavailable"}, {link.ID, "trusted_only"}} {
		data := privacyPreview(t, router, gin.H{"config": cfg, "document": true, "sample": image, "model": "m-test", "association_id": tc.id}, imageURL)
		checkCalls(t, "preview", 0, primary, backup)
		if data.Get("action").Str != tc.action {
			t.Fatalf("preview route=%d action=%s", tc.id, data.Get("action"))
		}
		if tc.id == 0 && (data.Get("eligible.#").Int() != 1 || data.Get("eligible.0").Uint() != uint64(link.ID)) {
			t.Fatalf("preflight must select only the trusted backup: %s", data.Get("eligible"))
		}
	}
	check := func(input string, status int, wantPrimary, wantBackup int32) {
		t.Helper()
		w := gatewayRequest(ChatCompletionsHandler, input)
		if w.Code != status || primary.calls.Load() != wantPrimary || backup.calls.Load() != wantBackup {
			t.Fatalf("HTTP %d calls=%d/%d; want %d %d/%d", w.Code, primary.calls.Load(), backup.calls.Load(), status, wantPrimary, wantBackup)
		}
	}
	check(text, 200, 1, 0)
	check(image, 200, 1, 1)
	fail.Store(true)
	check(image, 503, 1, 2)
	requireNoError(t, db.Model(&link).Update("status", false).Error)
	service.InvalidateModelRouteCache()
	check(image, 503, 1, 2)
}

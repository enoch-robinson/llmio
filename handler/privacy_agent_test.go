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

func TestPrivacyAgentDefaults(t *testing.T) {
	const source = `const seed="test"; const token="if";`
	const result = "diff if gift latest test"
	const secret = "synthetic-agent-password"
	const args = `{"seed":"test","token":"if"}`
	var calls atomic.Int32
	var marker atomic.Value
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		raw, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
			w.WriteHeader(500)
			return
		}
		req := gjson.ParseBytes(raw)
		call := req.Get("messages.1.tool_calls.0")
		if req.Get("messages.#").Int() != 4 || req.Get("messages.0.content").Str != source ||
			call.Get("function.name").Str != "run" || call.Get("function.arguments").Str != args ||
			call.Get("id").Str != "first" || req.Get("messages.2.tool_call_id").Str != "first" ||
			req.Get("messages.2.content").Str != result || req.Get("tools.0.function.name").Str != "run" {
			t.Error("gateway changed development history or tool arguments")
		}
		line := req.Get("messages.3.content").Str
		tag := strings.TrimSuffix(strings.TrimPrefix(line, `const password="`), `";`)
		if line != `const password="`+tag+`";` || !strings.HasPrefix(tag, privacy.Prefix) || bytes.Contains(raw, []byte(secret)) {
			t.Error("password not masked at dispatch")
		}
		marker.Store(tag)
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"choices":[{"message":{"role":"assistant","content":%q,"tool_calls":[{"id":"second","type":"function","function":{"name":"run","arguments":%q}}]}}],"usage":{"total_tokens":3}}`, tag, `{"password":"`+tag+`"}`)
	}))
	defer up.Close()
	setupPrivacy(t, up.URL)
	if err := models.DB.Model(&models.ModelWithProvider{}).Where("id=1").Update("tool_call", true).Error; err != nil {
		t.Fatal(err)
	}
	cfg := privacy.Default()
	cfg.Policies[0].Mode = "enforce"
	publish(t, cfg)
	body := fmt.Sprintf(`{"model":"m-test","messages":[
		{"role":"user","content":%q},
		{"role":"assistant","tool_calls":[{"id":"first","type":"function","function":{"name":"run","arguments":%q}}]},
		{"role":"tool","tool_call_id":"first","content":%q},
		{"role":"user","content":"const password=\"%s\";"}],
		"tools":[{"type":"function","function":{"name":"run","parameters":{"type":"object"}}}]}`, source, args, result, secret)
	w := gatewayRequest(ChatCompletionsHandler, body)
	msg := gjson.Get(w.Body.String(), "choices.0.message")
	if w.Code != 200 || calls.Load() != 1 || msg.Get("content").Str != secret {
		t.Fatalf("expected restored text after one dispatch: HTTP %d calls=%d", w.Code, calls.Load())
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
	var primaryCalls, backupCalls atomic.Int32
	var fail atomic.Bool
	server := func(backup bool) *httptest.Server {
		return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			raw, err := io.ReadAll(r.Body)
			if err != nil {
				t.Error(err)
			}
			content := gjson.GetBytes(raw, "messages.0.content")
			if backup {
				backupCalls.Add(1)
				if content.Get("0.image_url.url").Str != imageURL {
					t.Error("trusted route did not receive the image")
				}
				if fail.Load() {
					w.WriteHeader(502)
					return
				}
			} else {
				primaryCalls.Add(1)
				if content.Str != "ordinary text" || bytes.Contains(raw, []byte(imageURL)) {
					t.Error("unexpected payload on public route")
				}
			}
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"choices":[{"message":{"content":"ok"}}],"usage":{"total_tokens":3}}`)
		}))
	}
	primary, backup := server(false), server(true)
	defer primary.Close()
	defer backup.Close()
	cfg := setupPrivacy(t, primary.URL)
	db := models.DB
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	var main models.ModelWithProvider
	must(db.First(&main).Error)
	must(db.Model(&main).Update("image", true).Error)
	must(db.Model(&models.Model{}).Where("id=?", main.ModelID).Update("max_retry", 2).Error)
	alt := models.Provider{Name: "trusted", Type: consts.StyleOpenAI, Config: `{"base_url":"` + backup.URL + `","api_key":"testing"}`}
	must(db.Create(&alt).Error)
	link := models.ModelWithProvider{ModelID: main.ModelID, ProviderID: alt.ID, ProviderModel: "trusted-model", Weight: 1, Status: new(true), Image: new(true), Backup: new(true)}
	must(db.Create(&link).Error)
	cfg.Destinations = []privacy.Destination{{Provider: alt.ID, Protocol: alt.Type, BaseURL: backup.URL, Domain: "internal"}}
	cfg.Policies[0].AllowUnchecked = []string{"image"}
	cfg.Policies[0].UncheckedDomains = []string{"internal"}
	// A conditional policy normally postpones inspection until route selection.
	cfg.Policies = append(cfg.Policies, privacy.Policy{Name: "route", Mode: "enforce", Bind: privacy.Binding{Associations: []uint{link.ID}}, Secrets: true, AllowUnchecked: []string{"image"}})
	publish(t, cfg)
	router := gin.New()
	RegisterPrivacy(router.Group("/api"), true)
	for _, tc := range []struct {
		id     uint
		action string
	}{{0, "select_route"}, {main.ID, "unavailable"}, {link.ID, "trusted_only"}} {
		payload, err := json.Marshal(gin.H{"config": cfg, "document": true, "sample": image, "model": "m-test", "association_id": tc.id})
		must(err)
		w := httptest.NewRecorder()
		router.ServeHTTP(w, httptest.NewRequest("POST", "/api/privacy/preview", bytes.NewReader(payload)))
		data := gjson.Get(w.Body.String(), "data")
		if w.Code != 200 || data.Get("action").Str != tc.action || primaryCalls.Load() != 0 || backupCalls.Load() != 0 {
			t.Fatalf("preview route=%d HTTP %d action=%s calls=%d/%d", tc.id, w.Code, data.Get("action"), primaryCalls.Load(), backupCalls.Load())
		}
		if tc.id == 0 && (data.Get("eligible.#").Int() != 1 || data.Get("eligible.0").Uint() != uint64(link.ID)) {
			t.Fatalf("preflight must select only the trusted backup: %s", data.Get("eligible"))
		}
	}
	check := func(input string, status int, primary, backup int32) {
		t.Helper()
		w := gatewayRequest(ChatCompletionsHandler, input)
		if w.Code != status || primaryCalls.Load() != primary || backupCalls.Load() != backup {
			t.Fatalf("HTTP %d calls=%d/%d; want %d %d/%d", w.Code, primaryCalls.Load(), backupCalls.Load(), status, primary, backup)
		}
	}
	check(text, 200, 1, 0)
	check(image, 200, 1, 1)
	fail.Store(true)
	check(image, 503, 1, 2)
	must(db.Model(&link).Update("status", false).Error)
	service.InvalidateModelRouteCache()
	check(image, 503, 1, 2)
}

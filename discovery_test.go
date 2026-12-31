package main

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/atopos31/llmio/consts"
	"github.com/atopos31/llmio/internal/testdb"
	"github.com/atopos31/llmio/models"
	"github.com/atopos31/llmio/providers"
	"github.com/atopos31/llmio/service"
	"github.com/atopos31/llmio/service/modelmeta"
	"github.com/tidwall/gjson"
)

func discoveryOK(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// Run through the real gateway router, including its API-key middleware and SPA fallback.
func discoveryFixture(t *testing.T) func(path, key string, code int) gjson.Result {
	t.Helper()
	db := testdb.Guarded(t, t.TempDir()+"/gateway.db"+testdb.Disposable)
	t.Cleanup(service.InvalidateAuthKeyCache)
	testdb.Use(t, db, &models.Model{}, &models.ModelWithProvider{}, &models.Provider{}, &models.AuthKey{}, &models.Config{})
	add := func(row any) {
		t.Helper()
		discoveryOK(t, db.Create(row).Error)
	}
	add(&models.AuthKey{Key: "limited", Status: new(true), Models: []string{"org/chat"}})
	add(&models.AuthKey{Key: "empty", Status: new(true)})
	add(&models.Model{Name: "org/chat", Remark: "private-note", DisplayOrder: 2, Discovery: &models.ModelDiscovery{
		DisplayName: "Chat", Description: "Public", ContextLimit: 64000, OutputLimit: 8192,
		Reasoning: new(true), InputPrice: new(2.5), OutputPrice: new(7.0), CacheReadPrice: new(0.0),
	}})
	add(&models.Model{Name: "other", DisplayOrder: 1})
	add(&models.Model{Name: "off"})
	add(&models.Model{Name: "responses"})
	add(&models.Model{Name: "removed"})
	for _, style := range []string{consts.StyleOpenAI, consts.StyleAnthropic, consts.StyleGemini, consts.StyleOpenAIRes} {
		add(&models.Provider{Name: "private-" + style, Type: style, Config: `{"api_key":"private-secret"}`})
	}
	link := func(mid, pid uint, enabled, tools, vision, structured bool) {
		add(&models.ModelWithProvider{
			ModelID: mid, ProviderID: pid, ProviderModel: "private-upstream", InputPrice: new(987654.0),
			Status: new(enabled), Weight: 1, ToolCall: new(tools), Image: new(vision), StructuredOutput: new(structured),
		})
	}
	link(1, 1, true, true, false, true)
	link(1, 2, true, true, true, true)
	link(1, 3, true, false, false, false)
	link(1, 4, true, false, false, false)
	link(2, 2, true, true, false, false)
	link(2, 3, true, false, false, false)
	link(2, 1, false, true, true, true)
	link(3, 1, false, true, true, true)
	link(4, 4, true, false, true, false)
	link(5, 1, true, true, true, true)
	discoveryOK(t, db.Delete(&models.Model{}, 5).Error)

	router := newRouter("admin")
	return func(path, key string, code int) gjson.Result {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, path, nil)
		if key != "" {
			switch {
			case strings.HasPrefix(path, "/anthropic"):
				req.Header.Set("x-api-key", key)
			case strings.HasPrefix(path, "/gemini"):
				req.Header.Set("x-goog-api-key", key)
			default:
				req.Header.Set("Authorization", "Bearer "+key)
			}
		}
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		body := w.Body.String()
		if w.Code != code || !gjson.Valid(body) || strings.Contains(body, "private-") || strings.Contains(body, "987654") {
			t.Fatalf("GET %s: %d %s", path, w.Code, body)
		}
		if code == 200 && !strings.Contains(w.Header().Get("Cache-Control"), "no-store") {
			t.Errorf("%s: authenticated discovery must not be cached", path)
		}
		return gjson.Parse(body)
	}
}

func TestGatewayOpenCodeDiscovery(t *testing.T) {
	get := discoveryFixture(t)
	for _, prefix := range []string{"/v1", "/openai/v1"} {
		for _, mode := range []string{"chat", "responses"} {
			path := prefix + "/discovery/" + mode + "/model/info"
			get(path, "", 401)
			get(path, "unknown-key", 401)
			if got := get(path, "empty", 200).Get("data").Raw; got != "[]" {
				t.Fatalf("empty key got %s", got)
			}
			list := get(path, "limited", 200).Get("data").Array()
			if len(list) != 1 || list[0].Get("model_name").String() != "org/chat" {
				t.Fatalf("%s: wrong inventory %v", path, list)
			}
			info := list[0].Get("model_info")
			if info.Get("mode").String() != mode || info.Get("supported_endpoints.#").Int() != 1 ||
				info.Get("reasoning_effort_levels").Raw != "[]" || info.Get("supports_function_calling").Bool() != (mode == "chat") {
				t.Fatalf("%s: wrong adapter metadata %s", path, info)
			}
		}
	}
}

func TestGatewayOpenCodeDiscoveryNative(t *testing.T) {
	get := discoveryFixture(t)
	discoveryOK(t, models.DB.Create(&models.AuthKey{Key: "all", Status: new(true), AllowAll: new(true)}).Error)
	chat := models.Model{Name: "chat-only"}
	discoveryOK(t, models.DB.Create(&chat).Error)
	discoveryOK(t, models.DB.Create(&models.ModelWithProvider{ModelID: chat.ID, ProviderID: 1, ProviderModel: "private-chat", Weight: 1, Status: new(true)}).Error)
	for _, tc := range []struct{ path, mode, endpoint, names string }{
		{"/v1/discovery/chat/model/info", "chat", "/v1/chat/completions", `["org/chat","other","chat-only"]`},
		{"/openai/v1/discovery/chat/native/model/info", "chat", "/v1/chat/completions", `["org/chat","chat-only"]`},
		{"/v1/discovery/responses/native/model/info", "responses", "/v1/responses", `["org/chat","responses"]`},
		{"/anthropic/v1/discovery/model/info", "chat", "/v1/messages", `["org/chat","other","chat-only"]`},
		{"/anthropic/v1/discovery/native/model/info", "chat", "/v1/messages", `["org/chat","other"]`},
	} {
		get(tc.path, "", 401)
		if got := get(tc.path, "empty", 200).Get("data").Raw; got != "[]" {
			t.Errorf("%s: empty key saw %s", tc.path, got)
		}
		if got := get(tc.path+"?endpoints=responses&native=0", "all", 200).Get("data.#.model_name").Raw; got != tc.names {
			t.Errorf("%s: got %s, want %s", tc.path, got, tc.names)
		}
		data := get(tc.path, "limited", 200).Get("data")
		info := data.Get("0.model_info")
		if data.Get("#.model_name").Raw != `["org/chat"]` || info.Get("mode").Str != tc.mode ||
			info.Get("supported_endpoints").Raw != `["`+tc.endpoint+`"]` || info.Get("reasoning_effort_levels").Raw != `[]` {
			t.Errorf("%s: unexpected deployment %s", tc.path, data)
		}
		if tc.endpoint == "/v1/messages" && (!info.Get("supports_function_calling").Bool() || !info.Get("supports_vision").Bool() ||
			info.Get("max_input_tokens").Int() != 64000 || info.Get("max_output_tokens").Int() != 8192 ||
			!info.Get("supports_reasoning").Bool() || info.Get("cache_read_input_token_cost").Raw != "0") {
			t.Errorf("%s: incomplete Anthropic capabilities %s", tc.path, info)
		}
		if tc.path == "/openai/v1/discovery/chat/native/model/info" && info.Get("supports_vision").Bool() {
			t.Error("native Chat borrowed vision from Anthropic")
		}
	}
}

func TestGatewayDiscoveryFormats(t *testing.T) {
	get := discoveryFixture(t)
	for _, tc := range []struct {
		path, item string
		want       map[string]string
	}{
		{"/v1/models", "data.0", map[string]string{
			"id": "org/chat", "object": "model", "owned_by": "llmio", "name": "Chat",
			"context_length": "64000", "top_provider.max_completion_tokens": "8192",
			"architecture.modality": "text+image->text", "architecture.input_modalities.1": "image",
			`supported_parameters.#(=="tools")`: "tools", `supported_parameters.#(=="reasoning")`: "reasoning",
			`supported_parameters.#(=="structured_outputs")`: "structured_outputs",
			"pricing.prompt": "0.0000025", "pricing.input_cache_read": "0", "endpoints.1": "/v1/responses",
		}},
		{"/anthropic/v1/models?limit=1000", "data.0", map[string]string{
			"id": "org/chat", "display_name": "Chat", "description": "Public", "type": "model",
			"max_input_tokens": "64000", "max_tokens": "8192", "capabilities.image_input.supported": "true",
			"capabilities.structured_outputs.supported": "true", "capabilities.thinking.supported": "true",
		}},
		{"/gemini/v1beta/models", "models.0", map[string]string{
			"name": "models/org/chat", "displayName": "Chat", "inputTokenLimit": "64000",
			"outputTokenLimit": "8192", "supportedGenerationMethods.1": "streamGenerateContent", "thinking": "true",
		}},
		{"/v1/model/info", "data.0", map[string]string{
			"model_name": "org/chat", "litellm_params.model": "org/chat", "model_info.mode": "chat",
			"model_info.supports_function_calling": "true", "model_info.supports_vision": "true",
			"model_info.supports_response_schema": "true", "model_info.supports_reasoning": "true",
			"model_info.max_input_tokens": "64000", "model_info.max_output_tokens": "8192",
			"model_info.output_cost_per_token": "0.000007", "model_info.cache_read_input_token_cost": "0",
		}},
	} {
		item := get(tc.path, "limited", 200).Get(tc.item)
		for k, v := range tc.want {
			if item.Get(k).String() != v {
				t.Errorf("%s: want %s=%s in %s", tc.path, k, v, item)
			}
		}
		if tc.path != "/v1/model/info" {
			path, _, _ := strings.Cut(tc.path, "?")
			if get(path+"/org/chat", "limited", 200).Raw != item.Raw {
				t.Errorf("%s: list and detail differ", path)
			}
		}
	}
	item := get("/v1/models/org%2Fchat", "limited", 200)
	for _, path := range []string{"/api/v1/model/org/chat", "/openai/v1/model/org/chat", "/v1/model/org/chat"} {
		if get(path, "limited", 200).Get("data").Raw != item.Raw {
			t.Errorf("%s: inconsistent single-model response", path)
		}
	}
	if item.Get("pricing.prompt").Type != gjson.String || get("/openai/v1/model/info?model=org/chat", "limited", 200).Get("data.0.model_info.input_cost_per_token").Type != gjson.Number {
		t.Fatal("wrong price types")
	}
}

func TestGatewayDiscoveryLegacyClients(t *testing.T) {
	discoveryFixture(t)
	server := httptest.NewServer(newRouter("admin"))
	defer server.Close()
	for _, tc := range []struct {
		client providers.Provider
		id     string
	}{
		{&providers.OpenAI{BaseURL: server.URL + "/v1", APIKey: "limited"}, "org/chat"},
		{&providers.OpenAIRes{BaseURL: server.URL + "/openai/v1", APIKey: "limited"}, "org/chat"},
		{&providers.Anthropic{BaseURL: server.URL + "/anthropic/v1", APIKey: "limited"}, "org/chat"},
		{&providers.Gemini{BaseURL: server.URL + "/gemini/v1beta", APIKey: "limited"}, "models/org/chat"},
	} {
		list, err := tc.client.Models(t.Context())
		if err != nil || len(list) != 1 || list[0].ID != tc.id {
			t.Errorf("%T: %v, %v", tc.client, list, err)
		}
	}
}

func TestGatewayDiscoveryScope(t *testing.T) {
	get := discoveryFixture(t)
	for _, path := range []string{"/v1/models", "/openai/v1/models", "/api/v1/models", "/v1/model/info", "/openai/v1/model/info", "/anthropic/v1/models", "/gemini/v1beta/models"} {
		get(path, "", 401)
		result := get(path, "limited", 200)
		key := "data"
		if strings.Contains(path, "gemini") {
			key = "models"
		}
		if result.Get(key+".#").Int() != 1 || strings.Contains(result.Raw, "other") || get(path, "empty", 200).Get(key).Raw != "[]" {
			t.Errorf("scope leak: %s: %s", path, result)
		}
	}
	for _, path := range []string{"/v1/models/other", "/api/v1/model/other", "/anthropic/v1/models/other", "/gemini/v1beta/models/other", "/v1/model/info?model=other"} {
		if get(path, "limited", 404).Raw != get(strings.Replace(path, "other", "missing", 1), "limited", 404).Raw {
			t.Errorf("%s: unauthorized model is distinguishable", path)
		}
	}
	all := get("/v1/models", "admin", 200)
	if all.Get("data.#").Int() != 3 || all.Get("data.1.id").Str != "other" || all.Get("data.2.id").Str != "responses" {
		t.Fatalf("unexpected visible models: %s", all)
	}
	other := all.Get("data.1")
	if other.Get("pricing").Exists() || other.Get("context_length").Exists() || other.Get("architecture.modality").Str != "text->text" || other.Get("supported_parameters.#").Int() != 2 {
		t.Fatalf("disabled/other protocol leaked or invented metadata: %s", other)
	}
	if get("/v1/model/info?model=responses", "admin", 200).Get("data.0.model_info.mode").Str != "responses" {
		t.Error("Responses-only model advertised as chat")
	}
	get("/anthropic/v1/models/responses", "admin", 404)
	get("/gemini/v1beta/models/responses", "admin", 404)
	get("/v1/models/off", "admin", 404)
	get("/api/models", "limited", 401)
	get("/v1/models/org/chat", "", 401)
	get("/api/v1/model/org/chat", "", 401)
	get("/openai/v1/model/org/chat", "", 401)
	get("/gemini/v1beta/models/org/chat", "", 401)
	get("/anthropic/v1/models/org/chat", "", 401)
}

func TestGatewayDiscoveryPaging(t *testing.T) {
	get := discoveryFixture(t)
	a := get("/anthropic/v1/models?limit=1", "admin", 200)
	if !a.Get("has_more").Bool() || a.Get("first_id").Str != "org/chat" || a.Get("last_id").Str != "org/chat" {
		t.Fatal(a)
	}
	for _, path := range []string{"/anthropic/v1/models?after_id=org%2Fchat", "/v1/models?limit=1&after=org%2Fchat"} {
		if get(path, "admin", 200).Get("data.0.id").Str != "other" {
			t.Error(path)
		}
	}
	g := get("/gemini/v1beta/models?pageSize=1", "admin", 200)
	token := g.Get("nextPageToken").Str
	next := get("/gemini/v1beta/models?pageSize=1&pageToken="+url.QueryEscape(token), "admin", 200)
	if token == "" || next.Get("models.0.name").Str != "models/other" || next.Get("nextPageToken").Exists() {
		t.Fatalf("bad pages: %s %s", g, next)
	}
	get("/gemini/v1beta/models?pageToken=!!", "admin", 400)
	if prev := get("/anthropic/v1/models?limit=1&before_id=other", "admin", 200); prev.Get("first_id").Str != "org/chat" || prev.Get("has_more").Bool() {
		t.Fatalf("wrong previous page: %s", prev)
	}
	get("/anthropic/v1/models?after_id=other&before_id=org/chat", "admin", 400)
	get("/anthropic/v1/models?limit=-1", "admin", 400)
	get("/v1/models?after=other", "limited", 400)
}

func TestGatewayDiscoveryLogicalIdentity(t *testing.T) {
	get := discoveryFixture(t)
	// A rename can leave duplicate names. Routing uses First by name, not the
	// highest display order, and an empty name cannot be used for inference.
	for _, name := range []string{"org/chat", "", "off"} {
		m := models.Model{Name: name, DisplayOrder: 10, Discovery: &models.ModelDiscovery{DisplayName: "shadow"}}
		discoveryOK(t, models.DB.Create(&m).Error)
		discoveryOK(t, models.DB.Create(&models.ModelWithProvider{ModelID: m.ID, ProviderID: 1, Status: new(true), Weight: 1}).Error)
	}
	if got := get("/v1/models", "admin", 200); got.Get("data.#").Int() != 3 || got.Get("data.0.name").Str != "Chat" {
		t.Fatalf("non-routable identities in catalog: %s", got)
	}
	if got := get("/v1/models?limit=1&after=org%2Fchat", "admin", 200); got.Get("first_id").Str != "other" {
		t.Fatalf("cursor did not skip duplicate model: %s", got)
	}
	get("/v1/models/off", "admin", 404)
}

func TestGatewayDiscoveryConfigChanges(t *testing.T) {
	get := discoveryFixture(t)
	router := newRouter("admin")
	update := func(discovery string) {
		t.Helper()
		body := `{"name":"org/chat","max_retry":3,"time_out":60,"discovery":` + discovery + `}`
		req := httptest.NewRequest(http.MethodPut, "/api/models/1", strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer admin")
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		if w.Code != 200 || gjson.Get(w.Body.String(), "code").Int() != 200 {
			t.Fatal(w.Body.String())
		}
	}
	update(`{"reasoning_efforts":["high","xhigh"],"default_reasoning_effort":"xhigh","supports_pdf_input":true}`)
	edited := get("/v1/model/info", "limited", 200).Get("data.0.model_info")
	if edited.Get("reasoning_efforts").Raw != `["high","xhigh"]` || edited.Get("default_reasoning_effort").Str != "xhigh" ||
		!edited.Get("supports_reasoning").Bool() || !edited.Get("supports_pdf_input").Bool() {
		t.Fatal(edited)
	}
	update(`{"reasoning":false,"input_price":0}`)
	info := get("/v1/model/info", "limited", 200).Get("data.0.model_info")
	if info.Get("supports_reasoning").Raw != "false" || info.Get("input_cost_per_token").Raw != "0" ||
		info.Get("output_cost_per_token").Exists() || info.Get("reasoning_efforts").Exists() || info.Get("supports_pdf_input").Exists() {
		t.Fatal(info)
	}
	update(`{}`)
	if info := get("/v1/models/org/chat", "limited", 200); info.Get("pricing").Exists() || info.Get("name").Str != "org/chat" {
		t.Fatal(info)
	}
	discoveryOK(t, models.DB.Delete(&models.Provider{}, 2).Error)
	// The remaining Responses route must not add vision to Chat.
	discoveryOK(t, models.DB.Model(&models.ModelWithProvider{}).Where("provider_id = ?", 4).Update("image", true).Error)
	if info := get("/v1/models/org/chat", "limited", 200); info.Get("architecture.modality").Str != "text->text" {
		t.Fatal(info)
	}
	discoveryOK(t, models.DB.Where("provider_id = ?", 1).Delete(&models.ModelWithProvider{}).Error)
	get("/anthropic/v1/models/org/chat", "limited", 404)
	if info := get("/v1/models/org/chat", "limited", 200); info.Get("architecture.modality").Str != "text+image->text" {
		t.Fatal(info)
	}
}

func TestGatewayDiscoveryNonPositiveWeights(t *testing.T) {
	get := discoveryFixture(t)
	for _, route := range []struct {
		model, provider uint
		weight          int
		backup          bool
	}{
		{1, 1, 1, true},
		{1, 2, 0, false},
		{1, 4, -1, true},
		{2, 2, -1, false},
		{4, 4, 0, true},
	} {
		result := models.DB.Model(&models.ModelWithProvider{}).
			Where("model_id = ? AND provider_id = ?", route.model, route.provider).
			Updates(map[string]any{"weight": route.weight, "backup": route.backup})
		if result.Error != nil || result.RowsAffected != 1 {
			t.Fatalf("update route %+v: rows=%d err=%v", route, result.RowsAffected, result.Error)
		}
	}
	if ids := get("/v1/models", "admin", 200).Get("data.#.id"); ids.Raw != `["org/chat"]` {
		t.Errorf("unexpected OpenAI catalog: %s", ids)
	}
	info := get("/v1/model/info", "limited", 200).Get("data.0.model_info")
	if !info.Get("supports_function_calling").Bool() || info.Get("supports_vision").Bool() ||
		info.Get("supported_endpoints").Raw != `["/v1/chat/completions"]` {
		t.Errorf("capabilities should come only from the positive-weight Chat backup: %s", info)
	}
	if got := get("/v1/discovery/responses/model/info", "admin", 200).Get("data"); got.Raw != `[]` {
		t.Errorf("invalid Responses routes still visible: %s", got)
	}
	get("/v1/models/other", "admin", 404)
	get("/v1/models/responses", "admin", 404)
}

func TestGatewayDiscoveryRouteCapabilities(t *testing.T) {
	get := discoveryFixture(t)
	// Legacy associations can have NULL capability columns.
	discoveryOK(t, models.DB.Create(&models.ModelWithProvider{ModelID: 3, ProviderID: 1, Status: new(true), Weight: 1}).Error)
	if m := get("/v1/models/off", "admin", 200); m.Get("supported_parameters").Raw != "[]" {
		t.Fatal(m)
	}
	// A offers only tools; B only images. No route can honor both.
	discoveryOK(t, models.DB.Model(&models.ModelWithProvider{}).Where("provider_id = 2").Update("tool_call", false).Error)
	discoveryOK(t, models.DB.Model(&models.ModelWithProvider{}).Where("provider_id = 1").
		Updates(map[string]any{"image": false, "structured_output": false}).Error)
	info := get("/v1/model/info", "limited", 200).Get("data.0.model_info")
	if !info.Get("supports_function_calling").Bool() || info.Get("supports_vision").Bool() {
		t.Fatalf("incompatible capabilities combined: %s", info)
	}
	if !get("/anthropic/v1/models/org/chat", "limited", 200).Get("capabilities.structured_outputs.supported").Bool() {
		t.Fatal("direct Anthropic route was ignored")
	}
	if m := get("/v1/models/org/chat?endpoints=/v1/responses", "limited", 200); m.Get("architecture.modality").Str != "text->text" || m.Get("supported_parameters.#(==\"tools\")").Exists() {
		t.Fatal(m)
	}
}

func enableDiscoveryCatalog(t *testing.T, policy string) {
	t.Helper()
	t.Setenv("LLMIO_DISCOVERY_AUTO", "true")
	discoveryOK(t, models.DB.Create(&models.Config{Key: models.KeyModelAutofillPolicy, Value: policy}).Error)
	discoveryOK(t, models.DB.Model(&models.Model{}).Where("id = 1").Update("discovery", nil).Error)
}

func seedDiscoveryCatalog(t *testing.T, entries []modelmeta.Entry) {
	t.Helper()
	manager := modelmeta.Default()
	manager.SetCatalog(modelmeta.NewCatalog(modelmeta.SourceModelsDev, time.Now(), entries, nil))
	t.Cleanup(func() { manager.Invalidate(modelmeta.SourceModelsDev) })
}

func TestGatewayDiscoveryCatalog(t *testing.T) {
	get := discoveryFixture(t)
	enableDiscoveryCatalog(t, `{"enabled":true,"sources":["models.dev","litellm"]}`)
	db := models.DB
	discoveryOK(t, db.Model(&models.Provider{}).Where("id IN (1,2)").Updates(map[string]any{
		"type": consts.StyleOpenAI, "config": `{"base_url":"https://api.openai.com/v1","api_key":"private-secret"}`,
	}).Error)
	discoveryOK(t, db.Model(&models.ModelWithProvider{}).Where("model_id = 1 AND provider_id = 2").
		Updates(map[string]any{"provider_model": "private-backup", "backup": true}).Error)
	// Cold cache: no made-up context length. Discovery must not fetch on demand.
	if m := get("/v1/model/info", "limited", 200); m.Get("data.0.model_info.max_input_tokens").Exists() {
		t.Fatal(m)
	}
	seedDiscoveryCatalog(t, []modelmeta.Entry{
		{Provider: "openai", Model: "private-upstream", ContextLimit: 128000, OutputLimit: 8192, Reasoning: new(true), PDF: new(true),
			ReasoningEfforts: []string{"low", "medium", "high"}, DefaultReasoningEffort: "medium", InputPrice: new(987654.0)},
		{Provider: "openai", Model: "private-backup", ContextLimit: 64000, OutputLimit: 16000, Reasoning: new(true), PDF: new(true),
			ReasoningEfforts: []string{"medium", "high", "private-untrusted"}, DefaultReasoningEffort: "medium"},
	})
	m := get("/v1/model/info", "limited", 200).Get("data.0.model_info")
	if m.Get("max_input_tokens").Int() != 64000 || m.Get("max_output_tokens").Int() != 8192 || !m.Get("supports_pdf_input").Bool() ||
		!m.Get("supports_reasoning").Bool() || m.Get("default_reasoning_effort").Str != "medium" || m.Get("reasoning_efforts").Raw != `["medium","high"]` ||
		m.Get("input_cost_per_token").Exists() {
		t.Fatalf("expected conservative automatic metadata: %s", m)
	}
	router := get("/v1/models/org/chat", "limited", 200)
	if router.Get("reasoning.supported_efforts").Raw != `["medium","high"]` || router.Get("reasoning.default_effort").Str != "medium" ||
		router.Get("architecture.input_modalities.2").Str != "file" || router.Get("pricing").Exists() {
		t.Fatal(router)
	}
	// A protocol bridge does not guarantee reasoning or PDF support.
	ant := get("/anthropic/v1/models/org/chat", "limited", 200)
	if ant.Get("max_input_tokens").Int() != 64000 || ant.Get("capabilities.thinking").Exists() || ant.Get("capabilities.pdf_input").Exists() {
		t.Fatal(ant)
	}
	discoveryOK(t, db.Model(&models.Model{}).Where("id = 1").
		Update("discovery", `{"context_limit":32000,"supports_pdf_input":false,"reasoning":false,"input_price":0}`).Error)
	info := get("/v1/model/info", "limited", 200).Get("data.0.model_info")
	if info.Get("max_input_tokens").Int() != 32000 || info.Get("max_output_tokens").Int() != 8192 ||
		info.Get("supports_pdf_input").Raw != "false" || info.Get("supports_reasoning").Raw != "false" ||
		info.Get("reasoning_efforts").Exists() || info.Get("input_cost_per_token").Raw != "0" {
		t.Fatalf("admin overrides: %s", info)
	}
	discoveryOK(t, db.Model(&models.ModelWithProvider{}).Where("model_id=1 AND provider_id=2").Update("provider_model", "unknown").Error)
	if m := get("/v1/models/org/chat", "limited", 200); m.Get("top_provider.max_completion_tokens").Exists() {
		t.Fatalf("unknown backup over-promised: %s", m)
	}
	discoveryOK(t, db.Model(&models.ModelWithProvider{}).Where("model_id=1 AND provider_id=2").Update("status", false).Error)
	if m := get("/v1/models/org/chat", "limited", 200); m.Get("top_provider.max_completion_tokens").Int() != 8192 {
		t.Fatalf("disabled unknown backup counted: %s", m)
	}
	t.Setenv("LLMIO_DISCOVERY_AUTO", "false")
	if m := get("/v1/models/org/chat", "limited", 200); m.Get("top_provider.max_completion_tokens").Exists() || m.Get("context_length").Int() != 32000 {
		t.Fatal(m)
	}
}

func TestGatewayDiscoveryMixedResponsesPool(t *testing.T) {
	get := discoveryFixture(t)
	t.Cleanup(service.InvalidateModelRouteCache)
	enableDiscoveryCatalog(t, `{"enabled":true,"sources":["models.dev"]}`)
	db := models.DB
	discoveryOK(t, db.Model(&models.Provider{}).Where("id IN (1,2,4)").Update("config", `{"base_url":"https://api.openai.com/v1"}`).Error)
	discoveryOK(t, db.Model(&models.ModelWithProvider{}).Where("model_id=1 AND provider_id=4").Update("provider_model", "private-responses").Error)
	seedDiscoveryCatalog(t, []modelmeta.Entry{
		{Provider: "openai", Model: "private-upstream", ContextLimit: 64000, OutputLimit: 8000, Reasoning: new(true), PDF: new(true)},
		{Provider: "openai", Model: "private-responses", ContextLimit: 16000, OutputLimit: 2000},
	})
	for _, tc := range []struct {
		name                                                 string
		prefer, direct, bridge, responsesImage, imageRequest bool
		wantChatProvider                                     uint
	}{
		{"prefer direct", true, true, false, false, false, 1},
		{"mixed by weight", false, true, false, false, false, 1},
		{"bridge without direct", true, false, true, false, false, 2},
		{"image filters direct before preference", true, true, true, true, true, 2},
		{"no Chat image route", true, true, false, true, true, 0},
	} {
		t.Log(tc.name)
		discoveryOK(t, db.Model(&models.ModelWithProvider{}).Where("model_id=1 AND provider_id=4").Update("image", tc.responsesImage).Error)
		discoveryOK(t, db.Model(&models.Model{}).Where("id=1").Update("prefer_direct", tc.prefer).Error)
		for id, enabled := range map[int]bool{1: tc.direct, 2: tc.bridge} {
			discoveryOK(t, db.Model(&models.ModelWithProvider{}).Where("model_id=1 AND provider_id=?", id).Update("status", enabled).Error)
		}
		service.InvalidateModelRouteCache()
		body := `{"model":"org/chat","messages":[]}`
		if tc.imageRequest {
			body = `{"model":"org/chat","messages":[{"role":"user","content":[{"type":"image_url","image_url":{"url":"https://example.org/pic"}}]}]}`
		}
		before, err := service.BeforerOpenAI([]byte(body))
		discoveryOK(t, err)
		pool, err := service.ProvidersWithMetaBymodelsName(t.Context(), consts.StyleOpenAI, *before)
		discoveryOK(t, err)
		if tc.wantChatProvider == 0 {
			if len(pool.ProviderMap)+len(pool.WeightItems)+len(pool.BackupWeightItems) != 0 {
				t.Fatal("Responses-only image route entered the Chat pool")
			}
		} else if _, ok := pool.ProviderMap[tc.wantChatProvider]; !ok || len(pool.ProviderMap) != 1 {
			t.Fatalf("expected only Chat-compatible provider %d", tc.wantChatProvider)
		}
		m := get("/v1/model/info?endpoints=/v1/chat/completions", "limited", 200).Get("data.0.model_info")
		if m.Get("max_input_tokens").Int() != 64000 || m.Get("max_output_tokens").Int() != 8000 ||
			m.Get("supports_vision").Bool() != tc.bridge || m.Get("supports_reasoning").Bool() == tc.bridge || m.Get("supports_pdf_input").Bool() == tc.bridge {
			t.Fatalf("unexpected Chat capabilities: %s", m)
		}
		res := get("/v1/model/info?endpoints=/v1/responses", "limited", 200).Get("data.0.model_info")
		if res.Get("max_input_tokens").Int() != 16000 || res.Get("max_output_tokens").Int() != 2000 ||
			res.Get("supports_vision").Bool() != tc.responsesImage || res.Get("supports_reasoning").Bool() || res.Get("supports_pdf_input").Bool() {
			t.Fatalf("unexpected Responses capabilities: %s", res)
		}
	}
}

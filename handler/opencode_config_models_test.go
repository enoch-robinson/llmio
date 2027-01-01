package handler

import (
	"context"
	"encoding/json"
	"maps"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/atopos31/llmio/consts"
	"github.com/atopos31/llmio/models"
	"github.com/gin-gonic/gin"
)

func TestOpenCodeDiscoveryBoundToProtocolAndKey(t *testing.T) {
	setupOpenCodeModelsDB(t)
	for _, name := range []string{"chat", "responses", "hidden"} {
		style := consts.StyleOpenAIRes
		if name == "chat" {
			style = consts.StyleOpenAI
		}
		m := seedOpenCodeModel(t, name, 1)
		if err := models.DB.Model(&m).Update("discovery", `{"reasoning_efforts":["low","high"],"default_reasoning_effort":"high"}`).Error; err != nil {
			t.Fatal(err)
		}
		seedOpenCodeRoute(t, m.ID, seedOpenCodeProvider(t, name, style).ID, "internal-only", true)
	}
	for mode, style := range map[string]string{"chat": consts.StyleOpenAI, "responses": consts.StyleOpenAIRes} {
		ctx := context.WithValue(context.Background(), consts.ContextKeyAllowAllModel, false)
		ctx = context.WithValue(ctx, consts.ContextKeyAllowModels, []string{"chat", "responses"})
		req := httptest.NewRequestWithContext(ctx, "GET", "/?endpoints=responses", nil)
		w := callHandler(OpenCodeDiscovery(style, false), req)
		var result struct {
			Data []struct {
				Name string `json:"model_name"`
				Info struct {
					Mode   string   `json:"mode"`
					Levels []string `json:"reasoning_effort_levels"`
				} `json:"model_info"`
			} `json:"data"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil || len(result.Data) != 1 ||
			result.Data[0].Name != mode || result.Data[0].Info.Mode != mode ||
			!slices.Equal(result.Data[0].Info.Levels, []string{"low", "high"}) ||
			strings.Contains(w.Body.String(), "internal-only") || w.Header().Get("Cache-Control") != "private, no-store" {
			t.Fatalf("%s: %s", mode, w.Body.String())
		}
	}
	key := seedOpenCodeAuthKey(t, "preview", "preview-secret", true, nil, false, []string{"chat", "responses"})
	req := httptest.NewRequest("GET", "/?details=1", nil)
	w := callHandler(GetOpenCodeModels, req, idParam(uintString(key.ID)))
	var preview struct {
		Metadata map[string]map[string]struct {
			Efforts []string `json:"efforts"`
			Tools   bool     `json:"tools"`
		} `json:"metadata"`
	}
	checkEnvelope(t, "OpenCode preview", w, 200, 200, &preview)
	if strings.Contains(w.Body.String(), "hidden") || strings.Contains(w.Body.String(), "secret") ||
		strings.Contains(w.Body.String(), "internal-only") {
		t.Fatalf("unsafe or invalid preview: %s", w.Body.String())
	}
	for _, mode := range []string{"chat", "responses"} {
		details := preview.Metadata[mode]
		if len(details) != 1 || !details[mode].Tools || !slices.Equal(details[mode].Efforts, []string{"low", "high"}) {
			t.Fatalf("wrong preview for %s: %s", mode, w.Body.String())
		}
	}
}

func TestGetOpenCodeModelsNativePreview(t *testing.T) {
	setupOpenCodeModelsDB(t)
	for _, style := range []string{consts.StyleOpenAI, consts.StyleAnthropic, consts.StyleOpenAIRes, consts.StyleGemini} {
		model := seedOpenCodeModel(t, style, 1)
		provider := seedOpenCodeProvider(t, style, style)
		seedOpenCodeRoute(t, model.ID, provider.ID, "private-id", true)
	}
	key := seedOpenCodeAuthKey(t, "preview", "preview-secret", true, nil, true, nil)
	req := httptest.NewRequest("GET", "/?details=1", nil)
	w := callHandler(GetOpenCodeModels, req, idParam(uintString(key.ID)))
	type catalog struct {
		Chat, Responses, Anthropic []string
		Metadata                   map[string]map[string]struct{ Tools bool }
	}
	var preview struct {
		catalog
		Native catalog
	}
	checkEnvelope(t, "OpenCode preview", w, 200, 200, &preview)
	both := []string{"openai", "anthropic"}
	if !slices.Equal(preview.Chat, both) || !slices.Equal(preview.Anthropic, both) ||
		!slices.Equal(preview.Native.Chat, []string{"openai"}) || !slices.Equal(preview.Native.Anthropic, []string{"anthropic"}) ||
		!slices.Equal(preview.Responses, []string{"openai-res"}) || !slices.Equal(preview.Native.Responses, preview.Responses) ||
		len(preview.Native.Metadata["anthropic"]) != 1 || preview.Native.Metadata["anthropic"]["anthropic"].Tools ||
		!preview.Native.Metadata["chat"]["openai"].Tools || strings.Contains(w.Body.String(), "private-id") {
		t.Fatalf("unexpected catalogs: %s", w.Body.String())
	}
}

func TestGetOpenCodeModelsRestrictedPreview(t *testing.T) {
	setupOpenCodeModelsDB(t)
	hidden := seedOpenCodeModel(t, "not-authorized", 3)
	disabled := seedOpenCodeModel(t, "no-live-route", 2)
	for _, style := range []string{consts.StyleOpenAI, consts.StyleAnthropic, consts.StyleOpenAIRes} {
		provider := seedOpenCodeProvider(t, style, style)
		visible := seedOpenCodeModel(t, style, 1)
		seedOpenCodeRoute(t, visible.ID, provider.ID, "private-id", true)
		seedOpenCodeRoute(t, hidden.ID, provider.ID, "private-id", true)
		seedOpenCodeRoute(t, disabled.ID, provider.ID, "private-id", false)
	}
	key := seedOpenCodeAuthKey(t, "device", "sk-preview-secret", true, nil, false, []string{
		consts.StyleOpenAIRes, consts.StyleAnthropic, consts.StyleOpenAI, disabled.Name,
	})
	id := uintString(key.ID)
	req := httptest.NewRequest("GET", "/api/models/opencode/"+id+"?details=1", nil)
	w := callHandler(GetOpenCodeModels, req, idParam(id))
	if w.Header().Get("Cache-Control") != "private, no-store" {
		t.Fatal("restricted preview must not be cached")
	}
	for _, forbidden := range []string{key.Key, hidden.Name, disabled.Name, "private-id", "upstream.example.com"} {
		if strings.Contains(w.Body.String(), forbidden) {
			t.Fatal("restricted preview exposed a credential, unavailable model or upstream detail")
		}
	}
	type catalog struct {
		Chat, Responses, Anthropic []string
		Metadata                   map[string]map[string]json.RawMessage
	}
	var preview struct {
		catalog
		Native catalog
	}
	checkEnvelope(t, "restricted preview", w, 200, 200, &preview)
	both := []string{"openai", "anthropic"}
	for _, tc := range []struct {
		name            string
		got             catalog
		chat, anthropic []string
	}{
		{"ordinary", preview.catalog, both, both},
		{"native", preview.Native, []string{"openai"}, []string{"anthropic"}},
	} {
		checkHandlerValue(t, tc.name+" chat", tc.got.Chat, tc.chat)
		checkHandlerValue(t, tc.name+" anthropic", tc.got.Anthropic, tc.anthropic)
		checkHandlerValue(t, tc.name+" responses", tc.got.Responses, []string{"openai-res"})
		checkHandlerValue(t, tc.name+" metadata protocols", len(tc.got.Metadata), 3)
		for mode, names := range map[string][]string{"chat": tc.got.Chat, "anthropic": tc.got.Anthropic, "responses": tc.got.Responses} {
			checkHandlerValue(t, tc.name+" metadata "+mode, slices.Sorted(maps.Keys(tc.got.Metadata[mode])), sortedNames(names))
		}
	}
}

type openCodeModels struct {
	Responses []string `json:"responses"`
	Chat      []string `json:"chat"`
}

func setupOpenCodeModelsDB(t *testing.T) {
	t.Helper()
	setupHandlerDB(t,
		&models.Provider{},
		&models.Model{},
		&models.ModelWithProvider{},
		&models.AuthKey{},
		&models.Config{},
	)
}

func seedOpenCodeProvider(t *testing.T, name, typ string) models.Provider {
	t.Helper()
	provider := models.Provider{
		Name:   name,
		Type:   typ,
		Config: `{"base_url":"https://upstream.example.com/v1"}`,
	}
	insertFixture(t, &provider)
	return provider
}

func seedOpenCodeModel(t *testing.T, name string, order int) models.Model {
	t.Helper()
	model := models.Model{
		Name:         name,
		MaxRetry:     1,
		TimeOut:      60,
		Strategy:     consts.BalancerDefault,
		DisplayOrder: order,
	}
	insertFixture(t, &model)
	return model
}

func seedOpenCodeRoute(t *testing.T, modelID, providerID uint, providerModel string, enabled bool) models.ModelWithProvider {
	t.Helper()
	route := models.ModelWithProvider{
		ModelID:       modelID,
		ProviderID:    providerID,
		ProviderModel: providerModel,
		Status:        new(enabled),
		Weight:        1,
		ToolCall:      new(true),
	}
	insertFixture(t, &route)
	return route
}

func requestCatalog(t *testing.T, id string, handler gin.HandlerFunc, code int, data any) string {
	t.Helper()
	req := httptest.NewRequest("GET", "/api/models/opencode/"+id, nil)
	w := callHandler(handler, req, idParam(id))
	if strings.Contains(w.Body.String(), "sk-") || w.Header().Get("Cache-Control") != "private, no-store" {
		t.Fatalf("catalog for id=%s: secret returned or unsafe Cache-Control %q", id, w.Header().Get("Cache-Control"))
	}
	return checkEnvelope(t, req.RequestURI, w, 200, code, data)
}

func sortedNames(values []string) []string {
	out := slices.Clone(values)
	slices.Sort(out)
	return out
}

func TestGetOpenCodeModelsUsesKeyAuthorizationAndProtocolDiscovery(t *testing.T) {
	setupOpenCodeModelsDB(t)

	openai := seedOpenCodeProvider(t, "chat", consts.StyleOpenAI)
	responses := seedOpenCodeProvider(t, "responses", consts.StyleOpenAIRes)
	chatgpt := seedOpenCodeProvider(t, "subscription", consts.StyleChatGPT)
	deletedProvider := seedOpenCodeProvider(t, "removed", consts.StyleOpenAI)
	if err := models.DB.Delete(&deletedProvider).Error; err != nil {
		t.Fatal(err)
	}

	chatOnly := seedOpenCodeModel(t, "chat-only", 20)
	responsesOnly := seedOpenCodeModel(t, "responses-only", 19)
	shared := seedOpenCodeModel(t, "shared", 18)
	disabled := seedOpenCodeModel(t, "disabled-assoc", 17)
	removed := seedOpenCodeModel(t, "deleted-assoc", 16)
	offboarded := seedOpenCodeModel(t, "deleted-provider", 15)
	mixed := seedOpenCodeModel(t, "mixed-subscription", 14)

	seedOpenCodeRoute(t, chatOnly.ID, openai.ID, "chat", true)
	seedOpenCodeRoute(t, responsesOnly.ID, responses.ID, "responses", true)
	seedOpenCodeRoute(t, shared.ID, openai.ID, "chat", true)
	seedOpenCodeRoute(t, shared.ID, responses.ID, "responses", true)
	seedOpenCodeRoute(t, disabled.ID, openai.ID, "chat", false)
	removedRoute := seedOpenCodeRoute(t, removed.ID, openai.ID, "chat", true)
	if err := models.DB.Delete(&removedRoute).Error; err != nil {
		t.Fatal(err)
	}
	seedOpenCodeRoute(t, offboarded.ID, deletedProvider.ID, "chat", true)
	seedOpenCodeRoute(t, mixed.ID, chatgpt.ID, "plan", true)
	seedOpenCodeRoute(t, mixed.ID, openai.ID, "chat", true)
	invalid := []models.ModelWithProvider{
		{ModelID: chatOnly.ID, ProviderID: responses.ID, Status: new(true), Weight: 0},
		{ModelID: responsesOnly.ID, ProviderID: openai.ID, Status: new(true), Weight: -1, Backup: new(true)},
	}
	insertFixture(t, &invalid)

	allowAll := seedOpenCodeAuthKey(t, "all-models", "sk-secret-allow-all", true, nil, true, nil)
	var allResp openCodeModels
	requestCatalog(t, uintString(allowAll.ID), GetOpenCodeModels, 200, &allResp)
	if got, want := sortedNames(allResp.Responses), []string{"responses-only", "shared"}; !slices.Equal(got, want) {
		t.Fatalf("responses models = %v, want %v", got, want)
	}
	if got, want := sortedNames(allResp.Chat), []string{"chat-only", "mixed-subscription", "shared"}; !slices.Equal(got, want) {
		t.Fatalf("chat models = %v, want %v", got, want)
	}

	restricted := seedOpenCodeAuthKey(t, "device", "sk-secret-device", true, nil, false, []string{
		"chat-only", "responses-only", "disabled-assoc", "deleted-assoc", "deleted-provider", "mixed-subscription",
	})
	var restrictedResp openCodeModels
	requestCatalog(t, uintString(restricted.ID), GetOpenCodeModels, 200, &restrictedResp)
	if got, want := sortedNames(restrictedResp.Responses), []string{"responses-only"}; !slices.Equal(got, want) {
		t.Fatalf("restricted responses models = %v, want %v", got, want)
	}
	if got, want := sortedNames(restrictedResp.Chat), []string{"chat-only", "mixed-subscription"}; !slices.Equal(got, want) {
		t.Fatalf("restricted chat models = %v, want %v", got, want)
	}

}

func TestGetOpenCodeModelsRejectsUnavailableKeys(t *testing.T) {
	setupOpenCodeModelsDB(t)
	openai := seedOpenCodeProvider(t, "chat", consts.StyleOpenAI)
	model := seedOpenCodeModel(t, "m", 10)
	seedOpenCodeRoute(t, model.ID, openai.ID, "m", true)

	expiredAt := time.Now().Add(-time.Hour)
	disabled := seedOpenCodeAuthKey(t, "disabled", "sk-disabled-secret", false, nil, true, nil)
	expired := seedOpenCodeAuthKey(t, "expired", "sk-expired-secret", true, &expiredAt, true, nil)

	cases := []struct {
		name    string
		id      string
		code    int
		wantMsg string
	}{
		{"disabled", uintString(disabled.ID), 400, "disabled"},
		{"expired", uintString(expired.ID), 400, "expired"},
		{"missing", "99999", 404, "not found"},
		{"invalid id", "abc", 400, "Invalid ID"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var quickstart, openCode openCodeModels
			quickMsg := requestCatalog(t, tc.id, GetQuickstartModels, tc.code, &quickstart)
			msg := requestCatalog(t, tc.id, GetOpenCodeModels, tc.code, &openCode)
			if quickMsg != msg || !strings.Contains(strings.ToLower(msg), strings.ToLower(tc.wantMsg)) {
				t.Fatalf("quickstart = %q, opencode = %q, want identical messages containing %q", quickMsg, msg, tc.wantMsg)
			}
		})
	}
}

func TestGetQuickstartModels(t *testing.T) {
	setupOpenCodeModelsDB(t)
	for i, style := range []string{consts.StyleOpenAI, consts.StyleOpenAIRes, consts.StyleAnthropic,
		consts.StyleGemini, consts.StyleOpenAIDecisions, consts.StyleChatGPT} {
		p := seedOpenCodeProvider(t, style, style)
		m := seedOpenCodeModel(t, style, 10-i)
		seedOpenCodeRoute(t, m.ID, p.ID, style, true)
	}
	all := seedOpenCodeAuthKey(t, "all", "sk-all", true, nil, true, nil)
	device := seedOpenCodeAuthKey(t, "device", "sk-device", true, nil, false, []string{consts.StyleOpenAI})
	for _, key := range []models.AuthKey{all, device} {
		var data map[string][]string
		requestCatalog(t, uintString(key.ID), GetQuickstartModels, 200, &data)
		checkHandlerValue(t, key.Name+" formats", len(data), 5)
		for format, want := range map[string][]string{
			"openai-completions": {consts.StyleOpenAI, consts.StyleAnthropic},
			"openai-responses":   {consts.StyleOpenAIRes},
			"openai-decisions":   {consts.StyleOpenAIDecisions},
			"anthropic-messages": {consts.StyleOpenAI, consts.StyleAnthropic},
			"google-generative":  {consts.StyleGemini},
		} {
			if key.ID == device.ID {
				want = slices.DeleteFunc(want, func(s string) bool { return s != consts.StyleOpenAI })
			}
			if got := data[format]; got == nil || !slices.Equal(got, want) {
				t.Errorf("%s %s: got %v, want %v", key.Name, format, got, want)
			}
		}
	}
}

func seedOpenCodeAuthKey(t *testing.T, name, key string, status bool, expiresAt *time.Time, allowAll bool, allowed []string) models.AuthKey {
	t.Helper()
	authKey := models.AuthKey{
		Name:      name,
		Key:       key,
		Status:    new(status),
		IOLog:     new(false),
		AllowAll:  new(allowAll),
		Models:    allowed,
		ExpiresAt: expiresAt,
	}
	insertFixture(t, &authKey)
	return authKey
}

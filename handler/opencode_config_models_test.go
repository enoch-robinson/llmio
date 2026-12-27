package handler

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/atopos31/llmio/consts"
	"github.com/atopos31/llmio/models"
	"github.com/gin-gonic/gin"
	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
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
	for _, mode := range []string{"chat", "responses"} {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		ctx := context.WithValue(context.Background(), consts.ContextKeyAllowAllModel, false)
		ctx = context.WithValue(ctx, consts.ContextKeyAllowModels, []string{"chat", "responses"})
		c.Request = httptest.NewRequestWithContext(ctx, "GET", "/?endpoints=responses", nil)
		OpenCodeDiscovery(mode == "responses")(c)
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
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Params = gin.Params{{Key: "id", Value: uintString(key.ID)}}
	c.Request = httptest.NewRequest("GET", "/?details=1", nil)
	GetOpenCodeModels(c)
	var preview struct {
		Data struct {
			Metadata map[string]map[string]struct {
				Efforts []string `json:"efforts"`
				Tools   bool     `json:"tools"`
			} `json:"metadata"`
		} `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &preview); err != nil ||
		strings.Contains(w.Body.String(), "hidden") || strings.Contains(w.Body.String(), "secret") ||
		strings.Contains(w.Body.String(), "internal-only") {
		t.Fatalf("unsafe or invalid preview: %s", w.Body.String())
	}
	for _, mode := range []string{"chat", "responses"} {
		details := preview.Data.Metadata[mode]
		if len(details) != 1 || !details[mode].Tools || !slices.Equal(details[mode].Efforts, []string{"low", "high"}) {
			t.Fatalf("wrong preview for %s: %s", mode, w.Body.String())
		}
	}
}

type openCodeModelsResponse struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
	Data    struct {
		Responses []string `json:"responses"`
		Chat      []string `json:"chat"`
	} `json:"data"`
}

func setupOpenCodeModelsDB(t *testing.T) {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(t.TempDir()+"/opencode-models.db"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(
		&models.Provider{},
		&models.Model{},
		&models.ModelWithProvider{},
		&models.AuthKey{},
		&models.Config{},
	); err != nil {
		t.Fatal(err)
	}
	prev := models.DB
	models.DB = db
	t.Cleanup(func() {
		models.DB = prev
		sqlDB, err := db.DB()
		if err == nil {
			sqlDB.Close()
		}
	})
}

func seedOpenCodeProvider(t *testing.T, name, typ string) models.Provider {
	t.Helper()
	provider := models.Provider{
		Name:   name,
		Type:   typ,
		Config: `{"base_url":"https://upstream.example.com/v1"}`,
	}
	if err := models.DB.Create(&provider).Error; err != nil {
		t.Fatal(err)
	}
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
	if err := models.DB.Create(&model).Error; err != nil {
		t.Fatal(err)
	}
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
	if err := models.DB.Create(&route).Error; err != nil {
		t.Fatal(err)
	}
	return route
}

func requestCatalog(t *testing.T, id string, handler gin.HandlerFunc, response any) *httptest.ResponseRecorder {
	t.Helper()
	gin.SetMode(gin.TestMode)
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Params = gin.Params{{Key: "id", Value: id}}
	c.Request = httptest.NewRequest("GET", "/api/models/opencode/"+id, nil)
	handler(c)
	if err := json.Unmarshal(w.Body.Bytes(), response); err != nil {
		t.Fatalf("decode response: %v; body=%s", err, w.Body.String())
	}
	return w
}

func requestOpenCodeModels(t *testing.T, id string) (*httptest.ResponseRecorder, openCodeModelsResponse) {
	t.Helper()
	var resp openCodeModelsResponse
	w := requestCatalog(t, id, GetOpenCodeModels, &resp)
	return w, resp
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
	if err := models.DB.Create(&invalid).Error; err != nil {
		t.Fatal(err)
	}

	allowAll := seedOpenCodeAuthKey(t, "all-models", "sk-secret-allow-all", true, nil, true, nil)
	_, allResp := requestOpenCodeModels(t, uintString(allowAll.ID))
	if allResp.Code != 200 {
		t.Fatalf("allow-all key should succeed, code=%d msg=%s", allResp.Code, allResp.Message)
	}
	if got, want := sortedNames(allResp.Data.Responses), []string{"responses-only", "shared"}; !slices.Equal(got, want) {
		t.Fatalf("responses models = %v, want %v", got, want)
	}
	if got, want := sortedNames(allResp.Data.Chat), []string{"chat-only", "mixed-subscription", "shared"}; !slices.Equal(got, want) {
		t.Fatalf("chat models = %v, want %v", got, want)
	}

	restricted := seedOpenCodeAuthKey(t, "device", "sk-secret-device", true, nil, false, []string{
		"chat-only", "responses-only", "disabled-assoc", "deleted-assoc", "deleted-provider", "mixed-subscription",
	})
	w, restrictedResp := requestOpenCodeModels(t, uintString(restricted.ID))
	if restrictedResp.Code != 200 {
		t.Fatalf("restricted key should succeed, code=%d msg=%s", restrictedResp.Code, restrictedResp.Message)
	}
	if got, want := sortedNames(restrictedResp.Data.Responses), []string{"responses-only"}; !slices.Equal(got, want) {
		t.Fatalf("restricted responses models = %v, want %v", got, want)
	}
	if got, want := sortedNames(restrictedResp.Data.Chat), []string{"chat-only", "mixed-subscription"}; !slices.Equal(got, want) {
		t.Fatalf("restricted chat models = %v, want %v", got, want)
	}
	for _, secret := range []string{"sk-secret-allow-all", "sk-secret-device"} {
		if strings.Contains(w.Body.String(), secret) {
			t.Fatalf("response must not include auth key secret: %s", w.Body.String())
		}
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
		wantMsg string
	}{
		{"disabled", uintString(disabled.ID), "disabled"},
		{"expired", uintString(expired.ID), "expired"},
		{"missing", "99999", "not found"},
		{"invalid id", "abc", "Invalid ID"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var quickstart openCodeModelsResponse
			q := requestCatalog(t, tc.id, GetQuickstartModels, &quickstart)
			w, resp := requestOpenCodeModels(t, tc.id)
			if quickstart.Code != resp.Code || quickstart.Message != resp.Message || strings.Contains(q.Body.String(), "sk-") {
				t.Fatal("quickstart must reject the same unavailable keys without returning secrets")
			}
			if resp.Code == 200 {
				t.Fatalf("expected rejection, body=%s", w.Body.String())
			}
			if !strings.Contains(strings.ToLower(resp.Message), strings.ToLower(tc.wantMsg)) {
				t.Fatalf("message = %q, want substring %q", resp.Message, tc.wantMsg)
			}
			if strings.Contains(w.Body.String(), "sk-") {
				t.Fatalf("rejection must not leak secret: %s", w.Body.String())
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
		var resp struct {
			Code int
			Data map[string][]string
		}
		w := requestCatalog(t, uintString(key.ID), GetQuickstartModels, &resp)
		if resp.Code != 200 || len(resp.Data) != 5 || strings.Contains(w.Body.String(), "sk-") || w.Header().Get("Cache-Control") != "private, no-store" {
			t.Fatalf("unexpected catalog for %s", key.Name)
		}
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
			if got := resp.Data[format]; got == nil || !slices.Equal(got, want) {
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
	if err := models.DB.Create(&authKey).Error; err != nil {
		t.Fatal(err)
	}
	return authKey
}

func uintString(v uint) string {
	return strconv.FormatUint(uint64(v), 10)
}

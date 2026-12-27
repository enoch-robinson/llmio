package service

import (
	"errors"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/atopos31/llmio/consts"
	"github.com/atopos31/llmio/models"
	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
)

func setupChatGPTSetupDB(t *testing.T) *gorm.DB {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "chatgpt-setup.db")), &gorm.Config{})
	requireNoError(t, err)
	requireNoError(t, db.AutoMigrate(&models.Provider{}, &models.Model{}, &models.ModelWithProvider{}, &models.AuthKey{}))
	prev := models.DB
	models.DB = db
	InvalidateModelRouteCache()
	InvalidateAuthKeyCache()
	t.Cleanup(func() {
		InvalidateModelRouteCache()
		InvalidateAuthKeyCache()
		models.DB = prev
		if sqlDB, err := db.DB(); err == nil {
			_ = sqlDB.Close()
		}
	})
	return db
}

func seedSetupProvider(t *testing.T, db *gorm.DB, name, typ string) models.Provider {
	t.Helper()
	p := models.Provider{Name: name, Type: typ, Config: `{"base_url":"https://api.openai.com/v1"}`}
	requireNoError(t, db.Create(&p).Error)
	return p
}

func seedSetupModelRoute(t *testing.T, db *gorm.DB, name string, providerID uint, upstream string, status, backup bool) (models.Model, models.ModelWithProvider) {
	t.Helper()
	m := models.Model{Name: name, MaxRetry: 3, TimeOut: 45, Strategy: consts.BalancerRotor, Remark: "keep"}
	requireNoError(t, db.Create(&m).Error)
	r := models.ModelWithProvider{
		ModelID: m.ID, ProviderID: providerID, ProviderModel: upstream,
		Status: new(status), Backup: new(backup), ToolCall: new(true), Weight: 5,
	}
	requireNoError(t, db.Create(&r).Error)
	return m, r
}

func TestSetupChatGPTCapabilitiesMatchDiscoveryAndRouting(t *testing.T) {
	db := setupChatGPTSetupDB(t)
	provider := seedSetupProvider(t, db, "ChatGPT", consts.StyleChatGPT)
	caps := ChatGPTSetupCapabilities{ToolCall: new(false), Image: true, StructuredOutput: true}
	if _, err := SetupChatGPTDeviceWithCapabilities(t.Context(), provider.ID, "unknown", "personal", "first", caps); err != nil {
		t.Fatal(err)
	}
	// Adding a second device with defaults must not reset capability settings.
	if _, err := SetupChatGPTDevice(t.Context(), provider.ID, "unknown", "personal", "second"); err != nil {
		t.Fatal(err)
	}
	var route models.ModelWithProvider
	requireNoError(t, db.First(&route).Error)
	for _, tc := range []struct {
		style string
		parse func([]byte) (*Before, error)
		body  string
	}{
		{consts.StyleOpenAI, BeforerOpenAI, `{"model":"personal","messages":[{"role":"user","content":[{"type":"image_url","image_url":{"url":"https://example.invalid/photo"}}]}],"response_format":{"type":"json_schema"}}`},
		{consts.StyleOpenAIRes, BeforerOpenAIRes, `{"model":"personal","input":[{"role":"user","content":[{"type":"input_image","image_url":"https://example.invalid/photo"}]}],"text":{"format":{"type":"json_schema"}}}`},
	} {
		style := tc.style
		got := aggregateDiscovery([]discoveryRoute{{
			ProviderType: provider.Type, ToolCall: *route.ToolCall, Image: *route.Image, StructuredOutput: *route.StructuredOutput,
		}}, style, nil, models.ModelAutofillPolicy{})
		if got.ToolCall || !got.Image || !got.StructuredOutput {
			t.Errorf("%s: unexpected capabilities %+v", style, got)
		}
		before, err := tc.parse([]byte(tc.body))
		if err != nil || !before.image || !before.structuredOutput {
			t.Fatalf("%s: request should require both capabilities, err=%v", style, err)
		}
		if pool, err := ProvidersWithMetaBymodelsName(t.Context(), style, *before); err != nil || len(pool.WeightItems) != 1 {
			t.Errorf("%s: expected image + structured route, err=%v", style, err)
		}
		key := modelRouteCacheKey{style: style, model: "personal", toolCall: true}
		if _, err := loadProvidersWithMeta(t.Context(), key); !errors.Is(err, errNoRoute) {
			t.Errorf("%s: tools should be disabled, err=%v", style, err)
		}
	}
}

func TestSetupChatGPTDeviceCreatesModelRouteAndRestrictedKey(t *testing.T) {
	db := setupChatGPTSetupDB(t)
	provider := seedSetupProvider(t, db, "ChatGPT OAuth", consts.StyleChatGPT)
	existing := models.Model{Name: "existing", MaxRetry: 1, TimeOut: 10, Strategy: consts.BalancerDefault, DisplayOrder: 7}
	requireNoError(t, db.Create(&existing).Error)

	authKeyCacheMu.Lock()
	authKeyCache["marker"] = authKeyCacheEntry{authKey: &models.AuthKey{Key: "marker"}}
	authKeyCacheMu.Unlock()
	modelRouteCacheMu.Lock()
	modelRouteCache[modelRouteCacheKey{style: consts.StyleOpenAI, model: "marker"}] = modelRouteCacheEntry{}
	modelRouteCacheMu.Unlock()

	got, err := SetupChatGPTDevice(t.Context(), provider.ID, "gpt-5-codex", "personal-code", "laptop")
	requireNoError(t, err)
	if got.Model != "personal-code" || got.Device != "laptop" || got.KeyID == 0 {
		t.Fatalf("unexpected result: %+v", got)
	}
	if !strings.HasPrefix(got.Key, consts.KeyPrefix) || len(got.Key) != len(consts.KeyPrefix)+36 {
		t.Fatalf("unexpected key shape: %q", got.Key)
	}
	for _, r := range got.Key[len(consts.KeyPrefix):] {
		if !strings.ContainsRune("0123456789abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ", r) {
			t.Fatalf("key contains unexpected character %q", r)
		}
	}

	var model models.Model
	requireNoError(t, db.Where("name = ?", "personal-code").First(&model).Error)
	if model.MaxRetry < 1 || model.TimeOut < 1 || model.Strategy != consts.BalancerDefault {
		t.Fatalf("new model violates model constraints: %+v", model)
	}
	if model.Breaker == nil || *model.Breaker || model.PreferDirect == nil || !*model.PreferDirect || model.DisplayOrder != 8 {
		t.Fatalf("unexpected new model defaults: %+v", model)
	}

	var routes []models.ModelWithProvider
	requireNoError(t, db.Where("model_id = ?", model.ID).Find(&routes).Error)
	if len(routes) != 1 {
		t.Fatalf("routes = %d, want 1", len(routes))
	}
	route := routes[0]
	if route.ProviderID != provider.ID || route.ProviderModel != "gpt-5-codex" {
		t.Fatalf("unexpected route mapping: %+v", route)
	}
	if route.Status == nil || !*route.Status || route.Backup == nil || *route.Backup ||
		route.ToolCall == nil || !*route.ToolCall ||
		route.StructuredOutput == nil || *route.StructuredOutput ||
		route.Image == nil || *route.Image ||
		route.WithHeader == nil || *route.WithHeader {
		t.Fatalf("unexpected route flags: %+v", route)
	}

	var key models.AuthKey
	requireNoError(t, db.First(&key, got.KeyID).Error)
	if key.Name != "laptop" || key.Key != got.Key ||
		key.Status == nil || !*key.Status ||
		key.IOLog == nil || *key.IOLog ||
		key.AllowAll == nil || *key.AllowAll ||
		len(key.Models) != 1 || key.Models[0] != "personal-code" ||
		key.ExpiresAt != nil {
		t.Fatalf("unexpected auth key: %+v", key)
	}

	authKeyCacheMu.RLock()
	_, cachedKey := authKeyCache["marker"]
	authKeyCacheMu.RUnlock()
	modelRouteCacheMu.RLock()
	_, cachedRoute := modelRouteCache[modelRouteCacheKey{style: consts.StyleOpenAI, model: "marker"}]
	modelRouteCacheMu.RUnlock()
	if cachedKey || cachedRoute {
		t.Fatal("setup success did not clear caches")
	}

	loaded, err := GetAuthKey(t.Context(), got.Key)
	requireNoError(t, err)
	if loaded.ID != key.ID || (loaded.AllowAll != nil && *loaded.AllowAll) || (loaded.IOLog != nil && *loaded.IOLog) {
		t.Fatalf("unexpected loaded key: %+v", loaded)
	}
}

func TestSetupChatGPTDeviceModels(t *testing.T) {
	db := setupChatGPTSetupDB(t)
	p := seedSetupProvider(t, db, "ChatGPT", consts.StyleChatGPT)
	setup := func(device string, image bool) ChatGPTDeviceSetup {
		t.Helper()
		result, err := SetupChatGPTDeviceModels(t.Context(), p.ID, "real-fast", "base", "express", device, ChatGPTSetupCapabilities{Image: image})
		if err != nil || result.Model != "base" || result.FastModel != "express" {
			t.Fatalf("setup %s: model=%q fast=%q err=%v", device, result.Model, result.FastModel, err)
		}
		key, err := GetAuthKey(t.Context(), result.Key)
		if err != nil || key.AllowAll == nil || *key.AllowAll || !slices.Equal(key.Models, []string{"base", "express"}) {
			t.Fatalf("incorrect device scope: %v", err)
		}
		return result
	}
	first := setup("first", true)
	if second := setup("second", false); second.KeyID == first.KeyID {
		t.Fatal("device keys must be distinct")
	}
	var routes []models.ModelWithProvider
	if err := db.Order("id").Find(&routes).Error; err != nil || len(routes) != 2 {
		t.Fatalf("routes=%d err=%v", len(routes), err)
	}
	for i, policy := range []string{"standard", "fast"} {
		r := routes[i]
		if r.ProviderID != p.ID || r.ProviderModel != "real-fast" || r.Image == nil || !*r.Image || r.TierPolicy != policy || r.FastFallback {
			t.Fatalf("incorrect mapping for %s: %+v", policy, r)
		}
	}
}

func TestSetupChatGPTDeviceModelsReuseClientAndPreserveKey(t *testing.T) {
	db := setupChatGPTSetupDB(t)
	p := seedSetupProvider(t, db, "ChatGPT", consts.StyleChatGPT)
	first, err := SetupChatGPTDevice(t.Context(), p.ID, "real", "base", "one")
	requireNoError(t, err)
	var route models.ModelWithProvider
	if err := db.First(&route).Error; err != nil || route.TierPolicy != "" || route.FastFallback {
		t.Fatalf("wrong single-model defaults: %v", err)
	}
	if _, err := SetupChatGPTDeviceModels(t.Context(), p.ID, "real", "base", "express", "two", ChatGPTSetupCapabilities{}); err != nil {
		t.Fatal(err)
	}
	if err := db.First(&route, route.ID).Error; err != nil || route.TierPolicy != "" {
		t.Fatalf("legacy policy was overwritten: %v", err)
	}
	requireNoError(t, db.Model(&route).Updates(map[string]any{"tier_policy": "client", "fast_fallback": true}).Error)
	if _, err := SetupChatGPTDeviceModels(t.Context(), p.ID, "real", "base", "express", "three", ChatGPTSetupCapabilities{}); err != nil {
		t.Fatal(err)
	}
	key, err := GetAuthKey(t.Context(), first.Key)
	if err != nil || key.AllowAll == nil || *key.AllowAll || !slices.Equal(key.Models, []string{"base"}) {
		t.Fatalf("existing device scope changed: %v", err)
	}
	var saved models.ModelWithProvider
	if err := db.First(&saved, route.ID).Error; err != nil || saved.TierPolicy != "client" || !saved.FastFallback {
		t.Fatalf("existing client policy changed: %v", err)
	}
}

func checkSetupCounts(t *testing.T, db *gorm.DB, names, routes, keys int64) {
	t.Helper()
	for model, want := range map[any]int64{&models.Model{}: names, &models.ModelWithProvider{}: routes, &models.AuthKey{}: keys} {
		var count int64
		requireNoError(t, db.Model(model).Count(&count).Error)
		if count != want {
			t.Fatalf("%T count %d, want %d", model, count, want)
		}
	}
}

func TestSetupChatGPTDeviceModelsConflictRollsBack(t *testing.T) {
	for _, tc := range []struct{ name, policy string }{
		{"base", "fast"}, {"base", "prefer_fast"}, {"express", ""}, {"express", "standard"}, {"express", "prefer_fast"},
	} {
		t.Run(tc.name+"-"+tc.policy, func(t *testing.T) {
			db := setupChatGPTSetupDB(t)
			p := seedSetupProvider(t, db, "ChatGPT", consts.StyleChatGPT)
			_, r := seedSetupModelRoute(t, db, tc.name, p.ID, "real", true, false)
			requireNoError(t, db.Model(&r).Update("tier_policy", tc.policy).Error)
			got, err := SetupChatGPTDeviceModels(t.Context(), p.ID, "real", "base", "express", "device", ChatGPTSetupCapabilities{})
			if !errors.Is(err, ErrChatGPTRouteConflict) || got.Key != "" {
				t.Fatalf("expected conflict without key: %v", err)
			}
			checkSetupCounts(t, db, 1, 1, 0)
		})
	}
}

func TestSetupChatGPTDeviceRejectsNonPositiveRouteWeight(t *testing.T) {
	for _, tc := range []struct {
		name, model, upstream, policy string
		weight                        int
		enabled                       bool
		want                          error
	}{
		{"zero weight", "base", "real", "", 0, true, ErrChatGPTRouteUnavailable},
		{"negative fast weight", "express", "real", "fast", -1, true, ErrChatGPTRouteUnavailable},
		{"disabled takes precedence", "base", "real", "standard", 0, false, ErrChatGPTRouteDisabled},
		{"upstream conflict takes precedence", "base", "other", "standard", -1, true, ErrChatGPTRouteConflict},
		{"tier conflict takes precedence", "express", "real", "standard", 0, false, ErrChatGPTRouteConflict},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := setupChatGPTSetupDB(t)
			p := seedSetupProvider(t, db, "ChatGPT", consts.StyleChatGPT)
			_, route := seedSetupModelRoute(t, db, tc.model, p.ID, tc.upstream, tc.enabled, false)
			requireNoError(t, db.Model(&route).Updates(map[string]any{"weight": tc.weight, "tier_policy": tc.policy}).Error)
			got, err := SetupChatGPTDeviceModels(t.Context(), p.ID, "real", "base", "express", "device", ChatGPTSetupCapabilities{})
			if !errors.Is(err, tc.want) || got.KeyID != 0 || got.Key != "" {
				t.Fatalf("expected %v without a device key, got %v", tc.want, err)
			}
			checkSetupCounts(t, db, 1, 1, 0)
			var saved models.ModelWithProvider
			if err := db.First(&saved, route.ID).Error; err != nil || saved.Weight != tc.weight {
				t.Fatalf("existing weight=%d, want %d: %v", saved.Weight, tc.weight, err)
			}
		})
	}
}

type setupState struct {
	models []models.Model
	routes []models.ModelWithProvider
}

func setupSnapshot(t *testing.T, db *gorm.DB) setupState {
	t.Helper()
	var state setupState
	requireNoError(t, db.Order("id").Find(&state.models).Error)
	requireNoError(t, db.Order("id").Find(&state.routes).Error)
	return state
}

func TestSetupChatGPTDeviceReusesUniqueUsableRouteForAnotherDevice(t *testing.T) {
	db := setupChatGPTSetupDB(t)
	provider := seedSetupProvider(t, db, "ChatGPT OAuth", consts.StyleChatGPT)

	first, err := SetupChatGPTDevice(t.Context(), provider.ID, "gpt-5-codex", "personal-code", "laptop")
	requireNoError(t, err)
	before := setupSnapshot(t, db)
	if len(before.models) != 1 || before.models[0].Name != "personal-code" || len(before.routes) != 1 || before.routes[0].ModelID != before.models[0].ID {
		t.Fatal("missing original model route")
	}
	second, err := SetupChatGPTDevice(t.Context(), provider.ID, "gpt-5-codex", "personal-code", "desktop")
	requireNoError(t, err)
	if second.KeyID == first.KeyID || second.Key == first.Key || second.Device != "desktop" {
		t.Fatalf("second device result invalid: first=%+v second=%+v", first, second)
	}

	checkSetupCounts(t, db, 1, 1, 2)
	if !reflect.DeepEqual(before, setupSnapshot(t, db)) {
		t.Fatal("existing model or route was overwritten")
	}

	var key models.AuthKey
	requireNoError(t, db.First(&key, second.KeyID).Error)
	if key.Name != "desktop" || len(key.Models) != 1 || key.Models[0] != "personal-code" || key.AllowAll == nil || *key.AllowAll {
		t.Fatalf("second key invalid: %+v", key)
	}
}

func TestSetupChatGPTDeviceReusesMixedModelWithoutChangingRoutes(t *testing.T) {
	db := setupChatGPTSetupDB(t)
	sub := seedSetupProvider(t, db, "subscription", consts.StyleChatGPT)
	api := seedSetupProvider(t, db, "api", consts.StyleOpenAI)
	m, _ := seedSetupModelRoute(t, db, "shared", sub.ID, "upstream", true, false)
	other := models.ModelWithProvider{ModelID: m.ID, ProviderID: api.ID, ProviderModel: "api-model", Weight: 7, Status: new(true)}
	requireNoError(t, db.Create(&other).Error)
	result, err := SetupChatGPTDevice(t.Context(), sub.ID, "upstream", m.Name, "desktop")
	if err != nil || result.Model != m.Name || result.KeyID == 0 {
		t.Fatalf("reuse mixed model: %v", err)
	}
	var routes []models.ModelWithProvider
	if err := db.Where("model_id = ?", m.ID).Order("id").Find(&routes).Error; err != nil || len(routes) != 2 ||
		routes[1].ID != other.ID || routes[1].ProviderID != api.ID || routes[1].Weight != 7 {
		t.Fatalf("ordinary route changed: %v", err)
	}
}

func TestSetupChatGPTDeviceRejectsConflictingExistingConfiguration(t *testing.T) {
	const name = "personal-code"
	const upstream = "gpt-5-codex"
	for _, tc := range []struct {
		name string
		want error
	}{
		{"paid route on same model", ErrChatGPTRouteConflict},
		{"disabled exact route", ErrChatGPTRouteDisabled},
		{"backup exact route", ErrChatGPTRouteUnavailable},
		{"different upstream on same name", ErrChatGPTRouteConflict},
		{"multiple routes", ErrChatGPTRouteConflict},
		{"model without route", ErrChatGPTRouteConflict},
		{"duplicate model rows with same name", ErrChatGPTRouteConflict},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := setupChatGPTSetupDB(t)
			provider := seedSetupProvider(t, db, "ChatGPT OAuth", consts.StyleChatGPT)
			m := models.Model{Name: name, MaxRetry: 3, TimeOut: 45, Strategy: consts.BalancerRotor, Remark: "keep"}
			requireNoError(t, db.Create(&m).Error)
			route := models.ModelWithProvider{ModelID: m.ID, ProviderID: provider.ID, ProviderModel: upstream,
				Status: new(true), Backup: new(false), ToolCall: new(true), Weight: 5}
			switch tc.name {
			case "paid route on same model":
				route.ProviderID = seedSetupProvider(t, db, "paid", consts.StyleOpenAI).ID
			case "disabled exact route":
				route.Status = new(false)
			case "backup exact route":
				route.Backup = new(true)
			case "different upstream on same name":
				route.ProviderModel = "other-model"
			case "multiple routes":
				extra := models.ModelWithProvider{ModelID: m.ID, ProviderID: provider.ID, ProviderModel: upstream, Status: new(true), Backup: new(false)}
				requireNoError(t, db.Create(&extra).Error)
			case "duplicate model rows with same name":
				dup := models.Model{Name: name, MaxRetry: 1, TimeOut: 5, Strategy: consts.BalancerDefault}
				requireNoError(t, db.Create(&dup).Error)
			}
			if tc.name != "model without route" {
				requireNoError(t, db.Create(&route).Error)
			}
			before := setupSnapshot(t, db)
			result, err := SetupChatGPTDevice(t.Context(), provider.ID, upstream, name, "laptop")
			if !errors.Is(err, tc.want) || result.Key != "" {
				t.Fatalf("err = %v, want %v without a key", err, tc.want)
			}
			if !reflect.DeepEqual(before, setupSnapshot(t, db)) {
				t.Fatal("conflicting setup modified existing configuration")
			}
			checkSetupCounts(t, db, int64(len(before.models)), int64(len(before.routes)), 0)
		})
	}
}

func TestSetupChatGPTDeviceRequiresLiveChatGPTProvider(t *testing.T) {
	for _, tc := range []struct{ name, typ string }{
		{"soft deleted provider", consts.StyleChatGPT},
		{"non ChatGPT provider", consts.StyleOpenAI},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := setupChatGPTSetupDB(t)
			provider := seedSetupProvider(t, db, "provider", tc.typ)
			if tc.typ == consts.StyleChatGPT {
				requireNoError(t, db.Delete(&provider).Error)
			}
			_, err := SetupChatGPTDevice(t.Context(), provider.ID, "gpt-5-codex", "personal-code", "laptop")
			if !errors.Is(err, ErrChatGPTProviderUnavailable) {
				t.Fatalf("err = %v, want provider unavailable", err)
			}
			checkSetupCounts(t, db, 0, 0, 0)
		})
	}
}

func TestSetupChatGPTDeviceRollsBackOnKeyFailure(t *testing.T) {
	db := setupChatGPTSetupDB(t)
	provider := seedSetupProvider(t, db, "ChatGPT OAuth", consts.StyleChatGPT)
	injected := errors.New("injected auth key failure")
	if err := db.Callback().Create().Before("gorm:create").Register("test:fail_chatgpt_auth_key", func(tx *gorm.DB) {
		if tx.Statement != nil && tx.Statement.Schema != nil && tx.Statement.Schema.Table == "auth_keys" {
			_ = tx.AddError(injected)
		}
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Callback().Create().Remove("test:fail_chatgpt_auth_key") })

	for _, fast := range []string{"", "express"} {
		_, err := SetupChatGPTDeviceModels(t.Context(), provider.ID, "gpt-5-codex", "personal-code", fast, "laptop", ChatGPTSetupCapabilities{})
		if !errors.Is(err, injected) {
			t.Fatalf("err = %v, want injected key failure", err)
		}
		checkSetupCounts(t, db, 0, 0, 0)
	}
}

func TestValidateChatGPTDeviceSetup(t *testing.T) {
	valid := []struct {
		name                    string
		upstream, model, device string
	}{
		{"valid simple", "gpt-5-codex", "personal-code", "laptop"},
		{"valid boundaries", strings.Repeat("a", maxChatGPTSetupUpstreamRunes), strings.Repeat("m", maxChatGPTSetupModelRunes), strings.Repeat("d", maxChatGPTSetupDeviceRunes)},
		{"internal spaces allowed", "gpt-5-codex", "personal code", "my laptop"},
	}
	for _, tc := range valid {
		if err := ValidateChatGPTDeviceSetup(tc.upstream, tc.model, tc.device); err != nil {
			t.Fatalf("%s: unexpected error: %v", tc.name, err)
		}
	}

	invalid := []struct {
		name                    string
		upstream, model, device string
		want                    error
	}{
		{"empty upstream", "", "personal-code", "laptop", ErrChatGPTInvalidUpstream},
		{"whitespace upstream", " gpt-5-codex", "personal-code", "laptop", ErrChatGPTInvalidUpstream},
		{"control upstream", "gpt\n5", "personal-code", "laptop", ErrChatGPTInvalidUpstream},
		{"long upstream", strings.Repeat("a", maxChatGPTSetupUpstreamRunes+1), "personal-code", "laptop", ErrChatGPTInvalidUpstream},
		{"empty model", "gpt-5-codex", "", "laptop", ErrChatGPTInvalidModel},
		{"trailing model whitespace", "gpt-5-codex", "personal-code ", "laptop", ErrChatGPTInvalidModel},
		{"control model", "gpt-5-codex", "personal\x00code", "laptop", ErrChatGPTInvalidModel},
		{"long model", "gpt-5-codex", strings.Repeat("m", maxChatGPTSetupModelRunes+1), "laptop", ErrChatGPTInvalidModel},
		{"invalid utf8 model", "gpt-5-codex", "\xff", "laptop", ErrChatGPTInvalidModel},
		{"empty device", "gpt-5-codex", "personal-code", "", ErrChatGPTInvalidDevice},
		{"leading device whitespace", "gpt-5-codex", "personal-code", "\tlaptop", ErrChatGPTInvalidDevice},
		{"control device", "gpt-5-codex", "personal-code", "lap\ntop", ErrChatGPTInvalidDevice},
		{"long device", "gpt-5-codex", "personal-code", strings.Repeat("d", maxChatGPTSetupDeviceRunes+1), ErrChatGPTInvalidDevice},
	}
	for _, tc := range invalid {
		if err := ValidateChatGPTDeviceSetup(tc.upstream, tc.model, tc.device); !errors.Is(err, tc.want) {
			t.Fatalf("%s: err = %v, want %v", tc.name, err, tc.want)
		}
	}

	db := setupChatGPTSetupDB(t)
	provider := seedSetupProvider(t, db, "ChatGPT OAuth", consts.StyleChatGPT)
	_, err := SetupChatGPTDevice(t.Context(), provider.ID, "", "personal-code", "laptop")
	if !errors.Is(err, ErrChatGPTInvalidUpstream) {
		t.Fatalf("invalid input should not reach database: %v", err)
	}
	checkSetupCounts(t, db, 0, 0, 0)
}

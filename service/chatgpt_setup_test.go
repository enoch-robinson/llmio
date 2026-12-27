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

func setupSubscription(t *testing.T) (*gorm.DB, models.Provider) {
	t.Helper()
	db := setupChatGPTSetupDB(t)
	return db, seedSetupProvider(t, db, "ChatGPT", consts.StyleChatGPT)
}

func seedSetupModel(t *testing.T, db *gorm.DB, name string) models.Model {
	t.Helper()
	m := models.Model{Name: name, MaxRetry: 3, TimeOut: 45, Strategy: consts.BalancerRotor, Remark: "keep"}
	requireNoError(t, db.Create(&m).Error)
	return m
}

func TestSetupChatGPTCapabilitiesMatchDiscoveryAndRouting(t *testing.T) {
	db, provider := setupSubscription(t)
	caps := ChatGPTSetupCapabilities{ToolCall: new(false), Image: true, StructuredOutput: true}
	_, err := SetupChatGPTDeviceWithCapabilities(t.Context(), provider.ID, "unknown", "personal", "first", caps)
	requireNoError(t, err)
	// Adding a second device with defaults must not reset capability settings.
	_, err = SetupChatGPTDevice(t.Context(), provider.ID, "unknown", "personal", "second")
	requireNoError(t, err)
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
	db, provider := setupSubscription(t)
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
	want := models.ModelWithProvider{
		Model: routes[0].Model, ModelID: model.ID, ProviderID: provider.ID, ProviderModel: "gpt-5-codex",
		Status: new(true), Backup: new(false), ToolCall: new(true), Weight: 1,
		StructuredOutput: new(false), Image: new(false), WithHeader: new(false),
		CustomerHeaders: map[string]string{}, ExtraBody: map[string]any{},
		InputPrice: new(0.0), CacheReadPrice: new(0.0), OutputPrice: new(0.0),
	}
	if !reflect.DeepEqual(routes[0], want) {
		t.Fatalf("unexpected route: %+v, want %+v", routes[0], want)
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
	db, p := setupSubscription(t)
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
	db, p := setupSubscription(t)
	first, err := SetupChatGPTDevice(t.Context(), p.ID, "real", "base", "one")
	requireNoError(t, err)
	var route models.ModelWithProvider
	if err := db.First(&route).Error; err != nil || route.TierPolicy != "" || route.FastFallback {
		t.Fatalf("wrong single-model defaults: %v", err)
	}
	_, err = SetupChatGPTDeviceModels(t.Context(), p.ID, "real", "base", "express", "two", ChatGPTSetupCapabilities{})
	requireNoError(t, err)
	if err := db.First(&route, route.ID).Error; err != nil || route.TierPolicy != "" {
		t.Fatalf("legacy policy was overwritten: %v", err)
	}
	requireNoError(t, db.Model(&route).Updates(map[string]any{"tier_policy": "client", "fast_fallback": true}).Error)
	_, err = SetupChatGPTDeviceModels(t.Context(), p.ID, "real", "base", "express", "three", ChatGPTSetupCapabilities{})
	requireNoError(t, err)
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
	for _, tc := range []struct {
		name, model, upstream, policy string
		weight                        int
		enabled                       bool
		want                          error
	}{
		{"base-fast", "base", "real", "fast", 5, true, ErrChatGPTRouteConflict},
		{"base-prefer_fast", "base", "real", "prefer_fast", 5, true, ErrChatGPTRouteConflict},
		{"express-default", "express", "real", "", 5, true, ErrChatGPTRouteConflict},
		{"express-standard", "express", "real", "standard", 5, true, ErrChatGPTRouteConflict},
		{"express-prefer_fast", "express", "real", "prefer_fast", 5, true, ErrChatGPTRouteConflict},
		{"zero weight", "base", "real", "", 0, true, ErrChatGPTRouteUnavailable},
		{"negative fast weight", "express", "real", "fast", -1, true, ErrChatGPTRouteUnavailable},
		{"disabled takes precedence", "base", "real", "standard", 0, false, ErrChatGPTRouteDisabled},
		{"upstream conflict takes precedence", "base", "other", "standard", -1, true, ErrChatGPTRouteConflict},
		{"tier conflict takes precedence", "express", "real", "standard", 0, false, ErrChatGPTRouteConflict},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db, p := setupSubscription(t)
			m := seedSetupModel(t, db, tc.model)
			route := models.ModelWithProvider{
				ModelID: m.ID, ProviderID: p.ID, ProviderModel: tc.upstream, TierPolicy: tc.policy,
				Status: new(tc.enabled), Backup: new(false), ToolCall: new(true), Weight: tc.weight,
			}
			requireNoError(t, db.Create(&route).Error)
			generation := routeGeneration.Load()
			got, err := SetupChatGPTDeviceModels(t.Context(), p.ID, "real", "base", "express", "device", ChatGPTSetupCapabilities{})
			if !errors.Is(err, tc.want) || got.KeyID != 0 || got.Key != "" {
				t.Fatalf("expected %v without a device key, got %v", tc.want, err)
			}
			checkSetupCounts(t, db, 1, 1, 0)
			var saved models.ModelWithProvider
			requireNoError(t, db.First(&saved, route.ID).Error)
			if saved.Weight != tc.weight || saved.TierPolicy != tc.policy || routeGeneration.Load() != generation {
				t.Fatalf("rollback changed route or cache: weight=%d policy=%q", saved.Weight, saved.TierPolicy)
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
	db, provider := setupSubscription(t)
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
	db, sub := setupSubscription(t)
	api := seedSetupProvider(t, db, "api", consts.StyleOpenAI)
	m := seedSetupModel(t, db, "shared")
	requireNoError(t, db.Create(&models.ModelWithProvider{
		ModelID: m.ID, ProviderID: sub.ID, ProviderModel: "upstream",
		Status: new(true), Backup: new(false), ToolCall: new(true), Weight: 5,
	}).Error)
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
			db, provider := setupSubscription(t)
			m := seedSetupModel(t, db, name)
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
	db, provider := setupSubscription(t)
	injected := errors.New("injected auth key failure")
	requireNoError(t, db.Callback().Create().Before("gorm:create").Register("test:fail_chatgpt_auth_key", func(tx *gorm.DB) {
		if tx.Statement != nil && tx.Statement.Schema != nil && tx.Statement.Schema.Table == "auth_keys" {
			_ = tx.AddError(injected)
		}
	}))
	t.Cleanup(func() { _ = db.Callback().Create().Remove("test:fail_chatgpt_auth_key") })

	generation := routeGeneration.Load()
	for _, fast := range []string{"", "express"} {
		_, err := SetupChatGPTDeviceModels(t.Context(), provider.ID, "gpt-5-codex", "personal-code", fast, "laptop", ChatGPTSetupCapabilities{})
		if !errors.Is(err, injected) {
			t.Fatalf("err = %v, want injected key failure", err)
		}
		if routeGeneration.Load() != generation {
			t.Fatal("key failure invalidated route cache")
		}
		checkSetupCounts(t, db, 0, 0, 0)
	}
}

func TestValidateChatGPTDeviceSetup(t *testing.T) {
	for _, tc := range []struct {
		name                    string
		upstream, model, device string
		want                    error
	}{
		{"valid simple", "gpt-5-codex", "personal-code", "laptop", nil},
		{"valid boundaries", strings.Repeat("a", maxChatGPTSetupUpstreamRunes), strings.Repeat("m", maxChatGPTSetupModelRunes), strings.Repeat("d", maxChatGPTSetupDeviceRunes), nil},
		{"internal spaces allowed", "gpt-5-codex", "personal code", "my laptop", nil},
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
	} {
		if err := ValidateChatGPTDeviceSetup(tc.upstream, tc.model, tc.device); !errors.Is(err, tc.want) {
			t.Fatalf("%s: err = %v, want %v", tc.name, err, tc.want)
		}
	}

	db, provider := setupSubscription(t)
	_, err := SetupChatGPTDevice(t.Context(), provider.ID, "", "personal-code", "laptop")
	if !errors.Is(err, ErrChatGPTInvalidUpstream) {
		t.Fatalf("invalid input should not reach database: %v", err)
	}
	checkSetupCounts(t, db, 0, 0, 0)
}

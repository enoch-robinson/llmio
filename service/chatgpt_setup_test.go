package service

import (
	"errors"
	"path/filepath"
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
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(&models.Provider{}, &models.Model{}, &models.ModelWithProvider{}, &models.AuthKey{}); err != nil {
		t.Fatal(err)
	}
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
	if err := db.Create(&p).Error; err != nil {
		t.Fatal(err)
	}
	return p
}

func seedSetupModelRoute(t *testing.T, db *gorm.DB, name string, providerID uint, upstream string, status, backup bool) (models.Model, models.ModelWithProvider) {
	t.Helper()
	m := models.Model{Name: name, MaxRetry: 3, TimeOut: 45, Strategy: consts.BalancerRotor, Remark: "keep"}
	if err := db.Create(&m).Error; err != nil {
		t.Fatal(err)
	}
	r := models.ModelWithProvider{
		ModelID: m.ID, ProviderID: providerID, ProviderModel: upstream,
		Status: new(status), Backup: new(backup), ToolCall: new(true), Weight: 5,
	}
	if err := db.Create(&r).Error; err != nil {
		t.Fatal(err)
	}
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
	if err := db.First(&route).Error; err != nil {
		t.Fatal(err)
	}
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
	if err := db.Create(&existing).Error; err != nil {
		t.Fatal(err)
	}

	authKeyCacheMu.Lock()
	authKeyCache["marker"] = authKeyCacheEntry{authKey: &models.AuthKey{Key: "marker"}}
	authKeyCacheMu.Unlock()
	modelRouteCacheMu.Lock()
	modelRouteCache[modelRouteCacheKey{style: consts.StyleOpenAI, model: "marker"}] = modelRouteCacheEntry{}
	modelRouteCacheMu.Unlock()

	got, err := SetupChatGPTDevice(t.Context(), provider.ID, "gpt-5-codex", "personal-code", "laptop")
	if err != nil {
		t.Fatal(err)
	}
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
	if err := db.Where("name = ?", "personal-code").First(&model).Error; err != nil {
		t.Fatal(err)
	}
	if model.MaxRetry < 1 || model.TimeOut < 1 || model.Strategy != consts.BalancerDefault {
		t.Fatalf("new model violates model constraints: %+v", model)
	}
	if model.Breaker == nil || *model.Breaker || model.PreferDirect == nil || !*model.PreferDirect || model.DisplayOrder != 8 {
		t.Fatalf("unexpected new model defaults: %+v", model)
	}

	var routes []models.ModelWithProvider
	if err := db.Where("model_id = ?", model.ID).Find(&routes).Error; err != nil {
		t.Fatal(err)
	}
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
	if err := db.First(&key, got.KeyID).Error; err != nil {
		t.Fatal(err)
	}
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
	if err != nil {
		t.Fatal(err)
	}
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
	if err != nil {
		t.Fatal(err)
	}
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
	if err := db.Model(&route).Updates(map[string]any{"tier_policy": "client", "fast_fallback": true}).Error; err != nil {
		t.Fatal(err)
	}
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

func assertSingleRouteSetupRolledBack(t *testing.T, db *gorm.DB) {
	t.Helper()
	for model, want := range map[any]int64{&models.Model{}: 1, &models.ModelWithProvider{}: 1, &models.AuthKey{}: 0} {
		var count int64
		if err := db.Model(model).Count(&count).Error; err != nil || count != want {
			t.Fatalf("%T count %d, want %d: %v", model, count, want, err)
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
			if err := db.Model(&r).Update("tier_policy", tc.policy).Error; err != nil {
				t.Fatal(err)
			}
			got, err := SetupChatGPTDeviceModels(t.Context(), p.ID, "real", "base", "express", "device", ChatGPTSetupCapabilities{})
			if !errors.Is(err, ErrChatGPTRouteConflict) || got.Key != "" {
				t.Fatalf("expected conflict without key: %v", err)
			}
			assertSingleRouteSetupRolledBack(t, db)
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
			if err := db.Model(&route).Updates(map[string]any{"weight": tc.weight, "tier_policy": tc.policy}).Error; err != nil {
				t.Fatal(err)
			}
			got, err := SetupChatGPTDeviceModels(t.Context(), p.ID, "real", "base", "express", "device", ChatGPTSetupCapabilities{})
			if !errors.Is(err, tc.want) || got.KeyID != 0 || got.Key != "" {
				t.Fatalf("expected %v without a device key, got %v", tc.want, err)
			}
			assertSingleRouteSetupRolledBack(t, db)
			var saved models.ModelWithProvider
			if err := db.First(&saved, route.ID).Error; err != nil || saved.Weight != tc.weight {
				t.Fatalf("existing weight=%d, want %d: %v", saved.Weight, tc.weight, err)
			}
		})
	}
}

func TestSetupChatGPTDeviceReusesUniqueUsableRouteForAnotherDevice(t *testing.T) {
	db := setupChatGPTSetupDB(t)
	provider := seedSetupProvider(t, db, "ChatGPT OAuth", consts.StyleChatGPT)

	first, err := SetupChatGPTDevice(t.Context(), provider.ID, "gpt-5-codex", "personal-code", "laptop")
	if err != nil {
		t.Fatal(err)
	}
	var modelBefore models.Model
	if err := db.Where("name = ?", "personal-code").First(&modelBefore).Error; err != nil {
		t.Fatal(err)
	}
	var routeBefore models.ModelWithProvider
	if err := db.Where("model_id = ?", modelBefore.ID).First(&routeBefore).Error; err != nil {
		t.Fatal(err)
	}

	second, err := SetupChatGPTDevice(t.Context(), provider.ID, "gpt-5-codex", "personal-code", "desktop")
	if err != nil {
		t.Fatal(err)
	}
	if second.KeyID == first.KeyID || second.Key == first.Key || second.Device != "desktop" {
		t.Fatalf("second device result invalid: first=%+v second=%+v", first, second)
	}

	var modelsCount, routeCount, keyCount int64
	if err := db.Model(&models.Model{}).Where("name = ?", "personal-code").Count(&modelsCount).Error; err != nil || modelsCount != 1 {
		t.Fatalf("models = %d err=%v", modelsCount, err)
	}
	if err := db.Model(&models.ModelWithProvider{}).Count(&routeCount).Error; err != nil || routeCount != 1 {
		t.Fatalf("routes = %d err=%v", routeCount, err)
	}
	if err := db.Model(&models.AuthKey{}).Count(&keyCount).Error; err != nil || keyCount != 2 {
		t.Fatalf("keys = %d err=%v", keyCount, err)
	}

	var modelAfter models.Model
	if err := db.First(&modelAfter, modelBefore.ID).Error; err != nil {
		t.Fatal(err)
	}
	var routeAfter models.ModelWithProvider
	if err := db.First(&routeAfter, routeBefore.ID).Error; err != nil {
		t.Fatal(err)
	}
	if modelAfter.Remark != modelBefore.Remark || modelAfter.MaxRetry != modelBefore.MaxRetry || modelAfter.TimeOut != modelBefore.TimeOut {
		t.Fatal("existing model was overwritten")
	}
	if routeAfter.ProviderID != routeBefore.ProviderID || routeAfter.ProviderModel != routeBefore.ProviderModel ||
		routeAfter.Weight != routeBefore.Weight || routeAfter.UpdatedAt.After(routeBefore.UpdatedAt) {
		t.Fatal("existing route was overwritten")
	}

	var key models.AuthKey
	if err := db.First(&key, second.KeyID).Error; err != nil {
		t.Fatal(err)
	}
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
	if err := db.Create(&other).Error; err != nil {
		t.Fatal(err)
	}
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
	cases := []struct {
		name  string
		seed  func(t *testing.T, db *gorm.DB, provider models.Provider) uint
		want  error
		model string
	}{
		{
			name: "paid route on same model",
			seed: func(t *testing.T, db *gorm.DB, provider models.Provider) uint {
				paid := seedSetupProvider(t, db, "paid", consts.StyleOpenAI)
				m, _ := seedSetupModelRoute(t, db, "personal-code", paid.ID, "gpt-5-codex", true, false)
				return m.ID
			},
			want:  ErrChatGPTRouteConflict,
			model: "personal-code",
		},
		{
			name: "disabled exact route",
			seed: func(t *testing.T, db *gorm.DB, provider models.Provider) uint {
				m, _ := seedSetupModelRoute(t, db, "personal-code", provider.ID, "gpt-5-codex", false, false)
				return m.ID
			},
			want:  ErrChatGPTRouteDisabled,
			model: "personal-code",
		},
		{
			name: "backup exact route",
			seed: func(t *testing.T, db *gorm.DB, provider models.Provider) uint {
				m, _ := seedSetupModelRoute(t, db, "personal-code", provider.ID, "gpt-5-codex", true, true)
				return m.ID
			},
			want:  ErrChatGPTRouteUnavailable,
			model: "personal-code",
		},
		{
			name: "different upstream on same name",
			seed: func(t *testing.T, db *gorm.DB, provider models.Provider) uint {
				m, _ := seedSetupModelRoute(t, db, "personal-code", provider.ID, "other-model", true, false)
				return m.ID
			},
			want:  ErrChatGPTRouteConflict,
			model: "personal-code",
		},
		{
			name: "multiple routes",
			seed: func(t *testing.T, db *gorm.DB, provider models.Provider) uint {
				m, _ := seedSetupModelRoute(t, db, "personal-code", provider.ID, "gpt-5-codex", true, false)
				r := models.ModelWithProvider{ModelID: m.ID, ProviderID: provider.ID, ProviderModel: "gpt-5-codex", Status: new(true), Backup: new(false)}
				if err := db.Create(&r).Error; err != nil {
					t.Fatal(err)
				}
				return m.ID
			},
			want:  ErrChatGPTRouteConflict,
			model: "personal-code",
		},
		{
			name: "model without route",
			seed: func(t *testing.T, db *gorm.DB, provider models.Provider) uint {
				m := models.Model{Name: "personal-code", MaxRetry: 3, TimeOut: 45, Strategy: consts.BalancerRotor, Remark: "keep"}
				if err := db.Create(&m).Error; err != nil {
					t.Fatal(err)
				}
				return m.ID
			},
			want:  ErrChatGPTRouteConflict,
			model: "personal-code",
		},
		{
			name: "duplicate model rows with same name",
			seed: func(t *testing.T, db *gorm.DB, provider models.Provider) uint {
				m, _ := seedSetupModelRoute(t, db, "personal-code", provider.ID, "gpt-5-codex", true, false)
				dup := models.Model{Name: "personal-code", MaxRetry: 1, TimeOut: 5, Strategy: consts.BalancerDefault}
				if err := db.Create(&dup).Error; err != nil {
					t.Fatal(err)
				}
				return m.ID
			},
			want:  ErrChatGPTRouteConflict,
			model: "personal-code",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			db := setupChatGPTSetupDB(t)
			provider := seedSetupProvider(t, db, "ChatGPT OAuth", consts.StyleChatGPT)
			modelID := tc.seed(t, db, provider)
			var modelBefore models.Model
			if err := db.First(&modelBefore, modelID).Error; err != nil {
				t.Fatal(err)
			}
			var routesBefore []models.ModelWithProvider
			if err := db.Where("model_id = ?", modelID).Find(&routesBefore).Error; err != nil {
				t.Fatal(err)
			}

			_, err := SetupChatGPTDevice(t.Context(), provider.ID, "gpt-5-codex", tc.model, "laptop")
			if !errors.Is(err, tc.want) {
				t.Fatalf("err = %v, want %v", err, tc.want)
			}

			var modelAfter models.Model
			if err := db.First(&modelAfter, modelID).Error; err != nil {
				t.Fatal(err)
			}
			var routesAfter []models.ModelWithProvider
			if err := db.Where("model_id = ?", modelID).Find(&routesAfter).Error; err != nil {
				t.Fatal(err)
			}
			var keyCount int64
			if err := db.Model(&models.AuthKey{}).Count(&keyCount).Error; err != nil || keyCount != 0 {
				t.Fatalf("failed setup created key: count=%d err=%v", keyCount, err)
			}
			if modelAfter.Remark != modelBefore.Remark || modelAfter.MaxRetry != modelBefore.MaxRetry || len(routesAfter) != len(routesBefore) {
				t.Fatal("conflicting setup modified existing configuration")
			}
		})
	}
}

func TestSetupChatGPTDeviceRequiresLiveChatGPTProvider(t *testing.T) {
	t.Run("soft deleted provider", func(t *testing.T) {
		db := setupChatGPTSetupDB(t)
		provider := seedSetupProvider(t, db, "ChatGPT OAuth", consts.StyleChatGPT)
		if err := db.Delete(&provider).Error; err != nil {
			t.Fatal(err)
		}
		_, err := SetupChatGPTDevice(t.Context(), provider.ID, "gpt-5-codex", "personal-code", "laptop")
		if !errors.Is(err, ErrChatGPTProviderUnavailable) {
			t.Fatalf("err = %v, want provider unavailable", err)
		}
		assertSetupNothingWritten(t, db)
	})
	t.Run("non ChatGPT provider", func(t *testing.T) {
		db := setupChatGPTSetupDB(t)
		provider := seedSetupProvider(t, db, "paid", consts.StyleOpenAI)
		_, err := SetupChatGPTDevice(t.Context(), provider.ID, "gpt-5-codex", "personal-code", "laptop")
		if !errors.Is(err, ErrChatGPTProviderUnavailable) {
			t.Fatalf("err = %v, want provider unavailable", err)
		}
		assertSetupNothingWritten(t, db)
	})
}

func assertSetupNothingWritten(t *testing.T, db *gorm.DB) {
	t.Helper()
	for name, model := range map[string]any{
		"models":               &models.Model{},
		"model_with_providers": &models.ModelWithProvider{},
		"auth_keys":            &models.AuthKey{},
	} {
		var n int64
		if err := db.Model(model).Count(&n).Error; err != nil || n != 0 {
			t.Fatalf("%s wrote %d rows (err=%v)", name, n, err)
		}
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
		assertSetupNothingWritten(t, db)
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
	assertSetupNothingWritten(t, db)
}

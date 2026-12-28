package service

import (
	"reflect"
	"testing"

	"github.com/atopos31/llmio/consts"
	"github.com/atopos31/llmio/models"
)

func TestRouteWeightAndCacheInvalidation(t *testing.T) {
	setupChatGPTSetupDB(t)
	before := routeGeneration.Load()
	if err := CreateRoute(t.Context(), &models.ModelWithProvider{Weight: -1}); err == nil {
		t.Error("created negative weight")
	}
	var route models.ModelWithProvider
	if err := CreateRoute(t.Context(), &route); err != nil || route.Weight != 1 {
		t.Errorf("legacy create weight=%d err=%v", route.Weight, err)
	}
	if err := UpdateRoute(t.Context(), route.ID, models.ModelWithProvider{Weight: -1}); err == nil {
		t.Error("updated to negative weight")
	}
	if got := routeGeneration.Load() - before; got != 1 {
		t.Errorf("expected only successful create to invalidate, got %d invalidations", got)
	}
}

func TestUpdateRouteCacheSessionPolicy(t *testing.T) {
	db := setupChatGPTSetupDB(t)
	first := seedSetupProvider(t, db, "first", consts.StyleChatGPT)
	second := seedSetupProvider(t, db, "second", consts.StyleChatGPT)
	ordinary := seedSetupProvider(t, db, "ordinary", consts.StyleOpenAI)
	route := models.ModelWithProvider{ProviderID: first.ID, TierPolicy: "fast", CacheSessionPolicy: "affinity"}
	requireNoError(t, CreateRoute(t.Context(), &route))
	requireNoError(t, UpdateRoute(t.Context(), route.ID, models.ModelWithProvider{ProviderID: second.ID}))
	before := routeGeneration.Load()
	for _, update := range []models.ModelWithProvider{
		{CacheSessionPolicy: "invalid"},
		{ProviderID: ordinary.ID, CacheSessionPolicy: "affinity"},
	} {
		if err := UpdateRoute(t.Context(), route.ID, update); err != ErrInvalidCacheSessionPolicy {
			t.Fatalf("policy %q: %v", update.CacheSessionPolicy, err)
		}
	}
	var saved models.ModelWithProvider
	requireNoError(t, db.First(&saved, route.ID).Error)
	if saved.ProviderID != second.ID || saved.TierPolicy != "fast" || saved.CacheSessionPolicy != "affinity" || routeGeneration.Load() != before {
		t.Fatal("failed update changed route or invalidated cache")
	}
}

func TestUpdateRoutePeakSemantics(t *testing.T) {
	db := setupChatGPTSetupDB(t)
	original := &models.PeakTerms{Enabled: true, Periods: []models.PeakPeriod{{Start: "09:00", End: "18:00", Multiplier: 1.5}}}
	replacement := &models.PeakTerms{Enabled: false}
	for _, tc := range []struct {
		name           string
		update         func(uint) error
		wantPeak       *models.PeakTerms
		wantProviderID uint
		wantWeight     int
	}{
		{"UpdateRoute moves provider", func(id uint) error {
			return UpdateRoute(t.Context(), id, models.ModelWithProvider{ModelID: 1, ProviderID: 2})
		}, original, 2, 4},
		{"UpdateRouteWithTier changes weight", func(id uint) error {
			return UpdateRouteWithTier(t.Context(), id, models.ModelWithProvider{Weight: 5}, nil, nil)
		}, original, 1, 5},
		{"UpdateRouteWithTier sets peak", func(id uint) error {
			return UpdateRouteWithTier(t.Context(), id, models.ModelWithProvider{Peak: replacement}, nil, nil)
		}, replacement, 1, 4},
		{"ReplaceRouteWithTier clears peak", func(id uint) error {
			return ReplaceRouteWithTier(t.Context(), id, models.ModelWithProvider{Weight: 5}, nil, nil)
		}, nil, 1, 5},
	} {
		t.Run(tc.name, func(t *testing.T) {
			route := models.ModelWithProvider{ModelID: 1, ProviderID: 1, Weight: 4, Peak: original}
			requireNoError(t, db.Create(&route).Error)
			before := routeGeneration.Load()
			requireNoError(t, tc.update(route.ID))
			var saved models.ModelWithProvider
			requireNoError(t, db.First(&saved, route.ID).Error)
			if !reflect.DeepEqual(saved.Peak, tc.wantPeak) || saved.ProviderID != tc.wantProviderID || saved.Weight != tc.wantWeight {
				t.Fatalf("peak=%+v provider=%d weight=%d", saved.Peak, saved.ProviderID, saved.Weight)
			}
			if got := routeGeneration.Load() - before; got != 1 {
				t.Fatalf("expected one cache invalidation, got %d", got)
			}
		})
	}
}

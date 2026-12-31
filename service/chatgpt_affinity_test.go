package service

import (
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/atopos31/llmio/consts"
	"github.com/atopos31/llmio/models"
)

func TestChatGPTSessionAffinityBatch(t *testing.T) {
	db, sub := setupSubscription(t)
	other := seedSetupProvider(t, db, "other", consts.StyleChatGPT)
	ordinary := seedSetupProvider(t, db, "ordinary", consts.StyleOpenAI)
	model := seedSetupModel(t, db, "base")
	removed := seedSetupModel(t, db, "removed")
	add := func(modelID, providerID uint, policy string) uint {
		t.Helper()
		route := models.ModelWithProvider{ModelID: modelID, ProviderID: providerID, CacheSessionPolicy: policy,
			Status: new(false), Weight: 3, TierPolicy: "standard", ExtraBody: map[string]any{"test": true}}
		requireNoError(t, db.Create(&route).Error)
		return route.ID
	}
	first := add(model.ID, sub.ID, "passthrough")
	legacy := add(model.ID, sub.ID, "passthrough")
	requireNoError(t, db.Model(&models.ModelWithProvider{}).Where("id = ?", legacy).Update("cache_session_policy", "").Error)
	add(model.ID, sub.ID, "affinity")
	add(model.ID, other.ID, "passthrough")
	add(model.ID, ordinary.ID, "passthrough")
	add(removed.ID, sub.ID, "passthrough")
	requireNoError(t, db.Delete(&removed).Error)
	deleted := add(model.ID, sub.ID, "passthrough")
	requireNoError(t, db.Delete(&models.ModelWithProvider{}, deleted).Error)
	ctx := t.Context()
	grant := time.Unix(100, 0)
	preview, err := PreviewChatGPTSessionAffinity(ctx, sub.ID, grant)
	requireNoError(t, err)
	if preview.Count != 2 || preview.Revision == "" {
		t.Fatalf("expected two eligible routes, got %d", preview.Count)
	}
	before := routeGeneration.Load()
	if n, err := EnableChatGPTSessionAffinity(ctx, sub.ID, grant.Add(time.Second), preview.Revision); !errors.Is(err, ErrChatGPTRoutesChanged) || n != 0 {
		t.Fatalf("preview reused across authorizations: updated=%d, err=%v", n, err)
	}
	requireNoError(t, db.Model(&models.ModelWithProvider{}).Where("id = ?", first).Update("weight", 7).Error)
	if n, err := EnableChatGPTSessionAffinity(ctx, sub.ID, grant, preview.Revision); !errors.Is(err, ErrChatGPTRoutesChanged) || n != 0 || routeGeneration.Load() != before {
		t.Fatalf("stale preview: updated=%d, err=%v", n, err)
	}
	load := func() []models.ModelWithProvider {
		t.Helper()
		var rows []models.ModelWithProvider
		requireNoError(t, db.Unscoped().Order("id").Find(&rows).Error)
		return rows
	}
	want := load()
	preview, err = PreviewChatGPTSessionAffinity(ctx, sub.ID, grant)
	requireNoError(t, err)
	n, err := EnableChatGPTSessionAffinity(ctx, sub.ID, grant, preview.Revision)
	requireNoError(t, err)
	if n != 2 || routeGeneration.Load() != before+1 {
		t.Fatalf("changed %d routes or failed to invalidate the route cache exactly once", n)
	}
	got := load()
	for i := range want {
		if want[i].ID == first || want[i].ID == legacy {
			want[i].CacheSessionPolicy = "affinity"
			want[i].UpdatedAt = got[i].UpdatedAt
		}
	}
	if !reflect.DeepEqual(want, got) {
		t.Fatal("batch changed unrelated routes or fields")
	}
}

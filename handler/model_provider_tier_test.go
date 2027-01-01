package handler

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/atopos31/llmio/consts"
	"github.com/atopos31/llmio/models"
	"github.com/atopos31/llmio/service"
)

func TestModelProviderCacheSessionDefaults(t *testing.T) {
	setupWritePathDB(t)
	t.Cleanup(service.InvalidateModelRouteCache)
	sub := models.Provider{Name: "subscription", Type: consts.StyleChatGPT}
	insertFixture(t, &sub)
	for _, tc := range []struct {
		policy *string
		want   string
	}{
		{nil, "affinity"},
		{new("passthrough"), "passthrough"},
		{new(""), "passthrough"},
	} {
		fields := map[string]any{"model_id": 1, "provider_id": sub.ID}
		if tc.policy != nil {
			fields["cache_session_policy"] = *tc.policy
		}
		route := createAssociation(t, fields)
		if route.CacheSessionPolicy != tc.want {
			t.Fatalf("created policy = %q, want %q", route.CacheSessionPolicy, tc.want)
		}
		if edited := updateAssociation(t, route.ID, map[string]any{"weight": 2}, 200); edited.CacheSessionPolicy != tc.want {
			t.Fatalf("unrelated edit changed policy to %q", edited.CacheSessionPolicy)
		}
	}
}

func TestModelProviderCacheSessionPolicy(t *testing.T) {
	setupWritePathDB(t)
	t.Cleanup(service.InvalidateModelRouteCache)
	sub := models.Provider{Name: "subscription", Type: consts.StyleChatGPT}
	insertFixture(t, &sub)
	for _, value := range []any{nil, false, 1, "unknown", "Affinity"} {
		postAssociation(t, map[string]any{"model_id": 1, "provider_id": sub.ID, "cache_session_policy": value}, 400, nil)
	}
	postAssociation(t, map[string]any{"model_id": 1, "provider_id": 1, "cache_session_policy": "affinity"}, 400, nil)
	var data map[string]any
	postAssociation(t, map[string]any{
		"model_id": 1, "provider_id": sub.ID, "provider_name": "upstream", "cache_session_policy": "affinity",
	}, 200, &data)
	if data["CacheSessionPolicy"] != "affinity" {
		t.Fatalf("create policy: %v", data["CacheSessionPolicy"])
	}
	req := httptest.NewRequest(http.MethodGet, associationsPath+"?model_id=1", nil)
	var routes []models.ModelWithProvider
	checkEnvelope(t, "list associations", callHandler(GetModelProviders, req), 200, 200, &routes)
	if len(routes) != 1 || routes[0].CacheSessionPolicy != "affinity" {
		t.Fatal("list did not return the affinity association")
	}
	id := routes[0].ID
	for _, tc := range []struct {
		fields map[string]any
		code   int
		want   string
	}{
		{map[string]any{"weight": 3}, 200, "affinity"},
		{map[string]any{"cache_session_policy": nil}, 400, "affinity"},
		{map[string]any{"cache_session_policy": "invalid"}, 400, "affinity"},
		{map[string]any{"provider_id": 1, "cache_session_policy": "affinity"}, 400, "affinity"},
		{map[string]any{"cache_session_policy": ""}, 200, "passthrough"},
		{map[string]any{"cache_session_policy": "affinity"}, 200, "affinity"},
		{map[string]any{"cache_session_policy": "passthrough"}, 200, "passthrough"},
		{map[string]any{"cache_session_policy": "affinity"}, 200, "affinity"},
	} {
		putAssociation(t, id, tc.fields, tc.code)
		meta, err := service.ProvidersWithMetaBymodelsName(t.Context(), consts.StyleOpenAIRes, service.Before{Model: "gpt-4o"})
		if err != nil {
			t.Fatal(err)
		}
		route := meta.ModelWithProviderMap[id]
		if route.ProviderID != sub.ID || route.CacheSessionPolicy != tc.want {
			t.Fatalf("update %v: provider=%d policy=%q", tc.fields, route.ProviderID, route.CacheSessionPolicy)
		}
	}
	moved := updateAssociation(t, id, map[string]any{"provider_id": 1}, 200)
	if moved.ProviderID != 1 || moved.CacheSessionPolicy != "passthrough" {
		t.Fatalf("moved provider=%d policy=%q", moved.ProviderID, moved.CacheSessionPolicy)
	}
	requireNoError(t, models.DB.Model(&moved).Update("cache_session_policy", "").Error)
	putAssociation(t, id, map[string]any{"weight": 2}, 200)
	ordinary := createAssociation(t, map[string]any{"model_id": 1, "provider_id": 1})
	if ordinary.CacheSessionPolicy != "passthrough" {
		t.Fatalf("default policy: %q", ordinary.CacheSessionPolicy)
	}
}

func TestModelProviderTierPolicy(t *testing.T) {
	setupWritePathDB(t)
	t.Cleanup(service.InvalidateModelRouteCache)
	sub := models.Provider{Name: "subscription", Type: consts.StyleChatGPT}
	insertFixture(t, &sub)
	for _, bad := range []map[string]any{
		{"provider_id": sub.ID, "tier_policy": "unknown"},
		{"provider_id": sub.ID, "tier_policy": nil},
		{"provider_id": sub.ID, "fast_fallback": nil},
		{"provider_id": sub.ID, "tier_policy": "standard", "fast_fallback": true},
		{"provider_id": 1, "tier_policy": "client"},
		{"provider_id": 1, "fast_fallback": true},
	} {
		bad["model_id"] = 1
		postAssociation(t, bad, 400, nil)
	}
	var data map[string]any
	w := postAssociation(t, map[string]any{
		"provider_id": sub.ID, "model_id": 1, "provider_name": "upstream",
		"tier_policy": "prefer_fast", "fast_fallback": true,
	}, 200, &data)
	if data["TierPolicy"] != "prefer_fast" || data["FastFallback"] != true {
		t.Fatalf("unexpected create response: %s", w.Body.String())
	}
	for _, tc := range []struct {
		fields   map[string]any
		code     int
		policy   string
		fallback bool
	}{
		{map[string]any{"weight": 3}, 200, "prefer_fast", true},
		{map[string]any{"provider_id": 1, "tier_policy": nil}, 400, "prefer_fast", true},
		{map[string]any{"provider_id": 1, "fast_fallback": nil}, 400, "prefer_fast", true},
		{map[string]any{"provider_id": 1, "tier_policy": "fast"}, 400, "prefer_fast", true},
		{map[string]any{"tier_policy": "standard"}, 400, "prefer_fast", true},
		{map[string]any{"tier_policy": "fast"}, 200, "fast", true},
		{map[string]any{"fast_fallback": false}, 200, "fast", false},
		{map[string]any{"tier_policy": ""}, 200, "", false},
	} {
		putAssociation(t, 1, tc.fields, tc.code)
		meta, err := service.ProvidersWithMetaBymodelsName(t.Context(), consts.StyleOpenAIRes, service.Before{Model: "gpt-4o"})
		if err != nil {
			t.Fatal(err)
		}
		route := meta.ModelWithProviderMap[1]
		if route.ProviderID != sub.ID || route.TierPolicy != tc.policy || route.FastFallback != tc.fallback {
			t.Fatalf("update %v: provider=%d policy=%q fallback=%v", tc.fields, route.ProviderID, route.TierPolicy, route.FastFallback)
		}
	}
	// The edit form explicitly clears both fields when moving off a
	// subscription. This must work even when the previous policy was forced.
	for _, fields := range []map[string]any{
		{"tier_policy": "fast", "fast_fallback": true},
		{"provider_id": 1, "tier_policy": "", "fast_fallback": false},
		{"weight": 2},
		{"provider_id": sub.ID, "tier_policy": "prefer_fast", "fast_fallback": true},
		{"provider_id": 1}, // legacy client explicitly moves the route, omitting speed
	} {
		putAssociation(t, 1, fields, 200)
	}
	moved := storedAssociation(t, 1)
	if moved.ProviderID != 1 || moved.FastFallback || moved.TierPolicy != "" {
		t.Fatalf("ordinary route retained subscription settings: %d %q %v", moved.ProviderID, moved.TierPolicy, moved.FastFallback)
	}
}

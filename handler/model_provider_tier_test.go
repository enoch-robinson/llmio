package handler

import (
	"testing"

	"github.com/atopos31/llmio/consts"
	"github.com/atopos31/llmio/models"
	"github.com/atopos31/llmio/service"
)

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

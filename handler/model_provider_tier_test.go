package handler

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/atopos31/llmio/consts"
	"github.com/atopos31/llmio/models"
	"github.com/atopos31/llmio/service"
	"github.com/gin-gonic/gin"
)

func TestModelProviderTierPolicy(t *testing.T) {
	setupWritePathDB(t)
	t.Cleanup(service.InvalidateModelRouteCache)
	sub := models.Provider{Name: "subscription", Type: consts.StyleChatGPT}
	if err := models.DB.Create(&sub).Error; err != nil {
		t.Fatal(err)
	}
	const path = "/api/model-providers"
	for _, bad := range []map[string]any{
		{"provider_id": sub.ID, "tier_policy": "unknown"},
		{"provider_id": sub.ID, "tier_policy": nil},
		{"provider_id": sub.ID, "fast_fallback": nil},
		{"provider_id": sub.ID, "tier_policy": "standard", "fast_fallback": true},
		{"provider_id": 1, "tier_policy": "client"},
		{"provider_id": 1, "fast_fallback": true},
	} {
		bad["model_id"] = 1
		if w := doJSON(t, CreateModelProvider, http.MethodPost, path, bad, nil); envelopeCode(t, w) != 400 {
			t.Fatalf("accepted invalid configuration %v", bad)
		}
	}
	w := doJSON(t, CreateModelProvider, http.MethodPost, path, map[string]any{
		"provider_id": sub.ID, "model_id": 1, "provider_name": "upstream",
		"tier_policy": "prefer_fast", "fast_fallback": true,
	}, nil)
	var response struct{ Data map[string]any }
	if envelopeCode(t, w) != 200 || json.Unmarshal(w.Body.Bytes(), &response) != nil ||
		response.Data["TierPolicy"] != "prefer_fast" || response.Data["FastFallback"] != true {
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
		w := doJSON(t, UpdateModelProvider, http.MethodPut, path+"/1", tc.fields, gin.Params{{Key: "id", Value: "1"}})
		if envelopeCode(t, w) != tc.code {
			t.Fatalf("update %v: %s", tc.fields, w.Body.String())
		}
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
		w := doJSON(t, UpdateModelProvider, http.MethodPut, path+"/1", fields, gin.Params{{Key: "id", Value: "1"}})
		if envelopeCode(t, w) != 200 {
			t.Fatalf("move to ordinary provider: %v: %s", fields, w.Body.String())
		}
	}
	var moved models.ModelWithProvider
	if err := models.DB.First(&moved, 1).Error; err != nil || moved.ProviderID != 1 || moved.FastFallback || moved.TierPolicy != "" {
		t.Fatalf("ordinary route retained subscription settings: %d %q %v %v", moved.ProviderID, moved.TierPolicy, moved.FastFallback, err)
	}
}

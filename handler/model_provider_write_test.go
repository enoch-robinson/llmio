package handler

import (
	"net/http"
	"strconv"
	"testing"

	"github.com/atopos31/llmio/consts"
	"github.com/atopos31/llmio/models"
	"github.com/gin-gonic/gin"
)

func createAssociation(t *testing.T, fields map[string]any) models.ModelWithProvider {
	t.Helper()
	w := doJSON(t, CreateModelProvider, http.MethodPost, "/api/model-providers", fields, nil)
	var result struct {
		Code int
		Data models.ModelWithProvider
	}
	decodeEnvelope(t, w, &result)
	if w.Code != http.StatusOK || result.Code != http.StatusOK || result.Data.ID == 0 {
		t.Fatalf("create %v: HTTP %d, body=%s", fields, w.Code, w.Body.String())
	}
	return result.Data
}

func updateAssociation(t *testing.T, id uint, fields map[string]any, wantCode int) models.ModelWithProvider {
	t.Helper()
	key := strconv.FormatUint(uint64(id), 10)
	w := doJSON(t, UpdateModelProvider, http.MethodPut, "/api/model-providers/"+key, fields, gin.Params{{Key: "id", Value: key}})
	wantStatus := http.StatusOK
	if wantCode == http.StatusInternalServerError {
		wantStatus = http.StatusInternalServerError
	}
	if code := envelopeCode(t, w); w.Code != wantStatus || code != wantCode {
		t.Fatalf("update %v: want HTTP %d code %d, got HTTP %d body=%s", fields, wantStatus, wantCode, w.Code, w.Body.String())
	}
	return storedAssociation(t, id)
}

func storedAssociation(t *testing.T, id uint) models.ModelWithProvider {
	t.Helper()
	var stored models.ModelWithProvider
	if err := models.DB.First(&stored, id).Error; err != nil {
		t.Fatal(err)
	}
	return stored
}

func TestModelProviderWeight(t *testing.T) {
	setupWritePathDB(t)
	for _, weight := range []any{0, -1, nil} {
		w := doJSON(t, CreateModelProvider, http.MethodPost, "/api/model-providers", map[string]any{
			"model_id": 1, "provider_id": 1, "weight": weight,
		}, nil)
		if code := envelopeCode(t, w); w.Code != http.StatusOK || code != http.StatusBadRequest {
			t.Errorf("create weight %v: HTTP %d, body=%s", weight, w.Code, w.Body.String())
		}
	}
	created := createAssociation(t, map[string]any{"model_id": 1, "provider_id": 1, "provider_name": "original"})
	var weights []int
	if err := models.DB.Model(&models.ModelWithProvider{}).Pluck("weight", &weights).Error; err != nil {
		t.Fatal(err)
	}
	if created.Weight != 1 || len(weights) != 1 || weights[0] != 1 {
		t.Fatalf("expected one route with weight 1, response=%d stored=%v", created.Weight, weights)
	}
	for _, tc := range []struct {
		fields map[string]any
		code   int
	}{
		{map[string]any{"weight": 6}, http.StatusOK},
		{map[string]any{"provider_name": "original"}, http.StatusOK},
		{map[string]any{"weight": 0, "provider_name": "invalid"}, http.StatusBadRequest},
		{map[string]any{"weight": -1, "provider_name": "invalid"}, http.StatusBadRequest},
		{map[string]any{"weight": nil, "provider_name": "invalid"}, http.StatusBadRequest},
	} {
		stored := updateAssociation(t, created.ID, tc.fields, tc.code)
		if stored.Weight != 6 || stored.ProviderModel != "original" {
			t.Fatalf("update %v: weight=%d provider_model=%q", tc.fields, stored.Weight, stored.ProviderModel)
		}
	}
}

func TestUpdateModelProviderRollsBackFailedPeakClear(t *testing.T) {
	setupWritePathDB(t)
	sub := models.Provider{Name: "subscription", Type: consts.StyleChatGPT}
	if err := models.DB.Create(&sub).Error; err != nil {
		t.Fatal(err)
	}
	seed := models.ModelWithProvider{
		ModelID: 1, ProviderID: sub.ID, ProviderModel: "old", Weight: 3,
		TierPolicy: "fast", FastFallback: true, Peak: &models.PeakTerms{Enabled: true},
	}
	if err := models.DB.Create(&seed).Error; err != nil {
		t.Fatal(err)
	}
	if err := models.DB.Exec(`CREATE TRIGGER reject_clear BEFORE UPDATE OF peak ON model_with_providers
		WHEN NEW.peak IS NULL BEGIN SELECT RAISE(ABORT, 'peak clear rejected'); END`).Error; err != nil {
		t.Fatal(err)
	}
	for _, fields := range []map[string]any{{}, {"peak": nil}} {
		fields["provider_name"], fields["weight"] = "new", 7
		fields["tier_policy"], fields["fast_fallback"] = "", false
		stored := updateAssociation(t, seed.ID, fields, http.StatusInternalServerError)
		if stored.ProviderModel != "old" || stored.Weight != 3 || stored.TierPolicy != "fast" || !stored.FastFallback || stored.Peak == nil || !stored.Peak.Enabled {
			t.Fatalf("partial update after failed peak clear %v: %+v", fields, stored)
		}
	}
}

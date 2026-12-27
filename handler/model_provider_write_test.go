package handler

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/atopos31/llmio/consts"
	"github.com/atopos31/llmio/models"
)

const associationsPath = "/api/model-providers"

func postAssociation(t *testing.T, fields map[string]any, code int, data any) *httptest.ResponseRecorder {
	t.Helper()
	req := jsonRequest(t, http.MethodPost, associationsPath, fields)
	w := callHandler(CreateModelProvider, req)
	checkEnvelope(t, fmt.Sprintf("POST %s %v", associationsPath, fields), w, 200, code, data)
	return w
}

func createAssociation(t *testing.T, fields map[string]any) models.ModelWithProvider {
	t.Helper()
	var created models.ModelWithProvider
	w := postAssociation(t, fields, 200, &created)
	if created.ID == 0 {
		t.Fatalf("create %v: missing ID, HTTP %d, body=%s", fields, w.Code, w.Body)
	}
	return created
}

func putAssociation(t *testing.T, id uint, fields map[string]any, code int) {
	t.Helper()
	key := uintString(id)
	req := jsonRequest(t, http.MethodPut, associationsPath+"/"+key, fields)
	w := callHandler(UpdateModelProvider, req, idParam(key))
	checkEnvelope(t, fmt.Sprintf("PUT %s %v", req.RequestURI, fields), w, apiStatus(code), code, nil)
}

func updateAssociation(t *testing.T, id uint, fields map[string]any, code int) models.ModelWithProvider {
	t.Helper()
	putAssociation(t, id, fields, code)
	return storedAssociation(t, id)
}

func associationByProviderModel(t *testing.T, name string) models.ModelWithProvider {
	t.Helper()
	var row models.ModelWithProvider
	if err := models.DB.Where("provider_model = ?", name).First(&row).Error; err != nil {
		t.Fatalf("load association for %q: %v", name, err)
	}
	return row
}

func storedAssociation(t *testing.T, id uint) models.ModelWithProvider {
	t.Helper()
	var stored models.ModelWithProvider
	if err := models.DB.First(&stored, id).Error; err != nil {
		t.Fatalf("load association %d: %v", id, err)
	}
	return stored
}

func TestModelProviderWeight(t *testing.T) {
	setupWritePathDB(t)
	for _, weight := range []any{0, -1, nil} {
		t.Run(fmt.Sprintf("weight=%v", weight), func(t *testing.T) {
			postAssociation(t, map[string]any{
				"model_id": 1, "provider_id": 1, "weight": weight,
			}, 400, nil)
		})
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
	setupWritePathDBWithMode(t, defaultSQLite)
	sub := models.Provider{Name: "subscription", Type: consts.StyleChatGPT}
	insertFixture(t, &sub)
	seed := models.ModelWithProvider{
		ModelID: 1, ProviderID: sub.ID, ProviderModel: "old", Weight: 3,
		TierPolicy: "fast", FastFallback: true, Peak: &models.PeakTerms{Enabled: true},
	}
	insertFixture(t, &seed)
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

package handler

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/atopos31/llmio/models"
	"github.com/atopos31/llmio/service"
)

func setupAuthKeysDB(t *testing.T) {
	t.Helper()
	setupHandlerDB(t, &models.AuthKey{})
	service.InvalidateAuthKeyCache()
	t.Cleanup(service.InvalidateAuthKeyCache)
}

func putAuthKey(t *testing.T, id uint, body any, code int) *httptest.ResponseRecorder {
	t.Helper()
	key := uintString(id)
	req := jsonRequest(t, http.MethodPut, "/api/auth-keys/"+key, body)
	w := callHandler(UpdateAuthKey, req, idParam(key))
	checkEnvelope(t, "PUT "+req.RequestURI, w, apiStatus(code), code, nil)
	return w
}

func storedAuthKey(t *testing.T, id uint) models.AuthKey {
	t.Helper()
	var row models.AuthKey
	if err := models.DB.First(&row, id).Error; err != nil {
		t.Fatalf("load auth key %d: %v", id, err)
	}
	return row
}

func TestCreateAuthKeyDefaultsMissingStatusToDisabled(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status *bool
		want   bool
	}{
		{name: "omitted"},
		{name: "explicit true", status: new(true), want: true},
		{name: "explicit false", status: new(false)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			setupAuthKeysDB(t)
			body := map[string]any{"name": "project", "allow_all": true}
			if tc.status != nil {
				body["status"] = *tc.status
			}
			var created models.AuthKey
			checkAPI(t, CreateAuthKey, http.MethodPost, "/api/auth-keys", body, 200, &created)
			stored := storedAuthKey(t, created.ID)
			if stored.Status == nil || *stored.Status != tc.want {
				t.Fatalf("stored status = %v, want %v", stored.Status, tc.want)
			}
			if created.Status == nil || *created.Status != tc.want {
				t.Fatalf("returned status = %v, want %v", created.Status, tc.want)
			}
		})
	}
}

func TestGetAuthKeysStatusFilterMatchesLegacyNullStatus(t *testing.T) {
	setupAuthKeysDB(t)
	legacy := models.AuthKey{Name: "legacy", Key: "sk-secret-legacy", Status: nil}
	if err := models.DB.Omit("status").Create(&legacy).Error; err != nil {
		t.Fatal(err)
	}
	if err := models.DB.Exec("UPDATE auth_keys SET status = NULL WHERE id = ?", legacy.ID).Error; err != nil {
		t.Fatal(err)
	}
	insertFixture(t, &models.AuthKey{Name: "active", Key: "sk-secret-active", Status: new(true)})

	for query, want := range map[string][]string{
		"?status=active":   {"active"},
		"?status=inactive": {"legacy"},
	} {
		req := httptest.NewRequest(http.MethodGet, "/api/auth-keys"+query, nil)
		w := callHandler(GetAuthKeys, req)

		var data struct {
			Data []models.AuthKey
		}
		checkEnvelope(t, query, w, 200, 200, &data)
		var names []string
		for _, row := range data.Data {
			names = append(names, row.Name)
		}
		slices.Sort(names)
		if !slices.Equal(names, want) {
			t.Fatalf("filter %q: got %v, want %v", query, names, want)
		}
	}
}

func TestUpdateAuthKeyModelPermissions(t *testing.T) {
	for _, tc := range []struct {
		name string
		body map[string]any
		want []string
	}{
		{"omitted", map[string]any{"name": "renamed"}, []string{"m1"}},
		{"null", map[string]any{"name": "renamed", "models": nil}, []string{"m1"}},
		{"replace", map[string]any{"name": "renamed", "models": []string{" m2 ", "m2"}}, []string{"m2"}},
		{"clear", map[string]any{"name": "renamed", "models": []string{}}, []string{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			setupAuthKeysDB(t)
			seed := models.AuthKey{Name: "original", AllowAll: new(false), Models: []string{"m1"}}
			insertFixture(t, &seed)
			putAuthKey(t, seed.ID, tc.body, 200)
			got := storedAuthKey(t, seed.ID)
			if got.Name != "renamed" || got.AllowAll == nil || *got.AllowAll {
				t.Fatal("expected renamed key to remain restricted")
			}
			if !slices.Equal(got.Models, tc.want) {
				t.Fatalf("models=%v, want %v", got.Models, tc.want)
			}
		})
	}
}

func TestUpdateAuthKeyClearsExpiresAtomically(t *testing.T) {
	for _, tc := range []struct {
		name      string
		payload   map[string]any
		expiresAt *time.Time
	}{
		{name: "omitted", payload: map[string]any{"name": "renamed", "io_log": true, "allow_all": true}},
		{name: "explicit null", payload: map[string]any{"name": "renamed", "status": true, "io_log": true, "allow_all": true, "expires_at": nil}},
		{name: "new value", payload: map[string]any{"name": "renamed", "status": true, "io_log": true, "allow_all": true, "expires_at": "2035-01-01T00:00:00Z"}, expiresAt: new(time.Date(2035, 1, 1, 0, 0, 0, 0, time.UTC))},
	} {
		t.Run(tc.name, func(t *testing.T) {
			setupAuthKeysDB(t)
			seed := models.AuthKey{
				Name: "original", Key: "sk-secret-original", Status: new(true), IOLog: new(false),
				AllowAll: new(true), Models: []string{"m1"}, ExpiresAt: new(time.Now().Add(48 * time.Hour)),
			}
			insertFixture(t, &seed)

			putAuthKey(t, seed.ID, tc.payload, 200)
			stored := storedAuthKey(t, seed.ID)
			if stored.Name != "renamed" || stored.Status == nil || !*stored.Status || stored.IOLog == nil || !*stored.IOLog {
				t.Fatalf("update not applied: %+v", stored)
			}
			if tc.expiresAt == nil {
				if stored.ExpiresAt != nil {
					t.Fatalf("expires_at = %v, want cleared", stored.ExpiresAt)
				}
			} else if stored.ExpiresAt == nil || !stored.ExpiresAt.Equal(*tc.expiresAt) {
				t.Fatalf("expires_at = %v, want %v", stored.ExpiresAt, *tc.expiresAt)
			}
		})
	}
}

func TestUpdateAuthKeyRollsBackFailedUpdateKeepingCache(t *testing.T) {
	setupAuthKeysDB(t)
	seed := models.AuthKey{
		Name: "original", Key: "sk-secret-original", Status: new(true), IOLog: new(false),
		AllowAll: new(true), Models: []string{"m1"}, ExpiresAt: new(time.Date(2035, 1, 1, 0, 0, 0, 0, time.UTC)),
	}
	insertFixture(t, &seed)

	cached, err := service.GetAuthKey(t.Context(), seed.Key)
	if err != nil || cached.ID != seed.ID {
		t.Fatalf("preload cache: %v %v", cached, err)
	}

	if err := models.DB.Exec(`CREATE TRIGGER reject_auth_key_update BEFORE UPDATE OF name ON auth_keys
		BEGIN SELECT RAISE(ABORT, 'update rejected'); END`).Error; err != nil {
		t.Fatal(err)
	}

	for _, payload := range []map[string]any{
		{"name": "renamed", "status": true, "io_log": true, "allow_all": true},
		{"name": "renamed", "status": true, "io_log": true, "allow_all": true, "expires_at": nil},
	} {
		w := putAuthKey(t, seed.ID, payload, http.StatusInternalServerError)
		if strings.Contains(w.Body.String(), "sk-secret") {
			t.Fatal("error response leaked key")
		}
		stored := storedAuthKey(t, seed.ID)
		if stored.Name != "original" || stored.IOLog == nil || *stored.IOLog || stored.ExpiresAt == nil || !stored.ExpiresAt.Equal(*seed.ExpiresAt) {
			t.Fatalf("partial update after failure %v: %+v", payload, stored)
		}
	}

	if err := models.DB.Exec(`DROP TRIGGER reject_auth_key_update`).Error; err != nil {
		t.Fatal(err)
	}
	cached, err = service.GetAuthKey(t.Context(), seed.Key)
	if err != nil {
		t.Fatalf("reload cache: %v", err)
	}
	if cached.Name != "original" || cached.IOLog == nil || *cached.IOLog {
		t.Fatalf("cache invalidated by failed update: %+v", cached)
	}

	putAuthKey(t, seed.ID, map[string]any{"name": "renamed", "status": true, "io_log": true, "allow_all": true}, 200)
	cached, err = service.GetAuthKey(t.Context(), seed.Key)
	if err != nil {
		t.Fatalf("reload cache: %v", err)
	}
	if cached.Name != "renamed" || cached.IOLog == nil || !*cached.IOLog || cached.ExpiresAt != nil {
		t.Fatalf("cache not refreshed after commit: %+v", cached)
	}
}

func TestToggleAuthKeyStatusHandlesLegacyNullStatus(t *testing.T) {
	setupAuthKeysDB(t)
	legacy := models.AuthKey{Name: "legacy", Key: "sk-secret-legacy", AllowAll: new(true)}
	insertFixture(t, &legacy)
	if err := models.DB.Exec("UPDATE auth_keys SET status = NULL WHERE id = ?", legacy.ID).Error; err != nil {
		t.Fatal(err)
	}

	key := uintString(legacy.ID)
	for _, want := range []bool{true, false} {
		req := jsonRequest(t, http.MethodPatch, "/api/auth-keys/"+key+"/status", nil)
		w := callHandler(ToggleAuthKeyStatus, req, idParam(key))
		var returned models.AuthKey
		checkEnvelope(t, "PATCH status", w, 200, 200, &returned)
		if returned.Status == nil || *returned.Status != want {
			t.Fatalf("returned status = %v, want %v", returned.Status, want)
		}
		stored := storedAuthKey(t, legacy.ID)
		if stored.Status == nil || *stored.Status != want {
			t.Fatalf("stored status = %v, want %v", stored.Status, want)
		}
	}
}

func TestGetAuthKeysList(t *testing.T) {
	setupOpenCodeModelsDB(t)
	now := time.Now()
	for _, key := range []models.AuthKey{
		{Name: "disabled", Status: new(false)},
		{Name: "expired", Status: new(true), ExpiresAt: new(now.Add(-time.Hour).In(time.FixedZone("east", 12*3600)))},
		{Name: "unset"},
		{Name: "future", Status: new(true), ExpiresAt: new(now.Add(time.Hour).In(time.FixedZone("west", -10*3600)))},
		{Name: "never", Status: new(true)},
		{Name: "deleted", Status: new(true)},
	} {
		key.Key = "sk-secret-" + key.Name
		insertFixture(t, &key)
		if key.Name == "deleted" {
			if err := models.DB.Delete(&key).Error; err != nil {
				t.Fatal(err)
			}
		}
	}
	all := []string{"admin", "disabled", "expired", "future", "never", "unset"}
	for query, want := range map[string][]string{
		"": all, "?usable=false": all, "?usable=true": {"future", "never"},
	} {
		req := httptest.NewRequest("GET", "/api/auth-keys/list"+query, nil)
		w := callHandler(GetAuthKeysList, req)
		if strings.Contains(w.Body.String(), "sk-secret") {
			t.Fatalf("sensitive key list for %q", query)
		}
		var data []struct {
			ID   uint
			Name string
		}
		checkEnvelope(t, req.RequestURI, w, 200, 200, &data)
		var names []string
		for _, item := range data {
			if (item.ID == 0) != (item.Name == "admin") {
				t.Fatalf("unexpected synthetic ID for %q", item.Name)
			}
			names = append(names, item.Name)
		}
		slices.Sort(names)
		if !slices.Equal(names, want) {
			t.Fatalf("list %q: got %v, want %v", query, names, want)
		}
	}
}

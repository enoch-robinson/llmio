package handler

import (
	"encoding/json"
	"net/http/httptest"
	"reflect"
	"testing"

	"github.com/atopos31/llmio/middleware"
	"github.com/atopos31/llmio/models"
	"github.com/atopos31/llmio/privacy"
	"github.com/atopos31/llmio/service"
	"github.com/gin-gonic/gin"
)

func TestPrivacyRevisionLimits(t *testing.T) {
	cfg := setupPrivacy(t, "https://private.example.test")
	dest, err := service.PrivacyDestinations(models.DB)
	if err != nil || len(dest) != 1 {
		t.Fatalf("test destination: %v", err)
	}
	dest[0].Domain = "internal"
	cfg.Destinations = dest
	cfg.RetentionDays = 17
	cfg.Audit = privacy.AuditSettings{Level: "original", Days: 3, OriginalHours: 12, Limit: 5, Context: 10, Separate: true}
	p := &cfg.Policies[0]
	p.Bind = privacy.Binding{Providers: []uint{1}, Associations: []uint{1}, Keys: []uint{42}, Models: []string{"m-test"}}
	p.Domains = []string{"internal", "partner"}
	p.Associations = []uint{1, 2}
	p.AllowUnchecked = []string{"image"}
	p.UncheckedDomains = []string{"internal"}
	p.Actions = map[string]privacy.Action{
		"EMAIL": {Action: "trusted_only", Domains: []string{"partner"}},
		"TOKEN": {Action: "block"},
	}
	p.Rules = []privacy.Rule{{Kind: "PROJECT", Word: "private-word"}}
	p.Allow = map[string][]string{"EMAIL": {"private@example.test"}}
	p.FieldAllow = []privacy.FieldException{{ID: "other", Path: "/note", Kind: "EMAIL", Value: "other@example.test"}}
	p.Tools = []privacy.Permission{{Tool: "send", Path: "/to", Kind: "TOKEN"}}
	p.HexCredentialFields = []string{"ticket"}
	publish(t, cfg)
	// Keeping the action does not imply its detector is still enabled.
	next := privacy.Default()
	next.Policies[0].Mode = "enforce"
	next.Policies[0].Secrets = false
	next.Policies[0].Infrastructure = true
	next.Policies[0].Actions = p.Actions
	next.Policies = append(next.Policies, privacy.Policy{Name: "credentials", Mode: "off", Secrets: true})
	publish(t, next)
	current := service.PrivacyEngine()
	revisions := func() []models.PrivacyRevision {
		t.Helper()
		var rows []models.PrivacyRevision
		if err := models.DB.Order("version").Find(&rows).Error; err != nil {
			t.Fatal(err)
		}
		return rows
	}
	before := revisions()

	router := gin.New()
	RegisterPrivacy(router.Group("/api", middleware.Auth("admin")), true)
	RegisterPrivacy(router.Group("/disabled"), false)
	disabled := httptest.NewRecorder()
	router.ServeHTTP(disabled, httptest.NewRequest("GET", "/disabled/privacy/policies/1/limits", nil))
	if disabled.Code != 403 || disabled.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("limits must be unavailable without a configured admin token")
	}
	get := func(version, token string, status int) string {
		t.Helper()
		req := httptest.NewRequest("GET", "/api/privacy/policies/"+version+"/limits", nil)
		req.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		if w.Code != status {
			t.Fatalf("version %s: got %d, want %d", version, w.Code, status)
		}
		if status != 401 && w.Header().Get("Cache-Control") != "no-store" {
			t.Fatal("missing no-store")
		}
		return w.Body.String()
	}
	check := func(version, want string) {
		t.Helper()
		var actual, expected any
		if json.Unmarshal([]byte(get(version, "admin", 200)), &actual) != nil ||
			json.Unmarshal([]byte(want), &expected) != nil || !reflect.DeepEqual(actual, expected) {
			t.Fatalf("version %s: response does not match exact limits allowlist", version)
		}
	}
	check("1", `{"code":200,"message":"success","data":{"version":1,
		"retention_days":17,"audit":{"level":"original","days":3,"original_hours":12},"policies":[{
		"name":"default","mode":"enforce","secrets":true,"personal":true,
		"bind":{"provider_ids":[1],"association_ids":[1],"auth_key_ids":[42],"models":["m-test"]},
		"domains":["internal","partner"],"association_ids":[1,2],
		"allow_unchecked":["image"],"unchecked_domains":["internal"],
		"actions":{"EMAIL":{"action":"trusted_only","domains":["partner"]}}
	}],"destinations":[{"provider_id":1,"domain":"internal"}]}}`)
	const second = `{"code":200,"message":"success","data":{"version":2,
		"retention_days":30,"audit":{"level":"","days":0,"original_hours":0},
		"policies":[{"name":"default","mode":"enforce","bind":{},"infrastructure":true,
			"actions":{"EMAIL":{"action":"trusted_only","domains":["partner"]}}},
			{"name":"credentials","mode":"off","bind":{},"secrets":true}],"destinations":[]}}`
	check("2", second)
	get("1", "wrong", 401)
	for _, v := range []string{"0", "-1", "abc", "1.5", "18446744073709551616"} {
		get(v, "admin", 400)
	}
	get("3", "admin", 404)
	if service.PrivacyEngine() != current || current.Version != 2 || !reflect.DeepEqual(before, revisions()) {
		t.Fatal("limits lookup changed active policy or revision history")
	}
	if err := models.DB.Model(&models.PrivacyRevision{}).Where("version = ?", 1).Update("payload", []byte("broken")).Error; err != nil {
		t.Fatal(err)
	}
	if get("1", "admin", 503) != "" {
		t.Fatal("unreadable revision returned diagnostic data")
	}
	check("2", second)
}

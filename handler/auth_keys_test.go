package handler

import (
	"encoding/json"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/atopos31/llmio/models"
	"github.com/gin-gonic/gin"
)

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
		if err := models.DB.Create(&key).Error; err != nil {
			t.Fatal(err)
		}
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
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest("GET", "/api/auth-keys/list"+query, nil)
		GetAuthKeysList(c)
		var resp struct {
			Code int
			Data []struct {
				ID   uint
				Name string
			}
		}
		if json.Unmarshal(w.Body.Bytes(), &resp) != nil || resp.Code != 200 || strings.Contains(w.Body.String(), "sk-secret") {
			t.Fatalf("unexpected or sensitive key list for %q", query)
		}
		var names []string
		for _, item := range resp.Data {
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

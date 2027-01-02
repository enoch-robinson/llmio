package handler

import (
	"net/http"
	"sync"
	"testing"

	"github.com/atopos31/llmio/models"
	"github.com/gin-gonic/gin"
)

func TestConfigWritesKeepOneActiveValue(t *testing.T) {
	setupGuardedHandlerDB(t, &models.Config{})
	const key = "review_setting"
	var wg sync.WaitGroup
	for range 6 {
		wg.Go(func() {
			req := jsonRequest(t, http.MethodPut, "/api/config/"+key, ConfigValueRequest{Value: "initial"})
			w := callHandler(UpdateConfigByKey, req, gin.Param{Key: "key", Value: key})
			if w.Code != http.StatusOK {
				t.Errorf("write returned %d", w.Code)
			}
		})
	}
	wg.Wait()
	var rows []models.Config
	requireNoError(t, models.DB.Where("key = ?", key).Find(&rows).Error)
	if len(rows) != 1 || rows[0].Value != "initial" {
		t.Fatalf("unexpected config rows: %v", rows)
	}
	insertFixture(t, &models.Config{Key: key, Value: "legacy"})
	requireNoError(t, models.SaveConfigValue(t.Context(), key, "new"))
	var stale int64
	requireNoError(t, models.DB.Model(&models.Config{}).Where("key = ? AND value <> ?", key, "new").Count(&stale).Error)
	if stale != 0 {
		t.Fatalf("%d stale rows after save", stale)
	}
}

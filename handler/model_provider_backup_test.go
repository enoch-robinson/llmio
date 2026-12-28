package handler

import (
	"net/http"
	"testing"

	"github.com/atopos31/llmio/models"
)

// 备用标记的透传链路：请求体里的 backup 必须原样落到 model_with_providers.backup，
// 增改两条路都算。老客户端不传该键即 false，天然兼容，不用单独测。

func TestCreateModelProviderTransmitsBackup(t *testing.T) {
	setupWritePathDB(t)

	createAssociation(t, map[string]any{
		"model_id":      1,
		"provider_id":   1,
		"provider_name": "gpt-4o",
		"weight":        1,
		"backup":        true,
	})

	row := associationByProviderModel(t, "gpt-4o")
	if row.Backup == nil || !*row.Backup {
		t.Errorf("backup = %v，期望非 nil 的 true（调度分池靠它，丢了备用就不接管）", row.Backup)
	}
}

func TestUpdateModelProviderCanClearBackup(t *testing.T) {
	setupWritePathDB(t)

	existing := models.ModelWithProvider{ModelID: 1, ProviderID: 1, ProviderModel: "gpt-4o", Backup: new(true)}
	existing.ID = 9
	insertFixture(t, &existing)

	row := updateAssociation(t, 9, map[string]any{
		"model_id":      1,
		"provider_id":   1,
		"provider_name": "gpt-4o",
		"weight":        1,
		"backup":        false,
	}, http.StatusOK)

	// 必须是**非 nil 的 false**：nil 会被调度当成"没配"，又滑回主池
	if row.Backup == nil || *row.Backup {
		t.Errorf("backup = %v，期望被显式清成非 nil 的 false", row.Backup)
	}
}

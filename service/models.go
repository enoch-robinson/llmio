package service

import (
	"context"

	"github.com/atopos31/llmio/consts"
	"github.com/atopos31/llmio/models"

	"gorm.io/gorm"
)

func NextModelDisplayOrder(db *gorm.DB) (int, error) {
	var maxOrder int
	err := db.Model(&models.Model{}).Select("COALESCE(MAX(display_order), 0)").Scan(&maxOrder).Error
	return maxOrder + 1, err
}

type ModelWithAssociationCount struct {
	models.Model
	AssociationCount int64 `json:"association_count"`
}

func ModelsWithAssociationCounts(ctx context.Context) ([]ModelWithAssociationCount, error) {
	db := models.DB.WithContext(ctx)
	counts := db.Model(&models.ModelWithProvider{}).
		Select("model_id, COUNT(*) AS association_count").Group("model_id")
	var list []ModelWithAssociationCount
	err := db.Model(&models.Model{}).
		Select("models.*, COALESCE(links.association_count, 0) AS association_count").
		Joins("LEFT JOIN (?) AS links ON links.model_id = models.id", counts).
		Order("models.id DESC").Find(&list).Error
	return list, err
}

func ModelsByTypes(ctx context.Context, modelTypes ...string) ([]models.Model, error) {
	db := models.DB.WithContext(ctx)
	providers := db.Model(&models.Provider{}).Select("id").Where("type IN ?", modelTypes)
	links := db.Model(&models.ModelWithProvider{}).Select("model_id").Where("provider_id IN (?)", providers)
	return gorm.G[models.Model](db).Where("id IN (?)", links).Find(ctx)
}

func ModelRouteStatuses(ctx context.Context, id uint64) (map[uint64][]bool, error) {
	db := models.DB.WithContext(ctx)
	routes := db.Table("model_with_providers AS a").
		Select("a.id, m.name AS model_name, p.name AS provider_name, a.provider_model").
		Joins("JOIN models m ON m.id = a.model_id AND m.deleted_at IS NULL").
		Joins("LEFT JOIN providers p ON p.id = a.provider_id AND p.deleted_at IS NULL").
		Where("a.model_id = ? AND a.deleted_at IS NULL", id)
	return recentStatuses(db, routes)
}

func ModelRouteStatus(ctx context.Context, providerID uint64, modelName, providerModel string) ([]bool, error) {
	db := models.DB.WithContext(ctx)
	route := db.Model(&models.Provider{}).Where("id = ?", providerID).
		Select("id, name AS provider_name, ? AS model_name, ? AS provider_model", modelName, providerModel)
	status, err := recentStatuses(db, route)
	if err == nil && len(status) == 0 {
		return nil, gorm.ErrRecordNotFound
	}
	return status[providerID], err
}

func recentStatuses(db, routes *gorm.DB) (map[uint64][]bool, error) {
	var rows []struct {
		ID     uint64
		Status *string
	}
	err := db.Raw(`SELECT r.id, l.status FROM (?) AS r
		LEFT JOIN chat_logs l ON l.id IN (
			SELECT id FROM chat_logs
			WHERE name = r.model_name AND provider_name = r.provider_name AND provider_model = r.provider_model
			  AND deleted_at IS NULL AND status != ?
			ORDER BY created_at DESC, id DESC LIMIT 10
		) ORDER BY r.id, l.created_at, l.id`, routes, consts.StatusRunning).Scan(&rows).Error
	result := make(map[uint64][]bool)
	for _, row := range rows {
		if row.Status == nil {
			result[row.ID] = []bool{}
		} else {
			result[row.ID] = append(result[row.ID], *row.Status == consts.StatusSuccess)
		}
	}
	return result, err
}

package service

import (
	"context"

	"github.com/atopos31/llmio/models"
	"github.com/samber/lo"
	"gorm.io/gorm"
)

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
	llmproviders, err := gorm.G[models.Provider](models.DB).Where("type IN ?", modelTypes).Find(ctx)
	if err != nil {
		return nil, err
	}

	modelWithProviders, err := gorm.G[models.ModelWithProvider](models.DB).Where("provider_id IN ?", lo.Map(llmproviders, func(p models.Provider, _ int) uint { return p.ID })).Find(ctx)
	if err != nil {
		return nil, err
	}

	ids := lo.Map(modelWithProviders, func(mp models.ModelWithProvider, _ int) uint { return mp.ModelID })
	return gorm.G[models.Model](models.DB).Where("id IN ?", ids).Find(ctx)
}

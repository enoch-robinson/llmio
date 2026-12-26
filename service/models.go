package service

import (
	"context"
	"errors"

	"github.com/atopos31/llmio/consts"
	"github.com/atopos31/llmio/models"
	"github.com/samber/lo"
	"gorm.io/gorm"
)

var ErrInvalidTierPolicy = errors.New("invalid ChatGPT tier policy or fallback setting")

func validateRouteTier(tx *gorm.DB, providerID uint, policy string, fallback bool) error {
	switch policy {
	case "", "client", "prefer_fast", "fast":
	case "standard":
		if fallback {
			return ErrInvalidTierPolicy
		}
	default:
		return ErrInvalidTierPolicy
	}
	if policy == "" && !fallback {
		return nil
	}
	var count int64
	if err := tx.Model(&models.Provider{}).Where("id = ? AND type = ?", providerID, consts.StyleChatGPT).Count(&count).Error; err != nil {
		return err
	}
	if count == 0 {
		return ErrInvalidTierPolicy
	}
	return nil
}

func CreateRoute(ctx context.Context, route *models.ModelWithProvider) error {
	err := models.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := validateRouteTier(tx, route.ProviderID, route.TierPolicy, route.FastFallback); err != nil {
			return err
		}
		return tx.Create(route).Error
	})
	if err == nil {
		InvalidateModelRouteCache()
	}
	return err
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

package service

import (
	"context"
	"errors"

	"github.com/atopos31/llmio/consts"
	"github.com/atopos31/llmio/models"
	"github.com/samber/lo"
	"gorm.io/gorm"
)

var ErrMixedSubscription = errors.New("use a separate logical model for ChatGPT")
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

// Check all live associations, including disabled and backup routes, before
// protocol, capability or status filtering can hide a paid fallback.
func mixedSubscriptionIDs(db *gorm.DB) *gorm.DB {
	return db.Table("model_with_providers AS link").Select("link.model_id").
		Joins("JOIN providers AS upstream ON upstream.id = link.provider_id AND upstream.deleted_at IS NULL").
		Where("link.deleted_at IS NULL AND link.model_id IS NOT NULL").
		Group("link.model_id").
		Having("MIN(upstream.type = ?) <> MAX(upstream.type = ?)", consts.StyleChatGPT, consts.StyleChatGPT)
}

func checkSubscriptionRoutes(db *gorm.DB, modelID uint) error {
	var mixed bool
	q := mixedSubscriptionIDs(db).Where("link.model_id = ?", modelID)
	if err := db.Raw("SELECT EXISTS (?)", q).Scan(&mixed).Error; err != nil {
		return err
	}
	if mixed {
		return ErrMixedSubscription
	}
	return nil
}

// Validate after writing within the transaction, so concurrent inserts can't
// both pass a preflight check and leave an unusable mixed model.
func CreateRoute(ctx context.Context, route *models.ModelWithProvider) error {
	err := models.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := validateRouteTier(tx, route.ProviderID, route.TierPolicy, route.FastFallback); err != nil {
			return err
		}
		if err := tx.Create(route).Error; err != nil {
			return err
		}
		return checkSubscriptionRoutes(tx, route.ModelID)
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

	models, err := gorm.G[models.Model](models.DB).Where("id IN ?", lo.Map(modelWithProviders, func(mp models.ModelWithProvider, _ int) uint { return mp.ModelID })).
		Where("id NOT IN (?)", mixedSubscriptionIDs(models.DB)).Find(ctx)
	if err != nil {
		return nil, err
	}
	return models, nil
}

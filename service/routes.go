package service

import (
	"cmp"
	"context"
	"errors"

	"github.com/atopos31/llmio/consts"
	"github.com/atopos31/llmio/models"
	"gorm.io/gorm"
)

var ErrInvalidTierPolicy = errors.New("invalid ChatGPT tier policy or fallback setting")
var ErrBoundRoute = errors.New("update the privacy policy before moving this association")
var ErrInvalidRouteWeight = errors.New("weight must be greater than 0")

func effectiveRouteWeight(weight, fallback int) (int, error) {
	weight = cmp.Or(weight, fallback)
	if weight < 1 {
		return 0, ErrInvalidRouteWeight
	}
	return weight, nil
}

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

func writeRoute(ctx context.Context, write func(*gorm.DB) error) error {
	if err := models.DB.WithContext(ctx).Transaction(write); err != nil {
		return err
	}
	InvalidateModelRouteCache()
	return nil
}

func CreateRoute(ctx context.Context, route *models.ModelWithProvider) error {
	weight, err := effectiveRouteWeight(route.Weight, 1)
	if err != nil {
		return err
	}
	route.Weight = weight
	return writeRoute(ctx, func(tx *gorm.DB) error {
		if err := validateRouteTier(tx, route.ProviderID, route.TierPolicy, route.FastFallback); err != nil {
			return err
		}
		return tx.Create(route).Error
	})
}

func UpdateRoute(ctx context.Context, id uint, updates models.ModelWithProvider) error {
	var policy *string
	var fallback *bool
	if updates.TierPolicy != "" {
		policy = &updates.TierPolicy
	}
	if updates.FastFallback {
		fallback = &updates.FastFallback
	}
	return UpdateRouteWithTier(ctx, id, updates, policy, fallback)
}

// UpdateRouteWithTier 局部更新关联。Peak 为 nil 时保留旧条款，tier 可用空串和 false 显式重置。
func UpdateRouteWithTier(ctx context.Context, id uint, updates models.ModelWithProvider, policy *string, fallback *bool) error {
	return updateRoute(ctx, id, updates, policy, fallback, false)
}

// ReplaceRouteWithTier 沿用 HTTP PUT 的约定：省略 peak 和显式传 null 都表示清空。
func ReplaceRouteWithTier(ctx context.Context, id uint, updates models.ModelWithProvider, policy *string, fallback *bool) error {
	return updateRoute(ctx, id, updates, policy, fallback, updates.Peak == nil)
}

func updateRoute(ctx context.Context, id uint, updates models.ModelWithProvider, policy *string, fallback *bool, clearPeak bool) error {
	// Serialize identity changes with publication: a successful binding check
	// must not race a move of the same link to a different model or provider.
	policyMu.Lock()
	defer policyMu.Unlock()
	return writeRoute(ctx, func(tx *gorm.DB) error {
		var current models.ModelWithProvider
		if err := tx.First(&current, id).Error; err != nil {
			return err
		}
		providerID := cmp.Or(updates.ProviderID, current.ProviderID)
		moving := providerID != current.ProviderID || cmp.Or(updates.ModelID, current.ModelID) != current.ModelID
		if moving && PrivacyEngine().ReferencesAssociation(id) {
			return ErrBoundRoute
		}
		weight, err := effectiveRouteWeight(updates.Weight, current.Weight)
		if err != nil {
			return err
		}
		updates.Weight = weight
		// A legacy administrator can explicitly move a route but cannot send
		// subscription-only fields. Reset omitted values only when leaving
		// the subscription; still reject explicit nonempty settings below.
		clearTier := false
		if providerID != current.ProviderID && (current.TierPolicy != "" || current.FastFallback) {
			var target models.Provider
			if err := tx.Select("type").First(&target, providerID).Error; err != nil {
				return err
			}
			if target.Type != consts.StyleChatGPT {
				current.TierPolicy, current.FastFallback = "", false
				clearTier = true
			}
		}
		if policy != nil {
			current.TierPolicy = *policy
		}
		if fallback != nil {
			current.FastFallback = *fallback
		}
		if err := validateRouteTier(tx, providerID, current.TierPolicy, current.FastFallback); err != nil {
			return err
		}
		if err := tx.Model(&current).Omit("tier_policy", "fast_fallback").Updates(&updates).Error; err != nil {
			return err
		}
		explicit := map[string]any{}
		if clearTier || policy != nil || fallback != nil {
			explicit["tier_policy"] = current.TierPolicy
			explicit["fast_fallback"] = current.FastFallback
		}
		if clearPeak {
			explicit["peak"] = nil
		}
		if len(explicit) == 0 {
			return nil
		}
		return tx.Model(&current).Updates(explicit).Error
	})
}

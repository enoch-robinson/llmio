package service

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"strings"

	"github.com/atopos31/llmio/consts"
	"github.com/atopos31/llmio/models"
	"github.com/samber/lo"
	"gorm.io/gorm"
)

var ErrInvalidTierPolicy = errors.New("invalid ChatGPT tier policy or fallback setting")
var ErrInvalidCacheSessionPolicy = errors.New("invalid cache_session_policy: use passthrough or affinity (ChatGPT OAuth only)")
var ErrInvalidRouteWeight = errors.New("weight must be greater than 0")
var ErrDuplicateCustomerHeader = errors.New("duplicate custom header name in customer_headers (ignoring case and surrounding whitespace)")

func ValidateCustomerHeaders(headers map[string]string) error {
	if len(headers) < 2 {
		return nil
	}
	seen := make(map[string]struct{}, len(headers))
	for key := range headers {
		name := strings.ToLower(strings.TrimSpace(key))
		if _, exists := seen[name]; exists {
			return ErrDuplicateCustomerHeader
		}
		seen[name] = struct{}{}
	}
	return nil
}

type RouteForm struct {
	ModelID            uint              `json:"model_id"`
	ProviderModel      string            `json:"provider_name"`
	ProviderID         uint              `json:"provider_id"`
	ToolCall           bool              `json:"tool_call"`
	StructuredOutput   bool              `json:"structured_output"`
	Image              bool              `json:"image"`
	WithHeader         bool              `json:"with_header"`
	Backup             bool              `json:"backup"`
	TierPolicy         json.RawMessage   `json:"tier_policy,omitempty"`
	FastFallback       json.RawMessage   `json:"fast_fallback,omitempty"`
	CacheSessionPolicy json.RawMessage   `json:"cache_session_policy,omitempty"`
	CustomerHeaders    map[string]string `json:"customer_headers"`
	ExtraBody          map[string]any    `json:"extra_body"`
	Weight             json.RawMessage   `json:"weight,omitempty"`
	InputPrice         float64           `json:"input_price"`
	CacheReadPrice     float64           `json:"cache_read_price"`
	OutputPrice        float64           `json:"output_price"`
	Currency           string            `json:"currency"`
	Peak               *models.PeakTerms `json:"peak"`
}

func (r RouteForm) fields() *models.ModelWithProvider {
	if r.CustomerHeaders == nil {
		r.CustomerHeaders = map[string]string{}
	}
	if r.ExtraBody == nil {
		r.ExtraBody = map[string]any{}
	}
	return &models.ModelWithProvider{
		ModelID:          r.ModelID,
		ProviderModel:    r.ProviderModel,
		ProviderID:       r.ProviderID,
		ToolCall:         &r.ToolCall,
		StructuredOutput: &r.StructuredOutput,
		Image:            &r.Image,
		WithHeader:       &r.WithHeader,
		Backup:           &r.Backup,
		CustomerHeaders:  r.CustomerHeaders,
		ExtraBody:        r.ExtraBody,
		InputPrice:       &r.InputPrice,
		CacheReadPrice:   &r.CacheReadPrice,
		OutputPrice:      &r.OutputPrice,
		Currency:         r.Currency,
		Peak:             r.Peak,
	}
}

func (r RouteForm) newRoute(policy string, fallback bool, weight int) *models.ModelWithProvider {
	route := r.fields()
	route.TierPolicy = policy
	route.FastFallback = fallback
	route.Status = new(true)
	route.Weight = weight
	return route
}

func (r RouteForm) cacheSessionPolicy() (string, error) {
	if r.CacheSessionPolicy == nil {
		return "", nil
	}
	var policy *string
	if json.Unmarshal(r.CacheSessionPolicy, &policy) != nil || policy == nil {
		return "", ErrInvalidCacheSessionPolicy
	}
	return cmp.Or(*policy, "passthrough"), nil
}

func (r RouteForm) decode() (*string, *bool, int, error) {
	var policy *string
	var fallback *bool
	if r.TierPolicy != nil && (json.Unmarshal(r.TierPolicy, &policy) != nil || policy == nil) {
		return nil, nil, 0, ErrInvalidTierPolicy
	}
	if r.FastFallback != nil && (json.Unmarshal(r.FastFallback, &fallback) != nil || fallback == nil) {
		return nil, nil, 0, ErrInvalidTierPolicy
	}
	var weight int
	if r.Weight != nil && (json.Unmarshal(r.Weight, &weight) != nil || !validRouteWeight(weight)) {
		return nil, nil, 0, ErrInvalidRouteWeight
	}
	return policy, fallback, weight, nil
}

func (r RouteForm) Create(ctx context.Context) (*models.ModelWithProvider, error) {
	policy, fallback, weight, err := r.decode()
	if err != nil {
		return nil, err
	}
	route := r.newRoute(lo.FromPtr(policy), lo.FromPtr(fallback), weight)
	route.CacheSessionPolicy, err = r.cacheSessionPolicy()
	if err != nil {
		return nil, err
	}
	return route, CreateRoute(ctx, route)
}

func (r RouteForm) Replace(ctx context.Context, id uint) error {
	policy, fallback, weight, err := r.decode()
	if err != nil {
		return err
	}
	route := r.fields()
	route.Weight = weight
	route.CacheSessionPolicy, err = r.cacheSessionPolicy()
	if err != nil {
		return err
	}
	return ReplaceRouteWithTier(ctx, id, *route, policy, fallback)
}

const defaultRouteWeight = 1
const defaultChatGPTSessionPolicy = "affinity"

func validRouteWeight(weight int) bool {
	return weight > 0
}

func resolveRoutePolicies(tx *gorm.DB, providerID uint, route *models.ModelWithProvider, creating bool) error {
	switch route.CacheSessionPolicy {
	case "", "passthrough", "affinity":
	default:
		return ErrInvalidCacheSessionPolicy
	}
	switch route.TierPolicy {
	case "", "client", "prefer_fast", "fast":
	case "standard":
		if route.FastFallback {
			return ErrInvalidTierPolicy
		}
	default:
		return ErrInvalidTierPolicy
	}
	useDefault := creating && route.CacheSessionPolicy == ""
	requiresSubscription := route.TierPolicy != "" || route.FastFallback || route.CacheSessionPolicy == "affinity"
	if !useDefault && !requiresSubscription {
		return nil
	}
	var count int64
	if err := tx.Model(&models.Provider{}).Where("id = ? AND type = ?", providerID, consts.StyleChatGPT).Count(&count).Error; err != nil {
		return err
	}
	if useDefault && count > 0 {
		route.CacheSessionPolicy = defaultChatGPTSessionPolicy
	}
	if count == 0 && requiresSubscription {
		if route.CacheSessionPolicy == "affinity" {
			return ErrInvalidCacheSessionPolicy
		}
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
	if err := ValidateCustomerHeaders(route.CustomerHeaders); err != nil {
		return err
	}
	route.Weight = cmp.Or(route.Weight, defaultRouteWeight)
	if !validRouteWeight(route.Weight) {
		return ErrInvalidRouteWeight
	}
	return writeRoute(ctx, func(tx *gorm.DB) error {
		if err := resolveRoutePolicies(tx, route.ProviderID, route, true); err != nil {
			return err
		}
		return tx.Create(route).Error
	})
}

func UpdateRoute(ctx context.Context, id uint, updates models.ModelWithProvider) error {
	policy := lo.EmptyableToPtr(updates.TierPolicy)
	fallback := lo.EmptyableToPtr(updates.FastFallback)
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
	if err := ValidateCustomerHeaders(updates.CustomerHeaders); err != nil {
		return err
	}
	return writeRoute(ctx, func(tx *gorm.DB) error {
		var current models.ModelWithProvider
		if err := tx.First(&current, id).Error; err != nil {
			return err
		}
		providerID := cmp.Or(updates.ProviderID, current.ProviderID)
		updates.Weight = cmp.Or(updates.Weight, current.Weight)
		if !validRouteWeight(updates.Weight) {
			return ErrInvalidRouteWeight
		}
		// A legacy administrator can explicitly move a route but cannot send
		// subscription-only fields. Reset omitted values only when leaving
		// the subscription; still reject explicit nonempty settings below.
		clearTier := false
		if providerID != current.ProviderID && (current.TierPolicy != "" || current.FastFallback || current.CacheSessionPolicy == "affinity") {
			var target models.Provider
			if err := tx.Select("type").First(&target, providerID).Error; err != nil {
				return err
			}
			if target.Type != consts.StyleChatGPT {
				current.TierPolicy, current.FastFallback = "", false
				if current.CacheSessionPolicy == "affinity" && updates.CacheSessionPolicy == "" {
					updates.CacheSessionPolicy = "passthrough"
				}
				clearTier = true
			}
		}
		current.TierPolicy = lo.FromPtrOr(policy, current.TierPolicy)
		current.FastFallback = lo.FromPtrOr(fallback, current.FastFallback)
		current.CacheSessionPolicy = cmp.Or(updates.CacheSessionPolicy, current.CacheSessionPolicy)
		if err := resolveRoutePolicies(tx, providerID, &current, false); err != nil {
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

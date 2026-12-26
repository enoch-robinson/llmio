package service

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/atopos31/llmio/consts"
	"github.com/atopos31/llmio/models"
	"github.com/atopos31/llmio/pkg/token"
	"gorm.io/gorm"
)

const (
	maxChatGPTSetupModelRunes    = 100
	maxChatGPTSetupDeviceRunes   = 100
	maxChatGPTSetupUpstreamRunes = 128
	chatGPTSetupKeyChars         = 36
	chatGPTSetupMaxRetry         = 10
	chatGPTSetupTimeOut          = 60
)

var (
	ErrChatGPTInvalidUpstream     = errors.New("invalid ChatGPT upstream model")
	ErrChatGPTInvalidModel        = errors.New("invalid ChatGPT model name")
	ErrChatGPTInvalidDevice       = errors.New("invalid ChatGPT device name")
	ErrChatGPTProviderUnavailable = errors.New("ChatGPT provider unavailable")
	ErrChatGPTRouteConflict       = errors.New("ChatGPT model conflicts with existing configuration")
	ErrChatGPTRouteDisabled       = errors.New("ChatGPT model route is disabled")
	ErrChatGPTRouteUnavailable    = errors.New("ChatGPT model route is unavailable")
	ErrChatGPTKeyGeneration       = errors.New("failed to generate ChatGPT device key")
)

// ChatGPTDeviceSetup is safe to return to the caller: it contains the new
// gateway Auth Key, never the stored OAuth credentials.
type ChatGPTDeviceSetup struct {
	KeyID     uint   `json:"key_id"`
	Key       string `json:"key"`
	Model     string `json:"model"`
	FastModel string `json:"fast_model,omitempty"`
	Device    string `json:"device"`
}

// ChatGPTSetupCapabilities applies to new routes only. The subscription
// catalog identifies models but does not verify their request capabilities.
type ChatGPTSetupCapabilities struct {
	ToolCall         *bool `json:"tool_call"`
	Image            bool  `json:"image"`
	StructuredOutput bool  `json:"structured_output"`
}

// ValidateChatGPTDeviceSetup checks the user-supplied setup fields before any
// manager or database lookup. Names are stored verbatim, so surrounding
// whitespace and control characters are rejected instead of silently trimmed.
func ValidateChatGPTDeviceSetup(upstream, modelName, device string) error {
	return ValidateChatGPTSetupModels(upstream, modelName, "", device)
}

func ValidateChatGPTSetupModels(upstream, modelName, fastModel, device string) error {
	if !validChatGPTSetupString(upstream, maxChatGPTSetupUpstreamRunes) {
		return ErrChatGPTInvalidUpstream
	}
	if !validChatGPTSetupString(modelName, maxChatGPTSetupModelRunes) ||
		fastModel != "" && (fastModel == modelName || !validChatGPTSetupString(fastModel, maxChatGPTSetupModelRunes)) {
		return ErrChatGPTInvalidModel
	}
	if !validChatGPTSetupString(device, maxChatGPTSetupDeviceRunes) {
		return ErrChatGPTInvalidDevice
	}
	return nil
}

func validChatGPTSetupString(value string, maxRunes int) bool {
	if value == "" || !utf8.ValidString(value) || value != strings.TrimSpace(value) {
		return false
	}
	if utf8.RuneCountInString(value) > maxRunes {
		return false
	}
	for _, r := range value {
		if unicode.IsControl(r) {
			return false
		}
	}
	return true
}

// SetupChatGPTDevice creates (or reuses) the dedicated ChatGPT-only logical
// model and route, then creates a device Auth Key explicitly limited to that
// model. The whole database change runs in one transaction; cache invalidation
// happens only after commit. The caller must already hold the ChatGPT manager
// lock via Manager.WithCatalog and pass the bound provider ID.
func SetupChatGPTDevice(ctx context.Context, providerID uint, upstream, modelName, device string) (ChatGPTDeviceSetup, error) {
	return SetupChatGPTDeviceWithCapabilities(ctx, providerID, upstream, modelName, device, ChatGPTSetupCapabilities{})
}

// SetupChatGPTDeviceWithCapabilities is SetupChatGPTDevice with administrator
// overrides for the initial route. Reusing a model never changes its settings.
func SetupChatGPTDeviceWithCapabilities(ctx context.Context, providerID uint, upstream, modelName, device string, capabilities ChatGPTSetupCapabilities) (ChatGPTDeviceSetup, error) {
	return SetupChatGPTDeviceModels(ctx, providerID, upstream, modelName, "", device, capabilities)
}

// SetupChatGPTDeviceModels binds a new key to one model or an explicit pair
// sharing the same catalog upstream. Existing routes and keys are never edited.
func SetupChatGPTDeviceModels(ctx context.Context, providerID uint, upstream, modelName, fastModel, device string, capabilities ChatGPTSetupCapabilities) (ChatGPTDeviceSetup, error) {
	if err := ValidateChatGPTSetupModels(upstream, modelName, fastModel, device); err != nil {
		return ChatGPTDeviceSetup{}, err
	}
	if providerID == 0 {
		return ChatGPTDeviceSetup{}, ErrChatGPTProviderUnavailable
	}
	random, err := token.GenerateRandomChars(chatGPTSetupKeyChars)
	if err != nil {
		return ChatGPTDeviceSetup{}, fmt.Errorf("%w: %v", ErrChatGPTKeyGeneration, err)
	}
	rawKey := consts.KeyPrefix + random

	var result ChatGPTDeviceSetup
	err = models.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var provider models.Provider
		if err := tx.Where("id = ? AND type = ?", providerID, consts.StyleChatGPT).First(&provider).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return ErrChatGPTProviderUnavailable
			}
			return fmt.Errorf("load ChatGPT provider: %w", err)
		}

		names := []string{modelName}
		basePolicy := ""
		if fastModel != "" {
			basePolicy = "standard"
		}
		if err := ensureChatGPTModelRoute(tx, providerID, upstream, modelName, basePolicy, capabilities); err != nil {
			return err
		}
		if fastModel != "" {
			if err := ensureChatGPTModelRoute(tx, providerID, upstream, fastModel, "fast", capabilities); err != nil {
				return err
			}
			names = append(names, fastModel)
		}

		authKey := models.AuthKey{
			Name:     device,
			Key:      rawKey,
			Status:   new(true),
			IOLog:    new(false),
			AllowAll: new(false),
			Models:   names,
		}
		if err := tx.Create(&authKey).Error; err != nil {
			return fmt.Errorf("create ChatGPT device key: %w", err)
		}
		result = ChatGPTDeviceSetup{
			KeyID:     authKey.ID,
			Key:       rawKey,
			Model:     modelName,
			FastModel: fastModel,
			Device:    device,
		}
		return nil
	})
	if err != nil {
		return ChatGPTDeviceSetup{}, err
	}
	InvalidateModelRouteCache()
	InvalidateAuthKeyCache()
	return result, nil
}

func ensureChatGPTModelRoute(tx *gorm.DB, providerID uint, upstream, modelName, policy string, capabilities ChatGPTSetupCapabilities) error {
	var existing []models.Model
	if err := tx.Where("name = ?", modelName).Limit(2).Find(&existing).Error; err != nil {
		return fmt.Errorf("load ChatGPT logical model: %w", err)
	}
	if len(existing) > 1 {
		return ErrChatGPTRouteConflict
	}
	if len(existing) == 1 {
		return validateExistingChatGPTRoute(tx, existing[0].ID, providerID, upstream, policy)
	}

	var maxDisplayOrder int
	if err := tx.Model(&models.Model{}).
		Select("COALESCE(MAX(display_order), 0)").
		Scan(&maxDisplayOrder).Error; err != nil {
		return fmt.Errorf("load model display order: %w", err)
	}
	model := models.Model{
		Name:         modelName,
		MaxRetry:     chatGPTSetupMaxRetry,
		TimeOut:      chatGPTSetupTimeOut,
		Strategy:     consts.BalancerDefault,
		Breaker:      new(false),
		PreferDirect: new(true),
		DisplayOrder: maxDisplayOrder + 1,
	}
	if err := tx.Create(&model).Error; err != nil {
		return fmt.Errorf("create ChatGPT logical model: %w", err)
	}
	route := models.ModelWithProvider{
		ModelID:          model.ID,
		ProviderModel:    upstream,
		TierPolicy:       policy,
		ProviderID:       providerID,
		ToolCall:         new(capabilities.ToolCall == nil || *capabilities.ToolCall),
		StructuredOutput: new(capabilities.StructuredOutput),
		Image:            new(capabilities.Image),
		WithHeader:       new(false),
		Status:           new(true),
		Backup:           new(false),
		CustomerHeaders:  map[string]string{},
		ExtraBody:        map[string]any{},
		Weight:           1,
		InputPrice:       new(0.0),
		CacheReadPrice:   new(0.0),
		OutputPrice:      new(0.0),
	}
	if err := tx.Create(&route).Error; err != nil {
		return fmt.Errorf("create ChatGPT route: %w", err)
	}
	if err := checkSubscriptionRoutes(tx, model.ID); err != nil {
		if errors.Is(err, ErrMixedSubscription) {
			return ErrChatGPTRouteConflict
		}
		return fmt.Errorf("validate ChatGPT route: %w", err)
	}
	return nil
}

// validateExistingChatGPTRoute allows adding another device only when the
// existing model already has exactly one active, non-backup route to the same
// ChatGPT provider and upstream model. Any paid, disabled, backup, duplicate,
// or differently mapped association blocks setup instead of being overwritten.
func validateExistingChatGPTRoute(tx *gorm.DB, modelID, providerID uint, upstream, policy string) error {
	var routes []models.ModelWithProvider
	if err := tx.Where("model_id = ?", modelID).Order("id ASC").Find(&routes).Error; err != nil {
		return fmt.Errorf("load ChatGPT route: %w", err)
	}
	if len(routes) != 1 {
		return ErrChatGPTRouteConflict
	}
	route := routes[0]
	if route.ProviderID != providerID || route.ProviderModel != upstream {
		return ErrChatGPTRouteConflict
	}
	switch policy {
	case "standard":
		if route.TierPolicy != "" && route.TierPolicy != "client" && route.TierPolicy != "standard" {
			return ErrChatGPTRouteConflict
		}
	case "fast":
		if route.TierPolicy != "fast" {
			return ErrChatGPTRouteConflict
		}
	}
	if route.Status == nil || !*route.Status {
		return ErrChatGPTRouteDisabled
	}
	if route.Backup != nil && *route.Backup {
		return ErrChatGPTRouteUnavailable
	}
	if err := checkSubscriptionRoutes(tx, modelID); err != nil {
		if errors.Is(err, ErrMixedSubscription) {
			return ErrChatGPTRouteConflict
		}
		return fmt.Errorf("validate ChatGPT route: %w", err)
	}
	return nil
}

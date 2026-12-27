package handler

import (
	"encoding/json"
	"slices"
	"strconv"

	"github.com/atopos31/llmio/common"
	"github.com/atopos31/llmio/consts"
	"github.com/atopos31/llmio/models"
	"github.com/atopos31/llmio/service"
	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

type ModelWithProviderRequest struct {
	ModelID          uint   `json:"model_id"`
	ProviderModel    string `json:"provider_name"`
	ProviderID       uint   `json:"provider_id"`
	ToolCall         bool   `json:"tool_call"`
	StructuredOutput bool   `json:"structured_output"`
	Image            bool   `json:"image"`
	WithHeader       bool   `json:"with_header"`
	// Backup 是否为备用关联：不参与日常轮询，仅当主关联在本请求内全部不可用后接管。
	// 老客户端不传即 false，天然兼容。
	Backup          bool              `json:"backup"`
	TierPolicy      json.RawMessage   `json:"tier_policy,omitempty"`
	FastFallback    json.RawMessage   `json:"fast_fallback,omitempty"`
	CustomerHeaders map[string]string `json:"customer_headers"`
	ExtraBody       map[string]any    `json:"extra_body"`
	Weight          json.RawMessage   `json:"weight,omitempty"`
	InputPrice      float64           `json:"input_price"`
	CacheReadPrice  float64           `json:"cache_read_price"`
	OutputPrice     float64           `json:"output_price"`
	Currency        string            `json:"currency"`
	// Peak 这一条关联自己的峰谷条款，nil 表示没配（按基础价计费）。
	Peak *models.PeakTerms `json:"peak"`
}

type ModelProviderStatusRequest struct {
	Status bool `json:"status"`
}

// Legacy clients omit both fields. JSON null is not an instruction to keep
// or clear a billing-related setting; only "" and false explicitly reset it.
func (r *ModelWithProviderRequest) tierSettings() (*string, *bool, error) {
	var policy *string
	var fallback *bool
	if r.TierPolicy != nil && (json.Unmarshal(r.TierPolicy, &policy) != nil || policy == nil) {
		return nil, nil, service.ErrInvalidTierPolicy
	}
	if r.FastFallback != nil && (json.Unmarshal(r.FastFallback, &fallback) != nil || fallback == nil) {
		return nil, nil, service.ErrInvalidTierPolicy
	}
	return policy, fallback, nil
}

func GetModelProviders(c *gin.Context) {
	modelIDStr := c.Query("model_id")
	if modelIDStr == "" {
		common.BadRequest(c, "model_id query parameter is required")
		return
	}

	modelID, err := strconv.ParseUint(modelIDStr, 10, 64)
	if err != nil {
		common.BadRequest(c, "Invalid model_id format")
		return
	}

	modelProviders, err := gorm.G[models.ModelWithProvider](models.DB).Where("model_id = ?", modelID).Find(c.Request.Context())
	if err != nil {
		common.InternalServerError(c, err.Error())
		return
	}

	common.Success(c, modelProviders)
}

func GetModelProviderStatus(c *gin.Context) {
	providerIDStr := c.Query("provider_id")
	modelName := c.Query("model_name")
	providerModel := c.Query("provider_model")

	if providerIDStr == "" || modelName == "" || providerModel == "" {
		common.BadRequest(c, "provider_id, model_name and provider_model query parameters are required")
		return
	}

	providerID, err := strconv.ParseUint(providerIDStr, 10, 64)
	if err != nil {
		common.BadRequest(c, "Invalid provider_id format")
		return
	}

	provider, err := gorm.G[models.Provider](models.DB).Where("id = ?", providerID).First(c.Request.Context())
	if err != nil {
		common.InternalServerError(c, "Failed to retrieve provider: "+err.Error())
		return
	}

	logs, err := gorm.G[models.ChatLog](models.DB).
		Where("provider_name = ?", provider.Name).
		Where("provider_model = ?", providerModel).
		Where("name = ?", modelName).
		Where("status != ?", consts.StatusRunning).
		Limit(10).
		Order("created_at DESC").
		Find(c.Request.Context())
	if err != nil {
		common.InternalServerError(c, "Failed to retrieve chat log: "+err.Error())
		return
	}

	status := make([]bool, 0)
	for _, log := range logs {
		status = append(status, log.Status == consts.StatusSuccess)
	}
	slices.Reverse(status)
	common.Success(c, status)
}

func bindModelProvider(c *gin.Context) (*models.ModelWithProvider, *string, *bool) {
	var req ModelWithProviderRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		common.BadRequest(c, "Invalid request body: "+err.Error())
		return nil, nil, nil
	}
	policy, fallback, err := req.tierSettings()
	if err != nil {
		common.BadRequest(c, err.Error())
		return nil, nil, nil
	}
	var weight int
	if req.Weight != nil && (json.Unmarshal(req.Weight, &weight) != nil || weight <= 0) {
		common.BadRequest(c, service.ErrInvalidRouteWeight.Error())
		return nil, nil, nil
	}
	if req.CustomerHeaders == nil {
		req.CustomerHeaders = map[string]string{}
	}
	if req.ExtraBody == nil {
		req.ExtraBody = map[string]any{}
	}
	return &models.ModelWithProvider{
		ModelID:          req.ModelID,
		ProviderModel:    req.ProviderModel,
		ProviderID:       req.ProviderID,
		ToolCall:         &req.ToolCall,
		StructuredOutput: &req.StructuredOutput,
		Image:            &req.Image,
		WithHeader:       &req.WithHeader,
		Backup:           &req.Backup,
		CustomerHeaders:  req.CustomerHeaders,
		ExtraBody:        req.ExtraBody,
		Weight:           weight,
		InputPrice:       &req.InputPrice,
		CacheReadPrice:   &req.CacheReadPrice,
		OutputPrice:      &req.OutputPrice,
		Currency:         req.Currency,
		Peak:             req.Peak,
	}, policy, fallback
}

func CreateModelProvider(c *gin.Context) {
	modelProvider, policy, fallback := bindModelProvider(c)
	if modelProvider == nil {
		return
	}
	if policy != nil {
		modelProvider.TierPolicy = *policy
	}
	if fallback != nil {
		modelProvider.FastFallback = *fallback
	}
	modelProvider.Status = new(true)

	if err := service.CreateRoute(c.Request.Context(), modelProvider); err != nil {
		if err == service.ErrInvalidTierPolicy || err == service.ErrInvalidRouteWeight {
			common.BadRequest(c, err.Error())
			return
		}
		common.InternalServerError(c, "Failed to create model-provider association: "+err.Error())
		return
	}

	common.Success(c, modelProvider)
}

func UpdateModelProvider(c *gin.Context) {
	idStr := c.Param("id")
	id, err := strconv.ParseUint(idStr, 10, 64)
	if err != nil {
		common.BadRequest(c, "Invalid ID format")
		return
	}

	updates, policy, fallback := bindModelProvider(c)
	if updates == nil {
		return
	}
	if err := service.ReplaceRouteWithTier(c.Request.Context(), uint(id), *updates, policy, fallback); err != nil {
		switch err {
		case gorm.ErrRecordNotFound:
			common.NotFound(c, "Model-provider association not found")
		case service.ErrBoundRoute, service.ErrInvalidTierPolicy, service.ErrInvalidRouteWeight:
			common.BadRequest(c, err.Error())
		default:
			common.InternalServerError(c, "Failed to update model-provider association: "+err.Error())
		}
		return
	}

	updatedModelProvider, err := gorm.G[models.ModelWithProvider](models.DB).Where("id = ?", id).First(c.Request.Context())
	if err != nil {
		common.InternalServerError(c, "Failed to retrieve updated model-provider association: "+err.Error())
		return
	}

	common.Success(c, updatedModelProvider)
}

func UpdateModelProviderStatus(c *gin.Context) {
	idStr := c.Param("id")
	id, err := strconv.ParseUint(idStr, 10, 64)
	if err != nil {
		common.BadRequest(c, "Invalid ID format")
		return
	}

	var req ModelProviderStatusRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		common.BadRequest(c, "Invalid request body: "+err.Error())
		return
	}

	existing, err := gorm.G[models.ModelWithProvider](models.DB).Where("id = ?", id).First(c.Request.Context())
	if err != nil {
		if err == gorm.ErrRecordNotFound {
			common.NotFound(c, "Model-provider association not found")
			return
		}
		common.InternalServerError(c, "Failed to retrieve model-provider association: "+err.Error())
		return
	}

	status := req.Status
	updates := models.ModelWithProvider{
		Status: &status,
	}

	if _, err := gorm.G[models.ModelWithProvider](models.DB).Where("id = ?", id).Updates(c.Request.Context(), updates); err != nil {
		common.InternalServerError(c, "Failed to update status: "+err.Error())
		return
	}
	service.InvalidateModelRouteCache()

	existing.Status = &status
	common.Success(c, existing)
}

func DeleteModelProvider(c *gin.Context) {
	idStr := c.Param("id")
	id, err := strconv.ParseUint(idStr, 10, 64)
	if err != nil {
		common.BadRequest(c, "Invalid ID format")
		return
	}

	result, err := gorm.G[models.ModelWithProvider](models.DB).Where("id = ?", id).Delete(c.Request.Context())
	if err != nil {
		common.InternalServerError(c, "Failed to delete model-provider association: "+err.Error())
		return
	}
	service.InvalidateModelRouteCache()

	if result == 0 {
		common.NotFound(c, "Model-provider association not found")
		return
	}

	common.Success(c, nil)
}

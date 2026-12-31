package handler

import (
	"encoding/json"
	"net/http"

	"github.com/atopos31/llmio/common"
	"github.com/atopos31/llmio/models"
	"github.com/atopos31/llmio/service"
	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
	"gorm.io/gorm"
)

type ModelWithProviderRequest service.RouteForm

type ModelProviderStatusRequest struct {
	Status bool `json:"status"`
}

func GetModelProviders(c *gin.Context) {
	modelIDStr := c.Query("model_id")
	if modelIDStr == "" {
		common.BadRequest(c, "model_id query parameter is required")
		return
	}

	modelID, ok := parseID(c, modelIDStr, "Invalid model_id format")
	if !ok {
		return
	}

	modelProviders, err := gorm.G[models.ModelWithProvider](models.DB).Where("model_id = ?", modelID).Find(c.Request.Context())
	apiResult(c, modelProviders, err, "")
}

func GetModelProviderStatus(c *gin.Context) {
	ctx := c.Request.Context()
	providerIDStr := c.Query("provider_id")
	modelName := c.Query("model_name")
	providerModel := c.Query("provider_model")

	if raw, batch := c.GetQuery("model_id"); batch && providerIDStr == "" && modelName == "" && providerModel == "" {
		id, ok := parseID(c, raw, "Invalid model_id format")
		if !ok {
			return
		}
		status, err := service.ModelRouteStatuses(ctx, id)
		apiResult(c, status, err, "Failed to retrieve chat log: ")
		return
	}
	if providerIDStr == "" || modelName == "" || providerModel == "" {
		common.BadRequest(c, "provider_id, model_name and provider_model query parameters are required")
		return
	}

	providerID, ok := parseID(c, providerIDStr, "Invalid provider_id format")
	if !ok {
		return
	}

	status, err := service.ModelRouteStatus(ctx, providerID, modelName, providerModel)
	if err == gorm.ErrRecordNotFound {
		common.InternalServerError(c, "Failed to retrieve provider: "+gorm.ErrRecordNotFound.Error())
		return
	}
	apiResult(c, status, err, "Failed to retrieve chat log: ")
}

func decodeCustomerHeaders(raw json.RawMessage) (map[string]string, error) {
	var headers map[string]string
	if err := json.Unmarshal(raw, &headers); err != nil {
		return nil, err
	}
	if len(headers) == 0 {
		return headers, nil
	}
	keys := 0
	gjson.ParseBytes(raw).ForEach(func(_, _ gjson.Result) bool {
		keys++
		return true
	})
	if keys > len(headers) {
		return nil, service.ErrDuplicateCustomerHeader
	}
	return headers, nil
}

func bindModelProvider(c *gin.Context, req *ModelWithProviderRequest) bool {
	body := struct {
		*ModelWithProviderRequest
		Headers json.RawMessage `json:"customer_headers"`
	}{ModelWithProviderRequest: req}
	if !bindBody(c, &body) {
		return false
	}
	if body.Headers != nil {
		headers, err := decodeCustomerHeaders(body.Headers)
		if err != nil {
			if !invalidModelProvider(c, err) {
				common.BadRequest(c, "Invalid request body: "+err.Error())
			}
			return false
		}
		req.CustomerHeaders = headers
	}
	if req.Peak != nil {
		if err := validatePeakTerms(*req.Peak); err != nil {
			common.BadRequest(c, err.Error())
			return false
		}
	}
	return true
}

func invalidModelProvider(c *gin.Context, err error) bool {
	switch err {
	case service.ErrDuplicateCustomerHeader:
		common.ErrorWithHttpStatus(c, http.StatusBadRequest, http.StatusBadRequest, err.Error())
	case service.ErrInvalidTierPolicy, service.ErrInvalidCacheSessionPolicy, service.ErrInvalidRouteWeight:
		common.BadRequest(c, err.Error())
	default:
		return false
	}
	return true
}

func CreateModelProvider(c *gin.Context) {
	var req ModelWithProviderRequest
	if !bindModelProvider(c, &req) {
		return
	}
	route, err := service.RouteForm(req).Create(c.Request.Context())
	if invalidModelProvider(c, err) {
		return
	}
	apiResult(c, route, err, "Failed to create model-provider association: ")
}

func UpdateModelProvider(c *gin.Context) {
	id, ok := requestID(c)
	var req ModelWithProviderRequest
	if !ok || !bindModelProvider(c, &req) {
		return
	}
	if err := service.RouteForm(req).Replace(c.Request.Context(), uint(id)); err != nil {
		if invalidModelProvider(c, err) {
			return
		}
		if err == gorm.ErrRecordNotFound {
			common.NotFound(c, "Model-provider association not found")
		} else {
			common.InternalServerError(c, "Failed to update model-provider association: "+err.Error())
		}
		return
	}

	reloadRouteRecord[models.ModelWithProvider](c, id, "model-provider association")
}

func UpdateModelProviderStatus(c *gin.Context) {
	id, ok := requestID(c)
	if !ok {
		return
	}

	var req ModelProviderStatusRequest
	if !bindBody(c, &req) {
		return
	}

	existing, ok := routeRecord[models.ModelWithProvider](c, id, "Model-provider association not found", "Failed to retrieve model-provider association: ")
	if !ok {
		return
	}
	updates := models.ModelWithProvider{Status: &req.Status}
	_, err := gorm.G[models.ModelWithProvider](models.DB).Where("id = ?", id).Updates(c.Request.Context(), updates)
	if apiFailed(c, err, "Failed to update status: ") {
		return
	}
	service.InvalidateModelRouteCache()

	existing.Status = &req.Status
	common.Success(c, existing)
}

func DeleteModelProvider(c *gin.Context) {
	id, ok := requestID(c)
	if !ok {
		return
	}

	result, err := gorm.G[models.ModelWithProvider](models.DB).Where("id = ?", id).Delete(c.Request.Context())
	finishRouteDelete(c, result, err, "model-provider association", "Model-provider association not found")
}

package handler

import (
	"strconv"

	"github.com/atopos31/llmio/common"
	"github.com/atopos31/llmio/models"
	"github.com/atopos31/llmio/service"
	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

type SystemConfigRequest struct {
	EnableSmartRouting  bool    `json:"enable_smart_routing"`
	SuccessRateWeight   float64 `json:"success_rate_weight"`
	ResponseTimeWeight  float64 `json:"response_time_weight"`
	DecayThresholdHours int     `json:"decay_threshold_hours"`
	MinWeight           int     `json:"min_weight"`
}

type ConfigValueRequest struct {
	Value string `json:"value" binding:"required"`
}

func parseID(c *gin.Context, raw, message string) (uint64, bool) {
	id, err := strconv.ParseUint(raw, 10, 64)
	if err != nil {
		common.BadRequest(c, message)
	}
	return id, err == nil
}

func requestID(c *gin.Context) (uint64, bool) {
	return parseID(c, c.Param("id"), "Invalid ID format")
}

func bindJSON(c *gin.Context, dest any, prefix string) bool {
	if err := c.ShouldBindJSON(dest); err != nil {
		common.BadRequest(c, prefix+err.Error())
		return false
	}
	return true
}

func bindBody(c *gin.Context, dest any) bool {
	return bindJSON(c, dest, "Invalid request body: ")
}

func apiFailed(c *gin.Context, err error, prefix string) bool {
	if err != nil {
		common.InternalServerError(c, prefix+err.Error())
	}
	return err != nil
}

func apiResult(c *gin.Context, data any, err error, prefix string) {
	if !apiFailed(c, err, prefix) {
		common.Success(c, data)
	}
}

func pageParams(c *gin.Context) (common.PaginationParams, bool) {
	params, err := common.ParsePagination(c)
	if err != nil {
		common.BadRequest(c, err.Error())
	}
	return params, err == nil
}

func listPage[T any](c *gin.Context, query *gorm.DB, params common.PaginationParams, label string) {
	rows := make([]T, 0)
	total, err := common.PaginateQuery(query.Order("id DESC"), params, &rows)
	if !apiFailed(c, err, "Failed to query "+label+": ") {
		common.Success(c, common.NewPaginationResponse(rows, total, params))
	}
}

func configByKey(c *gin.Context) (models.Config, bool, bool) {
	key := c.Param("key")
	config, err := gorm.G[models.Config](models.DB).Where("key = ?", key).First(c.Request.Context())
	if err == gorm.ErrRecordNotFound {
		return models.Config{Key: key}, false, true
	}
	return config, true, !apiFailed(c, err, "Failed to get config: ")
}

func configResponse(c *gin.Context, config models.Config) {
	common.Success(c, map[string]string{"key": config.Key, "value": config.Value})
}

func GetConfigByKey(c *gin.Context) {
	if config, _, ok := configByKey(c); ok {
		configResponse(c, config)
	}
}

func UpdateConfigByKey(c *gin.Context) {
	var req ConfigValueRequest
	if !bindJSON(c, &req, "Invalid request: ") {
		return
	}
	config, found, ok := configByKey(c)
	if !ok {
		return
	}
	config.Value = req.Value
	ctx := c.Request.Context()
	key := c.Param("key")
	configs := gorm.G[models.Config](models.DB)
	if found {
		_, err := configs.Where("key = ?", key).Updates(ctx, config)
		if apiFailed(c, err, "Failed to update config: ") {
			return
		}
	} else if apiFailed(c, configs.Create(ctx, &config), "Failed to create config: ") {
		return
	}
	switch key {
	case models.KeyPeakCalendar:
		service.InvalidatePeakCalendar()
	case models.KeySelfHealPolicy:
		service.InvalidateSelfHealPolicy()
	case models.KeyAnthropicCountTokens:
		InvalidateCountTokensConfig()
	}
	configResponse(c, config)
}

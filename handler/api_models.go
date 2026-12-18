package handler

import (
	"fmt"
	"log/slog"
	"strconv"
	"strings"

	"github.com/atopos31/llmio/common"
	"github.com/atopos31/llmio/consts"
	"github.com/atopos31/llmio/models"
	"github.com/atopos31/llmio/service"
	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

type ModelRequest struct {
	Name     string `json:"name"`
	Remark   string `json:"remark"`
	MaxRetry int    `json:"max_retry"`
	TimeOut  int    `json:"time_out"`
	Strategy string `json:"strategy"`
	Breaker  bool   `json:"breaker"`
	// PreferDirect 优先匹配相同协议。指针是为了区分"没传"（nil，按开处理，老客户端
	// 不改行为）与"明确关掉"（false）
	PreferDirect *bool `json:"prefer_direct"`
}

type ModelOrderRequest struct {
	ModelIDs []uint `json:"model_ids"`
}

// validateModelLimits 拦住会让转发路径秒挂的 0：MaxRetry=0 一次都不试，TimeOut=0 的
// 计时器立即到点（见 service.BalanceChat）。运行时对历史行另有兜底，这里是不让新的进来。
func validateModelLimits(req ModelRequest) error {
	if req.MaxRetry < 1 {
		return fmt.Errorf("max_retry must be >= 1, got %d", req.MaxRetry)
	}
	if req.TimeOut < 1 {
		return fmt.Errorf("time_out must be >= 1 (seconds), got %d", req.TimeOut)
	}
	return nil
}

func GetModels(c *gin.Context) {
	params, err := common.ParsePagination(c)
	if err != nil {
		common.BadRequest(c, err.Error())
		return
	}

	query := models.DB.Model(&models.Model{})

	if search := strings.TrimSpace(c.Query("search")); search != "" {
		like := "%" + search + "%"
		query = query.Where("name LIKE ?", like)
	}

	if strategy := strings.TrimSpace(c.Query("strategy")); strategy != "" {
		switch strategy {
		case consts.BalancerLottery, consts.BalancerRotor:
			query = query.Where("strategy = ?", strategy)
		default:
			common.BadRequest(c, "invalid strategy filter")
			return
		}
	}

	list := make([]models.Model, 0)
	total, err := common.PaginateQuery(query.Order("id DESC"), params, &list)
	if err != nil {
		common.InternalServerError(c, "Failed to query models: "+err.Error())
		return
	}

	response := common.NewPaginationResponse(list, total, params)
	common.Success(c, response)
}

func GetModelList(c *gin.Context) {
	if styles := c.QueryArray("type"); len(styles) > 0 {
		list, err := service.ModelsByTypes(c.Request.Context(), styles...)
		if err != nil {
			common.InternalServerError(c, err.Error())
			return
		}
		common.Success(c, list)
		return
	}
	modelsList, err := gorm.G[models.Model](models.DB).Order("id DESC").Find(c.Request.Context())
	if err != nil {
		common.InternalServerError(c, "Failed to get models: "+err.Error())
		return
	}

	common.Success(c, modelsList)
}

func CreateModel(c *gin.Context) {
	var req ModelRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		common.BadRequest(c, "Invalid request body: "+err.Error())
		return
	}
	if err := validateModelLimits(req); err != nil {
		common.BadRequest(c, err.Error())
		return
	}

	count, err := gorm.G[models.Model](models.DB).Where("name = ?", req.Name).Count(c.Request.Context(), "id")
	if err != nil {
		common.InternalServerError(c, "Database error: "+err.Error())
		return
	}
	if count > 0 {
		common.BadRequest(c, fmt.Sprintf("Model: %s already exists", req.Name))
		return
	}
	strategy := req.Strategy
	if strategy == "" {
		strategy = consts.BalancerDefault
	}

	var maxDisplayOrder int
	if err := models.DB.Model(&models.Model{}).
		Select("COALESCE(MAX(display_order), 0)").
		Scan(&maxDisplayOrder).Error; err != nil {
		common.InternalServerError(c, "Failed to query model order: "+err.Error())
		return
	}

	model := models.Model{
		Name:         req.Name,
		Remark:       req.Remark,
		MaxRetry:     req.MaxRetry,
		TimeOut:      req.TimeOut,
		Strategy:     strategy,
		Breaker:      &req.Breaker,
		PreferDirect: req.PreferDirect,
		DisplayOrder: maxDisplayOrder + 1,
	}

	if err := gorm.G[models.Model](models.DB).Create(c.Request.Context(), &model); err != nil {
		common.InternalServerError(c, "Failed to create model: "+err.Error())
		return
	}
	service.InvalidateModelRouteCache()

	common.Success(c, model)
}

func UpdateModel(c *gin.Context) {
	idStr := c.Param("id")
	id, err := strconv.ParseUint(idStr, 10, 64)
	if err != nil {
		common.BadRequest(c, "Invalid ID format")
		return
	}

	var req ModelRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		common.BadRequest(c, "Invalid request body: "+err.Error())
		return
	}
	if err := validateModelLimits(req); err != nil {
		common.BadRequest(c, err.Error())
		return
	}

	current, err := gorm.G[models.Model](models.DB).Where("id = ?", id).First(c.Request.Context())
	if err != nil {
		if err == gorm.ErrRecordNotFound {
			common.NotFound(c, "Model not found")
			return
		}
		common.InternalServerError(c, "Database error: "+err.Error())
		return
	}

	if current.Name != req.Name && service.PrivacyEngine().ReferencesModel(current.Name) {
		common.BadRequest(c, "Update the privacy policy before renaming this model")
		return
	}
	strategy := req.Strategy
	if strategy == "" {
		strategy = consts.BalancerDefault
	}

	updates := models.Model{
		Name:         req.Name,
		Remark:       req.Remark,
		MaxRetry:     req.MaxRetry,
		TimeOut:      req.TimeOut,
		Strategy:     strategy,
		Breaker:      &req.Breaker,
		PreferDirect: req.PreferDirect,
	}

	if _, err := gorm.G[models.Model](models.DB).Where("id = ?", id).Updates(c.Request.Context(), updates); err != nil {
		common.InternalServerError(c, "Failed to update model: "+err.Error())
		return
	}
	service.InvalidateModelRouteCache()

	updatedModel, err := gorm.G[models.Model](models.DB).Where("id = ?", id).First(c.Request.Context())
	if err != nil {
		common.InternalServerError(c, "Failed to retrieve updated model: "+err.Error())
		return
	}

	common.Success(c, updatedModel)
}

func UpdateModelOrder(c *gin.Context) {
	var req ModelOrderRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		common.BadRequest(c, "Invalid request body: "+err.Error())
		return
	}
	if len(req.ModelIDs) == 0 {
		common.BadRequest(c, "model_ids cannot be empty")
		return
	}

	seen := make(map[uint]struct{}, len(req.ModelIDs))
	modelIDs := make([]uint, 0, len(req.ModelIDs))
	for _, modelID := range req.ModelIDs {
		if modelID == 0 {
			common.BadRequest(c, "model_ids contains invalid value 0")
			return
		}
		if _, exists := seen[modelID]; exists {
			common.BadRequest(c, fmt.Sprintf("duplicated model_id: %d", modelID))
			return
		}
		seen[modelID] = struct{}{}
		modelIDs = append(modelIDs, modelID)
	}

	var existCount int64
	if err := models.DB.Model(&models.Model{}).Where("id IN ?", modelIDs).Count(&existCount).Error; err != nil {
		common.InternalServerError(c, "Failed to validate models: "+err.Error())
		return
	}
	if existCount != int64(len(modelIDs)) {
		common.BadRequest(c, "model_ids contains non-existing model")
		return
	}

	if err := models.DB.WithContext(c.Request.Context()).Transaction(func(tx *gorm.DB) error {
		total := len(modelIDs)
		for idx, modelID := range modelIDs {
			order := total - idx
			if err := tx.Model(&models.Model{}).
				Where("id = ?", modelID).
				Update("display_order", order).Error; err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		common.InternalServerError(c, "Failed to update model order: "+err.Error())
		return
	}
	// display_order 只影响模型展示顺序，路由解析、隐私绑定与缓存 key 均不读取；
	// 这里失效路由缓存会触发 revokeDispatch，取消正在进行的受保护请求。

	slog.Info("UpdateModelOrder", "count", len(modelIDs))
	common.Success(c, map[string]any{"updated": len(modelIDs)})
}

func DeleteModel(c *gin.Context) {
	idStr := c.Param("id")
	id, err := strconv.ParseUint(idStr, 10, 64)
	if err != nil {
		common.BadRequest(c, "Invalid ID format")
		return
	}

	if e := service.PrivacyEngine(); e.Active() {
		var m models.Model
		if err := models.DB.WithContext(c.Request.Context()).Select("name").Where("id = ?", id).Limit(1).Find(&m).Error; err != nil {
			common.InternalServerError(c, "Database error")
			return
		}
		if e.ReferencesModel(m.Name) {
			common.BadRequest(c, "Update the privacy policy before deleting this model")
			return
		}
	}
	result, err := gorm.G[models.Model](models.DB).Where("id = ?", id).Delete(c.Request.Context())
	if err != nil {
		common.InternalServerError(c, "Failed to delete model: "+err.Error())
		return
	}
	service.InvalidateModelRouteCache()

	if result == 0 {
		common.NotFound(c, "Model not found")
		return
	}

	common.Success(c, nil)
}

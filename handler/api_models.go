package handler

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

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
	// Discovery 可选公开模型元数据。nil（省略或 null）表示不改原值；显式 {} 清空可选项。
	Discovery *models.ModelDiscovery `json:"discovery"`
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

const (
	maxDiscoveryDisplayNameRunes = 100
	maxDiscoveryDescriptionRunes = 2000
	// 上限按 token 计，远高于当前公开模型的上下文窗口，只拦明显溢出的异常值。
	maxDiscoveryTokenLimit = 100_000_000
	// 报价单位为 USD / 百万 token；上限只拦明显非真实报价。
	maxDiscoveryPriceUSDPerMillion = 1_000_000.0
)

// validateModelDiscovery 校验公开元数据的长度、非负范围与有限报价。
// nil 表示请求未提供该字段，不做任何校验。
func validateModelDiscovery(discovery *models.ModelDiscovery) error {
	if discovery == nil {
		return nil
	}
	if n := utf8.RuneCountInString(discovery.DisplayName); n > maxDiscoveryDisplayNameRunes {
		return fmt.Errorf("discovery.display_name is too long: %d characters (max %d)", n, maxDiscoveryDisplayNameRunes)
	}
	if n := utf8.RuneCountInString(discovery.Description); n > maxDiscoveryDescriptionRunes {
		return fmt.Errorf("discovery.description is too long: %d characters (max %d)", n, maxDiscoveryDescriptionRunes)
	}
	if discovery.ContextLimit < 0 || discovery.ContextLimit > maxDiscoveryTokenLimit {
		return fmt.Errorf("discovery.context_limit must be between 0 and %d tokens, got %d", maxDiscoveryTokenLimit, discovery.ContextLimit)
	}
	if discovery.OutputLimit < 0 || discovery.OutputLimit > maxDiscoveryTokenLimit {
		return fmt.Errorf("discovery.output_limit must be between 0 and %d tokens, got %d", maxDiscoveryTokenLimit, discovery.OutputLimit)
	}
	if discovery.Reasoning != nil && !*discovery.Reasoning && len(discovery.ReasoningEfforts) != 0 {
		return fmt.Errorf("discovery.reasoning_efforts requires reasoning")
	}
	for i, effort := range discovery.ReasoningEfforts {
		if !models.ValidReasoningEffort(effort) || slices.Contains(discovery.ReasoningEfforts[:i], effort) {
			return fmt.Errorf("discovery.reasoning_efforts must contain unique supported levels")
		}
	}
	if discovery.DefaultReasoningEffort != "" && !slices.Contains(discovery.ReasoningEfforts, discovery.DefaultReasoningEffort) {
		return fmt.Errorf("discovery.default_reasoning_effort must be one of discovery.reasoning_efforts")
	}
	for _, price := range []struct {
		name  string
		value *float64
	}{
		{"input_price", discovery.InputPrice},
		{"output_price", discovery.OutputPrice},
		{"cache_read_price", discovery.CacheReadPrice},
	} {
		if price.value == nil {
			continue
		}
		v := *price.value
		if math.IsNaN(v) || math.IsInf(v, 0) || v < 0 || v > maxDiscoveryPriceUSDPerMillion {
			return fmt.Errorf("discovery.%s must be between 0 and %.0f USD per million tokens, got %v", price.name, maxDiscoveryPriceUSDPerMillion, v)
		}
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

// authKeyDiscoveryContext 按 Auth Key 的数据库 ID 验证密钥当前可用，并构造发现模型
// 所需的授权上下文。校验失败时已写入响应；成功时返回带授权信息的 context。
func authKeyDiscoveryContext(c *gin.Context) (context.Context, bool) {
	c.Header("Cache-Control", "private, no-store")
	id, err := strconv.ParseUint(c.Param("id"), 10, 64)
	if err != nil {
		common.BadRequest(c, "Invalid ID format")
		return nil, false
	}
	ctx := c.Request.Context()
	authKey, err := gorm.G[models.AuthKey](models.DB).Where("id = ?", id).First(ctx)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			common.NotFound(c, "Auth key not found")
			return nil, false
		}
		common.InternalServerError(c, "Failed to load auth key: "+err.Error())
		return nil, false
	}
	if authKey.Status == nil || !*authKey.Status {
		common.BadRequest(c, "Auth key is disabled")
		return nil, false
	}
	if authKey.ExpiresAt != nil && authKey.ExpiresAt.Before(time.Now()) {
		common.BadRequest(c, "Auth key has expired")
		return nil, false
	}

	allowAll := authKey.AllowAll != nil && *authKey.AllowAll
	authCtx := context.WithValue(ctx, consts.ContextKeyAllowAllModel, allowAll)
	if !allowAll {
		authCtx = context.WithValue(authCtx, consts.ContextKeyAllowModels, authKey.Models)
	}
	authCtx = context.WithValue(authCtx, consts.ContextKeyAuthKeyID, authKey.ID)
	authCtx = context.WithValue(authCtx, consts.ContextKeyAuthKeyIOLog, authKey.IOLog != nil && *authKey.IOLog)
	return authCtx, true
}

// GetOpenCodeModels 按 Auth Key 的数据库 ID 返回该设备在当前授权下、
// 按协议实际可发现的逻辑模型。响应不包含密钥，也不复用管理台无授权的
// ModelsByTypes；与公开模型列表共用授权查询。
func GetOpenCodeModels(c *gin.Context) {
	authCtx, ok := authKeyDiscoveryContext(c)
	if !ok {
		return
	}

	if c.Query("details") == "1" {
		metadata := gin.H{}
		result := gin.H{"metadata": metadata}
		for _, mode := range []string{"responses", "chat"} {
			list, err := openCodeInventory(authCtx, mode == "responses")
			if err != nil {
				common.InternalServerError(c, "Failed to discover models")
				return
			}
			names := make([]string, 0, len(list))
			details := gin.H{}
			for _, m := range list {
				names = append(names, m.Name)
				details[m.Name] = gin.H{
					"context": m.ContextLimit, "output": m.OutputLimit, "tools": m.ToolCall,
					"efforts": m.ReasoningEfforts, "default_effort": m.DefaultReasoningEffort,
				}
			}
			result[mode], metadata[mode] = names, details
		}
		common.Success(c, result)
		return
	}
	names, err := service.DiscoverModelNames(authCtx, consts.StyleOpenAIRes, consts.StyleOpenAI)
	if err != nil {
		common.InternalServerError(c, "Failed to discover models")
		return
	}
	common.Success(c, gin.H{"responses": names[consts.StyleOpenAIRes], "chat": names[consts.StyleOpenAI]})
}

// GetQuickstartModels exposes only names, not credentials or provider details.
func GetQuickstartModels(c *gin.Context) {
	ctx, ok := authKeyDiscoveryContext(c)
	if !ok {
		return
	}
	names, err := service.DiscoverModelNames(ctx, consts.StyleOpenAI, consts.StyleOpenAIRes,
		consts.StyleOpenAIDecisions, consts.StyleAnthropic, consts.StyleGemini)
	if err != nil {
		common.InternalServerError(c, "Failed to discover models")
		return
	}
	common.Success(c, gin.H{
		"openai-completions": names[consts.StyleOpenAI],
		"openai-responses":   names[consts.StyleOpenAIRes],
		"openai-decisions":   names[consts.StyleOpenAIDecisions],
		"anthropic-messages": names[consts.StyleAnthropic],
		"google-generative":  names[consts.StyleGemini],
	})
}

func GetModelList(c *gin.Context) {
	ctx := c.Request.Context()
	if styles := c.QueryArray("type"); len(styles) > 0 {
		list, err := service.ModelsByTypes(ctx, styles...)
		if err != nil {
			common.InternalServerError(c, err.Error())
			return
		}
		common.Success(c, list)
		return
	}
	var list any
	var err error
	if c.Query("with_counts") == "1" {
		list, err = service.ModelsWithAssociationCounts(ctx)
	} else {
		list, err = gorm.G[models.Model](models.DB).Order("id DESC").Find(ctx)
	}
	if err != nil {
		common.InternalServerError(c, "Failed to get models: "+err.Error())
		return
	}
	common.Success(c, list)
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
	if err := validateModelDiscovery(req.Discovery); err != nil {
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
		Discovery:    req.Discovery,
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
	if err := validateModelDiscovery(req.Discovery); err != nil {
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
		Discovery:    req.Discovery,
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

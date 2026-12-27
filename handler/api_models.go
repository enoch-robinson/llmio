package handler

import (
	"cmp"
	"context"
	"fmt"
	"log/slog"
	"math"
	"slices"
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
	params, ok := pageParams(c)
	if !ok {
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

	listPage[models.Model](c, query, params, "models")
}

// authKeyDiscoveryContext 按 Auth Key 的数据库 ID 验证密钥当前可用，并构造发现模型
// 所需的授权上下文。校验失败时已写入响应；成功时返回带授权信息的 context。
func authKeyDiscoveryContext(c *gin.Context) (context.Context, bool) {
	c.Header("Cache-Control", "private, no-store")
	id, ok := requestID(c)
	if !ok {
		return nil, false
	}
	authKey, ok := loadAuthKey(c, id)
	if !ok {
		return nil, false
	}
	ctx := c.Request.Context()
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
	var list any
	var err error
	prefix := "Failed to get models: "
	switch styles := c.QueryArray("type"); {
	case len(styles) > 0:
		list, err = service.ModelsByTypes(ctx, styles...)
		prefix = ""
	case c.Query("with_counts") == "1":
		list, err = service.ModelsWithAssociationCounts(ctx)
	default:
		list, err = gorm.G[models.Model](models.DB).Order("id DESC").Find(ctx)
	}
	apiResult(c, list, err, prefix)
}

func nameAvailable[T any](c *gin.Context, name, duplicate string) bool {
	count, err := gorm.G[T](models.DB).Where("name = ?", name).Count(c.Request.Context(), "id")
	if apiFailed(c, err, "Database error: ") {
		return false
	}
	if count > 0 {
		common.BadRequest(c, duplicate)
		return false
	}
	return true
}

func routeRecord[T any](c *gin.Context, id uint64, missing, prefix string) (T, bool) {
	record, err := gorm.G[T](models.DB).Where("id = ?", id).First(c.Request.Context())
	if err == gorm.ErrRecordNotFound {
		common.NotFound(c, missing)
		return record, false
	}
	return record, !apiFailed(c, err, prefix)
}

func createRouteRecord[T any](c *gin.Context, record T, label string) {
	err := gorm.G[T](models.DB).Create(c.Request.Context(), &record)
	if !apiFailed(c, err, "Failed to create "+label+": ") {
		service.InvalidateModelRouteCache()
		common.Success(c, record)
	}
}

func updateRouteRecord[T any](c *gin.Context, id uint64, changes T, label string) {
	_, err := gorm.G[T](models.DB).Where("id = ?", id).Updates(c.Request.Context(), changes)
	if !apiFailed(c, err, "Failed to update "+label+": ") {
		service.InvalidateModelRouteCache()
		reloadRouteRecord[T](c, id, label)
	}
}

func reloadRouteRecord[T any](c *gin.Context, id uint64, label string) {
	record, err := gorm.G[T](models.DB).Where("id = ?", id).First(c.Request.Context())
	apiResult(c, record, err, "Failed to retrieve updated "+label+": ")
}

func finishRouteDelete(c *gin.Context, rows int, err error, label, missing string) {
	if apiFailed(c, err, "Failed to delete "+label+": ") {
		return
	}
	service.InvalidateModelRouteCache()
	if rows == 0 {
		common.NotFound(c, missing)
		return
	}
	common.Success(c, nil)
}

func bindModel(c *gin.Context) *models.Model {
	var req ModelRequest
	if !bindBody(c, &req) {
		return nil
	}
	if err := validateModelLimits(req); err != nil {
		common.BadRequest(c, err.Error())
		return nil
	}
	if err := validateModelDiscovery(req.Discovery); err != nil {
		common.BadRequest(c, err.Error())
		return nil
	}
	return &models.Model{
		Name:         req.Name,
		Remark:       req.Remark,
		MaxRetry:     req.MaxRetry,
		TimeOut:      req.TimeOut,
		Strategy:     cmp.Or(req.Strategy, consts.BalancerDefault),
		Breaker:      &req.Breaker,
		PreferDirect: req.PreferDirect,
		Discovery:    req.Discovery,
	}
}

func CreateModel(c *gin.Context) {
	model := bindModel(c)
	if model == nil || !nameAvailable[models.Model](c, model.Name, fmt.Sprintf("Model: %s already exists", model.Name)) {
		return
	}
	var maxDisplayOrder int
	if err := models.DB.Model(&models.Model{}).
		Select("COALESCE(MAX(display_order), 0)").
		Scan(&maxDisplayOrder).Error; err != nil {
		common.InternalServerError(c, "Failed to query model order: "+err.Error())
		return
	}

	model.DisplayOrder = maxDisplayOrder + 1
	createRouteRecord(c, *model, "model")
}

func UpdateModel(c *gin.Context) {
	id, ok := requestID(c)
	if !ok {
		return
	}
	updates := bindModel(c)
	if updates == nil {
		return
	}
	current, ok := routeRecord[models.Model](c, id, "Model not found", "Database error: ")
	if !ok {
		return
	}
	if current.Name != updates.Name && service.PrivacyEngine().ReferencesModel(current.Name) {
		common.BadRequest(c, "Update the privacy policy before renaming this model")
		return
	}
	updateRouteRecord(c, id, *updates, "model")
}

func UpdateModelOrder(c *gin.Context) {
	var req ModelOrderRequest
	if !bindBody(c, &req) {
		return
	}
	if len(req.ModelIDs) == 0 {
		common.BadRequest(c, "model_ids cannot be empty")
		return
	}

	seen := make(map[uint]struct{}, len(req.ModelIDs))
	modelIDs := req.ModelIDs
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
	id, ok := requestID(c)
	if !ok {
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
	finishRouteDelete(c, result, err, "model", "Model not found")
}

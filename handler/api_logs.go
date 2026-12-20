package handler

import (
	"cmp"
	"log/slog"
	"slices"
	"strconv"
	"time"

	"github.com/atopos31/llmio/common"
	"github.com/atopos31/llmio/models"
	"github.com/atopos31/llmio/service"
	"github.com/gin-gonic/gin"
	"github.com/samber/lo"
	"gorm.io/gorm"
)

type WrapLog struct {
	models.ChatLog
	KeyName string `json:"key_name"`
}

type CleanLogsRequest struct {
	Type  string `json:"type"`  // "count" 或 "days"
	Value int    `json:"value"` // 数量或天数
}

func GetRequestLogs(c *gin.Context) {
	params, err := common.ParsePagination(c)
	if err != nil {
		common.BadRequest(c, err.Error())
		return
	}

	providerName := c.Query("provider_name")
	providerModel := c.Query("provider_model")
	name := c.Query("name")
	status := c.Query("status")
	style := c.Query("style")
	authKeyID := c.Query("auth_key_id")
	traceID := c.Query("trace_id")
	sessionID := c.Query("session_id")
	logID := c.Query("id")

	var (
		from, to       time.Time
		fromSet, toSet bool
	)
	if raw, ok := c.GetQuery("from"); ok {
		t, err := parseFlexibleTime(raw)
		if err != nil {
			common.BadRequest(c, "Invalid from: "+err.Error())
			return
		}
		from, fromSet = t, true
	}
	if raw, ok := c.GetQuery("to"); ok {
		t, err := parseFlexibleTime(raw)
		if err != nil {
			common.BadRequest(c, "Invalid to: "+err.Error())
			return
		}
		to, toSet = t, true
	}
	if fromSet && toSet && !from.Before(to) {
		common.BadRequest(c, "from must be earlier than to")
		return
	}

	query := models.DB.Model(&models.ChatLog{})

	// 这些维度是**多值**的：逗号分隔表示"任一命中"，与 /api/metrics/stats
	// 的口径一致（那里也是 splitCSV + IN）。维度本身就是一组取值
	// （上游模型名、请求名、供应商、状态、协议、密钥、UA），看日志时最常见的
	// 诉求是"这几个一起看"。
	//
	// trace_id / session_id / id 保持精确匹配：它们是"某一次具体请求"的标识，
	// 多选没有语义；它们各自的取值也长，拼成查询串不便于人写。
	providerNames := splitCSV(providerName)
	if len(providerNames) > 0 {
		query = query.Where("provider_name IN ?", providerNames)
	}

	// provider_model 是真正发给上游的模型 id。前端很早就在发这个参数（按模型
	// 下钻时用），后端一直不认，等于静默丢弃——现在补上，与 name 同形。
	providerModels := splitCSV(providerModel)
	if len(providerModels) > 0 {
		query = query.Where("provider_model IN ?", providerModels)
	}

	names := splitCSV(name)
	if len(names) > 0 {
		query = query.Where("name IN ?", names)
	}

	statuses := splitCSV(status)
	if len(statuses) > 0 {
		query = query.Where("status IN ?", statuses)
	}

	styles := splitCSV(style)
	if len(styles) > 0 {
		query = query.Where("style IN ?", styles)
	}

	userAgents := splitCSV(c.Query("ua"))
	if len(userAgents) > 0 {
		query = query.Where("user_agent IN ?", userAgents)
	}

	// 密钥 id 走数字解析而不是当成字符串塞进 IN：列是整型，让 SQLite 逐个
	// 做隐式转换虽然也判得对，但 "abc" 这种输入会静默变成"查不到"，
	// 用户看到的是空列表而不是"你的筛选值不合法"。
	keyIDs, err := parseUintCSV(authKeyID)
	if err != nil {
		common.BadRequest(c, "Invalid auth_key_id: "+err.Error())
		return
	}
	if len(keyIDs) > 0 {
		query = query.Where("auth_key_id IN ?", keyIDs)
	}

	if traceID != "" {
		query = query.Where("trace_id = ?", traceID)
	}

	if sessionID != "" {
		query = query.Where("session_id = ?", sessionID)
	}

	if logID != "" {
		query = query.Where("id = ?", logID)
	}

	if fromSet {
		query = query.Where("created_at >= ?", from)
	}
	if toSet {
		query = query.Where("created_at < ?", to)
	}

	// 无时间窗口的第一页才要并入在途请求；有窗口时只取持久化行，与 stats 口径一致。
	// 在途请求同样要过一遍上面所有筛选条件，否则按 id/session/ua 等取数会被它顶掉。
	matchesInflight := func(log models.ChatLog) bool {
		if len(providerNames) > 0 && !slices.Contains(providerNames, log.ProviderName) {
			return false
		}
		if len(providerModels) > 0 && !slices.Contains(providerModels, log.ProviderModel) {
			return false
		}
		if len(names) > 0 && !slices.Contains(names, log.Name) {
			return false
		}
		if len(statuses) > 0 && !slices.Contains(statuses, log.Status) {
			return false
		}
		if len(styles) > 0 && !slices.Contains(styles, log.Style) {
			return false
		}
		if len(userAgents) > 0 && !slices.Contains(userAgents, log.UserAgent) {
			return false
		}
		if len(keyIDs) > 0 && !slices.Contains(keyIDs, log.AuthKeyID) {
			return false
		}
		if traceID != "" && log.TraceID != traceID {
			return false
		}
		if sessionID != "" && log.SessionID != sessionID {
			return false
		}
		if logID != "" && strconv.FormatUint(uint64(log.ID), 10) != logID {
			return false
		}
		return true
	}

	var logs []models.ChatLog
	total, err := common.PaginateQuery(
		query.Order("id DESC"),
		params,
		&logs,
	)
	if err != nil {
		common.InternalServerError(c, "Failed to query logs: "+err.Error())
		return
	}

	// page_size、total 和 pages 只描述已落库的日志。第一页额外附带在途预览，
	// 不挤掉下一页 OFFSET 会跳过的历史行；高并发时限制预览大小，保留真实计数。
	inflightTotal := 0
	if params.Page == 1 && !fromSet && !toSet {
		running := service.RunningLogs()
		if len(running) > 0 {
			running = slices.DeleteFunc(running, func(log models.ChatLog) bool {
				return !matchesInflight(log)
			})
		}
		if len(running) > 0 {
			// 稳定的展示顺序：id 大的在前，与列表的 ORDER BY id DESC 一致。
			slices.SortFunc(running, func(a, b models.ChatLog) int {
				return cmp.Compare(b.ID, a.ID)
			})
			inflightTotal = len(running)
			logs = append(running[:min(inflightTotal, common.MaxPageSize)], logs...)
		}
	}

	keys, err := gorm.G[models.AuthKey](models.DB).Where("id IN ?", lo.Map(logs, func(log models.ChatLog, _ int) uint { return log.AuthKeyID })).Find(c.Request.Context())
	if err != nil {
		common.InternalServerError(c, "Failed to query auth keys: "+err.Error())
		return
	}

	keyMap := lo.KeyBy(keys, func(key models.AuthKey) uint { return key.ID })

	wrapLogs := make([]WrapLog, 0)
	for _, log := range logs {
		var keyName string
		if key, ok := keyMap[log.AuthKeyID]; ok {
			keyName = key.Name
		}
		if log.AuthKeyID == 0 {
			keyName = "admin"
		}
		wrapLogs = append(wrapLogs, WrapLog{
			ChatLog: log,
			KeyName: keyName,
		})
	}

	common.Success(c, struct {
		common.PaginationResponse
		InflightTotal int `json:"inflight_total"`
	}{
		PaginationResponse: common.NewPaginationResponse(wrapLogs, total, params),
		InflightTotal:      inflightTotal,
	})
}

func GetChatIO(c *gin.Context) {
	id := c.Param("id")

	chatIO, err := gorm.G[models.ChatIO](models.DB).Where("log_id = ?", id).First(c.Request.Context())
	if err != nil {
		common.NotFound(c, "ChatIO not found")
		return
	}

	var style string
	chatLog, err := gorm.G[models.ChatLog](models.DB).Where("id = ?", id).First(c.Request.Context())
	if err == nil {
		style = chatLog.Style
	}

	common.Success(c, gin.H{
		"ID":        chatIO.ID,
		"CreatedAt": chatIO.CreatedAt,
		"UpdatedAt": chatIO.UpdatedAt,
		"DeletedAt": chatIO.DeletedAt,
		"LogId":     chatIO.LogId,
		// 必须显式转成 string：Input 是 []byte 的具名类型，直接塞进 gin.H 会被
		// encoding/json 当成二进制编成 base64，前端收到的就是一串乱码。
		// 到这里为止 input 已经由 AfterFind 还原成原始请求体了。
		"Input":         string(chatIO.Input),
		"OfString":      chatIO.OfString,
		"OfStringArray": chatIO.OfStringArray,
		"Style":         style,
	})
}

func GetUserAgents(c *gin.Context) {
	var userAgents []string

	if err := models.DB.Model(&models.ChatLog{}).
		Where("user_agent IS NOT NULL AND user_agent != ''").
		Distinct("user_agent").
		Pluck("user_agent", &userAgents).
		Error; err != nil {
		common.InternalServerError(c, "Failed to query user agents: "+err.Error())
		return
	}

	common.Success(c, userAgents)
}

// GetProviderModelList 获取所有不重复的上游模型名（chat_logs.provider_model）。
//
// 它和 /models/select 不是一回事：后者是本地配的别名表（请求名），
// 这个是从历史日志里观测到的、真正发给上游的模型 id。日志页的"模型"筛选
// 要按后者取值，否则筛选项和分组名对不上。同名可以跨提供商，所以这里
// 只取模型名本身，不带上提供商——要按两者组合看走 /metrics/stats 的
// byModelProvider 维度（那一维按**请求名**分组，不按上游模型名）。
//
// 与 GetUserAgents 同形：只取非空去重值，按字母序返回，下拉框里顺序稳定。
func GetProviderModelList(c *gin.Context) {
	var providerModels []string

	if err := models.DB.Model(&models.ChatLog{}).
		Where("provider_model IS NOT NULL AND provider_model != ''").
		Distinct("provider_model").
		Order("provider_model").
		Pluck("provider_model", &providerModels).
		Error; err != nil {
		common.InternalServerError(c, "Failed to query provider models: "+err.Error())
		return
	}

	common.Success(c, providerModels)
}

func CleanLogs(c *gin.Context) {
	start := time.Now()
	var req CleanLogsRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		common.BadRequest(c, "Invalid request: "+err.Error())
		return
	}

	if req.Value <= 0 {
		common.BadRequest(c, "Value must be greater than 0")
		return
	}

	var deletedCount int64

	switch req.Type {
	case "count":
		// 只查第 N 新的 ID。少于 N 条时查不到阈值，无需把整批 ID 读入内存。
		var minID uint
		if err := models.DB.Model(&models.ChatLog{}).
			Select("id").
			Order("id DESC").
			Offset(req.Value - 1).Limit(1).
			Scan(&minID).Error; err != nil {
			common.InternalServerError(c, "Failed to query min ID: "+err.Error())
			return
		}

		if minID == 0 {
			common.Success(c, map[string]any{"deleted_count": 0})
			return
		}

		if err := models.DB.Unscoped().Where("log_id IN (SELECT id FROM chat_logs WHERE id < ?)", minID).Delete(&models.ChatIO{}).Error; err != nil {
			common.InternalServerError(c, "Failed to delete chat IO: "+err.Error())
			return
		}

		result := models.DB.Unscoped().Where("id < ?", minID).Delete(&models.ChatLog{})
		if result.Error != nil {
			common.InternalServerError(c, "Failed to delete logs: "+result.Error.Error())
			return
		}
		deletedCount = result.RowsAffected

	case "days":
		// 限制手动清理的日期偏移，避免极大整数在 AddDate 中回绕。
		if req.Value > 365000 {
			common.BadRequest(c, "Retention must not exceed 365000 days")
			return
		}
		count, err := service.CleanLogsByDays(c.Request.Context(), req.Value)
		if err != nil {
			common.InternalServerError(c, "Failed to delete logs: "+err.Error())
			return
		}
		deletedCount = count

	default:
		common.BadRequest(c, "Invalid type: must be 'count' or 'days'")
		return
	}

	retentionDays := 0
	if req.Type == "days" {
		retentionDays = req.Value
	}
	record := models.LogCleanupRecord{
		RetentionDays: retentionDays,
		DeletedCount:  deletedCount,
		DurationMs:    time.Since(start).Milliseconds(),
		Source:        "manual",
		Type:          req.Type,
	}
	if err := gorm.G[models.LogCleanupRecord](models.DB).Create(c.Request.Context(), &record); err != nil {
		slog.Error("failed to save cleanup record", "error", err)
	}

	common.Success(c, map[string]any{"deleted_count": deletedCount})
}

func GetCleanupHistory(c *gin.Context) {
	params, err := common.ParsePagination(c)
	if err != nil {
		common.BadRequest(c, err.Error())
		return
	}

	query := models.DB.Model(&models.LogCleanupRecord{}).Order("id DESC")

	var records []models.LogCleanupRecord
	total, err := common.PaginateQuery(query, params, &records)
	if err != nil {
		common.InternalServerError(c, "Failed to query cleanup history: "+err.Error())
		return
	}

	common.Success(c, common.NewPaginationResponse(records, total, params))
}

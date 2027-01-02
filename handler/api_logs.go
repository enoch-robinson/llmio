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

func logTimeBound(c *gin.Context, key string) (*time.Time, error) {
	raw, ok := c.GetQuery(key)
	if !ok {
		return nil, nil
	}
	bound, err := parseFlexibleTime(raw)
	return &bound, err
}

func outsideLogFilter[T comparable](values []T, value T) bool {
	return len(values) > 0 && !slices.Contains(values, value)
}

func GetRequestLogs(c *gin.Context) {
	params, err := common.ParsePagination(c)
	if err != nil {
		common.BadRequest(c, err.Error())
		return
	}

	from, err := logTimeBound(c, "from")
	if err != nil {
		common.BadRequest(c, "Invalid from: "+err.Error())
		return
	}
	to, err := logTimeBound(c, "to")
	if err != nil {
		common.BadRequest(c, "Invalid to: "+err.Error())
		return
	}
	if from != nil && to != nil && !from.Before(*to) {
		common.BadRequest(c, "from must be earlier than to")
		return
	}

	query := models.DB.Model(&models.ChatLog{}).WithContext(c.Request.Context())

	csv := func(column, raw string) []string {
		values := splitCSV(raw)
		if len(values) > 0 {
			query = query.Where(column+" IN ?", values)
		}
		return values
	}
	providerNames := csv("provider_name", c.Query("provider_name"))
	providerModels := csv("provider_model", c.Query("provider_model"))
	names := csv("name", c.Query("name"))
	statuses := csv("status", c.Query("status"))
	styles := csv("style", c.Query("style"))
	userAgents := parseUserAgents(c)
	if len(userAgents) > 0 {
		query = query.Where("user_agent IN ?", userAgents)
	}

	// 密钥 id 走数字解析而不是当成字符串塞进 IN：列是整型，让 SQLite 逐个
	// 做隐式转换虽然也判得对，但 "abc" 这种输入会静默变成"查不到"，
	// 用户看到的是空列表而不是"你的筛选值不合法"。
	keyIDs, err := parseUintCSV(c.Query("auth_key_id"))
	if err != nil {
		common.BadRequest(c, "Invalid auth_key_id: "+err.Error())
		return
	}
	if len(keyIDs) > 0 {
		query = query.Where("auth_key_id IN ?", keyIDs)
	}

	// trace_id / session_id / id 保持精确匹配：它们是"某一次具体请求"的标识，
	// 多选没有语义；它们各自的取值也长，拼成查询串不便于人写。
	exact := func(column string) string {
		value := c.Query(column)
		if value != "" {
			query = query.Where(column+" = ?", value)
		}
		return value
	}
	traceID := exact("trace_id")
	sessionID := exact("session_id")
	logID := exact("id")

	if from != nil {
		query = query.Where("created_at >= ?", *from)
	}
	if to != nil {
		query = query.Where("created_at < ?", *to)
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
	if params.Page == 1 && from == nil && to == nil {
		running := slices.DeleteFunc(service.RunningLogs(), func(log models.ChatLog) bool {
			return outsideLogFilter(providerNames, log.ProviderName) ||
				outsideLogFilter(providerModels, log.ProviderModel) ||
				outsideLogFilter(names, log.Name) ||
				outsideLogFilter(statuses, log.Status) ||
				outsideLogFilter(styles, log.Style) ||
				outsideLogFilter(userAgents, log.UserAgent) ||
				outsideLogFilter(keyIDs, log.AuthKeyID) ||
				(traceID != "" && log.TraceID != traceID) ||
				(sessionID != "" && log.SessionID != sessionID) ||
				(logID != "" && strconv.FormatUint(uint64(log.ID), 10) != logID)
		})
		if len(running) > 0 {
			// 稳定的展示顺序：id 大的在前，与列表的 ORDER BY id DESC 一致。
			slices.SortFunc(running, func(a, b models.ChatLog) int {
				return cmp.Compare(b.ID, a.ID)
			})
			inflightTotal = len(running)
			logs = append(running[:min(inflightTotal, common.MaxPageSize)], logs...)
		}
	}

	ids := lo.Map(logs, func(log models.ChatLog, _ int) uint {
		return log.AuthKeyID
	})
	keys, err := gorm.G[models.AuthKey](models.DB).Where("id IN ?", ids).Find(c.Request.Context())
	if err != nil {
		common.InternalServerError(c, "Failed to query auth keys: "+err.Error())
		return
	}

	keyNames := make(map[uint]string, len(keys)+1)
	for _, key := range keys {
		keyNames[key.ID] = key.Name
	}
	keyNames[0] = "admin"
	wrapLogs := make([]WrapLog, len(logs))
	for i, log := range logs {
		wrapLogs[i] = WrapLog{
			ChatLog: log,
			KeyName: keyNames[log.AuthKeyID],
		}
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

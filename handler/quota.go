package handler

import (
	"net/http"
	"strings"

	"github.com/atopos31/llmio/common"
	"github.com/atopos31/llmio/quota"
	"github.com/atopos31/llmio/service"
	"github.com/gin-gonic/gin"
)

// 缓存必须跨请求存活，否则每次请求都重新打一遍上游。
var quotaStore = service.NewQuotaStore("")

func requireQuotaWrite(c *gin.Context) bool {
	if quota.WriteAllowed() {
		return true
	}
	common.Forbidden(c, "配额写操作已被禁用（LLMIO_QUOTA_ALLOW_WRITE=false）")
	return false
}

func GetQuotaConfig(c *gin.Context) {
	cfg, err := quotaStore.SafeConfig()
	if apiFailed(c, err, "") {
		return
	}
	common.Success(c, gin.H{
		"config":         cfg,
		"builtins":       quota.ListBuiltins(),
		"configPath":     quotaStore.Path(),
		"writeEnabled":   quota.WriteAllowed(),
		"defaultRefresh": quota.DefaultRefreshInterval,
		"defaultWarning": quota.DefaultWarningAt,
	})
}

func UpdateQuotaConfig(c *gin.Context) {
	if !requireQuotaWrite(c) {
		return
	}
	var body struct {
		RefreshInterval int     `json:"refreshInterval"`
		WarningAt       float64 `json:"warningAt"`
	}
	if err := c.ShouldBindJSON(&body); err != nil {
		common.BadRequest(c, `请求体应形如 {"refreshInterval": 120, "warningAt": 80}`)
		return
	}
	cfg, err := quotaStore.UpdateConfig(body.RefreshInterval, body.WarningAt)
	quotaWriteResult(c, cfg, err)
}

const invalidQuotaSource = "请求体不是合法的数据源配置: "

func UpsertQuotaSource(c *gin.Context) {
	var src quota.Source
	if !requireQuotaWrite(c) || !bindJSON(c, &src, invalidQuotaSource) {
		return
	}
	saved, err := quotaStore.UpsertSource(src, c.Request.Method == http.MethodPost)
	quotaWriteResult(c, saved, err)
}

func quotaWriteResult(c *gin.Context, data any, err error) {
	if isQuotaInputError(err) {
		common.BadRequest(c, err.Error())
		return
	}
	apiResult(c, data, err, "")
}

func DeleteQuotaSource(c *gin.Context) {
	if !requireQuotaWrite(c) {
		return
	}
	id := c.Param("id")
	ok, err := quotaStore.RemoveSource(id)
	if apiFailed(c, err, "") {
		return
	}
	if !ok {
		common.NotFound(c, "未找到数据源: "+id)
		return
	}
	common.Success(c, gin.H{"id": id})
}

func RunQuotaSources(c *gin.Context) {
	force := strings.EqualFold(c.Query("force"), "true")
	res, err := quotaStore.RunAll(c.Request.Context(), force, splitCSV(c.Query("ids")))
	apiResult(c, res, err, "")
}

func RefreshQuotaSource(c *gin.Context) {
	id := strings.TrimSpace(c.Param("id"))
	if id == "" {
		common.BadRequest(c, "缺少数据源 id")
		return
	}
	res, err := quotaStore.RefreshSource(c.Request.Context(), id)
	apiResult(c, res, err, "")
}

// 试跑不落盘、不写缓存，因此只读模式下也开放。
func TestQuotaSource(c *gin.Context) {
	var src quota.Source
	if bindJSON(c, &src, invalidQuotaSource) {
		common.Success(c, quotaStore.TestSource(c.Request.Context(), src))
	}
}

func isQuotaInputError(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	for _, kw := range []string{
		"需要填写", "未知内置适配器", "未知数据源类型", "需要账号会话",
		"已存在", "不能为负", "应在", "重复",
	} {
		if strings.Contains(msg, kw) {
			return true
		}
	}
	return false
}

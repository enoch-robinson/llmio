package handler

import (
	"strings"
	"unicode/utf8"

	"github.com/atopos31/llmio/common"
	"github.com/atopos31/llmio/service/modelmeta"
	"github.com/gin-gonic/gin"
)

// ResolveModelMetadata 按逻辑模型名预览公开元数据。
//
// 这是一个只读管理端端点：不读写模型表，也不把逻辑模型名发送给任何第三方。
// 目录抓取只复用既有固定公共地址的缓存/拉取；来源不包含价格、备注或内部
// 采购信息。前端只把结果作为自动识别预览展示，保存路径仍沿用既有 Create/Update。
type ResolveModelMetadataRequest struct {
	Name string `json:"name"`
}

func ResolveModelMetadata(c *gin.Context) {
	var req ResolveModelMetadataRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		common.BadRequest(c, "Invalid request body: "+err.Error())
		return
	}
	name := strings.TrimSpace(req.Name)
	if name == "" {
		common.BadRequest(c, "name is required")
		return
	}
	if utf8.RuneCountInString(name) > 200 {
		common.BadRequest(c, "name is too long")
		return
	}
	resolved := modelMetaManager().ResolveByName(c.Request.Context(), name, modelmeta.LoadPolicy(c.Request.Context()))
	common.Success(c, resolved)
}

package handler

import (
	"cmp"
	"context"
	"encoding/base64"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/atopos31/llmio/consts"
	"github.com/atopos31/llmio/service"
	"github.com/gin-gonic/gin"
)

// 所有格式共用可见范围。详情也在同一查询内过滤，未授权和不存在不可区分。
func discovery(c *gin.Context, style, id string) ([]service.PublicModel, bool) {
	c.Header("Cache-Control", "private, no-store")
	if id == "" && c.Param("id") != "" {
		discoveryError(c, style, http.StatusNotFound)
		return nil, false
	}
	queryStyle := style
	endpoint := strings.TrimPrefix(strings.TrimPrefix(c.Query("endpoints"), "/api"), "/v1/")
	if style == consts.StyleOpenAI && endpoint == "responses" {
		queryStyle = consts.StyleOpenAIRes
	}
	list, err := service.DiscoverModels(c.Request.Context(), queryStyle, id)
	if err != nil {
		slog.Error("model discovery failed", "error", err)
		discoveryError(c, style, http.StatusInternalServerError)
		return nil, false
	}
	if style == consts.StyleOpenAI && endpoint == "chat/completions" {
		list = slices.DeleteFunc(list, func(m service.PublicModel) bool { return !m.Chat })
	}
	if id != "" && len(list) == 0 {
		discoveryError(c, style, http.StatusNotFound)
		return nil, false
	}
	return list, true
}

func discoveryError(c *gin.Context, style string, status int) {
	message, kind, code := "Model discovery failed", "api_error", "INTERNAL"
	switch status {
	case http.StatusNotFound:
		message, kind, code = "Model not found", "not_found_error", "NOT_FOUND"
	case http.StatusBadRequest:
		message, kind, code = "Invalid model list parameters", "invalid_request_error", "INVALID_ARGUMENT"
	}
	switch style {
	case consts.StyleGemini:
		c.JSON(status, gin.H{"error": gin.H{"message": message, "code": status, "status": code}})
	case consts.StyleAnthropic:
		c.JSON(status, gin.H{"type": "error", "error": gin.H{"type": kind, "message": message}})
	default:
		c.JSON(status, gin.H{"error": gin.H{"type": kind, "message": message}})
	}
}

// 不传分页参数时仍返回完整目录，兼容只发一次 GET 的客户端。游标只在
// 已授权的结果内查找，避免通过跨密钥复用游标探知其他模型。
func modelPage(c *gin.Context, style string, list []service.PublicModel) ([]service.PublicModel, bool, bool) {
	size, after, before := c.Query("limit"), c.Query("after"), ""
	switch style {
	case consts.StyleAnthropic:
		after, before = c.Query("after_id"), c.Query("before_id")
	case consts.StyleGemini:
		size, after = c.Query("pageSize"), ""
		if token := c.Query("pageToken"); token != "" {
			decoded, err := base64.RawURLEncoding.DecodeString(token)
			if err != nil || len(decoded) == 0 {
				return nil, false, false
			}
			after = string(decoded)
		}
	}
	if after != "" && before != "" {
		return nil, false, false
	}
	if cursor := cmp.Or(after, before); cursor != "" {
		idx := slices.IndexFunc(list, func(m service.PublicModel) bool { return m.Name == cursor })
		if idx < 0 {
			return nil, false, false
		}
		if before != "" {
			list = list[:idx]
		} else {
			list = list[idx+1:]
		}
	}
	if size == "" {
		return list, false, true
	}
	n, err := strconv.Atoi(size)
	if err != nil || n < 1 || n > 1000 {
		return nil, false, false
	}
	if len(list) <= n {
		return list, false, true
	}
	if before != "" {
		return list[len(list)-n:], true, true
	}
	return list[:n], true, true
}

func OpenAIModelsHandler(c *gin.Context) {
	serveModels(c, consts.StyleOpenAI, openAIModel)
}

func AnthropicModelsHandler(c *gin.Context) {
	serveModels(c, consts.StyleAnthropic, anthropicModel)
}

func GeminiModelsHandler(c *gin.Context) {
	serveModels(c, consts.StyleGemini, geminiModel)
}

func serveModels(c *gin.Context, style string, render func(service.PublicModel) gin.H) {
	id := strings.TrimPrefix(c.Param("id"), "/")
	list, ok := discovery(c, style, id)
	if !ok {
		return
	}
	if id != "" {
		c.JSON(http.StatusOK, render(list[0]))
		return
	}
	page, more, ok := modelPage(c, style, list)
	if !ok {
		discoveryError(c, style, http.StatusBadRequest)
		return
	}
	data := make([]gin.H, 0, len(page))
	for _, m := range page {
		data = append(data, render(m))
	}
	if style == consts.StyleGemini {
		body := gin.H{"models": data}
		if more {
			body["nextPageToken"] = base64.RawURLEncoding.EncodeToString([]byte(page[len(page)-1].Name))
		}
		c.JSON(http.StatusOK, body)
		return
	}
	body := gin.H{"data": data, "has_more": more}
	if len(page) > 0 {
		body["first_id"], body["last_id"] = page[0].Name, page[len(page)-1].Name
	}
	if style == consts.StyleOpenAI {
		body["object"] = "list"
	}
	c.JSON(http.StatusOK, body)
}

func OpenRouterModelHandler(c *gin.Context) {
	id := strings.TrimPrefix(c.Param("author")+c.Param("id"), "/")
	if list, ok := discovery(c, consts.StyleOpenAI, id); ok {
		c.JSON(http.StatusOK, gin.H{"data": openAIModel(list[0])})
	}
}

func LiteLLMModelInfoHandler(c *gin.Context) {
	list, ok := discovery(c, consts.StyleOpenAI, c.Query("model"))
	if !ok {
		return
	}
	writeModelInfo(c, list)
}

func writeModelInfo(c *gin.Context, list []service.PublicModel) {
	data := make([]gin.H, 0, len(list))
	for _, m := range list {
		data = append(data, liteLLMModel(m))
	}
	c.JSON(http.StatusOK, gin.H{"data": data})
}

// OpenCode imports every returned deployment regardless of its mode. Bind the
// inventory to the configured adapter, not to user-supplied query parameters.
func RegisterOpenCodeDiscovery(group *gin.RouterGroup, prefix, style string) {
	group.GET(prefix+"/model/info", OpenCodeDiscovery(style, false))
	group.GET(prefix+"/native/model/info", OpenCodeDiscovery(style, true))
}

func OpenCodeDiscovery(style string, nativeOnly bool) gin.HandlerFunc {
	return func(c *gin.Context) {
		c.Header("Cache-Control", "private, no-store")
		list, err := openCodeInventory(c.Request.Context(), style, nativeOnly)
		if err != nil {
			discoveryError(c, style, http.StatusInternalServerError)
			return
		}
		writeModelInfo(c, list)
	}
}

func openCodeInventory(ctx context.Context, style string, nativeOnly bool) ([]service.PublicModel, error) {
	list, err := service.DiscoverProtocolModels(ctx, style, nativeOnly)
	if err != nil {
		return nil, err
	}
	for i := range list {
		list[i].Chat = style == consts.StyleOpenAI
		list[i].Responses = style == consts.StyleOpenAIRes
		list[i].Messages = style == consts.StyleAnthropic
		// An omitted list invites the client to invent variants for unknown
		// or mixed deployments. An explicit empty array suppresses inference.
		if list[i].ReasoningEfforts == nil {
			list[i].ReasoningEfforts = []string{}
		}
	}
	return list, nil
}

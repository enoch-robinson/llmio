package handler

import (
	"net/http"

	"github.com/atopos31/llmio/common"
	"github.com/atopos31/llmio/internal/chatgpt"
	"github.com/atopos31/llmio/service"
	"github.com/gin-gonic/gin"
)

func RegisterChatGPT(router *gin.Engine, api *gin.RouterGroup, admin bool) {
	m := chatgpt.Default
	if !admin {
		m = nil
	}
	api.GET("/chatgpt", func(c *gin.Context) {
		c.Header("Cache-Control", "no-store")
		common.Success(c, m.Status())
	})
	if m == nil {
		return
	}
	group := api.Group("/chatgpt", func(c *gin.Context) { c.Header("Cache-Control", "no-store") })
	group.POST("/pair", func(c *gin.Context) { common.Success(c, gin.H{"code": m.Pair()}) })
	group.DELETE("/pair", func(c *gin.Context) { m.Cancel(); common.Success(c, nil) })
	for path, action := range map[string]func(*gin.Context) error{
		"/sync":    func(c *gin.Context) error { return m.Sync(c.Request.Context()) },
		"/refresh": func(c *gin.Context) error { return m.Refresh(c.Request.Context()) },
		"":         func(c *gin.Context) error { return m.Disconnect(c.Request.Context()) },
	} {
		method := http.MethodPost
		if path == "" {
			method = http.MethodDelete
		}
		group.Handle(method, path, func(c *gin.Context) {
			if err := action(c); err != nil {
				common.BadRequest(c, err.Error())
				return
			}
			common.Success(c, m.Status())
		})
	}
	// Loopback helper has no administrator token. Its short-lived capabilities
	// are exchanged once and only in POST bodies (never in access-log URLs).
	pair := router.Group("/oauth/chatgpt", func(c *gin.Context) {
		c.Header("Cache-Control", "no-store")
		if c.GetHeader("Origin") != "" || c.ContentType() != "application/json" {
			c.AbortWithStatus(http.StatusForbidden)
			return
		}
		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 16<<10)
	})
	pair.POST("/start", func(c *gin.Context) {
		var r struct {
			Code string
			Port uint16
		}
		if c.ShouldBindJSON(&r) != nil {
			c.AbortWithStatus(400)
			return
		}
		u, secret, err := m.Start(r.Code, r.Port)
		if err != nil {
			c.AbortWithStatus(403)
			return
		}
		common.Success(c, gin.H{"url": u, "secret": secret})
	})
	pair.POST("/finish", func(c *gin.Context) {
		var r struct{ Secret, Query string }
		if c.ShouldBindJSON(&r) != nil || m.Complete(c.Request.Context(), r.Secret, r.Query) != nil {
			c.AbortWithStatus(403)
			return
		}
		service.InvalidateModelRouteCache()
		_ = m.Sync(c.Request.Context())
		common.Success(c, nil)
	})
}

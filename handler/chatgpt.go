package handler

import (
	"context"
	"net/http"
	"os"
	"strings"
	"time"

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
		var reason string
		switch {
		case !admin:
			reason = "admin_required"
		case m == nil && (strings.EqualFold(strings.TrimSpace(os.Getenv("LLMIO_CHATGPT_DISABLED")), "true") || os.Getenv("VERCEL") != "" || os.Getenv("LLMIO_DEMO_SEED") != ""):
			reason = "disabled"
		case m == nil:
			reason = "configuration"
		}
		common.Success(c, struct {
			chatgpt.Status
			DisabledReason string   `json:"disabled_reason,omitempty"`
			LocalLogin     bool     `json:"local_login"`
			Helpers        []string `json:"helpers"`
		}{m.Status(), reason, m != nil && directLoopback(c.Request), availableHelpers(m != nil)})
	})
	api.GET("/chatgpt/quota", func(c *gin.Context) {
		c.Header("Cache-Control", "no-store")
		at, snapshot := m.CurrentQuota()
		common.Success(c, gin.H{"authorized_at": at, "quota": snapshot})
	})
	if m == nil {
		return
	}
	group := api.Group("/chatgpt", func(c *gin.Context) { c.Header("Cache-Control", "no-store") })
	group.GET("/usage", func(c *gin.Context) {
		s := m.Status()
		if !s.Connected || s.AuthorizedAt.IsZero() {
			common.BadRequest(c, "ChatGPT is not connected")
			return
		}
		now := time.Now().UTC()
		periods, err := service.ChatGPTUsage(c.Request.Context(), s.AuthorizedAt, now)
		if err != nil {
			common.InternalServerError(c, "Could not load ChatGPT usage")
			return
		}
		if current := m.Status(); !current.Connected || !current.AuthorizedAt.Equal(s.AuthorizedAt) {
			common.BadRequest(c, "ChatGPT authorization changed")
			return
		}
		common.Success(c, gin.H{
			"authorized_at": s.AuthorizedAt, "as_of": now, "periods": periods,
		})
	})
	group.POST("/diagnostics", func(c *gin.Context) {
		var req struct {
			AuthorizedAt time.Time `json:"authorized_at"`
			Enabled      *bool     `json:"enabled"`
		}
		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 1024)
		if c.ShouldBindJSON(&req) != nil || req.AuthorizedAt.IsZero() || req.Enabled == nil ||
			!m.SetDiagnostics(req.AuthorizedAt, *req.Enabled) {
			common.BadRequest(c, "Invalid diagnostics request or authorization changed")
			return
		}
		common.Success(c, nil)
	})
	group.GET("/helpers/:name", downloadHelper)
	group.POST("/local", localLogin(m))
	group.POST("/setup", SetupChatGPT(m))
	group.POST("/pair", func(c *gin.Context) {
		code, expiresAt := m.PairWithExpiry()
		common.Success(c, gin.H{"code": code, "expires_at": expiresAt})
	})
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
		syncAuthorizedAccount(c.Request.Context(), m)
		common.Success(c, nil)
	})
}

func syncAuthorizedAccount(ctx context.Context, m *chatgpt.Manager) {
	service.InvalidateModelRouteCache()
	// Closing the callback tab must not interrupt first catalog retrieval.
	// Manager.Sync applies its own timeout and observes session cancellation.
	_ = m.Sync(context.WithoutCancel(ctx))
}

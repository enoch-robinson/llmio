package handler

import (
	"context"
	"errors"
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
	if m == nil {
		return
	}
	group := api.Group("/chatgpt", func(c *gin.Context) { c.Header("Cache-Control", "no-store") })
	group.GET("/usage", chatGPTReport(m, false))
	group.GET("/helpers/:name", downloadHelper)
	group.POST("/local", localLogin(m))
	group.POST("/setup", SetupChatGPT(m))
	group.PUT("/concurrency", updateChatGPTConcurrency(m))
	group.GET("/session-affinity", chatGPTSessionAffinity(m))
	group.POST("/session-affinity", chatGPTSessionAffinity(m))
	group.POST("/fast/test", testChatGPTFast(m))
	group.GET("/fast/stats", chatGPTReport(m, true))
	group.POST("/pair", func(c *gin.Context) {
		code, expiresAt := m.PairWithExpiry()
		common.Success(c, gin.H{"code": code, "expires_at": expiresAt})
	})
	group.DELETE("/pair", func(c *gin.Context) { m.Cancel(); common.Success(c, nil) })
	action := func(run func(context.Context) error) gin.HandlerFunc {
		return func(c *gin.Context) {
			if err := run(c.Request.Context()); err != nil {
				common.BadRequest(c, err.Error())
				return
			}
			common.Success(c, m.Status())
		}
	}
	group.POST("/sync", action(m.Sync))
	group.POST("/refresh", action(m.Refresh))
	group.DELETE("", action(m.Disconnect))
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

func chatGPTSessionAffinity(m *chatgpt.Manager) gin.HandlerFunc {
	return func(c *gin.Context) {
		apply := c.Request.Method == http.MethodPost
		var req struct {
			AuthorizedAt time.Time `json:"authorized_at"`
			Revision     string    `json:"revision"`
			Confirm      bool      `json:"confirm"`
		}
		if apply {
			c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 4096)
			if c.ShouldBindJSON(&req) != nil || !req.Confirm || req.Revision == "" {
				common.BadRequest(c, "Confirm a session affinity preview first")
				return
			}
		} else {
			req.AuthorizedAt, _ = time.Parse(time.RFC3339Nano, c.Query("authorized_at"))
		}
		var data any
		ctx := c.Request.Context()
		err := m.WithAuthorizedProvider(req.AuthorizedAt, func(providerID uint) error {
			if apply {
				updated, err := service.EnableChatGPTSessionAffinity(ctx, providerID, req.AuthorizedAt, req.Revision)
				data = gin.H{"updated": updated}
				return err
			}
			preview, err := service.PreviewChatGPTSessionAffinity(ctx, providerID, req.AuthorizedAt)
			data = preview
			return err
		})
		switch {
		case errors.Is(err, chatgpt.ErrUnavailable):
			common.BadRequest(c, "ChatGPT authorization changed")
		case errors.Is(err, service.ErrChatGPTRoutesChanged):
			common.BadRequest(c, service.ErrChatGPTRoutesChanged.Error())
		case err != nil:
			common.InternalServerError(c, "Could not process ChatGPT session affinity")
		default:
			common.Success(c, data)
		}
	}
}

func syncAuthorizedAccount(ctx context.Context, m *chatgpt.Manager) {
	service.InvalidateModelRouteCache()
	// Closing the callback tab must not interrupt first catalog retrieval.
	// Manager.Sync applies its own timeout and observes session cancellation.
	_ = m.Sync(context.WithoutCancel(ctx))
}

func chatGPTReport(m *chatgpt.Manager, fast bool) gin.HandlerFunc {
	return func(c *gin.Context) {
		s := m.Status()
		if !s.Connected || s.AuthorizedAt.IsZero() {
			common.BadRequest(c, "ChatGPT is not connected")
			return
		}
		const changed = "ChatGPT authorization changed"
		if raw, ok := c.GetQuery("authorized_at"); fast && ok {
			stamp, err := time.Parse(time.RFC3339Nano, raw)
			if err != nil || !stamp.Equal(s.AuthorizedAt) {
				common.BadRequest(c, changed)
				return
			}
		}
		now := time.Now().UTC()
		var data any
		var err error
		report := "usage"
		if fast {
			report = "speed statistics"
			data, err = service.ChatGPTFastStats(c.Request.Context(), s.AuthorizedAt, now)
		} else {
			var periods []service.ChatGPTPeriod
			periods, err = service.ChatGPTUsage(c.Request.Context(), s.AuthorizedAt, now)
			data = gin.H{"authorized_at": s.AuthorizedAt, "as_of": now, "periods": periods}
		}
		if err != nil {
			common.InternalServerError(c, "Could not load ChatGPT "+report)
			return
		}
		if current := m.Status(); !current.Connected || !current.AuthorizedAt.Equal(s.AuthorizedAt) {
			common.BadRequest(c, changed)
			return
		}
		common.Success(c, data)
	}
}

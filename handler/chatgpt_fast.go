package handler

import (
	"net/http"
	"time"

	"github.com/atopos31/llmio/common"
	"github.com/atopos31/llmio/internal/chatgpt"
	"github.com/atopos31/llmio/service"
	"github.com/gin-gonic/gin"
)

func testChatGPTFast(m *chatgpt.Manager) gin.HandlerFunc {
	return func(c *gin.Context) {
		var req struct {
			AuthorizedAt time.Time `json:"authorized_at"`
			Upstream     string    `json:"upstream"`
			Confirm      bool      `json:"confirm"`
		}
		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 4096)
		if c.ShouldBindJSON(&req) != nil || !req.Confirm || req.Upstream == "" || req.AuthorizedAt.IsZero() {
			common.BadRequest(c, "Confirm the Fast test for an available model")
			return
		}
		status, err := m.TestFast(c.Request.Context(), req.AuthorizedAt, req.Upstream)
		if err != nil && status == "unknown" {
			common.BadRequest(c, "Fast test unavailable; check the account, model and concurrency")
			return
		}
		common.Success(c, gin.H{"fast_status": status})
	}
}

func chatGPTFastStats(m *chatgpt.Manager) gin.HandlerFunc {
	return func(c *gin.Context) {
		s := m.Status()
		if !s.Connected || s.AuthorizedAt.IsZero() {
			common.BadRequest(c, "ChatGPT is not connected")
			return
		}
		if raw, ok := c.GetQuery("authorized_at"); ok {
			stamp, err := time.Parse(time.RFC3339Nano, raw)
			if err != nil || !stamp.Equal(s.AuthorizedAt) {
				common.BadRequest(c, "ChatGPT authorization changed")
				return
			}
		}
		stats, err := service.ChatGPTFastStats(c.Request.Context(), s.AuthorizedAt, time.Now().UTC())
		if err != nil {
			common.InternalServerError(c, "Could not load ChatGPT speed statistics")
			return
		}
		if current := m.Status(); !current.Connected || !s.AuthorizedAt.Equal(current.AuthorizedAt) {
			common.BadRequest(c, "ChatGPT authorization changed")
			return
		}
		common.Success(c, stats)
	}
}

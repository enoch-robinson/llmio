package handler

import (
	"net/http"
	"time"

	"github.com/atopos31/llmio/common"
	"github.com/atopos31/llmio/internal/chatgpt"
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

package handler

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"time"

	"github.com/atopos31/llmio/common"
	"github.com/atopos31/llmio/internal/chatgpt"
	"github.com/gin-gonic/gin"
	"github.com/gin-gonic/gin/binding"
)

func updateChatGPTConcurrency(m *chatgpt.Manager) gin.HandlerFunc {
	return func(c *gin.Context) {
		var req struct {
			AuthorizedAt      time.Time `json:"authorized_at"`
			Concurrency       *int      `json:"concurrency" binding:"required"`
			FastConcurrency   *int      `json:"fast_concurrency" binding:"required"`
			DeviceConcurrency *int      `json:"device_concurrency" binding:"required"`
			QueueSize         *int      `json:"queue_size" binding:"required"`
			QueueSeconds      *int      `json:"queue_seconds" binding:"required"`
		}
		dec := json.NewDecoder(http.MaxBytesReader(c.Writer, c.Request.Body, 4096))
		dec.DisallowUnknownFields()
		if dec.Decode(&req) != nil || dec.Decode(new(json.RawMessage)) != io.EOF ||
			req.AuthorizedAt.IsZero() || binding.Validator.ValidateStruct(&req) != nil {
			common.BadRequest(c, "Invalid ChatGPT concurrency settings")
			return
		}
		settings := chatgpt.ConcurrencySettings{
			Concurrency:       *req.Concurrency,
			FastConcurrency:   *req.FastConcurrency,
			DeviceConcurrency: *req.DeviceConcurrency,
			QueueSize:         *req.QueueSize,
			QueueSeconds:      *req.QueueSeconds,
		}
		err := m.UpdateConcurrency(c.Request.Context(), req.AuthorizedAt, settings)
		switch {
		case errors.Is(err, chatgpt.ErrInvalid):
			common.BadRequest(c, "Invalid ChatGPT concurrency settings")
		case errors.Is(err, chatgpt.ErrUnavailable):
			common.BadRequest(c, "ChatGPT authorization changed")
		case err != nil:
			common.InternalServerError(c, "Could not save ChatGPT concurrency settings")
		default:
			common.Success(c, settings)
		}
	}
}

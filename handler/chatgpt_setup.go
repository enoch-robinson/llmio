package handler

import (
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/atopos31/llmio/common"
	"github.com/atopos31/llmio/internal/chatgpt"
	"github.com/atopos31/llmio/service"
	"github.com/gin-gonic/gin"
)

type chatGPTSetupRequest struct {
	Upstream     string                           `json:"upstream"`
	Model        string                           `json:"model"`
	FastModel    string                           `json:"fast_model"`
	Device       string                           `json:"device"`
	AuthorizedAt string                           `json:"authorized_at"`
	Capabilities service.ChatGPTSetupCapabilities `json:"capabilities"`
}

const maxChatGPTSetupBodyBytes = 16 << 10

// SetupChatGPT creates or reuses a logical model and subscription route with a
// restricted device Auth Key in one transaction. Authorization and catalog
// checks stay under the ChatGPT manager lock; the callback never takes that
// lock again. Responses use fixed English errors and never echo credentials or
// generated keys on failure.
func SetupChatGPT(m *chatgpt.Manager) gin.HandlerFunc {
	return func(c *gin.Context) {
		c.Header("Cache-Control", "no-store")
		if m == nil {
			common.BadRequest(c, "ChatGPT is unavailable")
			return
		}
		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, maxChatGPTSetupBodyBytes)
		var req chatGPTSetupRequest
		if err := c.ShouldBindJSON(&req); err != nil {
			common.BadRequest(c, "Invalid request body")
			return
		}
		if err := service.ValidateChatGPTSetupModels(req.Upstream, req.Model, req.FastModel, req.Device); err != nil {
			common.BadRequest(c, chatGPTSetupErrorMessage(err))
			return
		}
		if req.AuthorizedAt == "" || len(req.AuthorizedAt) > 64 || req.AuthorizedAt != strings.TrimSpace(req.AuthorizedAt) {
			common.BadRequest(c, "Invalid authorized_at")
			return
		}
		authorizedAt, err := time.Parse(time.RFC3339Nano, req.AuthorizedAt)
		if err != nil || authorizedAt.IsZero() {
			common.BadRequest(c, "Invalid authorized_at")
			return
		}

		var result service.ChatGPTDeviceSetup
		err = m.WithCatalog(authorizedAt, req.Upstream, func(providerID uint) error {
			var setupErr error
			result, setupErr = service.SetupChatGPTDeviceModels(c.Request.Context(), providerID, req.Upstream, req.Model, req.FastModel, req.Device, req.Capabilities)
			return setupErr
		})
		if err != nil {
			common.BadRequest(c, chatGPTSetupErrorMessage(err))
			return
		}
		common.Success(c, result)
	}
}

func chatGPTSetupErrorMessage(err error) string {
	switch {
	case errors.Is(err, chatgpt.ErrUnavailable):
		return "ChatGPT authorization or model is unavailable"
	case errors.Is(err, service.ErrChatGPTInvalidUpstream):
		return "Invalid upstream model"
	case errors.Is(err, service.ErrChatGPTInvalidModel):
		return "Invalid model name"
	case errors.Is(err, service.ErrChatGPTInvalidDevice):
		return "Invalid device name"
	case errors.Is(err, service.ErrChatGPTProviderUnavailable):
		return "ChatGPT provider is unavailable"
	case errors.Is(err, service.ErrChatGPTRouteConflict):
		return "Model conflicts with existing configuration"
	case errors.Is(err, service.ErrChatGPTRouteDisabled):
		return "Model route is disabled"
	case errors.Is(err, service.ErrChatGPTRouteUnavailable):
		return "Model route is not usable"
	case errors.Is(err, service.ErrChatGPTKeyGeneration):
		return "Failed to generate device key"
	default:
		return "Failed to set up ChatGPT device"
	}
}

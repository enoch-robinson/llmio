package handler

import (
	"errors"
	"net/http"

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
		authorizedAt, err := time.Parse(time.RFC3339Nano, req.AuthorizedAt)
		if err != nil || len(req.AuthorizedAt) > 64 || authorizedAt.IsZero() {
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
	for _, failure := range []struct {
		cause   error
		message string
	}{
		{chatgpt.ErrUnavailable, "ChatGPT authorization or model is unavailable"},
		{service.ErrChatGPTInvalidUpstream, "Invalid upstream model"},
		{service.ErrChatGPTInvalidModel, "Invalid model name"},
		{service.ErrChatGPTInvalidDevice, "Invalid device name"},
		{service.ErrChatGPTProviderUnavailable, "ChatGPT provider is unavailable"},
		{service.ErrChatGPTRouteConflict, "Model conflicts with existing configuration"},
		{service.ErrChatGPTRouteDisabled, "Model route is disabled"},
		{service.ErrChatGPTRouteUnavailable, "Model route is not usable"},
		{service.ErrChatGPTKeyGeneration, "Failed to generate device key"},
	} {
		if errors.Is(err, failure.cause) {
			return failure.message
		}
	}
	return "Failed to set up ChatGPT device"
}

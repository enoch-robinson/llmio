package handler

import (
	"strconv"

	"github.com/atopos31/llmio/common"
	"github.com/atopos31/llmio/consts"
	"github.com/atopos31/llmio/internal/chatgpt"
	"github.com/atopos31/llmio/models"
	"github.com/atopos31/llmio/providers"
	"github.com/atopos31/llmio/service"
	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

type ProviderRequest struct {
	Name         string `json:"name"`
	Type         string `json:"type"`
	Config       string `json:"config"`
	Console      string `json:"console"`
	Proxy        string `json:"proxy"`
	ErrorMatcher string `json:"error_matcher"`
}

type ProviderTemplate struct {
	Type     string `json:"type"`
	Template string `json:"template"`
}

var providerTemplates = []ProviderTemplate{
	{
		Type: "openai",
		Template: `{
			"base_url": "https://api.openai.com/v1",
			"api_key": "YOUR_API_KEY"
		}`,
	},
	{
		Type: "gemini",
		Template: `{
			"base_url": "https://generativelanguage.googleapis.com/v1beta",
			"api_key": "YOUR_GEMINI_API_KEY"
		}`,
	},
	{
		Type: "openai-decisions",
		Template: `{
			"base_url": "https://api.openai.com/v1",
			"api_key": "YOUR_API_KEY"
		}`,
	},
	{
		Type: "openai-res",
		Template: `{
			"base_url": "https://api.openai.com/v1",
			"api_key": "YOUR_API_KEY"
		}`,
	},
	{
		Type: "anthropic",
		Template: `{
			"base_url": "https://api.anthropic.com/v1",
			"api_key": "YOUR_API_KEY",
			"version": "2023-06-01"
		}`,
	},
}

func GetProviders(c *gin.Context) {
	name := c.Query("name")
	providerType := c.Query("type")

	query := gorm.G[models.Provider](models.DB).Order("id DESC")

	if name != "" {
		query = query.Where("name LIKE ?", "%"+name+"%")
	}

	if providerType != "" {
		query = query.Where("type = ?", providerType)
	}

	providerList, err := query.Find(c.Request.Context())
	if err != nil {
		common.InternalServerError(c, err.Error())
		return
	}

	common.Success(c, providerList)
}

func GetProviderModels(c *gin.Context) {
	id := c.Param("id")
	provider, err := gorm.G[models.Provider](models.DB).Where("id = ?", id).First(c.Request.Context())
	if err != nil {
		common.InternalServerError(c, err.Error())
		return
	}
	if provider.Type == consts.StyleChatGPT {
		s := chatgpt.Default.Status()
		if !s.Connected || s.ProviderID != provider.ID || s.Status == "restricted" || s.Status == "reauthorize" {
			common.BadRequest(c, "ChatGPT is not connected")
			return
		}
		list := make([]providers.Model, 0, len(s.Models))
		for _, model := range s.Models {
			list = append(list, providers.Model{ID: model.ID, Object: "model", OwnedBy: "openai"})
		}
		common.Success(c, list)
		return
	}
	chatModel, err := providers.New(provider.Type, provider.Config, provider.Proxy)
	if err != nil {
		common.InternalServerError(c, "Failed to get models: "+err.Error())
		return
	}
	modelList, err := chatModel.Models(c.Request.Context())
	if err != nil {
		common.NotFound(c, "Failed to get models: "+err.Error())
		return
	}
	common.Success(c, modelList)
}

func CreateProvider(c *gin.Context) {
	var req ProviderRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		common.BadRequest(c, "Invalid request body: "+err.Error())
		return
	}

	if req.Type == consts.StyleChatGPT {
		common.BadRequest(c, "Use ChatGPT authorization")
		return
	}
	count, err := gorm.G[models.Provider](models.DB).Where("name = ?", req.Name).Count(c.Request.Context(), "id")
	if err != nil {
		common.InternalServerError(c, "Database error: "+err.Error())
		return
	}

	if count > 0 {
		common.BadRequest(c, "Provider already exists")
		return
	}

	provider := models.Provider{
		Name:         req.Name,
		Type:         req.Type,
		Config:       req.Config,
		Console:      req.Console,
		Proxy:        req.Proxy,
		ErrorMatcher: req.ErrorMatcher,
	}

	if err := gorm.G[models.Provider](models.DB).Create(c.Request.Context(), &provider); err != nil {
		common.InternalServerError(c, "Failed to create provider: "+err.Error())
		return
	}
	service.InvalidateModelRouteCache()

	common.Success(c, provider)
}

func UpdateProvider(c *gin.Context) {
	idStr := c.Param("id")
	id, err := strconv.ParseUint(idStr, 10, 64)
	if err != nil {
		common.BadRequest(c, "Invalid ID format")
		return
	}

	var req ProviderRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		common.BadRequest(c, "Invalid request body: "+err.Error())
		return
	}

	existing, err := gorm.G[models.Provider](models.DB).Where("id = ?", id).First(c.Request.Context())
	if err != nil {
		if err == gorm.ErrRecordNotFound {
			common.NotFound(c, "Provider not found")
			return
		}
		common.InternalServerError(c, "Database error: "+err.Error())
		return
	}

	if req.Type == consts.StyleChatGPT || existing.Type == consts.StyleChatGPT {
		common.BadRequest(c, "Use ChatGPT authorization")
		return
	}
	updates := models.Provider{
		Name:         req.Name,
		Type:         req.Type,
		Config:       req.Config,
		Console:      req.Console,
		Proxy:        req.Proxy,
		ErrorMatcher: req.ErrorMatcher,
	}

	if _, err := gorm.G[models.Provider](models.DB).Where("id = ?", id).Updates(c.Request.Context(), updates); err != nil {
		common.InternalServerError(c, "Failed to update provider: "+err.Error())
		return
	}
	service.InvalidateModelRouteCache()

	updatedProvider, err := gorm.G[models.Provider](models.DB).Where("id = ?", id).First(c.Request.Context())
	if err != nil {
		common.InternalServerError(c, "Failed to retrieve updated provider: "+err.Error())
		return
	}

	common.Success(c, updatedProvider)
}

func DeleteProvider(c *gin.Context) {
	idStr := c.Param("id")
	id, err := strconv.ParseUint(idStr, 10, 64)
	if err != nil {
		common.BadRequest(c, "Invalid ID format")
		return
	}

	if chatgpt.Default == nil {
		// A disabled or undecryptable integration may still own this provider.
		n, err := gorm.G[models.Provider](models.DB).Where("id = ? AND type = ?", id, consts.StyleChatGPT).Count(c.Request.Context(), "id")
		if err != nil {
			common.InternalServerError(c, "Failed to check provider binding")
			return
		}
		if n != 0 {
			common.BadRequest(c, "Restore ChatGPT configuration and disconnect before deleting")
			return
		}
	}
	release, ok := chatgpt.Default.GuardRemoval(uint(id))
	if !ok {
		common.BadRequest(c, "Disconnect ChatGPT first")
		return
	}
	defer release()
	result, err := gorm.G[models.Provider](models.DB).Where("id = ?", id).Delete(c.Request.Context())
	if err != nil {
		common.InternalServerError(c, "Failed to delete provider: "+err.Error())
		return
	}

	if _, err := gorm.G[models.ModelWithProvider](models.DB).Where("provider_id = ?", id).Delete(c.Request.Context()); err != nil {
		common.InternalServerError(c, "Failed to delete provider: "+err.Error())
		return
	}
	service.InvalidateModelRouteCache()

	if result == 0 {
		common.NotFound(c, "Provider not found")
		return
	}

	common.Success(c, nil)
}

func GetProviderTemplates(c *gin.Context) {
	common.Success(c, providerTemplates)
}

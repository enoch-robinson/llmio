package handler

import (
	"cmp"
	"errors"

	"github.com/atopos31/llmio/common"
	"github.com/atopos31/llmio/consts"
	"github.com/atopos31/llmio/internal/chatgpt"
	"github.com/atopos31/llmio/models"
	"github.com/atopos31/llmio/providers"
	"github.com/gin-gonic/gin"
	"github.com/samber/lo"
	"gorm.io/gorm"
)

type ProviderRequest struct {
	Name         string  `json:"name"`
	Type         string  `json:"type"`
	Config       string  `json:"config"`
	Console      *string `json:"console"`
	Proxy        *string `json:"proxy"`
	ErrorMatcher *string `json:"error_matcher"`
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
	apiResult(c, providerList, err, "")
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
		if !s.CatalogAvailable() || s.ProviderID != provider.ID {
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

func (req ProviderRequest) provider() models.Provider {
	return models.Provider{
		Name:         req.Name,
		Type:         req.Type,
		Config:       req.Config,
		Console:      lo.FromPtr(req.Console),
		Proxy:        lo.FromPtr(req.Proxy),
		ErrorMatcher: lo.FromPtr(req.ErrorMatcher),
	}
}

var errProviderProtected = errors.New("Use ChatGPT authorization")

func CreateProvider(c *gin.Context) {
	var req ProviderRequest
	if !bindBody(c, &req) {
		return
	}
	if req.Type == consts.StyleChatGPT {
		common.BadRequest(c, errProviderProtected.Error())
		return
	}
	provider := req.provider()
	if saveRouteRecord(c, "Provider", "Provider already exists", func(tx *gorm.DB) error {
		if err := checkRouteName[models.Provider](tx, provider.Name, 0); err != nil {
			return err
		}
		return tx.Create(&provider).Error
	}) {
		common.Success(c, provider)
	}
}

func UpdateProvider(c *gin.Context) {
	id, ok := requestID(c)
	var req ProviderRequest
	if !ok || !bindBody(c, &req) {
		return
	}
	if saveRouteRecord(c, "Provider", "Provider already exists", func(tx *gorm.DB) error {
		var current models.Provider
		if err := tx.First(&current, id).Error; err != nil {
			return err
		}
		if req.Type == consts.StyleChatGPT || current.Type == consts.StyleChatGPT {
			return errProviderProtected
		}
		if req.Name != "" && req.Name != current.Name {
			if err := checkRouteName[models.Provider](tx, req.Name, id); err != nil {
				return err
			}
		}
		current.Name = cmp.Or(req.Name, current.Name)
		current.Type = cmp.Or(req.Type, current.Type)
		current.Config = cmp.Or(req.Config, current.Config)
		current.Console = lo.FromPtrOr(req.Console, current.Console)
		current.Proxy = lo.FromPtrOr(req.Proxy, current.Proxy)
		current.ErrorMatcher = lo.FromPtrOr(req.ErrorMatcher, current.ErrorMatcher)
		return tx.Model(&current).Select("name", "type", "config", "console", "proxy", "error_matcher").Updates(&current).Error
	}) {
		reloadRouteRecord[models.Provider](c, id, "provider")
	}
}

func DeleteProvider(c *gin.Context) {
	id, ok := requestID(c)
	if !ok {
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
	var rows int64
	err := models.DB.WithContext(c.Request.Context()).Transaction(func(tx *gorm.DB) error {
		result := tx.Where("id = ?", id).Delete(&models.Provider{})
		if result.Error != nil {
			return result.Error
		}
		rows = result.RowsAffected
		if rows == 0 {
			return nil
		}
		return tx.Where("provider_id = ?", id).Delete(&models.ModelWithProvider{}).Error
	})
	finishRouteDelete(c, int(rows), err, "provider", "Provider not found")
}

func GetProviderTemplates(c *gin.Context) {
	common.Success(c, providerTemplates)
}

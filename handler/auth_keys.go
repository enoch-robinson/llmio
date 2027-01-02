package handler

import (
	"errors"
	"strings"
	"time"

	"github.com/atopos31/llmio/common"
	"github.com/atopos31/llmio/consts"
	"github.com/atopos31/llmio/models"
	"github.com/atopos31/llmio/pkg/token"
	"github.com/atopos31/llmio/service"
	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

type AuthKeyRequest struct {
	Name      string   `json:"name" binding:"required"`
	Status    *bool    `json:"status"`
	IOLog     *bool    `json:"io_log"`
	AllowAll  *bool    `json:"allow_all"`
	Models    []string `json:"models"`
	ExpiresAt *string  `json:"expires_at"`
}

func GetAuthKeys(c *gin.Context) {
	params, ok := pageParams(c)
	if !ok {
		return
	}
	query := models.DB.Model(&models.AuthKey{})
	if search := strings.TrimSpace(c.Query("search")); search != "" {
		like := "%" + search + "%"
		query = query.Where("name LIKE ? OR key LIKE ?", like, like)
	}
	for _, filter := range []struct{ key, yes, no string }{
		{"status", "active", "inactive"},
		{"allow_all", "true", "false"},
	} {
		switch value := strings.TrimSpace(c.Query(filter.key)); value {
		case "":
		case filter.yes, filter.no:
			enabled := value == filter.yes
			if !enabled && filter.key == "status" {
				query = query.Where("status = ? OR status IS NULL", false)
			} else {
				query = query.Where(filter.key+" = ?", enabled)
			}
		default:
			common.BadRequest(c, "Invalid "+filter.key+" filter")
			return
		}
	}
	listPage[models.AuthKey](c, query, params, "auth keys")
}

func authKeyID(c *gin.Context) (uint64, bool) {
	return parseID(c, c.Param("id"), "Invalid ID")
}

func loadAuthKey(c *gin.Context, id uint64) (models.AuthKey, bool) {
	key, err := gorm.G[models.AuthKey](models.DB).Where("id = ?", id).First(c.Request.Context())
	if errors.Is(err, gorm.ErrRecordNotFound) {
		common.NotFound(c, "Auth key not found")
		return key, false
	}
	return key, !apiFailed(c, err, "Failed to load auth key: ")
}

func bindAuthKey(c *gin.Context, req *AuthKeyRequest) bool {
	if !bindBody(c, req) {
		return false
	}
	if err := validateAuthKeyRequest(*req); err != nil {
		common.BadRequest(c, err.Error())
		return false
	}
	return true
}

func (req AuthKeyRequest) values(c *gin.Context) *models.AuthKey {
	var expiresAt *time.Time
	if req.ExpiresAt != nil {
		parsed, err := time.Parse(time.RFC3339, *req.ExpiresAt)
		if err != nil {
			common.BadRequest(c, "Invalid expires_at format, must be RFC3339")
			return nil
		}
		expiresAt = &parsed
	}
	return &models.AuthKey{
		Name:      req.Name,
		Status:    req.Status,
		IOLog:     new(req.IOLog != nil && *req.IOLog),
		AllowAll:  req.AllowAll,
		Models:    sanitizeModels(req.Models),
		ExpiresAt: expiresAt,
	}
}

func CreateAuthKey(c *gin.Context) {
	var req AuthKeyRequest
	if !bindAuthKey(c, &req) {
		return
	}
	key, err := token.GenerateRandomChars(36)
	if apiFailed(c, err, "Failed to generate key: ") {
		return
	}
	authKey := req.values(c)
	if authKey == nil {
		return
	}
	if authKey.Status == nil {
		authKey.Status = new(false)
	}
	authKey.Key = consts.KeyPrefix + key
	err = gorm.G[models.AuthKey](models.DB).Create(c.Request.Context(), authKey)
	if !apiFailed(c, err, "Failed to create auth key: ") {
		service.InvalidateAuthKeyCache()
		common.Success(c, *authKey)
	}
}

func UpdateAuthKey(c *gin.Context) {
	id, ok := authKeyID(c)
	var req AuthKeyRequest
	if !ok || !bindAuthKey(c, &req) {
		return
	}
	update := req.values(c)
	if update == nil {
		return
	}
	fields := []string{"name", "expires_at", "io_log"}
	if req.Models != nil {
		fields = append(fields, "models")
	}
	if update.Status != nil {
		fields = append(fields, "status")
	}
	if update.AllowAll != nil {
		fields = append(fields, "allow_all")
	}
	db := models.DB.WithContext(c.Request.Context())
	result := db.Model(&models.AuthKey{}).Where("id = ?", id).Select(fields).Updates(update)
	if apiFailed(c, result.Error, "Failed to update auth key: ") {
		return
	}
	if result.RowsAffected == 0 {
		common.NotFound(c, "Auth key not found")
		return
	}
	service.InvalidateAuthKeyCache()
	if updated, ok := loadAuthKey(c, id); ok {
		common.Success(c, updated)
	}
}

func DeleteAuthKey(c *gin.Context) {
	id, ok := authKeyID(c)
	if !ok {
		return
	}
	_, err := gorm.G[models.AuthKey](models.DB).Where("id = ?", id).Delete(c.Request.Context())
	if !apiFailed(c, err, "Failed to delete auth key: ") {
		service.InvalidateAuthKeyCache()
		common.SuccessWithMessage(c, "Deleted", gin.H{"id": id})
	}
}

func ToggleAuthKeyStatus(c *gin.Context) {
	id, ok := authKeyID(c)
	if !ok {
		return
	}
	authKey, ok := loadAuthKey(c, id)
	if !ok {
		return
	}
	authKey.Status = new(authKey.Status == nil || !*authKey.Status)
	update := models.AuthKey{Status: authKey.Status}
	_, err := gorm.G[models.AuthKey](models.DB).Where("id = ?", id).Updates(c.Request.Context(), update)
	if !apiFailed(c, err, "Failed to update status: ") {
		service.InvalidateAuthKeyCache()
		common.Success(c, authKey)
	}
}

// GetAuthKeysList 获取所有项目（AuthKey）的简化列表（ID 和 Name）。
// usable=true 时仅返回启用且未过期的密钥，不附带合成的 admin 项；默认行为不变。
func GetAuthKeysList(c *gin.Context) {
	ctx := c.Request.Context()
	usableOnly := strings.TrimSpace(c.Query("usable")) == "true"

	c.Header("Cache-Control", "private, no-store")
	query := gorm.G[models.AuthKey](models.DB).Select("id", "name", "expires_at")
	if usableOnly {
		query = query.Where("status = ?", true)
	}
	keys, err := query.Find(ctx)
	if err != nil {
		common.InternalServerError(c, "Failed to query auth keys: "+err.Error())
		return
	}

	// 构建简化的返回结果
	type KeyItem struct {
		ID   uint   `json:"id"`
		Name string `json:"name"`
	}

	now := time.Now()
	result := make([]KeyItem, 0, len(keys))
	for _, key := range keys {
		// SQLite stores offsets in the timestamp text. Compare instants, as
		// the gateway does, not the wall-clock strings from different zones.
		if usableOnly && key.ExpiresAt != nil && key.ExpiresAt.Before(now) {
			continue
		}
		result = append(result, KeyItem{ID: key.ID, Name: key.Name})
	}
	if !usableOnly {
		result = append(result, KeyItem{ID: 0, Name: "admin"})
	}

	common.Success(c, result)
}

func validateAuthKeyRequest(req AuthKeyRequest) error {
	if req.AllowAll != nil && !*req.AllowAll && len(req.Models) == 0 {
		return errors.New("请至少选择一个允许的模型或启用允许全部模型")
	}
	return nil
}

func sanitizeModels(modelsList []string) []string {
	result := make([]string, 0, len(modelsList))
	seen := make(map[string]struct{}, len(modelsList))
	for _, name := range modelsList {
		trimmed := strings.TrimSpace(name)
		if trimmed == "" {
			continue
		}
		if _, ok := seen[trimmed]; ok {
			continue
		}
		seen[trimmed] = struct{}{}
		result = append(result, trimmed)
	}
	return result
}

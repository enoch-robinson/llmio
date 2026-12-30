package handler

import (
	"errors"
	"strconv"

	"github.com/atopos31/llmio/common"
	"github.com/atopos31/llmio/models"
	"github.com/atopos31/llmio/privacy"
	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

func RegisterPrivacy(api *gin.RouterGroup, authenticated bool) {
	r := api.Group("/privacy", func(c *gin.Context) {
		c.Header("Cache-Control", "no-store")
		if !authenticated {
			c.AbortWithStatusJSON(403, gin.H{"message": "TOKEN required"})
			return
		}
	})
	analysis := make(chan struct{}, 1)
	r.POST("/analyze/:id", func(c *gin.Context) {
		select {
		case analysis <- struct{}{}:
			defer func() { <-analysis }()
		default:
			c.AbortWithStatus(429)
			return
		}
		analyzeStoredInput(c)
	})
}

func analyzeStoredInput(c *gin.Context) {
	id, err := strconv.ParseUint(c.Param("id"), 10, strconv.IntSize)
	if err != nil || id == 0 {
		c.AbortWithStatus(400)
		return
	}
	ctx := c.Request.Context()
	db := models.DB.WithContext(ctx)
	logs := db.Model(&models.ChatLog{}).Select("id").Where("id = ? AND chat_io = ?", id, true)
	var row models.ChatIO
	err = db.Select("input").Where("log_id IN (?)", logs).First(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) || err == nil && len(row.Input) == 0 {
		c.AbortWithStatus(404)
		return
	}
	if err != nil {
		c.AbortWithStatus(503)
		return
	}
	result, err := privacy.Analyze(ctx, row.Input)
	if err != nil {
		switch {
		case errors.Is(err, privacy.Limit):
			c.AbortWithStatus(413)
		case errors.Is(err, privacy.Invalid), errors.Is(err, privacy.Opaque):
			c.AbortWithStatus(422)
		default:
			c.AbortWithStatus(503)
		}
		return
	}
	common.Success(c, result)
}

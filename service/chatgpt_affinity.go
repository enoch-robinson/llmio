package service

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"time"

	"github.com/atopos31/llmio/consts"
	"github.com/atopos31/llmio/models"
	"gorm.io/gorm"
)

var ErrChatGPTRoutesChanged = errors.New("ChatGPT routes changed; refresh before enabling session affinity")

type ChatGPTAffinityPreview struct {
	Count    int    `json:"count"`
	Revision string `json:"revision"`
}

func unlinkedChatGPTRoutes(db *gorm.DB, providerID uint) *gorm.DB {
	provider := db.Model(&models.Provider{}).Select("id").Where("id = ? AND type = ?", providerID, consts.StyleChatGPT)
	return db.Model(&models.ModelWithProvider{}).
		Where("provider_id IN (?) AND model_id IN (?)", provider, db.Model(&models.Model{}).Select("id")).
		Where("cache_session_policy IN ?", []string{"", "passthrough"})
}

func affinityPreview(db *gorm.DB, providerID uint, authorizedAt time.Time) (ChatGPTAffinityPreview, error) {
	var rows []struct {
		ID        uint
		UpdatedAt time.Time
	}
	if err := unlinkedChatGPTRoutes(db, providerID).Select("id", "updated_at").Order("id").Find(&rows).Error; err != nil {
		return ChatGPTAffinityPreview{}, fmt.Errorf("load ChatGPT routes for session affinity: %w", err)
	}
	if len(rows) == 0 {
		return ChatGPTAffinityPreview{}, nil
	}
	revision := sha256.New()
	fmt.Fprintf(revision, "%d:%d;", providerID, authorizedAt.UnixNano())
	for _, row := range rows {
		fmt.Fprintf(revision, "%d:%d;", row.ID, row.UpdatedAt.UnixNano())
	}
	return ChatGPTAffinityPreview{Count: len(rows), Revision: fmt.Sprintf("%x", revision.Sum(nil))}, nil
}

func PreviewChatGPTSessionAffinity(ctx context.Context, providerID uint, authorizedAt time.Time) (ChatGPTAffinityPreview, error) {
	return affinityPreview(models.DB.WithContext(ctx), providerID, authorizedAt)
}

func EnableChatGPTSessionAffinity(ctx context.Context, providerID uint, authorizedAt time.Time, revision string) (int64, error) {
	var updated int64
	err := writeRoute(ctx, func(tx *gorm.DB) error {
		preview, err := affinityPreview(tx, providerID, authorizedAt)
		if err != nil {
			return err
		}
		if preview.Count == 0 || preview.Revision != revision {
			return ErrChatGPTRoutesChanged
		}
		result := unlinkedChatGPTRoutes(tx, providerID).Update("cache_session_policy", "affinity")
		if result.Error != nil {
			return fmt.Errorf("enable ChatGPT session affinity: %w", result.Error)
		}
		if result.RowsAffected != int64(preview.Count) {
			return ErrChatGPTRoutesChanged
		}
		updated = result.RowsAffected
		return nil
	})
	if err != nil {
		return 0, err
	}
	return updated, nil
}

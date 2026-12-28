package service

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/atopos31/llmio/models"
	"gorm.io/gorm"
)

func TestGetLogCleanupPolicy(t *testing.T) {
	setupServiceDB(t, &models.Config{})
	check := func(want models.LogCleanupPolicy) {
		t.Helper()
		got, err := GetLogCleanupPolicy(t.Context())
		requireNoError(t, err)
		logEqual(t, "cleanup policy", *got, want)
	}
	check(models.LogCleanupPolicy{RetentionDays: defaultLogRetentionDays})
	requireNoError(t, models.SaveConfigValue(t.Context(), models.KeyLogCleanupPolicy, `{"enabled":true,"retention_days":7}`))
	check(models.LogCleanupPolicy{Enabled: true, RetentionDays: 7})
}

func TestCleanLogsByDays(t *testing.T) {
	for _, tc := range []struct {
		name           string
		expired, fresh int
		batch          int
		cancelSecond   bool
		wantDeleted    int64
	}{
		{"单批", 1, 1, 0, false, 1},
		{"默认起点跨批", 150, 3, 0, false, 150},
		{"强制小批量", 40, 5, 3, false, 40},
		{"取消第二批", 5, 2, 1, true, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			setupServiceDB(t, &models.ChatLog{}, &models.ChatIO{}, &models.Config{}, &models.LogCleanupRecord{})
			if tc.batch > 0 {
				prev := logCleanupBatchStart
				logCleanupBatchStart = tc.batch
				t.Cleanup(func() { logCleanupBatchStart = prev })
			}
			now := time.Now()
			logs := make([]models.ChatLog, tc.expired+tc.fresh)
			for i := range logs {
				logs[i] = models.ChatLog{Status: "success", CreatedAt: now}
				if i < tc.expired {
					logs[i].CreatedAt = now.AddDate(0, 0, -40)
				}
			}
			requireNoError(t, models.DB.Create(&logs).Error)
			ios := make([]models.ChatIO, len(logs))
			for i, log := range logs {
				ios[i] = models.ChatIO{LogId: log.ID, Input: models.BodyBytes("body")}
			}
			requireNoError(t, models.DB.Create(&ios).Error)

			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if tc.cancelSecond {
				// 第二次选批时第一批已提交，取消应整体回滚第二批。
				queries := 0
				requireNoError(t, models.DB.Callback().Query().After("gorm:query").Register("cancel_second", func(*gorm.DB) {
					queries++
					if queries == 2 {
						cancel()
					}
				}))
			}
			deleted, err := CleanLogsByDays(ctx, 30)
			var wantErr error
			if tc.cancelSecond {
				wantErr = context.Canceled
			}
			if !errors.Is(err, wantErr) {
				t.Fatalf("清理错误 %v，期望 %v", err, wantErr)
			}
			logEqual(t, "已删除", deleted, tc.wantDeleted)
			// 裸 SQL 同时捕获软删除、误删新行、重复 IO 与孤儿 IO。
			count := func(query string, want int64, args ...any) {
				t.Helper()
				var got int64
				requireNoError(t, models.DB.Raw("SELECT count(*) FROM "+query, args...).Row().Scan(&got))
				logEqual(t, query, got, want)
			}
			remaining := int64(len(logs)) - deleted
			count("chat_logs", remaining)
			count("chat_ios", remaining)
			count("chat_logs WHERE created_at >= ? AND deleted_at IS NULL", int64(tc.fresh), now.AddDate(0, 0, -30))
			count("chat_logs l WHERE (SELECT count(*) FROM chat_ios i WHERE i.log_id=l.id) = 1", remaining)
		})
	}
}

package service

import (
	"bytes"
	"context"
	"testing"
	"time"

	"github.com/atopos31/llmio/consts"
	"github.com/atopos31/llmio/models"
	"gorm.io/gorm"
)

func TestFinishLogCompressionRollbackAndDetailFailure(t *testing.T) {
	t.Setenv("DB_COMPRESS", "true")
	db := setupLogCompressTestDB(t)
	requireNoError(t, db.Exec(`CREATE TRIGGER reject_block BEFORE INSERT ON blocks
		BEGIN SELECT RAISE(ABORT, 'block rejected'); END`).Error)
	for _, rejectDetail := range []bool{false, true} {
		if rejectDetail {
			requireNoError(t, db.Exec(`CREATE TRIGGER reject_plain BEFORE INSERT ON chat_ios
				WHEN typeof(NEW.input) = 'text' BEGIN SELECT RAISE(ABORT, 'detail rejected'); END`).Error)
		}
		log := models.ChatLog{ID: mustLogID(t), Status: consts.StatusSuccess, ChatIO: true, Usage: models.Usage{TotalTokens: 17}}
		body := bigRow(int(log.ID), 64<<10)
		requireNoError(t, FinishLog(t.Context(), log, true, body, nil))
		var bill models.ChatLog
		requireNoError(t, db.First(&bill, log.ID).Error)
		logEqual(t, "tokens", bill.TotalTokens, 17)
		logEqual(t, "IO available", bill.ChatIO, !rejectDetail)
		var details []models.ChatIO
		requireNoError(t, db.Where("log_id = ?", log.ID).Find(&details).Error)
		if rejectDetail {
			logEqual(t, "omitted detail", len(details), 0)
		} else if len(details) != 1 || !bytes.Equal(details[0].Input, body) {
			t.Fatal("compression failure lost the original input")
		}
	}
	var groups int64
	requireNoError(t, db.Table("block_groups").Count(&groups).Error)
	logEqual(t, "rolled back groups", groups, 0)
}

// 钉住思路契约：请求末尾的一次落库（FinishLog）对 chat_ios 的形态选择——
//   - 迁移关着（默认）→ 写即压，与压缩迁移上线前的行为一致；
//   - 迁移开着 → 热路径落明文（压缩离开客户端首包路径），
//     并由下一轮迁移压好、逐字节还原。
func TestFinishLogPacksOrDefersWithMigrationState(t *testing.T) {
	ctx := context.Background()
	db := setupLogCompressTestDB(t)

	// 重复文本足够压得下去——EncodeVerified 要压完比原文小才成帧。
	raw := bytes.Repeat([]byte("hot path body "), 1024)

	storedType := func(id uint) string {
		t.Helper()
		var typ string
		if err := db.WithContext(ctx).
			Raw(`SELECT typeof(input) FROM chat_ios WHERE id = ?`, id).Row().Scan(&typ); err != nil {
			t.Fatalf("typeof input: %v", err)
		}
		return typ
	}
	// finish 走真实落库路径：一次事务同时写 chat_logs 与 chat_ios，返回 IO 行的 id。
	finish := func() uint {
		t.Helper()
		id := mustLogID(t)
		log := models.ChatLog{
			ID:        id,
			CreatedAt: time.Now(),
			Name:      "plaintext-test",
			Status:    consts.StatusSuccess,
		}
		if err := FinishLog(ctx, log, true, raw, nil); err != nil {
			t.Fatalf("FinishLog: %v", err)
		}
		var ioID uint
		if err := db.WithContext(ctx).
			Raw(`SELECT id FROM chat_ios WHERE log_id = ?`, id).Row().Scan(&ioID); err != nil {
			t.Fatalf("select chat_ios id: %v", err)
		}
		return ioID
	}

	if deferPackHotPath.Load() {
		t.Fatal("前置：热路径明文开关应为 false（迁移默认关闭）")
	}
	packed := finish()
	if got := storedType(packed); got != "blob" {
		t.Fatalf("默认形态 typeof(input) = %s, want blob", got)
	}

	// 冷静期置 0：刚写的行也要进候选，默认 60s 会把它排除。
	if err := SaveLogCompressPolicy(ctx, &models.LogCompressPolicy{Enabled: true, QuiesceSec: 0}); err != nil {
		t.Fatalf("save policy: %v", err)
	}
	if !deferPackHotPath.Load() {
		t.Fatal("SaveLogCompressPolicy(Enabled:true) 应立即使热路径开关生效")
	}
	deferred := finish()
	if got := storedType(deferred); got != "text" {
		t.Fatalf("迁移在场时 typeof(input) = %s, want text", got)
	}

	state, err := RunLogCompress(ctx, false)
	if err != nil {
		t.Fatalf("run pack: %v", err)
	}
	if got := storedType(deferred); got != "blob" {
		t.Fatalf("迁移后 typeof(input) = %s, want blob（scanned=%d packed=%d）", got, state.Scanned, state.Packed)
	}
	rec, err := gorm.G[models.ChatIO](db).Where("id = ?", deferred).First(ctx)
	if err != nil {
		t.Fatalf("read back: %v", err)
	}
	if !bytes.Equal(rec.Input, raw) {
		t.Fatalf("迁移后还原的 input 与原文不一致：got %d bytes, want %d", len(rec.Input), len(raw))
	}
}

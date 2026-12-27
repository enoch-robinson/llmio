package handler

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/atopos31/llmio/models"
	"github.com/atopos31/llmio/service"
	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
)

func setupHandlerDB(t *testing.T, tables ...any) {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "handler.db")), &gorm.Config{})
	if err != nil {
		t.Fatalf("open test db: %v", err)
	}
	pool, err := db.DB()
	requireNoError(t, err)
	prev := models.DB
	t.Cleanup(func() {
		models.DB = prev
		flushAsyncLogs(t)
		requireNoError(t, pool.Close())
	})
	if err := db.AutoMigrate(tables...); err != nil {
		t.Fatalf("migrate test db: %v", err)
	}
	models.DB = db
}

func insertFixture[T any](t *testing.T, row *T) {
	t.Helper()
	if err := models.DB.Create(row).Error; err != nil {
		t.Fatalf("seed %T: %v", row, err)
	}
}

// flushAsyncLogs 在测试关库前把请求日志的异步写入器排空。
//
// 日志现在由进程级写入器落库；测试关掉临时库、t.TempDir 开始删目录时，
// 它可能还在写最后一笔，SQLite 随即在目录里重建 journal，表现为
// "TempDir RemoveAll cleanup: directory not empty"（与测试断言无关的假失败）。
func flushAsyncLogs(t *testing.T) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := service.FlushLogWriter(ctx); err != nil {
		t.Errorf("异步日志未在关库前排空: %v", err)
	}
}

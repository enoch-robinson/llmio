package service

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/atopos31/llmio/consts"
	"github.com/atopos31/llmio/models"
	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
)

// 记录路径的两段成本，分开量：
//   - Begin：客户端等待路径上的那一段。**必须不碰数据库**。
//   - Finish：请求结束后的后台落库（这里含一次真实事务，只用来确认它没有放大成多次写）。

func benchRecorderDB(b *testing.B) {
	b.Helper()
	path := filepath.Join(b.TempDir(), "rec.db")
	db, err := gorm.Open(sqlite.Open(path), &gorm.Config{})
	if err != nil {
		b.Fatal(err)
	}
	if err := db.AutoMigrate(&models.ChatLog{}, &models.ChatIO{}); err != nil {
		b.Fatal(err)
	}
	prev := models.DB
	models.DB = db
	resetRecorderForTest()
	b.Cleanup(func() {
		models.DB = prev
		resetRecorderForTest()
		if sqlDB, err := db.DB(); err == nil {
			_ = sqlDB.Close()
		}
	})
}

// Begin 只做内存登记：这是客户端开始收流前唯一会执行到的那一段。
func BenchmarkBeginLog(b *testing.B) {
	benchRecorderDB(b)
	ctx := context.Background()
	b.ReportAllocs()
	for b.Loop() {
		id, err := allocLogID(ctx) // 播种后是一次原子加
		if err != nil {
			b.Fatal(err)
		}
		if err := BeginLogAt(id, models.ChatLog{Name: "m", ProviderName: "p"}); err != nil {
			b.Fatal(err)
		}
		AbandonLog(id)
	}
}

// Finish 是一次事务同时写日志与 IO：用来钉住"每请求一次写"没有回退成多次。
func BenchmarkFinishLog(b *testing.B) {
	benchRecorderDB(b)
	ctx := context.Background()
	out := models.OutputUnion{OfString: "ok"}
	b.ReportAllocs()
	for b.Loop() {
		id, err := allocLogID(ctx)
		if err != nil {
			b.Fatal(err)
		}
		log := models.ChatLog{ID: id, CreatedAt: time.Now(), Name: "m", Status: consts.StatusSuccess}
		if err := FinishLog(ctx, log, true, []byte(`{"model":"m"}`), &out); err != nil {
			b.Fatal(err)
		}
	}
}

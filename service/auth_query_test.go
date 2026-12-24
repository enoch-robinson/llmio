package service

import (
	"bytes"
	"context"
	"errors"
	"log"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/atopos31/llmio/models"
	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"
)

func openAuthLookupTestDB(t *testing.T) (*gorm.DB, *bytes.Buffer) {
	t.Helper()
	var gormLogs bytes.Buffer
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{
		Logger: gormlogger.New(log.New(&gormLogs, "", 0), gormlogger.Config{
			SlowThreshold:             time.Second,
			LogLevel:                  gormlogger.Info,
			IgnoreRecordNotFoundError: false,
		}),
	})
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	if err := db.AutoMigrate(&models.AuthKey{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	gormLogs.Reset()
	previous := models.DB
	models.DB = db
	t.Cleanup(func() {
		models.DB = previous
		if sqlDB, err := db.DB(); err == nil {
			_ = sqlDB.Close()
		}
	})
	return db, &gormLogs
}

func TestGetAuthKeyQueryDoesNotLogSubmittedKey(t *testing.T) {
	_, gormLogs := openAuthLookupTestDB(t)
	InvalidateAuthKeyCache()
	t.Cleanup(InvalidateAuthKeyCache)
	const submitted = "invalid-submitted-secret-token"

	gormLogs.Reset()
	if _, err := GetAuthKey(context.Background(), submitted); err == nil {
		t.Fatal("expected lookup of missing key to fail")
	}
	if output := gormLogs.String(); strings.Contains(output, submitted) {
		t.Fatalf("auth key lookup leaked submitted key to GORM logs: %q", output)
	} else if output != "" {
		t.Fatalf("auth key lookup wrote GORM logs: %q", output)
	}
}

func TestGetAuthKeyCapturesDBBeforeSingleflight(t *testing.T) {
	db1, _ := openAuthLookupTestDB(t)
	db2 := openAuthKeyUpdateTestDB(t, "capture-db2.db")
	const secret = "captured-db-secret-token"
	if err := db1.Create(&models.AuthKey{
		Name:     "db1-key",
		Key:      secret,
		Status:   new(true),
		AllowAll: new(true),
	}).Error; err != nil {
		t.Fatalf("create auth key: %v", err)
	}
	InvalidateAuthKeyCache()
	t.Cleanup(InvalidateAuthKeyCache)

	var calls atomic.Int32
	if err := db1.Callback().Query().Before("gorm:query").Register("capture_db_retry_test", func(tx *gorm.DB) {
		if calls.Add(1) == 1 {
			// 首次查询模拟撞锁并切换全局 DB；重试仍应查询进入 singleflight 前捕获的 db1。
			models.DB = db2
			tx.AddError(errors.New("database is locked"))
		}
	}); err != nil {
		t.Fatalf("register callback: %v", err)
	}

	models.DB = db1
	got, err := GetAuthKey(context.Background(), secret)
	if err != nil {
		t.Fatalf("GetAuthKey retried against wrong DB: %v", err)
	}
	if got.Name != "db1-key" {
		t.Fatalf("GetAuthKey returned %q, want key from db1", got.Name)
	}
}

package service

import (
	"bytes"
	"context"
	"errors"
	"log"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/atopos31/llmio/internal/testdb"
	"github.com/atopos31/llmio/models"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"
)

func openAuthTestDB(t *testing.T, dsn string, cfg *gorm.Config) *gorm.DB {
	t.Helper()
	db := testdb.Open(t, dsn, cfg)
	if err := db.AutoMigrate(&models.AuthKey{}); err != nil {
		t.Fatalf("migrate AuthKey %s: %v", dsn, err)
	}
	return db
}

func openAuthFileDB(t *testing.T, name string) *gorm.DB {
	t.Helper()
	return openAuthTestDB(t, filepath.Join(t.TempDir(), name)+testdb.Disposable, &gorm.Config{})
}

func setupLoggedAuthDB(t *testing.T) (*gorm.DB, *bytes.Buffer) {
	t.Helper()
	var gormLogs bytes.Buffer
	db := openAuthTestDB(t, ":memory:", &gorm.Config{
		Logger: gormlogger.New(log.New(&gormLogs, "", 0), gormlogger.Config{
			SlowThreshold:             time.Second,
			LogLevel:                  gormlogger.Info,
			IgnoreRecordNotFoundError: false,
		}),
	})
	gormLogs.Reset()
	previous := models.DB
	models.DB = db
	t.Cleanup(func() { models.DB = previous })
	return db, &gormLogs
}

func createTestAuthKey(t *testing.T, db *gorm.DB, name, key string) uint {
	t.Helper()
	row := models.AuthKey{Name: name, Key: key, Status: new(true), AllowAll: new(true)}
	if err := db.Create(&row).Error; err != nil {
		t.Fatalf("create auth key %s: %v", name, err)
	}
	return row.ID
}

func TestGetAuthKeyQueryDoesNotLogSubmittedKey(t *testing.T) {
	_, gormLogs := setupLoggedAuthDB(t)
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
	db1, _ := setupLoggedAuthDB(t)
	db2 := openAuthFileDB(t, "capture-db2.db")
	const secret = "captured-db-secret-token"
	createTestAuthKey(t, db1, "db1-key", secret)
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

func TestGetAuthKeyInFlightLookupDoesNotPolluteNewGeneration(t *testing.T) {
	db, _ := setupLoggedAuthDB(t)
	const key = "fixture"
	id := createTestAuthKey(t, db, "before", key)
	InvalidateAuthKeyCache()
	t.Cleanup(InvalidateAuthKeyCache)
	var once sync.Once
	err := db.Callback().Query().After("gorm:query").Register("invalidate_inflight", func(tx *gorm.DB) {
		once.Do(func() {
			if err := db.Model(&models.AuthKey{}).Where("id = ?", id).Update("status", false).Error; err != nil {
				tx.AddError(err)
				return
			}
			InvalidateAuthKeyCache()
		})
	})
	requireNoError(t, err)
	_, err = GetAuthKey(t.Context(), key)
	requireNoError(t, err)
	if _, err = GetAuthKey(t.Context(), key); !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatalf("disabled key lookup: %v", err)
	}
}

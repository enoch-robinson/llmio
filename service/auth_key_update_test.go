package service

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/atopos31/llmio/models"
	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
)

func openAuthKeyUpdateTestDB(t *testing.T, name string) *gorm.DB {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), name)), &gorm.Config{})
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	if err := db.AutoMigrate(&models.AuthKey{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	t.Cleanup(func() {
		if sqlDB, err := db.DB(); err == nil {
			_ = sqlDB.Close()
		}
	})
	return db
}

func resetAuthKeyUpdateState(t *testing.T) {
	t.Helper()
	oldDB := models.DB
	mu.Lock()
	oldCounts := updateCounts
	updateCounts = make(map[keyUpdateKey]KeyUpdateItem)
	mu.Unlock()
	t.Cleanup(func() {
		mu.Lock()
		models.DB = oldDB
		updateCounts = oldCounts
		mu.Unlock()
	})
}

func TestFlushKeyUpdatesDoesNotHoldMutexDuringDBWrite(t *testing.T) {
	resetAuthKeyUpdateState(t)

	db := openAuthKeyUpdateTestDB(t, "flush-lock.db")
	key := models.AuthKey{Name: "k1", Key: "k1", Status: new(true), AllowAll: new(true)}
	if err := db.Create(&key).Error; err != nil {
		t.Fatalf("create key: %v", err)
	}

	entered := make(chan struct{}, 1)
	release := make(chan struct{})
	if err := db.Callback().Update().Before("gorm:update").Register("block_flush_test", func(tx *gorm.DB) {
		select {
		case entered <- struct{}{}:
		default:
		}
		<-release
	}); err != nil {
		t.Fatalf("register callback: %v", err)
	}

	models.DB = db
	KeyUpdate(key.ID, time.Now())

	flushDone := make(chan struct{})
	go func() {
		defer close(flushDone)
		flushKeyUpdates(context.Background())
	}()

	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("flushKeyUpdates did not enter DB update")
	}

	// 在 DB 写入阻塞期间，KeyUpdate 应能立即完成入队，不得等待 DB 锁
	enqueueDone := make(chan struct{})
	go func() {
		defer close(enqueueDone)
		KeyUpdate(key.ID, time.Now())
	}()

	select {
	case <-enqueueDone:
	case <-time.After(300 * time.Millisecond):
		close(release)
		<-flushDone
		t.Fatal("KeyUpdate blocked while flushKeyUpdates executed DB write")
	}

	close(release)
	<-flushDone

	// 阻塞期间新入队的计数应留在 pending map 中，供下一次 flush 写入
	mu.Lock()
	remaining := updateCounts[keyUpdateKey{db: db, id: key.ID}].Count
	mu.Unlock()
	if remaining != 1 {
		t.Fatalf("remaining queued count = %d, want 1", remaining)
	}
}

func TestKeyUpdateTracksDBReinitialization(t *testing.T) {
	resetAuthKeyUpdateState(t)

	db1 := openAuthKeyUpdateTestDB(t, "db1.db")
	db2 := openAuthKeyUpdateTestDB(t, "db2.db")
	k1 := models.AuthKey{Name: "k1", Key: "k1", Status: new(true), AllowAll: new(true)}
	k2 := models.AuthKey{Name: "k2", Key: "k2", Status: new(true), AllowAll: new(true)}
	if err := db1.Create(&k1).Error; err != nil {
		t.Fatalf("create k1: %v", err)
	}
	if err := db2.Create(&k2).Error; err != nil {
		t.Fatalf("create k2: %v", err)
	}

	models.DB = db1
	KeyUpdate(k1.ID, time.Now())
	flushKeyUpdates(context.Background())

	models.DB = db2
	KeyUpdate(k2.ID, time.Now())
	flushKeyUpdates(context.Background())

	var got1 models.AuthKey
	if err := db1.First(&got1, k1.ID).Error; err != nil {
		t.Fatalf("reload k1: %v", err)
	}
	if got1.UsageCount != 1 {
		t.Fatalf("db1 k1.UsageCount = %d, want 1", got1.UsageCount)
	}
	var got2 models.AuthKey
	if err := db2.First(&got2, k2.ID).Error; err != nil {
		t.Fatalf("reload k2: %v", err)
	}
	if got2.UsageCount != 1 {
		t.Fatalf("db2 k2.UsageCount = %d, want 1", got2.UsageCount)
	}
}

func TestFlushKeyUpdatesSeparatesSameIDAcrossDatabases(t *testing.T) {
	resetAuthKeyUpdateState(t)

	db1 := openAuthKeyUpdateTestDB(t, "pending-db1.db")
	db2 := openAuthKeyUpdateTestDB(t, "pending-db2.db")
	k1 := models.AuthKey{Name: "k1", Key: "k1", Status: new(true), AllowAll: new(true)}
	k2 := models.AuthKey{Name: "k2", Key: "k2", Status: new(true), AllowAll: new(true)}
	if err := db1.Create(&k1).Error; err != nil {
		t.Fatalf("create k1: %v", err)
	}
	if err := db2.Create(&k2).Error; err != nil {
		t.Fatalf("create k2: %v", err)
	}
	if k1.ID != k2.ID {
		t.Fatalf("test requires same key ID across databases, got %d and %d", k1.ID, k2.ID)
	}

	usedAt1 := time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)
	usedAt2 := usedAt1.Add(time.Minute)
	models.DB = db1
	KeyUpdate(k1.ID, usedAt1)
	KeyUpdate(k1.ID, usedAt1)
	models.DB = db2
	KeyUpdate(k2.ID, usedAt2)

	flushKeyUpdates(context.Background())

	var got1 models.AuthKey
	if err := db1.First(&got1, k1.ID).Error; err != nil {
		t.Fatalf("reload k1: %v", err)
	}
	if got1.UsageCount != 2 || got1.LastUsedAt == nil || !got1.LastUsedAt.Equal(usedAt1) {
		t.Fatalf("db1 k1 = {UsageCount:%d LastUsedAt:%v}, want {2 %v}", got1.UsageCount, got1.LastUsedAt, usedAt1)
	}
	var got2 models.AuthKey
	if err := db2.First(&got2, k2.ID).Error; err != nil {
		t.Fatalf("reload k2: %v", err)
	}
	if got2.UsageCount != 1 || got2.LastUsedAt == nil || !got2.LastUsedAt.Equal(usedAt2) {
		t.Fatalf("db2 k2 = {UsageCount:%d LastUsedAt:%v}, want {1 %v}", got2.UsageCount, got2.LastUsedAt, usedAt2)
	}
	mu.Lock()
	pending := len(updateCounts)
	mu.Unlock()
	if pending != 0 {
		t.Fatalf("pending updates left after flush: %d", pending)
	}
}

func TestFlushKeyUpdatesParametersUsageCount(t *testing.T) {
	resetAuthKeyUpdateState(t)

	db := openAuthKeyUpdateTestDB(t, "flush-parameterized.db")
	key := models.AuthKey{Name: "k1", Key: "k1", Status: new(true), AllowAll: new(true)}
	if err := db.Create(&key).Error; err != nil {
		t.Fatalf("create key: %v", err)
	}

	var gotSQL string
	var gotVars []any
	if err := db.Callback().Update().After("gorm:update").Register("capture_flush_sql_test", func(tx *gorm.DB) {
		sql := tx.Statement.SQL.String()
		if strings.Contains(sql, "usage_count") {
			gotSQL = sql
			gotVars = append([]any(nil), tx.Statement.Vars...)
		}
	}); err != nil {
		t.Fatalf("register callback: %v", err)
	}

	usedAt := time.Now().Truncate(time.Second).UTC()
	models.DB = db
	for range 3 {
		KeyUpdate(key.ID, usedAt)
	}
	flushKeyUpdates(context.Background())

	if !strings.Contains(gotSQL, "usage_count + ?") || strings.Contains(gotSQL, "usage_count + 3") {
		t.Fatalf("usage_count expression was not parameterized: %q", gotSQL)
	}
	foundCount := false
	for _, v := range gotVars {
		if count, ok := v.(int); ok && count == 3 {
			foundCount = true
		}
	}
	if !foundCount {
		t.Fatalf("usage_count increment missing from SQL vars: %#v", gotVars)
	}

	var got models.AuthKey
	if err := db.First(&got, key.ID).Error; err != nil {
		t.Fatalf("reload key: %v", err)
	}
	if got.UsageCount != 3 {
		t.Fatalf("UsageCount = %d, want 3", got.UsageCount)
	}
	if got.LastUsedAt == nil || !got.LastUsedAt.Equal(usedAt) {
		t.Fatalf("LastUsedAt = %v, want %v", got.LastUsedAt, usedAt)
	}
}

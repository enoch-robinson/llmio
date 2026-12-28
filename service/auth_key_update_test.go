package service

import (
	"context"

	"strings"
	"testing"
	"time"

	"github.com/atopos31/llmio/models"

	"gorm.io/gorm"
)

func requireKeyUsageCount(t *testing.T, db *gorm.DB, id uint, want int64) models.AuthKey {
	t.Helper()
	var got models.AuthKey
	if err := db.First(&got, id).Error; err != nil {
		t.Fatalf("reload auth key %d: %v", id, err)
	}
	if got.UsageCount != want {
		t.Fatalf("%s.UsageCount = %d, want %d", got.Name, got.UsageCount, want)
	}
	return got
}

func requireKeyUsageAt(t *testing.T, db *gorm.DB, id uint, count int64, usedAt time.Time) {
	t.Helper()
	got := requireKeyUsageCount(t, db, id, count)
	if got.LastUsedAt == nil || !got.LastUsedAt.Equal(usedAt) {
		t.Fatalf("%s.LastUsedAt = %v, want %v", got.Name, got.LastUsedAt, usedAt)
	}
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

	db := openAuthFileDB(t, "flush-lock.db")
	id := createTestAuthKey(t, db, "k1", "k1")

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
	KeyUpdate(id, time.Now())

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
		KeyUpdate(id, time.Now())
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
	remaining := updateCounts[keyUpdateKey{db: db, id: id}].Count
	mu.Unlock()
	if remaining != 1 {
		t.Fatalf("remaining queued count = %d, want 1", remaining)
	}
}

func TestKeyUpdateTracksDBReinitialization(t *testing.T) {
	resetAuthKeyUpdateState(t)

	db1 := openAuthFileDB(t, "db1.db")
	db2 := openAuthFileDB(t, "db2.db")
	id1 := createTestAuthKey(t, db1, "k1", "k1")
	id2 := createTestAuthKey(t, db2, "k2", "k2")

	models.DB = db1
	KeyUpdate(id1, time.Now())
	flushKeyUpdates(context.Background())

	models.DB = db2
	KeyUpdate(id2, time.Now())
	flushKeyUpdates(context.Background())

	requireKeyUsageCount(t, db1, id1, 1)
	requireKeyUsageCount(t, db2, id2, 1)
}

func TestFlushKeyUpdatesSeparatesSameIDAcrossDatabases(t *testing.T) {
	resetAuthKeyUpdateState(t)

	db1 := openAuthFileDB(t, "pending-db1.db")
	db2 := openAuthFileDB(t, "pending-db2.db")
	id1 := createTestAuthKey(t, db1, "k1", "k1")
	id2 := createTestAuthKey(t, db2, "k2", "k2")
	if id1 != id2 {
		t.Fatalf("test requires same key ID across databases, got %d and %d", id1, id2)
	}

	usedAt1 := time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)
	usedAt2 := usedAt1.Add(time.Minute)
	models.DB = db1
	KeyUpdate(id1, usedAt1)
	KeyUpdate(id1, usedAt1)
	models.DB = db2
	KeyUpdate(id2, usedAt2)

	flushKeyUpdates(context.Background())

	requireKeyUsageAt(t, db1, id1, 2, usedAt1)
	requireKeyUsageAt(t, db2, id2, 1, usedAt2)
	mu.Lock()
	pending := len(updateCounts)
	mu.Unlock()
	if pending != 0 {
		t.Fatalf("pending updates left after flush: %d", pending)
	}
}

func TestFlushKeyUpdatesParametersUsageCount(t *testing.T) {
	resetAuthKeyUpdateState(t)

	db := openAuthFileDB(t, "flush-parameterized.db")
	id := createTestAuthKey(t, db, "k1", "k1")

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
		KeyUpdate(id, usedAt)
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

	requireKeyUsageAt(t, db, id, 3, usedAt)
}

package service

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/atopos31/llmio/models"
	"gorm.io/gorm"
)

func closeLogTestDB(t testing.TB, db *gorm.DB) {
	t.Helper()
	pool, err := db.DB()
	requireNoError(t, err)
	requireNoError(t, pool.Close())
}

func saveModelDB() func() {
	db, path := models.DB, models.DBPath
	mode, checkpoint := models.JournalMode, models.WALAutoCheckpoint
	return func() {
		models.DB, models.DBPath = db, path
		models.JournalMode, models.WALAutoCheckpoint = mode, checkpoint
	}
}

// 只用于不检查断电耐久性的临时库。每条连接都跳过 fsync，保留回滚日志、锁和真实提交。
const disposableSQLiteOptions = "?_pragma=synchronous(OFF)"

func setupServiceDB(t *testing.T, tables ...any) *gorm.DB {
	t.Helper()
	path := filepath.Join(t.TempDir(), "service.db")
	db, err := models.OpenSQLite(path+disposableSQLiteOptions, false)
	requireNoError(t, err)
	t.Cleanup(func() { closeLogTestDB(t, db) })
	requireNoError(t, db.AutoMigrate(tables...))
	t.Cleanup(saveModelDB())
	models.DB, models.DBPath = db, path
	requireNoError(t, db.Raw("PRAGMA journal_mode").Row().Scan(&models.JournalMode))
	models.WALAutoCheckpoint = 0
	return db
}

func flushTestLogs(parent context.Context) error {
	ctx, cancel := context.WithTimeout(parent, 5*time.Second)
	defer cancel()
	if err := FlushLogWriter(ctx); err != nil {
		w := theLogWriter
		return fmt.Errorf("等待日志落库 (pending=%d billing=%d audits=%d): %w", w.pending.Load(), len(w.ch), len(w.audits), err)
	}
	return nil
}

func TestBalanceDBIsolation(t *testing.T) {
	previous, path := models.DB, models.DBPath
	mode, checkpoint := models.JournalMode, models.WALAutoCheckpoint
	var lastPath string
	for _, name := range []string{"write", "fresh"} {
		t.Run(name, func(t *testing.T) {
			setupBalanceTestDB(t)
			if models.DBPath == lastPath {
				t.Fatal("reused database path")
			}
			lastPath = models.DBPath
			var file string
			requireNoError(t, models.DB.Raw("SELECT file FROM pragma_database_list WHERE name = 'main'").Row().Scan(&file))
			actual, err := os.Stat(file)
			requireNoError(t, err)
			want, err := os.Stat(lastPath)
			requireNoError(t, err)
			if !os.SameFile(actual, want) {
				t.Fatal("SQLite did not open the fixture file")
			}
			waitChatLogs(t, "isolated", 0)
			requireNoError(t, enqueueLog(t.Context(), models.ChatLog{Name: "isolated"}, false, nil, nil))
		})
		if models.DB != previous || models.DBPath != path || models.JournalMode != mode || models.WALAutoCheckpoint != checkpoint {
			t.Fatal("database globals not restored")
		}
		if n := theLogWriter.pending.Load(); n != 0 {
			t.Fatalf("pending after cleanup: %d", n)
		}
	}
}

package models

import (
	"context"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
)

func closeTestDB(db *gorm.DB) {
	if db != nil {
		if pool, err := db.DB(); err == nil {
			_ = pool.Close()
		}
	}
}

// closeOnCleanup 注册在测试结束时关闭连接：Windows 上文件被占用时 t.TempDir
// 的清理会失败；Cleanup LIFO 保证这里注册的关闭先于 TempDir 清理执行。
func closeOnCleanup(t *testing.T, db *gorm.DB) {
	t.Helper()
	t.Cleanup(func() { closeTestDB(db) })
}

// openRaw 开一条裸连接，绕开 models.DB 这个包级变量。
func openRaw(t *testing.T, path string) *gorm.DB {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(path))
	if err != nil {
		t.Fatalf("打开 %s 失败：%v", path, err)
	}
	closeOnCleanup(t, db)
	return db
}

func openMigratedDB(t *testing.T, filename string, tables ...any) *gorm.DB {
	t.Helper()
	db := openRaw(t, filepath.Join(t.TempDir(), filename))
	if err := db.AutoMigrate(tables...); err != nil {
		t.Fatalf("迁移 %s 失败：%v", filename, err)
	}
	return db
}

func execFixture(t *testing.T, db *gorm.DB, query string, args ...any) {
	t.Helper()
	if err := db.Exec(query, args...).Error; err != nil {
		t.Fatalf("准备测试库失败：%v\nSQL: %s", err, query)
	}
}

type sqliteFixture struct {
	mu   sync.Mutex
	data []byte
}

func (f *sqliteFixture) prepare(t testing.TB, path string, build func() *gorm.DB) {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.data != nil {
		if err := os.WriteFile(path, f.data, 0o600); err != nil {
			t.Fatalf("写入测试库副本失败：%v", err)
		}
		return
	}

	db := build()
	if mode := readJournalMode(db); mode != "delete" {
		t.Fatalf("不能复制日志模式为 %q 的测试库", mode)
	}
	pool, err := db.DB()
	if err != nil {
		t.Fatalf("获取测试库连接池失败：%v", err)
	}
	if err := pool.Close(); err != nil {
		t.Fatalf("关闭测试库失败：%v", err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("读取测试库镜像失败：%v", err)
	}
	f.data = data
}

var emptyModelDB sqliteFixture

func openTestDB(t testing.TB) *gorm.DB {
	t.Helper()
	if os.Getenv(WALEnv) != "" || os.Getenv(StorageRebuildEnv) != "" {
		return openFreshTestDB(t)
	}
	path := filepath.Join(t.TempDir(), "test.db")
	trackModelDB(t)
	emptyModelDB.prepare(t, path, func() *gorm.DB {
		Init(context.Background(), path)
		return DB
	})
	Init(context.Background(), path)
	return DB
}

func openFreshTestDB(t testing.TB) *gorm.DB {
	t.Helper()
	return initModelAt(t, filepath.Join(t.TempDir(), "test.db"))
}

func initModelAt(t testing.TB, path string) *gorm.DB {
	t.Helper()
	trackModelDB(t)
	Init(context.Background(), path)
	return DB
}

func trackModelDB(t testing.TB) {
	t.Helper()
	prevDB, prevPath := DB, DBPath
	mode, checkpoint := JournalMode, WALAutoCheckpoint
	t.Cleanup(func() {
		if DB != prevDB {
			closeTestDB(DB)
		}
		DB, DBPath = prevDB, prevPath
		JournalMode, WALAutoCheckpoint = mode, checkpoint
		blockStore.Reset()
	})
}

// 多次调用 Init 的测试必须在两次之间关闭前一个包级连接，否则 Windows 上 t.TempDir 清理会失败。
func restartModelAt(t *testing.T, path string) {
	t.Helper()
	closeTestDB(DB)
	Init(context.Background(), path)
}

func TestModelDBFixtureIsolation(t *testing.T) {
	db := openTestDB(t)
	path := DBPath
	execFixture(t, db, `INSERT INTO chat_ios (log_id, input) VALUES (42, 'fixture')`)
	t.Run("独立副本", func(t *testing.T) {
		openTestDB(t)
		if DBPath == path || countRowsWhere(t, "chat_ios", "log_id = 42") != 0 {
			t.Fatal("测试库副本复用了上一个库的文件或数据")
		}
	})
	if DB != db || DBPath != path {
		t.Fatal("子测试结束后未恢复原库")
	}
	restartModelAt(t, path)
	if countRowsWhere(t, "chat_ios", "log_id = 42 AND input = 'fixture'") != 1 {
		t.Fatal("重开测试库后已提交的行丢失")
	}
}

func legacyChatLogs(t *testing.T, path string) *gorm.DB {
	t.Helper()
	db := openRaw(t, path)
	// 老 chat_logs 表：没有 backup 列
	execFixture(t, db, `
		CREATE TABLE chat_logs (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			created_at DATETIME,
			updated_at DATETIME,
			deleted_at DATETIME,
			name TEXT,
			trace_id TEXT,
			provider_model TEXT,
			provider_name TEXT,
			status TEXT,
			style TEXT,
			chat_io NUMERIC,
			auth_key_id INTEGER
		)
	`)
	return db
}

func TestInit_BackfillsAuthKeyIOLogToFalse(t *testing.T) {
	path := filepath.Join(t.TempDir(), "llmio.db")
	db := openRaw(t, path)
	execFixture(t, db, `
		CREATE TABLE auth_keys (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			created_at DATETIME,
			updated_at DATETIME,
			deleted_at DATETIME,
			name TEXT,
			key TEXT,
			status NUMERIC,
			allow_all NUMERIC,
			models TEXT,
			expires_at DATETIME,
			usage_count INTEGER,
			last_used_at DATETIME
		)
	`)
	execFixture(t, db, `INSERT INTO auth_keys (name, key, status, allow_all, usage_count) VALUES (?, ?, ?, ?, ?)`,
		"legacy-project", "legacy-key", true, true, 0,
	)

	initModelAt(t, path)

	authKey, err := gorm.G[AuthKey](DB).Where("key = ?", "legacy-key").First(context.Background())
	if err != nil {
		t.Fatalf("failed to load migrated auth key: %v", err)
	}

	if authKey.IOLog == nil {
		t.Fatal("expected io_log to be backfilled")
	}
	if *authKey.IOLog {
		t.Fatal("expected io_log default to false")
	}
}

// chat_logs.backup 不归一的话老库存量行 NULL 扫描 bool 直接报错；
// 去掉 init.go 里的回填这条测试就会红。
func TestInit_BackfillsChatLogBackupToFalse(t *testing.T) {
	path := filepath.Join(t.TempDir(), "llmio.db")
	db := legacyChatLogs(t, path)
	execFixture(t, db, `INSERT INTO chat_logs (name, provider_name, status, auth_key_id) VALUES (?, ?, ?, ?)`,
		"legacy-model", "legacy-provider", "success", 0,
	)

	initModelAt(t, path)

	chatLog, err := gorm.G[ChatLog](DB).Where("name = ?", "legacy-model").First(context.Background())
	if err != nil {
		t.Fatalf("failed to load migrated chat log（backup 为 NULL 时这里会因 bool 扫描失败而报错）: %v", err)
	}
	if chatLog.Backup {
		t.Fatal("expected backup default to false")
	}
}

// chat_logs 兼容回填只该在升级时跑一次：NULL 行被回填、标记落库、标记在则二次启动跳过。
func TestInitChatLogsBackfillRunsOnce(t *testing.T) {
	path := filepath.Join(t.TempDir(), "backfill-gate.db")
	db := legacyChatLogs(t, path)
	execFixture(t, db, `INSERT INTO chat_logs (name, provider_name, status, auth_key_id) VALUES
		('log-null', 'prov', 'success', NULL),
		('log-user', 'prov', 'error', 7)`)
	closeTestDB(db)
	initModelAt(t, path)

	t.Run("NULL 行被回填且用户填过的值不动", func(t *testing.T) {
		if got := countRowsWhere(t, "chat_logs", "auth_key_id IS NULL"); got != 0 {
			t.Fatalf("auth_key_id 的 NULL 应被回填干净，实剩 %d 行", got)
		}
		if got := countRowsWhere(t, "chat_logs", "backup IS NULL"); got != 0 {
			t.Fatalf("backup 的 NULL 应被回填干净，实剩 %d 行", got)
		}
		if countRowsWhere(t, "chat_logs", "name = ? AND auth_key_id = ?", "log-user", 7) != 1 {
			t.Fatal("用户填过的 auth_key_id 被回填覆盖了")
		}
	})

	t.Run("完成标记落库", func(t *testing.T) {
		if got := countRowsWhere(t, "configs", "key = ?", KeyChatLogsBackfillState); got != 1 {
			t.Fatalf("回填完成标记应有且只有 1 行，实得 %d 行", got)
		}
	})

	// 故意改回一行 NULL：二次启动后应原样留着，即回填被跳过的直接证据
	execFixture(t, DB, `UPDATE chat_logs SET auth_key_id = NULL WHERE name = 'log-null'`)
	restartModelAt(t, path)

	t.Run("二次启动跳过回填", func(t *testing.T) {
		if got := countRowsWhere(t, "chat_logs", "auth_key_id IS NULL"); got != 1 {
			t.Fatalf("标记已存在，回填不该再跑：实剩 %d 行 NULL，want 1", got)
		}
		if got := countRowsWhere(t, "configs", "key = ?", KeyChatLogsBackfillState); got != 1 {
			t.Fatalf("标记应仍只有 1 行，实得 %d 行", got)
		}
	})
}

// model_with_providers.backup 同理：NULL 的备用标记在调度分池里读不出来。
func TestInit_BackfillsModelWithProviderBackupToFalse(t *testing.T) {
	path := filepath.Join(t.TempDir(), "llmio.db")
	db := openRaw(t, path)
	execFixture(t, db, `
		CREATE TABLE model_with_providers (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			created_at DATETIME,
			updated_at DATETIME,
			deleted_at DATETIME,
			model_id INTEGER,
			provider_id INTEGER,
			provider_model TEXT,
			weight INTEGER
		)
	`)
	execFixture(t, db, `INSERT INTO model_with_providers (model_id, provider_id, provider_model, weight) VALUES (?, ?, ?, ?)`,
		1, 1, "legacy-model", 1,
	)

	initModelAt(t, path)

	mp, err := gorm.G[ModelWithProvider](DB).Where("provider_model = ?", "legacy-model").First(context.Background())
	if err != nil {
		t.Fatalf("failed to load migrated association（backup 为 NULL 时这里会因 bool 扫描失败而报错）: %v", err)
	}
	if mp.Backup == nil {
		t.Fatal("expected backup to be backfilled")
	}
	if *mp.Backup {
		t.Fatal("expected backup default to false")
	}
}

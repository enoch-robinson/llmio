package models

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
)

func mustDB(t testing.TB, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func closeTestDB(db *gorm.DB) {
	if pool, err := db.DB(); err == nil {
		_ = pool.Close()
	}
}

func closeOnCleanup(t *testing.T, db *gorm.DB) {
	t.Helper()
	t.Cleanup(func() { closeTestDB(db) })
}

func openRaw(t *testing.T, path string) *gorm.DB {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(path))
	mustDB(t, err)
	closeOnCleanup(t, db)
	return db
}

func execFixture(t *testing.T, db *gorm.DB, query string, args ...any) {
	t.Helper()
	if err := db.Exec(query, args...).Error; err != nil {
		t.Fatalf("准备测试库失败：%v\nSQL: %s", err, query)
	}
}

func openTestDB(t testing.TB) *gorm.DB {
	t.Helper()
	return initModelAt(t, filepath.Join(t.TempDir(), "test.db"))
}

func initModelAt(t testing.TB, path string) *gorm.DB {
	t.Helper()
	prev, prevPath := DB, DBPath
	mode, checkpoint := JournalMode, WALAutoCheckpoint
	t.Cleanup(func() {
		if DB != prev {
			closeTestDB(DB)
		}
		DB, DBPath = prev, prevPath
		JournalMode, WALAutoCheckpoint = mode, checkpoint
		blockStore.Reset()
	})
	Init(t.Context(), path)
	return DB
}

func TestInitReopensCurrentDatabase(t *testing.T) {
	db := openTestDB(t)
	mustDB(t, db.Migrator().CreateTable(&ChatGPTCredential{}))
	mustDB(t, db.Create(&ChatLog{Name: "m", Status: "success"}).Error)
	const policy = `{"enabled":true,"retention_days":7}`
	mustDB(t, SaveConfigValue(t.Context(), KeyLogCleanupPolicy, policy))
	closeTestDB(db)
	Init(t.Context(), DBPath)
	var log ChatLog
	mustDB(t, DB.First(&log).Error)
	var values []string
	mustDB(t, DB.Model(&Config{}).Where("key = ?", KeyLogCleanupPolicy).Pluck("value", &values).Error)
	if log.Name != "m" || !slices.Equal(values, []string{policy}) {
		t.Fatalf("重启后日志或策略变化：%q %q", log.Name, values)
	}
}

func TestInitCacheSessionPolicySchema(t *testing.T) {
	db := openTestDB(t)
	route := ModelWithProvider{ProviderModel: "existing"}
	mustDB(t, db.Create(&route).Error)
	if route.CacheSessionPolicy != "passthrough" {
		t.Fatalf("new route default: %q", route.CacheSessionPolicy)
	}
	execFixture(t, db, `ALTER TABLE model_with_providers DROP COLUMN cache_session_policy`)
	if err := prepareSchema(db); err == nil || !strings.Contains(err.Error(), "model_with_providers") {
		t.Fatalf("missing cache_session_policy: %v", err)
	}
	execFixture(t, db, `ALTER TABLE model_with_providers ADD COLUMN cache_session_policy TEXT NOT NULL DEFAULT "passthrough"`)
	closeTestDB(db)
	Init(t.Context(), DBPath)
	var saved ModelWithProvider
	mustDB(t, DB.First(&saved, route.ID).Error)
	if saved.ProviderModel != "existing" || saved.CacheSessionPolicy != "passthrough" {
		t.Fatalf("reopened route: %q policy=%q", saved.ProviderModel, saved.CacheSessionPolicy)
	}
}

func TestStorageRebuildMode(t *testing.T) {
	for _, value := range []string{"", "auto", "true", "yes", "ON", "1", "enable", "auto ", "off", "on"} {
		t.Setenv(StorageRebuildEnv, value)
		want := "auto"
		if value == "off" || value == "on" {
			want = value
		}
		if got := StorageRebuildMode(); got != want {
			t.Errorf("%s=%q: got %q, want %q", StorageRebuildEnv, value, got, want)
		}
	}
}

func TestInitRejectsIncompatibleDatabaseBeforeWAL(t *testing.T) {
	t.Setenv(WALEnv, "false")
	db := openTestDB(t)
	execFixture(t, db, "ALTER TABLE auth_keys DROP COLUMN io_log")
	closeTestDB(db)
	before, err := os.ReadFile(DBPath)
	mustDB(t, err)
	t.Setenv(WALEnv, "true")
	defer func() {
		if msg := fmt.Sprint(recover()); !strings.Contains(msg, "auth_keys") {
			t.Fatalf("应拒绝不兼容库并指出表名：%s", msg)
		}
		after, err := os.ReadFile(DBPath)
		mustDB(t, err)
		if !bytes.Equal(before, after) {
			t.Fatal("拒绝启动前改动了原库")
		}
	}()
	Init(t.Context(), DBPath)
}

func TestInitRequiresMonotonicChatIOIDs(t *testing.T) {
	db := openTestDB(t)
	var ddl []string
	mustDB(t, db.Raw(`SELECT sql FROM sqlite_schema WHERE tbl_name='chat_ios' AND sql IS NOT NULL ORDER BY type DESC`).Scan(&ddl).Error)
	execFixture(t, db, "DROP TABLE chat_ios")
	for _, stmt := range ddl {
		// 保留列、主键和索引；注释中的关键字不能决定自增语义。
		execFixture(t, db, strings.Replace(stmt, "AUTOINCREMENT", "/* AUTOINCREMENT */", 1))
	}
	if err := prepareSchema(db); err == nil || !strings.Contains(err.Error(), "chat_ios") {
		t.Fatalf("应拒绝可复用 ID 的 chat_ios：%v", err)
	}
}

func TestHotPathIndexes(t *testing.T) {
	db := openTestDB(t)
	check := func(name, query string, columns ...string) {
		t.Helper()
		var got []string
		mustDB(t, db.Raw("SELECT name FROM pragma_index_info(?) ORDER BY seqno", name).Scan(&got).Error)
		var plan []struct{ Detail string }
		mustDB(t, db.Raw("EXPLAIN QUERY PLAN "+query).Scan(&plan).Error)
		details := fmt.Sprint(plan)
		if !slices.Equal(got, columns) || !strings.Contains(details, name) || strings.Contains(details, "TEMP B-TREE") {
			t.Errorf("%s 列 %v，期望 %v，执行计划：%s", name, got, columns, details)
		}
	}
	check("idx_configs_key", `SELECT * FROM configs WHERE key='self_heal_policy'`, "key")
	check("idx_chat_ios_log_id", `UPDATE chat_ios SET updated_at=NULL WHERE log_id=42 AND deleted_at IS NULL`, "log_id")
	check("idx_chat_logs_created_at", `SELECT * FROM chat_logs WHERE deleted_at IS NULL ORDER BY created_at DESC`, "created_at")
	check("idx_chat_logs_name_created", `SELECT * FROM chat_logs WHERE name='m'`, "name", "created_at")
	if db.Migrator().HasIndex(&ChatLog{}, "idx_chat_logs_deleted_at") {
		t.Error("deleted_at 索引会干扰时间窗查询")
	}
	for column, suffix := range map[string]string{
		"name": "name", "status": "status", "auth_key_id": "key",
		"provider_name": "provider_name", "provider_model": "provider_model", "user_agent": "ua",
	} {
		if db.Migrator().HasIndex(&ChatLog{}, "idx_chat_logs_"+column) {
			t.Errorf("复合索引已覆盖 %s 单列索引", column)
		}
		check("idx_chat_logs_"+suffix+"_created", "SELECT * FROM chat_logs WHERE "+column+
			"='1' AND created_at >= '2026-01-01' ORDER BY created_at DESC", column, "created_at")
	}
}

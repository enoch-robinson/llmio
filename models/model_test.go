package models

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"gorm.io/gorm"
)

// TestChatLogIndexes 固化分析聚合所依赖的索引：误删/改列只会静默退化，测试守住。
func TestChatLogIndexes(t *testing.T) {
	path := filepath.Join(t.TempDir(), "idx.db")
	db := openRaw(t, path)
	if err := db.AutoMigrate(&ChatLog{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}

	var names []string
	if err := db.Raw(
		"SELECT name FROM sqlite_master WHERE type = 'index' AND tbl_name = 'chat_logs'",
	).Scan(&names).Error; err != nil {
		t.Fatalf("query indexes: %v", err)
	}

	for _, idx := range chatLogIndexes {
		if !slices.Contains(names, idx.name) {
			t.Errorf("缺少索引 %q，实有：%v", idx.name, names)
		}
		if slices.Contains(names, idx.legacy) {
			t.Errorf("新库上不该再建前缀冗余的单列索引 %s", idx.legacy)
		}
	}
	if !slices.Contains(names, "idx_chat_logs_created_at") {
		t.Errorf("缺少时间索引：%v", names)
	}
	checkChatLogIndexes(t, db)
}

var chatLogIndexes = []struct {
	legacy string
	column string
	name   string
}{
	{"idx_chat_logs_name", "name", "idx_chat_logs_name_created"},
	{"idx_chat_logs_status", "status", "idx_chat_logs_status_created"},
	{"idx_chat_logs_auth_key_id", "auth_key_id", "idx_chat_logs_key_created"},
	{"idx_chat_logs_provider_name", "provider_name", "idx_chat_logs_provider_name_created"},
	{"idx_chat_logs_provider_model", "provider_model", "idx_chat_logs_provider_model_created"},
	{"idx_chat_logs_user_agent", "user_agent", "idx_chat_logs_ua_created"},
}

func checkChatLogIndexes(t *testing.T, db *gorm.DB) {
	t.Helper()
	checkColumns(t, db, "idx_chat_logs_created_at", "created_at")
	for _, idx := range chatLogIndexes {
		if indexExists(t, db, idx.legacy) {
			t.Errorf("前缀冗余单列索引 %s 还在", idx.legacy)
		}
		checkColumns(t, db, idx.name, idx.column, "created_at")
	}
}

func checkColumns(t *testing.T, db *gorm.DB, index string, want ...string) {
	t.Helper()
	if got := indexColumns(t, db, index); !slices.Equal(got, want) {
		t.Errorf("索引 %s 列应为 %v，实得 %v", index, want, got)
	}
}

// indexColumns 按顺序返回某个索引包含的列名。
func indexColumns(t *testing.T, db *gorm.DB, index string) []string {
	t.Helper()

	var rows []struct {
		Seqno int    `gorm:"column:seqno"`
		Name  string `gorm:"column:name"`
	}
	if err := db.Raw("PRAGMA index_info(" + compatQuote(index) + ")").Scan(&rows).Error; err != nil {
		t.Fatalf("PRAGMA index_info(%s): %v", index, err)
	}

	cols := make([]string, 0, len(rows))
	for _, r := range rows {
		cols = append(cols, r.Name)
	}
	return cols
}

// configs.key 点查在热路径上，退化不报错只变慢，用测试钉住
func TestConfigKeyIndex(t *testing.T) {
	initModelAt(t, filepath.Join(t.TempDir(), "config-idx.db"))

	if !indexExists(t, DB, "idx_configs_key") {
		t.Fatal("configs.key 缺索引：热路径点查会全表扫")
	}
	checkColumns(t, DB, "idx_configs_key", "key")
	checkQueryIndex(t, "idx_configs_key", `SELECT * FROM configs WHERE key = 'self_heal_policy'`)
}

func checkQueryIndex(t *testing.T, index, query string, args ...any) string {
	t.Helper()
	var plan []struct{ Detail string }
	if err := DB.Raw("EXPLAIN QUERY PLAN "+query, args...).Scan(&plan).Error; err != nil {
		t.Fatalf("EXPLAIN QUERY PLAN 失败：%v\nSQL: %s", err, query)
	}
	var details []string
	for _, step := range plan {
		details = append(details, step.Detail)
	}
	joined := strings.Join(details, " | ")
	if !strings.Contains(joined, index) {
		t.Fatalf("没走 %s：%s", index, joined)
	}
	return joined
}

package models

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
)

// deleted_at 恒为 NULL，这条索引会被计划器优先选中（详见 DropChatLogsDeletedAtIndex）。
func TestFreshDBCreatesNoChatLogsDeletedAtIndex(t *testing.T) {
	initModelAt(t, filepath.Join(t.TempDir(), "fresh.db"))

	if indexExists(t, DB, "idx_chat_logs_deleted_at") {
		t.Fatal("新库上又建出了 idx_chat_logs_deleted_at：它会把分析页取数逼成全表扫")
	}
	if !indexExists(t, DB, "idx_chat_logs_created_at") {
		t.Fatal("idx_chat_logs_created_at 不见了：分析页取数会退化成全表扫")
	}
}

func TestInitDropsLegacyChatLogsDeletedAtIndex(t *testing.T) {
	path := filepath.Join(t.TempDir(), "legacy-deleted-at-idx.db")
	initModelAt(t, path)

	// 模拟老版本建出来的索引
	if err := DB.Exec("CREATE INDEX idx_chat_logs_deleted_at ON chat_logs(deleted_at)").Error; err != nil {
		t.Fatalf("造旧索引失败：%v", err)
	}
	if err := DB.Exec(`INSERT INTO chat_logs (created_at, name, status) VALUES ("2026-10-29 00:00:00", "m", "success")`).Error; err != nil {
		t.Fatalf("造种子行失败：%v", err)
	}

	// 真机上就是"升级镜像后重启"这一步
	restartModelAt(t, path)

	if indexExists(t, DB, "idx_chat_logs_deleted_at") {
		t.Fatal("升级之后旧索引还在：分析页取数会继续全表扫")
	}
	if n := countRowsWhere(t, "chat_logs", "1"); n != 1 {
		t.Fatalf("摘索引动了数据：行数 %d，want 1", n)
	}
}

func TestDropChatLogsDeletedAtIndexIsIdempotent(t *testing.T) {
	initModelAt(t, filepath.Join(t.TempDir(), "idempotent.db"))
	ctx := context.Background()

	for i := range 2 {
		if err := DropChatLogsDeletedAtIndex(ctx); err != nil {
			t.Fatalf("第 %d 次调用失败：%v", i+1, err)
		}
	}
	if indexExists(t, DB, "idx_chat_logs_deleted_at") {
		t.Fatal("调用之后索引仍然存在")
	}
}

// 摘掉六条前缀冗余单列索引，同时复合索引与数据必须原样保留。
func TestInitDropsPrefixRedundantChatLogsIndexes(t *testing.T) {
	path := filepath.Join(t.TempDir(), "legacy-prefix-idx.db")
	initModelAt(t, path)

	// 手工补回老版本标签建出来的存量形态
	for _, idx := range chatLogIndexes {
		if err := DB.Exec("CREATE INDEX " + idx.legacy + " ON chat_logs(" + idx.column + ")").Error; err != nil {
			t.Fatalf("造旧索引 %s 失败：%v", idx.legacy, err)
		}
	}
	if err := DB.Exec(`INSERT INTO chat_logs (created_at, name, status, auth_key_id)
		VALUES ("2026-10-29 00:00:00", "m", "success", 7)`).Error; err != nil {
		t.Fatalf("造种子行失败：%v", err)
	}

	// 真机上就是"升级镜像后重启"这一步
	restartModelAt(t, path)

	checkChatLogIndexes(t, DB)
	if n := countRowsWhere(t, "chat_logs", "1"); n != 1 {
		t.Fatalf("摘索引动了数据：行数 %d，want 1", n)
	}
}

// 退化不报错只变慢，用 EXPLAIN QUERY PLAN 钉住。
func TestChatLogHotPathQueryPlansUseCompositeIndexes(t *testing.T) {
	initModelAt(t, filepath.Join(t.TempDir(), "plan.db"))

	cases := []struct {
		name      string
		sql       string
		wantIndex string
	}{
		{"按模型下钻", `SELECT * FROM chat_logs WHERE name = 'gpt-4o' AND created_at >= '2026-01-01' ORDER BY created_at DESC`, "idx_chat_logs_name_created"},
		{"趋势与成功率", `SELECT * FROM chat_logs WHERE status = 'success' AND created_at >= '2026-01-01' ORDER BY created_at DESC`, "idx_chat_logs_status_created"},
		{"按 Key 下钻", `SELECT * FROM chat_logs WHERE auth_key_id = 1 AND created_at >= '2026-01-01' ORDER BY created_at DESC`, "idx_chat_logs_key_created"},
		// 分析取数的七个筛选维度，各自的下钻形状都要命中复合索引而非单列扫描
		{"按供应商下钻", `SELECT * FROM chat_logs WHERE provider_name = 'openai' AND created_at >= '2026-01-01' ORDER BY created_at DESC`, "idx_chat_logs_provider_name_created"},
		{"按上游模型下钻", `SELECT * FROM chat_logs WHERE provider_model = 'gpt-4o' AND created_at >= '2026-01-01' ORDER BY created_at DESC`, "idx_chat_logs_provider_model_created"},
		{"按 UA 下钻", `SELECT * FROM chat_logs WHERE user_agent = 'claude-cli/1.0' AND created_at >= '2026-01-01' ORDER BY created_at DESC`, "idx_chat_logs_ua_created"},
		// 单列等值命中复合前缀，是摘单列索引的依据
		{"纯单列等值", `SELECT * FROM chat_logs WHERE name = 'gpt-4o'`, "idx_chat_logs_name_created"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			joined := checkQueryIndex(t, tc.wantIndex, tc.sql)
			if strings.Contains(joined, "TEMP B-TREE") {
				t.Fatalf("出现了临时 B 树排序（说明索引只用来过滤、没提供顺序）：%s", joined)
			}
		})
	}
}

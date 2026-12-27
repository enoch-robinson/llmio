package service

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"testing"

	"github.com/atopos31/llmio/models"
)

func adminTokenLog(t *testing.T, gormLogs *bytes.Buffer, adminToken string) string {
	t.Helper()
	var buf bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	defer slog.SetDefault(previous)

	gormLogs.Reset()
	WarnIfAdminTokenRegisteredAsAuthKey(context.Background(), adminToken)
	output := buf.String()
	if adminToken != "" && strings.Contains(output, adminToken) {
		t.Fatal("startup check leaked admin token")
	}
	if gormLogs.Len() != 0 {
		t.Fatalf("startup check wrote GORM logs: %q", gormLogs.String())
	}
	return output
}

func TestWarnIfAdminTokenRegisteredAsAuthKey(t *testing.T) {
	t.Run("存在同值 AuthKey 时告警且不包含令牌", func(t *testing.T) {
		db, gormLogs := setupLoggedAuthDB(t)
		const adminToken = "startup-warning-secret-token"
		createTestAuthKey(t, db, "same-value", adminToken)

		output := adminTokenLog(t, gormLogs, adminToken)
		if !strings.Contains(output, "level=WARN") {
			t.Fatalf("expected WARN log, got %q", output)
		}
		if !strings.Contains(output, "AuthKey") {
			t.Fatalf("expected AuthKey mention in warning, got %q", output)
		}
	})

	t.Run("没有同值 AuthKey 时不告警", func(t *testing.T) {
		db, gormLogs := setupLoggedAuthDB(t)
		createTestAuthKey(t, db, "other", "other-key")
		if output := adminTokenLog(t, gormLogs, "admin-token-not-in-db"); output != "" {
			t.Fatalf("unexpected log output: %q", output)
		}
	})

	t.Run("检测失败只记录错误日志", func(t *testing.T) {
		db, gormLogs := setupLoggedAuthDB(t)
		if err := db.Migrator().DropTable(&models.AuthKey{}); err != nil {
			t.Fatalf("drop table: %v", err)
		}
		output := adminTokenLog(t, gormLogs, "startup-error-secret-token")
		if !strings.Contains(output, "level=ERROR") {
			t.Fatalf("expected ERROR log, got %q", output)
		}
	})

	t.Run("空管理令牌直接跳过", func(t *testing.T) {
		_, gormLogs := setupLoggedAuthDB(t)
		if output := adminTokenLog(t, gormLogs, ""); output != "" {
			t.Fatalf("unexpected log output: %q", output)
		}
	})
}

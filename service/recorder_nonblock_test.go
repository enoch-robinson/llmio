package service

import (
	"context"
	"database/sql"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/atopos31/llmio/consts"
	"github.com/atopos31/llmio/models"
)

func lockRecorderDB(t *testing.T, ctx context.Context) (*sql.DB, func()) {
	t.Helper()
	pool, err := models.DB.DB()
	requireNoError(t, err)
	conn, err := pool.Conn(ctx)
	requireNoError(t, err)
	t.Cleanup(func() { conn.Close() })
	_, err = conn.ExecContext(ctx, "BEGIN IMMEDIATE")
	requireNoError(t, err)
	release := sync.OnceFunc(func() {
		_, err := conn.ExecContext(context.Background(), "ROLLBACK")
		requireNoError(t, err)
	})
	t.Cleanup(release)
	return pool, release
}

// BalanceChat 的失败路径不能等日志落库。
func TestBalanceChatFailureDoesNotWaitOnDB(t *testing.T) {
	setupBalanceTestDB(t)
	ctx := t.Context()
	_, release := lockRecorderDB(t, ctx)
	primary, _ := newUpstream(t, http.StatusInternalServerError, `{"error":"boom"}`)
	backup, _ := newUpstream(t, http.StatusInternalServerError, `{"error":"boom"}`)
	returned := make(chan error, 1)
	go func() {
		_, _, _, _, err := runBalanceChat(t, balanceTestMeta(primary.URL, backup.URL))
		returned <- err
	}()
	select {
	case err := <-returned:
		if err == nil {
			t.Fatal("both upstream requests failed but BalanceChat returned success")
		}
	case <-time.After(300 * time.Millisecond):
		t.Fatal("BalanceChat 在写锁释放前没有返回：失败路径仍在等日志落库")
	}
	release()
	rows := waitChatLogs(t, "test-model", 3)
	for i, name := range []string{"primary-provider", "backup-provider", ""} {
		logEqual(t, "provider", rows[i].ProviderName, name)
		logEqual(t, "status", rows[i].Status, consts.StatusError)
	}
}

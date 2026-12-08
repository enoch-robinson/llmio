package service

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/atopos31/llmio/models"
)

// BalanceChat 的失败路径不能等日志落库。
//
// 旧实现把重试日志塞进一个通道，BalanceChat 返回前关闭通道并等写库协程结束；
// 写库协程每遇到 SQLITE_BUSY 要等满 busy_timeout（5s）再重试。于是"上游全挂"
// 这种最该快速失败的场景，反而被日志写锁拖成几十秒。
//
// 这里在另一个连接上持一把写锁，再触发全失败。用例只问一件事：BalanceChat
// 是否在锁释放前返回。它不应该等日志——日志是观测，不是请求的前置条件。
func TestBalanceChatFailureDoesNotWaitOnDB(t *testing.T) {
	setupBalanceTestDB(t)

	ctx := context.Background()
	sqlDB, err := models.DB.DB()
	if err != nil {
		t.Fatalf("拿 sql.DB: %v", err)
	}
	lockConn, err := sqlDB.Conn(ctx)
	if err != nil {
		t.Fatalf("拿锁连接: %v", err)
	}
	defer lockConn.Close()
	if _, err := lockConn.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
		t.Fatalf("持写锁: %v", err)
	}
	locked := true
	defer func() {
		if locked {
			_, _ = lockConn.ExecContext(ctx, "ROLLBACK")
		}
	}()

	primary, _ := newUpstream(t, http.StatusInternalServerError, `{"error":"boom"}`)
	backup, _ := newUpstream(t, http.StatusInternalServerError, `{"error":"boom"}`)

	returned := make(chan struct{})
	go func() {
		defer close(returned)
		_, _, _, _, _ = runBalanceChat(t, balanceTestMeta(primary.URL, backup.URL))
	}()

	select {
	case <-returned:
		// 期望：没等锁就先返回了。
	case <-time.After(300 * time.Millisecond):
		t.Fatal("BalanceChat 在写锁释放前没有返回：失败路径仍在等日志落库")
	}

	// 释放锁，让后台日志写入完成，避免测试结束时协程还拿着已关闭的库。
	_, _ = lockConn.ExecContext(ctx, "ROLLBACK")
	locked = false

	if err := FlushLogWriter(ctx); err != nil {
		t.Fatalf("等待日志落库: %v", err)
	}
}

package models

import (
	"context"

	"github.com/atopos31/llmio/consts"
	"gorm.io/gorm"
)

// ReconcileInterruptedLogs 把**历史版本**遗留的在途日志收尾。
//
// 当前版本不再往库里写 running 行：请求开始时只在内存登记（见 service/recorder.go），
// 结束时一次事务落终态。所以正常情况下这个函数扫到 0 行。
//
// 它保留是因为升级路径：从旧版本升上来的库里可能有 status=running 的历史行——那是
// "请求开始了、结束时的 UPDATE 没落库"。进程重启之后那些请求的 goroutine 已经不存在，
// 不可能再被更新；不清的话界面上它们会永远显示在途，用户看到"一直有请求在跑"的假象。
//
// 2026-10-17 线上就是这个形状：一次 COMMIT 撞锁失败之后连接带着未结束的事务回到
// 池子，整库的读写全部等满 busy_timeout 报 SQLITE_BUSY，结束时的 UPDATE 成片失败，
// 于是错的那批请求停在 running；直到进程重启（SQLite 用残留的 -journal 回滚）
// 才恢复。
//
// 只在**启动路径**调用：此刻进程里没有任何在途请求，判"历史行被中断"是确定的事实。
func ReconcileInterruptedLogs(ctx context.Context) (int, error) {
	return gorm.G[ChatLog](DB).
		Where("status = ?", consts.StatusRunning).
		Updates(ctx, ChatLog{
			Status: consts.StatusError,
			Error:  "服务重启：该请求在记录结束前被中断",
		})
}

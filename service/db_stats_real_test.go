package service

import (
	"context"
	"database/sql"
	"fmt"
	"sync"
	"testing"
	"time"
)

// 在已关库的明文副本（LLMIO_REAL_DB_COPY）上比较两种读法对真实 UPDATE 的阻塞。
// DELETE 模式下读者持有 SHARED 锁，扫描正文曾使写入等满 5 秒并返回 SQLITE_BUSY。
func TestDBStats_RealDatabaseStatsLatency(t *testing.T) {
	src := realDBForMigration(t)
	logEqual(t, "源库 journal_mode", journalMode(t, src), "delete")
	work := copyForMigration(t, src)
	writer := openSQL(t, work)
	defer writer.Close()
	_, err := writer.Exec(`PRAGMA busy_timeout = 5000`)
	requireNoError(t, err)
	reader := openSQL(t, work)
	defer reader.Close()
	table, id := realWriteTarget(t, reader)
	logEqual(t, "明文读写对照需要 chat_ios 行", table, "chat_ios")
	lightQ := `SELECT count(*) FROM chat_ios WHERE deleted_at IS NULL AND ` + plaintextFilter
	t.Logf("副本 %s，写目标 %s.id=%d", humanBytesReal(fileSizeOf(t, work)), table, id)

	measure := func(query string, n int) {
		var ok int
		start := time.Now()
		for range n {
			var value int64
			if reader.QueryRow(query).Scan(&value) == nil {
				ok++
			}
		}
		logEqual(t, "单独读取成功次数", ok, n)
		t.Logf("读取 %d 次，平均 %s：%s", n, time.Since(start)/time.Duration(n), query)
	}
	measure(walHeavyQ, 3)
	measure(lightQ, 20)

	// 先刷掉刚复制工作库时的脏页，空载、读正文、只读类型使用相同的写入节奏。
	run := func(d time.Duration, read func(context.Context)) writeWindow {
		return runWriter(t, writer, table, id, d, read)
	}
	t.Logf("热身：%s", run(3*time.Second, nil).stall())
	t.Logf("空载：%s", run(2*time.Second, nil).stall())
	underRead := func(query string, n int) writeWindow {
		return run(30*time.Second, func(ctx context.Context) {
			for range n {
				if ctx.Err() != nil {
					return
				}
				if _, err := reader.Exec(query); err != nil {
					t.Logf("并发读失败：%v", err)
				}
			}
		})
	}
	heavy := underRead(walHeavyQ, 3)
	light := underRead(lightQ, 200)
	t.Logf("读取正文：%s；只读类型：%s", heavy.stall(), light.stall())
	if light.failed > 0 || light.worstAll >= sqliteBusyTimeout {
		t.Fatalf("只读类型时写入失败或等满 busy_timeout：%s", light.stall())
	}
	if heavy.worstAll < 10*max(light.worstAll, time.Millisecond) {
		t.Fatalf("最长写等待差距不到十倍：读正文 %s，只读类型 %s", heavy.worstAll, light.worstAll)
	}
}

const sqliteBusyTimeout = 5 * time.Second

type writeWindow struct {
	count, failed int
	worstAll      time.Duration // 含失败请求的等待时间
}

func (w writeWindow) stall() string {
	return fmt.Sprintf("成功 %d 次，失败 %d 次，最长等待 %s", w.count, w.failed, w.worstAll.Round(time.Millisecond))
}

// table 只取自 realWriteTarget 的固定表名。读任务结束或窗口到期即停止发起新写入，
// 等待已发出的写入返回，保留跨过窗口末尾的锁等待。
func runWriter(t *testing.T, db *sql.DB, table string, id uint, d time.Duration, read func(context.Context)) writeWindow {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), d)
	defer cancel()
	var wg sync.WaitGroup
	if read != nil {
		wg.Go(func() {
			defer cancel()
			read(ctx)
		})
	}
	var win writeWindow
	stmt := `UPDATE ` + table + ` SET updated_at = ? WHERE id = ?`
	for ctx.Err() == nil {
		start := time.Now()
		result, err := db.Exec(stmt, start.Format(time.RFC3339Nano), id)
		win.worstAll = max(win.worstAll, time.Since(start))
		if err != nil {
			win.failed++
		} else if n, err := result.RowsAffected(); err != nil || n != 1 {
			t.Errorf("写入 %s.id=%d 影响 %d 行：%v", table, id, n, err)
			cancel()
		} else {
			win.count++
		}
		select {
		case <-ctx.Done():
		case <-time.After(50 * time.Millisecond):
		}
	}
	wg.Wait()
	if win.count+win.failed == 0 {
		t.Fatal("窗口内没有实际写入")
	}
	return win
}

func openSQL(t *testing.T, path string) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	requireNoError(t, err)
	db.SetMaxOpenConns(1)
	return db
}

func journalMode(t *testing.T, path string) string {
	t.Helper()
	db := openSQL(t, path)
	defer db.Close()
	var mode string
	requireNoError(t, db.QueryRow(`PRAGMA journal_mode`).Scan(&mode))
	return mode
}

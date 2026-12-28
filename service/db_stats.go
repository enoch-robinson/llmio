package service

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/atopos31/llmio/models"
	"github.com/atopos31/llmio/pkg/sqlitex"
)

// 维护期间界面每两秒轮询，整份统计一起缓存。迁移水位另从 Config 实时读取。
const (
	dbStatsTTL       = 5 * time.Second
	dbStatsMaxStale  = time.Minute
	dbStatsAttempts  = 3
	dbStatsRetryGap  = 250 * time.Millisecond
	dbStatsStmtLimit = 6 * time.Second
)

// SQLite 的错误码（`sqlite3.SQLITE_BUSY`/`SQLITE_LOCKED`）。
//
// 不引 `modernc.org/sqlite/lib` 就为了两个常数：它是间接依赖，而这个文件
// 只需要这两个数。驱动自己的 `Error.Code()` 返回的就是这两个值。
const (
	sqliteBusy   = 5
	sqliteLocked = 6
)

// DBStats 是状态页要的"库的现状"。
//
// 字段全部非空——**整体**可能是 nil（一次都没量到），但不给"半真半假"的一组数：
// `auto_vacuum=0` 与 `freelist_count=0` 都是有确切含义的值（前者意味着文件永不
// 缩小，界面据此画橙色警告线），拿 0 去表示"不知道"会把警告画错。
type DBStats struct {
	Path      string `json:"path"`
	FileSize  int64  `json:"file_size"`
	PageSize  int64  `json:"page_size"`
	PageCount int64  `json:"page_count"`
	Freelist  int64  `json:"freelist_count"`
	// 库所在卷的空闲字节数，用于 VACUUM 空间预检。
	DiskFree   int64 `json:"disk_free_bytes"`
	AutoVacuum int64 `json:"auto_vacuum"`
	Rows       int64 `json:"rows"`
	// 三列取并集，输入已成帧、响应仍是明文的行会同时计入两项。
	PendingRows int64 `json:"pending_rows"`
	FramedRows  int64 `json:"framed_rows"`
	BlockRows   int64 `json:"block_rows"`
	GroupRows   int64 `json:"block_group_rows"`
	GroupBytes  int64 `json:"block_group_bytes"`
	StatsAt     int64 `json:"stats_at"` // 采样时刻，Unix 毫秒。
	Stale       bool  `json:"stale"`    // 刷新中、读取失败或重整时回退到旧值。
}

type dbStatsSnapshot struct {
	stats DBStats
	at    time.Time
}

var dbStatsCache atomic.Pointer[dbStatsSnapshot]
var dbStatsMu sync.Mutex // 只允许一个请求刷新；其他请求直接读快照。

// ReadDBStats 返回库的现状。**它不返回错误**：量不到就返回 nil，
// 让调用方把整块画成"量不到"，而不是把 500 甩给一个只是想知道进度的人。
func ReadDBStats(ctx context.Context) *DBStats {
	if !dbStatsMu.TryLock() {
		return cachedDBStats()
	}
	defer dbStatsMu.Unlock()
	if s := cachedDBStats(); s != nil && !s.Stale {
		return s
	}

	// 真读用一个**脱离请求的 ctx**：前端关掉标签页会取消请求 ctx，而这次读
	// 的结果是要进缓存的，给下一个来的人用。被取消的读没资格污染缓存。
	readCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), dbStatsStmtLimit)
	defer cancel()

	stats, err := readDBStatsWithRetry(readCtx)
	if err != nil {
		slog.Warn("db stats: 量库现状失败", "error", err)
		return cachedDBStats()
	}
	now := time.Now()
	stats.StatsAt = now.UnixMilli()
	dbStatsCache.Store(&dbStatsSnapshot{stats: *stats, at: now})
	return stats
}

// 时间与数值一起发布；读者只修改自己的副本，换库或超龄后一律不复用。
func cachedDBStats() *DBStats {
	snapshot := dbStatsCache.Load()
	if snapshot == nil || snapshot.stats.Path != models.DBPath {
		return nil
	}
	age := time.Since(snapshot.at)
	if age > dbStatsMaxStale {
		return nil
	}
	stats := snapshot.stats
	stats.Stale = age > dbStatsTTL
	return &stats
}

// DBFileSize 只量库占用的字节数，**不碰数据库**。
//
// 「开始迁移」那条路只需要它：原先它调用了整条 stats，于是"迁移能不能开始"
// 被一次撞锁的读给卡住了。文件大小是个 os.Stat，没有锁可言。
//
// WAL 下必须把 `-wal` 一起算进去：主库文件只装**已 checkpoint** 的页，
// 刚提交还没落进主库的那部分在 `-wal` 里。只量主库会低估占用，而且会让
// VerifyBackup 把一个"拷主库、丢了未 checkpoint 页"的半截备份判成可用。
// `-shm` 不算：它只是索引，不是库的内容。
func DBFileSize() (int64, error) {
	if models.DBPath == "" {
		return 0, os.ErrNotExist
	}
	info, err := os.Stat(models.DBPath)
	if err != nil {
		return 0, err
	}
	size := info.Size()
	if models.WALEnabled() {
		// 文件可能不存在（刚 VACUUM 完、或还一次都没写过）；不存在就是 0，不是错。
		if wal, err := os.Stat(models.DBPath + "-wal"); err == nil {
			size += wal.Size()
		}
	}
	return size, nil
}

func readDBStatsWithRetry(ctx context.Context) (*DBStats, error) {
	var last error
	for attempt := 0; attempt < dbStatsAttempts; attempt++ {
		if attempt > 0 {
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(dbStatsRetryGap):
			}
		}
		stats, err := readDBStatsOnce(ctx)
		if err == nil {
			return stats, nil
		}
		last = err
		// 不是撞锁就别重试了：重试解决不了语法错、表不存在这类问题。
		if !IsBusyErr(err) {
			return nil, err
		}
	}
	return nil, last
}

// IsBusyErr 判"这一句是不是撞上别人的写锁了"。
//
// 两手准备：驱动的 `*Error` 带错误码，先看码；码认不出来（错误被包装过、
// 或换过驱动）就退回看文本。文本兜底不是偷懒——真机上报出来的原话就是
// `database is locked (5) (SQLITE_BUSY)`，而它一旦认不出，后果是"不重试"
// 而不是"重试错了"，退化方向是安全的。
//
// 导出是给 handler 用的：状态接口在这条错上有一条退路（拿上一次的数顶一顶），
// 判据必须与这里的重试判据**同一套**——分头写迟早会漂。
func IsBusyErr(err error) bool {
	var coder interface{ Code() int }
	if errors.As(err, &coder) {
		if code := coder.Code() & 255; code == sqliteBusy || code == sqliteLocked {
			return true
		}
	}
	msg := err.Error()
	return strings.Contains(msg, "SQLITE_BUSY") || strings.Contains(msg, "database is locked")
}

func readDBStatsOnce(ctx context.Context) (*DBStats, error) {
	stats := &DBStats{Path: models.DBPath}

	if size, err := DBFileSize(); err == nil {
		stats.FileSize = size
	}

	// 空闲磁盘：一次 statfs，比上面任何一句 SQL 都便宜，所以和它们一样每轮真读。
	// 量不到就留 0——**界面据此判"重整够不够"，0 的含义是"不够/不知道"，
	// 那个方向的错是"按钮禁用"，而不是"点了才发现"**。反过来把量不到当成
	// "空间充足"才会让人白点一次，还可能在写盘中途满盘。
	if free, err := diskFree(filepath.Dir(models.DBPath)); err == nil {
		stats.DiskFree = free
	}

	for _, q := range []struct {
		sql string
		dst *int64
	}{
		{`PRAGMA page_size`, &stats.PageSize},
		{`PRAGMA page_count`, &stats.PageCount},
		{`PRAGMA freelist_count`, &stats.Freelist},
		{`PRAGMA auto_vacuum`, &stats.AutoVacuum},
	} {
		if err := models.DB.WithContext(ctx).Raw(q.sql).Row().Scan(q.dst); err != nil {
			return nil, err
		}
	}

	// 与迁移共用 typeof 判据，只读记录头。DELETE 模式下扫描正文曾阻塞写入
	// 4.24 秒；磁盘用量由 DBFileSize 提供，禁止在这里按正文长度聚合。
	rowQ := fmt.Sprintf(`
		SELECT count(*),
		       COALESCE(sum(CASE WHEN %s THEN 1 ELSE 0 END), 0),
		       COALESCE(sum(CASE WHEN %s THEN 1 ELSE 0 END), 0)
		FROM chat_ios WHERE deleted_at IS NULL`, plaintextFilter, framedFilter)
	if err := models.DB.WithContext(ctx).Raw(rowQ).
		Row().Scan(&stats.Rows, &stats.PendingRows, &stats.FramedRows); err != nil {
		return nil, err
	}

	if err := models.DB.WithContext(ctx).Raw(`SELECT count(*) FROM blocks`).
		Row().Scan(&stats.BlockRows); err != nil {
		return nil, err
	}
	if err := models.DB.WithContext(ctx).Raw(
		`SELECT count(*), COALESCE(sum(length(data)), 0) FROM block_groups`).
		Row().Scan(&stats.GroupRows, &stats.GroupBytes); err != nil {
		return nil, err
	}
	return stats, nil
}

// SQLiteStatus is sampled on the management path only. Do not run
// wal_checkpoint(PASSIVE) here: even PASSIVE would perform actual writes.
type SQLiteStatus struct {
	sqlitex.WriteStats
	Journal         string `json:"journal"`
	WALBytes        int64  `json:"wal_bytes"`
	AutoCheckpoint  int    `json:"auto_checkpoint_pages"`
	Connections     int    `json:"connections"`
	PoolWaits       int64  `json:"pool_waits"`
	BillingQueue    int    `json:"billing_queue"`
	AuditQueue      int    `json:"audit_queue"`
	BillingFailures uint64 `json:"billing_failures"`
	AuditLost       uint64 `json:"audit_lost"`
	BillingRetries  uint64 `json:"billing_retries"`
	AuditRetries    uint64 `json:"audit_retries"`
}

func ReadSQLiteStatus() SQLiteStatus {
	out := SQLiteStatus{Journal: models.JournalMode, BillingQueue: len(theLogWriter.ch), AuditQueue: len(theLogWriter.audits), BillingFailures: LogWriteFailures(), AuditLost: AuditLost(), BillingRetries: billingRetries.Load(), AuditRetries: auditRetries.Load()}
	if models.WALEnabled() {
		out.AutoCheckpoint = models.WALAutoCheckpoint
		if info, err := os.Stat(models.DBPath + "-wal"); err == nil {
			out.WALBytes = info.Size()
		}
	}
	if models.DB != nil {
		if pool, err := models.DB.DB(); err == nil {
			out.WriteStats = sqlitex.Stats(pool)
			st := pool.Stats()
			out.Connections = st.InUse
			out.PoolWaits = st.WaitCount
		}
	}
	return out
}

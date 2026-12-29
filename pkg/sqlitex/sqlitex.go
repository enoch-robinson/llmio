// Package sqlitex 在 glebarez/sqlite 之上补一条 database/sql 不会替你做的事：
// **事务结束后保证连接是干净的**。
//
// 为什么需要它（这是线上整库锁死的直接原因）：
//
//   - SQLite 的回滚日志模式（journal_mode=delete）下，COMMIT 需要 EXCLUSIVE 锁；
//     只要有别的连接持着 SHARED（一次普通查询就算），它就得等，等不到
//     busy_timeout 就返回 SQLITE_BUSY。**而 SQLite 的语义是：COMMIT 返回 BUSY 时
//     事务并没有结束，仍然活着**（可以重试 COMMIT 或 ROLLBACK）。
//   - Go 的 database/sql 在 Tx.Commit 出错时只做一件事：把连接放回池子。
//     它既不会调用 driver.Tx.Rollback，也不会因为 BUSY 丢弃连接
//     （见 GOROOT/src/database/sql/sql.go 的 Tx.Commit → tx.close(err) →
//     putConn(err)：只有 err == driver.ErrBadConn 才会 Close，其余一律回池）。
//   - 于是那条连接带着一个**没结束的写事务**回到空闲池：RESERVED/PENDING 锁永远
//     不放。之后所有读都等满 busy_timeout 报 SQLITE_BUSY，所有写在拿锁时失败，
//     在这条连接上 Begin 直接报 "cannot start a transaction within a transaction
//     (1)"——整库死锁，直到进程重启（重启时 SQLite 用残留的 -journal 回滚）。
//
// 连接保护有两步：
//  1. COMMIT 失败时**自己把事务回滚掉**（先驱动 Rollback，再退回 SQL ROLLBACK）。
//  2. 回滚不掉时返回 driver.ErrBadConn，让 database/sql 丢弃这条连接（进程内关闭
//     文件描述符、释放 fcntl 锁）——宁可换一条新连接，也不把脏连接放回池子。
//
// Open 还会按连接池协调写入，见 models.OpenSQLite；Register 只启用连接保护。
package sqlitex

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"strings"
	"sync"
	"time"

	gsqlite "github.com/glebarez/go-sqlite"
)

// DriverName 是受保护驱动的注册名。
//
// 与 glebarez 自带的 "sqlite" 并存：测试与迁移脚本里直接用 "sqlite" 仍然可用，
// 只有服务自己的连接池走这一条。
const DriverName = "sqlite-guarded"

var registerOnce sync.Once

// Register 注册受保护驱动。可重复调用。
func Register() {
	registerOnce.Do(func() {
		sql.Register(DriverName, &guardedDriver{base: &gsqlite.Driver{}})
	})
}

type guardedDriver struct {
	base   driver.Driver
	writes *scheduler
}

func (d *guardedDriver) Open(name string) (driver.Conn, error) {
	conn, err := d.base.Open(name)
	if err != nil {
		return nil, err
	}
	return &guardedConn{Conn: conn, writes: d.writes, ready: make(chan struct{}, 1)}, nil
}

// guardedConn 在 Begin/BeginTx 处协调写事务，其余能力透传。
//
// 必须显式转发 database/sql 认的那几个可选接口：不转发的话，ExecContext /
// QueryContext 会退化成"每条语句 Prepare 一次"，连接池也会失去 Ping/ResetSession
// 这些语义。driver.ErrSkip 是这些接口约定的"我没实现，你退回去走通用路径"。
type guardedConn struct {
	driver.Conn
	writes *scheduler
	ready  chan struct{}
}

func (c *guardedConn) Begin() (driver.Tx, error) {
	return c.BeginTx(context.Background(), driver.TxOptions{})
}

func (c *guardedConn) BeginTx(ctx context.Context, opts driver.TxOptions) (driver.Tx, error) {
	var w *scheduler
	var queued, started time.Time
	if !opts.ReadOnly && c.writes != nil {
		w = c.writes
		queued = time.Now()
		if err := w.acquire(ctx, c.ready); err != nil {
			return nil, err
		}
	}
	var tx driver.Tx
	var err error
	if b, ok := c.Conn.(driver.ConnBeginTx); ok {
		p, _ := ctx.Value(priorityKey{}).(priority)
		if w != nil && p == interactive && ctx.Done() != nil {
			tx, err = c.beginInteractive(ctx, b, opts)
		} else {
			tx, err = b.BeginTx(ctx, opts)
		}
	} else {
		tx, err = c.Conn.Begin()
	}
	if err != nil {
		if w != nil {
			w.finish(queued, started, err)
		}
		return nil, err
	}
	if w != nil {
		started = time.Now()
	}
	return &guardedTx{Tx: tx, conn: c.Conn, writes: w, queued: queued, started: started}, nil
}

func (c *guardedConn) PrepareContext(ctx context.Context, query string) (driver.Stmt, error) {
	if p, ok := c.Conn.(driver.ConnPrepareContext); ok {
		return p.PrepareContext(ctx, query)
	}
	return c.Conn.Prepare(query)
}

func (c *guardedConn) ExecContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	if e, ok := c.Conn.(driver.ExecerContext); ok {
		return e.ExecContext(ctx, query, args)
	}
	return nil, driver.ErrSkip
}

func (c *guardedConn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	if q, ok := c.Conn.(driver.QueryerContext); ok {
		return q.QueryContext(ctx, query, args)
	}
	return nil, driver.ErrSkip
}

func (c *guardedConn) Ping(ctx context.Context) error {
	if p, ok := c.Conn.(driver.Pinger); ok {
		return p.Ping(ctx)
	}
	return nil
}

func (c *guardedConn) ResetSession(ctx context.Context) error {
	if r, ok := c.Conn.(driver.SessionResetter); ok {
		return r.ResetSession(ctx)
	}
	return nil
}

func (c *guardedConn) IsValid() bool {
	if v, ok := c.Conn.(driver.Validator); ok {
		return v.IsValid()
	}
	return true
}

func (c *guardedConn) CheckNamedValue(nv *driver.NamedValue) error {
	if ck, ok := c.Conn.(driver.NamedValueChecker); ok {
		return ck.CheckNamedValue(nv)
	}
	return driver.ErrSkip
}

// guardedTx 在事务失败后负责把连接恢复成"没有未结束事务"的状态。
type guardedTx struct {
	driver.Tx
	conn            driver.Conn
	writes          *scheduler
	queued, started time.Time
}

type rolledBackCommitBusy struct{ error }

func (e rolledBackCommitBusy) Unwrap() error { return e.error }

func IsRolledBackCommitBusy(err error) bool {
	_, ok := err.(rolledBackCommitBusy)
	return ok
}

// Commit 提交事务。失败时事务仍可能开着，必须收尾后才能把连接交还池子。
func (t *guardedTx) Commit() (err error) {
	if t.writes != nil {
		defer func() { t.writes.finish(t.queued, t.started, err) }()
	}
	if err = t.Tx.Commit(); err == nil {
		return nil
	}
	if rollbackErr := t.abort(); rollbackErr != nil {
		if isNoActiveTx(rollbackErr) {
			return err
		}
		return driver.ErrBadConn
	}
	const sqliteBusy = 5
	if cause, ok := err.(*gsqlite.Error); ok && cause.Code()&255 == sqliteBusy {
		return rolledBackCommitBusy{cause}
	}
	return err
}

// Rollback 回滚事务。驱动回滚失败时同样兜底，保证连接不会带着事务回池。
func (t *guardedTx) Rollback() (err error) {
	if t.writes != nil {
		defer func() { t.writes.finish(t.queued, t.started, err) }()
	}
	if t.Tx.Rollback() != nil && !isNoActiveTx(t.abort()) {
		return driver.ErrBadConn
	}
	return nil
}

func (t *guardedTx) abort() error {
	if err := t.Tx.Rollback(); isNoActiveTx(err) {
		return err
	}
	return t.execRollback()
}

func (t *guardedTx) execRollback() error {
	const stmt = "ROLLBACK"
	if ex, ok := t.conn.(driver.ExecerContext); ok {
		_, err := ex.ExecContext(context.Background(), stmt, nil)
		return err
	}
	if ex, ok := t.conn.(driver.Execer); ok {
		_, err := ex.Exec(stmt, nil)
		return err
	}
	return errors.New("sqlitex: 连接不支持直接执行 ROLLBACK")
}

// 没有活动事务只说明连接可复用，不能证明事务已回滚。
func isNoActiveTx(err error) bool {
	if err == nil {
		return true
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "no transaction is active") ||
		strings.Contains(msg, "cannot rollback - no transaction")
}

package sqlitex

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func checkSQL(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func openPool(t *testing.T, name, dsn string) *sql.DB {
	t.Helper()
	db, err := sql.Open(name, dsn)
	checkSQL(t, err)
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { db.Close() })
	return db
}

func begin(t *testing.T, db *sql.DB) *sql.Tx {
	t.Helper()
	tx, err := db.Begin()
	checkSQL(t, err)
	return tx
}

func execSQL(t *testing.T, db interface {
	Exec(string, ...any) (sql.Result, error)
}, stmt string) {
	t.Helper()
	_, err := db.Exec(stmt)
	checkSQL(t, err)
}

// 同一写连接上复现 COMMIT 等不到读者释放 SHARED 锁的故障。
// 另开连接池验证 PENDING 锁已释放，避免只看到写者自己的事务状态。
func TestCommitBusy(t *testing.T) {
	Register()
	for _, name := range []string{"sqlite", DriverName} {
		t.Run(name, func(t *testing.T) {
			dsn := filepath.Join(t.TempDir(), "busy.db") + "?_pragma=busy_timeout(5)&_pragma=journal_mode(delete)"
			writer := openPool(t, name, dsn)
			reader := openPool(t, "sqlite", dsn)
			execSQL(t, writer, "CREATE TABLE t (v TEXT NOT NULL)")
			read := begin(t, reader)
			defer read.Rollback()
			var count int
			checkSQL(t, read.QueryRow("SELECT count(*) FROM t").Scan(&count))

			tx := begin(t, writer)
			execSQL(t, tx, "INSERT INTO t VALUES ('uncommitted')")
			err := tx.Commit()
			if err == nil || errors.Is(err, driver.ErrBadConn) ||
				!strings.Contains(err.Error(), "SQLITE_BUSY") && !strings.Contains(err.Error(), "database is locked") {
				t.Fatalf("Commit = %v, want original busy error", err)
			}
			if IsRolledBackCommitBusy(err) != (name == DriverName) {
				t.Fatalf("unexpected retry decision for %s: %v", name, err)
			}
			if name == "sqlite" {
				for _, fallback := range []error{nil, errors.New("no transaction is active")} {
					conn := &failingConn{&failingDriver{txErr: err, sqlErr: fallback}}
					got := (&guardedTx{Tx: conn, conn: conn}).Commit()
					if !errors.Is(got, err) || IsRolledBackCommitBusy(got) != (fallback == nil) {
						t.Fatalf("ROLLBACK = %v, unexpected commit result: %v", fallback, got)
					}
				}
				checkSQL(t, read.Rollback())
				_, err := writer.Begin()
				if err == nil || !strings.Contains(err.Error(), "cannot start a transaction within a transaction") {
					t.Fatalf("stock driver did not reproduce leaked transaction: %v", err)
				}
				return
			}

			const hangBound = 1500 * time.Millisecond
			clean := openPool(t, DriverName, dsn)
			start := time.Now()
			checkSQL(t, clean.QueryRow("SELECT count(*) FROM t").Scan(&count))
			if took := time.Since(start); count != 0 || took > hangBound {
				t.Fatalf("independent read: count=%d elapsed=%s", count, took)
			}
			checkSQL(t, read.Rollback())
			start = time.Now()
			execSQL(t, clean, "INSERT INTO t VALUES ('clean')")
			if took := time.Since(start); took > hangBound {
				t.Fatalf("independent insert took %s", took)
			}
			for range 3 {
				tx := begin(t, writer)
				execSQL(t, tx, "INSERT INTO t VALUES ('retry')")
				checkSQL(t, tx.Commit())
			}
			checkSQL(t, clean.QueryRow("SELECT count(*) FROM t").Scan(&count))
			if count != 4 {
				t.Fatalf("got %d rows, want clean insert and three retries", count)
			}
		})
	}
}

var driverSeq atomic.Int64

type failingDriver struct {
	opens, closes atomic.Int32
	txErr, sqlErr error
}

func (d *failingDriver) Open(string) (driver.Conn, error) {
	d.opens.Add(1)
	return &failingConn{d}, nil
}

type failingConn struct{ *failingDriver }

func (c *failingConn) Prepare(string) (driver.Stmt, error) { return nil, driver.ErrSkip }
func (c *failingConn) Begin() (driver.Tx, error)           { return c, nil }
func (c *failingConn) Commit() error                       { return c.txErr }
func (c *failingConn) Rollback() error                     { return c.txErr }
func (c *failingConn) Close() error {
	c.closes.Add(1)
	return nil
}

func (c *failingConn) ExecContext(_ context.Context, stmt string, _ []driver.NamedValue) (driver.Result, error) {
	if stmt != "ROLLBACK" {
		return nil, fmt.Errorf("unexpected SQL: %s", stmt)
	}
	return nil, c.sqlErr
}

// 让 database/sql 实际归还或丢弃连接，再用 Ping 确认是否复用。
func TestRollbackFallback(t *testing.T) {
	busy := errors.New("database is locked (5) (SQLITE_BUSY)")
	ended := errors.New("SQL logic error: cannot rollback - no transaction is active (1)")
	for _, tc := range []struct {
		name                string
		finish              func(*sql.Tx) error
		txErr, sqlErr, want error
	}{
		{"commit/discard", (*sql.Tx).Commit, busy, busy, driver.ErrBadConn},
		{"commit/reuse", (*sql.Tx).Commit, busy, nil, busy},
		{"commit/ended", (*sql.Tx).Commit, ended, ended, ended},
		{"rollback/discard", (*sql.Tx).Rollback, busy, busy, driver.ErrBadConn},
		{"rollback/reuse", (*sql.Tx).Rollback, busy, nil, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := &failingDriver{txErr: tc.txErr, sqlErr: tc.sqlErr}
			name := fmt.Sprintf("failed-tx-%d", driverSeq.Add(1))
			sql.Register(name, &guardedDriver{base: d})
			db := openPool(t, name, ":memory:")
			var discard int32
			if tc.want == driver.ErrBadConn {
				discard = 1
			}
			if err := tc.finish(begin(t, db)); err != tc.want {
				t.Fatalf("got %v, want %v", err, tc.want)
			}
			checkPool := func(want int32) {
				t.Helper()
				if opens, closes := d.opens.Load(), d.closes.Load(); opens != want || closes != discard {
					t.Fatalf("opened/closed %d/%d, want %d/%d", opens, closes, want, discard)
				}
			}
			checkPool(1)
			checkSQL(t, db.Ping())
			checkPool(1 + discard)
		})
	}
}

func TestConnForwarding(t *testing.T) {
	Register()
	db := openPool(t, DriverName, filepath.Join(t.TempDir(), "forward.db"))
	checkSQL(t, db.Ping())
	execSQL(t, db, "CREATE TABLE f (v TEXT)")
	stmt, err := db.Prepare("INSERT INTO f VALUES (?)")
	checkSQL(t, err)
	_, err = stmt.Exec("prepared")
	checkSQL(t, err)
	checkSQL(t, stmt.Close())

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	read, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	checkSQL(t, err)
	var got string
	checkSQL(t, read.QueryRowContext(ctx, "SELECT v FROM f").Scan(&got))
	checkSQL(t, read.Commit())
	if got != "prepared" {
		t.Fatalf("got %q, want prepared", got)
	}
	tx := begin(t, db)
	execSQL(t, tx, "INSERT INTO f VALUES ('rolled-back')")
	checkSQL(t, tx.Rollback())
	var count int
	checkSQL(t, db.QueryRow("SELECT count(*) FROM f").Scan(&count))
	if count != 1 {
		t.Fatalf("got %d rows after rollback, want 1", count)
	}
}

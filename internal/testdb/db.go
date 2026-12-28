// Package testdb owns SQLite pools used by tests. Callers own domain cleanup
// (draining writers, invalidating caches) and register it after installing the DB.
package testdb

import (
	"context"
	"database/sql"
	"testing"

	"github.com/atopos31/llmio/models"
	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
)

// Disposable 只用于不检查断电耐久性的临时文件。保留回滚日志、锁和真实提交。
const Disposable = "?_pragma=synchronous(OFF)"

// BeginObserver sees real BEGIN IMMEDIATE failures before GORM can run a
// create callback, including transactions opened explicitly by the writer.
type BeginObserver struct {
	*sql.DB
	OnError func(error)
}

func (p BeginObserver) GetDBConn() (*sql.DB, error) { return p.DB, nil }

func (p BeginObserver) BeginTx(ctx context.Context, opts *sql.TxOptions) (*sql.Tx, error) {
	tx, err := p.DB.BeginTx(ctx, opts)
	if err != nil {
		p.OnError(err)
	}
	return tx, err
}

func Open(t testing.TB, dsn string, options ...gorm.Option) *gorm.DB {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(dsn), options...)
	return own(t, db, err)
}

// Guarded uses the production transaction guard and writer scheduler.
func Guarded(t testing.TB, dsn string) *gorm.DB {
	t.Helper()
	db, err := models.OpenSQLite(dsn, false)
	return own(t, db, err)
}

func own(t testing.TB, db *gorm.DB, err error) *gorm.DB {
	t.Helper()
	if err != nil {
		t.Fatalf("open SQLite: %v", err)
	}
	t.Cleanup(func() { Close(t, db) })
	return db
}

func Close(t testing.TB, db *gorm.DB) {
	t.Helper()
	pool, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	if err := pool.Close(); err != nil {
		t.Fatalf("close SQLite: %v", err)
	}
}

func SaveGlobals() func() {
	db, path := models.DB, models.DBPath
	mode, checkpoint := models.JournalMode, models.WALAutoCheckpoint
	return func() {
		models.DB, models.DBPath = db, path
		models.JournalMode, models.WALAutoCheckpoint = mode, checkpoint
	}
}

// Use installs a migrated DB for a non-parallel test. It never calls models.Init.
func Use(t testing.TB, db *gorm.DB, tables ...any) {
	t.Helper()
	if err := db.AutoMigrate(tables...); err != nil {
		t.Fatalf("migrate SQLite: %v", err)
	}
	t.Cleanup(SaveGlobals())
	models.DB = db
}

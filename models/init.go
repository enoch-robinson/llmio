package models

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/atopos31/llmio/consts"
	"github.com/atopos31/llmio/pkg/env"
	"github.com/atopos31/llmio/pkg/sqlitex"
	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

const WALEnv = "DB_WAL"

var (
	DB                *gorm.DB
	DBPath            string
	JournalMode       string
	WALAutoCheckpoint int
)

// WAL 持久化在文件头，撤掉开关也不会自动恢复 DELETE。
func WALEnabled() bool { return JournalMode == "wal" }

// OpenSQLite 创建独立连接池，使用生产环境的写入调度和 COMMIT 失败回滚保护。
func OpenSQLite(path string, wal bool) (*gorm.DB, error) {
	pool := sqlitex.Open(sqliteDSN(path, wal))
	db, err := gorm.Open(sqlite.Dialector{Conn: pool}, &gorm.Config{Logger: newGormLogger()})
	if err != nil {
		pool.Close()
		return nil, err
	}
	return db, nil
}

func Init(ctx context.Context, path string) {
	requireInit(os.MkdirAll(filepath.Dir(path), 0o755))
	// WAL 的 DSN 会在连接时写文件头，须在校验通过后才能启用。
	db, err := OpenSQLite(path, false)
	requireInit(err)
	pool, err := db.DB()
	requireInit(err)
	err = prepareSchema(db.WithContext(ctx))
	wal := env.GetWithDefault(WALEnv, false)
	if err != nil || wal {
		closeErr := pool.Close()
		requireInit(err)
		requireInit(closeErr)
		db, err = OpenSQLite(path, true)
		requireInit(err)
	}
	DB, DBPath = db, path
	// 块组 ID 仅在单个库内唯一。
	blockStore.Reset()
	JournalMode = readJournalMode(db)
	WALAutoCheckpoint = 0
	if WALEnabled() {
		if err := db.Raw("PRAGMA wal_autocheckpoint").Row().Scan(&WALAutoCheckpoint); err != nil {
			slog.Warn("sqlite: read autocheckpoint threshold", "error", err)
		}
	} else if wal {
		slog.Warn("sqlite: DB_WAL 已开启但库没进 WAL，按现状继续", "journal_mode", JournalMode)
	}
	requireInit(EnsureConfigIfMissing(ctx, KeyLogCleanupPolicy, LogCleanupPolicy{RetentionDays: 30}))
	requireInit(EnsureConfigIfMissing(ctx, KeyModelAutofillPolicy, ModelAutofillPolicy{
		Enabled: true,
		Sources: consts.ModelMetaDefaultSources,
	}))
}

// 订阅凭据表只在启用订阅时创建；已有的表与主库一起校验。
type ChatGPTCredential struct {
	ID      uint `gorm:"primaryKey"`
	Version uint64
	Sealed  []byte
}

func (ChatGPTCredential) TableName() string { return "chatgpt_credentials" }

func prepareSchema(db *gorm.DB) error {
	tables := []any{
		&Provider{}, &PrivacyRevision{}, &PrivacyEvent{}, &Model{}, &ModelWithProvider{},
		&ChatLog{}, &ChatIO{}, &Config{}, &AuthKey{}, &LogCleanupRecord{}, &Block{}, &BlockGroup{},
	}
	var empty, credentials bool
	if err := db.Raw(`SELECT count(*) = 0, count(*) FILTER (WHERE name = 'chatgpt_credentials' COLLATE NOCASE) > 0
		FROM sqlite_schema WHERE name NOT GLOB 'sqlite_*'`).Row().Scan(&empty, &credentials); err != nil {
		return fmt.Errorf("读取 SQLite 结构: %w", err)
	}
	if empty {
		// 只有第一张表创建前可直接启用增量回收。已有库的转换须显式请求。
		if StorageRebuildMode() != "off" {
			if err := db.Exec("PRAGMA auto_vacuum = INCREMENTAL").Error; err != nil {
				slog.Error("storage: 设 auto_vacuum 失败", "error", err)
			}
		}
		return db.Transaction(func(tx *gorm.DB) error {
			return tx.Migrator().CreateTable(tables...)
		})
	}

	// 用同一份模型在内存生成参照，按列名与索引顺序比较，忽略 DDL 排版和建列顺序。
	ref, err := gorm.Open(sqlite.Open(":memory:"))
	if err != nil {
		return err
	}
	pool, err := ref.DB()
	if err != nil {
		return err
	}
	defer pool.Close()
	if credentials {
		tables = append(tables, &ChatGPTCredential{})
	}
	if err := ref.Migrator().CreateTable(tables...); err != nil {
		return err
	}
	for _, model := range tables {
		stmt := &gorm.Statement{DB: ref}
		if err := stmt.Parse(model); err != nil {
			return err
		}
		want, err := tableShape(ref, stmt.Table)
		if err != nil {
			return err
		}
		got, err := tableShape(db, stmt.Table)
		if err != nil {
			return err
		}
		if !slices.Equal(got, want) {
			return fmt.Errorf("SQLite 表 %s 缺失或结构不兼容；不支持旧库升级，请保留原库并使用新库或匹配的程序版本", stmt.Table)
		}
	}
	return nil
}

// table_xinfo 无法区分 INTEGER PRIMARY KEY 和 AUTOINCREMENT，复用旧 ID 会
// 跳过压缩水位。只识别 DDL 中独立的关键字，跳过注释、字符串和引用的标识符。
var ddlTokens = regexp.MustCompile(`--[^\n]*|(?s:/\*.*?\*/)|'[^']*'|"[^"]*"|` + "`[^`]*`" + `|\[[^\]]*\]|[\w$\x80-\x{10FFFF}]+`)

func tableShape(db *gorm.DB, table string) ([]string, error) {
	var rows []string
	err := db.Raw(`
		SELECT json_array('table', type, wr, strict) FROM pragma_table_list WHERE schema = 'main' AND name = ?
		UNION ALL
		SELECT json_array('column', name, upper(type), "notnull", dflt_value, pk, hidden)
		FROM pragma_table_xinfo(?)
		UNION ALL
		SELECT json_array('index', i.name, i."unique", i.partial, x.seqno, x.name, x."desc", x.coll)
		FROM pragma_index_list(?) i JOIN pragma_index_xinfo(i.name) x WHERE x.key = 1
		ORDER BY 1`, table, table, table).Scan(&rows).Error
	if err != nil || len(rows) == 0 {
		return rows, err
	}
	var ddl string
	if err := db.Raw("SELECT sql FROM sqlite_schema WHERE type='table' AND name=?", table).Row().Scan(&ddl); err != nil {
		return nil, fmt.Errorf("读取 SQLite 表 %s 定义: %w", table, err)
	}
	for _, token := range ddlTokens.FindAllString(ddl, -1) {
		if strings.EqualFold(token, "AUTOINCREMENT") {
			rows = append(rows, "AUTOINCREMENT")
			break
		}
	}
	return rows, nil
}

func requireInit(err error) {
	if err != nil {
		panic(err)
	}
}

func newGormLogger() logger.Interface {
	return newGormLoggerWith(slogWriter{})
}

func newGormLoggerWith(out logger.Writer) logger.Interface {
	return logger.New(out, logger.Config{
		SlowThreshold:             200 * time.Millisecond,
		LogLevel:                  logger.Warn,
		IgnoreRecordNotFoundError: true,
		ParameterizedQueries:      true,
	})
}

type slogWriter struct{}

func (slogWriter) Printf(format string, args ...any) {
	slog.Warn(strings.TrimRight(fmt.Sprintf(format, args...), "\n"))
}

// IMMEDIATE 让写者在事务开始时排队，避免 deferred 读锁升级时绕过 busy_timeout。
func sqliteDSN(path string, wal bool) string {
	params := []string{"_txlock=immediate"}
	if wal {
		params = append(params, "_pragma=journal_mode(WAL)", "_pragma=synchronous(NORMAL)", "_pragma=busy_timeout(5000)")
	}
	sep := "?"
	if strings.Contains(path, "?") {
		sep = "&"
	}
	return path + sep + strings.Join(params, "&")
}

func readJournalMode(db *gorm.DB) string {
	var mode string
	if err := db.Raw(`PRAGMA journal_mode`).Row().Scan(&mode); err != nil {
		slog.Warn("sqlite: 读 journal_mode 失败，按非 WAL 处理", "error", err)
		return ""
	}
	return strings.ToLower(mode)
}

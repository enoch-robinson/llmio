package models

import (
	"embed"
	"fmt"
	"io/fs"
	"log/slog"
	"regexp"
	"slices"
	"strings"

	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
)

//go:embed migrations/*.sql
var migrationFiles embed.FS

type migration struct {
	name string
	sql  string
}

var additiveDDL = regexp.MustCompile(`(?i)^(CREATE\s+(TABLE|(UNIQUE\s+)?INDEX)|ALTER\s+TABLE\s+\w+\s+ADD\s+COLUMN)\s+`)

func loadMigrations(files fs.FS) ([]migration, error) {
	entries, err := fs.ReadDir(files, "migrations")
	if err != nil {
		return nil, err
	}
	if len(entries) < 2 || entries[0].Name() != "0001_baseline.sql" {
		return nil, fmt.Errorf("缺少 SQLite 迁移基线或 V2 脚本")
	}
	steps := make([]migration, len(entries))
	for i, entry := range entries {
		name := entry.Name()
		if !strings.HasPrefix(name, fmt.Sprintf("%04d_", i+1)) || !strings.HasSuffix(name, ".sql") {
			return nil, fmt.Errorf("SQLite 迁移 %s 编号不连续，期望 V%d", name, i+1)
		}
		raw, err := fs.ReadFile(files, "migrations/"+name)
		if err != nil {
			return nil, err
		}
		sql := strings.TrimSuffix(strings.TrimSpace(string(raw)), ";")
		if name == "0003_drop_privacy.sql" {
			if strings.Join(strings.Fields(sql), " ") != "DROP TABLE privacy_events; DROP TABLE privacy_revisions" {
				return nil, fmt.Errorf("SQLite 迁移 %s 只允许删除指定的两张隐私表", name)
			}
		} else {
			for statement := range strings.SplitSeq(sql, ";") {
				if !additiveDDL.MatchString(strings.TrimSpace(statement)) {
					return nil, fmt.Errorf("SQLite 迁移 %s 只允许新增表、索引或列", name)
				}
			}
		}
		steps[i] = migration{name, sql}
	}
	return steps, nil
}

func schemaTables() []any {
	return []any{
		&Provider{}, &Model{}, &ModelWithProvider{},
		&ChatLog{}, &ChatIO{}, &Config{}, &AuthKey{}, &LogCleanupRecord{}, &Block{}, &BlockGroup{},
	}
}

func prepareSchema(db *gorm.DB) error {
	steps, err := loadMigrations(migrationFiles)
	if err != nil {
		return err
	}
	return migrateSchema(db, steps)
}

func migrateSchema(db *gorm.DB, steps []migration) error {
	if StorageRebuildMode() != "off" {
		var fresh bool
		if err := db.Raw(`SELECT user_version = 0 AND NOT EXISTS (
			SELECT 1 FROM sqlite_schema WHERE name NOT GLOB 'sqlite_*'
		) FROM pragma_user_version`).Row().Scan(&fresh); err != nil {
			return fmt.Errorf("读取 SQLite 初始状态: %w", err)
		}
		if fresh {
			if err := db.Exec("PRAGMA auto_vacuum = INCREMENTAL").Error; err != nil {
				slog.Error("storage: 设 auto_vacuum 失败", "error", err)
			}
		}
	}
	return db.Transaction(func(tx *gorm.DB) error {
		var version int
		if err := tx.Raw("PRAGMA user_version").Row().Scan(&version); err != nil {
			return fmt.Errorf("读取 SQLite 版本: %w", err)
		}
		if version < 0 || version > len(steps) {
			return fmt.Errorf("不支持 SQLite user_version=%d，当前最高版本 V%d；请使用匹配的程序和数据目录", version, len(steps))
		}
		var empty, credentials bool
		if err := tx.Raw(`SELECT count(*) = 0, count(*) FILTER (WHERE name = 'chatgpt_credentials' COLLATE NOCASE) > 0
			FROM sqlite_schema WHERE name NOT GLOB 'sqlite_*'`).Row().Scan(&empty, &credentials); err != nil {
			return fmt.Errorf("读取 SQLite 结构: %w", err)
		}
		current := len(steps)
		switch {
		case empty && version == 0:
			if err := tx.Migrator().CreateTable(schemaTables()...); err != nil {
				return fmt.Errorf("创建 SQLite 表: %w", err)
			}
		case version < current:
			from := version
			if from == 0 {
				var tiers int
				var withoutPrivacy bool
				if err := tx.Raw(`SELECT 1 + count(*) FILTER (WHERE name = 'cache_session_policy'),
					count(*) FILTER (WHERE name IN ('tier_policy', 'fast_fallback')),
					NOT EXISTS (SELECT 1 FROM sqlite_schema WHERE name IN ('privacy_events', 'privacy_revisions'))
					FROM pragma_table_xinfo('model_with_providers')`).Row().Scan(&from, &tiers, &withoutPrivacy); err != nil {
					return fmt.Errorf("识别未标版本的 SQLite 结构: %w", err)
				}
				if from == 2 && withoutPrivacy && current >= 3 {
					from = 3
				}
				if from == 1 && tiers == 0 {
					if err := tx.Exec(`ALTER TABLE model_with_providers ADD COLUMN tier_policy TEXT NOT NULL DEFAULT "";
						ALTER TABLE model_with_providers ADD COLUMN fast_fallback NUMERIC NOT NULL DEFAULT false`).Error; err != nil {
						return fmt.Errorf("升级 enoch.10 模型关联至 SQLite V1: %w", err)
					}
				}
			}
			if err := validateSchema(tx, credentials, steps[:from]); err != nil {
				return fmt.Errorf("SQLite V%d 迁移前校验: %w", from, err)
			}
			if err := runMigrations(tx, steps[from:]); err != nil {
				return err
			}
		}
		if err := validateSchema(tx, credentials, nil); err != nil {
			return fmt.Errorf("SQLite V%d 结构校验: %w", current, err)
		}
		if version == current {
			return nil
		}
		if err := tx.Exec(fmt.Sprintf("PRAGMA user_version = %d", current)).Error; err != nil {
			return fmt.Errorf("写入 SQLite 版本: %w", err)
		}
		return nil
	})
}

func runMigrations(db *gorm.DB, steps []migration) error {
	for _, step := range steps {
		if err := db.Exec(step.sql).Error; err != nil {
			return fmt.Errorf("执行 SQLite 迁移 %s: %w", step.name, err)
		}
	}
	return nil
}

func validateSchema(db *gorm.DB, credentials bool, history []migration) error {
	ref, err := gorm.Open(sqlite.Open(":memory:"))
	if err != nil {
		return err
	}
	pool, err := ref.DB()
	if err != nil {
		return err
	}
	defer pool.Close()
	if len(history) > 0 {
		if err := runMigrations(ref, history); err != nil {
			return err
		}
	} else if err := ref.Migrator().CreateTable(schemaTables()...); err != nil {
		return err
	}
	if credentials {
		if err := ref.Migrator().CreateTable(&ChatGPTCredential{}); err != nil {
			return err
		}
	}
	var wantTables, gotTables []string
	const tables = `SELECT name FROM sqlite_schema WHERE name NOT GLOB 'sqlite_*' AND type != 'index' ORDER BY name`
	if err := ref.Raw(tables).Scan(&wantTables).Error; err != nil {
		return err
	}
	if err := db.Raw(tables).Scan(&gotTables).Error; err != nil {
		return err
	}
	if !slices.Equal(gotTables, wantTables) {
		return fmt.Errorf("SQLite 表、视图或触发器不匹配：实际 %v，期望 %v", gotTables, wantTables)
	}
	for _, name := range wantTables {
		want, err := tableShape(ref, name)
		if err != nil {
			return err
		}
		got, err := tableShape(db, name)
		if err != nil {
			return err
		}
		if !slices.Equal(got, want) {
			return fmt.Errorf("SQLite 表 %s 缺失或结构不兼容；请保留原库并使用匹配的程序版本", name)
		}
	}
	return nil
}

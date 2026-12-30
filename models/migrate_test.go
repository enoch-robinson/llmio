package models

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"gorm.io/gorm"
)

func baselineDB(t *testing.T) *gorm.DB {
	t.Helper()
	db := openRaw(t, filepath.Join(t.TempDir(), "baseline.db"))
	raw, err := migrationFiles.ReadFile("migrations/0001_baseline.sql")
	mustDB(t, err)
	mustDB(t, db.Transaction(func(tx *gorm.DB) error {
		execFixture(t, tx, string(raw))
		execFixture(t, tx, `INSERT INTO model_with_providers(id, provider_model) VALUES(42, 'existing')`)
		execFixture(t, tx, `INSERT INTO auth_keys(id, key, usage_count) VALUES(5, 'fixture', 23);
			INSERT INTO chat_logs(id, name, trace_id, auth_key_id, chat_io, prompt_tokens, completion_tokens, total_tokens, input_price)
			VALUES(7, 'previous', 'shared', 5, 1, 12, 8, 20, 0.25);
			INSERT INTO chat_ios(log_id, input, of_string) VALUES(7, 'request', 'response');
			INSERT INTO privacy_revisions(version, policies, destinations, payload)
			VALUES(1, 0, 0, x'7B7D'), (2, 1, 1, CAST('{"enabled":true}' AS BLOB));
			INSERT INTO privacy_events(trace, version, key_id, enforced, details, original_cipher, original_count, original_until, false_positives)
			VALUES('shared', 2, 5, 1, x'7B7D', x'00FF12', 1, '2099-01-01', CAST('[1]' AS BLOB))`)
		return nil
	}))
	return db
}

func checkVersion(t *testing.T, db *gorm.DB, want int) {
	t.Helper()
	var got int
	mustDB(t, db.Raw("PRAGMA user_version").Row().Scan(&got))
	if got != want {
		t.Fatalf("user_version=%d, want %d", got, want)
	}
}

func checkPrivacyRemoved(t *testing.T, db *gorm.DB) {
	t.Helper()
	var count int
	mustDB(t, db.Raw(`SELECT count(*) FROM sqlite_schema WHERE tbl_name IN ('privacy_events', 'privacy_revisions')`).Row().Scan(&count))
	if count != 0 {
		t.Fatal("privacy tables or indexes remain")
	}
}

func TestMigrateNewDatabaseMatchesHistory(t *testing.T) {
	steps, err := loadMigrations(migrationFiles)
	mustDB(t, err)
	db := openTestDB(t)
	checkVersion(t, db, len(steps))
	mustDB(t, validateSchema(db, false, steps))
	checkPrivacyRemoved(t, db)
	execFixture(t, db, "PRAGMA user_version=0")
	mustDB(t, prepareSchema(db))
	checkVersion(t, db, len(steps))
	checkPrivacyRemoved(t, db)
}

func TestMigrateKnownSchemas(t *testing.T) {
	files, err := filepath.Glob("migrations/*.sql")
	mustDB(t, err)
	for _, tc := range []struct {
		version, marked int
		credentials     bool
	}{
		{0, 0, false}, {1, 0, false}, {1, 1, true}, {2, 0, true}, {2, 2, false},
	} {
		t.Run(fmt.Sprintf("v%d/marked%d", tc.version, tc.marked), func(t *testing.T) {
			db := baselineDB(t)
			if tc.version == 0 {
				execFixture(t, db, "ALTER TABLE model_with_providers DROP COLUMN tier_policy")
				execFixture(t, db, "ALTER TABLE model_with_providers DROP COLUMN fast_fallback")
			}
			policy := "passthrough"
			if tc.version == 2 {
				raw, err := migrationFiles.ReadFile("migrations/0002_cache_session_policy.sql")
				mustDB(t, err)
				execFixture(t, db, string(raw))
				policy = "affinity"
				execFixture(t, db, `UPDATE model_with_providers SET cache_session_policy = 'affinity'`)
			}
			if tc.credentials {
				mustDB(t, db.Migrator().CreateTable(&ChatGPTCredential{}))
				mustDB(t, db.Create(&ChatGPTCredential{ID: 1, Version: 3, Sealed: []byte("fixture")}).Error)
			}
			execFixture(t, db, fmt.Sprintf("PRAGMA user_version = %d", tc.marked))
			var path string
			mustDB(t, db.Raw(`SELECT file FROM pragma_database_list WHERE name='main'`).Row().Scan(&path))
			closeTestDB(db)
			for range 2 {
				current := initModelAt(t, path)
				checkVersion(t, current, len(files))
				checkPrivacyRemoved(t, current)
				var retained bool
				mustDB(t, current.Raw(`SELECT EXISTS (
					SELECT 1 FROM chat_logs l JOIN chat_ios i ON i.log_id=l.id JOIN auth_keys k ON k.id=l.auth_key_id
					WHERE l.id=7 AND l.trace_id='shared' AND l.chat_io=1 AND l.prompt_tokens=12 AND l.completion_tokens=8
					AND l.total_tokens=20 AND l.input_price=0.25 AND i.input='request' AND i.of_string='response'
					AND k.id=5 AND k.key='fixture' AND k.usage_count=23)`).Row().Scan(&retained))
				if !retained {
					t.Fatal("migration changed log, IO, metering or key")
				}
				var route ModelWithProvider
				mustDB(t, current.First(&route, 42).Error)
				var log ChatLog
				mustDB(t, current.First(&log, 7).Error)
				if tc.version == 0 && (route.TierPolicy != "" || route.FastFallback) {
					t.Fatal("enoch.10 upgrade changed tier behavior")
				}
				if route.ProviderModel != "existing" || route.CacheSessionPolicy != policy || log.Name != "previous" || current.Migrator().HasTable(&ChatGPTCredential{}) != tc.credentials {
					t.Fatal("migration changed existing records or credential table")
				}
				if tc.credentials {
					var record ChatGPTCredential
					mustDB(t, current.First(&record, 1).Error)
					if record.Version != 3 || string(record.Sealed) != "fixture" {
						t.Fatal("credential changed")
					}
				}
				closeTestDB(current)
			}
		})
	}
}

func TestMigrateRejectsInconsistentPrivacySchema(t *testing.T) {
	steps, err := loadMigrations(migrationFiles)
	mustDB(t, err)
	for _, tc := range []struct {
		name, change string
		version      int
	}{
		{"unmarked partial", "DROP TABLE privacy_events", 0},
		{"marked partial", "DROP TABLE privacy_events", 2},
		{"unexpected column", "ALTER TABLE privacy_events ADD COLUMN other TEXT", 2},
		{"old tables marked current", "", 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := baselineDB(t)
			mustDB(t, runMigrations(db, steps[1:2]))
			if tc.change != "" {
				execFixture(t, db, tc.change)
			}
			execFixture(t, db, fmt.Sprintf("PRAGMA user_version=%d", tc.version))
			if prepareSchema(db) == nil {
				t.Fatal("accepted inconsistent privacy schema")
			}
			checkVersion(t, db, tc.version)
			var count int
			mustDB(t, db.Raw("SELECT count(*) FROM privacy_revisions").Row().Scan(&count))
			if count != 2 {
				t.Fatal("rejected upgrade lost policy revisions")
			}
		})
	}
}

func TestMigrateRejectsIncompleteLegacySchema(t *testing.T) {
	for _, tc := range []struct {
		name    string
		version int
		change  string
	}{
		{"missing only tier", 0, ""},
		{"wrong version", 1, "ALTER TABLE model_with_providers DROP COLUMN fast_fallback"},
		{"missing index", 0, "ALTER TABLE model_with_providers DROP COLUMN fast_fallback; DROP INDEX idx_configs_key"},
		{"cache without tiers", 0, `ALTER TABLE model_with_providers DROP COLUMN fast_fallback; ALTER TABLE model_with_providers ADD COLUMN cache_session_policy TEXT NOT NULL DEFAULT "passthrough"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := baselineDB(t)
			execFixture(t, db, "ALTER TABLE model_with_providers DROP COLUMN tier_policy")
			if tc.change != "" {
				execFixture(t, db, tc.change)
			}
			execFixture(t, db, fmt.Sprintf("PRAGMA user_version=%d", tc.version))
			before, err := tableShape(db, "model_with_providers")
			mustDB(t, err)
			if prepareSchema(db) == nil {
				t.Fatal("accepted incomplete database")
			}
			checkVersion(t, db, tc.version)
			after, err := tableShape(db, "model_with_providers")
			mustDB(t, err)
			if !slices.Equal(before, after) {
				t.Fatal("failed upgrade left partial columns")
			}
		})
	}
}

func TestMigrateRejectsUnknownSchema(t *testing.T) {
	for _, tc := range []struct {
		name, sql string
		version   int
	}{
		{"future", "", 99999}, {"negative", "", -1}, {"wrong version", "", 2},
		{"extra column", "ALTER TABLE configs ADD COLUMN unknown TEXT", 0},
		{"extra table", "CREATE TABLE other(id INTEGER)", 0},
		{"missing index", "DROP INDEX idx_configs_key", 1},
		{"invalid credentials", "CREATE TABLE chatgpt_credentials(id INTEGER)", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := baselineDB(t)
			if tc.sql != "" {
				execFixture(t, db, tc.sql)
			}
			execFixture(t, db, fmt.Sprintf("PRAGMA user_version = %d", tc.version))
			if err := prepareSchema(db); err == nil {
				t.Fatal("accepted incompatible database")
			}
			checkVersion(t, db, tc.version)
			if db.Migrator().HasColumn(&ModelWithProvider{}, "cache_session_policy") {
				t.Fatal("rejected database was changed")
			}
		})
	}
}

func TestMigrationFiles(t *testing.T) {
	for _, tc := range []struct{ name, path, sql string }{
		{"gap", "0004_gap.sql", "CREATE TABLE foo(id INTEGER)"},
		{"duplicate", "0002_repeat.sql", "CREATE TABLE foo(id INTEGER)"},
		{"bad number", "03_bad.sql", "CREATE TABLE foo(id INTEGER)"},
		{"empty", "0003_empty.sql", "  "},
		{"commit", "0003_unsafe.sql", "CREATE TABLE foo(id INTEGER); COMMIT;"},
		{"version", "0003_unsafe.sql", "PRAGMA user_version = 99"},
		{"drop", "0003_unsafe.sql", "DROP TABLE chat_logs"},
		{"wrong file", "0003_unsafe.sql", "DROP TABLE privacy_events; DROP TABLE privacy_revisions;"},
		{"extra drop", "0003_drop_privacy.sql", "DROP TABLE privacy_events; DROP TABLE privacy_revisions; DROP TABLE chat_logs;"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			files := fstest.MapFS{
				"migrations/0001_baseline.sql": {Data: []byte("CREATE TABLE t(id INTEGER);")},
				"migrations/0002_next.sql":     {Data: []byte("ALTER TABLE t ADD COLUMN name TEXT;")},
				"migrations/" + tc.path:        {Data: []byte(tc.sql)},
			}
			if _, err := loadMigrations(files); err == nil {
				t.Fatal("accepted invalid migration")
			}
		})
	}
}

func TestMigrateAtomicChain(t *testing.T) {
	steps, err := loadMigrations(migrationFiles)
	mustDB(t, err)
	for _, tc := range []struct{ name, sql, wantError string }{
		{"sql failure", "ALTER TABLE no_such_table ADD COLUMN n INTEGER", "failure.sql"},
		{"schema drift", "ALTER TABLE configs ADD COLUMN extra TEXT", "configs"},
		{"success", "CREATE INDEX idx_configs_key ON configs(key)", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := baselineDB(t)
			execFixture(t, db, "PRAGMA user_version=1")
			chain := slices.Clone(steps)
			if tc.wantError == "" {
				execFixture(t, db, "DROP INDEX idx_configs_key")
				chain[0].sql = strings.Replace(chain[0].sql, "CREATE INDEX `idx_configs_key` ON `configs`(`key`);", "", 1)
			}
			chain = append(chain, migration{tc.name + ".sql", tc.sql})
			err := migrateSchema(db, chain)
			if tc.wantError == "" {
				mustDB(t, err)
				checkVersion(t, db, len(chain))
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.wantError) {
				t.Fatalf("unexpected error: %v", err)
			}
			checkVersion(t, db, 1)
			mustDB(t, validateSchema(db, false, steps[:1]))
			var restored bool
			mustDB(t, db.Raw(`SELECT EXISTS (
				SELECT 1 FROM privacy_revisions r JOIN privacy_events e USING(version)
				WHERE r.version=2 AND r.policies=1 AND CAST(r.payload AS TEXT)='{"enabled":true}'
				AND e.trace='shared' AND e.enforced=1 AND e.details=x'7B7D' AND e.original_cipher=x'00FF12'
				AND CAST(e.false_positives AS TEXT)='[1]')`).Row().Scan(&restored))
			if !restored {
				t.Fatal("rollback lost privacy data")
			}
			var name string
			mustDB(t, db.Raw("SELECT provider_model FROM model_with_providers WHERE id=42").Row().Scan(&name))
			if name != "existing" {
				t.Fatal("lost original association")
			}
		})
	}
}

func TestMigrateRejectsFutureEmptyDatabase(t *testing.T) {
	db := openRaw(t, filepath.Join(t.TempDir(), "future.db"))
	execFixture(t, db, "PRAGMA user_version=99999")
	if err := prepareSchema(db); err == nil || !strings.Contains(err.Error(), "99999") {
		t.Fatalf("future empty database: %v", err)
	}
	checkVersion(t, db, 99999)
	if db.Migrator().HasTable(&ChatLog{}) {
		t.Fatal("initialized a future database")
	}
}

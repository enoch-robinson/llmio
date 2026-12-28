package service

import (
	"context"
	"database/sql"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/atopos31/llmio/models"
	"github.com/atopos31/llmio/pkg/compress"
	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

// 两种起点共用压缩、逐行比对、VACUUM 和完整回滚流程。
// 通过 LLMIO_REAL_DB_COPY 指定已关库的副本，每次只选对应的验收入口。
func TestLogCompress_RealDatabaseInPlaceMigration(t *testing.T) {
	checkMigrationCopy(t, false)
}

func TestLogCompress_RealDatabaseOutputColumnsInPlace(t *testing.T) {
	checkMigrationCopy(t, true)
}

func checkMigrationCopy(t *testing.T, outputs bool) {
	t.Helper()
	ctx := t.Context()
	path := realDBForMigration(t)
	src, err := gorm.Open(sqlite.Open(path), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	requireNoError(t, err)
	db, err := src.DB()
	requireNoError(t, err)
	defer db.Close()
	db.SetMaxOpenConns(1)
	_, err = db.ExecContext(ctx, "PRAGMA query_only = ON")
	requireNoError(t, err)
	var integrity string
	requireNoError(t, db.QueryRowContext(ctx, "PRAGMA integrity_check").Scan(&integrity))
	logEqual(t, "源库完整性", integrity, "ok")

	const countRows = "SELECT count(*) FROM chat_ios WHERE deleted_at IS NULL"
	var rows int64
	requireNoError(t, db.QueryRowContext(ctx, countRows).Scan(&rows))
	if rows == 0 {
		t.Fatal("源库里没有可核对的 chat_ios")
	}
	work := copyForMigration(t, path)
	initLogTestDB(t, work)
	before := measureRealDB(t, ctx)
	logEqual(t, "复制行数", before.rows, rows)
	var plainBytes int64
	if outputs {
		out := measureOutputColumns(t, ctx)
		if out.plainRows == 0 {
			t.Skip("需要包含明文响应体的副本")
		}
		plainBytes = out.plainBytes
	} else {
		logEqual(t, "源库 input 帧数", before.inputs, 0)
	}

	// 响应体可能在 input 已处理过的水位之前，必须从零开始。
	state := mustMigrate(t, modePack, outputs)
	if outputs {
		left := assertRemainingPlainUnpackable(t, ctx)
		if left > max(plainBytes/100, 1) {
			t.Fatalf("响应体残留明文 %d 字节，超过原明文 %d 字节的 1%%", left, plainBytes)
		}
		assertNoEmptyText(t, ctx)
	} else {
		logEqual(t, "扫描行数", state.Scanned, rows)
	}
	after := measureRealDB(t, ctx)
	logEqual(t, "压缩后行数", after.rows, rows)
	verifyMigrationRows(t, src, rows, outputs)
	t.Logf("扫描 %d 行，改写 %d 行，行内字节 %d → %d，块组占用 %d 字节",
		state.Scanned, state.Packed, state.BytesBefore, state.BytesAfter, after.groupBytes)
	vacuumRealDB(t, ctx, work)

	rolled := mustMigrate(t, modeUnpack, true)
	logEqual(t, "还原含帧的行数", rolled.Packed, after.framed)
	assertColumnsPlain(t, ctx)
	if outputs {
		assertNoEmptyText(t, ctx)
	}
	restored := measureRealDB(t, ctx)
	logEqual(t, "回滚后行数", restored.rows, rows)
	if !outputs {
		logEqual(t, "回滚后 input 字节", restored.inputBytes, before.inputBytes)
	}
	verifyMigrationRows(t, src, rows, outputs)
}

// 每批最多保留 64 行原文。纯明文库独立走裸 SQL；混合库需要由源库自己的
// AfterFind 读取块引用，避免误用迁移后工作库的块表。
func verifyMigrationRows(t *testing.T, src *gorm.DB, want int64, outputs bool) {
	t.Helper()
	ctx := t.Context()
	var last uint
	var seen int64
	for seen < want {
		var rows []models.ChatIO
		query := src.WithContext(ctx).Order("id").Limit(64)
		if seen != 0 {
			query = query.Where("id > ?", last)
		}
		if outputs {
			requireNoError(t, query.Find(&rows).Error)
		} else {
			raw, err := query.Model(&models.ChatIO{}).Select("id, input").Rows()
			requireNoError(t, err)
			rows = readPlainInputs(t, raw)
		}
		if len(rows) == 0 {
			t.Fatalf("源库在 %d 行后提前结束，期望 %d 行", seen, want)
		}
		ids := make([]uint, len(rows))
		for i, row := range rows {
			ids[i] = row.ID
		}
		got := readBack(t, ctx, ids...)
		for _, row := range rows {
			got.checkInput(t, row.ID, row.Input)
			if outputs {
				got.checkOutputs(t, row.ID, row.OfString, row.OfStringArray)
			}
		}
		seen += int64(len(rows))
		last = ids[len(ids)-1]
	}
	logEqual(t, "逐行核对", seen, want)
}

func readPlainInputs(t *testing.T, rows *sql.Rows) []models.ChatIO {
	t.Helper()
	defer rows.Close()
	var batch []models.ChatIO
	for rows.Next() {
		var row models.ChatIO
		var raw []byte
		requireNoError(t, rows.Scan(&row.ID, &raw))
		body, _, err := compress.DecompressBytes(raw)
		requireNoError(t, err)
		row.Input = body
		batch = append(batch, row)
	}
	requireNoError(t, rows.Err())
	return batch
}

func scanWorkColumn(t *testing.T, ctx context.Context, query string, visit func(uint, []byte)) {
	t.Helper()
	rows, err := models.DB.WithContext(ctx).Raw(query).Rows()
	requireNoError(t, err)
	defer rows.Close()
	for rows.Next() {
		var id uint
		var raw []byte
		requireNoError(t, rows.Scan(&id, &raw))
		visit(id, raw)
	}
	requireNoError(t, rows.Err())
}

type dbMeasure struct {
	rows, inputs, framed, inputBytes, groupBytes int64
}

// 回滚按行计数，同一行的三列可以同时是帧。
func measureRealDB(t *testing.T, ctx context.Context) dbMeasure {
	t.Helper()
	var m dbMeasure
	requireNoError(t, models.DB.WithContext(ctx).Raw(`
		SELECT count(*), count(*) FILTER (WHERE typeof(input) = 'blob'),
		       count(*) FILTER (WHERE typeof(input) = 'blob' OR typeof(of_string) = 'blob' OR typeof(of_string_array) = 'blob'),
		       COALESCE(sum(length(CAST(input AS BLOB))), 0),
		       (SELECT COALESCE(sum(length(data)), 0) FROM block_groups)
		FROM chat_ios WHERE deleted_at IS NULL`).
		Row().Scan(&m.rows, &m.inputs, &m.framed, &m.inputBytes, &m.groupBytes))
	scanWorkColumn(t, ctx, `SELECT id, input FROM chat_ios
		WHERE deleted_at IS NULL AND typeof(input) = 'blob'`, func(id uint, raw []byte) {
		f, err := compress.Unmarshal(raw)
		requireNoError(t, err)
		if f.Type != compress.TypeRowFrame && f.Type != compress.TypeBlockRefs {
			t.Fatalf("行 %d 的 input 里装着 %s 帧", id, f.Type)
		}
	})
	return m
}

func vacuumRealDB(t *testing.T, ctx context.Context, path string) {
	t.Helper()
	before := fileSizeOf(t, path)
	if free, err := diskFree(filepath.Dir(path)); err == nil && free < 2*before {
		t.Logf("剩余空间 %d 不足库大小的两倍，跳过 VACUUM", free)
		return
	}
	requireNoError(t, models.DB.WithContext(ctx).Exec(`VACUUM`).Error)
	t.Logf("VACUUM 文件字节 %d → %d", before, fileSizeOf(t, path))
}

func realDBForMigration(t *testing.T) string {
	t.Helper()
	path := os.Getenv("LLMIO_REAL_DB_COPY")
	if path == "" {
		t.Skip("未设置 LLMIO_REAL_DB_COPY，跳过真机验收")
	}
	abs, err := filepath.Abs(path)
	requireNoError(t, err)
	lower := strings.ToLower(abs)
	if strings.HasPrefix(lower, `e:\projects\`) || strings.HasPrefix(filepath.Base(lower), "llmio-repaired") {
		t.Fatalf("拒绝使用原始数据目录或只读参考副本：%s", abs)
	}
	info, err := os.Stat(abs)
	requireNoError(t, err)
	if !info.Mode().IsRegular() {
		t.Fatalf("副本不是普通文件：%s", abs)
	}
	return abs
}

// 独立工作目录隔离每次运行，避免复用旧 WAL 或覆盖指定的源库。
func copyForMigration(t *testing.T, src string) string {
	t.Helper()
	dir, err := os.MkdirTemp(filepath.Dir(src), "llmio-check-")
	requireNoError(t, err)
	t.Cleanup(func() { requireNoError(t, os.RemoveAll(dir)) })
	dst := filepath.Join(dir, "work.db")
	in, err := os.Open(src)
	requireNoError(t, err)
	defer in.Close()
	out, err := os.Create(dst)
	requireNoError(t, err)
	_, err = io.Copy(out, in)
	closeErr := out.Close()
	requireNoError(t, err)
	requireNoError(t, closeErr)
	return dst
}

func humanBytesReal(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for v := n / unit; v >= unit && exp < 4; v /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.2f %ciB", float64(n)/float64(div), "KMGTP"[exp])
}

type outputMeasure struct {
	plainRows, plainBytes int64
}

func measureOutputColumns(t *testing.T, ctx context.Context) outputMeasure {
	t.Helper()
	var m outputMeasure
	const query = `SELECT
		   count(*) FILTER (WHERE typeof(of_string) = 'text' OR typeof(of_string_array) = 'text'),
		   COALESCE(sum(CASE WHEN typeof(of_string) = 'text' THEN length(CAST(of_string AS BLOB)) ELSE 0 END
		              + CASE WHEN typeof(of_string_array) = 'text' THEN length(CAST(of_string_array AS BLOB)) ELSE 0 END), 0)
		FROM chat_ios WHERE deleted_at IS NULL`
	requireNoError(t, models.DB.WithContext(ctx).Raw(query).Row().Scan(&m.plainRows, &m.plainBytes))
	return m
}

// 短响应体成帧后反而更大。逐段用生产打包器复核，调用方另设 1% 字节上限。
func assertRemainingPlainUnpackable(t *testing.T, ctx context.Context) int64 {
	t.Helper()
	var left int64
	for _, col := range []string{"of_string", "of_string_array"} {
		query := fmt.Sprintf(`SELECT id, %[1]s FROM chat_ios
			WHERE deleted_at IS NULL AND typeof(%[1]s) = 'text' ORDER BY id`, col)
		scanWorkColumn(t, ctx, query, func(id uint, raw []byte) {
			if models.PackColumnValue(raw) != nil {
				t.Fatalf("行 %d 的 %s 仍有 %d 字节可压缩明文", id, col, len(raw))
			}
			left += int64(len(raw))
		})
	}
	return left
}

func assertNoEmptyText(t *testing.T, ctx context.Context) {
	assertNoColumnMatches(t, ctx, "typeof(%[1]s) = 'text' AND %[1]s = ''")
}

func assertColumnsPlain(t *testing.T, ctx context.Context) {
	assertNoColumnMatches(t, ctx, "typeof(%s) = 'blob'")
}

func assertNoColumnMatches(t *testing.T, ctx context.Context, condition string) {
	t.Helper()
	for _, col := range []string{"input", "of_string", "of_string_array"} {
		filter := fmt.Sprintf(condition, col)
		var n int64
		query := "SELECT count(*) FROM chat_ios WHERE deleted_at IS NULL AND " + filter
		requireNoError(t, models.DB.WithContext(ctx).Raw(query).Row().Scan(&n))
		logEqual(t, filter, n, 0)
	}
}

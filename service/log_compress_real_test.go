package service

import (
	"bytes"
	"context"
	"database/sql"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/atopos31/llmio/models"
	"github.com/atopos31/llmio/pkg/compress"
	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

// 阶段 4 从整库明文起跑。阶段 3 只验证新库写入，这里要在独立工作副本上
// 验证原地迁移、VACUUM 前后容量和 L2 回滚，迁移与回滚都要逐行对照源库。
//
// 默认跳过（要一份 7 GB 的库，跑一轮十几分钟）。跑法：
//
//	$env:LLMIO_REAL_DB_COPY="D:\llmio-test\work-phase3\real.db"
//	go test ./service/ -run RealDatabaseInPlaceMigration -v -timeout 180m
//
// 源库全程只读（`PRAGMA query_only`），测试在它旁边复制一份可写的工作库再动。
func TestLogCompress_RealDatabaseInPlaceMigration(t *testing.T) {
	srcPath := realDBForMigration(t)
	ctx := context.Background()

	src := openReadOnlySQL(t, srcPath)
	defer src.Close()
	srcRows := assertSourceIntegrity(t, src)

	work, before := prepareMigrationCopy(t, ctx, srcPath, srcRows, "work-phase4", "migrate.db")
	t.Logf("")
	t.Logf("【迁移前】%d 行 / input 列 %s ｜ 块表 %d 行 / 组 %d 个 ｜ 文件 %s",
		before.rows, humanBytesReal(before.colBytes), before.blocks, before.groups,
		humanBytesReal(before.fileSize))
	if before.blobRows != 0 {
		t.Fatalf("源库里已经有 %d 行是 BLOB——这份副本跑过压缩，不是原始生产库", before.blobRows)
	}

	started := time.Now()
	state := mustCompress(t, ctx, false)
	t.Logf("【迁移】%s ｜ 扫 %d 行、改 %d 行、跳过 %d 行 ｜ 行内字节 %s → %s（%.2fx）",
		time.Since(started).Round(time.Millisecond), state.Scanned, state.Packed, state.Skipped,
		humanBytesReal(state.BytesBefore), humanBytesReal(state.BytesAfter),
		float64(state.BytesBefore)/float64(max(state.BytesAfter, 1)))
	if state.Scanned != before.rows {
		t.Fatalf("只扫了 %d 行，库里有 %d 行——有行被漏掉了", state.Scanned, before.rows)
	}

	n, checked := verifyAgainstSource(t, ctx, src)
	t.Logf("【核对】%d 行逐字节还原一致，共 %s", n, humanBytesReal(checked))

	after := measureRealDB(t, ctx, work)
	reportCapacity(t, before, after, state)

	vacuumed := vacuumRealDB(t, ctx, work)
	t.Logf("【文件】VACUUM 后 %s（迁移前 %s，省 %s / %.1f%%）",
		humanBytesReal(vacuumed.fileSize), humanBytesReal(before.fileSize),
		humanBytesReal(before.fileSize-vacuumed.fileSize),
		100*float64(before.fileSize-vacuumed.fileSize)/float64(before.fileSize))

	rollStart := time.Now()
	rollState := mustDecompress(t, ctx, true)
	// measureRealDB 将逐行帧从 blobRows 中扣除了，回滚要恢复两类帧。
	framed := after.blobRows + after.rowFrameRows
	if rollState.Packed != framed {
		t.Fatalf("只还原了 %d 行，库里本来有 %d 行是帧（引用帧 %d + 逐行帧 %d）",
			rollState.Packed, framed, after.blobRows, after.rowFrameRows)
	}
	n2, checked2 := verifyAgainstSource(t, ctx, src)
	t.Logf("【回滚】%s ｜ 还原 %d 行 ｜ %d 行逐字节还原一致，共 %s",
		time.Since(rollStart).Round(time.Millisecond), rollState.Packed, n2, humanBytesReal(checked2))

	restored := measureRealDB(t, ctx, work)
	if restored.blobRows != 0 {
		t.Fatalf("回滚之后还有 %d 行是 BLOB", restored.blobRows)
	}
	if restored.colBytes != before.colBytes {
		t.Fatalf("回滚后 input 列 %s，原始是 %s——往返不闭合",
			humanBytesReal(restored.colBytes), humanBytesReal(before.colBytes))
	}
}

// 沿用阶段 0 的块表单行开销估算；翻倍也只影响几 MiB。
const rpBlockRowBytes = 40

// 阶段 3 将唯一内容按 256 KiB 离线重打得到的压实上界（56.53 MiB）。
const phase3PackedCeiling = 59_275_617

func reportCapacity(t *testing.T, before, after dbMeasure, state *models.LogCompressState) {
	t.Helper()
	meta := after.blocks * rpBlockRowBytes
	storedTotal := after.colBytes + after.groupBytes + meta

	t.Logf("")
	t.Logf("【迁移后】行形态：块表 %d 行 ｜ 逐行帧 %d 行 ｜ 明文 %d 行 ｜ 空 %d 行",
		after.blobRows, after.rowFrameRows, after.textRows, after.nullRows)
	t.Logf("【迁移后】唯一块 %d 个 / %s，平均块 %s",
		after.blocks, humanBytesReal(after.blockRawBytes),
		humanBytesReal(after.blockRawBytes/max(after.blocks, 1)))
	t.Logf("【迁移后】组 %d 个 / %s，**平均一组 %s**（线上逐行写入是 7.70 KiB）",
		after.groups, humanBytesReal(after.groupBytes),
		humanBytesReal(after.groupRawBytes/max(after.groups, 1)))

	t.Logf("")
	t.Logf("口径 A（唯一内容，未压、未计引用）：%s → %s（%.2fx）",
		humanBytesReal(before.colBytes), humanBytesReal(after.blockRawBytes),
		float64(before.colBytes)/float64(max(after.blockRawBytes, 1)))
	t.Logf("口径 B（真正落库）= input 列 %s + 组 %s + 块表 %s = %s ⇒ **%.2fx**（仅 input 一列）",
		humanBytesReal(after.colBytes), humanBytesReal(after.groupBytes),
		humanBytesReal(meta), humanBytesReal(storedTotal),
		float64(before.colBytes)/float64(max(storedTotal, 1)))

	// 组写入必须与行同事务（INV-1），每批尾组可能不满，和离线上界的差距可用于调整批量。
	if after.groups > 0 {
		avg := after.groupRawBytes / after.groups
		fill := 100 * float64(avg) / float64(models.BlockGroupTarget)
		verdict := "打包到位"
		switch {
		case avg < 32<<10:
			verdict = "**几乎没打包**——批量那条路没走上？"
		case avg < 128<<10:
			verdict = "打包了，但每批的尾巴占比不小；调大 batch_rows/batch_bytes 能再省"
		}
		t.Logf("【组】平均一组 %s / 目标 %s（填充率 %.1f%%）⇒ %s",
			humanBytesReal(avg), humanBytesReal(models.BlockGroupTarget), fill, verdict)
		t.Logf("【组】对照阶段 3 离线上界 %s（同内容按 256 KiB 重打）：现为 %s，多 %s（%.1f%%）",
			humanBytesReal(phase3PackedCeiling), humanBytesReal(after.groupBytes),
			humanBytesReal(after.groupBytes-phase3PackedCeiling),
			100*float64(after.groupBytes-phase3PackedCeiling)/float64(phase3PackedCeiling))
	}

	// 行内字节不含组表和块表，不能把行内压缩比当作整库压缩比。
	t.Logf("【账】原始 input 列 %s ⇒ 真正落库 %s（%.2fx）：省掉的是重复（%s），"+
		"剩下的是唯一内容压完的净占（组 %s + 块表 %s + 行内 %s）",
		humanBytesReal(before.colBytes), humanBytesReal(storedTotal),
		float64(before.colBytes)/float64(max(storedTotal, 1)),
		humanBytesReal(state.BytesBefore-state.BytesAfter),
		humanBytesReal(after.groupBytes), humanBytesReal(meta), humanBytesReal(after.colBytes))
	t.Logf("【账】行内那一列的 %s⇒%s 只是中间态：真正省下的是组表",
		humanBytesReal(state.BytesBefore), humanBytesReal(state.BytesAfter))
}

// 只在内存中保留一批原文，避免一次解出整库的数 GiB 数据。
const migrationCheckBatch = 64

func verifyMigrationBatch(t *testing.T, ctx context.Context, src []models.ChatIO, checkOutputs bool) {
	t.Helper()
	if len(src) == 0 {
		return
	}
	ids := make([]uint, len(src))
	for i, row := range src {
		ids[i] = row.ID
	}
	got, err := gorm.G[models.ChatIO](models.DB).Where("id IN ?", ids).Find(ctx)
	if err != nil {
		t.Fatalf("读回行 %d..%d 失败：%v", ids[0], ids[len(ids)-1], err)
	}
	byID := make(map[uint]models.ChatIO, len(got))
	for _, g := range got {
		byID[g.ID] = g
	}
	for _, s := range src {
		g, ok := byID[s.ID]
		if !ok {
			t.Fatalf("行 %d 在目标库里不见了", s.ID)
		}
		if !bytes.Equal(g.Input, s.Input) {
			t.Fatalf("行 %d 的 input 还原不一致：%d 字节 → %d 字节",
				s.ID, len(s.Input), len(g.Input))
		}
		if !checkOutputs {
			continue
		}
		if g.OfString != s.OfString {
			t.Fatalf("行 %d 的 of_string 还原不一致：%d 字节 → %d 字节",
				s.ID, len(s.OfString), len(g.OfString))
		}
		// 历史 JSON 编码可能不同；比较解码值并区分 nil 与空切片。
		if !reflect.DeepEqual(g.OfStringArray, s.OfStringArray) {
			t.Fatalf("行 %d 的 of_string_array 还原不一致：%d 段 → %d 段",
				s.ID, len(s.OfStringArray), len(g.OfStringArray))
		}
	}
}

func assertTargetRowCount(t *testing.T, ctx context.Context, seen int64) {
	t.Helper()
	var targetRows int64
	if err := models.DB.WithContext(ctx).
		Raw(`SELECT count(*) FROM chat_ios WHERE deleted_at IS NULL`).Row().Scan(&targetRows); err != nil {
		t.Fatalf("数目标库失败：%v", err)
	}
	if seen != targetRows {
		t.Fatalf("核对了 %d 行，目标库有 %d 行", seen, targetRows)
	}
}

// 阶段 4 的明文和逐行帧可直接解码；块引用必须走源库模型，见 openSourceModel。
func verifyAgainstSource(t *testing.T, ctx context.Context, src *sql.DB) (int64, int64) {
	t.Helper()
	rows, err := src.Query(`SELECT id, input FROM chat_ios WHERE deleted_at IS NULL ORDER BY id`)
	if err != nil {
		t.Fatalf("扫源库失败：%v", err)
	}
	defer rows.Close()

	pending := make([]models.ChatIO, 0, migrationCheckBatch)
	var seen, checked int64
	for rows.Next() {
		var row models.ChatIO
		var raw []byte
		if err := rows.Scan(&row.ID, &raw); err != nil {
			t.Fatalf("读源库失败：%v", err)
		}
		body, _, err := compress.DecompressBytes(raw)
		if err != nil {
			t.Fatalf("源库行 %d 的 input 解不开：%v", row.ID, err)
		}
		row.Input = body
		pending = append(pending, row)
		seen++
		checked += int64(len(body))
		if len(pending) == migrationCheckBatch {
			verifyMigrationBatch(t, ctx, pending, false)
			pending = pending[:0]
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("源库扫描中断：%v", err)
	}
	verifyMigrationBatch(t, ctx, pending, false)

	assertTargetRowCount(t, ctx, seen)
	return seen, checked
}

type dbMeasure struct {
	rows          int64
	colBytes      int64 // input 一列此刻真实占的字节
	textRows      int64 // 明文（含"压不动所以留明文"的行）
	rowFrameRows  int64 // 逐行帧
	blobRows      int64 // 走块表的引用帧
	nullRows      int64
	blocks        int64
	blockRawBytes int64 // 块表里唯一块的原文字节（口径 A 的分子）
	groups        int64
	groupBytes    int64 // 组表落库字节（帧）
	groupRawBytes int64 // 组的原始字节，用来算"平均一组多大"
	fileSize      int64
	pageCount     int64
	freelistCount int64
	autoVacuum    int64
}

func scanWorkColumn(t *testing.T, ctx context.Context, query string, visit func(uint, []byte)) {
	t.Helper()
	rows, err := models.DB.WithContext(ctx).Raw(query).Rows()
	if err != nil {
		t.Fatalf("查询工作库失败（%s）：%v", query, err)
	}
	defer rows.Close()
	for rows.Next() {
		var id uint
		var raw []byte
		if err := rows.Scan(&id, &raw); err != nil {
			t.Fatalf("读取工作库列失败（%s）：%v", query, err)
		}
		visit(id, raw)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("工作库扫描中断（%s）：%v", query, err)
	}
}

// 裸 SQL 保留存储形态；模型的 AfterFind 会把帧还原为明文。
func measureRealDB(t *testing.T, ctx context.Context, path string) dbMeasure {
	t.Helper()
	var m dbMeasure
	if err := models.DB.WithContext(ctx).Raw(`
		SELECT count(*),
		       COALESCE(sum(length(CAST(input AS BLOB))), 0),
		       COALESCE(sum(CASE WHEN typeof(input) = 'text' THEN 1 ELSE 0 END), 0),
		       COALESCE(sum(CASE WHEN typeof(input) = 'blob' THEN 1 ELSE 0 END), 0),
		       COALESCE(sum(CASE WHEN input IS NULL THEN 1 ELSE 0 END), 0)
		FROM chat_ios WHERE deleted_at IS NULL`).
		Row().Scan(&m.rows, &m.colBytes, &m.textRows, &m.blobRows, &m.nullRows); err != nil {
		t.Fatalf("量 input 列失败：%v", err)
	}

	// 两类帧都是 BLOB；区分帧头需要读载荷，只在验收时做。
	scanWorkColumn(t, ctx, `SELECT id, input FROM chat_ios
		WHERE deleted_at IS NULL AND typeof(input) = 'blob'`, func(id uint, raw []byte) {
		f, err := compress.Unmarshal(raw)
		if err != nil {
			t.Fatalf("行 %d 是 BLOB 却解不出帧头：%v", id, err)
		}
		switch f.Type {
		case compress.TypeRowFrame:
			m.rowFrameRows++
		case compress.TypeBlockRefs:
		default:
			t.Fatalf("行 %d 的 input 里装着 %s 帧", id, f.Type)
		}
	})
	m.blobRows -= m.rowFrameRows // 走块表的引用帧

	if err := models.DB.WithContext(ctx).Raw(
		`SELECT count(*), COALESCE(sum(size), 0) FROM blocks`).
		Row().Scan(&m.blocks, &m.blockRawBytes); err != nil {
		t.Fatalf("数块表失败：%v", err)
	}
	if err := models.DB.WithContext(ctx).Raw(
		`SELECT count(*), COALESCE(sum(length(data)), 0), COALESCE(sum(raw_len), 0)
		 FROM block_groups`).
		Row().Scan(&m.groups, &m.groupBytes, &m.groupRawBytes); err != nil {
		t.Fatalf("数组表失败：%v", err)
	}

	for _, pragma := range []struct {
		name string
		dst  *int64
	}{
		{"page_count", &m.pageCount},
		{"freelist_count", &m.freelistCount},
		{"auto_vacuum", &m.autoVacuum},
	} {
		if err := models.DB.WithContext(ctx).Raw("PRAGMA " + pragma.name).Row().Scan(pragma.dst); err != nil {
			t.Fatalf("读 %s 失败：%v", pragma.name, err)
		}
	}
	m.fileSize = fileSizeOf(t, path)
	return m
}

// auto_vacuum=0 时释放页只进 freelist。实测 7 GB 库 VACUUM 峰值约为库大小的两倍。
func vacuumRealDB(t *testing.T, ctx context.Context, path string) dbMeasure {
	t.Helper()
	info, err := os.Stat(path)
	if err == nil && info.Size() > 0 {
		if free, ok := freeSpace(path); ok && free < 2*info.Size() {
			t.Logf("【文件】剩余空间 %s 不足 2× 库大小（%s），跳过 VACUUM",
				humanBytesReal(free), humanBytesReal(2*info.Size()))
			return measureRealDB(t, ctx, path)
		}
	}
	started := time.Now()
	if err := models.DB.WithContext(ctx).Exec(`VACUUM`).Error; err != nil {
		t.Fatalf("VACUUM 失败：%v", err)
	}
	t.Logf("【文件】VACUUM 用了 %s", time.Since(started).Round(time.Millisecond))
	return measureRealDB(t, ctx, path)
}

// 只接受指定的副本，禁止对原始数据目录和只读参考副本运行验收。
func realDBForMigration(t *testing.T) string {
	t.Helper()
	path := os.Getenv("LLMIO_REAL_DB_COPY")
	if path == "" {
		t.Skip("未设置 LLMIO_REAL_DB_COPY，跳过真机验收")
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		t.Fatalf("路径不合法：%v", err)
	}
	lower := strings.ToLower(abs)
	if strings.HasPrefix(lower, `e:\projects\`) {
		t.Fatalf("拒绝在源目录上跑：%s——那里是原始数据，只能指向副本", abs)
	}
	if strings.HasPrefix(strings.ToLower(filepath.Base(abs)), "llmio-repaired") {
		t.Fatalf("拒绝在只读参考副本上跑：%s", abs)
	}
	if _, err := os.Stat(abs); err != nil {
		t.Fatalf("副本不存在：%v", err)
	}
	return abs
}

// query_only 是连接级设置。固定单连接，不能只依赖驱动对只读 DSN 的支持。
func restrictSourceToReads(t *testing.T, db *sql.DB) {
	t.Helper()
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	db.SetConnMaxLifetime(0)
	if _, err := db.Exec(`PRAGMA query_only = ON`); err != nil {
		db.Close()
		t.Fatalf("关闭源库写权限失败：%v", err)
	}
}

func openReadOnlySQL(t *testing.T, path string) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatalf("打开源库失败：%v", err)
	}
	restrictSourceToReads(t, db)
	return db
}

// 曾遇到传输损坏的副本。先排除坏页，避免把源库损坏判成迁移错误。
func assertSourceIntegrity(t *testing.T, src *sql.DB) int64 {
	t.Helper()
	var integrity string
	if err := src.QueryRow(`PRAGMA integrity_check`).Scan(&integrity); err != nil {
		t.Fatalf("完整性自检跑不起来：%v", err)
	}
	if integrity != "ok" {
		t.Fatalf("源库自身是坏的（%s）——先修库，再谈压缩", integrity)
	}
	var rows int64
	if err := src.QueryRow(
		`SELECT count(*) FROM chat_ios WHERE deleted_at IS NULL`).Scan(&rows); err != nil {
		t.Fatalf("数源库行数失败：%v", err)
	}
	if rows == 0 {
		t.Fatal("源库里一行 chat_ios 都没有，这份副本不对劲")
	}
	return rows
}

func prepareMigrationCopy(t *testing.T, ctx context.Context, src string, srcRows int64, dir, name string) (string, dbMeasure) {
	t.Helper()
	work := copyForMigrationNamed(t, src, dir, name)
	initLogTestDB(t, work)
	before := measureRealDB(t, ctx, work)
	if before.rows != srcRows {
		t.Fatalf("工作库 %d 行、源库 %d 行，复制没拷全", before.rows, srcRows)
	}
	return work, before
}

// 各阶段的可写工作副本必须分开，重跑不能覆盖其他阶段的中间态。
func copyForMigrationNamed(t *testing.T, src, dirName, fileName string) string {
	t.Helper()
	dir := filepath.Join(filepath.Dir(src), "..", dirName)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("建工作目录失败：%v", err)
	}
	// 每次从源库重新复制，不能复用上次已迁移的工作库。
	dst := filepath.Join(dir, fileName)
	_ = os.Remove(dst)

	started := time.Now()
	in, err := os.Open(src)
	if err != nil {
		t.Fatalf("打开源库失败：%v", err)
	}
	defer in.Close()
	out, err := os.Create(dst)
	if err != nil {
		t.Fatalf("建工作库失败：%v", err)
	}
	buf := make([]byte, 8<<20)
	if _, err := io.CopyBuffer(out, in, buf); err != nil {
		out.Close()
		t.Fatalf("复制源库失败：%v", err)
	}
	if err := out.Close(); err != nil {
		t.Fatalf("关闭工作库失败：%v", err)
	}
	t.Logf("工作副本 %s（复制用了 %s）", dst, time.Since(started).Round(time.Millisecond))
	return dst
}

func freeSpace(path string) (int64, bool) {
	n, err := diskFree(filepath.Dir(path))
	return n, err == nil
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

// 阶段 6 从 input 已迁移、响应体仍为明文的副本起跑。历史库曾在仍有
// 1.36 GiB 响应体明文时报告完成，迁移和回滚都要通过模型逐行比对三列。
//
// 跑法（源库只读，测试在它旁边复制一份工作库再动）：
//
//	$env:LLMIO_REAL_DB_COPY="D:\llmio-test\work-phase4\real.db"
//	go test ./service/ -run RealDatabaseOutputColumns -v -timeout 180m
func TestLogCompress_RealDatabaseOutputColumnsInPlace(t *testing.T) {
	srcPath := realDBForMigration(t)
	ctx := context.Background()

	src := openReadOnlySQL(t, srcPath)
	defer src.Close()
	srcRows := assertSourceIntegrity(t, src)
	srcDB := openSourceModel(t, srcPath)

	work, before := prepareMigrationCopy(t, ctx, srcPath, srcRows, "work-phase6", "output.db")
	outBefore := measureOutputColumns(t, ctx)
	if outBefore.plainRows == 0 {
		t.Skip("这份副本的响应体两列已经是压缩形态——这条验收要一份还没迁过的副本")
	}
	t.Logf("")
	t.Logf("【迁移前】input 列 %s（明文 %d 行 / 帧 %d 行）｜文件 %s",
		humanBytesReal(before.colBytes), before.textRows, before.blobRows,
		humanBytesReal(before.fileSize))
	t.Logf("【迁移前】响应体两列 %s：其中 %d 行还有明文（原始 %s）｜组 %d 个 / %s",
		humanBytesReal(outBefore.storedBytes), outBefore.plainRows,
		humanBytesReal(outBefore.plainBytes), before.groups, humanBytesReal(before.groupBytes))

	// input 的水位已到表尾，续跑无法选中旧行的响应体。
	started := time.Now()
	state := mustCompress(t, ctx, true)
	t.Logf("【迁移】用了 %s：扫 %d 行 / 改 %d 行 / 跳过 %d 行（原始 %s ⇒ %s）",
		time.Since(started).Round(time.Millisecond), state.Scanned, state.Packed, state.Skipped,
		humanBytesReal(state.BytesBefore), humanBytesReal(state.BytesAfter))

	outAfter := measureOutputColumns(t, ctx)
	left := assertRemainingPlainUnpackable(t, ctx)
	assertNoEmptyText(t, ctx)
	if left > max(outBefore.plainBytes/100, 1) {
		t.Fatalf("残留明文 %s 超过原明文的 1%%（%s）——这个量级不像是压不动，像是漏迁",
			humanBytesReal(left), humanBytesReal(outBefore.plainBytes))
	}
	t.Logf("【迁移后】响应体两列 %s（原始 %s ⇒ **%.1fx**）",
		humanBytesReal(outAfter.storedBytes), humanBytesReal(outBefore.plainBytes),
		float64(outBefore.plainBytes)/float64(max(outAfter.storedBytes, 1)))

	checked, checkedOut := verifyAllColumnsAgainstSource(t, ctx, srcDB)
	t.Logf("【核对】%d 行三列逐一相等（响应体两列解出来 %s）", checked,
		humanBytesReal(checkedOut))

	after := measureRealDB(t, ctx, work)
	t.Logf("【文件】迁移后 %s（freelist %d 页）；不 VACUUM 文件不会缩",
		humanBytesReal(after.fileSize), after.freelistCount)
	vacuumed := vacuumRealDB(t, ctx, work)
	t.Logf("【文件】VACUUM 后 %s：整库 %s ⇒ %s（%.1f%%）",
		humanBytesReal(vacuumed.fileSize), humanBytesReal(before.fileSize),
		humanBytesReal(vacuumed.fileSize),
		100*float64(vacuumed.fileSize)/float64(max(before.fileSize, 1)))

	started = time.Now()
	dstate := mustDecompress(t, ctx, true)
	t.Logf("【回滚】用了 %s：还原 %d 行", time.Since(started).Round(time.Millisecond), dstate.Packed)

	assertColumnsPlain(t, ctx)
	assertNoEmptyText(t, ctx)
	verifyAllColumnsAgainstSource(t, ctx, srcDB)
	rolled := measureRealDB(t, ctx, work)
	t.Logf("【回滚后】input 列 %s（明文 %d 行 / 帧 %d 行）｜文件 %s",
		humanBytesReal(rolled.colBytes), rolled.textRows, rolled.blobRows,
		humanBytesReal(rolled.fileSize))
}

type outputMeasure struct {
	plainRows   int64 // 至少一列还是明文的行数
	framedRows  int64 // 至少一列已是帧的行数
	plainBytes  int64 // 明文列的原文字节合计
	storedBytes int64 // 两列此刻真实占的字节（压过的算帧的大小）
}

// 沿用迁移的候选判据，避免对剩余明文的定义不一致。
func measureOutputColumns(t *testing.T, ctx context.Context) outputMeasure {
	t.Helper()
	var m outputMeasure
	q := fmt.Sprintf(`SELECT
		   COALESCE(sum(CASE WHEN %s OR %s THEN 1 ELSE 0 END), 0),
		   COALESCE(sum(CASE WHEN %s OR %s THEN 1 ELSE 0 END), 0),
		   COALESCE(sum(CASE WHEN %s THEN COALESCE(length(CAST(of_string AS BLOB)), 0) ELSE 0 END
		                  + CASE WHEN %s THEN COALESCE(length(CAST(of_string_array AS BLOB)), 0) ELSE 0 END), 0),
		   COALESCE(sum(COALESCE(length(CAST(of_string AS BLOB)), 0)
		              + COALESCE(length(CAST(of_string_array AS BLOB)), 0)), 0)
		FROM chat_ios WHERE deleted_at IS NULL`,
		ofStringPlain, ofArrayPlain, ofStringFramed, ofArrayFramed,
		ofStringPlain, ofArrayPlain)
	if err := models.DB.WithContext(ctx).Raw(q).
		Row().Scan(&m.plainRows, &m.framedRows, &m.plainBytes, &m.storedBytes); err != nil {
		t.Fatalf("量响应体两列失败：%v", err)
	}
	return m
}

// 短响应体成帧后反而更大，不能要求零明文。逐段用生产打包器复核，
// 调用方再独立限制残留字节不超过 1%，避免打包器自身故障造成假通过。
func assertRemainingPlainUnpackable(t *testing.T, ctx context.Context) int64 {
	t.Helper()
	var (
		segs    int64
		left    int64
		longest int
	)
	for _, c := range []struct{ col, filter string }{
		{"of_string", ofStringPlain},
		{"of_string_array", ofArrayPlain},
	} {
		query := fmt.Sprintf(
			`SELECT id, %s FROM chat_ios WHERE deleted_at IS NULL AND %s ORDER BY id`,
			c.col, c.filter)
		scanWorkColumn(t, ctx, query, func(id uint, raw []byte) {
			if models.PackColumnValue(raw) != nil {
				t.Fatalf("行 %d 的 %s 有 %d 字节明文，而且它**压得动**——这一行被漏掉了",
					id, c.col, len(raw))
			}
			segs++
			left += int64(len(raw))
			longest = max(longest, len(raw))
		})
	}
	t.Logf("【核对】残留明文 %d 段 / %s（最长 %d 字节）：都是压不动的短响应体，符合规则 1",
		segs, humanBytesReal(left), longest)
	return left
}

// 阶段 6 源库的 input 可能已是块引用。DecompressBytes 只解逐行帧，
// 必须让两侧的 AfterFind 各自用查询所在的事务读取各自的块表。
func openSourceModel(t *testing.T, path string) *gorm.DB {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(path),
		&gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	if err != nil {
		t.Fatalf("按读路径打开源库失败：%v", err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatalf("取源库连接失败：%v", err)
	}
	restrictSourceToReads(t, sqlDB)
	t.Cleanup(func() { _ = sqlDB.Close() })
	return db
}

func verifyAllColumnsAgainstSource(t *testing.T, ctx context.Context, srcDB *gorm.DB) (int64, int64) {
	t.Helper()
	var ids []uint
	if err := srcDB.WithContext(ctx).Raw(
		`SELECT id FROM chat_ios WHERE deleted_at IS NULL ORDER BY id`).Scan(&ids).Error; err != nil {
		t.Fatalf("读源库 id 列表失败：%v", err)
	}
	if len(ids) == 0 {
		t.Fatal("源库里一行都没有")
	}

	var seen, outSize int64
	for chunk := range slices.Chunk(ids, migrationCheckBatch) {
		src, err := gorm.G[models.ChatIO](srcDB).Where("id IN ?", chunk).Find(ctx)
		if err != nil {
			t.Fatalf("读源库行 %d..%d 失败：%v", chunk[0], chunk[len(chunk)-1], err)
		}
		if len(src) != len(chunk) {
			t.Fatalf("源库行 %d..%d 只读到 %d 行，期望 %d", chunk[0], chunk[len(chunk)-1], len(src), len(chunk))
		}
		verifyMigrationBatch(t, ctx, src, true)
		for _, s := range src {
			seen++
			outSize += int64(len(s.OfString)) + int64(len(s.OfStringArray))
		}
	}

	assertTargetRowCount(t, ctx, seen)
	return seen, outSize
}

// 旧流式响应曾留下 8,932 个空串。迁移和回滚都要将其写为 NULL，才能只靠 typeof
// 判断候选行。生产轮询不能读载荷：实测 length 扫描耗时 4.2 秒，在 DELETE 模式下阻塞写入。
func assertNoEmptyText(t *testing.T, ctx context.Context) {
	t.Helper()
	for _, col := range chatIOColumns {
		var n int64
		q := fmt.Sprintf(
			`SELECT count(*) FROM chat_ios WHERE deleted_at IS NULL AND typeof(%s) = 'text' AND %s = ''`,
			col, col)
		if err := models.DB.WithContext(ctx).Raw(q).Row().Scan(&n); err != nil {
			t.Fatalf("数 %s 的空 TEXT 行失败：%v", col, err)
		}
		if n != 0 {
			t.Fatalf("%s 还有 %d 行是零长度的 TEXT——空的该写 NULL。"+
				"TEXT 兼着「空」这个含义，状态页那条判据就非得读载荷量长度，"+
				"而那正是真机上把整站打成 500 的那 4.2 秒", col, n)
		}
	}
}

// assertColumnsPlain 断言三列都回到了明文形态（`typeof` 是 text 或 null）。
func assertColumnsPlain(t *testing.T, ctx context.Context) {
	t.Helper()
	for _, col := range chatIOColumns {
		var n int64
		q := fmt.Sprintf(
			`SELECT count(*) FROM chat_ios WHERE deleted_at IS NULL AND typeof(%s) = 'blob'`, col)
		if err := models.DB.WithContext(ctx).Raw(q).Row().Scan(&n); err != nil {
			t.Fatalf("数 %s 的帧行失败：%v", col, err)
		}
		if n != 0 {
			t.Fatalf("回滚之后 %s 还有 %d 行是 BLOB——明文按 BLOB 写回去，读路径照样读得出来，"+
				"于是这个错会一直躺着，直到下一次迁移把它当成已迁过而漏掉", col, n)
		}
	}
}

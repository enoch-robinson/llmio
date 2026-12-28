package service

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/atopos31/llmio/internal/testdb"
	"github.com/atopos31/llmio/models"
	"github.com/atopos31/llmio/pkg/compress"
	"github.com/atopos31/llmio/pkg/env"
	"gorm.io/gorm"
)

func logEqual[T comparable](t *testing.T, field string, got, want T) {
	t.Helper()
	if got != want {
		t.Fatalf("%s = %v，期望 %v", field, got, want)
	}
}

func requireMaintenanceError(t *testing.T, operation string, err, want error) {
	t.Helper()
	if !errors.Is(err, want) {
		t.Fatalf("%s：期望错误 %v，实得 %v", operation, want, err)
	}
}

var emptyLogDB []byte

func setupLogCompressTestDB(t *testing.T) *gorm.DB {
	t.Helper()
	path := filepath.Join(t.TempDir(), "service-compress.db")
	// 只复用关库后的空库文件；每个副本仍须经 Init 重置按组 ID 索引的块缓存。
	if !env.GetWithDefault(models.WALEnv, false) {
		if emptyLogDB == nil {
			emptyLogDB = snapshotEmptyLogDB(t, path)
		} else {
			requireNoError(t, os.WriteFile(path, emptyLogDB, 0o600))
		}
	}
	return initLogTestDB(t, path)
}

func snapshotEmptyLogDB(t *testing.T, path string) []byte {
	t.Helper()
	restore := testdb.SaveGlobals()
	defer restore()
	models.Init(t.Context(), path)
	testdb.Close(t, models.DB)
	data, err := os.ReadFile(path)
	requireNoError(t, err)
	return data
}

func initLogTestDB(t *testing.T, path string) *gorm.DB {
	t.Helper()
	restore := testdb.SaveGlobals()
	models.Init(context.Background(), path)
	db := models.DB
	t.Cleanup(func() {
		deferPackHotPath.Store(false)
		restore()
		testdb.Close(t, db)
	})
	return db
}

// 裸 SQL 绕开写入钩子，回拨时间让历史明文越过冷静期。
func seedPlaintextRows(t *testing.T, ctx context.Context, bodies [][]byte, age time.Duration) []uint {
	t.Helper()
	// 同一用例可能分次造数，只回读这批新插入的行。
	db := models.DB.WithContext(ctx)
	var before uint
	requireNoError(t, db.Raw(`SELECT COALESCE(MAX(id), 0) FROM chat_ios`).Row().Scan(&before))

	when := time.Now().Add(-age)
	requireNoError(t, db.Transaction(func(tx *gorm.DB) error {
		for i, b := range bodies {
			if err := tx.Exec(`INSERT INTO chat_ios (created_at, updated_at, log_id, input) VALUES (?, ?, ?, ?)`,
				when, when, i+1, string(b)).Error; err != nil {
				return err
			}
		}
		return nil
	}))

	var ids []uint
	requireNoError(t, db.Raw(`SELECT id FROM chat_ios WHERE id > ? ORDER BY id`, before).
		Scan(&ids).Error)
	logEqual(t, "新插入行数", len(ids), len(bodies))
	return ids
}

func seedBigRows(t *testing.T, ctx context.Context, first, count, size int) []uint {
	t.Helper()
	bodies := make([][]byte, count)
	for i := range bodies {
		bodies[i] = bigRow(first+i, size)
	}
	return seedPlaintextRows(t, ctx, bodies, time.Hour)
}

func setupBigRows(t *testing.T, first, count, size int) []uint {
	t.Helper()
	setupLogCompressTestDB(t)
	return seedBigRows(t, t.Context(), first, count, size)
}

type logRows map[uint]models.ChatIO

func readBack(t *testing.T, ctx context.Context, ids ...uint) logRows {
	t.Helper()
	query := gorm.G[models.ChatIO](models.DB).Order("id")
	if len(ids) > 0 {
		query = query.Where("id IN ?", ids)
	}
	rows, err := query.Find(ctx)
	requireNoError(t, err)
	out := make(logRows, len(rows))
	for _, row := range rows {
		if len(ids) == 0 {
			row.Input = bytes.Clone(row.Input)
		}
		out[row.ID] = row
	}
	return out
}

func (rows logRows) checkInput(t *testing.T, id uint, want []byte) {
	t.Helper()
	row, ok := rows[id]
	if !ok || !bytes.Equal(row.Input, want) {
		t.Fatalf("行 %d 的 input 还原不一致：存在=%t，%d 字节 → %d 字节", id, ok, len(want), len(row.Input))
	}
}

func (rows logRows) checkOutputs(t *testing.T, id uint, text string, array []string) {
	t.Helper()
	row, ok := rows[id]
	if !ok || row.OfString != text {
		t.Fatalf("行 %d 的 of_string 还原不一致：存在=%t，%d 字节 → %d 字节", id, ok, len(text), len(row.OfString))
	}
	if !reflect.DeepEqual(row.OfStringArray, array) {
		t.Fatalf("行 %d 的 of_string_array 还原不一致：%d 段（nil=%t）→ %d 段（nil=%t）",
			id, len(array), array == nil, len(row.OfStringArray), row.OfStringArray == nil)
	}
}

func assertInputsUnchanged(t *testing.T, ctx context.Context, before logRows) {
	t.Helper()
	after := readBack(t, ctx)
	for id, want := range before {
		after.checkInput(t, id, want.Input)
	}
}

// AfterFind 会解码，不能用模型读回值判断列是 TEXT 还是 BLOB。
func colShapeOf(t *testing.T, id uint, column string) (string, []byte) {
	t.Helper()
	var typ string
	var raw []byte
	q := fmt.Sprintf(`SELECT typeof(%s), %s FROM chat_ios WHERE id = ?`, column, column)
	requireNoError(t, models.DB.Raw(q, id).Row().Scan(&typ, &raw))
	return typ, raw
}

func assertColumnType(t *testing.T, id uint, column, want string) []byte {
	t.Helper()
	typ, raw := colShapeOf(t, id, column)
	logEqual(t, fmt.Sprintf("行 %d 的 %s", id, column), typ, want)
	return raw
}

func assertInputType(t *testing.T, ids []uint, want string) {
	t.Helper()
	for _, id := range ids {
		assertColumnType(t, id, "input", want)
	}
}

// Scanned/Packed 是累计值，不能证明续跑幂等；要比较原始字节和块表规模。
func rawSnapshot(t *testing.T) string {
	t.Helper()
	var snapshot string
	requireNoError(t, models.DB.WithContext(t.Context()).Raw(`
		SELECT coalesce(group_concat(id || '/' || typeof(input) || '/' || hex(input), ';' ORDER BY id), '')
		    || '|blocks=' || (SELECT count(*) FROM blocks)
		    || ' groups=' || (SELECT count(*) FROM block_groups)
		FROM chat_ios`).Row().Scan(&snapshot))
	return snapshot
}

func mustMigrate(t *testing.T, mode *compressMode, full bool) *models.LogCompressState {
	t.Helper()
	run := RunLogCompress
	if mode == modeUnpack {
		run = RunLogDecompress
	}
	state, err := run(t.Context(), full)
	requireNoError(t, err)
	if state.Status != compressDone {
		t.Fatalf("%s 状态 %q，期望 %q（%s）", mode, state.Status, compressDone, state.LastError)
	}
	return state
}

func savePackState(t *testing.T, state models.LogCompressState) {
	t.Helper()
	requireNoError(t, saveLogConfig(t.Context(), modePack.key, &state))
}

func mustPackState(t *testing.T) *models.LogCompressState {
	t.Helper()
	state, err := GetLogCompressState(t.Context())
	requireNoError(t, err)
	return state
}

// 各行必须难压缩且互不重复，避免逐行压缩或去重掩盖组打包行为。
func bigRow(i, n int) []byte {
	out := make([]byte, n)
	var x uint64 = 0x2545F4914F6CDD1D + uint64(i)*0x9E3779B97F4A7C15
	for j := range out {
		x = x*6364136223846793005 + 1442695040888963407
		out[j] = byte(x >> 33)
	}
	return out
}

func TestLogCompress_MigratesAndIsIdempotent(t *testing.T) {
	setupLogCompressTestDB(t)
	ctx := t.Context()
	bodies := [][]byte{
		bigRow(1, 64<<10),
		bigRow(2, 48<<10),
		[]byte(strings.Repeat("小的、可压的历史行 ", 100)),
		[]byte("短"),
	}
	if n := len(bodies[2]); n >= models.BlockChunkAvg {
		t.Fatalf("逐行帧样本有 %d 字节，必须小于分块阈值 %d", n, models.BlockChunkAvg)
	}
	ids := seedPlaintextRows(t, ctx, bodies, time.Hour)

	before := readBack(t, ctx)
	state := mustMigrate(t, modePack, false)
	var original int64
	for _, body := range bodies {
		original += int64(len(body))
	}
	logEqual(t, "BytesTotal", state.BytesTotal, original)
	logEqual(t, "BytesBefore", state.BytesBefore, original)
	logEqual(t, "TotalRows", state.TotalRows, int64(len(bodies)))
	logEqual(t, "Scanned", state.Scanned, int64(len(bodies)))
	// 最后一行比帧头还短，应计为已扫描但跳过。
	logEqual(t, "Packed", state.Packed, 3)
	logEqual(t, "Skipped", state.Skipped, 1)
	if state.BytesAfter >= state.BytesBefore {
		t.Fatalf("迁移后 %d 字节，迁移前 %d 字节——没省",
			state.BytesAfter, state.BytesBefore)
	}

	assertInputsUnchanged(t, ctx, before)
	for i, want := range []compress.Type{compress.TypeBlockRefs, compress.TypeBlockRefs, compress.TypeRowFrame} {
		raw := assertColumnType(t, ids[i], "input", "blob")
		frame, err := compress.Unmarshal(raw)
		requireNoError(t, err)
		logEqual(t, fmt.Sprintf("行 %d 的帧类型", ids[i]), frame.Type, want)
	}
	assertColumnType(t, ids[3], "input", "text")

	snap := rawSnapshot(t)

	again := mustMigrate(t, modePack, false)
	logEqual(t, "LastID", again.LastID, state.LastID)
	logEqual(t, "续跑快照相同", rawSnapshot(t) == snap, true)

	// full 清零水位，此时只能靠列形态防止二次压缩。
	full := mustMigrate(t, modePack, true)
	logEqual(t, "Packed", full.Packed, 0)
	logEqual(t, "全量重扫快照相同", rawSnapshot(t) == snap, true)
}

// 迁移刷新 updated_at 会让回滚的冷静期过滤器误判半成品。
func TestLogCompress_DoesNotTouchUpdatedAt(t *testing.T) {
	id := setupBigRows(t, 7, 1, 32<<10)[0]
	updatedAt := func() string {
		t.Helper()
		var stamp string
		requireNoError(t, models.DB.Raw("SELECT updated_at FROM chat_ios WHERE id = ?", id).Row().Scan(&stamp))
		return stamp
	}
	before := updatedAt()
	mustMigrate(t, modePack, false)
	logEqual(t, "updated_at", updatedAt(), before)
}

// 冷静期必须挡住"刚被写过"的行。它挡的是写路径的中间态：
// `Create` 已经把请求体写进去了、补响应体的 `Updates` 还没发。
func TestLogCompress_QuiesceSkipsFreshRows(t *testing.T) {
	setupLogCompressTestDB(t)
	ctx := t.Context()
	fresh := seedPlaintextRows(t, ctx, [][]byte{bigRow(1, 32<<10)}, 0)
	old := seedPlaintextRows(t, ctx, [][]byte{bigRow(2, 32<<10)}, 2*time.Hour)

	requireNoError(t, SaveLogCompressPolicy(ctx, &models.LogCompressPolicy{Enabled: true, QuiesceSec: 3600}))

	state := mustMigrate(t, modePack, false)
	logEqual(t, "Scanned", state.Scanned, 1)
	assertInputType(t, fresh, "text")
	assertInputType(t, old, "blob")
}

// 进程中断后，库里保留 running 和上一次提交的水位。
func TestLogCompress_ResumesFromWatermark(t *testing.T) {
	const rows, size = 6, 16 << 10
	const full = rows * size
	ids := setupBigRows(t, 100, rows, size)
	savePackState(t, models.LogCompressState{
		Status: compressRunning, LastID: ids[2], Scanned: 3,
		BytesBefore: 3 * size, BytesTotal: full,
	})

	got := mustMigrate(t, modePack, false)
	logEqual(t, "Scanned", got.Scanned, 6)
	logEqual(t, "Packed", got.Packed, 3)
	logEqual(t, "BytesTotal", got.BytesTotal, full)
	logEqual(t, "BytesBefore", got.BytesBefore, full)
	assertInputType(t, ids[:3], "text")
	assertInputType(t, ids[3:], "blob")
}

// 水位必须随整批回滚，否则重启会永久跳过未迁移的行。
func TestLogCompress_FailedBatchRollsBackWatermark(t *testing.T) {
	ids := setupBigRows(t, 200, 3, 32<<10)
	requireNoError(t, models.DB.Exec(`ALTER TABLE blocks RENAME TO blocks_broken`).Error)
	for attempt := 1; attempt <= compressMaxAttempts; attempt++ {
		if _, err := RunLogCompress(t.Context(), false); err == nil {
			t.Fatalf("块表缺失，第 %d 次迁移却报成功", attempt)
		}
		st := mustPackState(t)
		logEqual(t, "LastID", st.LastID, 0)
		logEqual(t, "Attempts", st.Attempts, attempt)
		logEqual(t, "记录错误", st.LastError != "", true)
		want := compressRunning
		if attempt == compressMaxAttempts {
			want = compressFailed
		}
		logEqual(t, "Status", st.Status, want)
	}
	assertInputType(t, ids, "text")
}

func TestLogCompress_WatermarkWriteFailureRollsBackData(t *testing.T) {
	ids := setupBigRows(t, 10, 2, 32<<10)
	ctx := t.Context()
	writeRawColumn(t, ctx, ids[0], "of_string", strings.Repeat("output", 1000))
	before := rawSnapshot(t)
	requireNoError(t, models.DB.Exec("CREATE TRIGGER reject_progress BEFORE UPDATE ON configs "+
		"WHEN NEW.key = 'log_compress_state' AND json_extract(NEW.value, '$.last_id') > 0 "+
		"BEGIN SELECT RAISE(ABORT, 'reject progress'); END").Error)
	state, err := RunLogCompress(ctx, false)
	if err == nil || !strings.Contains(err.Error(), "reject progress") {
		t.Fatalf("未触发批末故障：%v", err)
	}
	logEqual(t, "未提交水位", state.LastID, 0)
	logEqual(t, "未提交计数", state.Scanned, 0)
	logEqual(t, "持久化水位", mustPackState(t).LastID, 0)
	assertColumnType(t, ids[0], "of_string", "text")
	if rawSnapshot(t) != before {
		t.Fatal("水位写入失败后输入列、块或组仍有改动")
	}
}

// 用维护锁挡住首批提交；响应结束、并发请求被拒都不能释放当前任务的占位。
func TestStartLogCompress_ReservesBeforeReturning(t *testing.T) {
	ids := setupBigRows(t, 1, 1, 64<<10)
	startBlocked := func(start func(context.Context, bool) error, full bool) {
		t.Helper()
		ctx, cancel := context.WithCancel(t.Context())
		maintenanceMu.Lock()
		defer maintenanceMu.Unlock()
		err := start(ctx, full)
		cancel()
		requireNoError(t, err)
		logEqual(t, "返回即占位", CompressRunning(), true)
		_, err = RunLogCompress(t.Context(), false)
		requireMaintenanceError(t, "同步迁移", err, ErrCompressRunning)
		_, err = RunLogDecompress(t.Context(), true)
		requireMaintenanceError(t, "同步回滚", err, ErrCompressRunning)
		requireMaintenanceError(t, "后台迁移", StartLogCompress(t.Context(), false), ErrCompressRunning)
		requireMaintenanceError(t, "后台回滚", StartLogDecompress(t.Context(), true), ErrCompressRunning)
		logEqual(t, "拒绝后仍占位", CompressRunning(), true)
	}
	t.Cleanup(func() { awaitCompressIdleForTest(t) })
	startBlocked(StartLogCompress, false)
	awaitCompressIdleForTest(t)
	assertInputType(t, ids, "blob")
	startBlocked(StartLogDecompress, true)
	awaitCompressIdleForTest(t)
	assertInputType(t, ids, "text")
}

func TestStartLogCompress_ReleasesReservationWhenRunFails(t *testing.T) {
	db := setupLogCompressTestDB(t)
	// 占位不读库；让后台读取策略失败，验证失败路径也释放占位。
	testdb.Close(t, db)
	requireNoError(t, StartLogCompress(t.Context(), false))
	awaitCompressIdleForTest(t)
}

func awaitCompressIdleForTest(t *testing.T) {
	t.Helper()
	waitUntil(t, 5*time.Second, func() bool { return !CompressRunning() }, "后台迁移 5 秒还没退出")
}

// 首批提交后再请求暂停，检查已提交的水位。
func TestLogCompress_PausesBetweenBatches(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := t.Context()
		ids := setupBigRows(t, 300, 3, 24<<10)
		requireNoError(t, SaveLogCompressPolicy(ctx, &models.LogCompressPolicy{
			Enabled: true, BatchRows: 1, BatchIntervalMs: 700,
		}))
		requireNoError(t, StartLogCompress(ctx, false))
		synctest.Wait()
		logEqual(t, "首批水位", mustPackState(t).LastID, ids[0])
		_, err := PauseLogCompress(ctx)
		requireNoError(t, err)
		synctest.Wait()
		logEqual(t, "暂停即退出", CompressRunning(), false)
		policy, err := GetLogCompressPolicy(ctx)
		requireNoError(t, err)
		logEqual(t, "策略启用", policy.Enabled, true)
		scheduleCompress(ctx)
		paused := mustPackState(t)
		logEqual(t, "落盘状态", paused.Status, compressPaused)
		logEqual(t, "调度未推进水位", paused.LastID, ids[0])

		// 手动续跑剩余两批，包括末批在内都须停顿。
		start := time.Now()
		mustMigrate(t, modePack, false)
		logEqual(t, "两次批间停顿", time.Since(start), 1400*time.Millisecond)
		assertInputType(t, ids, "blob")
	})
}

func TestLogCompress_PausePersistsWithoutRunning(t *testing.T) {
	setupLogCompressTestDB(t)
	savePackState(t, models.LogCompressState{Status: compressRunning, LastID: 7})

	got, err := PauseLogCompress(t.Context())
	requireNoError(t, err)
	logEqual(t, "Status", got.Status, compressPaused)
	if saved := mustPackState(t); saved.Status != compressPaused || saved.LastID != 7 {
		t.Fatalf("空闲时暂停没有保留状态和水位：%+v", saved)
	}
}

// L2 降级要逐字节还原，并落回 TEXT；明文误存成 BLOB 也能解码，却会被下一次迁移漏掉。
func TestLogCompress_DecompressRoundTrip(t *testing.T) {
	setupLogCompressTestDB(t)
	ctx := t.Context()
	bodies := [][]byte{
		bigRow(1, 96<<10),
		bigRow(2, 40<<10),
		[]byte(strings.Repeat("中文与 emoji 🚀 混排的小行 ", 400)),
		// SQLite 的 length(TEXT) 遇 NUL 截断；NUL 打头和非法 UTF-8 也必须入选并逐字节还原。
		append([]byte{0x00, 0xff, 0xfe}, []byte(strings.Repeat("x\x00y", 5000))...),
	}
	ids := seedPlaintextRows(t, ctx, bodies, time.Hour)
	before := readBack(t, ctx)

	mustMigrate(t, modePack, false)
	assertInputType(t, ids, "blob")

	st := mustMigrate(t, modeUnpack, true)
	logEqual(t, "Packed", st.Packed, int64(len(bodies)))

	assertInputsUnchanged(t, ctx, before)
	assertInputType(t, ids, "text")
	// 全量回滚后若沿用旧水位，再迁移会漏掉前面的行却仍报 done。
	packed := mustPackState(t)
	logEqual(t, "LastID", packed.LastID, 0)
	logEqual(t, "Status", packed.Status, compressIdle)
	mustMigrate(t, modePack, false)
	assertInputType(t, ids, "blob")
	assertInputsUnchanged(t, ctx, before)
}

func seedMigratedInputs(t *testing.T, sizes ...int) []uint {
	t.Helper()
	setupLogCompressTestDB(t)
	bodies := make([][]byte, len(sizes))
	for i, size := range sizes {
		bodies[i] = bigRow(i+1, size)
	}
	ids := seedPlaintextRows(t, t.Context(), bodies, time.Hour)
	mustMigrate(t, modePack, false)
	assertInputType(t, ids, "blob")
	return ids
}

// 部分回滚只覆盖水位之后的帧，不能让后续迁移从零重扫。
func TestLogCompress_PartialRollbackKeepsPackWatermark(t *testing.T) {
	ids := seedMigratedInputs(t, 96<<10, 40<<10)
	packed := mustPackState(t)
	if packed.LastID == 0 {
		t.Fatalf("迁移之后水位仍是 0，这条测试要验的东西不成立")
	}

	mustMigrate(t, modeUnpack, false)
	after := mustPackState(t)
	logEqual(t, "LastID", after.LastID, packed.LastID)
	assertInputType(t, ids, "text")

	// 全量收尾若无法复位压缩水位，不能只写入回滚完成回执。
	requireNoError(t, models.DB.Exec(`CREATE TRIGGER reject_reset BEFORE UPDATE ON configs
		WHEN NEW.key = 'log_compress_state' AND json_extract(NEW.value, '$.status') = 'idle'
		BEGIN SELECT RAISE(ABORT, 'reject reset'); END`).Error)
	if _, err := RunLogDecompress(t.Context(), true); err == nil || !strings.Contains(err.Error(), "reject reset") {
		t.Fatalf("未触发水位复位故障：%v", err)
	}
	receipt, err := GetLogDecompressState(t.Context())
	requireNoError(t, err)
	logEqual(t, "未完成回滚", receipt.Status, compressRunning)
	logEqual(t, "原水位", mustPackState(t).LastID, packed.LastID)
}

// 逐行封组只有 24 KiB，低于 flate 的 32 KiB 窗口；批量打包应接近 256 KiB。
func TestLogCompress_PacksGroupsInBatches(t *testing.T) {
	const rows, each = 32, 24 << 10
	setupBigRows(t, 400, rows, each)
	requireNoError(t, SaveLogCompressPolicy(t.Context(), &models.LogCompressPolicy{
		Enabled: true, BatchRows: rows, BatchBytes: 1 << 30, QuiesceSec: 0,
	}))

	mustMigrate(t, modePack, false)

	var groups, totalRaw, maxRaw int64
	requireNoError(t, models.DB.Raw(`SELECT count(*), COALESCE(sum(raw_len),0), COALESCE(max(raw_len),0)
		FROM block_groups`).Row().Scan(&groups, &totalRaw, &maxRaw))
	if groups == 0 {
		t.Fatal("批量迁移没有生成任何组")
	}
	if want := int64(rows * each / (256 << 10)); groups > want+1 {
		t.Fatalf("迁完之后有 %d 个组，批量打包应当只要 %d 个左右——是不是又变回逐行封组了",
			groups, want)
	}
	if groups >= rows {
		t.Fatalf("组数 %d ≥ 行数 %d：完全没有打包", groups, rows)
	}
	if avg := totalRaw / groups; avg < 128<<10 {
		t.Fatalf("平均一组只有 %d 原始字节，远低于 256 KiB 的目标——打包没起作用", avg)
	}
}

func TestCleanLogsBusyWhenMigrationHoldsLock(t *testing.T) {
	setupLogCompressTestDB(t)
	maintenanceMu.Lock()
	defer maintenanceMu.Unlock()

	_, err := CleanLogsByDays(t.Context(), 30)
	requireMaintenanceError(t, "维护锁被占时清理日志", err, ErrMaintenanceBusy)
}

func checkInvalidConfig[T any](t *testing.T, key string, read func(context.Context) (*T, error)) {
	t.Helper()
	t.Run(key, func(t *testing.T) {
		setupLogCompressTestDB(t)
		requireNoError(t, models.SaveConfigValue(t.Context(), key, "{不是 JSON"))
		if _, err := read(t.Context()); err == nil {
			t.Fatalf("%s 损坏却未报错", key)
		}
	})
}

func TestLogCompress_CorruptConfig(t *testing.T) {
	checkInvalidConfig(t, models.KeyLogCompressPolicy, GetLogCompressPolicy)
	checkInvalidConfig(t, models.KeyLogCompressState, GetLogCompressState)
	checkInvalidConfig(t, models.KeyLogDecompressState, GetLogDecompressState)
	checkInvalidConfig(t, models.KeyLogReclaimState, GetLogReclaimState)
	checkInvalidConfig(t, models.KeyLogReclaimPolicy, GetLogReclaimPolicy)
}

func TestLogCompressPolicy_Clamps(t *testing.T) {
	setupLogCompressTestDB(t)
	defaults := models.LogCompressPolicy{BatchRows: defaultCompressBatchRows, BatchBytes: defaultCompressBatchBytes}
	check := func(name string, input, want models.LogCompressPolicy) {
		t.Run(name, func(t *testing.T) {
			requireNoError(t, SaveLogCompressPolicy(t.Context(), &input))
			got, err := GetLogCompressPolicy(t.Context())
			requireNoError(t, err)
			logEqual(t, name, *got, want)
		})
	}
	check("全零：前两项回默认，冷静期保持 0", models.LogCompressPolicy{}, defaults)
	check("超上限拉回",
		models.LogCompressPolicy{BatchRows: 1 << 20, BatchBytes: 1 << 40, QuiesceSec: 1 << 20, BatchIntervalMs: 1 << 20},
		models.LogCompressPolicy{BatchRows: 4096, BatchBytes: 1 << 30, QuiesceSec: 86400, BatchIntervalMs: 5000})
	check("负数回默认", models.LogCompressPolicy{BatchRows: -1, BatchBytes: -1, QuiesceSec: -1, BatchIntervalMs: -1}, defaults)
	check("批间停顿 0 保持 0", models.LogCompressPolicy{BatchIntervalMs: 0}, defaults)
}

func TestSleepBetweenBatches(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		run := newBatchRun("compress")
		check := func(delay, want time.Duration) {
			t.Helper()
			start := time.Now()
			logEqual(t, "正常到期", run.wait(ctx, delay), delay == want)
			logEqual(t, "等待时长", time.Since(start), want)
		}
		check(0, 0)
		check(time.Second, time.Second)
		time.AfterFunc(time.Millisecond, run.stop)
		check(time.Second, time.Millisecond)
		run.stop()
		check(time.Second, 0)
		run = newBatchRun("compress")
		time.AfterFunc(time.Millisecond, cancel)
		check(time.Second, time.Millisecond)
	})
}

func TestVerifyBackup(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "llmio.db")

	logEqual(t, "文件不存在", VerifyBackup(path, 100).Source, "missing")
	requireNoError(t, os.WriteFile(path, make([]byte, 50), 0o644))
	logEqual(t, "文件过小", VerifyBackup(path, 100).Source, "stale")
	logEqual(t, "与库等大", VerifyBackup(path, 50).Source, "manual")
	rec := VerifyBackup(path, 10)
	logEqual(t, "Source", rec.Source, "manual")
	if rec.Size != 50 || rec.MTime == "" {
		t.Fatalf("备份存证不完整：%+v", rec)
	}
}

func TestLogCompress_EmptyDatabaseIsNotAnError(t *testing.T) {
	setupLogCompressTestDB(t)
	state := mustMigrate(t, modePack, false)
	logEqual(t, "Scanned", state.Scanned, 0)
}

func TestLogCompress_LeavesEmptyInputAlone(t *testing.T) {
	setupLogCompressTestDB(t)
	ids := seedPlaintextRows(t, t.Context(), [][]byte{[]byte("")}, time.Hour)
	requireNoError(t, models.DB.Exec(
		`INSERT INTO chat_ios (created_at, updated_at, log_id, input) VALUES (?, ?, 1, NULL)`,
		time.Now().Add(-time.Hour), time.Now().Add(-time.Hour)).Error)
	mustMigrate(t, modePack, false)
	typ, _ := colShapeOf(t, ids[0], "input")
	if typ != "text" && typ != "null" {
		t.Fatalf("空行被改成了 %q", typ)
	}
}

// 裸写保留 updated_at，避免候选行重入冷静期。string、[]byte、nil 分别落为 TEXT、BLOB、NULL。
func writeRawColumn(t *testing.T, ctx context.Context, id uint, column string, value any) {
	t.Helper()
	q := fmt.Sprintf(`UPDATE chat_ios SET %s = ? WHERE id = ?`, column)
	requireNoError(t, models.DB.WithContext(ctx).Exec(q, value, id).Error)
}

// 请求体已压缩，响应体仍可能是明文。
func TestLogCompress_MigratesOutputColumns(t *testing.T) {
	ctx := t.Context()
	ids := seedMigratedInputs(t, 96<<10, 40<<10, 72<<10)

	text := strings.Repeat("响应体里的大段中文与 emoji 🚀 混排 ", 3000)
	array := `["` + text + `","第二段"]`
	writeRawColumn(t, ctx, ids[0], "of_string", text)
	writeRawColumn(t, ctx, ids[0], "of_string_array", array)
	writeRawColumn(t, ctx, ids[1], "of_string", text) // 另一列留 NULL
	writeRawColumn(t, ctx, ids[2], "of_string", "")   // 空串：历史形态，会被归一化成 NULL
	writeRawColumn(t, ctx, ids[2], "of_string_array", array)

	logEqual(t, "完成后人工重扫", ShouldRescanFromZero(ctx), true)
	wantBytes := int64(2*len(text) + 2*len(array))
	logEqual(t, "响应明文字节", measureOutputColumns(t, ctx).plainBytes, wantBytes)
	st := mustMigrate(t, modePack, true)
	got := readBack(t, ctx)
	check := func(id uint, stringType, arrayType, wantText string, wantArray []string) {
		t.Helper()
		raw := assertColumnType(t, id, "of_string", stringType)
		assertColumnType(t, id, "of_string_array", arrayType)
		if stringType == "null" {
			logEqual(t, "空 of_string 字节", len(raw), 0)
		}
		got.checkOutputs(t, id, wantText, wantArray)
	}
	check(ids[0], "blob", "blob", text, []string{text, "第二段"})
	check(ids[1], "blob", "null", text, nil)
	check(ids[2], "null", "blob", "", []string{text, "第二段"})
	logEqual(t, "BytesBefore", st.BytesBefore, wantBytes)
	logEqual(t, "BytesTotal", st.BytesTotal, wantBytes)
	assertNoEmptyText(t, ctx)
}

func packOutputRow(t *testing.T, text, array string) uint {
	t.Helper()
	id := setupBigRows(t, 1, 1, 96<<10)[0]
	writeRawColumn(t, t.Context(), id, "of_string", text)
	writeRawColumn(t, t.Context(), id, "of_string_array", array)
	mustMigrate(t, modePack, true)
	return id
}

// 旧流式响应可能只在数组列有正文；空串必须归一化为 NULL，否则 typeof 会一直判为待迁移。
func TestLogCompress_NormalizesEmptyOutputColumn(t *testing.T) {
	id := packOutputRow(t, "", `["`+strings.Repeat("分片内容 🚀 ", 2000)+`"]`)

	assertColumnType(t, id, "of_string", "null")
	assertColumnType(t, id, "input", "blob")

	logEqual(t, "归一化后待迁移", mustDBStats(t).PendingRows, 0)
}

func TestLogCompress_DecompressRestoresOutputColumns(t *testing.T) {
	text := strings.Repeat("回滚这一趟要逐字节比对 🚀 ", 2000)
	array := `["` + text + `"]`
	id := packOutputRow(t, text, array)

	for _, col := range []string{"input", "of_string", "of_string_array"} {
		assertColumnType(t, id, col, "blob")
	}

	mustMigrate(t, modeUnpack, true)
	assertColumnsPlain(t, t.Context())
	assertColumnType(t, id, "input", "text")
	for col, want := range map[string]string{"of_string": text, "of_string_array": array} {
		if raw := assertColumnType(t, id, col, "text"); string(raw) != want {
			t.Fatalf("回滚后 %s 与原字节不一致：%d 字节 vs %d", col, len(raw), len(want))
		}
	}
}

// 仅人工入口在 done 后全量重扫；调度器每 30 秒续跑，不能套用这条规则。
func TestShouldRescanFromZero(t *testing.T) {
	db := setupLogCompressTestDB(t)
	ctx := t.Context()
	logEqual(t, "未迁移", ShouldRescanFromZero(ctx), false)
	seedBigRows(t, ctx, 1, 1, 8<<10)
	mustMigrate(t, modePack, false)
	logEqual(t, "迁移结束", ShouldRescanFromZero(ctx), true)
	testdb.Close(t, db)
	logEqual(t, "状态不可读", ShouldRescanFromZero(ctx), false)
}

func TestLogCompress_DecompressStopsOnCorruptOutputFrame(t *testing.T) {
	ids := setupBigRows(t, 1, 1, 8<<10)
	ctx := t.Context()

	frame := models.PackColumnValue([]byte(strings.Repeat("响应体明文 ", 500)))
	if frame == nil {
		t.Fatal("前置条件不成立：造不出帧")
	}
	// 帧头留着、载荷截掉一截：magic 认得出，内容解不开。
	writeRawColumn(t, ctx, ids[0], "of_string", frame[:len(frame)-3])

	if _, err := RunLogDecompress(ctx, true); err == nil {
		t.Fatal("坏帧被放过了——回滚会报\"已完成\"，而这一列还留在帧形态")
	}
}

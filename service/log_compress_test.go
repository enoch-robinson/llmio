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

type logTestDB struct {
	db         *gorm.DB
	stopWorker func()
}

func setupLogCompressTestDB(t *testing.T) *gorm.DB {
	t.Helper()
	return newLogTestDB(t).db
}

var emptyLogDB []byte

func newLogTestDB(t *testing.T) *logTestDB {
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

func initLogTestDB(t *testing.T, path string) *logTestDB {
	t.Helper()
	restore := testdb.SaveGlobals()
	models.Init(context.Background(), path)
	fixture := &logTestDB{db: models.DB}
	clearCompressSignals()
	t.Cleanup(func() {
		// 分开注册的 Cleanup 在 Fatal 后仍会执行，退出超时不能继续关库或清占位。
		if fixture.stopWorker != nil {
			fixture.stopWorker()
		}
		clearCompressSignals()
		deferPackHotPath.Store(false)
		restore()
		testdb.Close(t, fixture.db)
	})
	return fixture
}

func awaitWorkerExit(t *testing.T, done <-chan struct{}, limit time.Duration, task string) {
	t.Helper()
	select {
	case <-done:
	case <-time.After(limit):
		t.Fatalf("%s 等待 %s 后仍未退出", task, limit)
	}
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
	ids := setupBigRows(t, 100, 6, 16<<10)
	savePackState(t, models.LogCompressState{Status: compressRunning, LastID: ids[2], Scanned: 3})

	got := mustMigrate(t, modePack, false)
	logEqual(t, "Scanned", got.Scanned, 6)
	logEqual(t, "Packed", got.Packed, 3)
	assertInputType(t, ids[:3], "text")
	assertInputType(t, ids[3:], "blob")
}

// 压缩比的分子在起跑时按全表计算，包括压不动的明文。
func TestLogCompress_MeasuresOriginalTotalOnFreshRun(t *testing.T) {
	setupLogCompressTestDB(t)
	bodies := [][]byte{
		bigRow(1, 64<<10),
		bigRow(2, 32<<10),
		[]byte("短"), // 逐行帧光帧头就 16 字节，比原文还大 ⇒ 留明文
	}
	seedPlaintextRows(t, t.Context(), bodies, time.Hour)

	var want int64
	for _, b := range bodies {
		want += int64(len(b))
	}

	state := mustMigrate(t, modePack, false)
	logEqual(t, "BytesTotal", state.BytesTotal, want)
	logEqual(t, "BytesBefore", state.BytesBefore, want)
}

// 续跑只能量到水位后的明文，重算会低估原文总量。
func TestLogCompress_KeepsOriginalTotalAcrossResumes(t *testing.T) {
	const rows, size = 6, 16 << 10
	const full = rows * size
	ids := setupBigRows(t, 300, rows, size)
	savePackState(t, models.LogCompressState{
		Status: compressRunning, LastID: ids[2], Scanned: 3,
		BytesBefore: full, BytesTotal: full,
	})

	got := mustMigrate(t, modePack, false)
	logEqual(t, "BytesTotal", got.BytesTotal, full)
}

// 旧格式没有 bytes_total，水位在表尾时即使没有候选行也要补齐。
func TestLogCompress_BackfillsLegacyTotalOnResume(t *testing.T) {
	const legacyBefore = 4242
	ids := setupBigRows(t, 1, 2, 16<<10)
	savePackState(t, models.LogCompressState{
		Status: compressDone, LastID: ids[1], Scanned: 2, Packed: 2,
		BytesBefore: legacyBefore,
	})

	got := mustMigrate(t, modePack, false)
	logEqual(t, "BytesTotal", got.BytesTotal, legacyBefore)
}

// 已完成的旧库应能直接显示压缩比，无需用户重新迁移。
func TestLogCompress_ReadBackfillsLegacyTotalWithoutRerun(t *testing.T) {
	setupLogCompressTestDB(t)
	const legacyBefore = 6058628881
	savePackState(t, models.LogCompressState{
		Status: compressDone, LastID: 12530, Scanned: 12483, Packed: 12468,
		BytesBefore: legacyBefore,
	})
	got := mustPackState(t)
	logEqual(t, "BytesTotal", got.BytesTotal, legacyBefore)
}

// 未完成时 bytes_before 仅包含已扫描的行，不能代替全表总量。
func TestLogCompress_DoesNotBackfillLegacyTotalMidRun(t *testing.T) {
	setupLogCompressTestDB(t)
	savePackState(t, models.LogCompressState{
		Status: compressRunning, LastID: 6000, Scanned: 5000, BytesBefore: 5 << 30,
	})
	got := mustPackState(t)
	logEqual(t, "BytesTotal", got.BytesTotal, 0)
}

func setupBrokenBlockTable(t *testing.T, first, count int) []uint {
	t.Helper()
	ids := setupBigRows(t, first, count, 32<<10)
	requireNoError(t, models.DB.Exec(`ALTER TABLE blocks RENAME TO blocks_broken`).Error)
	return ids
}

func failedPackAttempt(t *testing.T, attempt int) *models.LogCompressState {
	t.Helper()
	if _, err := RunLogCompress(t.Context(), false); err == nil {
		t.Fatalf("块表缺失，第 %d 次迁移却报成功", attempt)
	}
	return mustPackState(t)
}

// 水位必须随整批回滚，否则重启会永久跳过未迁移的行。
func TestLogCompress_FailedBatchRollsBackWatermark(t *testing.T) {
	ids := setupBrokenBlockTable(t, 200, 3)
	st := failedPackAttempt(t, 1)
	assertInputType(t, ids, "text")
	logEqual(t, "LastID", st.LastID, 0)
	logEqual(t, "Attempts", st.Attempts, 1)
	if st.LastError == "" {
		t.Fatal("失败了却没记 LastError")
	}
	logEqual(t, "Status", st.Status, compressRunning)
}

func TestLogCompress_GivesUpAfterMaxAttempts(t *testing.T) {
	setupBrokenBlockTable(t, 1, 1)
	var st *models.LogCompressState
	for i := range compressMaxAttempts {
		st = failedPackAttempt(t, i+1)
	}
	logEqual(t, "Status", st.Status, compressFailed)
	logEqual(t, "Attempts", st.Attempts, compressMaxAttempts)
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

// 同一时刻只允许一轮。用一个明确的标志而不是碰运气去撞时序。
func TestLogCompress_RejectsConcurrentRun(t *testing.T) {
	setupLogCompressTestDB(t)
	compressInFlight.Store(true)
	_, err := RunLogCompress(t.Context(), false)
	requireMaintenanceError(t, "迁移占位冲突", err, ErrCompressRunning)
	_, err = RunLogDecompress(t.Context(), true)
	requireMaintenanceError(t, "回滚占位冲突", err, ErrCompressRunning)
}

// 用维护锁挡住首批写入，避免后台任务先于断言退出。处理器是否另起 goroutine
// 不能靠时序判断，另见 TestLogCompressHandlersSpawnNoGoroutines。
func assertReservedOnReturn(t *testing.T, mode *compressMode) {
	t.Helper()
	ctx := t.Context()
	setupLogCompressTestDB(t)
	seedPlaintextRows(t, ctx, [][]byte{[]byte(`{"messages":[{"role":"user","content":"hi"}]}`)}, time.Hour)
	start, full := StartLogCompress, false
	if mode == modeUnpack {
		ids := seedBigRows(t, ctx, 1, 1, 32<<10)
		mustMigrate(t, modePack, false)
		assertInputType(t, ids, "blob")
		start, full = StartLogDecompress, true
	}

	t.Cleanup(func() { awaitCompressIdleForTest(t) })
	maintenanceMu.Lock()
	defer maintenanceMu.Unlock()
	requireNoError(t, start(ctx, full))
	if !CompressRunning() {
		t.Fatalf("%s 返回时尚未占位", mode)
	}
}

func TestStartLogCompress_ReservesBeforeReturning(t *testing.T) {
	assertReservedOnReturn(t, modePack)
}

func TestStartLogDecompress_ReservesBeforeReturning(t *testing.T) {
	assertReservedOnReturn(t, modeUnpack)
}

// 被拒的调用不能执行释放逻辑，否则会清掉另一轮的占位。
func TestStartLogCompress_RefusedStartKeepsReservation(t *testing.T) {
	setupLogCompressTestDB(t)
	compressInFlight.Store(true)
	err := StartLogCompress(t.Context(), false)
	requireMaintenanceError(t, "迁移占位冲突", err, ErrCompressRunning)
	logEqual(t, "拒绝迁移后仍占位", CompressRunning(), true)
	err = StartLogDecompress(t.Context(), true)
	requireMaintenanceError(t, "回滚占位冲突", err, ErrCompressRunning)
	logEqual(t, "拒绝回滚后仍占位", CompressRunning(), true)
}

// 响应结束会取消请求上下文，后台迁移仍必须跑完。
func TestStartLogCompress_OutlivesRequestContext(t *testing.T) {
	setupLogCompressTestDB(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ids := seedBigRows(t, ctx, 1, 1, 64<<10)
	requireNoError(t, StartLogCompress(ctx, false))
	cancel() // 响应写完，请求 ctx 作废

	awaitCompressIdleForTest(t)

	assertInputType(t, ids, "blob")
}

func TestStartLogCompress_ReleasesReservationWhenRunFails(t *testing.T) {
	db := setupLogCompressTestDB(t)
	ctx := t.Context()
	// 占位不读库；让后台读取策略失败，验证失败路径也释放占位。
	testdb.Close(t, db)
	requireNoError(t, StartLogCompress(ctx, false))
	awaitCompressIdleForTest(t)

	if CompressRunning() {
		t.Fatal("后台那一轮失败了，位却没还回来——这个进程从此起不了迁移了")
	}
}

func awaitCompressIdleForTest(t *testing.T) {
	t.Helper()
	waitUntil(t, 5*time.Second, func() bool { return !CompressRunning() }, "后台迁移 5 秒还没退出")
}

// RunLogCompress 入口会清除暂停标志，必须等首批提交后再请求暂停。
func TestLogCompress_PausesBetweenBatches(t *testing.T) {
	fixture := newLogTestDB(t)
	ctx := t.Context()
	ids := seedBigRows(t, ctx, 300, 40, 24<<10)
	// 批间留出 3 秒，避免轮询看见水位之前整轮已结束。
	requireNoError(t, SaveLogCompressPolicy(ctx, &models.LogCompressPolicy{Enabled: true, BatchRows: 1, QuiesceSec: 0, BatchIntervalMs: 3000}))

	runCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	var state *models.LogCompressState
	var runErr error
	fixture.stopWorker = func() {
		cancel()
		awaitWorkerExit(t, done, 5*time.Second, "取消批间迁移后")
	}
	go func() {
		defer close(done)
		state, runErr = RunLogCompress(runCtx, false)
	}()
	waitUntil(t, 20*time.Second, func() bool {
		st, err := GetLogCompressState(ctx)
		return err == nil && st.LastID > 0
	}, "20 秒内首批水位未推进")

	_, err := PauseLogCompress(ctx)
	requireNoError(t, err)

	awaitWorkerExit(t, done, 30*time.Second, "请求暂停迁移后")
	requireNoError(t, runErr)
	logEqual(t, "Status", state.Status, compressPaused)
	if state.LastID == 0 || state.LastID > uint(len(ids)) {
		t.Fatalf("暂停时水位 %d 不在 1..%d", state.LastID, len(ids))
	}
	// 自动迁移仍启用时，落盘的 paused 才能阻止调度器续跑。
	policy, err := GetLogCompressPolicy(ctx)
	requireNoError(t, err)
	logEqual(t, "策略启用", policy.Enabled, true)
	logEqual(t, "落盘状态", mustPackState(t).Status, compressPaused)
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
		// 非法 UTF-8 + 内嵌 NUL：真实请求体里就有，而 NUL 恰好是帧 magic 的首字节。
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

// 全量回滚后若沿用旧水位，再迁移会漏掉前面的行却仍报 done。
func TestLogCompress_RecompressAfterRollback(t *testing.T) {
	ids := seedMigratedInputs(t, 96<<10, 40<<10, 72<<10)
	mustMigrate(t, modeUnpack, true)

	packState := mustPackState(t)
	logEqual(t, "LastID", packState.LastID, 0)
	logEqual(t, "Status", packState.Status, compressIdle)

	mustMigrate(t, modePack, false)
	assertInputType(t, ids, "blob")

	after := readBack(t, t.Context())
	for _, id := range ids {
		if len(after[id].Input) == 0 {
			t.Fatalf("行 %d 读回来是空的", id)
		}
	}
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

// CI 定时器精度有差异，时间断言只区分是否实际等待。
func checkBatchWait(t *testing.T, ctx context.Context, delay, lower, upper time.Duration) {
	t.Helper()
	started := time.Now()
	sleepBetweenBatches(ctx, delay, &compressPauseRequested)
	if elapsed := time.Since(started); elapsed < lower || elapsed > upper {
		t.Fatalf("停顿 %s 实际耗时 %s，期望 %s 到 %s", delay, elapsed, lower, upper)
	}
}

func TestSleepBetweenBatches_WaitsTheInterval(t *testing.T) {
	resetCompressSignals(t)
	checkBatchWait(t, t.Context(), 150*time.Millisecond, 120*time.Millisecond, 2*time.Second)
}

func TestSleepBetweenBatches_ZeroIsImmediate(t *testing.T) {
	resetCompressSignals(t)
	checkBatchWait(t, t.Context(), 0, 0, 20*time.Millisecond)
}

func TestSleepBetweenBatches_WakesOnPause(t *testing.T) {
	resetCompressSignals(t)
	compressPauseRequested.Store(true)
	checkBatchWait(t, t.Context(), 5*time.Second, 0, time.Second)
}

func TestSleepBetweenBatches_WakesOnContextCancel(t *testing.T) {
	resetCompressSignals(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	time.AfterFunc(30*time.Millisecond, cancel)
	checkBatchWait(t, ctx, 5*time.Second, 0, time.Second)
}

// 包括末批后的停顿，两批应等待两次；只测 sleepBetweenBatches 抓不到漏调用。
func TestLogCompress_BatchIntervalActuallyPauses(t *testing.T) {
	setupLogCompressTestDB(t)
	ctx := t.Context()
	requireNoError(t, SaveLogCompressPolicy(ctx, &models.LogCompressPolicy{
		BatchRows: 1, BatchBytes: defaultCompressBatchBytes,
		QuiesceSec: 0, BatchIntervalMs: 700,
	}))
	seedBigRows(t, ctx, 1, 2, 64<<10)

	started := time.Now()
	mustMigrate(t, modePack, false)
	elapsed := time.Since(started)

	if elapsed < time.Second {
		t.Fatalf("批间停 700ms × 2 批，整轮却只用了 %s——停顿没有接进迁移循环", elapsed)
	}
}

func clearCompressSignals() {
	compressPauseRequested.Store(false)
	compressInFlight.Store(false)
}

func resetCompressSignals(t *testing.T) {
	t.Helper()
	clearCompressSignals()
	t.Cleanup(clearCompressSignals)
}

func TestVerifyBackup(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "llmio.db")

	logEqual(t, "文件不存在", VerifyBackup(path, 100).Source, "missing")
	requireNoError(t, os.WriteFile(path, make([]byte, 50), 0o644))
	logEqual(t, "文件过小", VerifyBackup(path, 100).Source, "stale")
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

// 旧库可能已迁完 input，水位在表尾，但响应体仍是明文。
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

	resetDBStatsCache()
	t.Cleanup(resetDBStatsCache)
	if got := ReadDBStats(t.Context()); got == nil {
		t.Fatal("量得到却给了 nil")
	} else if got.PendingRows != 0 {
		t.Fatalf("待迁移 %d 行，期望 0——有列被永远算成候选", got.PendingRows)
	}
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

// SQLite 的 length(TEXT) 在首个 NUL 处截断，不能用来判断候选行是否为空。
func TestLogCompress_NulLeadingBodyIsStillACandidate(t *testing.T) {
	setupLogCompressTestDB(t)
	body := append([]byte{0x00, 0xff, 0xfe}, []byte(strings.Repeat("x\x00y", 5000))...)
	ids := seedPlaintextRows(t, t.Context(), [][]byte{body}, time.Hour)

	mustMigrate(t, modePack, false)
	assertInputType(t, ids, "blob")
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

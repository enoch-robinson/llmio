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

	"github.com/atopos31/llmio/models"
	"github.com/atopos31/llmio/pkg/compress"
	"gorm.io/gorm"
)

type logTestDB struct {
	db         *gorm.DB
	stopWorker func()
}

func setupLogCompressTestDB(t *testing.T) *gorm.DB {
	t.Helper()
	return newLogTestDB(t).db
}

func newLogTestDB(t *testing.T) *logTestDB {
	t.Helper()
	return initLogTestDB(t, filepath.Join(t.TempDir(), "service-compress.db"))
}

func initLogTestDB(t *testing.T, path string) *logTestDB {
	t.Helper()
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
		closeLogTestDB(t, fixture.db)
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

func closeLogTestDB(t *testing.T, db *gorm.DB) {
	t.Helper()
	pool, err := db.DB()
	if err != nil {
		t.Fatalf("取 sql.DB 失败：%v", err)
	}
	if err := pool.Close(); err != nil {
		t.Fatalf("关库失败：%v", err)
	}
}

// 裸 SQL 绕开写入钩子，回拨时间让历史明文越过冷静期。
func seedPlaintextRows(t *testing.T, ctx context.Context, bodies [][]byte, age time.Duration) []uint {
	t.Helper()
	// 同一用例可能分次造数，只回读这批新插入的行。
	var before uint
	if err := models.DB.WithContext(ctx).
		Raw(`SELECT COALESCE(MAX(id), 0) FROM chat_ios`).Row().Scan(&before); err != nil {
		t.Fatalf("读起始 id 失败：%v", err)
	}

	when := time.Now().Add(-age)
	for i, b := range bodies {
		if err := models.DB.WithContext(ctx).Exec(
			`INSERT INTO chat_ios (created_at, updated_at, log_id, input) VALUES (?, ?, ?, ?)`,
			when, when, i+1, string(b)).Error; err != nil {
			t.Fatalf("种第 %d 行失败：%v", i, err)
		}
	}

	var ids []uint
	if err := models.DB.WithContext(ctx).
		Raw(`SELECT id FROM chat_ios WHERE id > ? ORDER BY id`, before).
		Scan(&ids).Error; err != nil {
		t.Fatalf("回读 id 失败：%v", err)
	}
	if len(ids) != len(bodies) {
		t.Fatalf("种了 %d 行，库里查到 %d 行", len(bodies), len(ids))
	}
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

func readBack(t *testing.T, ctx context.Context) map[uint]models.ChatIO {
	t.Helper()
	rows, err := gorm.G[models.ChatIO](models.DB).Order("id").Find(ctx)
	if err != nil {
		t.Fatalf("读回 chat_ios 失败：%v", err)
	}
	out := make(map[uint]models.ChatIO, len(rows))
	for _, row := range rows {
		row.Input = bytes.Clone(row.Input)
		out[row.ID] = row
	}
	return out
}

func assertInputsUnchanged(t *testing.T, ctx context.Context, before map[uint]models.ChatIO) {
	t.Helper()
	after := readBack(t, ctx)
	for id, want := range before {
		got, ok := after[id]
		if !ok || !bytes.Equal(got.Input, want.Input) {
			t.Fatalf("行 %d 还原不一致：存在=%t，%d 字节 → %d 字节", id, ok, len(want.Input), len(got.Input))
		}
	}
}

// AfterFind 会解码，不能用模型读回值判断列是 TEXT 还是 BLOB。
func colShapeOf(t *testing.T, id uint, column string) (string, []byte) {
	t.Helper()
	var (
		typ string
		raw []byte
	)
	q := fmt.Sprintf(`SELECT typeof(%s), %s FROM chat_ios WHERE id = ?`, column, column)
	if err := models.DB.Raw(q, id).Row().Scan(&typ, &raw); err != nil {
		t.Fatalf("读行 %d 的 %s 形态失败：%v", id, column, err)
	}
	return typ, raw
}

func assertColumnType(t *testing.T, id uint, column, want string) []byte {
	t.Helper()
	typ, raw := colShapeOf(t, id, column)
	if typ != want {
		t.Fatalf("行 %d 的 %s 是 %q，期望 %q", id, column, typ, want)
	}
	return raw
}

func assertInputType(t *testing.T, ids []uint, want string) {
	t.Helper()
	for _, id := range ids {
		assertColumnType(t, id, "input", want)
	}
}

// Scanned/Packed 是累计值，不能证明续跑幂等；要比较原始字节和块表规模。
func rawSnapshot(t *testing.T, ctx context.Context) string {
	t.Helper()
	rows, err := models.DB.WithContext(ctx).
		Raw(`SELECT id, typeof(input), hex(input) FROM chat_ios ORDER BY id`).Rows()
	if err != nil {
		t.Fatalf("拍快照失败：%v", err)
	}
	defer rows.Close()

	var b strings.Builder
	for rows.Next() {
		var (
			id  uint
			typ string
			hex string
		)
		if err := rows.Scan(&id, &typ, &hex); err != nil {
			t.Fatalf("拍快照失败：%v", err)
		}
		fmt.Fprintf(&b, "%d/%s/%s;", id, typ, hex)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("拍快照中断：%v", err)
	}

	var blocks, groups int64
	if err := models.DB.WithContext(ctx).Raw(`SELECT count(*) FROM blocks`).
		Row().Scan(&blocks); err != nil {
		t.Fatalf("数块表失败：%v", err)
	}
	if err := models.DB.WithContext(ctx).Raw(`SELECT count(*) FROM block_groups`).
		Row().Scan(&groups); err != nil {
		t.Fatalf("数组表失败：%v", err)
	}
	fmt.Fprintf(&b, "|blocks=%d groups=%d", blocks, groups)
	return b.String()
}

func mustPolicy(t *testing.T, ctx context.Context, p *models.LogCompressPolicy) {
	t.Helper()
	if err := SaveLogCompressPolicy(ctx, p); err != nil {
		t.Fatalf("写策略失败：%v", err)
	}
}

func mustCompress(t *testing.T, ctx context.Context, full bool) *models.LogCompressState {
	t.Helper()
	state, err := RunLogCompress(ctx, full)
	if err != nil {
		t.Fatalf("迁移失败（full=%t）：%v", full, err)
	}
	if state.Status != compressDone {
		t.Fatalf("迁移状态 %q，期望 %q（%s）", state.Status, compressDone, state.LastError)
	}
	return state
}

func mustDecompress(t *testing.T, ctx context.Context, full bool) *models.LogCompressState {
	t.Helper()
	state, err := RunLogDecompress(ctx, full)
	if err != nil {
		t.Fatalf("回滚失败（full=%t）：%v", full, err)
	}
	if state.Status != compressDone {
		t.Fatalf("回滚状态 %q，期望 %q（%s）", state.Status, compressDone, state.LastError)
	}
	return state
}

func savePackState(t *testing.T, ctx context.Context, state models.LogCompressState) {
	t.Helper()
	if err := saveCompressState(ctx, modePack, &state); err != nil {
		t.Fatalf("写迁移状态失败：%v", err)
	}
}

func mustPackState(t *testing.T, ctx context.Context) *models.LogCompressState {
	t.Helper()
	state, err := GetLogCompressState(ctx)
	if err != nil {
		t.Fatalf("读迁移状态失败：%v", err)
	}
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
	ctx := context.Background()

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
	state := mustCompress(t, ctx, false)
	if state.TotalRows != int64(len(bodies)) {
		t.Fatalf("候选行数 %d，期望 %d", state.TotalRows, len(bodies))
	}
	if state.Scanned != int64(len(bodies)) {
		t.Fatalf("扫了 %d 行，期望 %d", state.Scanned, len(bodies))
	}
	// 最后一行比帧头还短，应计为已扫描但跳过。
	if state.Packed != 3 {
		t.Fatalf("改了 %d 行，期望 3 行", state.Packed)
	}
	if state.Skipped != 1 {
		t.Fatalf("跳过 %d 行，期望 1 行（那 3 字节的行压不动）", state.Skipped)
	}
	if state.BytesAfter >= state.BytesBefore {
		t.Fatalf("迁移后 %d 字节，迁移前 %d 字节——没省",
			state.BytesAfter, state.BytesBefore)
	}

	assertInputsUnchanged(t, ctx, before)
	for i, want := range []compress.Type{compress.TypeBlockRefs, compress.TypeBlockRefs, compress.TypeRowFrame} {
		raw := assertColumnType(t, ids[i], "input", "blob")
		frame, err := compress.Unmarshal(raw)
		if err != nil {
			t.Fatalf("行 %d 的 input 帧解析失败：%v", ids[i], err)
		}
		if frame.Type != want {
			t.Fatalf("行 %d（原文 %d 字节）的 input 帧是 %s，期望 %s", ids[i], len(bodies[i]), frame.Type, want)
		}
	}
	assertColumnType(t, ids[3], "input", "text")

	snap := rawSnapshot(t, ctx)

	again := mustCompress(t, ctx, false)
	if again.LastID != state.LastID {
		t.Fatalf("幂等重跑把水位从 %d 推到了 %d", state.LastID, again.LastID)
	}
	if got := rawSnapshot(t, ctx); got != snap {
		t.Fatal("第二次迁移改动了库里的字节——幂等破了（每行又被压了一遍？）")
	}

	// full 清零水位，此时只能靠列形态防止二次压缩。
	full := mustCompress(t, ctx, true)
	if full.Packed != 0 {
		t.Fatalf("full 重扫改动了 %d 行，期望 0 行", full.Packed)
	}
	if got := rawSnapshot(t, ctx); got != snap {
		t.Fatal("full 重扫改动了库里的字节")
	}
}

// 迁移刷新 updated_at 会让回滚的冷静期过滤器误判半成品。
func TestLogCompress_DoesNotTouchUpdatedAt(t *testing.T) {
	setupLogCompressTestDB(t)
	ctx := context.Background()

	id := seedBigRows(t, ctx, 7, 1, 32<<10)[0]
	updatedAt := func() string {
		t.Helper()
		var stamp string
		if err := models.DB.Raw("SELECT updated_at FROM chat_ios WHERE id = ?", id).Row().Scan(&stamp); err != nil {
			t.Fatalf("读 updated_at 失败：%v", err)
		}
		return stamp
	}
	before := updatedAt()
	mustCompress(t, ctx, false)
	if after := updatedAt(); before != after {
		t.Fatalf("迁移改动了 updated_at：%q → %q", before, after)
	}
}

// 冷静期必须挡住"刚被写过"的行。它挡的是写路径的中间态：
// `Create` 已经把请求体写进去了、补响应体的 `Updates` 还没发。
func TestLogCompress_QuiesceSkipsFreshRows(t *testing.T) {
	setupLogCompressTestDB(t)
	ctx := context.Background()

	fresh := seedPlaintextRows(t, ctx, [][]byte{bigRow(1, 32<<10)}, 0)
	old := seedPlaintextRows(t, ctx, [][]byte{bigRow(2, 32<<10)}, 2*time.Hour)

	mustPolicy(t, ctx, &models.LogCompressPolicy{Enabled: true, QuiesceSec: 3600})

	state := mustCompress(t, ctx, false)
	if state.Scanned != 1 {
		t.Fatalf("扫了 %d 行，期望只扫到那 1 行老数据", state.Scanned)
	}
	assertInputType(t, fresh, "text")
	assertInputType(t, old, "blob")
}

// 进程中断后，库里保留 running 和上一次提交的水位。
func TestLogCompress_ResumesFromWatermark(t *testing.T) {
	setupLogCompressTestDB(t)
	ctx := context.Background()

	ids := seedBigRows(t, ctx, 100, 6, 16<<10)
	savePackState(t, ctx, models.LogCompressState{Status: compressRunning, LastID: ids[2], Scanned: 3})

	got := mustCompress(t, ctx, false)
	if got.Scanned != 6 {
		t.Fatalf("续跑后累计扫了 %d 行，期望 6", got.Scanned)
	}
	if got.Packed != 3 {
		t.Fatalf("续跑改了 %d 行，期望 3（水位之前那 3 行不该重扫）", got.Packed)
	}
	assertInputType(t, ids[:3], "text")
	assertInputType(t, ids[3:], "blob")
}

// 压缩比的分子在起跑时按全表计算，包括压不动的明文。
func TestLogCompress_MeasuresOriginalTotalOnFreshRun(t *testing.T) {
	setupLogCompressTestDB(t)
	ctx := context.Background()

	bodies := [][]byte{
		bigRow(1, 64<<10),
		bigRow(2, 32<<10),
		[]byte("短"), // 逐行帧光帧头就 16 字节，比原文还大 ⇒ 留明文
	}
	seedPlaintextRows(t, ctx, bodies, time.Hour)

	var want int64
	for _, b := range bodies {
		want += int64(len(b))
	}

	state := mustCompress(t, ctx, false)
	if state.BytesTotal != want {
		t.Fatalf("原文合计 %d，期望 %d", state.BytesTotal, want)
	}

	if state.BytesBefore != want {
		t.Fatalf("扫过的行原文合计 %d，期望 %d", state.BytesBefore, want)
	}
}

// 续跑只能量到水位后的明文，重算会低估原文总量。
func TestLogCompress_KeepsOriginalTotalAcrossResumes(t *testing.T) {
	setupLogCompressTestDB(t)
	ctx := context.Background()

	const rows, size = 6, 16 << 10
	const full = rows * size
	ids := seedBigRows(t, ctx, 300, rows, size)
	savePackState(t, ctx, models.LogCompressState{
		Status: compressRunning, LastID: ids[2], Scanned: 3,
		BytesBefore: full, BytesTotal: full,
	})

	got := mustCompress(t, ctx, false)
	if got.BytesTotal != full {
		t.Fatalf("续跑后原文合计被改成了 %d，应当保持 %d（剩下的明文只有一半，"+
			"重算出来的正好是假值的一半）", got.BytesTotal, full)
	}
}

// 旧格式没有 bytes_total，水位在表尾时即使没有候选行也要补齐。
func TestLogCompress_BackfillsLegacyTotalOnResume(t *testing.T) {
	setupLogCompressTestDB(t)
	ctx := context.Background()

	const legacyBefore = 4242
	ids := seedBigRows(t, ctx, 1, 2, 16<<10)
	savePackState(t, ctx, models.LogCompressState{
		Status: compressDone, LastID: ids[1], Scanned: 2, Packed: 2,
		BytesBefore: legacyBefore,
	})

	got := mustCompress(t, ctx, false)
	if got.BytesTotal != legacyBefore {
		t.Fatalf("旧状态的原文合计没补上：得到 %d，期望 %d", got.BytesTotal, legacyBefore)
	}
}

// 已完成的旧库应能直接显示压缩比，无需用户重新迁移。
func TestLogCompress_ReadBackfillsLegacyTotalWithoutRerun(t *testing.T) {
	setupLogCompressTestDB(t)
	ctx := context.Background()

	const legacyBefore = 6058628881
	savePackState(t, ctx, models.LogCompressState{
		Status: compressDone, LastID: 12530, Scanned: 12483, Packed: 12468,
		BytesBefore: legacyBefore,
	})
	got := mustPackState(t, ctx)
	if got.BytesTotal != legacyBefore {
		t.Fatalf("跑完的旧状态没补上原文合计：得到 %d，期望 %d", got.BytesTotal, legacyBefore)
	}
}

// 未完成时 bytes_before 仅包含已扫描的行，不能代替全表总量。
func TestLogCompress_DoesNotBackfillLegacyTotalMidRun(t *testing.T) {
	setupLogCompressTestDB(t)
	ctx := context.Background()

	savePackState(t, ctx, models.LogCompressState{
		Status: compressRunning, LastID: 6000, Scanned: 5000, BytesBefore: 5 << 30,
	})
	got := mustPackState(t, ctx)
	if got.BytesTotal != 0 {
		t.Fatalf("半途的旧状态不该补原文合计（补出来是假值的一半），实得 %d", got.BytesTotal)
	}
}

func setupBrokenBlockTable(t *testing.T, ctx context.Context, first, count int) []uint {
	t.Helper()
	db := setupLogCompressTestDB(t)
	ids := seedBigRows(t, ctx, first, count, 32<<10)
	if err := db.Exec(`ALTER TABLE blocks RENAME TO blocks_broken`).Error; err != nil {
		t.Fatalf("改名块表失败：%v", err)
	}
	return ids
}

// 水位必须随整批回滚，否则重启会永久跳过未迁移的行。
func TestLogCompress_FailedBatchRollsBackWatermark(t *testing.T) {
	ctx := context.Background()
	ids := setupBrokenBlockTable(t, ctx, 200, 3)

	if _, err := RunLogCompress(ctx, false); err == nil {
		t.Fatal("块表都没了，迁移却报成功")
	}

	assertInputType(t, ids, "text")
	st := mustPackState(t, ctx)
	if st.LastID != 0 {
		t.Fatalf("批次失败后水位却推到了 %d——水位跑到事务外面去了", st.LastID)
	}
	if st.Attempts != 1 {
		t.Fatalf("失败次数记的是 %d，期望 1", st.Attempts)
	}
	if st.LastError == "" {
		t.Fatal("失败了却没记 LastError")
	}
	if st.Status != compressRunning {
		t.Fatalf("首次失败后状态是 %q，期望 %q（还能重试）", st.Status, compressRunning)
	}
}

func TestLogCompress_GivesUpAfterMaxAttempts(t *testing.T) {
	ctx := context.Background()
	setupBrokenBlockTable(t, ctx, 1, 1)

	var st *models.LogCompressState
	for i := 0; i < compressMaxAttempts; i++ {
		if _, err := RunLogCompress(ctx, false); err == nil {
			t.Fatalf("第 %d 次却报成功", i+1)
		}
		st = mustPackState(t, ctx)
	}
	if st.Status != compressFailed {
		t.Fatalf("失败 %d 次后状态是 %q，期望 %q", compressMaxAttempts, st.Status, compressFailed)
	}
	if st.Attempts != compressMaxAttempts {
		t.Fatalf("失败次数记的是 %d，期望 %d", st.Attempts, compressMaxAttempts)
	}
}

// 同一时刻只允许一轮。用一个明确的标志而不是碰运气去撞时序。
func TestLogCompress_RejectsConcurrentRun(t *testing.T) {
	setupLogCompressTestDB(t)
	ctx := context.Background()

	compressInFlight.Store(true)
	defer compressInFlight.Store(false)

	if _, err := RunLogCompress(ctx, false); !errors.Is(err, ErrCompressRunning) {
		t.Fatalf("已经有一轮在跑时迁移应当报 ErrCompressRunning，得到 %v", err)
	}
	// 迁移与回滚共享占位，不能同时改写同一批行。
	if _, err := RunLogDecompress(ctx, true); !errors.Is(err, ErrCompressRunning) {
		t.Fatalf("已经有一轮在跑时回滚应当报 ErrCompressRunning，得到 %v", err)
	}
}

// 用维护锁挡住首批写入，避免后台任务先于断言退出。处理器是否另起 goroutine
// 不能靠时序判断，另见 TestLogCompressHandlersSpawnNoGoroutines。
func assertReservedOnReturn(t *testing.T, mode compressMode) {
	t.Helper()
	ctx := context.Background()
	setupLogCompressTestDB(t)
	seedPlaintextRows(t, ctx, [][]byte{[]byte(`{"messages":[{"role":"user","content":"hi"}]}`)}, time.Hour)
	start, full := StartLogCompress, false
	if mode == modeUnpack {
		ids := seedBigRows(t, ctx, 1, 1, 32<<10)
		mustCompress(t, ctx, false)
		assertInputType(t, ids, "blob")
		start, full = StartLogDecompress, true
	}

	t.Cleanup(func() { awaitCompressIdleForTest(t) })
	maintenanceMu.Lock()
	defer maintenanceMu.Unlock()
	if err := start(ctx, full); err != nil {
		t.Fatalf("后台启动 %s 失败：%v", mode, err)
	}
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
	ctx := context.Background()

	compressInFlight.Store(true)

	for _, start := range []struct {
		name string
		call func() error
	}{
		{"迁移", func() error { return StartLogCompress(ctx, false) }},
		{"回滚", func() error { return StartLogDecompress(ctx, true) }},
	} {
		if err := start.call(); !errors.Is(err, ErrCompressRunning) {
			t.Fatalf("%s：已经有一轮在跑时应当报 ErrCompressRunning，得到 %v", start.name, err)
		}
		if !CompressRunning() {
			t.Fatalf("%s：被拒的那一次把位放掉了——别人的占位没了", start.name)
		}
	}
}

// 响应结束会取消请求上下文，后台迁移仍必须跑完。
func TestStartLogCompress_OutlivesRequestContext(t *testing.T) {
	setupLogCompressTestDB(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ids := seedBigRows(t, ctx, 1, 1, 64<<10)

	if err := StartLogCompress(ctx, false); err != nil {
		t.Fatalf("后台起一轮迁移失败：%v", err)
	}
	cancel() // 响应写完，请求 ctx 作废

	awaitCompressIdleForTest(t)

	assertInputType(t, ids, "blob")
}

func TestStartLogCompress_ReleasesReservationWhenRunFails(t *testing.T) {
	db := setupLogCompressTestDB(t)
	ctx := context.Background()

	// 占位不读库；让后台读取策略失败，验证失败路径也释放占位。
	closeLogTestDB(t, db)

	if err := StartLogCompress(ctx, false); err != nil {
		t.Fatalf("占位本身不该失败（它不读库）：%v", err)
	}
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
	mustPolicy(t, ctx, &models.LogCompressPolicy{Enabled: true, BatchRows: 1, QuiesceSec: 0, BatchIntervalMs: 3000})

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

	if _, err := PauseLogCompress(ctx); err != nil {
		t.Fatalf("暂停失败：%v", err)
	}

	awaitWorkerExit(t, done, 30*time.Second, "请求暂停迁移后")
	if runErr != nil {
		t.Fatalf("迁移报错：%v", runErr)
	}
	if state.Status != compressPaused {
		t.Fatalf("暂停后状态是 %q，期望 %q", state.Status, compressPaused)
	}
	if state.LastID == 0 {
		t.Fatal("暂停前一批都没做完")
	}
	if state.LastID > uint(len(ids)) {
		t.Fatalf("水位 %d 超出种子行数 %d", state.LastID, len(ids))
	}

	// 自动迁移仍启用时，落盘的 paused 才能阻止调度器续跑。
	policy, err := GetLogCompressPolicy(ctx)
	if err != nil {
		t.Fatalf("读策略失败：%v", err)
	}
	if !policy.Enabled {
		t.Fatal("策略没写进去")
	}
	if st := mustPackState(t, ctx); st.Status != compressPaused {
		t.Fatalf("暂停状态没落盘，库里的状态是 %q", st.Status)
	}
}

func TestLogCompress_PausePersistsWithoutRunning(t *testing.T) {
	setupLogCompressTestDB(t)
	ctx := context.Background()

	savePackState(t, ctx, models.LogCompressState{Status: compressRunning, LastID: 7})

	got, err := PauseLogCompress(ctx)
	if err != nil {
		t.Fatalf("暂停失败：%v", err)
	}
	if got.Status != compressPaused {
		t.Fatalf("暂停后状态是 %q", got.Status)
	}
	if saved := mustPackState(t, ctx); saved.Status != compressPaused || saved.LastID != 7 {
		t.Fatalf("空闲时暂停没有保留状态和水位：%+v", saved)
	}
}

// L2 降级要逐字节还原，并落回 TEXT；明文误存成 BLOB 也能解码，却会被下一次迁移漏掉。
func TestLogCompress_DecompressRoundTrip(t *testing.T) {
	setupLogCompressTestDB(t)
	ctx := context.Background()

	bodies := [][]byte{
		bigRow(1, 96<<10),
		bigRow(2, 40<<10),
		[]byte(strings.Repeat("中文与 emoji 🚀 混排的小行 ", 400)),
		// 非法 UTF-8 + 内嵌 NUL：真实请求体里就有，而 NUL 恰好是帧 magic 的首字节。
		append([]byte{0x00, 0xff, 0xfe}, []byte(strings.Repeat("x\x00y", 5000))...),
	}
	ids := seedPlaintextRows(t, ctx, bodies, time.Hour)
	before := readBack(t, ctx)

	mustCompress(t, ctx, false)
	assertInputType(t, ids, "blob")

	st := mustDecompress(t, ctx, true)
	if st.Packed != int64(len(bodies)) {
		t.Fatalf("只还原了 %d 行，期望 %d 行", st.Packed, len(bodies))
	}

	assertInputsUnchanged(t, ctx, before)
	assertInputType(t, ids, "text")
}

func seedMigratedInputs(t *testing.T, ctx context.Context) []uint {
	t.Helper()
	ids := seedPlaintextRows(t, ctx, [][]byte{
		bigRow(1, 96<<10),
		bigRow(2, 40<<10),
		bigRow(3, 72<<10),
	}, time.Hour)
	mustCompress(t, ctx, false)
	assertInputType(t, ids, "blob")
	return ids
}

// 全量回滚后若沿用旧水位，再迁移会漏掉前面的行却仍报 done。
func TestLogCompress_RecompressAfterRollback(t *testing.T) {
	setupLogCompressTestDB(t)
	ctx := context.Background()

	ids := seedMigratedInputs(t, ctx)
	mustDecompress(t, ctx, true)

	packState := mustPackState(t, ctx)
	if packState.LastID != 0 {
		t.Fatalf("回滚之后迁移水位仍是 %d，下一次迁移从它续跑就会漏掉前面的行",
			packState.LastID)
	}
	if packState.Status != compressIdle {
		t.Fatalf("回滚之后迁移状态是 %q，期望 %q", packState.Status, compressIdle)
	}

	mustCompress(t, ctx, false)
	assertInputType(t, ids, "blob")

	after := readBack(t, ctx)
	for _, id := range ids {
		if len(after[id].Input) == 0 {
			t.Fatalf("行 %d 读回来是空的", id)
		}
	}
}

// 部分回滚只覆盖水位之后的帧，不能让后续迁移从零重扫。
func TestLogCompress_PartialRollbackKeepsPackWatermark(t *testing.T) {
	setupLogCompressTestDB(t)
	ctx := context.Background()

	ids := seedPlaintextRows(t, ctx, [][]byte{
		bigRow(1, 96<<10),
		bigRow(2, 40<<10),
	}, time.Hour)
	mustCompress(t, ctx, false)
	packed := mustPackState(t, ctx)
	if packed.LastID == 0 {
		t.Fatalf("迁移之后水位仍是 0，这条测试要验的东西不成立")
	}

	mustDecompress(t, ctx, false)
	after := mustPackState(t, ctx)
	if after.LastID != packed.LastID {
		t.Fatalf("部分回滚把迁移水位从 %d 改成了 %d", packed.LastID, after.LastID)
	}
	assertInputType(t, ids, "text")
}

// 逐行封组只有 24 KiB，低于 flate 的 32 KiB 窗口；批量打包应接近 256 KiB。
func TestLogCompress_PacksGroupsInBatches(t *testing.T) {
	db := setupLogCompressTestDB(t)
	ctx := context.Background()

	const rows, each = 32, 24 << 10
	seedBigRows(t, ctx, 400, rows, each)
	mustPolicy(t, ctx, &models.LogCompressPolicy{
		Enabled: true, BatchRows: rows, BatchBytes: 1 << 30, QuiesceSec: 0,
	})

	mustCompress(t, ctx, false)

	var groups, totalRaw, maxRaw int64
	if err := db.Raw(`SELECT count(*), COALESCE(sum(raw_len),0), COALESCE(max(raw_len),0)
		FROM block_groups`).Row().Scan(&groups, &totalRaw, &maxRaw); err != nil {
		t.Fatalf("读组表失败：%v", err)
	}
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
	ctx := context.Background()

	maintenanceMu.Lock()
	defer maintenanceMu.Unlock()

	if _, err := CleanLogsByDays(ctx, 30); !errors.Is(err, ErrMaintenanceBusy) {
		t.Fatalf("维护锁被占时应当报 ErrMaintenanceBusy，得到 %v", err)
	}
}

func TestLogCompressPolicy_Clamps(t *testing.T) {
	setupLogCompressTestDB(t)
	ctx := context.Background()
	defaults := models.LogCompressPolicy{
		BatchRows: defaultCompressBatchRows, BatchBytes: defaultCompressBatchBytes,
	}
	for _, tc := range []struct {
		name string
		in   models.LogCompressPolicy
		want models.LogCompressPolicy
	}{
		// 冷静期 0 是合法值：补响应的 Updates 不会触发 input 的 BeforeCreate 钩子。
		{
			"全零：前两项回默认，冷静期保持 0",
			models.LogCompressPolicy{},
			defaults,
		},
		{
			"超上限拉回",
			models.LogCompressPolicy{BatchRows: 1 << 20, BatchBytes: 1 << 40, QuiesceSec: 1 << 20, BatchIntervalMs: 1 << 20},
			models.LogCompressPolicy{BatchRows: 4096, BatchBytes: 1 << 30, QuiesceSec: 86400, BatchIntervalMs: 5000},
		},
		{
			"负数回默认",
			models.LogCompressPolicy{BatchRows: -1, BatchBytes: -1, QuiesceSec: -1, BatchIntervalMs: -1},
			defaults,
		},
		{
			// 即使默认值将来非零，显式要求不停顿仍应生效。
			"批间停顿 0 保持 0",
			models.LogCompressPolicy{BatchIntervalMs: 0},
			defaults,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mustPolicy(t, ctx, &tc.in)
			got, err := GetLogCompressPolicy(ctx)
			if err != nil {
				t.Fatalf("读策略失败：%v", err)
			}
			if *got != tc.want {
				t.Fatalf("夹取结果 %+v，期望 %+v", *got, tc.want)
			}
		})
	}
}

// CI 定时器精度有差异，时间断言只区分是否实际等待。
func TestSleepBetweenBatches_WaitsTheInterval(t *testing.T) {
	resetCompressSignals(t)

	started := time.Now()
	sleepBetweenBatches(context.Background(), 150*time.Millisecond)
	elapsed := time.Since(started)

	if elapsed < 120*time.Millisecond {
		t.Fatalf("要求停 150ms，实际只停了 %s——旋钮没起作用", elapsed)
	}
	if elapsed > 2*time.Second {
		t.Fatalf("要求停 150ms，实际停了 %s——它睡过头了", elapsed)
	}
}

func TestSleepBetweenBatches_ZeroIsImmediate(t *testing.T) {
	resetCompressSignals(t)

	started := time.Now()
	sleepBetweenBatches(context.Background(), 0)
	if elapsed := time.Since(started); elapsed > 20*time.Millisecond {
		t.Fatalf("0 应当立刻返回，实际用了 %s", elapsed)
	}
}

// 暂停按钮按下去要**立刻**有反应。用 5 秒（策略上限）而不是 150ms 来测：
// 只有取到上限那个量级，"能被叫醒"与"睡满"才区分得开——短间隔下两者都是几十毫秒。
func TestSleepBetweenBatches_WakesOnPause(t *testing.T) {
	resetCompressSignals(t)
	compressPauseRequested.Store(true)

	started := time.Now()
	sleepBetweenBatches(context.Background(), 5*time.Second)
	elapsed := time.Since(started)

	if elapsed > time.Second {
		t.Fatalf("已经按了暂停，却在停顿里等了 %s——按下去要立刻停", elapsed)
	}
}

// 进程要退（ctx 取消）时不该把剩下的停顿睡完。
func TestSleepBetweenBatches_WakesOnContextCancel(t *testing.T) {
	resetCompressSignals(t)
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(30 * time.Millisecond)
		cancel()
	}()

	started := time.Now()
	sleepBetweenBatches(ctx, 5*time.Second)
	elapsed := time.Since(started)

	if elapsed > time.Second {
		t.Fatalf("ctx 已取消，却在停顿里等了 %s", elapsed)
	}
}

// 包括末批后的停顿，两批应等待两次；只测 sleepBetweenBatches 抓不到漏调用。
func TestLogCompress_BatchIntervalActuallyPauses(t *testing.T) {
	setupLogCompressTestDB(t)
	ctx := context.Background()

	mustPolicy(t, ctx, &models.LogCompressPolicy{
		BatchRows: 1, BatchBytes: defaultCompressBatchBytes,
		QuiesceSec: 0, BatchIntervalMs: 700,
	})
	seedBigRows(t, ctx, 1, 2, 64<<10)

	started := time.Now()
	mustCompress(t, ctx, false)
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

	if rec := VerifyBackup(path, 100); rec.Source != "missing" {
		t.Fatalf("文件不存在时 Source 是 %q，期望 missing", rec.Source)
	}

	if err := os.WriteFile(path, make([]byte, 50), 0o644); err != nil {
		t.Fatalf("造备份失败：%v", err)
	}
	if rec := VerifyBackup(path, 100); rec.Source != "stale" {
		t.Fatalf("备份比库小时 Source 是 %q，期望 stale（多半是迁移之后才拷的）", rec.Source)
	}
	rec := VerifyBackup(path, 10)
	if rec.Source != "manual" {
		t.Fatalf("正常的备份 Source 是 %q，期望 manual", rec.Source)
	}
	if rec.Size != 50 || rec.MTime == "" {
		t.Fatalf("备份存证不完整：%+v", rec)
	}
}

func TestLogCompress_EmptyDatabaseIsNotAnError(t *testing.T) {
	setupLogCompressTestDB(t)
	ctx := context.Background()

	state := mustCompress(t, ctx, false)
	if state.Scanned != 0 {
		t.Fatalf("空库跑完是 %+v", state)
	}
}

func TestLogCompress_LeavesEmptyInputAlone(t *testing.T) {
	setupLogCompressTestDB(t)
	ctx := context.Background()

	ids := seedPlaintextRows(t, ctx, [][]byte{[]byte("")}, time.Hour)
	if err := models.DB.Exec(
		`INSERT INTO chat_ios (created_at, updated_at, log_id, input) VALUES (?, ?, 1, NULL)`,
		time.Now().Add(-time.Hour), time.Now().Add(-time.Hour)).Error; err != nil {
		t.Fatalf("种空行失败：%v", err)
	}
	mustCompress(t, ctx, false)
	typ, _ := colShapeOf(t, ids[0], "input")
	if typ != "text" && typ != "null" {
		t.Fatalf("空行被改成了 %q", typ)
	}
}

// 裸写保留 updated_at，避免候选行重入冷静期。string、[]byte、nil 分别落为 TEXT、BLOB、NULL。
func writeRawColumn(t *testing.T, ctx context.Context, id uint, column string, value any) {
	t.Helper()
	q := fmt.Sprintf(`UPDATE chat_ios SET %s = ? WHERE id = ?`, column)
	if err := models.DB.WithContext(ctx).Exec(q, value, id).Error; err != nil {
		t.Fatalf("写行 %d 的 %s 失败：%v", id, column, err)
	}
}

// 旧库可能已迁完 input，水位在表尾，但响应体仍是明文。
func TestLogCompress_MigratesOutputColumns(t *testing.T) {
	setupLogCompressTestDB(t)
	ctx := context.Background()

	ids := seedMigratedInputs(t, ctx)

	text := strings.Repeat("响应体里的大段中文与 emoji 🚀 混排 ", 3000)
	array := `["` + text + `","第二段"]`
	writeRawColumn(t, ctx, ids[0], "of_string", text)
	writeRawColumn(t, ctx, ids[0], "of_string_array", array)
	writeRawColumn(t, ctx, ids[1], "of_string", text) // 另一列留 NULL
	writeRawColumn(t, ctx, ids[2], "of_string", "")   // 空串：历史形态，会被归一化成 NULL
	writeRawColumn(t, ctx, ids[2], "of_string_array", array)

	if !ShouldRescanFromZero(ctx) {
		t.Fatal("状态是 done，人工续跑应当判定为需要全量重扫")
	}
	st := mustCompress(t, ctx, true)
	got := readBack(t, ctx)
	for _, tc := range []struct {
		id                    uint
		stringType, arrayType string
		wantText              string
		wantArray             []string
	}{
		{ids[0], "blob", "blob", text, []string{text, "第二段"}},
		{ids[1], "blob", "null", text, nil},
		{ids[2], "null", "blob", "", []string{text, "第二段"}},
	} {
		raw := assertColumnType(t, tc.id, "of_string", tc.stringType)
		assertColumnType(t, tc.id, "of_string_array", tc.arrayType)
		if tc.stringType == "null" && len(raw) != 0 {
			t.Fatalf("行 %d 的空 of_string 被写进了 %d 字节", tc.id, len(raw))
		}
		row := got[tc.id]
		if row.OfString != tc.wantText {
			t.Fatalf("行 %d 的 of_string 还原不一致：%d 字节，期望 %d", tc.id, len(row.OfString), len(tc.wantText))
		}
		if !reflect.DeepEqual(row.OfStringArray, tc.wantArray) {
			t.Fatalf("行 %d 的 of_string_array 还原不一致：%d 段（nil=%t），期望 %d 段（nil=%t）",
				tc.id, len(row.OfStringArray), row.OfStringArray == nil, len(tc.wantArray), tc.wantArray == nil)
		}
	}

	// 只统计 input 会漏掉两列响应体的体积。
	if st.BytesBefore < int64(len(text)) {
		t.Fatalf("bytes_before=%d 比一列明文（%d）还小，响应体没算进去", st.BytesBefore, len(text))
	}
	if st.BytesTotal < int64(len(text)) {
		t.Fatalf("bytes_total=%d 比一列明文（%d）还小，响应体没算进去", st.BytesTotal, len(text))
	}
}

// 旧流式响应可能只在数组列有正文；空串必须归一化为 NULL，否则 typeof 会一直判为待迁移。
func TestLogCompress_NormalizesEmptyOutputColumn(t *testing.T) {
	setupLogCompressTestDB(t)
	ctx := context.Background()

	ids := seedBigRows(t, ctx, 1, 1, 96<<10)
	writeRawColumn(t, ctx, ids[0], "of_string", "")
	writeRawColumn(t, ctx, ids[0], "of_string_array",
		`["`+strings.Repeat("分片内容 🚀 ", 2000)+`"]`)

	mustCompress(t, ctx, true)
	assertColumnType(t, ids[0], "of_string", "null")
	assertInputType(t, ids, "blob")

	resetDBStatsCache()
	t.Cleanup(resetDBStatsCache)
	if got := ReadDBStats(ctx); got == nil {
		t.Fatal("量得到却给了 nil")
	} else if got.PendingRows != 0 {
		t.Fatalf("待迁移 %d 行，期望 0——有列被永远算成候选", got.PendingRows)
	}
}

func TestLogCompress_DecompressRestoresOutputColumns(t *testing.T) {
	setupLogCompressTestDB(t)
	ctx := context.Background()

	ids := seedBigRows(t, ctx, 1, 1, 96<<10)
	text := strings.Repeat("回滚这一趟要逐字节比对 🚀 ", 2000)
	array := `["` + text + `"]`
	writeRawColumn(t, ctx, ids[0], "of_string", text)
	writeRawColumn(t, ctx, ids[0], "of_string_array", array)

	mustCompress(t, ctx, true)
	for _, col := range []string{"input", "of_string", "of_string_array"} {
		assertColumnType(t, ids[0], col, "blob")
	}

	mustDecompress(t, ctx, true)
	assertInputType(t, ids, "text")
	for col, want := range map[string]string{"of_string": text, "of_string_array": array} {
		if raw := assertColumnType(t, ids[0], col, "text"); string(raw) != want {
			t.Fatalf("回滚后 %s 与原字节不一致：%d 字节 vs %d", col, len(raw), len(want))
		}
	}
}

// SQLite 的 length(TEXT) 在首个 NUL 处截断，不能用来判断候选行是否为空。
func TestLogCompress_NulLeadingBodyIsStillACandidate(t *testing.T) {
	setupLogCompressTestDB(t)
	ctx := context.Background()

	body := append([]byte{0x00, 0xff, 0xfe}, []byte(strings.Repeat("x\x00y", 5000))...)
	ids := seedPlaintextRows(t, ctx, [][]byte{body}, time.Hour)

	mustCompress(t, ctx, false)
	assertInputType(t, ids, "blob")
}

// 仅人工入口在 done 后全量重扫；调度器每 30 秒续跑，不能套用这条规则。
func TestShouldRescanFromZero(t *testing.T) {
	setupLogCompressTestDB(t)
	ctx := context.Background()

	if ShouldRescanFromZero(ctx) {
		t.Fatal("从没跑过的库不该判定为需要全量重扫")
	}

	seedBigRows(t, ctx, 1, 1, 8<<10)
	mustCompress(t, ctx, false)

	if !ShouldRescanFromZero(ctx) {
		t.Fatal("跑完之后应当判定为需要全量重扫（水位已到表尾，而三列的进度未必齐）")
	}

	// 状态读取失败时不应退化成更昂贵的全表重扫。
	closeLogTestDB(t, models.DB)
	if ShouldRescanFromZero(ctx) {
		t.Fatal("读不到状态时不应当要求全量重扫")
	}
}

func TestLogCompress_DecompressStopsOnCorruptOutputFrame(t *testing.T) {
	setupLogCompressTestDB(t)
	ctx := context.Background()

	ids := seedBigRows(t, ctx, 1, 1, 8<<10)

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

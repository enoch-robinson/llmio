package service

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/atopos31/llmio/models"
	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
)

// 老库必须在 models.Init 前就有页，否则会走新库免费开启 ptrmap 的路径。
// 默认启动不能触发全库重写；转换要显式设置 DB_AUTO_VACUUM_REBUILD=on。
func makeOldDatabase(t *testing.T, rows int) string {
	t.Helper()
	t.Setenv(models.StorageRebuildEnv, "")
	t.Setenv(models.DBVacuumEnv, "")
	path := filepath.Join(t.TempDir(), "old.db")
	seedOldDatabase(t, path, rows)
	initLogTestDB(t, path)
	return path
}

func seedOldDatabase(t *testing.T, path string, rows int) {
	t.Helper()
	seed, err := gorm.Open(sqlite.Open(path))
	if err != nil {
		t.Fatalf("造老库失败：%v", err)
	}
	defer closeLogTestDB(t, seed)
	if err := seed.Exec(`CREATE TABLE seed (id INTEGER PRIMARY KEY, body BLOB)`).Error; err != nil {
		t.Fatalf("建表失败：%v", err)
	}
	// 只需撑出页数。传 string 避免驱动将 []byte 展开成多列。
	body := string(make([]byte, 16<<10))
	for range rows {
		if err := seed.Exec(`INSERT INTO seed (body) VALUES (?)`, body).Error; err != nil {
			t.Fatalf("插种子行失败：%v", err)
		}
	}
}

func autoVacuumOf(t *testing.T, path string) int64 {
	t.Helper()
	// 另开连接验证 auto_vacuum 确实写进了文件头。
	db, err := gorm.Open(sqlite.Open(path))
	if err != nil {
		t.Fatalf("新连接打开失败：%v", err)
	}
	defer closeLogTestDB(t, db)
	var v int64
	if err := db.Raw(`PRAGMA auto_vacuum`).Row().Scan(&v); err != nil {
		t.Fatalf("读 auto_vacuum 失败：%v", err)
	}
	return v
}

func fileSizeOf(t *testing.T, path string) int64 {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("量文件大小失败：%v", err)
	}
	return info.Size()
}

// 正文各不相同，避免去重改变页数。
func rowBodies(n, size int) [][]byte {
	out := make([][]byte, n)
	for i := range out {
		body := make([]byte, size)
		copy(body, fmt.Sprintf("row-%04d-", i))
		for j := 8; j < size; j++ {
			body[j] = byte('a' + i%26)
		}
		out[i] = body
	}
	return out
}

func mustStorageCounters(t *testing.T) storageCounters {
	t.Helper()
	counters, err := readStorageCounters()
	if err != nil {
		t.Fatalf("读存储计数失败：%v", err)
	}
	return counters
}

func deleteForReclaim(t *testing.T, query string) storageCounters {
	t.Helper()
	if err := models.DB.WithContext(t.Context()).Exec(query).Error; err != nil {
		t.Fatalf("删行失败：%v", err)
	}
	counters := mustStorageCounters(t)
	if counters.freelist == 0 {
		t.Fatal("删行后 freelist 为空，无法验证回收")
	}
	return counters
}

func setupReclaimDB(t *testing.T, rows int) (int64, storageCounters) {
	t.Helper()
	setupLogCompressTestDB(t)
	return seedReclaimPages(t, rows)
}

func seedReclaimPages(t *testing.T, rows int) (int64, storageCounters) {
	t.Helper()
	seedPlaintextRows(t, t.Context(), rowBodies(rows, 16<<10), time.Hour)
	size := fileSizeOf(t, models.DBPath)
	return size, deleteForReclaim(t, "DELETE FROM chat_ios")
}

func mustReclaim(t *testing.T) *models.LogReclaimState {
	t.Helper()
	rec, err := ReclaimFreePages(t.Context())
	if err != nil {
		t.Fatalf("回收失败：%v", err)
	}
	return rec
}

func mustReclaimState(t *testing.T) *models.LogReclaimState {
	t.Helper()
	rec, err := GetLogReclaimState(t.Context())
	if err != nil {
		t.Fatalf("读回收记录失败：%v", err)
	}
	return rec
}

func TestStorage_NewDatabaseGetsIncrementalForFree(t *testing.T) {
	setupLogCompressTestDB(t)

	if got := autoVacuumOf(t, models.DBPath); got != models.AutoVacuumIncremental {
		t.Fatalf("空库应当白拿 auto_vacuum=INCREMENTAL，实得 %d", got)
	}
}

func TestStorage_ReclaimShrinksFileOnIncrementalDatabase(t *testing.T) {
	before, _ := setupReclaimDB(t, 60)
	rec := mustReclaim(t)
	if rec.StopReason != "empty" {
		t.Fatalf("这么小的库应当一趟放完，实得 %q", rec.StopReason)
	}
	if rec.FreelistAfter != 0 {
		t.Fatalf("回收后 freelist 应当是 0，实得 %d", rec.FreelistAfter)
	}
	if rec.FileSizeAfter >= before {
		t.Fatalf("文件没缩：回收前 %d，回收后 %d", before, rec.FileSizeAfter)
	}
	if rec.FreedPages <= 0 || rec.FreedBytes <= 0 {
		t.Fatalf("放掉的页数/字节数没记上：pages=%d bytes=%d", rec.FreedPages, rec.FreedBytes)
	}
}

func TestStorage_OldDatabaseIsLeftAloneByDefault(t *testing.T) {
	path := makeOldDatabase(t, 40)

	if got := autoVacuumOf(t, path); got != models.AutoVacuumNone {
		t.Fatalf("老库的 auto_vacuum 被改了：%d", got)
	}
	sizeBefore := fileSizeOf(t, path)

	PrepareStorage(context.Background())

	if got := autoVacuumOf(t, path); got != models.AutoVacuumNone {
		t.Fatalf("默认启动流程动了老库的 auto_vacuum：%d", got)
	}
	if after := fileSizeOf(t, path); after != sizeBefore {
		t.Fatalf("默认启动流程动了老库的文件：%d → %d", sizeBefore, after)
	}
}

func TestStorage_ReclaimIsNoopWithoutAutoVacuum(t *testing.T) {
	path := makeOldDatabase(t, 40)
	counters := deleteForReclaim(t, "DELETE FROM seed WHERE id % 2 = 0")
	rec := mustReclaim(t)
	if rec.StopReason != "no_auto_vacuum" {
		t.Fatalf("应当如实报 no_auto_vacuum，实得 %q", rec.StopReason)
	}
	if rec.FreedPages != 0 {
		t.Fatalf("没开 auto_vacuum 时放出页数应当是 0，实得 %d", rec.FreedPages)
	}
	if after := fileSizeOf(t, path); after != counters.fileSize {
		t.Fatalf("文件不该变：%d → %d", counters.fileSize, after)
	}
}

func convertOldDatabase(t *testing.T, vacuum string) string {
	t.Helper()
	path := makeOldDatabase(t, 60)
	t.Setenv(models.StorageRebuildEnv, "on")
	t.Setenv(models.DBVacuumEnv, vacuum)
	PrepareStorage(t.Context())

	if got := autoVacuumOf(t, path); got != models.AutoVacuumIncremental {
		t.Fatalf("开了 on 却没转成 INCREMENTAL，实得 %d", got)
	}
	rec := mustReclaimState(t)
	if rec.StopReason != "converted" {
		t.Fatalf("应当留下 converted 的记录，实得 %q", rec.StopReason)
	}
	if rec.Source != "startup" {
		t.Fatalf("来源应当是 startup，实得 %q", rec.Source)
	}
	return path
}

func TestStorage_ConvertsOldDatabaseOnlyWhenAsked(t *testing.T) {
	convertOldDatabase(t, "")
}

func TestStorage_ReclaimWorksAfterConversion(t *testing.T) {
	path := convertOldDatabase(t, "")
	deleteForReclaim(t, "DELETE FROM seed")
	before := fileSizeOf(t, path)
	rec := mustReclaim(t)
	if rec.StopReason != "empty" || rec.FreedPages == 0 {
		t.Fatalf("转换之后应当放得动页：reason=%q freed=%d", rec.StopReason, rec.FreedPages)
	}
	if after := fileSizeOf(t, path); after >= before {
		t.Fatalf("转换之后回收没让文件变小：%d → %d", before, after)
	}
}

// 保留 DB_VACUUM=true 单独开启时的启动期 VACUUM 语义。
func TestStorage_StartupVacuumStillWorks(t *testing.T) {
	makeOldDatabase(t, 60)
	t.Setenv(models.DBVacuumEnv, "true")
	deleteForReclaim(t, "DELETE FROM seed")

	PrepareStorage(t.Context())
	if after := mustStorageCounters(t); after.freelist != 0 {
		t.Fatalf("启动期 VACUUM 没放掉 freelist：%d", after.freelist)
	}
	rec := mustReclaimState(t)
	if rec.StopReason != "vacuumed" {
		t.Fatalf("应当留下 vacuumed 的记录，实得 %q", rec.StopReason)
	}
}

// 转换开着、VACUUM 也开着：只该做**一次**全库重写（转换本身就是 VACUUM）。
func TestStorage_ConversionSubsumesStartupVacuum(t *testing.T) {
	convertOldDatabase(t, "true")
}

func TestStorage_InsufficientDiskIsSkipped(t *testing.T) {
	if enoughDisk(1<<30, 1<<30) {
		t.Fatal("1 GiB 空闲放不下 1 GiB 的库，预检应当判不过")
	}
	if !enoughDisk(8<<30, 1<<30) {
		t.Fatal("8 GiB 空闲应当够 1 GiB 的库")
	}
	dbSize := int64(1 << 30)
	if enoughDisk(2*dbSize+reclaimDiskMargin-1, dbSize) {
		t.Fatal("差一个字节也算不够")
	}
	if !enoughDisk(2*dbSize+reclaimDiskMargin, dbSize) {
		t.Fatal("正好等于门槛应当算够")
	}
}

// 迁移（或清理）在跑时不许插队：它们动的是同一批页。
func TestStorage_ReclaimRefusesWhenMaintenanceBusy(t *testing.T) {
	setupLogCompressTestDB(t)

	maintenanceMu.Lock()
	defer maintenanceMu.Unlock()

	if _, err := ReclaimFreePages(context.Background()); !errors.Is(err, ErrMaintenanceBusy) {
		t.Fatalf("抢不到维护锁时应当报 ErrMaintenanceBusy，实得 %v", err)
	}
}

// 轮间会释放维护锁，仍需 CAS 阻止另一趟回收插入。
func TestStorage_ReclaimRefusesWhenAlreadyInFlight(t *testing.T) {
	setupLogCompressTestDB(t)

	reclaimInFlight.Store(true)
	t.Cleanup(func() { reclaimInFlight.Store(false) })

	if !ReclaimRunning() {
		t.Fatal("ReclaimRunning 没反映在飞的这一轮——界面据此显示「回收中」")
	}
	if _, err := ReclaimFreePages(context.Background()); !errors.Is(err, ErrReclaimRunning) {
		t.Fatalf("已有一轮在跑时应当报 ErrReclaimRunning，实得 %v", err)
	}
}

func TestStorage_ReclaimClearsInFlightAfterFinishing(t *testing.T) {
	setupLogCompressTestDB(t)

	mustReclaim(t)
	if ReclaimRunning() {
		t.Fatal("收工了却还报在跑")
	}
}

// VACUUM 会重排页、合并空洞，必须比较文件大小，不能用 FreedPages 代替。
func TestStorage_VacuumIsRecordedAsVacuum(t *testing.T) {
	path := makeOldDatabase(t, 60)
	ctx := context.Background()

	before := deleteForReclaim(t, "DELETE FROM seed")

	rec, err := vacuumStorage(ctx)
	if err != nil {
		t.Fatalf("重整失败：%v", err)
	}
	if rec.Kind != models.ReclaimKindVacuum {
		t.Fatalf("回执的 kind 是 %q，期望 %q", rec.Kind, models.ReclaimKindVacuum)
	}
	if rec.Source != "manual" {
		t.Fatalf("手动点的重整应当记 source=manual，实得 %q", rec.Source)
	}
	if rec.Status != "done" || rec.StopReason != "vacuumed" {
		t.Fatalf("重整收尾应当是 done/vacuumed，实得 %s/%s", rec.Status, rec.StopReason)
	}
	if rec.FreelistAfter != 0 {
		t.Fatalf("重整之后 freelist 应当是 0，实得 %d", rec.FreelistAfter)
	}
	if after := fileSizeOf(t, path); after >= before.fileSize {
		t.Fatalf("重整没让文件变小：%d → %d", before.fileSize, after)
	}

	saved := mustReclaimState(t)
	if saved.Kind != models.ReclaimKindVacuum || saved.StopReason != "vacuumed" {
		t.Fatalf("落库的回执对不上：kind=%q reason=%q", saved.Kind, saved.StopReason)
	}
	if saved.DurationMs != rec.DurationMs {
		t.Fatalf("落库的耗时 %d 与返回的 %d 不一致", saved.DurationMs, rec.DurationMs)
	}
}

// started 响应必须与即时状态一致，不能让第二次点击覆盖第一趟回执。
func TestStorage_VacuumPlaceholderIsTakenBeforeReturn(t *testing.T) {
	setupLogCompressTestDB(t)

	t.Cleanup(func() {
		waitUntil(t, 30*time.Second, func() bool { return !ReclaimRunning() }, "重整没有收工")
	})
	plan, err := StartVacuum(context.Background())
	if err != nil {
		t.Fatalf("重整没能开始：%v", err)
	}
	if plan == nil {
		t.Fatal("StartVacuum 没给回预估数——磁盘不够时界面就说不清'差多少'")
	}
	if plan.Need != 2*plan.FileSize+reclaimDiskMargin {
		t.Fatalf("需要量算错了：%d，期望 %d", plan.Need, 2*plan.FileSize+reclaimDiskMargin)
	}
	if !enoughDisk(plan.Free, plan.FileSize) {
		t.Skip("这台机器上临时目录所在卷放不下 2 倍库大小，跳过（预检会正确拒绝）")
	}
	if !ReclaimRunning() {
		t.Fatal("StartVacuum 已经返回，占位却没落下——response 里的 started 是假的")
	}
	if _, err := StartVacuum(context.Background()); !errors.Is(err, ErrReclaimRunning) {
		t.Fatalf("第二次点应当被挡（ErrReclaimRunning），实得 %v", err)
	}
}

// 运行中的任务类型不能取自回执：落盘的仍是上一轮记录。
func TestReclaimingKind(t *testing.T) {
	setupLogCompressTestDB(t)
	t.Cleanup(func() {
		reclaimInFlight.Store(false)
		reclaimStopRequested.Store(false)
	})

	if got := ReclaimingKind(); got != "" {
		t.Fatalf("没有任务在跑时应当是空串，实得 %q", got)
	}

	if err := beginReclaim(models.ReclaimKindVacuum); err != nil {
		t.Fatal(err)
	}
	if got := ReclaimingKind(); got != models.ReclaimKindVacuum {
		t.Fatalf("在跑重整时报的是 %q", got)
	}
	// VACUUM 是单条语句，没有批间停止点。
	if StopReclaim() {
		t.Fatal("重整期间不该接受停止请求")
	}

	reclaimInFlight.Store(false)
	if err := beginReclaim(models.ReclaimKindReclaim); err != nil {
		t.Fatal(err)
	}
	if got := ReclaimingKind(); got != models.ReclaimKindReclaim {
		t.Fatalf("在跑回收时报的是 %q", got)
	}
	// 前一趟的停止请求不能作用在新一趟上。
	if reclaimStopRequested.Load() {
		t.Fatal("beginReclaim 没清掉上一趟留下的停止标志")
	}
	if !StopReclaim() {
		t.Fatal("回收期间应当接受停止请求")
	}

	reclaimInFlight.Store(false)
	// 认不出的取值按增量回收答：加一个没见过的 kind 不该让界面显示成空白。
	reclaimInFlight.Store(true)
	reclaimKind.Store("something-new")
	if got := ReclaimingKind(); got != models.ReclaimKindReclaim {
		t.Fatalf("认不出的 kind 应当退化成 %q，实得 %q", models.ReclaimKindReclaim, got)
	}
}

// 驱动每条 incremental_vacuum 只放一页，多打的语句只会延长写事务。
func TestReclaimNextBatch(t *testing.T) {
	// 选非边界值，避免与自适应批量的上下限耦合。
	const size = 256
	cases := []struct {
		freelist int64
		want     int
	}{
		{-1, 0}, {0, 0}, {1, 1},
		{size - 1, size - 1},
		{size, size},
		{size + 1, size},
		{10 * size, size},
	}
	for _, c := range cases {
		if got := reclaimNextBatch(c.freelist, size); got != c.want {
			t.Errorf("reclaimNextBatch(%d, %d) = %d，期望 %d", c.freelist, size, got, c.want)
		}
	}
}

// 线上曾因 512 页一批持锁 8.9 秒，超过 5 秒 busy_timeout 导致请求失败。
// 批量缩得比涨快，避免 I/O 尖峰过后马上回到长写锁窗口。
func TestNextBatchSize(t *testing.T) {
	const (
		size = 512
		fast = reclaimBatchTarget / 2
		half = reclaimBatchTarget * 2
	)
	cases := []struct {
		name  string
		size  int
		batch int
		took  time.Duration
		want  int
	}{
		{"正合目标：不动", size, 512, reclaimBatchTarget, 512},
		{"慢一倍：缩一半（缩是止损）", size, 512, half, 256},
		{"慢得再多也只缩一半", size, 512, 8 * reclaimBatchTarget, 256},
		{"快一倍：涨一半（涨是试探）", size, 512, fast, 512},
		{"快得多也只涨一半", 128, 128, reclaimBatchTarget / 4, 192},
		{"慢到极点也只缩到下限", reclaimBatchMin, reclaimBatchMin, 100 * reclaimBatchTarget, reclaimBatchMin},
		{"没打满：不参与调整", size, 100, 10 * reclaimBatchTarget, 512},
		{"量到 0：不参与调整", size, 512, 0, 512},
	}
	for _, c := range cases {
		if got := nextBatchSize(c.size, c.batch, c.took); got != c.want {
			t.Errorf("%s：nextBatchSize(%d, %d, %s) = %d，期望 %d",
				c.name, c.size, c.batch, c.took, got, c.want)
		}
	}
}

func TestReclaimVerdict(t *testing.T) {
	cases := []struct {
		name          string
		before, after int64
		elapsed       time.Duration
		want          string
	}{
		{"放完了", 100, 0, 0, "empty"},
		{"放完了且已到点：报放完了", 100, 0, reclaimBudget, "empty"},
		{"一页没少：停滞", 100, 100, 0, "stalled"},
		{"反而变多：也是停滞", 100, 120, 0, "stalled"},
		{"停滞且已到点：停滞排在前面", 100, 100, reclaimBudget, "stalled"},
		{"还有得放：接着放", 100, 50, 0, ""},
		{"还有得放但到点了", 100, 50, reclaimBudget, "budget"},
		{"差一点到点：接着放", 100, 50, reclaimBudget - time.Millisecond, ""},
	}
	for _, c := range cases {
		if got := reclaimVerdict(c.before, c.after, c.elapsed); got != c.want {
			t.Errorf("%s：reclaimVerdict(%d, %d, %v) = %q，期望 %q",
				c.name, c.before, c.after, c.elapsed, got, c.want)
		}
	}
}

// 驱动升级若改变每条语句释放的页数，需重新评估 reclaimBatch* 和 reclaimBudget。
// 现有一条一页的实测吞吐约 472 MiB/90 秒，影响大 freelist 是否改用 VACUUM。
func TestReclaimBatchFreesExactlyOnePagePerStatement(t *testing.T) {
	_, before := setupReclaimDB(t, 40)
	if before.freelist < 8 {
		t.Fatalf("现场没造对：freelist 只有 %d 页，量不出比例", before.freelist)
	}

	// 只放一半，好让"放掉的页数"和"删掉的全部页数"能分开看。
	batch := int(before.freelist / 2)
	if n, err := reclaimBatch(t.Context(), batch); err != nil || n != batch {
		t.Fatalf("回收这一批失败：n=%d err=%v", n, err)
	}
	after := mustStorageCounters(t)
	if freed := before.freelist - after.freelist; freed != int64(batch) {
		t.Fatalf("打了 %d 条语句却放掉 %d 页——一条一页这条事实变了，"+
			"reclaimBatch* / reclaimBudget 都要按新的数重新推", batch, freed)
	}
}

func TestStorage_ReclaimStatementsMatchFreedPages(t *testing.T) {
	setupReclaimDB(t, 60)
	rec := mustReclaim(t)
	if rec.StopReason != "empty" {
		t.Fatalf("这么小的库应当一趟放完，实得 %q", rec.StopReason)
	}
	if rec.Calls != int(rec.FreedPages) {
		t.Fatalf("语句数 %d 与实际放掉的 %d 页对不上", rec.Calls, rec.FreedPages)
	}
	if rec.Calls != int(rec.FreelistBefore) {
		t.Fatalf("起始 freelist 是 %d 页，却打了 %d 条语句——多打的都是空转",
			rec.FreelistBefore, rec.Calls)
	}
}

func TestStorage_ReclaimStateDefaultsToIdle(t *testing.T) {
	setupLogCompressTestDB(t)

	rec := mustReclaimState(t)
	if rec == nil || rec.Status != "idle" {
		t.Fatalf("没回收过时应当是 idle，实得 %+v", rec)
	}
}

func TestStorage_ManualReclaimIsRecorded(t *testing.T) {
	setupLogCompressTestDB(t)
	mustReclaim(t)
	rec := mustReclaimState(t)
	if rec.Status != "done" {
		t.Fatalf("收工后状态应当是 done，实得 %q", rec.Status)
	}
	if rec.Source != "manual" {
		t.Fatalf("来源应当是 manual，实得 %q", rec.Source)
	}
	if rec.StartedAt == "" || rec.FinishedAt == "" {
		t.Fatalf("起止时刻都要记：%+v", rec)
	}
}

// 损坏的记录不能降级为 idle，后者表示从未回收。
func TestStorage_ReclaimStateCorruptIsAnError(t *testing.T) {
	setupLogCompressTestDB(t)
	ctx := context.Background()

	if err := models.SaveConfigValue(ctx, models.KeyLogReclaimState, "{不是 JSON"); err != nil {
		t.Fatal(err)
	}
	if _, err := GetLogReclaimState(ctx); err == nil {
		t.Fatal("记录坏了应当报错，而不是给一份空记录")
	}
}

// 持续模式一批一轮，限制连续持有写锁的时间；单轮模式只受时间预算约束。
func TestReclaimBatchesPerRound(t *testing.T) {
	if got := reclaimBatchesPerRound(true); got != 1 {
		t.Fatalf("持续模式必须一批一轮（写锁窗口 ≤ 一批 < busy_timeout），实得 %d", got)
	}
	if got := reclaimBatchesPerRound(false); got != 0 {
		t.Fatalf("单轮模式应当只受时间预算约束，实得批数上限 %d", got)
	}
}

// 批量随耗时自适应，轮数只能按每批页数的上下界断言。
func TestStorage_ContinuousReclaimDrainsInManyRounds(t *testing.T) {
	_, before := setupReclaimDB(t, 400)
	minRounds := int((before.freelist + reclaimBatchMax - 1) / reclaimBatchMax)
	if minRounds < 3 {
		t.Fatalf("现场没造对：freelist 只有 %d 页，凑不出几轮", before.freelist)
	}

	rec, err := ReclaimUntilDone(t.Context())
	if err != nil {
		t.Fatalf("持续回收失败：%v", err)
	}
	if !rec.Continuous {
		t.Fatal("回执里没记下这是持续回收——两种运维动作在记录里会长得一模一样")
	}
	if rec.StopReason != "empty" {
		t.Fatalf("持续回收应当一路放到空，实得 %q（放了 %d 页，还剩 %d）",
			rec.StopReason, rec.FreedPages, rec.FreelistAfter)
	}
	if rec.FreelistAfter != 0 {
		t.Fatalf("跑到 empty 了 freelist 却不是 0：%d", rec.FreelistAfter)
	}
	maxRounds := int((before.freelist + reclaimBatchMin - 1) / reclaimBatchMin)
	if rec.Rounds < minRounds || rec.Rounds > maxRounds {
		t.Fatalf("起始 %d 页，轮数应当落在 %d–%d 之间（每轮放 %d–%d 页），实得 %d 轮",
			before.freelist, minRounds, maxRounds, reclaimBatchMin, reclaimBatchMax, rec.Rounds)
	}
	if rec.Calls != int(rec.FreedPages) {
		t.Fatalf("语句数 %d 与实际放掉的 %d 页对不上（有一条一页这条事实在，两者应当恒等）",
			rec.Calls, rec.FreedPages)
	}
	if rec.Rounds != 1 && rec.DurationMs < int64(rec.Rounds-1)*reclaimContinuousPause.Milliseconds() {
		t.Fatalf("%d 轮之间的松手时间没算进耗时：%d ms", rec.Rounds, rec.DurationMs)
	}
}

func TestStorage_SingleRoundReclaimDoesNotContinue(t *testing.T) {
	setupReclaimDB(t, 400)
	rec := mustReclaim(t)
	if rec.Continuous {
		t.Fatal("单轮回收不该被记成持续回收")
	}
	if rec.Rounds != 1 {
		t.Fatalf("单轮模式只该跑一轮，实得 %d 轮", rec.Rounds)
	}
}

func startContinuousReclaim(t *testing.T) (storageCounters, func() *models.LogReclaimState) {
	t.Helper()
	fixture := newLogTestDB(t)
	_, before := seedReclaimPages(t, 400)
	if before.freelist <= reclaimBatchMax {
		t.Fatalf("现场没造对：freelist 只有 %d 页，跑不满两轮", before.freelist)
	}

	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	var rec *models.LogReclaimState
	var err error
	fixture.stopWorker = func() {
		StopReclaim()
		cancel()
		awaitWorkerExit(t, done, 5*time.Second, "取消持续回收后")
		reclaimStopRequested.Store(false)
		if err != nil {
			t.Errorf("持续回收失败：%v", err)
		} else if rec.Status == "failed" {
			t.Errorf("持续回收失败：%s", rec.LastError)
		}
	}
	go func() {
		defer close(done)
		rec, err = ReclaimUntilDone(ctx)
	}()
	return before, func() *models.LogReclaimState {
		t.Helper()
		awaitWorkerExit(t, done, 10*time.Second, "请求停止持续回收后")
		if err != nil {
			t.Fatalf("回收失败：%v", err)
		}
		return rec
	}
}

// CAS 占位早于第一批写入，此时既可能误判让锁，也可能在释放任何页之前就叫停。
func firstReclaimBatchCommitted(before storageCounters) bool {
	if !ReclaimRunning() {
		return false
	}
	counters, err := readStorageCounters()
	return err == nil && counters.freelist <= before.freelist-reclaimBatchStart
}

func TestStorage_ContinuousReclaimStopsOnRequest(t *testing.T) {
	before, wait := startContinuousReclaim(t)
	waitUntil(t, 2*time.Second, ReclaimRunning, "持续回收没能起跑")
	waitUntil(t, 10*time.Second, func() bool {
		return firstReclaimBatchCommitted(before)
	}, "停止前未观察到首批回收提交")
	if !StopReclaim() {
		t.Fatal("正在跑的时候 StopReclaim 应当返回 true")
	}

	rec := wait()
	if rec.StopReason != "stopped" {
		t.Fatalf("被叫停应当记成 stopped，实得 %q", rec.StopReason)
	}
	if rec.Status != "done" {
		t.Fatalf("被叫停不是失败，状态应当是 done，实得 %q", rec.Status)
	}
	// empty 优先于 stopped；自适应批次没有固定轮数，以剩余页数区分停止与自然结束。
	if rec.FreelistAfter == 0 {
		t.Fatal("现场没造对：一轮就放完了，这条测不到「剩着没放」")
	}
	if rec.FreelistAfter >= before.freelist {
		t.Fatalf("叫停之前跑的那几批应当有成效：%d → %d", before.freelist, rec.FreelistAfter)
	}
	if ReclaimRunning() || ReclaimStopping() {
		t.Fatal("退出来了却还报在跑/正在停——界面会永远停在「回收中」")
	}
}

// 迁移会阻塞取维护锁，持续回收不能在轮间休眠时霸占它。
func TestStorage_ContinuousReclaimYieldsMaintenanceLock(t *testing.T) {
	before, _ := startContinuousReclaim(t)
	waitUntil(t, 10*time.Second, func() bool {
		if !firstReclaimBatchCommitted(before) || !maintenanceMu.TryLock() {
			return false
		}
		maintenanceMu.Unlock()
		return true
	}, "连续回收跑了几轮，维护锁却一次都没空出来——迁移会被饿死")
}

func TestReclaimDue(t *testing.T) {
	policy := func(enabled bool, minBytes int64) *models.LogReclaimPolicy {
		return &models.LogReclaimPolicy{Enabled: enabled, MinBytes: minBytes, CheckIntervalSec: 3600}
	}
	const inc = models.AutoVacuumIncremental
	cases := []struct {
		name   string
		policy *models.LogReclaimPolicy
		av     int64
		free   int64
		want   string
	}{
		{"关着就不动", policy(false, 0), inc, 1 << 30, "disabled"},
		{"没有策略也算关着", nil, inc, 1 << 30, "disabled"},
		{"没开 auto_vacuum：跑了也是空操作", policy(true, 0), models.AutoVacuumNone, 1 << 30, "no_auto_vacuum"},
		{"没到门槛", policy(true, 512<<20), inc, 100 << 20, "below_threshold"},
		{"正好到门槛：跑", policy(true, 100<<20), inc, 100 << 20, ""},
		{"过了门槛：跑", policy(true, 1<<20), inc, 100 << 20, ""},
		{"门槛为 0：只要有一个字节的洞就跑", policy(true, 0), inc, 4096, ""},
	}
	for _, c := range cases {
		if got := reclaimDue(c.policy, c.av, c.free); got != c.want {
			t.Errorf("%s：reclaimDue() = %q，期望 %q", c.name, got, c.want)
		}
	}
}

func saveReclaimPolicy(t *testing.T, policy models.LogReclaimPolicy) {
	t.Helper()
	if err := SaveLogReclaimPolicy(t.Context(), &policy); err != nil {
		t.Fatalf("保存回收策略失败：%v", err)
	}
}

// 周期为零会让调度器空转，越界值必须在保存和读回时都受限。
func TestLogReclaimPolicy_ClampAndRoundTrip(t *testing.T) {
	setupLogCompressTestDB(t)
	t.Cleanup(func() { drainReclaimWake(t) })
	for _, tc := range []struct {
		name  string
		input *models.LogReclaimPolicy
		want  models.LogReclaimPolicy
	}{
		{
			name: "未保存时默认关闭",
			want: models.LogReclaimPolicy{CheckIntervalSec: defaultReclaimCheckSec, MinBytes: defaultReclaimMinBytes},
		},
		{
			name:  "负门槛和零周期",
			input: &models.LogReclaimPolicy{Enabled: true, MinBytes: -1, CheckIntervalSec: 0},
			want:  models.LogReclaimPolicy{Enabled: true, MinBytes: 0, CheckIntervalSec: reclaimMinCheckSec},
		},
		{
			name:  "超过上界",
			input: &models.LogReclaimPolicy{CheckIntervalSec: reclaimMaxCheckSec + 1, MinBytes: reclaimMaxMinBytes + 1},
			want:  models.LogReclaimPolicy{CheckIntervalSec: reclaimMaxCheckSec, MinBytes: reclaimMaxMinBytes},
		},
	} {
		if tc.input != nil {
			saveReclaimPolicy(t, *tc.input)
		}
		got, err := GetLogReclaimPolicy(t.Context())
		if err != nil {
			t.Fatalf("%s：读取策略失败：%v", tc.name, err)
		}
		if *got != tc.want {
			t.Fatalf("%s：回收策略 %+v，期望 %+v", tc.name, *got, tc.want)
		}
	}
}

// 旧周期可能长达 24 小时；只在下一轮重读策略不能及时响应这次保存。
func TestStorage_ReclaimSchedulerWakesOnPolicySave(t *testing.T) {
	fixture := newLogTestDB(t)
	ctx := t.Context()

	// 旧提醒会让首次唤醒假通过。零门槛让空库也能写回执，不依赖多轮回收耗时。
	drainReclaimWake(t)
	t.Cleanup(func() { drainReclaimWake(t) })
	policy := models.LogReclaimPolicy{Enabled: true, MinBytes: 0, CheckIntervalSec: reclaimMaxCheckSec}
	saveReclaimPolicy(t, policy)

	done := startLogReclaimScheduler(ctx)
	fixture.stopWorker = func() {
		awaitWorkerExit(t, done, 5*time.Second, "取消回收调度器后")
		// StartReclaim 独立于调度器的取消信号。换库前必须等它交还库句柄。
		waitUntil(t, 10*time.Second, func() bool { return !ReclaimRunning() }, "回收未退出")
	}

	waitScheduled := func(msg string) *models.LogReclaimState {
		t.Helper()
		var rec *models.LogReclaimState
		waitUntil(t, 10*time.Second, func() bool {
			var err error
			rec, err = GetLogReclaimState(ctx)
			return err == nil && rec.Source == "scheduled" && !ReclaimRunning()
		}, msg)
		return rec
	}
	waitScheduled("首次保存策略没有唤醒调度器")

	// 覆盖首次回执，第二次断言只能由新一趟调度满足。
	saveLogReclaimState(models.LogReclaimState{Status: "done", Source: "manual"})
	if rec := mustReclaimState(t); rec.Source != "manual" {
		t.Fatalf("首次调度回执未被覆盖：source=%q", rec.Source)
	}
	saveReclaimPolicy(t, policy)
	rec := waitScheduled("再次保存策略后 10 秒内没有唤醒调度器")
	if !rec.Continuous {
		t.Fatal("定时回收起的必须是持续模式，否则它的意义就没了")
	}
}

func drainReclaimWake(t *testing.T) {
	t.Helper()
	for {
		select {
		case <-reclaimWake:
		default:
			return
		}
	}
}

func TestLogReclaimPolicy_CorruptIsAnError(t *testing.T) {
	setupLogCompressTestDB(t)
	ctx := context.Background()

	if err := models.SaveConfigValue(ctx, models.KeyLogReclaimPolicy, "{不是 JSON"); err != nil {
		t.Fatal(err)
	}
	if _, err := GetLogReclaimPolicy(ctx); err == nil {
		t.Fatal("策略坏了应当报错，而不是给一份默认值")
	}
}

func waitUntil(t *testing.T, limit time.Duration, cond func() bool, msg string) {
	t.Helper()
	deadline := time.Now().Add(limit)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal(msg)
}

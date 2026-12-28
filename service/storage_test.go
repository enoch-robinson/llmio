package service

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"testing/synctest"
	"time"

	"github.com/atopos31/llmio/internal/testdb"
	"github.com/atopos31/llmio/models"
)

func databaseWithoutAutoVacuum(t *testing.T, rows int) string {
	t.Helper()
	t.Setenv(models.StorageRebuildEnv, "off")
	t.Setenv(models.DBVacuumEnv, "")
	path := filepath.Join(t.TempDir(), "manual.db")
	initLogTestDB(t, path)
	t.Setenv(models.StorageRebuildEnv, "")
	seedBigRows(t, t.Context(), 0, rows, 16<<10)
	return path
}

func autoVacuumOf(t *testing.T, path string) int64 {
	t.Helper()
	// 另开连接验证 auto_vacuum 确实写进了文件头。
	v, err := models.ReadAutoVacuum(testdb.Open(t, path))
	requireNoError(t, err)
	return v
}

func fileSizeOf(t *testing.T, path string) int64 {
	t.Helper()
	info, err := os.Stat(path)
	requireNoError(t, err)
	return info.Size()
}

func requireFileShrank(t *testing.T, before, after int64) {
	t.Helper()
	if after >= before {
		t.Fatalf("文件没有变小：%d → %d 字节", before, after)
	}
}

func mustStorageCounters(t *testing.T) storageCounters {
	t.Helper()
	counters, err := readStorageCounters()
	requireNoError(t, err)
	return counters
}

func deleteForReclaim(t *testing.T, query string) storageCounters {
	t.Helper()
	requireNoError(t, models.DB.WithContext(t.Context()).Exec(query).Error)
	counters := mustStorageCounters(t)
	if counters.freelist == 0 {
		t.Fatal("删行后 freelist 为空，无法验证回收")
	}
	return counters
}

func setupReclaimDB(t *testing.T, rows int) (int64, storageCounters) {
	t.Helper()
	setupLogCompressTestDB(t)
	seedBigRows(t, t.Context(), 0, rows, 16<<10)
	size := fileSizeOf(t, models.DBPath)
	return size, deleteForReclaim(t, "DELETE FROM chat_ios")
}

func mustReclaim(t *testing.T) *models.LogReclaimState {
	t.Helper()
	rec, err := ReclaimFreePages(t.Context())
	requireNoError(t, err)
	return rec
}

func mustReclaimState(t *testing.T) *models.LogReclaimState {
	t.Helper()
	rec, err := GetLogReclaimState(t.Context())
	requireNoError(t, err)
	return rec
}

func TestStorage_ReclaimStatementsMatchFreedPages(t *testing.T) {
	before, _ := setupReclaimDB(t, 60)
	logEqual(t, "新库 auto_vacuum", autoVacuumOf(t, models.DBPath), 2)
	rec := mustReclaim(t)
	logEqual(t, "已释放", ReclaimRunning(), false)
	logEqual(t, "StopReason", rec.StopReason, "empty")
	logEqual(t, "FreelistAfter", rec.FreelistAfter, 0)
	logEqual(t, "Calls", rec.Calls, int(rec.FreedPages))
	logEqual(t, "Calls", rec.Calls, int(rec.FreelistBefore))
	requireFileShrank(t, before, rec.FileSizeAfter)
	if rec.FreedPages <= 0 || rec.FreedBytes <= 0 {
		t.Fatalf("放掉的页数/字节数没记上：pages=%d bytes=%d", rec.FreedPages, rec.FreedBytes)
	}
}

func TestStorage_NoImplicitConversionOrReclaim(t *testing.T) {
	path := databaseWithoutAutoVacuum(t, 40)
	logEqual(t, "off", autoVacuumOf(t, path), 0)
	sizeBefore := fileSizeOf(t, path)

	initLogTestDB(t, path)
	PrepareStorage(t.Context())
	logEqual(t, "autoVacuumOf", autoVacuumOf(t, path), models.AutoVacuumNone)
	logEqual(t, "fileSizeOf", fileSizeOf(t, path), sizeBefore)

	counters := deleteForReclaim(t, "DELETE FROM chat_ios WHERE id % 2 = 0")
	rec := mustReclaim(t)
	logEqual(t, "StopReason", rec.StopReason, "no_auto_vacuum")
	logEqual(t, "FreedPages", rec.FreedPages, 0)
	logEqual(t, "fileSizeOf", fileSizeOf(t, path), counters.fileSize)
}

func enableAutoVacuum(t *testing.T, vacuum string) string {
	t.Helper()
	path := databaseWithoutAutoVacuum(t, 60)
	t.Setenv(models.StorageRebuildEnv, "on")
	t.Setenv(models.DBVacuumEnv, vacuum)
	PrepareStorage(t.Context())
	logEqual(t, "autoVacuumOf", autoVacuumOf(t, path), models.AutoVacuumIncremental)
	rec := mustReclaimState(t)
	logEqual(t, "StopReason", rec.StopReason, "converted")
	logEqual(t, "Source", rec.Source, "startup")
	return path
}

func TestStorage_ReclaimWorksAfterConversion(t *testing.T) {
	path := enableAutoVacuum(t, "")
	deleteForReclaim(t, "DELETE FROM chat_ios")
	before := fileSizeOf(t, path)
	rec := mustReclaim(t)
	if rec.StopReason != "empty" || rec.FreedPages == 0 {
		t.Fatalf("转换之后应当放得动页：reason=%q freed=%d", rec.StopReason, rec.FreedPages)
	}
	requireFileShrank(t, before, fileSizeOf(t, path))
}

// 保留 DB_VACUUM=true 单独开启时的启动期 VACUUM 语义。
func TestStorage_StartupVacuumStillWorks(t *testing.T) {
	databaseWithoutAutoVacuum(t, 60)
	t.Setenv(models.DBVacuumEnv, "true")
	deleteForReclaim(t, "DELETE FROM chat_ios")

	PrepareStorage(t.Context())
	logEqual(t, "启动期 VACUUM", mustStorageCounters(t).freelist, 0)
	rec := mustReclaimState(t)
	logEqual(t, "StopReason", rec.StopReason, "vacuumed")
}

// 转换开着、VACUUM 也开着：只该做**一次**全库重写（转换本身就是 VACUUM）。
func TestStorage_ConversionSubsumesStartupVacuum(t *testing.T) {
	enableAutoVacuum(t, "true")
}

func TestStorage_InsufficientDiskIsSkipped(t *testing.T) {
	const size = 1 << 30
	const need = 2*size + reclaimDiskMargin
	for _, free := range []int64{size, 8 << 30, need - 1, need} {
		logEqual(t, fmt.Sprintf("空闲 %d", free), enoughDisk(free, size), free >= need)
	}
}

// 迁移（或清理）在跑时不许插队：它们动的是同一批页。
func TestStorage_ReclaimRefusesWhenMaintenanceBusy(t *testing.T) {
	setupLogCompressTestDB(t)
	maintenanceMu.Lock()
	defer maintenanceMu.Unlock()

	_, err := ReclaimFreePages(t.Context())
	requireMaintenanceError(t, "维护锁被占时回收", err, ErrMaintenanceBusy)
}

// VACUUM 会重排页、合并空洞，必须比较文件大小，不能用 FreedPages 代替。
func TestStorage_VacuumIsRecordedAsVacuum(t *testing.T) {
	path := databaseWithoutAutoVacuum(t, 60)
	before := deleteForReclaim(t, "DELETE FROM chat_ios")
	run := newBatchRun(models.ReclaimKindVacuum)
	rec, err := run.reclaimFreePages(t.Context(), ReclaimOptions{Source: "manual"})
	requireNoError(t, err)
	logEqual(t, "Kind", rec.Kind, models.ReclaimKindVacuum)
	logEqual(t, "Source", rec.Source, "manual")
	logEqual(t, "status", rec.Status, "done")
	logEqual(t, "stop_reason", rec.StopReason, "vacuumed")
	logEqual(t, "FreelistAfter", rec.FreelistAfter, 0)
	requireFileShrank(t, before.fileSize, fileSizeOf(t, path))

	saved := mustReclaimState(t)
	logEqual(t, "落库回执", *saved, *rec)
}

// started 响应必须与即时状态一致，不能让第二次点击覆盖第一趟回执。
func TestStorage_VacuumPlaceholderIsTakenBeforeReturn(t *testing.T) {
	db := setupLogCompressTestDB(t)
	pool, err := db.DB()
	requireNoError(t, err)
	pool.SetMaxOpenConns(1)
	conn, err := pool.Conn(t.Context())
	requireNoError(t, err)
	defer conn.Close()

	t.Cleanup(func() {
		waitUntil(t, 30*time.Second, func() bool { return !ReclaimRunning() }, "重整没有收工")
	})
	plan, err := StartVacuum(t.Context())
	requireNoError(t, err)
	if plan == nil {
		t.Fatal("StartVacuum 没给回预估数——磁盘不够时界面就说不清'差多少'")
	}
	logEqual(t, "预检所需空间", plan.Need, 2*plan.FileSize+reclaimDiskMargin)
	logEqual(t, "预检空间充足", enoughDisk(plan.Free, plan.FileSize), true)
	logEqual(t, "已占位", ReclaimRunning(), true)
	_, err = StartVacuum(t.Context())
	requireMaintenanceError(t, "再次启动重整", err, ErrReclaimRunning)
}

// 运行中的任务类型不能取自回执：落盘的仍是上一轮记录。
func TestReclaimingKind(t *testing.T) {
	kind, stopping := ReclaimStatus()
	logEqual(t, "空闲", kind, "")
	logEqual(t, "空闲无停止请求", stopping, false)
	logEqual(t, "空闲停止", StopReclaim(), "")
	check := func(kind, want string, stoppable bool) {
		t.Helper()
		_, err := beginReclaim(kind)
		requireNoError(t, err)
		defer activeReclaim.Store(nil)
		got, stopping := ReclaimStatus()
		logEqual(t, kind, got, want)
		logEqual(t, "新任务不继承上一次停止请求", stopping, false)
		logEqual(t, "已占位", ReclaimRunning(), true)
		_, err = ReclaimFreePages(t.Context())
		requireMaintenanceError(t, "已有一轮在回收", err, ErrReclaimRunning)
		logEqual(t, "停止请求", StopReclaim(), want)
		_, stopping = ReclaimStatus()
		logEqual(t, "停止中", stopping, stoppable)
	}
	check(models.ReclaimKindVacuum, models.ReclaimKindVacuum, false)
	check(models.ReclaimKindReclaim, models.ReclaimKindReclaim, true)
	check("something-new", models.ReclaimKindReclaim, true)
}

// 驱动每条 incremental_vacuum 只放一页，多打的语句只会延长写事务。
func TestReclaimNextBatch(t *testing.T) {
	const size = 256
	check := func(free int64, want int) {
		t.Helper()
		if got := reclaimNextBatch(free, size); got != want {
			t.Errorf("剩余 %d 页时请求 %d 页，期望 %d", free, got, want)
		}
	}
	check(-1, 0)
	check(0, 0)
	check(1, 1)
	check(size-1, size-1)
	check(size, size)
	check(size+1, size)
	check(10*size, size)
}

// 线上曾因 512 页一批持锁 8.9 秒，超过 5 秒 busy_timeout 导致请求失败。
// 批量缩得比涨快，避免 I/O 尖峰过后马上回到长写锁窗口。
func TestNextBatchSize(t *testing.T) {
	const (
		size = 512
		fast = reclaimBatchTarget / 2
		half = reclaimBatchTarget * 2
	)
	check := func(name string, size, batch int, took time.Duration, want int) {
		t.Helper()
		if got := nextBatchSize(size, batch, took); got != want {
			t.Errorf("%s：nextBatchSize(%d, %d, %s) = %d，期望 %d", name, size, batch, took, got, want)
		}
	}
	check("正合目标：不动", size, 512, reclaimBatchTarget, 512)
	check("慢一倍：缩一半（缩是止损）", size, 512, half, 256)
	check("慢得再多也只缩一半", size, 512, 8*reclaimBatchTarget, 256)
	check("快一倍：涨一半（涨是试探）", size, 512, fast, 512)
	check("快得多也只涨一半", 128, 128, reclaimBatchTarget/4, 192)
	check("慢到极点也只缩到下限", reclaimBatchMin, reclaimBatchMin, 100*reclaimBatchTarget, reclaimBatchMin)
	check("没打满：不参与调整", size, 100, 10*reclaimBatchTarget, 512)
	check("量到 0：不参与调整", size, 512, 0, 512)
}

func TestReclaimVerdict(t *testing.T) {
	check := func(name string, before, after int64, elapsed time.Duration, want string) {
		t.Helper()
		if got := reclaimVerdict(before, after, elapsed, false); got != want {
			t.Errorf("%s：reclaimVerdict(%d, %d, %v) = %q，期望 %q", name, before, after, elapsed, got, want)
		}
	}
	check("放完了", 100, 0, 0, "empty")
	check("放完了且已到点：报放完了", 100, 0, reclaimBudget, "empty")
	check("一页没少：停滞", 100, 100, 0, "stalled")
	check("反而变多：也是停滞", 100, 120, 0, "stalled")
	check("停滞且已到点：停滞排在前面", 100, 100, reclaimBudget, "stalled")
	check("还有得放：接着放", 100, 50, 0, "")
	check("还有得放但到点了", 100, 50, reclaimBudget, "budget")
	check("差一点到点：接着放", 100, 50, reclaimBudget-time.Millisecond, "")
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
	n, err := reclaimBatch(t.Context(), batch)
	requireNoError(t, err)
	logEqual(t, "回收语句数", n, batch)
	after := mustStorageCounters(t)
	if freed := before.freelist - after.freelist; freed != int64(batch) {
		t.Fatalf("打了 %d 条语句却放掉 %d 页——一条一页这条事实变了，"+
			"reclaimBatch* / reclaimBudget 都要按新的数重新推", batch, freed)
	}
}

func TestStorage_ManualReclaimIsRecorded(t *testing.T) {
	setupReclaimDB(t, 400)
	logEqual(t, "初始状态", mustReclaimState(t).Status, "idle")
	got := mustReclaim(t)
	logEqual(t, "Continuous", got.Continuous, false)
	logEqual(t, "Rounds", got.Rounds, 1)
	rec := mustReclaimState(t)
	logEqual(t, "Status", rec.Status, "done")
	logEqual(t, "Source", rec.Source, "manual")
	if rec.StartedAt == "" || rec.FinishedAt == "" {
		t.Fatalf("起止时刻都要记：%+v", rec)
	}
}

// 持续模式一批一轮，限制连续持有写锁的时间；单轮模式只受时间预算约束。
func TestReclaimBatchesPerRound(t *testing.T) {
	logEqual(t, "reclaimVerdict", reclaimVerdict(100, 50, 0, true), "budget")
	logEqual(t, "reclaimVerdict", reclaimVerdict(100, 50, 0, false), "")
}

// 批量随耗时自适应，轮数只能按每批页数的上下界断言。
func TestStorage_ContinuousReclaimDrainsInManyRounds(t *testing.T) {
	_, before := setupReclaimDB(t, 400)
	minRounds := int((before.freelist + reclaimBatchMax - 1) / reclaimBatchMax)
	if minRounds < 3 {
		t.Fatalf("现场没造对：freelist 只有 %d 页，凑不出几轮", before.freelist)
	}

	rec, err := ReclaimUntilDone(t.Context())
	requireNoError(t, err)
	logEqual(t, "Continuous", rec.Continuous, true)
	logEqual(t, "StopReason", rec.StopReason, "empty")
	logEqual(t, "FreelistAfter", rec.FreelistAfter, 0)
	maxRounds := int((before.freelist + reclaimBatchMin - 1) / reclaimBatchMin)
	if rec.Rounds < minRounds || rec.Rounds > maxRounds {
		t.Fatalf("起始 %d 页，轮数应当落在 %d–%d 之间（每轮放 %d–%d 页），实得 %d 轮",
			before.freelist, minRounds, maxRounds, reclaimBatchMin, reclaimBatchMax, rec.Rounds)
	}
	logEqual(t, "Calls", rec.Calls, int(rec.FreedPages))
	if rec.Rounds != 1 && rec.DurationMs < int64(rec.Rounds-1)*reclaimContinuousPause.Milliseconds() {
		t.Fatalf("%d 轮之间的松手时间没算进耗时：%d ms", rec.Rounds, rec.DurationMs)
	}
}

func TestStorage_ContinuousReclaimStopsOnRequest(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		_, before := setupReclaimDB(t, 400)
		requireNoError(t, StartReclaim(t.Context(), ReclaimOptions{Source: "manual", Continuous: true}))
		logEqual(t, "启动即占位", ReclaimRunning(), true)
		synctest.Wait() // 首批已提交，虚拟时钟停在批间休眠。
		if !maintenanceMu.TryLock() {
			t.Fatal("持续回收在批间没有释放维护锁")
		}
		maintenanceMu.Unlock()
		logEqual(t, "接受停止请求", StopReclaim(), models.ReclaimKindReclaim)
		synctest.Wait()
		rec := mustReclaimState(t)
		logEqual(t, "StopReason", rec.StopReason, "stopped")
		logEqual(t, "Status", rec.Status, "done")
		logEqual(t, "只回收首批", before.freelist-rec.FreelistAfter, reclaimBatchStart)
		if kind, stopping := ReclaimStatus(); kind != "" || stopping || ReclaimRunning() {
			t.Fatal("任务结束后仍报回收中")
		}
	})
}

func TestReclaimDue(t *testing.T) {
	policy := func(enabled bool, minBytes int64) *models.LogReclaimPolicy {
		return &models.LogReclaimPolicy{Enabled: enabled, MinBytes: minBytes, CheckIntervalSec: 3600}
	}
	const inc = models.AutoVacuumIncremental
	check := func(name string, policy *models.LogReclaimPolicy, av, free int64, want string) {
		t.Helper()
		if got := reclaimDue(policy, av, free); got != want {
			t.Errorf("%s：reclaimDue() = %q，期望 %q", name, got, want)
		}
	}
	check("关着就不动", policy(false, 0), inc, 1<<30, "disabled")
	check("没有策略也算关着", nil, inc, 1<<30, "disabled")
	check("没开 auto_vacuum：跑了也是空操作", policy(true, 0), models.AutoVacuumNone, 1<<30, "no_auto_vacuum")
	check("没到门槛", policy(true, 512<<20), inc, 100<<20, "below_threshold")
	check("正好到门槛：跑", policy(true, 100<<20), inc, 100<<20, "")
	check("过了门槛：跑", policy(true, 1<<20), inc, 100<<20, "")
	check("门槛为 0：只要有一个字节的洞就跑", policy(true, 0), inc, 4096, "")
}

func saveReclaimPolicy(t *testing.T, policy models.LogReclaimPolicy) {
	t.Helper()
	requireNoError(t, SaveLogReclaimPolicy(t.Context(), &policy))
}

func isolateReclaimWake(t *testing.T) {
	previous := reclaimWake
	reclaimWake = make(chan struct{}, 1)
	t.Cleanup(func() { reclaimWake = previous })
}

// 周期为零会让调度器空转，越界值必须在保存和读回时都受限。
func TestLogReclaimPolicy_ClampAndRoundTrip(t *testing.T) {
	setupLogCompressTestDB(t)
	isolateReclaimWake(t)
	check := func(name string, want models.LogReclaimPolicy) {
		t.Helper()
		got, err := GetLogReclaimPolicy(t.Context())
		requireNoError(t, err)
		logEqual(t, name, *got, want)
	}
	check("未保存时默认关闭", models.LogReclaimPolicy{CheckIntervalSec: defaultReclaimCheckSec, MinBytes: defaultReclaimMinBytes})
	saveReclaimPolicy(t, models.LogReclaimPolicy{Enabled: true, MinBytes: -1})
	check("负门槛和零周期", models.LogReclaimPolicy{Enabled: true, CheckIntervalSec: reclaimMinCheckSec})
	saveReclaimPolicy(t, models.LogReclaimPolicy{CheckIntervalSec: reclaimMaxCheckSec + 1, MinBytes: reclaimMaxMinBytes + 1})
	check("超过上界", models.LogReclaimPolicy{CheckIntervalSec: reclaimMaxCheckSec, MinBytes: reclaimMaxMinBytes})
}

// 旧周期可能长达 24 小时；只在下一轮重读策略不能及时响应这次保存。
func TestStorage_ReclaimSchedulerWakesOnPolicySave(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		isolateReclaimWake(t)
		setupLogCompressTestDB(t)
		StartLogReclaimScheduler(t.Context())
		t.Cleanup(synctest.Wait)
		synctest.Wait()
		// 零门槛让空库也能写回执；不推进虚拟时钟，只允许保存动作唤醒。
		for _, enabled := range []bool{true, false, true} {
			saveLogReclaimState(models.LogReclaimState{Status: "done", Source: "manual"})
			saveReclaimPolicy(t, models.LogReclaimPolicy{Enabled: enabled, CheckIntervalSec: reclaimMaxCheckSec})
			synctest.Wait()
			rec := mustReclaimState(t)
			if enabled {
				logEqual(t, "启用即回收", rec.Source, "scheduled")
				logEqual(t, "持续回收", rec.Continuous, true)
			} else {
				logEqual(t, "关闭后保留原回执", rec.Source, "manual")
			}
		}
	})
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

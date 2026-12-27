package service

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"sync/atomic"
	"time"

	"github.com/atopos31/llmio/models"
	"github.com/atopos31/llmio/pkg/env"
	"github.com/atopos31/llmio/pkg/sqlitex"
	"gorm.io/gorm"
)

const (
	// 1. **生产驱动（glebarez/sqlite）忽略那个参数。** `incremental_vacuum(1)`、
	//    `(4096)`、无参形态，都**恰好放掉一页**；N∈{1,2,16,64,1024,4096} 逐一验过。
	//    同一份文件换 modernc.org/sqlite 直连则一次放掉约 4,093 页——**差别在驱动，
	//    不在 GORM**（同一个库用裸 database/sql 走 glebarez 也是 1 页）。
	reclaimBatchMax   = 512
	reclaimBatchMin   = 16
	reclaimBatchStart = 64
	// reclaimBatchTarget 是一批**想要**占多久，取 busy_timeout 的一半。
	reclaimBatchTarget = 2500 * time.Millisecond

	reclaimBudget          = 90 * time.Second
	reclaimDiskMargin      = 64 << 20
	reclaimContinuousPause = 100 * time.Millisecond

	defaultReclaimMinBytes = 256 << 20
	defaultReclaimCheckSec = 3600
	reclaimMaxCheckSec     = 86400
	reclaimMinCheckSec     = 60
	reclaimMaxMinBytes     = 1 << 40
)

type reclaimRun struct {
	kind string
	stop atomic.Bool
}

var activeReclaim atomic.Pointer[reclaimRun]

func ReclaimRunning() bool { return activeReclaim.Load() != nil }

func ReclaimingKind() string {
	run := activeReclaim.Load()
	if run == nil {
		return ""
	}
	if run.kind == models.ReclaimKindVacuum {
		return run.kind
	}
	return models.ReclaimKindReclaim
}

func ReclaimStopping() bool {
	run := activeReclaim.Load()
	return run != nil && run.stop.Load()
}

func StopReclaim() bool {
	run := activeReclaim.Load()
	if run == nil || run.kind == models.ReclaimKindVacuum {
		return false
	}
	run.stop.Store(true)
	return true
}

type ReclaimOptions struct {
	Continuous bool
	Source     string
}

func PrepareStorage(ctx context.Context) {
	size, err := DBFileSize()
	if err != nil {
		slog.Warn("storage: 量不到库文件大小，跳过存储层维护", "error", err)
		return
	}

	vacuumRequested := env.GetWithDefault(models.DBVacuumEnv, false)
	rebuild := models.StorageRebuildMode()

	av, err := models.ReadAutoVacuum(models.DB)
	if err != nil {
		slog.Warn("storage: 读 auto_vacuum 失败，跳过存储层维护", "error", err)
		return
	}

	convert := rebuild == "on" && av != models.AutoVacuumIncremental
	if !convert && !vacuumRequested {
		return
	}
	plan, err := planVacuum(size)
	if errors.Is(err, ErrVacuumNoSpace) {
		slog.Warn("storage: 磁盘不够，跳过存储层维护", "free", plan.Free, "need", plan.Need, "db_size", size)
		saveLogReclaimState(models.LogReclaimState{
			Status: "done", StopReason: "insufficient_space",
			FileSizeBefore: size, FileSizeAfter: size,
			LastError: fmt.Sprintf("空闲 %d < 需要 %d", plan.Free, plan.Need),
		})
		return
	}
	if err != nil {
		slog.Warn("storage: 查不到磁盘空闲，跳过存储层维护", "error", err)
		saveLogReclaimState(models.LogReclaimState{
			Status: "failed", StopReason: "failed",
			LastError: fmt.Sprintf("查磁盘空闲失败：%v", err),
		})
		return
	}
	before, _ := readStorageCounters()
	before.fileSize = size
	runVacuum(ctx, before, "startup", convert)
}

type VacuumPlan struct {
	FileSize int64 `json:"file_size"`
	Free     int64 `json:"free_bytes"`
	Need     int64 `json:"need_bytes"`
}

var ErrVacuumNoSpace = errors.New("storage: 空闲磁盘不够这一次重整")

func vacuumNeed(size int64) int64 {
	return 2*size + reclaimDiskMargin
}

func enoughDisk(free, dbSize int64) bool {
	return free >= vacuumNeed(dbSize)
}

func planVacuum(size int64) (*VacuumPlan, error) {
	free, err := diskFree(filepath.Dir(models.DBPath))
	if err != nil {
		return nil, err
	}
	plan := &VacuumPlan{FileSize: size, Free: free, Need: vacuumNeed(size)}
	if !enoughDisk(free, size) {
		return plan, ErrVacuumNoSpace
	}
	return plan, nil
}

func StartVacuum(ctx context.Context) (*VacuumPlan, error) {
	size, err := DBFileSize()
	if err != nil {
		return nil, err
	}
	plan, err := planVacuum(size)
	if err != nil {
		return plan, err
	}
	return plan, startStorage(ctx, models.ReclaimKindVacuum, ReclaimOptions{Source: "manual"})
}

func runVacuum(ctx context.Context, before storageCounters, source string, convert bool) (*models.LogReclaimState, error) {
	startup := source == "startup"
	start := time.Now()
	rec := before.record(models.ReclaimKindVacuum, source, start)
	if !startup {
		start = time.Now()
	}
	err := vacuumOnOneConnection(ctx, convert)
	rec.DurationMs = time.Since(start).Milliseconds()
	before.finish(rec, startup)
	rec.StopReason = "vacuumed"
	if convert {
		rec.StopReason = "converted"
	}
	setReclaimResult(rec, err)
	if startup {
		switch {
		case err != nil:
			slog.Error("storage: 启动期整理失败（服务照常启动）", "error", err)
		case convert:
			slog.Info("storage: 已转成 auto_vacuum=INCREMENTAL", "duration", time.Since(start), "file_size", rec.FileSizeAfter)
		default:
			slog.Info("storage: 启动期 VACUUM 完成", "duration", time.Since(start), "file_size", rec.FileSizeAfter)
		}
		saveLogReclaimState(*rec)
		return rec, err
	}
	saveLogReclaimState(*rec)
	if err != nil {
		slog.Error("storage: 重整失败", "error", err, "耗时", rec.DurationMs)
	} else {
		slog.Info("storage: 重整（VACUUM）完成", "文件", rec.FileSizeBefore, "→", rec.FileSizeAfter,
			"放掉页", rec.FreedPages, "耗时", rec.DurationMs)
	}
	return rec, err
}

// vacuumOnOneConnection 在**同一条连接**上执行 `PRAGMA auto_vacuum=?; VACUUM`。
// VACUUM 不能在事务里跑，所以这里不用 Transaction，用 Connection（钉住一条
// 连接，但不开会话事务）。
func vacuumOnOneConnection(ctx context.Context, convert bool) error {
	pool, err := models.DB.DB()
	if err != nil {
		return err
	}
	return models.DB.WithContext(ctx).Connection(func(tx *gorm.DB) error {
		return sqlitex.RunMaintenance(ctx, pool, func() error {
			if err := tx.Exec(`PRAGMA busy_timeout = 60000`).Error; err != nil {
				return fmt.Errorf("放宽 busy_timeout: %w", err)
			}
			// 这条连接**会回到连接池**：耐心必须改回去。等锁时别的连接全在排队，
			// 一条带着 60 秒耐心的写请求会把一次锁风暴的窗口拉长到分钟级——而它
			// 本来只需要撑过 VACUUM 这一次等锁。默认值 5000ms 与驱动一致。
			defer func() {
				_ = tx.Exec(`PRAGMA busy_timeout = 5000`).Error
			}()
			if convert {
				if err := tx.Exec(`PRAGMA auto_vacuum = 2`).Error; err != nil {
					return fmt.Errorf("设 auto_vacuum: %w", err)
				}
			}
			if err := tx.Exec(`VACUUM`).Error; err != nil {
				return fmt.Errorf("VACUUM: %w", err)
			}
			return nil
		})
	})
}

func ReclaimFreePages(ctx context.Context) (*models.LogReclaimState, error) {
	return reclaimGuarded(ctx, ReclaimOptions{Source: "manual"})
}

func ReclaimUntilDone(ctx context.Context) (*models.LogReclaimState, error) {
	return reclaimGuarded(ctx, ReclaimOptions{Continuous: true, Source: "manual"})
}

func beginReclaim(kind string) (*reclaimRun, error) {
	run := &reclaimRun{kind: kind}
	if !activeReclaim.CompareAndSwap(nil, run) {
		return nil, ErrReclaimRunning
	}
	return run, nil
}

func reclaimGuarded(ctx context.Context, opts ReclaimOptions) (*models.LogReclaimState, error) {
	run, err := beginReclaim(models.ReclaimKindReclaim)
	if err != nil {
		return nil, err
	}
	defer activeReclaim.Store(nil)
	return run.reclaimFreePages(ctx, opts)
}

func StartReclaim(ctx context.Context, opts ReclaimOptions) error {
	return startStorage(ctx, models.ReclaimKindReclaim, opts)
}

func startStorage(ctx context.Context, kind string, opts ReclaimOptions) error {
	run, err := beginReclaim(kind)
	if err != nil {
		return err
	}
	go func() {
		defer activeReclaim.Store(nil)
		if _, err := run.reclaimFreePages(context.WithoutCancel(ctx), opts); err != nil {
			message := "storage: 增量回收没能跑起来"
			if kind == models.ReclaimKindVacuum {
				message = "storage: 重整没能跑起来"
			}
			slog.Error(message, "error", err)
		}
	}()
	return nil
}

func (run *reclaimRun) reclaimFreePages(ctx context.Context, opts ReclaimOptions) (*models.LogReclaimState, error) {
	if !maintenanceMu.TryLock() {
		return nil, ErrMaintenanceBusy
	}
	locked := true
	defer func() {
		if locked {
			maintenanceMu.Unlock()
		}
	}()
	before, err := readStorageCounters()
	if err != nil {
		return nil, err
	}
	if run.kind == models.ReclaimKindVacuum {
		return runVacuum(ctx, before, "manual", false)
	}
	rec := before.record(models.ReclaimKindReclaim, opts.Source, time.Now())
	rec.Continuous = opts.Continuous
	if before.autoVacuum != models.AutoVacuumIncremental {
		rec.Status, rec.StopReason = "done", "no_auto_vacuum"
		before.finish(rec, false)
		saveLogReclaimState(*rec)
		return rec, nil
	}
	start := time.Now()
	rec.BatchSize = reclaimBatchStart
	current := before
	for {
		rec.StopReason, err = run.round(ctx, rec, current.freelist)
		rec.Rounds++
		if rec.StopReason != "budget" || !rec.Continuous {
			break
		}
		maintenanceMu.Unlock()
		locked = false
		if !sleepBetweenBatches(ctx, reclaimContinuousPause, &run.stop) {
			rec.StopReason = "stopped"
			break
		}
		locked = maintenanceMu.TryLock()
		if !locked {
			rec.StopReason = "busy"
			break
		}
		current, err = readStorageCounters()
		if err != nil {
			break
		}
		if current.freelist == 0 {
			rec.StopReason = "empty"
			break
		}
	}
	setReclaimResult(rec, err)
	before.finish(rec, false)
	rec.DurationMs = time.Since(start).Milliseconds()
	saveLogReclaimState(*rec)
	slog.Info("storage: 增量回收收工",
		"原因", rec.StopReason, "持续", rec.Continuous, "轮数", rec.Rounds,
		"放掉页", rec.FreedPages, "批量收敛到", rec.BatchSize,
		"文件", rec.FileSizeBefore, "→", rec.FileSizeAfter, "耗时", rec.DurationMs)
	return rec, nil
}

func (run *reclaimRun) round(ctx context.Context, rec *models.LogReclaimState, freelist int64) (string, error) {
	start := time.Now()
	for !run.stop.Load() {
		batch := reclaimNextBatch(freelist, rec.BatchSize)
		if batch == 0 {
			return "empty", nil
		}
		batchStart := time.Now()
		completed, err := reclaimBatch(ctx, batch)
		took := time.Since(batchStart)
		if err != nil {
			slog.Error("storage: 增量回收失败", "error", err)
			return "", err
		}
		rec.BatchSize = nextBatchSize(rec.BatchSize, completed, took)
		rec.Calls += completed
		now, err := readStorageCounters()
		if err != nil {
			return "", err
		}
		reason := reclaimVerdict(freelist, now.freelist, time.Since(start), rec.Continuous)
		if reason == "stalled" {
			rec.LastError = fmt.Sprintf("这批放完 freelist 反而没减少：%d → %d", freelist, now.freelist)
			slog.Warn("storage: 增量回收原地踏步，收工", "freelist", now.freelist)
		}
		if reason != "" {
			return reason, nil
		}
		freelist = now.freelist
	}
	return "stopped", nil
}

func reclaimNextBatch(freelist int64, size int) int {
	return int(min(max(freelist, 0), int64(size)))
}

func nextBatchSize(size, batch int, took time.Duration) int {
	return sizeForTarget(size, batch, took, reclaimBatchTarget)
}

func sizeForTarget(size, batch int, took, target time.Duration) int {
	if batch < size || took <= 0 {
		return size
	}
	scaled := int(float64(batch) * float64(target) / float64(took))
	scaled = min(max(scaled, size/2), size*3/2)
	return min(max(scaled, reclaimBatchMin), reclaimBatchMax)
}

func reclaimVerdict(freelistBefore, freelistAfter int64, elapsed time.Duration, continuous bool) string {
	switch {
	case freelistAfter == 0:
		return "empty"
	case freelistAfter >= freelistBefore:
		return "stalled"
	case continuous || elapsed >= reclaimBudget:
		return "budget"
	}
	return ""
}

func reclaimBatch(ctx context.Context, batch int) (int, error) {
	pool, err := models.DB.DB()
	if err != nil {
		return 0, err
	}
	completed := 0
	err = models.DB.WithContext(sqlitex.Maintenance(ctx)).Transaction(func(tx *gorm.DB) error {
		start := time.Now()
		for i := 0; i < batch; i++ {
			if err := tx.Exec(`PRAGMA incremental_vacuum(1)`).Error; err != nil {
				return fmt.Errorf("第 %d 条 incremental_vacuum: %w", i+1, err)
			}
			completed++
			if time.Since(start) >= 10*time.Millisecond && sqlitex.Waiting(pool) {
				break
			}
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	return completed, nil
}

func (before storageCounters) record(kind, source string, start time.Time) *models.LogReclaimState {
	return &models.LogReclaimState{
		Kind:           kind,
		Source:         source,
		StartedAt:      start.Format(time.RFC3339),
		FileSizeBefore: before.fileSize,
		FreelistBefore: before.freelist,
	}
}

func setReclaimResult(rec *models.LogReclaimState, err error) {
	rec.Status = "done"
	if err != nil {
		rec.Status, rec.StopReason = "failed", "failed"
		rec.LastError = err.Error()
	}
}

func (before storageCounters) finish(rec *models.LogReclaimState, startup bool) {
	if startup {
		rec.FinishedAt = time.Now().Format(time.RFC3339)
	}
	after, err := readStorageCounters()
	if !startup {
		rec.FinishedAt = time.Now().Format(time.RFC3339)
		if err != nil {
			slog.Warn("storage: 回收后量库失败", "error", err)
			rec.FileSizeAfter = before.fileSize
			rec.FreelistAfter = before.freelist
			return
		}
		rec.PageSize = after.pageSize
	}
	rec.FileSizeAfter = after.fileSize
	rec.FreelistAfter = after.freelist
	rec.FreedPages = before.freelist - after.freelist
	rec.FreedBytes = rec.FreedPages * before.pageSize
}

// storageCounters 是回收要用的那几个数。单独抽出来而不是复用 DBStats：
// 这里要的是**此刻**的数，不能走那 5 秒冷却（回收前后各量一次，差就是结果）。
type storageCounters struct {
	pageSize   int64
	freelist   int64
	fileSize   int64
	autoVacuum int64
}

func readStorageCounters() (storageCounters, error) {
	size, err := DBFileSize()
	if err != nil {
		return storageCounters{}, err
	}
	c := storageCounters{fileSize: size}
	for _, q := range []struct {
		sql string
		dst *int64
	}{
		{`PRAGMA page_size`, &c.pageSize},
		{`PRAGMA freelist_count`, &c.freelist},
		{`PRAGMA auto_vacuum`, &c.autoVacuum},
	} {
		if err := models.DB.Raw(q.sql).Row().Scan(q.dst); err != nil {
			return c, err
		}
	}
	return c, nil
}

var ErrReclaimRunning = errors.New("storage: 已经有一轮回收在跑")

var ErrReclaimNotNeeded = errors.New("storage: auto_vacuum 不是 INCREMENTAL，增量回收是空操作")

func GetLogReclaimState(ctx context.Context) (*models.LogReclaimState, error) {
	state, err := loadLogConfig(ctx, models.KeyLogReclaimState, "reclaim state", &models.LogReclaimState{Status: "idle"})
	if err == nil && state.Status == "" {
		state.Status = "idle"
	}
	return state, err
}

// saveLogReclaimState 记一条回收记录。**失败只记日志**：
// 一次存储层整理没被记下来，不该让调用它的那条路失败。
func saveLogReclaimState(rec models.LogReclaimState) {
	if err := saveLogConfig(context.Background(), models.KeyLogReclaimState, rec); err != nil {
		slog.Error("storage: 写回收记录失败", "error", err)
	}
}

func DefaultLogReclaimPolicy() *models.LogReclaimPolicy {
	return &models.LogReclaimPolicy{
		MinBytes:         defaultReclaimMinBytes,
		CheckIntervalSec: defaultReclaimCheckSec,
	}
}

func GetLogReclaimPolicy(ctx context.Context) (*models.LogReclaimPolicy, error) {
	policy, err := loadLogConfig(ctx, models.KeyLogReclaimPolicy, "reclaim policy", DefaultLogReclaimPolicy())
	if err == nil {
		clampLogReclaimPolicy(policy)
	}
	return policy, err
}

func EnsureLogReclaimPolicyConfig(ctx context.Context) error {
	return models.EnsureConfigIfMissing(ctx, models.KeyLogReclaimPolicy, DefaultLogReclaimPolicy())
}

func clampLogReclaimPolicy(p *models.LogReclaimPolicy) {
	p.MinBytes = min(max(p.MinBytes, 0), reclaimMaxMinBytes)
	p.CheckIntervalSec = min(max(p.CheckIntervalSec, reclaimMinCheckSec), reclaimMaxCheckSec)
}

func SaveLogReclaimPolicy(ctx context.Context, policy *models.LogReclaimPolicy) error {
	clampLogReclaimPolicy(policy)
	if err := saveLogConfig(ctx, models.KeyLogReclaimPolicy, policy); err != nil {
		return err
	}
	select {
	case reclaimWake <- struct{}{}:
	default:
	}
	return nil
}

var reclaimWake = make(chan struct{}, 1)

func reclaimDue(policy *models.LogReclaimPolicy, autoVacuum int64, freelistBytes int64) string {
	switch {
	case policy == nil || !policy.Enabled:
		return "disabled"
	case autoVacuum != models.AutoVacuumIncremental:
		return "no_auto_vacuum"
	case freelistBytes < policy.MinBytes:
		return "below_threshold"
	}
	return ""
}

func StartLogReclaimScheduler(ctx context.Context) {
	startLogReclaimScheduler(ctx)
}

func startLogReclaimScheduler(ctx context.Context) <-chan struct{} {
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			policy, err := GetLogReclaimPolicy(ctx)
			if err != nil {
				slog.Error("storage: 读回收策略失败", "error", err)
				policy = DefaultLogReclaimPolicy()
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(time.Duration(policy.CheckIntervalSec) * time.Second):
			case <-reclaimWake:
			}
			scheduleReclaim(ctx, policy)
		}
	}()
	return done
}

func scheduleReclaim(ctx context.Context, policy *models.LogReclaimPolicy) {
	if ReclaimRunning() {
		return
	}
	counters, err := readStorageCounters()
	if err != nil {
		slog.Warn("storage: 定时回收量库失败，跳过这一眼", "error", err)
		return
	}
	freelistBytes := counters.freelist * counters.pageSize
	reason := reclaimDue(policy, counters.autoVacuum, freelistBytes)
	if reason == "" && !maintenanceMu.TryLock() {
		reason = "busy"
	}
	if reason != "" {
		slog.Debug("storage: 这一眼不回收", "原因", reason, "可回收字节", freelistBytes)
		return
	}
	maintenanceMu.Unlock()
	slog.Info("storage: 定时回收起跑", "可回收字节", freelistBytes, "门槛", policy.MinBytes)
	err = StartReclaim(ctx, ReclaimOptions{Continuous: true, Source: "scheduled"})
	if err != nil && !errors.Is(err, ErrReclaimRunning) {
		slog.Error("storage: 定时回收没能起跑", "error", err)
	}
}

package handler

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"

	"github.com/atopos31/llmio/common"
	"github.com/atopos31/llmio/models"
	"github.com/atopos31/llmio/service"
	"github.com/gin-gonic/gin"
)

type compressStatus struct {
	SQLite          service.SQLiteStatus      `json:"sqlite"`
	Policy          *models.LogCompressPolicy `json:"policy"`
	State           *models.LogCompressState  `json:"state"`
	DecompressState *models.LogCompressState  `json:"decompress_state"`
	Backup          models.LogCompressBackup  `json:"backup"`
	DB              *service.DBStats          `json:"db"`
	Reclaim         *models.LogReclaimState   `json:"reclaim"`
	ReclaimPolicy   *models.LogReclaimPolicy  `json:"reclaim_policy"`
	Running         bool                      `json:"running"`
	Reclaiming      bool                      `json:"reclaiming"`
	ReclaimingKind  string                    `json:"reclaiming_kind"`
	ReclaimStopping bool                      `json:"reclaim_stopping"`
}

// Reclaim 是上一次的回执，不能拿它的 Kind 判断此刻能否停止。
func (st *compressStatus) refreshLive() {
	st.SQLite = service.ReadSQLiteStatus()
	st.Running = service.CompressRunning()
	st.ReclaimingKind = service.ReclaimingKind()
	st.Reclaiming = st.ReclaimingKind != ""
	st.ReclaimStopping = service.ReclaimStopping()
}

func GetCompressionStatus(c *gin.Context) {
	// VACUUM 持排他锁，轮询不能每次都等满 busy_timeout。
	if service.ReclaimingKind() == models.ReclaimKindVacuum && serveCachedStatus(c) {
		return
	}
	st, err := buildCompressionStatus(c.Request.Context())
	if err != nil {
		if service.IsBusyErr(err) && serveCachedStatus(c) {
			return
		}
		common.InternalServerError(c, err.Error())
		return
	}
	rememberCompressionStatus(st)
	common.Success(c, st)
}

func buildCompressionStatus(ctx context.Context) (compressStatus, error) {
	var st compressStatus
	var err error
	if st.Policy, err = service.GetLogCompressPolicy(ctx); err != nil {
		return compressStatus{}, fmt.Errorf("Failed to load compression policy: %w", err)
	}
	if st.State, err = service.GetLogCompressState(ctx); err != nil {
		return compressStatus{}, fmt.Errorf("Failed to load compression state: %w", err)
	}
	if st.DecompressState, err = service.GetLogDecompressState(ctx); err != nil {
		return compressStatus{}, fmt.Errorf("Failed to load decompress state: %w", err)
	}
	if st.Reclaim, err = service.GetLogReclaimState(ctx); err != nil {
		return compressStatus{}, fmt.Errorf("Failed to load reclaim state: %w", err)
	}
	if st.ReclaimPolicy, err = service.GetLogReclaimPolicy(ctx); err != nil {
		return compressStatus{}, fmt.Errorf("Failed to load reclaim policy: %w", err)
	}
	// 统计量不到时仍给进度；备份判定另走文件系统，不用可能过期的统计。
	st.DB = service.ReadDBStats(ctx)
	size, _ := service.DBFileSize()
	st.Backup = service.VerifyBackup(backupPath(), size)
	st.refreshLive()
	return st, nil
}

var (
	statusMu           sync.Mutex
	lastGoodStatus     *compressStatus
	lastGoodStatusPath string
)

func snapshotCopy[T any](p *T) *T {
	if p == nil {
		return nil
	}
	return new(*p)
}

func rememberCompressionStatus(st compressStatus) {
	st.Policy = snapshotCopy(st.Policy)
	st.State = snapshotCopy(st.State)
	st.DecompressState = snapshotCopy(st.DecompressState)
	st.Reclaim = snapshotCopy(st.Reclaim)
	st.ReclaimPolicy = snapshotCopy(st.ReclaimPolicy)
	st.DB = snapshotCopy(st.DB)
	statusMu.Lock()
	lastGoodStatus = &st
	lastGoodStatusPath = models.DBPath
	statusMu.Unlock()
}

func serveCachedStatus(c *gin.Context) bool {
	statusMu.Lock()
	st, path := lastGoodStatus, lastGoodStatusPath
	statusMu.Unlock()
	if st == nil || path != models.DBPath {
		return false
	}
	out := *st
	if st.DB != nil {
		out.DB = new(*st.DB)
		out.DB.Stale = true
	}
	out.refreshLive()
	common.Success(c, out)
	return true
}

func updateMaintenancePolicy[T any](c *gin.Context, kind string,
	save func(context.Context, *T) error, load func(context.Context) (*T, error),
) {
	var req T
	if !bindJSON(c, &req, "Invalid request: ") {
		return
	}
	ctx := c.Request.Context()
	if apiFailed(c, save(ctx, &req), "Failed to save "+kind+" policy: ") {
		return
	}
	policy, err := load(ctx)
	apiResult(c, policy, err, "Failed to reload "+kind+" policy: ")
}

func UpdateReclaimPolicy(c *gin.Context) {
	updateMaintenancePolicy(c, "reclaim", service.SaveLogReclaimPolicy, service.GetLogReclaimPolicy)
}

func UpdateCompressionPolicy(c *gin.Context) {
	updateMaintenancePolicy(c, "compression", service.SaveLogCompressPolicy, service.GetLogCompressPolicy)
}

// 占位由 service.Start* 在返回之前完成，预检不能代替这次裁决。
func maintenanceStarted(c *gin.Context, err error, conflict string, receipt gin.H) {
	if err != nil {
		common.BadRequest(c, conflict)
		return
	}
	receipt["started"] = true
	common.Success(c, receipt)
}

func RunCompression(c *gin.Context) {
	var req struct {
		Full                bool `json:"full"`
		AcknowledgeNoBackup bool `json:"acknowledge_no_backup"`
	}
	if c.Request.ContentLength > 0 && !bindJSON(c, &req, "Invalid request: ") {
		return
	}
	const conflict = "已有一轮迁移在执行，请等它结束或先暂停"
	if service.CompressRunning() {
		common.BadRequest(c, conflict)
		return
	}

	// 只量文件大小，避免扫表撞锁。无法判断备份是否够新时不能跳过预检。
	size, err := service.DBFileSize()
	if apiFailed(c, err, "Failed to read database size: ") {
		return
	}
	backup := service.VerifyBackup(backupPath(), size)
	if backup.Source != "manual" {
		if !req.AcknowledgeNoBackup {
			common.BadRequest(c, "没有探测到可用备份（"+backup.Path+"，"+backup.Source+"）——"+
				"迁移会原地改写历史行的存储形态。请先备份，或把 acknowledge_no_backup 设为 true")
			return
		}
		backup.Source = "forced"
	}
	ctx := c.Request.Context()
	if err := service.RecordBackup(ctx, backup); err != nil {
		slog.Error("record compression backup failed", "error", err)
	}
	full := req.Full || service.ShouldRescanFromZero(ctx)
	err = service.StartLogCompress(ctx, full)
	maintenanceStarted(c, err, conflict, gin.H{"full": full, "backup": backup})
}

func PauseCompression(c *gin.Context) {
	state, err := service.PauseLogCompress(c.Request.Context())
	apiResult(c, state, err, "Failed to pause compression: ")
}

func RollbackCompression(c *gin.Context) {
	var req struct {
		Full    bool   `json:"full"`
		Confirm string `json:"confirm"`
	}
	if !bindJSON(c, &req, "Invalid request: ") {
		return
	}
	if req.Confirm != "decompress" {
		common.BadRequest(c, `需要确认：请把 confirm 设为 "decompress"`)
		return
	}
	if !req.Full {
		common.BadRequest(c, "回滚必须 full=true：帧散布在全表，从水位续跑会漏掉一半")
		return
	}
	const conflict = "已有一轮迁移在执行，请先暂停并等它退出"
	if service.CompressRunning() {
		common.BadRequest(c, conflict)
		return
	}
	err := service.StartLogDecompress(c.Request.Context(), true)
	maintenanceStarted(c, err, conflict, gin.H{})
}

func ReclaimStorage(c *gin.Context) {
	var req struct {
		Continuous bool `json:"continuous"`
	}
	if c.Request.ContentLength > 0 && !bindJSON(c, &req, "Invalid request: ") {
		return
	}
	opts := service.ReclaimOptions{Continuous: req.Continuous, Source: "manual"}
	err := service.StartReclaim(c.Request.Context(), opts)
	maintenanceStarted(c, err, "已有一轮回收在执行，请等它结束", gin.H{"continuous": req.Continuous})
}

func VacuumStorage(c *gin.Context) {
	plan, err := service.StartVacuum(c.Request.Context())
	switch {
	case errors.Is(err, service.ErrVacuumNoSpace):
		common.BadRequest(c, fmt.Sprintf(
			"空闲磁盘不够这一次重整：需要 %s（2 倍库大小 + 余量），当前可用 %s",
			humanBytes(plan.Need), humanBytes(plan.Free)))
	case err == nil || errors.Is(err, service.ErrReclaimRunning):
		maintenanceStarted(c, err, "已有维护任务在执行，请等它结束", gin.H{"plan": plan})
	default:
		common.InternalServerError(c, "重整没能开始: "+err.Error())
	}
}

// 用 1024 进制（GiB 的数值），但写 GB。
func humanBytes(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	units := []string{"KB", "MB", "GB", "TB", "PB"}
	v := float64(n)
	i := -1
	for v >= unit && i < len(units)-1 {
		v /= unit
		i++
	}
	return fmt.Sprintf("%.1f %s", v, units[i])
}

// 停止请求在批间生效，成功不等于已经停了。
func StopReclaim(c *gin.Context) {
	switch {
	case service.StopReclaim():
		common.Success(c, gin.H{"stopping": true})
	case service.ReclaimingKind() == models.ReclaimKindVacuum:
		common.BadRequest(c, "重整不能中途停止：它是一条 VACUUM 语句，没有批间这个时机")
	default:
		common.BadRequest(c, "当前没有回收在跑")
	}
}

func GetDecompressStatus(c *gin.Context) {
	state, err := service.GetLogDecompressState(c.Request.Context())
	apiResult(c, state, err, "Failed to load decompress state: ")
}

func backupPath() string {
	if models.DBPath == "" {
		return ""
	}
	return models.DBPath + ".bak"
}

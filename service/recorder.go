package service

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/atopos31/llmio/consts"
	"github.com/atopos31/llmio/models"
)

// ErrRecorderClosed 表示记录器已停止接收新请求（正常关闭流程中）。
var ErrRecorderClosed = errors.New("log recorder closed")

// 在途状态只活在内存中，终态和 IO 一次写入，避免请求路径等待 SQLite 写锁。
type logRecorder struct {
	mu       sync.RWMutex
	inflight map[uint]models.ChatLog
	idle     chan struct{}
}

var theRecorder = &logRecorder{inflight: make(map[uint]models.ChatLog)}

// NewLogTrace clusters contemporaneous inserts in both SQLite trace indexes.
// The prefix is seconds, not an identity or a counter. The independent random
// suffix still has 128 bits of entropy, even for callers sharing a timestamp.
func NewLogTrace() string {
	var id [20]byte
	binary.BigEndian.PutUint32(id[:4], uint32(time.Now().Unix()))
	rand.Read(id[4:])
	return hex.EncodeToString(id[:])
}

// BeginLog 登记一条在途请求并返回它的日志 ID，不做数据库写入。
func BeginLog(log models.ChatLog) (uint, error) {
	r := theRecorder
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.inflight == nil {
		return 0, ErrRecorderClosed
	}
	if log.ID == 0 {
		log.ID = uint(nextLogID.Add(1))
	}
	// CreatedAt 必须在请求开始时定下来，不能让 GORM 用落库时刻代替。
	if log.UpstreamStyle != consts.StyleChatGPT || log.CreatedAt.IsZero() {
		log.CreatedAt = time.Now()
	}
	log.Status = consts.StatusRunning
	r.inflight[log.ID] = log
	return log.ID, nil
}

// BeginLogAt 用调用方预分配的 ID 登记在途请求。ID 必须来自 allocLogID。
func BeginLogAt(id uint, log models.ChatLog) error {
	log.ID = id
	_, err := BeginLog(log)
	return err
}

func billingLog(log models.ChatLog, store bool, input []byte, output *models.OutputUnion) pendingLog {
	switch log.Status {
	case consts.StatusSuccess, consts.StatusError, consts.StatusRunning:
	default:
		log.Status = consts.StatusError
	}
	row := pendingLog{db: models.DB, log: log, ioStored: store}
	if store {
		row.input = input
		row.output = output
	}
	return row
}

// FinishLog 默认在同一事务写入终态与 IO；明细约束冲突且回滚成功时仅保存终态。
func FinishLog(ctx context.Context, log models.ChatLog, ioStored bool, ioInput []byte, ioOutput *models.OutputUnion) error {
	return billingLog(log, ioStored, ioInput, ioOutput).finish(ctx)
}

func (row pendingLog) finish(ctx context.Context) error {
	defer AbandonLog(row.log.ID)
	if row.db == nil {
		return errors.New("log recorder: no database")
	}
	return persistLogRows(ctx, row.db, []pendingLog{row})
}

// FailLog 是 FinishLog 的失败专用包装：落一条 error 记录，不写 IO。
func FailLog(ctx context.Context, log models.ChatLog, errMsg string) error {
	log.Status = consts.StatusError
	log.Error = errMsg
	return FinishLog(ctx, log, false, nil, nil)
}

// AbandonLog 从在途注册表里移除一条请求，不写数据库。
func AbandonLog(id uint) {
	theRecorder.mu.Lock()
	delete(theRecorder.inflight, id)
	theRecorder.notifyIdleLocked()
	theRecorder.mu.Unlock()
}

func (r *logRecorder) notifyIdleLocked() {
	if r.idle != nil && len(r.inflight) == 0 {
		close(r.idle)
		r.idle = nil
	}
}

// WaitForLogIdle 用于停止派发后，先等在途记录结束，再排空已接收的计费和审计写入。它不阻止新请求，也不保证写入成功。
func WaitForLogIdle(ctx context.Context) error {
	r := theRecorder
	r.mu.Lock()
	if len(r.inflight) != 0 && r.idle == nil {
		r.idle = make(chan struct{})
	}
	idle := r.idle
	r.mu.Unlock()
	if idle != nil {
		if err := waitLogSignal(ctx, idle); err != nil {
			return err
		}
	}
	return FlushLogWriter(ctx)
}

// RunningLogCount 只读实时数量，避免概览刷新时复制整个在途列表。
func RunningLogCount() int {
	theRecorder.mu.RLock()
	defer theRecorder.mu.RUnlock()
	return len(theRecorder.inflight)
}

// RunningLogs 返回仍在处理中的请求副本，供 /api/logs 合并到第一页。
func RunningLogs() []models.ChatLog {
	theRecorder.mu.RLock()
	defer theRecorder.mu.RUnlock()
	if len(theRecorder.inflight) == 0 {
		return nil
	}
	out := make([]models.ChatLog, 0, len(theRecorder.inflight))
	for _, log := range theRecorder.inflight {
		out = append(out, log)
	}
	return out
}

var (
	logIDSeed struct {
		mu     sync.Mutex
		seeded bool
	}
	nextLogID atomic.Uint64
)

// seedLogID 必须在监听端口前对齐 MAX(id)，否则重启后的首批请求可能与历史行冲突。
func seedLogID(ctx context.Context) error {
	logIDSeed.mu.Lock()
	defer logIDSeed.mu.Unlock()
	if logIDSeed.seeded {
		return nil
	}
	var maxID uint
	if err := models.DB.WithContext(ctx).Model(&models.ChatLog{}).
		Select("COALESCE(MAX(id), 0)").Scan(&maxID).Error; err != nil {
		return fmt.Errorf("seed log id allocator: %w", err)
	}
	nextLogID.Store(uint64(maxID))
	logIDSeed.seeded = true
	return nil
}

// ID 在请求开始时分配，供前端标识在途行。进程内单调分配只适用于单实例部署。
func allocLogID(ctx context.Context) (uint, error) {
	if err := seedLogID(ctx); err != nil {
		return 0, err
	}
	return uint(nextLogID.Add(1)), nil
}

// InitLogRecorder 在启动时把 ID 分配器对齐到库里的 MAX(id)，不消费 ID。
func InitLogRecorder(ctx context.Context) error {
	if err := seedLogID(ctx); err != nil {
		return err
	}
	theLogWriter.mu.Lock()
	theLogWriter.startLocked()
	theLogWriter.mu.Unlock()
	return nil
}

// ShutdownLogRecorder 停止接收新请求、清空在途注册表并限时排空异步写入器。
func ShutdownLogRecorder() {
	theRecorder.mu.Lock()
	theRecorder.inflight = nil
	theRecorder.notifyIdleLocked()
	theRecorder.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if err := theLogWriter.shutdown(ctx); err != nil {
		slog.Warn("日志写入器排空超时", "error", err)
	}
}

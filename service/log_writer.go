package service

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/atopos31/llmio/models"
	"gorm.io/gorm"
)

// 请求日志的异步写入器。
//
// 设计目标只有一句：**请求路径只入队，永不等待数据库。** 落库是观测，不是请求的
// 前置条件。旧实现把这件事做在请求自己的 goroutine 里，于是"上游全挂"这种最该
// 快速失败的路径，反而会被 SQLite 的 busy_timeout 拖住（见 TestBalanceChatFailure-
// DoesNotWaitOnDB）。
//
// 写入器只有一个 goroutine：SQLite 本来就只有单写者，多开协程只会把 busy 等待
// 叠起来。它一次取一批（logBatchSize），在一个事务里写 chat_logs + chat_ios；
// 批次把"每条一次 COMMIT"的固定开销摊薄，这正是从 ~1,000 行/s 走向 ~8,000 行/s
// 的那一段。
//
// 队列满时**丢弃并计数**，绝不阻塞调用方：日志是观测，不能反过来成为请求的
// 前置条件（这正是旧实现把失败路径拖住的那条毛病的最后一段）。队列容量
// （logQueueCapacity）按 8k 行/s 约一秒多的积压估算；真持续打满说明库已经写不动，
// 此时多丢几行日志也比让客户端陪着等强；丢弃会按 logDropLogEvery 打一条告警。
const (
	logQueueCapacity = 8192
	logBatchSize     = 64
	// logDropLogEvery 控制"队列满"告警的密度：每丢这么多条打一条，避免故障时
	// 日志本身刷屏。
	logDropLogEvery = 1024
)

// ErrLogWriterClosed 表示写入器已经停止接收新日志（进程退出流程中）。
var ErrLogWriterClosed = errors.New("log writer closed")

// ErrLogQueueFull 表示队列已满，这条日志被丢弃。调用方应把它当观测缺口记一笔，
// 而不是把请求判失败。
var ErrLogQueueFull = errors.New("log writer queue full")

// pendingLog 是一条待落库的终态日志。
//
// db 在入队时快照：测试会换库，生产也可能在重连后换句柄。日志应该写进
// "它被记录时"的那个库，而不是批次真正执行时的全局变量。
type pendingLog struct {
	db       *gorm.DB
	log      models.ChatLog
	ioStored bool
	input    []byte
	output   *models.OutputUnion
}

type logWriter struct {
	ch      chan pendingLog
	drain   chan struct{}
	done    chan struct{}
	mu      sync.Mutex
	started bool
	closed  bool
	pending atomic.Int64
	dropped atomic.Uint64
}

func newLogWriter() *logWriter {
	return newLogWriterWithCapacity(logQueueCapacity)
}

func newLogWriterWithCapacity(capacity int) *logWriter {
	if capacity < 1 {
		capacity = 1
	}
	return &logWriter{
		ch:    make(chan pendingLog, capacity),
		drain: make(chan struct{}),
		done:  make(chan struct{}),
	}
}

var theLogWriter = newLogWriter()

// enqueue 把一条日志交给写入器，**不阻塞**。ctx 只决定"已经取消的请求还要不要
// 留下日志"；队列满或写入器已关闭都只是这一条观测丢失，不是请求失败。
//
// 关键约束：持锁时间必须是常数。任何"等队列有空位"的写法都会把数据库的慢
// 传导回请求路径，正是本文件要消灭的东西。
func (w *logWriter) enqueue(ctx context.Context, p pendingLog) error {
	if ctx == nil {
		ctx = context.Background()
	}
	w.ensureStarted()

	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed {
		return ErrLogWriterClosed
	}
	select {
	case w.ch <- p:
		w.pending.Add(1)
		return nil
	case <-ctx.Done():
		return ctx.Err()
	default:
		n := w.dropped.Add(1)
		if n == 1 || n%logDropLogEvery == 0 {
			slog.Warn("日志队列已满，丢弃新日志", "dropped_total", n)
		}
		return ErrLogQueueFull
	}
}

func (w *logWriter) ensureStarted() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.started || w.closed {
		return
	}
	w.started = true
	go w.run()
}

func (w *logWriter) run() {
	defer close(w.done)
	for {
		var first pendingLog
		select {
		case first = <-w.ch:
		case <-w.drain:
			w.drainRemaining()
			return
		}

		batch := []pendingLog{first}
		batch = w.fill(batch)
		w.writeBatch(batch)
	}
}

// fill 非阻塞地补满一批。低负载时通常只有一条，提交仍是一次事务；
// 高负载时最多凑到 logBatchSize。
func (w *logWriter) fill(batch []pendingLog) []pendingLog {
	for len(batch) < logBatchSize {
		select {
		case p := <-w.ch:
			batch = append(batch, p)
		default:
			return batch
		}
	}
	return batch
}

func (w *logWriter) drainRemaining() {
	for {
		select {
		case first := <-w.ch:
			batch := []pendingLog{first}
			batch = w.fill(batch)
			w.writeBatch(batch)
		default:
			return
		}
	}
}

// writeBatch 在后台写一批日志。任何失败都只影响观测，不回传请求路径。
func (w *logWriter) writeBatch(entries []pendingLog) {
	defer w.pending.Add(-int64(len(entries)))
	if len(entries) == 0 {
		return
	}

	// 一个批次里混进不同库句柄（测试换库）时，分到各自的库去写；
	// 同一个事务不能跨库。
	groups := make(map[*gorm.DB][]pendingLog)
	for _, e := range entries {
		groups[e.db] = append(groups[e.db], e)
	}
	for db, group := range groups {
		if db == nil {
			slog.Error("日志写入器没有数据库句柄", "entries", len(group))
			w.finishAll(group)
			continue
		}
		w.writeBatchDB(db, group)
	}
}

func (w *logWriter) writeBatchDB(db *gorm.DB, entries []pendingLog) {
	if len(entries) == 0 {
		return
	}
	ctx := context.Background()

	// 压缩是纯 CPU + 只读查块表，放到事务外；和同步 FinishLog 同一策略。
	deferPack := deferPackHotPath.Load()
	prepared := make([]*models.PreparedBodies, len(entries))
	for i, e := range entries {
		if !e.ioStored || deferPack || len(e.input) == 0 {
			continue
		}
		p, err := models.PrepareHotPathBody(ctx, db, e.input)
		if err != nil {
			// 预处理失败不回退整批：事务内由钩子再压一次，与旧策略一致。
			slog.Warn("chat_io 预处理失败，退回事务内处理", "log_id", e.log.ID, "error", err)
			continue
		}
		prepared[i] = p
	}

	var lastErr error
	for attempt := 0; attempt < logUpdateAttempts; attempt++ {
		if attempt > 0 {
			sleepBackoff(ctx, attempt)
		}
		err := db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
			logs := make([]models.ChatLog, len(entries))
			for i, e := range entries {
				logs[i] = e.log
			}
			if err := tx.Create(&logs).Error; err != nil {
				return err
			}

			ios := make([]models.ChatIO, 0, len(entries))
			for i, e := range entries {
				if !e.ioStored {
					continue
				}
				rec := models.ChatIO{
					LogId:        e.log.ID,
					Input:        models.BodyBytes(e.input),
					SkipCompress: attempt > 0 || deferPack,
				}
				if prepared[i] != nil {
					packed, err := prepared[i].Commit(ctx, tx)
					if err != nil {
						return err
					}
					rec.SkipCompress = true
					if len(packed) == 1 && packed[0] != nil {
						rec.Input = packed[0]
					}
				}
				if e.output != nil {
					rec.OutputUnion = *e.output
				}
				ios = append(ios, rec)
			}
			if len(ios) > 0 {
				if err := tx.Create(&ios).Error; err != nil {
					return err
				}
			}
			return nil
		})
		if err == nil {
			w.finishAll(entries)
			return
		}
		lastErr = err
		if !IsBusyErr(err) {
			// 非撞锁错误（例如某一行本身不合法）：逐条重试，避免一条坏行
			// 把同批其它日志一起丢掉。
			slog.Error("chat log 批量写入失败，逐条重试", "entries", len(entries), "error", err)
			w.writeIndividually(db, entries)
			w.finishAll(entries)
			return
		}
		slog.Warn("chat log 批量写入撞锁，重试", "attempt", attempt+1, "entries", len(entries), "error", err)
	}

	slog.Error("chat log 批量写入失败，放弃本批", "entries", len(entries), "error", lastErr)
	w.finishAll(entries)
}

func (w *logWriter) writeIndividually(db *gorm.DB, entries []pendingLog) {
	for _, e := range entries {
		if err := finishLogWithDB(context.Background(), db, e.log, e.ioStored, e.input, e.output); err != nil {
			slog.Error("chat log 逐条写入失败", "log_id", e.log.ID, "error", err)
		}
	}
}

func (w *logWriter) finishAll(entries []pendingLog) {
	for _, e := range entries {
		theRecorder.finish(e.log.ID)
	}
}

// shutdown 停止入队并等待写入器排空。调用方负责超时。
func (w *logWriter) shutdown(ctx context.Context) error {
	w.mu.Lock()
	if w.closed {
		w.mu.Unlock()
		return nil
	}
	w.closed = true
	started := w.started
	if started {
		close(w.drain)
	}
	w.mu.Unlock()
	if !started {
		return nil
	}
	select {
	case <-w.done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// FlushLogWriter 等写入器排空当前队列。用于测试与优雅退出前的自检。
func FlushLogWriter(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	for theLogWriter.pending.Load() > 0 {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(5 * time.Millisecond):
		}
	}
	return nil
}

// enqueueLog 是请求日志的唯一异步入口。它只做终态归一、ID/时间补齐、输出快照与入队。
//
// 失败重试日志没有走 BeginLog（在途登记发生在拿到响应那一刻），ID 是零值。
// 旧同步路径靠 SQLite 自增兜底；批量插入时零 ID 会让 GORM/SQLite 算出重复的
// 自增值，整批撞主键。这里统一预分配，和成功路径共用同一个分配器。
func enqueueLog(ctx context.Context, log models.ChatLog, ioStored bool, ioInput []byte, ioOutput *models.OutputUnion) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if log.ID == 0 {
		id, err := allocLogID(ctx)
		if err != nil {
			return err
		}
		log.ID = id
	}
	if log.CreatedAt.IsZero() {
		log.CreatedAt = time.Now()
	}
	log.Status = terminalStatus(log.Status)
	if !ioStored {
		ioInput = nil
	}
	var out *models.OutputUnion
	if ioOutput != nil {
		v := *ioOutput
		out = &v
	}
	return theLogWriter.enqueue(ctx, pendingLog{
		db:       models.DB,
		log:      log,
		ioStored: ioStored,
		input:    ioInput,
		output:   out,
	})
}

package service

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/atopos31/llmio/models"
	"github.com/atopos31/llmio/pkg/sqlitex"
	sqlite "github.com/glebarez/go-sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	"gorm.io/gorm/logger"
)

// 单写者异步批量落库。持续过载时在派发前施加背压，已完成的计费与审计
// 不因队列已满而直接丢弃。两条队列分别限量。
const (
	logQueueCapacity  = 8192
	logBatchSize      = 256
	auditCoalesceSize = 8
	logDropLogEvery   = 1024
)

// ErrLogWriterClosed 表示写入器已经停止接收新日志（进程退出流程中）。
var ErrLogWriterClosed = errors.New("log writer closed")

// db 在入队时快照，批次落库时 models.DB 可能已指向另一个库。
type pendingLog struct {
	event    *models.PrivacyEvent
	db       *gorm.DB
	log      models.ChatLog
	ioStored bool
	input    []byte
	output   *models.OutputUnion
}

type pendingAudit struct {
	db    *gorm.DB
	event *models.PrivacyEvent
}

func (a pendingAudit) entry() pendingLog { return pendingLog{db: a.db, event: a.event} }

type logWriter struct {
	audits  chan pendingAudit
	ch      chan pendingLog
	drain   chan struct{}
	done    chan struct{}
	mu      sync.Mutex
	senders sync.WaitGroup
	room    chan struct{}
	idle    chan struct{}
	started bool
	closed  atomic.Bool
	failed  atomic.Uint64
	pending atomic.Int64
	dropped atomic.Uint64
}

func newLogWriter() *logWriter {
	return newLogWriterWithCapacity(logQueueCapacity)
}

func newLogWriterWithCapacity(capacity int) *logWriter {
	capacity = max(1, capacity)
	return &logWriter{
		ch:     make(chan pendingLog, capacity),
		audits: make(chan pendingAudit, capacity),
		drain:  make(chan struct{}),
		done:   make(chan struct{}),
	}
}

var theLogWriter = newLogWriter()

// LogWriteFailures counts async billing rows whose persistence could not be confirmed.
func LogWriteFailures() uint64 { return theLogWriter.failed.Load() }

// LogQueueDrops counts rejected or canceled billing submissions.
func LogQueueDrops() uint64 { return theLogWriter.dropped.Load() }

// WaitForLogCapacity applies backpressure before reading a body or contacting
// a provider. The normal path never acquires the writer mutex.
func WaitForLogCapacity(ctx context.Context) error {
	return theLogWriter.waitForRoom(ctx)
}

func (w *logWriter) congested() bool {
	limit := cap(w.ch) - cap(w.ch)/4
	return len(w.ch) >= limit || len(w.audits) >= limit
}

func waitLogSignal(ctx context.Context, signal <-chan struct{}) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-signal:
		return nil
	}
}

func (w *logWriter) waitForRoom(ctx context.Context) error {
	for !w.closed.Load() {
		if !w.congested() {
			return ctx.Err()
		}
		w.mu.Lock()
		if w.closed.Load() || !w.congested() {
			w.mu.Unlock()
			continue
		}
		if w.room == nil {
			w.room = make(chan struct{})
		}
		room := w.room
		w.mu.Unlock()
		if err := waitLogSignal(ctx, room); err != nil {
			return err
		}
	}
	return ErrLogWriterClosed
}

func (w *logWriter) notifyRoomLocked() {
	if w.room != nil && (w.closed.Load() || !w.congested()) {
		close(w.room)
		w.room = nil
	}
}

func (w *logWriter) startLocked() bool {
	if w.closed.Load() {
		return false
	}
	if !w.started {
		w.started = true
		go w.run()
	}
	return true
}

// Never hold mu across a send: the writer and graceful shutdown must both make progress.
func (w *logWriter) enqueue(ctx context.Context, p pendingLog) error {
	w.mu.Lock()
	accepted := w.startLocked()
	if accepted {
		w.senders.Add(1)
		w.pending.Add(1)
	}
	w.mu.Unlock()

	err := ErrLogWriterClosed
	if accepted {
		defer w.senders.Done()
		if p.event != nil {
			err = sendRecord(ctx, w.audits, pendingAudit{p.db, p.event})
		} else {
			err = sendRecord(ctx, w.ch, p)
		}
		if err == nil {
			return nil
		}
		w.complete(1)
	}
	if p.event == nil {
		w.dropped.Add(1)
	}
	return err
}

func sendRecord[T any](ctx context.Context, queue chan<- T, v T) error {
	select {
	case queue <- v:
		return nil
	default:
	}
	if ctx == nil {
		ctx = context.Background()
	}
	select {
	case queue <- v:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (w *logWriter) complete(n int) {
	if w.pending.Add(-int64(n)) != 0 {
		return
	}
	w.mu.Lock()
	if w.idle != nil && w.pending.Load() == 0 {
		close(w.idle)
		w.idle = nil
	}
	w.mu.Unlock()
}

// FlushLogWriter 等待所有已接收的发送和落库操作完成。
func FlushLogWriter(ctx context.Context) error {
	w := theLogWriter
	w.mu.Lock()
	if w.pending.Load() == 0 {
		w.mu.Unlock()
		return nil
	}
	if w.idle == nil {
		w.idle = make(chan struct{})
	}
	idle := w.idle
	w.mu.Unlock()
	if ctx == nil {
		ctx = context.Background()
	}
	return waitLogSignal(ctx, idle)
}

// Close admission first. The consumer remains active until all accepted sends,
// including those waiting on a full queue, finish.
func (w *logWriter) shutdown(ctx context.Context) error {
	w.mu.Lock()
	if !w.closed.Swap(true) {
		w.notifyRoomLocked()
		if w.started {
			go func() {
				w.senders.Wait()
				close(w.drain)
			}()
		} else {
			close(w.done)
		}
	}
	w.mu.Unlock()
	return waitLogSignal(ctx, w.done)
}

func (w *logWriter) run() {
	defer close(w.done)
	batch := make([]pendingLog, 0, 2*logBatchSize)
	for {
		batch = w.nextBatch(batch[:0])
		if len(batch) == 0 {
			return
		}
		w.writeBatch(batch)
		clear(batch) // Never retain IO bodies or database handles between batches.
	}
}

// Prefer billing after the first record, with a full batch available to each queue.
func (w *logWriter) nextBatch(batch []pendingLog) []pendingLog {
	audits := 0
	select {
	case p := <-w.ch:
		batch = append(batch, p)
	case a := <-w.audits:
		batch = append(batch, a.entry())
		audits++
	case <-w.drain:
		// No sends remain. Only an empty batch ends the consumer.
	}

billing:
	for len(batch)-audits < logBatchSize {
		select {
		case p := <-w.ch:
			batch = append(batch, p)
		default:
			break billing
		}
	}
collect:
	for audits < logBatchSize {
		select {
		case a := <-w.audits:
			batch = append(batch, a.entry())
			audits++
		default:
			break collect
		}
	}
	w.mu.Lock()
	w.notifyRoomLocked()
	w.mu.Unlock()
	if audits == 0 || len(batch) >= auditCoalesceSize {
		return batch
	}

	// An audit and its billing row arrive from different goroutines. A fixed
	// deadline bounds added visibility latency even under a continuous trickle.
	timer := time.NewTimer(2 * time.Millisecond)
	defer timer.Stop()
	for len(batch) < auditCoalesceSize {
		select {
		case entry := <-w.ch:
			batch = append(batch, entry)
		case a := <-w.audits:
			batch = append(batch, a.entry())
		case <-timer.C:
			return batch
		case <-w.drain:
			return batch
		}
	}
	return batch
}

func (w *logWriter) writeBatch(entries []pendingLog) {
	defer w.complete(len(entries))
	if len(entries) == 0 {
		return
	}
	// Avoid copying large records unless the database changed during this batch.
	db := entries[0].db
	for i := range entries {
		if entries[i].db == db {
			continue
		}
		groups := make(map[*gorm.DB][]pendingLog)
		for _, e := range entries {
			groups[e.db] = append(groups[e.db], e)
		}
		for db, group := range groups {
			w.writeBatchDB(db, group)
		}
		return
	}
	w.writeBatchDB(db, entries)
}

var auditRetries, billingRetries atomic.Uint64

// A duplicate trace must leave neighboring records intact. Audits cannot roll back billing.
func writeAudits(db *gorm.DB, events []models.PrivacyEvent) {
	ctx := sqlitex.Logging(db.Statement.Context)
	for attempt := 0; attempt < logUpdateAttempts && ctx.Err() == nil; attempt++ {
		if attempt != 0 {
			auditRetries.Add(1)
			sleepBackoff(ctx, attempt)
		}
		result := db.WithContext(ctx).Clauses(clause.OnConflict{
			Columns: []clause.Column{{Name: "trace"}}, DoNothing: true,
		}).Create(&events)
		if result.Error == nil {
			if missing := int64(len(events)) - result.RowsAffected; missing > 0 {
				auditLost.Add(uint64(missing))
				slog.Warn("privacy duplicate audit trace", "count", missing)
			}
			return
		}
		if !IsBusyErr(result.Error) {
			break
		}
	}
	auditLost.Add(uint64(len(events)))
	slog.Warn("privacy audit batch failed", "count", len(events))
}

func (w *logWriter) writeBatchDB(db *gorm.DB, entries []pendingLog) {
	var events []models.PrivacyEvent
	rows := entries[:0]
	for i := range entries {
		e := &entries[i]
		if e.event == nil {
			rows = append(rows, *e)
			continue
		}
		if events == nil {
			events = make([]models.PrivacyEvent, 0, min(len(entries), logBatchSize))
		}
		events = append(events, *e.event)
	}
	if db == nil {
		slog.Error("日志写入器没有数据库句柄", "entries", len(entries))
		auditLost.Add(uint64(len(events)))
	} else if len(events) > 0 {
		writeAudits(db, events)
	}
	if len(rows) == 0 {
		return
	}
	if db == nil {
		w.failed.Add(uint64(len(rows)))
	} else if err := persistLogRows(sqlitex.Logging(context.Background()), db, rows); err != nil {
		if len(rows) > 1 && !errors.Is(err, errLogTxUncertain) && !IsBusyErr(err) {
			w.retryRows(rows)
			return
		}
		w.failed.Add(uint64(len(rows)))
		slog.Error("chat log 写入失败，放弃本批", "entries", len(rows), "error_type", logWriteErrorKind(err))
	}
	for i := range rows {
		AbandonLog(rows[i].log.ID)
	}
}

func (w *logWriter) retryRows(rows []pendingLog) {
	slog.Warn("chat log 批量写入失败，逐条重试", "entries", len(rows))
	for i := range rows {
		if err := rows[i].finish(context.Background()); err != nil {
			w.failed.Add(1)
			slog.Error("chat log 逐条写入失败", "log_id", rows[i].log.ID, "error_type", logWriteErrorKind(err))
		}
	}
}

type logWriteMode uint8

const (
	writePreparedIO logWriteMode = iota
	writePlainIO
	writeBillingOnly
)

var (
	errPackCommit       = errors.New("chat_io compression commit failed")
	errLogTxUncertain   = errors.New("chat log transaction outcome uncertain")
	errDetailConstraint = errors.New("chat_io constraint violation")
)

func logWriteErrorKind(err error) string {
	switch {
	case errors.Is(err, errLogTxUncertain):
		return "transaction_uncertain"
	case IsBusyErr(err):
		return "busy"
	default:
		return "write_failed"
	}
}

func logTransaction(db *gorm.DB, write func(*gorm.DB) error) (err error) {
	tx := db.Begin()
	if tx.Error != nil {
		return tx.Error
	}
	committing := false
	defer func() {
		if !committing {
			if rollbackErr := tx.Rollback().Error; rollbackErr != nil {
				err = errors.Join(errLogTxUncertain, err, rollbackErr)
			}
		}
	}()
	if err := write(tx); err != nil {
		return err
	}
	committing = true
	if err := tx.Commit().Error; err != nil {
		return errors.Join(errLogTxUncertain, err)
	}
	return nil
}

// 同步、批写及逐行重试共用事务边界。压缩只处理入队时已有的输入；
// 失败时先回滚块表和计费行，再用同一份输入落库，不重新取请求正文。
func persistLogRows(ctx context.Context, db *gorm.DB, entries []pendingLog) error {
	deferPack := deferPackHotPath.Load()
	prepared := make([]*models.PreparedBodies, len(entries))
	for i := range entries {
		e := &entries[i]
		if !e.ioStored || deferPack || len(e.input) == 0 {
			continue
		}
		p, err := models.PrepareHotPathBody(ctx, db, e.input)
		if err != nil {
			slog.Warn("chat_io 预处理失败，改用未压缩输入", "log_id", e.log.ID, "error", err)
			continue
		}
		prepared[i] = p
	}

	mode := writePreparedIO
	for attempt := 0; ; {
		logs := make([]models.ChatLog, len(entries))
		for i := range entries {
			logs[i] = entries[i].log
		}
		if mode == writeBillingOnly {
			logs[0].ChatIO = false
		}
		err := logTransaction(db.WithContext(ctx), func(tx *gorm.DB) error {
			if err := tx.Create(&logs).Error; err != nil || mode == writeBillingOnly {
				return err
			}
			var ios []models.ChatIO
			for i := range entries {
				e := &entries[i]
				if !e.ioStored {
					continue
				}
				if ios == nil {
					ios = make([]models.ChatIO, 0, len(entries))
				}
				rec := models.ChatIO{
					LogId:        e.log.ID,
					Input:        models.BodyBytes(e.input),
					SkipCompress: true, // 预处理已决定存储形式，禁止钩子在事务里重新压缩。
				}
				if mode == writePreparedIO && prepared[i] != nil {
					packed, err := prepared[i].Commit(ctx, tx)
					prepared[i] = nil // 一次性计划，之后即使撞锁也不能复用。
					if err != nil {
						return errPackCommit
					}
					if len(packed) == 1 && packed[0] != nil {
						rec.Input = packed[0]
					}
				}
				if e.output != nil {
					rec.OutputUnion = *e.output
				}
				ios = append(ios, rec)
			}
			if len(ios) == 0 {
				return nil
			}
			err := tx.Session(&gorm.Session{Logger: logger.Discard}).Create(&ios).Error
			const sqliteConstraint = 19
			var sqlErr *sqlite.Error
			if errors.As(err, &sqlErr) && sqlErr.Code()&255 == sqliteConstraint {
				return errDetailConstraint
			}
			return err
		})
		switch {
		case err == nil:
			if mode == writeBillingOnly {
				slog.Warn("chat_io 约束冲突，已仅保存计量", "log_id", logs[0].ID)
			}
			return nil
		case errors.Is(err, errLogTxUncertain), ctx != nil && ctx.Err() != nil:
			return err
		case err == errPackCommit && mode == writePreparedIO:
			mode = writePlainIO
			clear(prepared)
			slog.Warn("chat_io 压缩写入失败，改用未压缩输入", "entries", len(entries))
			continue
		case err == errDetailConstraint && len(entries) == 1 && mode != writeBillingOnly:
			mode = writeBillingOnly
			continue
		case !IsBusyErr(err), attempt+1 >= logUpdateAttempts:
			return err
		}
		attempt++
		billingRetries.Add(1)
		slog.Warn("chat log 写入撞锁，重试", "attempt", attempt, "entries", len(entries))
		sleepBackoff(ctx, attempt)
	}
}

// 失败重试日志没走 BeginLog；批量插入前必须预分配 ID，不能混用 SQLite 自增。
func enqueueLog(ctx context.Context, log models.ChatLog, ioStored bool, ioInput []byte, ioOutput *models.OutputUnion) error {
	if log.ID == 0 {
		if ctx == nil {
			ctx = context.Background()
		}
		id, err := allocLogID(ctx)
		if err != nil {
			return err
		}
		log.ID = id
	}
	if log.CreatedAt.IsZero() {
		log.CreatedAt = time.Now()
	}
	row := billingLog(log, ioStored, ioInput, ioOutput)
	if row.output != nil {
		row.output = new(*row.output)
	}
	return theLogWriter.enqueue(context.Background(), row)
}

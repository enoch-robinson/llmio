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
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// 请求日志的异步写入器。
//
// 单写者异步批量落库。通常只入队；持续过载时在派发前施加背压，
// 已完成的计费与审计不因队列已满而直接丢弃。两条队列分别限量。
const (
	logQueueCapacity  = 8192
	logBatchSize      = 256
	auditCoalesceSize = 8
	// logDropLogEvery 控制审计丢失告警的密度：每丢这么多条打一条，避免故障时
	// 日志本身刷屏。
	logDropLogEvery = 1024
)

// ErrLogWriterClosed 表示写入器已经停止接收新日志（进程退出流程中）。
var ErrLogWriterClosed = errors.New("log writer closed")

// pendingLog 是一条待落库的终态日志。
//
// db 在入队时快照：测试会换库，生产也可能在重连后换句柄。日志应该写进
// "它被记录时"的那个库，而不是批次真正执行时的全局变量。
type pendingLog struct {
	event    *models.PrivacyEvent
	db       *gorm.DB
	log      models.ChatLog
	ioStored bool
	input    []byte
	output   *models.OutputUnion
}

// Audit summaries have their own bounded capacity. A stalled writer must
// not let them consume slots reserved for accounting.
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
	if capacity < 1 {
		capacity = 1
	}
	return &logWriter{
		ch:     make(chan pendingLog, capacity),
		audits: make(chan pendingAudit, capacity),
		drain:  make(chan struct{}),
		done:   make(chan struct{}),
	}
}

var theLogWriter = newLogWriter()

// LogWriteFailures counts billing rows lost after exhausting persistence retries.
func LogWriteFailures() uint64 { return theLogWriter.failed.Load() }

// LogQueueDrops counts rejected or canceled billing submissions.
func LogQueueDrops() uint64 { return theLogWriter.dropped.Load() }

// WaitForLogCapacity applies backpressure before reading a body or contacting
// a provider. The headroom is for already dispatched attempts and asynchronous
// usage readers. The normal path never acquires the writer mutex.
func WaitForLogCapacity(ctx context.Context) error {
	return theLogWriter.waitForRoom(ctx)
}

func (w *logWriter) congested() bool {
	limit := cap(w.ch) - cap(w.ch)/4
	return len(w.ch) >= limit || len(w.audits) >= limit
}

func (w *logWriter) waitForRoom(ctx context.Context) error {
	for {
		if w.closed.Load() {
			return ErrLogWriterClosed
		}
		if !w.congested() {
			return ctx.Err()
		}
		w.mu.Lock()
		if w.closed.Load() {
			w.mu.Unlock()
			return ErrLogWriterClosed
		}
		if !w.congested() {
			w.mu.Unlock()
			continue
		}
		if w.room == nil {
			w.room = make(chan struct{})
		}
		room := w.room
		w.mu.Unlock()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-room:
		}
	}
}

func (w *logWriter) notifyRoom() {
	w.mu.Lock()
	if w.room != nil && (!w.congested() || w.closed.Load()) {
		close(w.room)
		w.room = nil
	}
	w.mu.Unlock()
}

// Only a full queue can suspend an already dispatched producer. Never hold
// mu across a send: the writer and graceful shutdown must both make progress.
func (w *logWriter) enqueue(ctx context.Context, p pendingLog) error {
	w.mu.Lock()
	if w.closed.Load() {
		w.mu.Unlock()
		if p.event == nil {
			w.dropped.Add(1)
		}
		return ErrLogWriterClosed
	}
	if !w.started {
		w.started = true
		go w.run()
	}
	w.pending.Add(1)
	w.senders.Add(1)
	w.mu.Unlock()
	defer w.senders.Done()
	if ctx == nil {
		ctx = context.Background()
	}
	var err error
	if p.event != nil {
		err = sendRecord(ctx, w.audits, pendingAudit{p.db, p.event})
	} else {
		err = sendRecord(ctx, w.ch, p)
	}
	if err != nil {
		w.pending.Add(-1)
		if p.event == nil {
			w.dropped.Add(1)
		}
	}
	return err
}

func sendRecord[T any](ctx context.Context, queue chan<- T, v T) error {
	select {
	case queue <- v:
		return nil
	default:
	}
	select {
	case queue <- v:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (w *logWriter) ensureStarted() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.started || w.closed.Load() {
		return
	}
	w.started = true
	go w.run()
}

func (w *logWriter) run() {
	defer close(w.done)
	batch := make([]pendingLog, 0, 2*logBatchSize)
	for {
		var first pendingLog
		select {
		case first = <-w.ch:
		case a := <-w.audits:
			first = a.entry()
		case <-w.drain:
			w.drainRemaining()
			return
		}

		batch = w.fill(append(batch[:0], first))
		w.notifyRoom()
		// An audit and its billing row arrive from different goroutines. When
		// the queue is nearly empty, coalesce them with nearby requests instead
		// of committing a separate SQLite transaction for every single event.
		if len(batch) < auditCoalesceSize {
			for _, entry := range batch {
				if entry.event != nil {
					batch = w.coalesce(batch)
					break
				}
			}
		}
		w.writeBatch(batch)
		clear(batch) // Never retain IO bodies or database handles between batches.
	}
}

// Prefer billing records if both queues are backed up. Keep a full batch
// of each kind so audit traffic never halves the billing batch size.
func (w *logWriter) fill(batch []pendingLog) []pendingLog {
	var bills, events int
	for _, entry := range batch {
		if entry.event != nil {
			events++
		} else {
			bills++
		}
	}
billing:
	for bills < logBatchSize {
		select {
		case p := <-w.ch:
			batch = append(batch, p)
			bills++
		default:
			break billing
		}
	}
	for events < logBatchSize {
		select {
		case a := <-w.audits:
			batch = append(batch, a.entry())
			events++
		default:
			return batch
		}
	}
	return batch
}

// Only the background writer waits. A fixed deadline (not reset per
// entry) bounds added visibility latency, even under a continuous trickle.
func (w *logWriter) coalesce(batch []pendingLog) []pendingLog {
	timer := time.NewTimer(2 * time.Millisecond)
	defer timer.Stop()
	// Do not hold a short queue open for an entire large batch: a
	// long SQLite commit can delay the next request on a single CPU.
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

func (w *logWriter) drainRemaining() {
	for {
		batch := w.fill(nil)
		if len(batch) == 0 {
			return
		}
		w.writeBatch(batch)
	}
}

// writeBatch 在后台写一批日志。任何失败都只影响观测，不回传请求路径。
func (w *logWriter) writeBatch(entries []pendingLog) {
	defer w.pending.Add(-int64(len(entries)))
	if len(entries) == 0 {
		return
	}

	// Usually all records target one database. Avoid copying each large
	// pendingLog into a second slice on that path.
	db := entries[0].db
	if db != nil {
		same := true
		for i := 1; i < len(entries); i++ {
			if entries[i].db != db {
				same = false
				break
			}
		}
		if same {
			w.writeBatchDB(db, entries)
			return
		}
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
			for _, e := range group {
				if e.event != nil {
					auditLost.Add(1)
				} else {
					w.failed.Add(1)
					theRecorder.finish(e.log.ID)
				}
			}
			continue
		}
		w.writeBatchDB(db, group)
	}
}

var auditRetries, billingRetries atomic.Uint64

// Insert an entire audit batch as one SQLite statement. A duplicate trace
// should leave all neighboring records intact. Retrying a busy statement
// cannot roll back or duplicate a separate billing transaction.
func writeAudits(db *gorm.DB, events []models.PrivacyEvent) {
	ctx := sqlitex.Logging(db.Statement.Context)
	for attempt := 0; attempt < logUpdateAttempts; attempt++ {
		if ctx.Err() != nil {
			break
		}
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
	if len(entries) == 0 {
		return
	}
	ctx := sqlitex.Logging(context.Background())

	// Audit records use the same single writer, but cannot roll back billing rows.
	var events []models.PrivacyEvent
	rows := entries[:0]
	for _, e := range entries {
		if e.event != nil {
			if events == nil {
				events = make([]models.PrivacyEvent, 0, min(len(entries), logBatchSize))
			}
			events = append(events, *e.event)
		} else {
			rows = append(rows, e)
		}
	}
	if len(events) > 0 {
		writeAudits(db, events)
		if len(rows) == 0 {
			return
		}
		entries = rows
	}
	defer w.finishAll(entries)
	if err := persistLogRows(ctx, db, entries); err != nil {
		if IsBusyErr(err) {
			w.failed.Add(uint64(len(entries)))
			slog.Error("chat log 批量写入失败，放弃本批", "entries", len(entries), "error", err)
			return
		}
		// 隔离坏行，避免它拖掉整批记录。
		slog.Error("chat log 批量写入失败，逐条重试", "entries", len(entries), "error", err)
		w.writeIndividually(db, entries)
	}
}

// 同步、批写及逐行重试共用事务边界。压缩只处理入队时已有的输入；
// 失败时先回滚块表和计费行，再用同一份输入落库，不重新取请求正文。
func persistLogRows(ctx context.Context, db *gorm.DB, entries []pendingLog) error {
	// 压缩是纯 CPU + 只读查块表，放到事务外；和同步 FinishLog 同一策略。
	deferPack := deferPackHotPath.Load()
	prepared := make([]*models.PreparedBodies, len(entries))
	for i, e := range entries {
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

	for attempt := 0; ; {
		packFailed := false
		logs := make([]models.ChatLog, len(entries))
		for i, e := range entries {
			logs[i] = e.log
		}
		err := db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
			if err := tx.Create(&logs).Error; err != nil {
				return err
			}

			var ios []models.ChatIO
			for i, e := range entries {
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
				if prepared[i] != nil {
					packed, err := prepared[i].Commit(ctx, tx)
					prepared[i] = nil // 一次性计划，之后即使撞锁也不能复用。
					if err != nil {
						packFailed = true
						return err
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
			if len(ios) > 0 {
				if err := tx.Create(&ios).Error; err != nil {
					return err
				}
			}
			return nil
		})
		if packFailed {
			// 整批最多一次压缩降级。已回滚的组引用不得带入新事务。
			clear(prepared)
			slog.Warn("chat_io 压缩写入失败，改用未压缩输入", "entries", len(entries), "error", err)
			continue
		}
		if err == nil || !IsBusyErr(err) || attempt+1 >= logUpdateAttempts {
			return err
		}
		attempt++
		billingRetries.Add(1)
		slog.Warn("chat log 写入撞锁，重试", "attempt", attempt, "entries", len(entries), "error", err)
		sleepBackoff(ctx, attempt)
	}
}

func (w *logWriter) writeIndividually(db *gorm.DB, entries []pendingLog) {
	for _, e := range entries {
		if err := finishLogWithDB(context.Background(), db, e.log, e.ioStored, e.input, e.output); err != nil {
			w.failed.Add(1)
			slog.Error("chat log 逐条写入失败", "log_id", e.log.ID, "error", err)
		}
	}
}

func (w *logWriter) finishAll(entries []pendingLog) {
	for _, e := range entries {
		theRecorder.finish(e.log.ID)
	}
}

// shutdown closes admission first. The consumer remains active until all
// previously accepted sends, including those waiting on a full queue, finish.
func (w *logWriter) shutdown(ctx context.Context) error {
	w.mu.Lock()
	if !w.closed.Load() {
		w.closed.Store(true)
		if w.room != nil {
			close(w.room)
			w.room = nil
		}
		if !w.started {
			close(w.done)
		} else {
			go func() { w.senders.Wait(); close(w.drain) }()
		}
	}
	w.mu.Unlock()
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
	return theLogWriter.enqueue(context.Background(), pendingLog{
		db:       models.DB,
		log:      log,
		ioStored: ioStored,
		input:    ioInput,
		output:   out,
	})
}

package service

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/atopos31/llmio/consts"
	"github.com/atopos31/llmio/internal/testdb"
	"github.com/atopos31/llmio/models"
	"gorm.io/gorm"
)

func pausedLogWriter(capacity int) *logWriter {
	w := newLogWriterWithCapacity(capacity)
	w.started = true
	return w
}

func writerContext(t *testing.T, timeout time.Duration) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), timeout)
	t.Cleanup(cancel)
	return ctx
}

func TestLogWriterFillKeepsDequeuedEntries(t *testing.T) {
	w := newLogWriter()
	defer w.shutdown(context.Background())
	for i := range logBatchSize {
		w.ch <- pendingLog{log: models.ChatLog{ID: uint(i + 1)}}
	}
	// 强制 append 重新分配，验证出队记录没有留在被丢弃的切片里。
	batch := w.nextBatch(make([]pendingLog, 0, 1))
	logEqual(t, "batch size", len(batch), logBatchSize)
	for i, p := range batch {
		if want := uint(i + 1); p.log.ID != want {
			t.Fatalf("batch[%d].ID = %d, want %d", i, p.log.ID, want)
		}
	}
}

func TestLogWriterCapacityResumesAfterDequeue(t *testing.T) {
	for _, size := range []int{1, logBatchSize} {
		t.Run(fmt.Sprint(size), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				old := theLogWriter
				w := newLogWriterWithCapacity(size)
				theLogWriter = w
				defer func() { theLogWriter = old }()
				for range size {
					w.ch <- pendingLog{}
				}
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				result := make(chan error, 1)
				go func() { result <- WaitForLogCapacity(ctx) }()
				synctest.Wait()
				select {
				case err := <-result:
					t.Fatalf("admission returned while queue was full: %v", err)
				default:
				}
				logEqual(t, "batch size", len(w.nextBatch(nil)), size)
				synctest.Wait()
				select {
				case err := <-result:
					requireNoError(t, err)
				default:
					t.Fatal("admission still blocked after dequeue")
				}
			})
		})
	}
}

func TestLogWriterCancelAtCapacity(t *testing.T) {
	w := pausedLogWriter(1)
	requireNoError(t, w.enqueue(t.Context(), pendingLog{}))
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := w.waitForRoom(ctx); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if err := w.enqueue(ctx, pendingLog{}); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	logEqual(t, "dropped", w.dropped.Load(), 1)
	logEqual(t, "pending", w.pending.Load(), 1)
}

func TestLogWriterPersistsEveryEnqueuedLog(t *testing.T) {
	ctx := t.Context()
	db := setupRecorderDB(t)
	const n = 3*logBatchSize + 7
	ids := make([]uint, n)
	for i := range ids {
		ids[i] = mustLogID(t)
	}
	var wg sync.WaitGroup
	for i, id := range ids {
		wg.Go(func() {
			log := models.ChatLog{
				ID:        id,
				Name:      fmt.Sprintf("batch-%d", i),
				Status:    consts.StatusSuccess,
				CreatedAt: time.Now(),
			}
			if err := enqueueLog(ctx, log, false, nil, nil); err != nil {
				t.Errorf("enqueueLog(%d): %v", i, err)
			}
		})
	}
	wg.Wait()
	requireNoError(t, FlushLogWriter(ctx))
	var count, dup int64
	requireNoError(t, db.Raw("SELECT COUNT(*), COUNT(*) - COUNT(DISTINCT id) FROM chat_logs").Row().Scan(&count, &dup))
	logEqual(t, "落库条数", count, n)
	logEqual(t, "重复 ID", dup, 0)
}

func TestLogWriterKeepsUsageOnIOConstraint(t *testing.T) {
	db := setupRecorderDB(t)
	requireNoError(t, db.AutoMigrate(&models.AuthKey{}))
	requireNoError(t, db.Exec(`CREATE TRIGGER reject_detail BEFORE INSERT ON chat_ios
		WHEN NEW.log_id = 2 BEGIN SELECT RAISE(ABORT, 'database is locked'); END`).Error)
	var rows []pendingLog
	for i, tokens := range []int64{11, 37, 5} {
		log := models.ChatLog{AuthKeyID: 7, Status: consts.StatusSuccess, CreatedAt: time.Now(),
			ChatIO: i != 2, Usage: models.Usage{PromptTokens: tokens, TotalTokens: tokens}}
		log.ID = beginTestLog(t, log)
		rows = append(rows, billingLog(log, log.ChatIO, nil, &models.OutputUnion{OfString: "ok"}))
	}
	theLogWriter.pending.Add(int64(len(rows)))
	theLogWriter.writeBatch(rows)
	requireNoError(t, FlushLogWriter(t.Context()))
	stats, truncated, err := ComputeStats(t.Context(), StatsFilter{KeyIDs: []uint{7}})
	requireNoError(t, err)
	logEqual(t, "truncated", truncated, false)
	logEqual(t, "tokens", stats.KPI.TotalTokens, 53)
	logEqual(t, "lost", LogWriteFailures(), 0)
	logEqual(t, "running", RunningLogCount(), 0)
	var logs []models.ChatLog
	requireNoError(t, db.Order("id").Find(&logs).Error)
	logEqual(t, "bills", len(logs), 3)
	logEqual(t, "neighbor IO", logs[0].ChatIO, true)
	logEqual(t, "degraded IO", logs[1].ChatIO, false)
	logEqual(t, "status", logs[1].Status, consts.StatusSuccess)
	var details []models.ChatIO
	requireNoError(t, db.Find(&details).Error)
	logEqual(t, "details", len(details), 1)
	logEqual(t, "detail owner", details[0].LogId, logs[0].ID)
}

func TestLogWriterRetriesCommitBusy(t *testing.T) {
	db := setupRecorderDB(t)
	pool, err := db.DB()
	requireNoError(t, err)
	reader, err := pool.BeginTx(t.Context(), &sql.TxOptions{ReadOnly: true})
	requireNoError(t, err)
	defer reader.Rollback()
	var count int
	requireNoError(t, reader.QueryRow("SELECT count(*) FROM chat_logs").Scan(&count))
	requireNoError(t, db.Exec("PRAGMA busy_timeout=5").Error)
	attempts := 0
	requireNoError(t, db.Callback().Create().Before("gorm:create").Register("test:release_reader", func(tx *gorm.DB) {
		if tx.Statement.Table == "chat_logs" {
			attempts++
			if attempts == 2 {
				tx.AddError(reader.Rollback())
			}
		}
	}))
	before := billingRetries.Load()
	var rows []pendingLog
	for range 2 {
		log := models.ChatLog{ChatIO: true, Usage: models.Usage{TotalTokens: 17}}
		log.ID = beginTestLog(t, log)
		rows = append(rows, pendingLog{db: db, log: log, ioStored: true})
	}
	theLogWriter.writeBatchDB(db, rows)
	logEqual(t, "retries", billingRetries.Load()-before, 1)
	logEqual(t, "lost", LogWriteFailures(), 0)
	logEqual(t, "running", RunningLogCount(), 0)
	requireNoError(t, db.Raw("SELECT count(*) FROM chat_logs JOIN chat_ios ON chat_logs.id = chat_ios.log_id WHERE total_tokens = 17").Row().Scan(&count))
	logEqual(t, "bills with IO", count, 2)
}

type unacknowledgedLogPool struct {
	*sql.DB
	begins int
}

func (p *unacknowledgedLogPool) BeginTx(ctx context.Context, opts *sql.TxOptions) (gorm.ConnPool, error) {
	p.begins++
	tx, err := p.DB.BeginTx(ctx, opts)
	if err != nil {
		return nil, err
	}
	return &unacknowledgedLogTx{tx}, nil
}

type unacknowledgedLogTx struct{ *sql.Tx }

func (tx unacknowledgedLogTx) Commit() error {
	return errors.Join(tx.Tx.Commit(), errors.New("commit acknowledgement lost"))
}

func (tx unacknowledgedLogTx) Rollback() error {
	return errors.Join(tx.Tx.Rollback(), errors.New("rollback acknowledgement lost"))
}

func TestLogWriterDoesNotReplayUncertainTransaction(t *testing.T) {
	for _, phase := range []string{"commit", "rollback"} {
		t.Run(phase, func(t *testing.T) {
			db := setupRecorderDB(t)
			want := int64(2)
			if phase == "rollback" {
				requireNoError(t, db.Exec(`CREATE TRIGGER reject_io BEFORE INSERT ON chat_ios
					BEGIN SELECT RAISE(ABORT, 'detail rejected'); END`).Error)
				want = 0
			}
			pool, err := db.DB()
			requireNoError(t, err)
			fault := &unacknowledgedLogPool{DB: pool}
			writerDB := db.WithContext(t.Context())
			writerDB.Statement.ConnPool = fault
			var rows []pendingLog
			for range 2 {
				log := models.ChatLog{ChatIO: true, Status: consts.StatusSuccess}
				log.ID = beginTestLog(t, log)
				rows = append(rows, pendingLog{db: writerDB, log: log, ioStored: true})
			}
			theLogWriter.writeBatchDB(writerDB, rows)
			logEqual(t, "transactions", fault.begins, 1)
			logEqual(t, "unconfirmed", LogWriteFailures(), 2)
			logEqual(t, "running", RunningLogCount(), 0)
			for _, table := range []string{"chat_logs", "chat_ios"} {
				var count int64
				requireNoError(t, db.Table(table).Count(&count).Error)
				logEqual(t, table, count, want)
			}
		})
	}
}

func TestLogWriterSaturation(t *testing.T) {
	db := setupRecorderDB(t)
	w := pausedLogWriter(2)
	ctx := writerContext(t, 10*time.Second)
	const n = 100
	var group sync.WaitGroup
	var failures atomic.Int64
	for i := range n {
		group.Go(func() {
			item := pendingLog{db: db, log: models.ChatLog{ID: uint(i + 1), Name: "bill", Status: consts.StatusSuccess, Usage: models.Usage{TotalTokens: int64(i + 1)}}}
			if err := w.enqueue(ctx, item); err != nil {
				failures.Add(1)
			}
		})
	}
	for len(w.ch) < cap(w.ch) && ctx.Err() == nil {
		runtime.Gosched()
	}
	go w.run()
	group.Wait()
	requireNoError(t, w.shutdown(ctx))
	var logs, tokens int64
	requireNoError(t, db.Raw("SELECT COUNT(*),COALESCE(SUM(total_tokens),0) FROM chat_logs").Row().Scan(&logs, &tokens))
	logEqual(t, "logs", logs, n)
	logEqual(t, "tokens", tokens, n*(n+1)/2)
	logEqual(t, "failures", failures.Load(), 0)
	logEqual(t, "dropped", w.dropped.Load(), 0)
	logEqual(t, "pending", w.pending.Load(), 0)
}

func TestLogWriterShutdownPreservesBlockedSend(t *testing.T) {
	db := setupRecorderDB(t)
	w := pausedLogWriter(1)
	ctx := writerContext(t, 10*time.Second)
	requireNoError(t, w.enqueue(ctx, pendingLog{db: db, log: models.ChatLog{ID: 1}}))
	send := make(chan error, 1)
	go func() { send <- w.enqueue(ctx, pendingLog{db: db, log: models.ChatLog{ID: 2}}) }()
	for w.pending.Load() != 2 && ctx.Err() == nil {
		runtime.Gosched()
	}
	shut := make(chan error, 1)
	go func() { shut <- w.shutdown(ctx) }()
	if err := w.waitForRoom(ctx); !errors.Is(err, ErrLogWriterClosed) {
		t.Fatalf("admission after shutdown: %v", err)
	}
	go w.run()
	requireNoError(t, <-send)
	requireNoError(t, <-shut)
	var n int64
	requireNoError(t, db.Model(&models.ChatLog{}).Count(&n).Error)
	logEqual(t, "count", n, 2)
	logEqual(t, "pending", w.pending.Load(), 0)
}

func TestLogWriterReportsPersistenceFailures(t *testing.T) {
	db := setupRecorderDB(t)
	w := newLogWriter()
	requireNoError(t, w.shutdown(t.Context()))
	if err := w.waitForRoom(t.Context()); !errors.Is(err, ErrLogWriterClosed) {
		t.Errorf("admit after close: %v", err)
	}
	if err := w.enqueue(t.Context(), pendingLog{}); !errors.Is(err, ErrLogWriterClosed) {
		t.Fatalf("enqueue after shutdown: %v", err)
	}
	logEqual(t, "billing drops", w.dropped.Load(), 1)
	logEqual(t, "pending", w.pending.Load(), 0)
	requireNoError(t, db.Exec("DROP TABLE chat_logs").Error)
	w.writeBatchDB(db, []pendingLog{{db: db, log: models.ChatLog{ID: 1}}})
	logEqual(t, "write failure", w.failed.Load(), 1)
}

func TestLogWriterMixedBatchFinishesEveryRow(t *testing.T) {
	db := setupRecorderDB(t)
	w := theLogWriter
	var entries []pendingLog
	for _, handle := range []*gorm.DB{db, nil, db} {
		id := beginTestLog(t, models.ChatLog{})
		entries = append(entries, pendingLog{db: handle, log: models.ChatLog{ID: id, Status: consts.StatusSuccess}})
	}
	requireNoError(t, db.Create(&models.ChatLog{ID: 1, Name: "existing"}).Error)
	w.pending.Add(int64(len(entries)))
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := FlushLogWriter(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("flush while pending: %v", err)
	}
	w.writeBatch(entries)
	requireNoError(t, FlushLogWriter(ctx))
	logEqual(t, "pending", w.pending.Load(), 0)
	logEqual(t, "running", RunningLogCount(), 0)
	logEqual(t, "missing and duplicate bills", w.failed.Load(), 2)
	var rows []models.ChatLog
	requireNoError(t, db.Order("id").Find(&rows).Error)
	logEqual(t, "billing rows", len(rows), 2)
	logEqual(t, "original", rows[0].Name, "existing")
	logEqual(t, "retried", rows[1].ID, 3)
}

func TestLogWriterQueuedBillingBusyRetry(t *testing.T) {
	db := setupRecorderDB(t)
	ctx := writerContext(t, 5*time.Second)
	w := pausedLogWriter(1)
	theLogWriter = w
	defer func() { w.started = false }()
	trace := NewLogTrace()
	id := beginTestLog(t, models.ChatLog{Name: "alias", TraceID: trace})
	proc := func(context.Context, io.Reader, bool, time.Time, bool) (*models.ChatLog, *models.OutputUnion, error) {
		return &models.ChatLog{Usage: models.Usage{TotalTokens: 7}}, &models.OutputUnion{OfString: "output"}, nil
	}
	RecordLog(ctx, time.Now(), io.NopCloser(strings.NewReader("")), proc, id, Before{raw: []byte("input")}, false, nil)
	if len(w.ch) != 1 || w.pending.Load() != 1 {
		t.Fatal("missing billing record")
	}
	canceled, stop := context.WithCancel(ctx)
	stop()
	if !errors.Is(WaitForLogCapacity(canceled), context.Canceled) {
		t.Fatal("admitted canceled request while queue full")
	}
	bill := <-w.ch
	if bill.ioStored || bill.log.ChatIO || bill.input != nil || bill.output != nil {
		t.Fatal("unexpected IO")
	}
	sqlDB, release := lockRecorderDB(t, ctx)
	// Only the test writer uses the other connection. Avoid the driver's
	// multi-second default; the contention itself is deterministic.
	_, err := sqlDB.ExecContext(ctx, "PRAGMA busy_timeout = 5")
	requireNoError(t, err)
	busy := 0
	bill.db = db.WithContext(context.Background())
	bill.db.Statement.ConnPool = testdb.BeginObserver{DB: sqlDB, OnError: func(err error) {
		if IsBusyErr(err) {
			busy++
			release()
		}
	}}
	w.writeBatch([]pendingLog{bill})
	if busy != 1 || w.failed.Load() != 0 || w.dropped.Load() != 0 || w.pending.Load() != 0 || len(RunningLogs()) != 0 {
		t.Fatalf("busy=%d failed=%d dropped=%d pending=%d", busy, w.failed.Load(), w.dropped.Load(), w.pending.Load())
	}
	var tokens, ios int64
	requireNoError(t, db.Raw("SELECT SUM(total_tokens) FROM chat_logs WHERE trace_id=?", trace).Row().Scan(&tokens))
	requireNoError(t, db.Model(&models.ChatIO{}).Count(&ios).Error)
	if ios != 0 || tokens != 7 {
		t.Fatalf("IO=%d tokens=%d", ios, tokens)
	}
}

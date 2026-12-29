package service

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/atopos31/llmio/consts"
	"github.com/atopos31/llmio/models"
	"gorm.io/gorm"
)

func auditTestDB(t *testing.T) *gorm.DB {
	t.Helper()
	db := setupRecorderDB(t)
	requireNoError(t, db.AutoMigrate(&models.PrivacyEvent{}))
	return db
}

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

func TestPrivacyBatchKeepsBillingOnAuditFailure(t *testing.T) {
	db := auditTestDB(t)
	w := newLogWriter()
	ctx := writerContext(t, 5*time.Second)
	lost := AuditLost()
	ev := models.PrivacyEvent{Trace: "duplicate", CreatedAt: time.Now()}
	requireNoError(t, db.Create(&ev).Error)
	for i := range 17 {
		id, err := allocLogID(ctx)
		requireNoError(t, err)
		requireNoError(t, w.enqueue(ctx, pendingLog{db: db, event: &ev}))
		bill := models.ChatLog{ID: id, Name: fmt.Sprintf("billing-%d", i), Status: consts.StatusSuccess, CreatedAt: time.Now()}
		requireNoError(t, w.enqueue(ctx, pendingLog{db: db, log: bill}))
	}
	requireNoError(t, w.shutdown(ctx))
	var count int64
	requireNoError(t, db.Model(&models.ChatLog{}).Where("name LIKE ?", "billing-%").Count(&count).Error)
	logEqual(t, "billing", count, 17)
	logEqual(t, "lost", AuditLost()-lost, 17)
	logEqual(t, "pending", w.pending.Load(), 0)
}

func TestPrivacyQueueIsolation(t *testing.T) {
	db := auditTestDB(t)
	w := pausedLogWriter(1)
	ctx := writerContext(t, 5*time.Second)
	full, cancel := context.WithCancel(t.Context())
	cancel()
	for _, item := range []pendingLog{
		{db: db, event: &models.PrivacyEvent{Trace: "audit"}},
		{db: db, log: models.ChatLog{ID: 1, Name: "bill"}},
	} {
		requireNoError(t, w.enqueue(ctx, item))
		if err := w.enqueue(full, item); !errors.Is(err, context.Canceled) {
			t.Fatalf("quota (audit=%v): %v", item.event != nil, err)
		}
	}
	go w.run()
	requireNoError(t, w.shutdown(ctx))
	for _, table := range []string{"chat_logs", "privacy_events"} {
		var n int64
		requireNoError(t, db.Table(table).Count(&n).Error)
		logEqual(t, table, n, 1)
	}
	logEqual(t, "pending", w.pending.Load(), 0)
	logEqual(t, "billing drops", w.dropped.Load(), 1)
}

func TestPrivacyAuditBusy(t *testing.T) {
	db := auditTestDB(t)
	ctx := writerContext(t, 5*time.Second)
	pool, release := lockRecorderDB(t, ctx)
	_, err := pool.ExecContext(ctx, "PRAGMA busy_timeout=5")
	requireNoError(t, err)
	before := AuditLost()
	write := func(trace string) {
		t.Helper()
		requireNoError(t, theLogWriter.enqueue(ctx, pendingLog{db: db, event: &models.PrivacyEvent{Trace: trace}}))
		requireNoError(t, FlushLogWriter(ctx))
		logEqual(t, "lost after "+trace, AuditLost(), before+1)
	}
	write("busy")
	release()
	write("recovered")
	var events []models.PrivacyEvent
	requireNoError(t, db.Find(&events).Error)
	logEqual(t, "events", len(events), 1)
	logEqual(t, "trace", events[0].Trace, "recovered")
}

func TestPrivacyWriterSaturation(t *testing.T) {
	db := auditTestDB(t)
	w := pausedLogWriter(2)
	ctx := writerContext(t, 10*time.Second)
	const n = 100
	var group sync.WaitGroup
	var failures atomic.Int64
	for i := range n {
		group.Go(func() {
			for _, item := range []pendingLog{
				{db: db, log: models.ChatLog{ID: uint(i + 1), Name: "bill", Status: consts.StatusSuccess, Usage: models.Usage{TotalTokens: int64(i + 1)}}},
				{db: db, event: &models.PrivacyEvent{Trace: fmt.Sprint(i + 1), Masked: 1}},
			} {
				if err := w.enqueue(ctx, item); err != nil {
					failures.Add(1)
				}
			}
		})
	}
	for len(w.ch) < cap(w.ch) && ctx.Err() == nil {
		runtime.Gosched()
	}
	go w.run()
	group.Wait()
	requireNoError(t, w.shutdown(ctx))
	var logs, tokens, audits int64
	requireNoError(t, db.Raw("SELECT COUNT(*),COALESCE(SUM(total_tokens),0) FROM chat_logs").Row().Scan(&logs, &tokens))
	requireNoError(t, db.Model(&models.PrivacyEvent{}).Count(&audits).Error)
	logEqual(t, "logs", logs, n)
	logEqual(t, "tokens", tokens, n*(n+1)/2)
	logEqual(t, "audits", audits, n)
	logEqual(t, "failures", failures.Load(), 0)
	logEqual(t, "dropped", w.dropped.Load(), 0)
	logEqual(t, "pending", w.pending.Load(), 0)
}

func TestPrivacyDuplicateAuditKeepsNeighbors(t *testing.T) {
	db := auditTestDB(t)
	lost := AuditLost()
	var entries []pendingLog
	for _, trace := range []string{"first", "duplicate", "duplicate", "last"} {
		entries = append(entries, pendingLog{db: db, event: &models.PrivacyEvent{Trace: trace}})
	}
	theLogWriter.writeBatchDB(db, entries)
	var total int64
	requireNoError(t, db.Model(&models.PrivacyEvent{}).Count(&total).Error)
	logEqual(t, "rows", total, 3)
	logEqual(t, "audit_lost", AuditLost(), lost+1)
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
	for _, item := range []pendingLog{{}, {event: &models.PrivacyEvent{}}} {
		if err := w.enqueue(t.Context(), item); !errors.Is(err, ErrLogWriterClosed) {
			t.Fatalf("enqueue after shutdown: %v", err)
		}
	}
	logEqual(t, "billing drops", w.dropped.Load(), 1)
	logEqual(t, "pending", w.pending.Load(), 0)
	requireNoError(t, db.Exec("DROP TABLE chat_logs").Error)
	w.writeBatchDB(db, []pendingLog{{db: db, log: models.ChatLog{ID: 1}}})
	logEqual(t, "write failure", w.failed.Load(), 1)
}

func TestLogWriterMixedBatchFinishesEveryRow(t *testing.T) {
	db := auditTestDB(t)
	w := theLogWriter
	lost := AuditLost()
	entries := []pendingLog{{event: &models.PrivacyEvent{Trace: "missing"}}}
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
	logEqual(t, "missing audit", AuditLost()-lost, 1)
	logEqual(t, "missing and duplicate bills", w.failed.Load(), 2)
	var rows []models.ChatLog
	requireNoError(t, db.Order("id").Find(&rows).Error)
	logEqual(t, "billing rows", len(rows), 2)
	logEqual(t, "original", rows[0].Name, "existing")
	logEqual(t, "retried", rows[1].ID, 3)
}

func TestExpirePrivacyDetails(t *testing.T) {
	db := auditTestDB(t)
	now := time.Now()
	rows := []models.PrivacyEvent{
		{Trace: "expired", Counts: `{"EMAIL":1}`, Details: []byte(`[{}]`), DetailsUntil: &now},
		{Trace: "active", OriginalUntil: &now, OriginalCount: 1, OriginalCipher: []byte("encrypted"), Details: []byte(`[{}]`), DetailsUntil: new(now.Add(time.Hour))},
	}
	requireNoError(t, db.Create(&rows).Error)
	requireNoError(t, expirePrivacyDetails(t.Context(), db, now))
	var got []models.PrivacyEvent
	requireNoError(t, db.Order("trace").Find(&got).Error)
	logEqual(t, "events", len(got), 2)
	if got[0].OriginalCount != 0 || got[0].OriginalCipher != nil || got[0].OriginalUntil != nil || got[0].Details == nil || got[1].Details != nil || got[1].DetailsUntil != nil || got[1].Counts != rows[0].Counts {
		t.Fatal(got)
	}
}

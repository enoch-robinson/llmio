package service

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/atopos31/llmio/consts"
	"github.com/atopos31/llmio/models"
)

// fill 必须返回**追加后的切片**。append 可能重新分配底层数组，调用方若忽略
// 返回值，除第一批之外的所有条目都会被静默丢掉——日志少一条比日志慢难查得多。
func TestLogWriterFillKeepsDequeuedEntries(t *testing.T) {
	w := newLogWriter()
	defer w.shutdown(context.Background())

	first := pendingLog{log: models.ChatLog{ID: 1}}
	for i := 2; i <= logBatchSize; i++ {
		w.ch <- pendingLog{log: models.ChatLog{ID: uint(i)}}
	}

	batch := w.fill([]pendingLog{first})
	if len(batch) != logBatchSize {
		t.Fatalf("fill 返回 %d 条，want %d（多取出的条目被丢了）", len(batch), logBatchSize)
	}
	for i, p := range batch {
		if want := uint(i + 1); p.log.ID != want {
			t.Fatalf("batch[%d].ID = %d, want %d", i, p.log.ID, want)
		}
	}
}

// A new request can cancel admission before dispatch. An already accepted
// producer blocked on a full queue must also be interruptible.
func TestLogWriterCancelAtCapacity(t *testing.T) {
	w := newLogWriterWithCapacity(1)
	w.started = true
	if err := w.enqueue(t.Context(), pendingLog{}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := w.waitForRoom(ctx); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if err := w.enqueue(ctx, pendingLog{}); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if w.dropped.Load() != 1 || w.pending.Load() != 1 {
		t.Fatal("incorrect canceled-send accounting")
	}
}

// 连续入队多于一个批次，最终每一行都必须落库且 ID 唯一。
func TestLogWriterPersistsEveryEnqueuedLog(t *testing.T) {
	ctx := context.Background()
	db := setupRecorderDB(t)

	const n = 3*logBatchSize + 7
	ids := make([]uint, n)
	for i := range n {
		id, err := allocLogID(ctx)
		if err != nil {
			t.Fatalf("allocLogID: %v", err)
		}
		ids[i] = id
	}

	var wg sync.WaitGroup
	for i := range n {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			log := models.ChatLog{
				ID:        ids[i],
				Name:      fmt.Sprintf("batch-%d", i),
				Status:    consts.StatusSuccess,
				CreatedAt: time.Now(),
			}
			if err := enqueueLog(ctx, log, false, nil, nil); err != nil {
				t.Errorf("enqueueLog(%d): %v", i, err)
			}
		}(i)
	}
	wg.Wait()

	if err := FlushLogWriter(ctx); err != nil {
		t.Fatalf("FlushLogWriter: %v", err)
	}

	var count int64
	if err := db.Model(&models.ChatLog{}).Count(&count).Error; err != nil {
		t.Fatalf("count chat_logs: %v", err)
	}
	if count != n {
		t.Fatalf("落库 %d 条，want %d（批量写入丢了日志）", count, n)
	}

	var dup int64
	if err := db.Model(&models.ChatLog{}).
		Select("COUNT(*) - COUNT(DISTINCT id)").Scan(&dup).Error; err != nil {
		t.Fatalf("count duplicate ids: %v", err)
	}
	if dup != 0 {
		t.Fatalf("有 %d 个重复 ID", dup)
	}
}

func TestPrivacyBatchKeepsBillingOnAuditFailure(t *testing.T) {
	db := setupRecorderDB(t)
	if err := db.AutoMigrate(&models.PrivacyEvent{}); err != nil {
		t.Fatal(err)
	}
	w := newLogWriter()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	lost := AuditLost()
	// Make each audit insert fail regardless of how the writer splits batches.
	ev := models.PrivacyEvent{Trace: "duplicate", CreatedAt: time.Now()}
	if err := db.Create(&ev).Error; err != nil {
		t.Fatal(err)
	}
	for i := range 17 {
		id, err := allocLogID(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if err := w.enqueue(ctx, pendingLog{db: db, event: &ev}); err != nil {
			t.Fatal(err)
		}
		if err := w.enqueue(ctx, pendingLog{db: db, log: models.ChatLog{ID: id, Name: fmt.Sprintf("billing-%d", i), Status: consts.StatusSuccess, CreatedAt: time.Now()}}); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.shutdown(ctx); err != nil {
		t.Fatal(err)
	}
	var count int64
	if err := db.Model(&models.ChatLog{}).Where("name LIKE ?", "billing-%").Count(&count).Error; err != nil || count != 17 || AuditLost()-lost != 17 || w.pending.Load() != 0 {
		t.Fatalf("billing=%d lost=%d pending=%d err=%v", count, AuditLost()-lost, w.pending.Load(), err)
	}
}

func TestPrivacyQueueIsolation(t *testing.T) {
	db := setupRecorderDB(t)
	if err := db.AutoMigrate(&models.PrivacyEvent{}); err != nil {
		t.Fatal(err)
	}
	w := newLogWriterWithCapacity(1)
	// Freeze the consumer so admission is deterministic.
	w.started = true
	event := &models.PrivacyEvent{Trace: "audit"}
	audit := pendingLog{db: db, event: event}
	bill := pendingLog{db: db, log: models.ChatLog{ID: 1, Name: "bill"}}
	if err := w.enqueue(t.Context(), audit); err != nil {
		t.Fatal(err)
	}
	full, cancel := context.WithCancel(t.Context())
	cancel()
	if err := w.enqueue(full, audit); !errors.Is(err, context.Canceled) {
		t.Fatal("audit quota", err)
	}
	if err := w.enqueue(t.Context(), bill); err != nil {
		t.Fatal("audit displaced billing", err)
	}
	if err := w.enqueue(full, bill); !errors.Is(err, context.Canceled) {
		t.Fatal("billing quota", err)
	}
	go w.run()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if err := w.shutdown(ctx); err != nil {
		t.Fatal(err)
	}
	for _, table := range []string{"chat_logs", "privacy_events"} {
		var n int64
		if err := db.Table(table).Count(&n).Error; err != nil || n != 1 || w.pending.Load() != 0 {
			t.Fatalf("%s: %d pending=%d err=%v", table, n, w.pending.Load(), err)
		}
	}
}

func TestPrivacyAuditBusy(t *testing.T) {
	db := setupRecorderDB(t)
	if err := db.AutoMigrate(&models.PrivacyEvent{}); err != nil {
		t.Fatal(err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	lock, err := sqlDB.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	if _, err = lock.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
		t.Fatal(err)
	}
	defer lock.ExecContext(context.Background(), "ROLLBACK")
	conn, err := sqlDB.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = conn.ExecContext(ctx, "PRAGMA busy_timeout=5"); err != nil {
		t.Fatal(err)
	}
	conn.Close()
	before := AuditLost()
	if err := theLogWriter.enqueue(ctx, pendingLog{db: db, event: &models.PrivacyEvent{Trace: "busy"}}); err != nil {
		t.Fatal(err)
	}
	if err := FlushLogWriter(ctx); err != nil || AuditLost() != before+1 {
		t.Fatalf("lost=%d err=%v", AuditLost()-before, err)
	}
	if _, err = lock.ExecContext(ctx, "ROLLBACK"); err != nil {
		t.Fatal(err)
	}
	if err := theLogWriter.enqueue(ctx, pendingLog{db: db, event: &models.PrivacyEvent{Trace: "recovered"}}); err != nil {
		t.Fatal(err)
	}
	if err := FlushLogWriter(ctx); err != nil {
		t.Fatal(err)
	}
	var events []models.PrivacyEvent
	if err := db.Find(&events).Error; err != nil || len(events) != 1 || events[0].Trace != "recovered" || AuditLost() != before+1 {
		t.Fatal("did not recover", err)
	}
}

// At capacity the writer must keep both outcomes. Simulate a producer
// outrunning SQLite, then start the consumer and verify exact totals.
func TestPrivacyWriterSaturation(t *testing.T) {
	db := setupRecorderDB(t)
	if err := db.AutoMigrate(&models.PrivacyEvent{}); err != nil {
		t.Fatal(err)
	}
	w := newLogWriterWithCapacity(2)
	w.started = true
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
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
	if err := w.shutdown(ctx); err != nil {
		t.Fatal(err)
	}
	var logs, tokens, audits int64
	if err := db.Raw("SELECT COUNT(*),COALESCE(SUM(total_tokens),0) FROM chat_logs").Row().Scan(&logs, &tokens); err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&models.PrivacyEvent{}).Count(&audits).Error; err != nil {
		t.Fatal(err)
	}
	if logs != n || tokens != n*(n+1)/2 || audits != n || failures.Load() != 0 || w.dropped.Load() != 0 || w.pending.Load() != 0 {
		t.Fatalf("logs=%d tokens=%d audits=%d failures=%d dropped=%d pending=%d", logs, tokens, audits, failures.Load(), w.dropped.Load(), w.pending.Load())
	}
}

func TestPrivacyDuplicateAuditKeepsNeighbors(t *testing.T) {
	db := setupRecorderDB(t)
	if err := db.AutoMigrate(&models.PrivacyEvent{}); err != nil {
		t.Fatal(err)
	}
	lost := AuditLost()
	w := newLogWriter()
	var entries []pendingLog
	for _, trace := range []string{"first", "duplicate", "duplicate", "last"} {
		entries = append(entries, pendingLog{db: db, event: &models.PrivacyEvent{Trace: trace}})
	}
	w.writeBatchDB(db, entries)
	var total int64
	if err := db.Model(&models.PrivacyEvent{}).Count(&total).Error; err != nil || total != 3 || AuditLost() != lost+1 {
		t.Fatalf("rows=%d audit_lost=%d err=%v", total, AuditLost()-lost, err)
	}
}

func TestLogWriterShutdownPreservesBlockedSend(t *testing.T) {
	db := setupRecorderDB(t)
	w := newLogWriterWithCapacity(1)
	w.started = true
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	if err := w.enqueue(ctx, pendingLog{db: db, log: models.ChatLog{ID: 1}}); err != nil {
		t.Fatal(err)
	}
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
	if err := <-send; err != nil {
		t.Fatal(err)
	}
	if err := <-shut; err != nil {
		t.Fatal(err)
	}
	var n int64
	if err := db.Model(&models.ChatLog{}).Count(&n).Error; err != nil || n != 2 || w.pending.Load() != 0 {
		t.Fatalf("count=%d pending=%d err=%v", n, w.pending.Load(), err)
	}
}

func TestLogWriterReportsPersistenceFailures(t *testing.T) {
	db := setupRecorderDB(t)
	w := newLogWriter()
	if err := w.shutdown(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := w.waitForRoom(t.Context()); !errors.Is(err, ErrLogWriterClosed) {
		t.Errorf("admit after close: %v", err)
	}
	if err := db.Exec("DROP TABLE chat_logs").Error; err != nil {
		t.Fatal(err)
	}
	w.writeBatchDB(db, []pendingLog{{db: db, log: models.ChatLog{ID: 1}}})
	if w.failed.Load() != 1 {
		t.Fatal("missing write failure")
	}
}

func TestExpirePrivacyDetails(t *testing.T) {
	db := setupRecorderDB(t)
	if err := db.AutoMigrate(&models.PrivacyEvent{}); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	rows := []models.PrivacyEvent{
		{Trace: "expired", Counts: `{"EMAIL":1}`, Details: []byte(`[{}]`), DetailsUntil: &now},
		{Trace: "active", OriginalUntil: &now, OriginalCount: 1, OriginalCipher: []byte("encrypted"), Details: []byte(`[{}]`), DetailsUntil: new(now.Add(time.Hour))},
	}
	if err := db.Create(&rows).Error; err != nil {
		t.Fatal(err)
	}
	if err := expirePrivacyDetails(t.Context(), db, now); err != nil {
		t.Fatal(err)
	}
	var got []models.PrivacyEvent
	if err := db.Order("trace").Find(&got).Error; err != nil || len(got) != 2 || got[0].OriginalCount != 0 || got[0].OriginalCipher != nil || got[0].OriginalUntil != nil || got[0].Details == nil || got[1].Details != nil || got[1].DetailsUntil != nil || got[1].Counts != rows[0].Counts {
		t.Fatal(err, got)
	}
}

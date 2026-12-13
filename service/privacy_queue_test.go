package service

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/atopos31/llmio/consts"
	"github.com/atopos31/llmio/models"
	"github.com/atopos31/llmio/privacy"
)

// Production takes its write lock at BEGIN IMMEDIATE, before any GORM
// create callback. Observe the real driver error without faking a failure.
type releaseOnBusyPool struct {
	*sql.DB
	release func()
}

func (p releaseOnBusyPool) BeginTx(ctx context.Context, opts *sql.TxOptions) (*sql.Tx, error) {
	tx, err := p.DB.BeginTx(ctx, opts)
	if err != nil && IsBusyErr(err) {
		p.release()
	}
	return tx, err
}

// Stop the consumer at the real channel boundary so both pending records
// can be checked before any SQLite hooks, serializers or compression.
func TestPrivacyQueuedProjectionBusyRetry(t *testing.T) {
	db := setupRecorderDB(t)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(db.AutoMigrate(&models.PrivacyEvent{}))
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	ctx = context.WithValue(ctx, consts.ContextKeyAuthKeyIOLog, true)
	cfg := privacy.Default()
	cfg.Policies[0].Mode = "enforce"
	cfg.Policies[0].Retention = "sanitized"
	cfg.Policies[0].HexCredentialFields = []string{"ticket"}
	engine, err := privacy.Compile(cfg, 1)
	must(err)
	p := engine.Match(42, "alias")
	p.Trace = NewLogTrace()
	const ticket = "d7966e5b234f1f02b7abc88fe6d13744"
	const email = "private@synthetic.example"
	input := []byte(`{"model":"alias","messages":[{"role":"user","content":"ticket=` + ticket + `"}]}`)
	before, err := BeforerOpenAI(input)
	must(err)
	must(before.Protect(ctx, p))
	if !before.prepared.Segmented() {
		t.Fatal("replay path not exercised")
	}
	req := new(http.Request)
	must(before.prepared.Replay(req, "provider"))
	p.ActivatePrepared()
	retry, err := req.GetBody()
	must(err)
	body, err := io.ReadAll(req.Body)
	must(err)
	again, err := io.ReadAll(retry)
	must(err)
	if !bytes.Equal(body, again) || bytes.Contains(body, []byte(ticket)) || !bytes.Contains(body, []byte(privacy.Prefix)) {
		t.Fatal("unsafe replay")
	}
	safe, store := before.ForLog(ctx)
	before.Release()
	if !store {
		t.Fatal("missing projection")
	}
	projection, err := p.Projection(ctx, []byte(`{"content":"`+ticket+` `+email+`"}`))
	must(err)
	w := newLogWriterWithCapacity(1)
	theLogWriter = w
	w.started = true
	// This test drains both records synchronously with the real batch writer.
	defer func() { w.started = false }()
	id, err := BeginLog(models.ChatLog{Name: "alias", TraceID: p.Trace})
	must(err)
	proc := func(context.Context, io.Reader, bool, time.Time, bool) (*models.ChatLog, *models.OutputUnion, error) {
		return &models.ChatLog{Usage: models.Usage{TotalTokens: 7}}, &models.OutputUnion{OfString: string(projection)}, nil
	}
	RecordLog(ctx, time.Now(), io.NopCloser(strings.NewReader("")), proc, id, safe, store, nil)
	RecordPrivacy(p, "alias", consts.StyleOpenAI, "ok", time.Millisecond)
	if len(w.ch) != 1 || len(w.audits) != 1 || w.pending.Load() != 2 {
		t.Fatal("missing accepted records")
	}
	canceled, stop := context.WithCancel(ctx)
	stop()
	if !errors.Is(WaitForLogCapacity(canceled), context.Canceled) {
		t.Fatal("admitted canceled request while both queues full")
	}
	bill, audit := <-w.ch, <-w.audits
	meta, err := json.Marshal([]any{bill.log, bill.output, audit.event})
	must(err)
	for _, v := range []string{ticket, email, privacy.Prefix} {
		if bytes.Contains(meta, []byte(v)) || bytes.Contains(bill.input, []byte(v)) {
			t.Fatal("sensitive queue data")
		}
	}
	if !bill.ioStored || !bytes.Contains(bill.input, []byte("[REDACTED]")) || bill.output == nil || strings.Count(bill.output.OfString, "[REDACTED]") != 2 || audit.event.Masked != 1 {
		t.Fatal("missing sanitized IO or audit")
	}
	// Delay packing as on a migration. Hold a second connection's write lock
	// through the first real BEGIN, then release on SQLITE_BUSY, without sleeps.
	defer deferPackHotPath.Store(deferPackHotPath.Swap(true))
	sqlDB, err := db.DB()
	must(err)
	lock, err := sqlDB.Conn(ctx)
	must(err)
	defer lock.Close()
	_, err = lock.ExecContext(ctx, "BEGIN IMMEDIATE")
	must(err)
	defer lock.ExecContext(context.Background(), "ROLLBACK")
	// Only the test writer uses the other connection. Avoid the driver's
	// multi-second default; the contention itself is deterministic.
	_, err = sqlDB.ExecContext(ctx, "PRAGMA busy_timeout = 5")
	must(err)
	busy := 0
	bill.db = db.WithContext(context.Background())
	bill.db.Statement.ConnPool = releaseOnBusyPool{sqlDB, func() {
		busy++
		_, err := lock.ExecContext(ctx, "ROLLBACK")
		must(err)
	}}
	w.writeBatch([]pendingLog{bill})
	w.writeBatch([]pendingLog{audit.entry()})
	if busy != 1 || w.failed.Load() != 0 || w.dropped.Load() != 0 || w.pending.Load() != 0 || len(RunningLogs()) != 0 {
		t.Fatalf("busy=%d failed=%d dropped=%d pending=%d", busy, w.failed.Load(), w.dropped.Load(), w.pending.Load())
	}
	var storage, raw string
	must(db.Raw("SELECT typeof(input),input FROM chat_ios WHERE log_id=?", id).Row().Scan(&storage, &raw))
	var row models.ChatIO
	must(db.Where("log_id=?", id).First(&row).Error)
	var tokens, events int64
	must(db.Raw("SELECT SUM(total_tokens) FROM chat_logs WHERE trace_id=?", p.Trace).Row().Scan(&tokens))
	must(db.Model(&models.PrivacyEvent{}).Where("trace=?", p.Trace).Count(&events).Error)
	if storage != "text" || raw != string(bill.input) || row.OfString != string(projection) || tokens != 7 || events != 1 {
		t.Fatalf("storage=%s tokens=%d events=%d", storage, tokens, events)
	}
	t.Logf("both queues full; canceled admission; busy=%d fallback=%s tokens=%d audit=%d pending=%d", busy, storage, tokens, events, w.pending.Load())
}

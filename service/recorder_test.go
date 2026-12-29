package service

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/atopos31/llmio/consts"
	"github.com/atopos31/llmio/internal/testdb"
	"github.com/atopos31/llmio/models"
	"gorm.io/gorm"
)

func setupRecorderDB(t *testing.T) *gorm.DB {
	t.Helper()
	db := testdb.Guarded(t, filepath.Join(t.TempDir(), "recorder.db")+testdb.Disposable)
	installRecorderDB(t, db)
	return db
}

func installRecorderDB(t testing.TB, db *gorm.DB) {
	t.Helper()
	resetRecorderForTest(t)
	testdb.Use(t, db, &models.ChatLog{}, &models.ChatIO{})
	t.Cleanup(func() { resetRecorderForTest(t) })
}

func resetRecorderForTest(t testing.TB) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	requireNoError(t, theLogWriter.shutdown(ctx))
	theLogWriter = newLogWriter()
	theRecorder.mu.Lock()
	theRecorder.inflight = make(map[uint]models.ChatLog)
	theRecorder.notifyIdleLocked()
	theRecorder.mu.Unlock()
	logIDSeed.mu.Lock()
	logIDSeed.seeded = false
	nextLogID.Store(0)
	logIDSeed.mu.Unlock()
}

func beginTestLog(t *testing.T, log models.ChatLog) uint {
	t.Helper()
	id := mustLogID(t)
	requireNoError(t, BeginLogAt(id, log))
	return id
}

func TestFinishLogWritesTerminalRowAndIO(t *testing.T) {
	db := setupRecorderDB(t)
	ctx := t.Context()
	log := models.ChatLog{Name: "m", ProviderName: "p"}
	log.ID = beginTestLog(t, log)
	log.Status = consts.StatusSuccess
	out := models.OutputUnion{OfString: "hello"}
	requireNoError(t, FinishLog(ctx, log, true, []byte(`{"model":"m"}`), &out))

	got, err := gorm.G[models.ChatLog](db).Where("id = ?", log.ID).First(ctx)
	requireNoError(t, err)
	if got.Status != consts.StatusSuccess {
		t.Errorf("Status = %q, want success（不应有 running 中间态）", got.Status)
	}
	row, err := gorm.G[models.ChatIO](db).Where("log_id = ?", log.ID).First(ctx)
	requireNoError(t, err)
	if row.OfString != "hello" {
		t.Errorf("IO output = %q, want hello", row.OfString)
	}
	if string(row.Input) != `{"model":"m"}` {
		t.Errorf("IO input = %q", row.Input)
	}
	if _, ok := theRecorder.get(log.ID); ok {
		t.Error("FinishLog 之后仍在途")
	}
}

func TestFinishLogDegradesOnlyRejectedIO(t *testing.T) {
	db := setupRecorderDB(t)
	var buf bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	defer slog.SetDefault(previous)
	requireNoError(t, db.Exec(`CREATE TRIGGER reject_io BEFORE INSERT ON chat_ios
		BEGIN SELECT RAISE(ABORT, 'private-detail'); END`).Error)
	log := models.ChatLog{Status: consts.StatusSuccess, ChatIO: true, Usage: models.Usage{TotalTokens: 37}}
	log.ID = beginTestLog(t, log)
	requireNoError(t, FinishLog(t.Context(), log, true, []byte("private-input"), &models.OutputUnion{OfString: "private-output"}))
	if !strings.Contains(buf.String(), "已仅保存计量") || strings.Contains(buf.String(), "private-") {
		t.Fatal("missing or unsafe degradation warning")
	}
	buf.Reset()
	log.TotalTokens = 99
	if err := FinishLog(t.Context(), log, true, nil, nil); err == nil {
		t.Fatal("duplicate log ID accepted")
	}
	var got models.ChatLog
	requireNoError(t, db.First(&got, log.ID).Error)
	logEqual(t, "tokens", got.TotalTokens, 37)
	logEqual(t, "IO", got.ChatIO, false)
	if strings.Contains(buf.String(), "已仅保存计量") {
		t.Fatal("duplicate reported as degraded")
	}
}

func TestFinishLogRejectsNonDetailFailures(t *testing.T) {
	for name, stmt := range map[string]string{
		"schema": "DROP TABLE chat_ios",
		"billing": `CREATE TRIGGER reject_bill BEFORE INSERT ON chat_logs
			WHEN NEW.chat_io = 1 BEGIN SELECT RAISE(ABORT, 'billing rejected'); END`,
		"fallback": `CREATE TRIGGER reject_io BEFORE INSERT ON chat_ios BEGIN SELECT RAISE(ABORT, 'rejected'); END;
			CREATE TRIGGER reject_fallback BEFORE INSERT ON chat_logs WHEN NEW.chat_io = 0 BEGIN SELECT RAISE(ABORT, 'rejected'); END`,
	} {
		t.Run(name, func(t *testing.T) {
			db := setupRecorderDB(t)
			requireNoError(t, db.Exec(stmt).Error)
			log := models.ChatLog{ChatIO: true, Status: consts.StatusSuccess}
			log.ID = beginTestLog(t, log)
			if err := FinishLog(t.Context(), log, true, nil, nil); err == nil {
				t.Fatal("write failure hidden")
			}
			var count int64
			requireNoError(t, db.Model(&models.ChatLog{}).Count(&count).Error)
			logEqual(t, "bills", count, 0)
			logEqual(t, "running", RunningLogCount(), 0)
		})
	}
}

func TestRecordLogDrainsPipeAfterProcesserReturns(t *testing.T) {
	setupRecorderDB(t)
	id := beginTestLog(t, models.ChatLog{Name: "m"})
	pr, pw := io.Pipe()
	started := make(chan struct{})
	done := make(chan struct{})
	processer := func(context.Context, io.Reader, bool, time.Time, bool) (*models.ChatLog, *models.OutputUnion, error) {
		close(started)
		return &models.ChatLog{}, &models.OutputUnion{}, nil
	}
	go func() {
		RecordLog(context.Background(), time.Now(), pr, processer, id, Before{}, false, nil)
		close(done)
	}()
	<-started
	if _, err := pw.Write([]byte("remaining bytes after early return")); err != nil {
		t.Fatalf("剩余字节写失败（转发会被截断）：%v", err)
	}
	pw.Close()
	<-done
}

func TestRecordLogLateDeliveryFailure(t *testing.T) {
	db := setupRecorderDB(t)
	id := beginTestLog(t, models.ChatLog{Style: consts.StyleOpenAI})
	pipe := NewLogPipe()
	_, err := io.WriteString(pipe, "remaining bytes")
	requireNoError(t, err)
	pipe.CloseWithError(io.ErrClosedPipe)
	parsed := func(context.Context, io.Reader, bool, time.Time, bool) (*models.ChatLog, *models.OutputUnion, error) {
		return &models.ChatLog{Usage: models.Usage{TotalTokens: 17}}, nil, nil
	}
	RecordLog(t.Context(), time.Now(), pipe, parsed, id, Before{}, false, nil)
	requireNoError(t, WaitForLogIdle(t.Context()))
	var log models.ChatLog
	requireNoError(t, db.First(&log, id).Error)
	logEqual(t, "status", log.Status, consts.StatusError)
	logEqual(t, "tokens", log.TotalTokens, 17)
	logEqual(t, "delivery error", log.Error, "[response_stream] "+io.ErrClosedPipe.Error())
}

func TestBeginLogRegistersInflight(t *testing.T) {
	setupRecorderDB(t)
	id := beginTestLog(t, models.ChatLog{Name: "m"})
	running := RunningLogs()
	logEqual(t, "在途条数", len(running), 1)
	logEqual(t, "ID", running[0].ID, id)
	logEqual(t, "Status", running[0].Status, consts.StatusRunning)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	logEqual(t, "wait canceled", WaitForLogIdle(ctx), context.Canceled)
	AbandonLog(id)
	requireNoError(t, WaitForLogIdle(t.Context()))
	if running[0].CreatedAt.IsZero() {
		t.Error("CreatedAt 应在 Begin 时定下，不能等落库时由 GORM 填成结束时刻")
	}
}

func TestLogIDSeedStartsAfterMax(t *testing.T) {
	db := setupRecorderDB(t)
	requireNoError(t, db.Create(&models.ChatLog{ID: 42, Name: "old"}).Error)
	requireNoError(t, InitLogRecorder(t.Context()))
	logEqual(t, "首个分配 ID", mustLogID(t), 43)
}

func TestLogIDAllocationConcurrent(t *testing.T) {
	setupRecorderDB(t)
	ctx := t.Context()
	requireNoError(t, InitLogRecorder(ctx))
	const n = 2000
	var wg sync.WaitGroup
	seen := make([]uint, n)
	for i := range n {
		wg.Go(func() {
			id, err := allocLogID(ctx)
			if err != nil {
				t.Errorf("allocLogID: %v", err)
				return
			}
			seen[i] = id
		})
	}
	wg.Wait()
	uniq := make(map[uint]struct{}, n)
	for _, id := range seen {
		uniq[id] = struct{}{}
	}
	logEqual(t, "唯一 ID 数", len(uniq), n)
}

func TestFailLogWritesErrorOnly(t *testing.T) {
	db := setupRecorderDB(t)
	ctx := t.Context()
	id := mustLogID(t)
	requireNoError(t, FailLog(ctx, models.ChatLog{ID: id, Name: "m"}, "not found model m"))
	got, err := gorm.G[models.ChatLog](db).Where("id = ?", id).First(ctx)
	requireNoError(t, err)
	logEqual(t, "status", got.Status, consts.StatusError)
	logEqual(t, "error", got.Error, "not found model m")
	n, err := gorm.G[models.ChatIO](db).Where("log_id = ?", id).Count(ctx, "id")
	requireNoError(t, err)
	logEqual(t, "失败路径 IO 行数", n, 0)
}

func TestBeginLogRejectedAfterShutdown(t *testing.T) {
	setupRecorderDB(t)
	beginTestLog(t, models.ChatLog{Name: "running"})
	ShutdownLogRecorder()
	if _, err := BeginLog(models.ChatLog{Name: "m"}); err != ErrRecorderClosed {
		t.Fatalf("关闭后 BeginLog err = %v, want ErrRecorderClosed", err)
	}
	if len(RunningLogs()) != 0 {
		t.Error("关闭后不应还有在途记录")
	}
}

package service

import (
	"context"
	"io"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/atopos31/llmio/consts"
	"github.com/atopos31/llmio/models"
	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
)

// setupRecorderDB 建一个独立的库并把它装成 models.DB，测试结束还原。
// 只为 recorder 的落库语义服务，不依赖其它测试的夹具。
func setupRecorderDB(t *testing.T) *gorm.DB {
	t.Helper()
	path := filepath.Join(t.TempDir(), "recorder.db")
	db, err := gorm.Open(sqlite.Open(path), &gorm.Config{})
	if err != nil {
		t.Fatalf("open test db: %v", err)
	}
	if err := db.AutoMigrate(&models.ChatLog{}, &models.ChatIO{}); err != nil {
		t.Fatalf("migrate test db: %v", err)
	}
	prev := models.DB
	models.DB = db
	resetRecorderForTest()
	t.Cleanup(func() {
		models.DB = prev
		resetRecorderForTest()
		if sqlDB, err := db.DB(); err == nil {
			_ = sqlDB.Close()
		}
	})
	return db
}

// resetRecorderForTest 清空在途表并把分配器重新打开播种。
// 包级状态会跨测试泄漏，必须显式复位，否则 id 会越界到上一个库的 MAX 之上。
func resetRecorderForTest() {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	_ = theLogWriter.shutdown(ctx)
	cancel()
	theLogWriter = newLogWriter()

	theRecorder.mu.Lock()
	theRecorder.inflight = make(map[uint]models.ChatLog)
	theRecorder.closed = false
	theRecorder.mu.Unlock()
	logIDSeed.mu.Lock()
	logIDSeed.seeded = false
	logIDSeed.mu.Unlock()
	nextLogID.Store(0)
}

// 终态必须在请求结束时一次写全：日志行 + IO 行同进同退，状态直接是终态。
func TestFinishLogWritesTerminalRowAndIO(t *testing.T) {
	db := setupRecorderDB(t)
	ctx := context.Background()

	id := mustLogID(t)
	if err := BeginLogAt(id, models.ChatLog{Name: "m", ProviderName: "p"}); err != nil {
		t.Fatalf("BeginLog: %v", err)
	}

	log := models.ChatLog{ID: id, Status: consts.StatusSuccess, Name: "m", ProviderName: "p"}
	out := models.OutputUnion{OfString: "hello"}
	if err := FinishLog(ctx, log, true, []byte(`{"model":"m"}`), &out); err != nil {
		t.Fatalf("FinishLog: %v", err)
	}

	got, err := gorm.G[models.ChatLog](db).Where("id = ?", id).First(ctx)
	if err != nil {
		t.Fatalf("回查日志: %v", err)
	}
	if got.Status != consts.StatusSuccess {
		t.Errorf("Status = %q, want success（不应有 running 中间态）", got.Status)
	}

	io, err := gorm.G[models.ChatIO](db).Where("log_id = ?", id).First(ctx)
	if err != nil {
		t.Fatalf("回查 IO: %v", err)
	}
	if io.OfString != "hello" {
		t.Errorf("IO output = %q, want hello", io.OfString)
	}
	if string(io.Input) != `{"model":"m"}` {
		t.Errorf("IO input = %q", io.Input)
	}

	// 落库后必须从在途表移除，否则 /api/logs 会重复展示。
	if _, ok := theRecorder.get(id); ok {
		t.Error("FinishLog 之后仍在途")
	}
}

// RecordLog 的 processer 可能提前返回（非流式首行、流式 error 帧）。
// 此时转发侧仍在往同一根 io.Pipe 写；RecordLog 必须把剩余字节排空再关，
// 否则 TeeReader 的 Write 拿到 ErrClosedPipe，客户端响应被截断。
func TestRecordLogDrainsPipeAfterProcesserReturns(t *testing.T) {
	setupRecorderDB(t)
	id := mustLogID(t)
	if err := BeginLogAt(id, models.ChatLog{Name: "m"}); err != nil {
		t.Fatalf("BeginLog: %v", err)
	}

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
	// 此刻 processer 已返回、RecordLog 正在落库。写入必须一直成功——没有排空
	// 的实现会在 Close 时让它返回 ErrClosedPipe。
	if _, err := pw.Write([]byte("remaining bytes after early return")); err != nil {
		t.Fatalf("剩余字节写失败（转发会被截断）：%v", err)
	}
	pw.Close()
	<-done
}

// 在途注册表：Begin 之后可见，进程视角下它带着 running 与请求开始时的时间。
func TestBeginLogRegistersInflight(t *testing.T) {
	setupRecorderDB(t)
	id := mustLogID(t)
	if err := BeginLogAt(id, models.ChatLog{Name: "m"}); err != nil {
		t.Fatalf("BeginLog: %v", err)
	}
	running := RunningLogs()
	if len(running) != 1 {
		t.Fatalf("在途条数 = %d, want 1", len(running))
	}
	if running[0].ID != id || running[0].Status != consts.StatusRunning {
		t.Fatalf("在途记录不对: %+v", running[0])
	}
	if running[0].CreatedAt.IsZero() {
		t.Error("CreatedAt 应在 Begin 时定下，不能等落库时由 GORM 填成结束时刻")
	}
}

// 分配器必须先对齐库里的 MAX(id)，否则重启后第一批请求会撞主键。
func TestLogIDSeedStartsAfterMax(t *testing.T) {
	db := setupRecorderDB(t)
	ctx := context.Background()
	logIDSeed.mu.Lock()
	logIDSeed.seeded = false
	logIDSeed.mu.Unlock()
	nextLogID.Store(0)

	if err := db.Create(&models.ChatLog{ID: 42, Name: "old"}).Error; err != nil {
		t.Fatalf("seed row: %v", err)
	}
	if err := InitLogRecorder(ctx); err != nil {
		t.Fatalf("InitLogRecorder: %v", err)
	}
	id, err := allocLogID(ctx)
	if err != nil {
		t.Fatalf("allocLogID: %v", err)
	}
	if id != 43 {
		t.Fatalf("首个分配 ID = %d, want 43（MAX(id)+1）", id)
	}
}

// 并发分配必须互不相同：ID 是前端行身份，重复会让 React key 冲突。
func TestLogIDAllocationConcurrent(t *testing.T) {
	setupRecorderDB(t)
	ctx := context.Background()
	if err := InitLogRecorder(ctx); err != nil {
		t.Fatalf("InitLogRecorder: %v", err)
	}

	const n = 2000
	var wg sync.WaitGroup
	seen := make([]uint, n)
	for i := range n {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			id, err := allocLogID(ctx)
			if err != nil {
				t.Errorf("allocLogID: %v", err)
				return
			}
			seen[i] = id
		}(i)
	}
	wg.Wait()

	uniq := make(map[uint]struct{}, n)
	for _, id := range seen {
		uniq[id] = struct{}{}
	}
	if len(uniq) != n {
		t.Fatalf("分配出 %d 个 ID，只有 %d 个不重复", n, len(uniq))
	}
}

// FailLog 是"没进入转发"的失败路径：一次落库，只留结论、不写 IO。
func TestFailLogWritesErrorOnly(t *testing.T) {
	db := setupRecorderDB(t)
	ctx := context.Background()

	id, err := allocLogID(ctx)
	if err != nil {
		t.Fatalf("allocLogID: %v", err)
	}
	if err := FailLog(ctx, models.ChatLog{ID: id, Name: "m"}, "not found model m"); err != nil {
		t.Fatalf("FailLog: %v", err)
	}

	got, err := gorm.G[models.ChatLog](db).Where("id = ?", id).First(ctx)
	if err != nil {
		t.Fatalf("回查: %v", err)
	}
	if got.Status != consts.StatusError || got.Error != "not found model m" {
		t.Fatalf("失败行不对: status=%q error=%q", got.Status, got.Error)
	}
	if n, _ := gorm.G[models.ChatIO](db).Where("log_id = ?", id).Count(ctx, "id"); n != 0 {
		t.Errorf("失败路径不该写 IO，实得 %d 行", n)
	}
}

// 记录器关闭后不再接收新请求（进程退出流程）。
func TestBeginLogRejectedAfterShutdown(t *testing.T) {
	setupRecorderDB(t)
	ShutdownLogRecorder()
	defer resetRecorderForTest()

	if _, err := BeginLog(models.ChatLog{Name: "m"}); err != ErrRecorderClosed {
		t.Fatalf("关闭后 BeginLog err = %v, want ErrRecorderClosed", err)
	}
	if len(RunningLogs()) != 0 {
		t.Error("关闭后不应还有在途记录")
	}
}

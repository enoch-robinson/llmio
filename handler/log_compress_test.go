package handler

import (
	"database/sql"
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/atopos31/llmio/models"
	"github.com/atopos31/llmio/pkg/compress"
	"github.com/atopos31/llmio/service"
	"github.com/gin-gonic/gin"
	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
)

const compressionPath = "/api/logs/compression"

func setupCompressHandlerDB(t *testing.T) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "compress-handler.db")
	db, err := gorm.Open(sqlite.Open(path), &gorm.Config{})
	requireNoError(t, err)
	sqlDB, err := db.DB()
	requireNoError(t, err)
	prevDB, prevPath := models.DB, models.DBPath
	t.Cleanup(func() {
		// 两类任务都在响应前占位，退出后才能还原全局库和路径。
		awaitIdle(t, "迁移", service.CompressRunning)
		awaitIdle(t, "回收", service.ReclaimRunning)
		models.DB, models.DBPath = prevDB, prevPath
		flushAsyncLogs(t)
		requireNoError(t, sqlDB.Close())
	})
	requireNoError(t, db.AutoMigrate(&models.ChatIO{}, &models.Config{}, &models.Block{}, &models.BlockGroup{}))
	models.DB, models.DBPath = db, path
}

func awaitIdle(t *testing.T, task string, running func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for running() {
		if time.Now().After(deadline) {
			t.Fatalf("后台%s 5 秒还没退出", task)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func startMaintenance(t *testing.T, h gin.HandlerFunc, path, body string) map[string]any {
	t.Helper()
	var data map[string]any
	checkAPI(t, h, "POST", compressionPath+path, []byte(body), 200, &data)
	checkHandlerValue[any](t, "started", data["started"], true)
	return data
}

func rejectMaintenance(t *testing.T, h gin.HandlerFunc, path, body, reason string) {
	t.Helper()
	var data map[string]any
	msg := checkAPI(t, h, "POST", compressionPath+path, []byte(body), 400, &data)
	if !strings.Contains(msg, reason) || data["started"] != nil {
		t.Fatalf("%s 应拒绝并提示 %q，得到 %q %v", path, reason, msg, data)
	}
}

// 响应与占位之间的窗口可能只有微秒，单靠一次时序断言抓不住 handler 自起后台。
func TestLogCompressHandlersSpawnNoGoroutines(t *testing.T) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "log_compress.go", nil, 0)
	requireNoError(t, err)
	ast.Inspect(file, func(n ast.Node) bool {
		if stmt, ok := n.(*ast.GoStmt); ok {
			t.Errorf("%s：后台必须走 service.Start*，占位必须在响应写回之前完成", fset.Position(stmt.Pos()))
		}
		return true
	})
}

func TestRunCompression_RefusesWithoutBackup(t *testing.T) {
	for _, tc := range []struct {
		path, body, reason string
		handler            gin.HandlerFunc
	}{
		{"/run", `{}`, "备份", RunCompression},
		{"/run", "", "备份", RunCompression},
		{"/run", "{", "Invalid request", RunCompression},
		{"/reclaim", "{", "Invalid request", ReclaimStorage},
		{"/decompress", "", "Invalid request", RollbackCompression},
	} {
		t.Run(tc.path+tc.body, func(t *testing.T) {
			setupCompressHandlerDB(t)
			rejectMaintenance(t, tc.handler, tc.path, tc.body, tc.reason)
			checkHandlerValue(t, "迁移占位", service.CompressRunning(), false)
			checkHandlerValue(t, "回收占位", service.ReclaimRunning(), false)
		})
	}
}

const forceMigration = `{"acknowledge_no_backup":true}`

func TestRunCompression_RecordsForcedWhenAcknowledged(t *testing.T) {
	setupCompressHandlerDB(t)
	data := startMaintenance(t, RunCompression, "/run", forceMigration)
	checkHandlerValue[any](t, "full", data["full"], false)
	checkHandlerValue[any](t, "备份回执", data["backup"].(map[string]any)["source"], "forced")
	var row models.Config
	requireNoError(t, models.DB.Where("key = ?", models.KeyLogCompressBackup).First(&row).Error)
	var rec models.LogCompressBackup
	requireNoError(t, json.Unmarshal([]byte(row.Value), &rec))
	checkHandlerValue(t, "无备份存证", rec.Source, "forced")
}

func TestRunCompression_RescansFromZeroAfterDone(t *testing.T) {
	setupCompressHandlerDB(t)
	_, err := service.RunLogCompress(t.Context(), false)
	requireNoError(t, err)
	st, err := service.GetLogCompressState(t.Context())
	requireNoError(t, err)
	checkHandlerValue(t, "上次迁移", st.Status, "done")
	data := startMaintenance(t, RunCompression, "/run", forceMigration)
	checkHandlerValue[any](t, "完成后整表重扫", data["full"], true)
	awaitIdle(t, "迁移", service.CompressRunning)
}

func TestRunCompression_MissingFile(t *testing.T) {
	setupCompressHandlerDB(t)
	models.DBPath = filepath.Join(t.TempDir(), "missing.db")
	checkAPI(t, RunCompression, "POST", compressionPath+"/run", []byte(forceMigration), 500, nil)
	checkAPI(t, VacuumStorage, "POST", compressionPath+"/vacuum", nil, 500, nil)
}

func TestReclaimStorage_StartsAsynchronously(t *testing.T) {
	setupCompressHandlerDB(t)
	data := startMaintenance(t, ReclaimStorage, "/reclaim", "")
	checkHandlerValue[any](t, "continuous", data["continuous"], false)
}

func TestVacuumStorage_StartsAsynchronously(t *testing.T) {
	setupCompressHandlerDB(t)
	data := startMaintenance(t, VacuumStorage, "/vacuum", "")
	plan, ok := data["plan"].(map[string]any)
	if !ok {
		t.Fatalf("响应里没带预估数：%v", data)
	}
	for _, k := range []string{"file_size", "free_bytes", "need_bytes"} {
		if _, ok := plan[k]; !ok {
			t.Fatalf("预估数缺了 %s：%v", k, plan)
		}
	}
}

func TestHumanBytes(t *testing.T) {
	for _, tc := range []struct {
		n    int64
		want string
	}{
		{0, "0 B"},
		{512, "512 B"},
		{1024, "1.0 KB"},
		{1536, "1.5 KB"},
		{1 << 20, "1.0 MB"},
		{3 << 30, "3.0 GB"},
		{7<<30 + 500<<20, "7.5 GB"},
		{1 << 50, "1.0 PB"},
	} {
		if got := humanBytes(tc.n); got != tc.want {
			t.Errorf("humanBytes(%d) = %q，期望 %q", tc.n, got, tc.want)
		}
	}
}

func TestRollbackCompression_RequiresLiteralConfirm(t *testing.T) {
	setupCompressHandlerDB(t)
	for _, body := range []string{
		`{"full":true}`,
		`{"full":true,"confirm":"yes"}`,
		`{"full":true,"confirm":"decompress now"}`,
	} {
		rejectMaintenance(t, RollbackCompression, "/decompress", body, "confirm")
		checkHandlerValue(t, body, service.CompressRunning(), false)
	}
}

func TestRollbackCompression_RequiresFull(t *testing.T) {
	setupCompressHandlerDB(t)
	rejectMaintenance(t, RollbackCompression, "/decompress", `{"confirm":"decompress"}`, "full")
	checkHandlerValue(t, "拒绝部分回滚", service.CompressRunning(), false)
	holdExclusiveLock(t)
	const rollback = `{"confirm":"decompress","full":true}`
	startMaintenance(t, RollbackCompression, "/decompress", rollback)
	rejectMaintenance(t, RollbackCompression, "/decompress", rollback, "请先暂停")
	rejectMaintenance(t, RunCompression, "/run", "", "等它结束或先暂停")
}

func statusJSON(t *testing.T) map[string]any {
	t.Helper()
	var data map[string]any
	checkAPI(t, GetCompressionStatus, "GET", compressionPath, nil, 200, &data)
	if data["db"] == nil {
		t.Fatal("状态未返回库的现状")
	}
	return data
}

// EXCLUSIVE 才能挡住读；BEGIN 与 ROLLBACK 必须落在同一条连接上。
func holdExclusiveLock(t *testing.T) {
	t.Helper()
	db, err := sql.Open("sqlite", models.DBPath)
	requireNoError(t, err)
	t.Cleanup(func() { requireNoError(t, db.Close()) })
	db.SetMaxOpenConns(1)
	_, err = db.Exec(`PRAGMA busy_timeout = 5000`)
	requireNoError(t, err)
	_, err = db.Exec(`BEGIN EXCLUSIVE`)
	requireNoError(t, err)
	t.Cleanup(func() {
		_, err := db.Exec(`ROLLBACK`)
		requireNoError(t, err)
	})
}

func TestGetCompressionStatus_SurvivesAVacuumHoldingTheLock(t *testing.T) {
	setupCompressHandlerDB(t)
	seedRow(t, []byte(`{"a":1}`))
	first := statusJSON(t)
	firstRows := first["db"].(map[string]any)["rows"]
	holdExclusiveLock(t)
	_, err := service.StartVacuum(t.Context())
	requireNoError(t, err)
	checkHandlerValue(t, "同步占位", service.ReclaimingKind(), models.ReclaimKindVacuum)

	started := time.Now()
	second := statusJSON(t)
	if took := time.Since(started); took > time.Second {
		t.Fatalf("重整期间状态接口用了 %s，不应等待 busy_timeout", took)
	}
	checkHandlerValue[any](t, "reclaiming", second["reclaiming"], true)
	checkHandlerValue[any](t, "reclaiming_kind", second["reclaiming_kind"], models.ReclaimKindVacuum)
	db := second["db"].(map[string]any)
	checkHandlerValue[any](t, "stale", db["stale"], true)
	checkHandlerValue(t, "上次行数", db["rows"], firstRows)
	if second["policy"] == nil || second["reclaim"] == nil {
		t.Fatal("退路丢掉了策略或回执")
	}
	rejectMaintenance(t, StopReclaim, "/reclaim/stop", "", "重整不能中途停止")
	rejectMaintenance(t, ReclaimStorage, "/reclaim", "", "已有一轮回收")
	rejectMaintenance(t, VacuumStorage, "/vacuum", "", "已有维护任务")
}

func TestGetCompressionStatus_RejectsSnapshotFromAnotherDB(t *testing.T) {
	setupCompressHandlerDB(t)
	statusJSON(t)
	models.DBPath = filepath.Join(t.TempDir(), "other.db")
	c, _ := handlerContext(jsonRequest(t, "GET", compressionPath, nil))
	if serveCachedStatus(c) {
		t.Fatal("切换库后不能复用旧库快照")
	}
}

func TestGetCompressionStatus_ServesLastKnownWhenTheReadHitsBusy(t *testing.T) {
	setupCompressHandlerDB(t)
	statusJSON(t)
	holdExclusiveLock(t)
	second := statusJSON(t)
	checkHandlerValue[any](t, "running", second["running"], false)
	checkHandlerValue[any](t, "reclaiming", second["reclaiming"], false)
	checkHandlerValue[any](t, "stale", second["db"].(map[string]any)["stale"], true)
}

func TestGetCompressionStatus_ReportsBothCalibers(t *testing.T) {
	setupCompressHandlerDB(t)
	seedRow(t, []byte(`{"a":1}`))
	seedRow(t, frameBytes())
	data := statusJSON(t)
	db := data["db"].(map[string]any)
	checkHandlerValue[any](t, "rows", db["rows"], 2.0)
	checkHandlerValue[any](t, "pending_rows", db["pending_rows"], 1.0)
	checkHandlerValue[any](t, "framed_rows", db["framed_rows"], 1.0)
	checkHandlerValue[any](t, "备份", data["backup"].(map[string]any)["source"], "missing")
	checkHandlerValue[any](t, "running", data["running"], false)
}

// 裸 SQL 避免 BeforeCreate 改变预置的帧或明文形态。
func seedRow(t *testing.T, input []byte) {
	t.Helper()
	requireNoError(t, models.DB.Exec(
		`INSERT INTO chat_ios (input, created_at, updated_at) VALUES (?, datetime('now'), datetime('now'))`,
		models.BodyBytes(input)).Error)
}

func frameBytes() []byte {
	payload := []byte("0123456789abcdef")
	return compress.Marshal(compress.Frame{
		Codec:   compress.CodecRaw,
		Type:    compress.TypeRowFrame,
		RawLen:  uint32(len(payload)),
		Payload: payload,
	})
}

func TestVerifyBackup_JudgesStaleBySize(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "x.db.bak")
	requireNoError(t, os.WriteFile(path, make([]byte, 10), 0o644))
	checkHandlerValue(t, "比库小", service.VerifyBackup(path, 1024).Source, "stale")
	checkHandlerValue(t, "不小于库", service.VerifyBackup(path, 10).Source, "manual")
	checkHandlerValue(t, "不存在", service.VerifyBackup(filepath.Join(dir, "nope"), 10).Source, "missing")
}

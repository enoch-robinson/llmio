package service

import (
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/atopos31/llmio/internal/testdb"
	"github.com/atopos31/llmio/models"
)

func mustDBStats(t *testing.T) DBStats {
	t.Helper()
	stats := ReadDBStats(t.Context())
	if stats == nil {
		t.Fatal("未读到数据库统计")
	}
	return *stats
}

func ageDBStats(age time.Duration) {
	old := *dbStatsCache.Load()
	old.at = time.Now().Add(-age)
	dbStatsCache.Store(&old)
}

func TestDBStats_ReadsTheRealNumbersAndCaches(t *testing.T) {
	setupLogCompressTestDB(t)
	ctx := t.Context()
	seedPlaintextRows(t, ctx, [][]byte{[]byte("hello"), []byte("world")}, time.Hour)
	first := ReadDBStats(ctx)
	if first == nil || first.StatsAt == 0 || first.Stale || first.PageSize <= 0 || first.PageCount <= 0 {
		t.Fatalf("初始统计缺失或过期：%+v", first)
	}
	logEqual(t, "全部", first.Rows, 2)
	logEqual(t, "待迁移", first.PendingRows, 2)
	logEqual(t, "已压缩", first.FramedRows, 0)
	if first.DiskFree <= 0 || !enoughDisk(first.DiskFree, first.FileSize) {
		t.Fatalf("重整空间预检：可用 %d，库大小 %d", first.DiskFree, first.FileSize)
	}

	// 调用方修改返回值、数据库追加一行，都不应改变冷却期内的快照。
	want := *first
	first.Stale, first.Rows = true, 999
	seedPlaintextRows(t, ctx, [][]byte{[]byte("third")}, time.Hour)
	logEqual(t, "冷却期", mustDBStats(t), want)
	ageDBStats(dbStatsTTL + time.Second)
	logEqual(t, "过期后重读", mustDBStats(t).Rows, 3)
}

func TestDBStats_Unavailable(t *testing.T) {
	db := setupLogCompressTestDB(t)
	ctx := t.Context()
	seedPlaintextRows(t, ctx, [][]byte{[]byte("hello")}, time.Hour)
	want := mustDBStats(t)
	want.Stale = true
	testdb.Close(t, db)

	// 已有请求在测量和自己尝试测量失败时，都只允许回退到同库、未超龄的快照。
	for _, age := range []time.Duration{dbStatsTTL + time.Second, dbStatsMaxStale + time.Second} {
		ageDBStats(age)
		dbStatsMu.Lock()
		busy := ReadDBStats(ctx)
		dbStatsMu.Unlock()
		for _, got := range []*DBStats{busy, ReadDBStats(ctx)} {
			if age > dbStatsMaxStale {
				logEqual(t, "超龄", got, nil)
			} else if got == nil || *got != want {
				t.Fatalf("旧快照 = %+v，期望 %+v", got, want)
			}
		}
	}
	ageDBStats(0)
	models.DBPath += ".other"
	logEqual(t, "换库", ReadDBStats(ctx), nil)
	dbStatsCache.Store(nil)
	for range 2 {
		logEqual(t, "从未读到", ReadDBStats(ctx), nil)
	}
}

type codedErr int

func (e codedErr) Error() string { return fmt.Sprintf("sqlite error (code %d)", int(e)) }
func (e codedErr) Code() int     { return int(e) }

func TestDBStats_BusyErrorDetection(t *testing.T) {
	for _, err := range []error{
		codedErr(5), codedErr(6), fmt.Errorf("读库现状: %w", codedErr(5)),
		errors.New("database is locked (5) (SQLITE_BUSY)"),
	} {
		logEqual(t, err.Error(), IsBusyErr(err), true)
	}
	for _, err := range []error{codedErr(19), errors.New(`near "SELEC": syntax error`)} {
		logEqual(t, err.Error(), IsBusyErr(err), false)
	}
}

// 请求体已成帧、响应体仍为明文时，同一行要同时计入两种统计。
func TestDBStats_PendingSpansAllThreeColumns(t *testing.T) {
	ids := seedMigratedInputs(t, 8<<10, 8<<10)
	writeRawColumn(t, t.Context(), ids[0], "of_string", "响应体明文")
	writeRawColumn(t, t.Context(), ids[1], "of_string_array", `["分片"]`)
	got := mustDBStats(t)
	logEqual(t, "待迁移", got.PendingRows, 2)
	logEqual(t, "已压缩", got.FramedRows, 2)
	if got.FileSize <= 0 {
		t.Fatalf("库大小 = %d", got.FileSize)
	}
}

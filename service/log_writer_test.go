package service

import (
	"context"
	"errors"
	"fmt"
	"sync"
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

// 队列满时入队必须立刻返回，而不是等写入器腾位置。否则数据库卡住之后，
// 失败路径最终还是会被日志拖住——只是换成了等内存队列。
func TestLogWriterDropsInsteadOfBlockingWhenFull(t *testing.T) {
	w := newLogWriterWithCapacity(1)
	// 把 started 置真但不启协程：这个用例只验入队语义，不要让后台把队列抽空。
	w.mu.Lock()
	w.started = true
	w.mu.Unlock()

	if err := w.enqueue(context.Background(), pendingLog{log: models.ChatLog{ID: 1}}); err != nil {
		t.Fatalf("第一次入队: %v", err)
	}

	start := time.Now()
	err := w.enqueue(context.Background(), pendingLog{log: models.ChatLog{ID: 2}})
	if !errors.Is(err, ErrLogQueueFull) {
		t.Fatalf("队列满时应返回 ErrLogQueueFull，实得 %v", err)
	}
	if elapsed := time.Since(start); elapsed > 50*time.Millisecond {
		t.Fatalf("队列满时入队耗时 %s，应当立即返回", elapsed)
	}
	if got := w.dropped.Load(); got != 1 {
		t.Fatalf("dropped = %d, want 1", got)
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

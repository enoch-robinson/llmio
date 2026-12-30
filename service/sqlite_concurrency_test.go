package service

import (
	"fmt"
	"path/filepath"
	"sync"
	"testing"

	"github.com/atopos31/llmio/models"
	"github.com/atopos31/llmio/pkg/sqlitex"
)

func TestSQLiteMixedWrites(t *testing.T) {
	for _, mode := range []string{"delete", "wal"} {
		t.Run(mode, func(t *testing.T) {
			db, err := models.OpenSQLite(filepath.Join(t.TempDir(), "mixed.db"), mode == "wal")
			if err != nil {
				t.Fatal(err)
			}
			pool, err := db.DB()
			if err != nil {
				t.Fatal(err)
			}
			defer pool.Close()
			var actual string
			if err = pool.QueryRow("PRAGMA journal_mode").Scan(&actual); err != nil || mode != actual {
				t.Fatal(actual, err)
			}
			if err = db.AutoMigrate(&models.ChatLog{}, &models.Config{}); err != nil {
				t.Fatal(err)
			}
			ctx := t.Context()
			writer := newLogWriterWithCapacity(32)
			var group sync.WaitGroup
			const n = 128
			for i := range 4 {
				group.Go(func() {
					for j := range 8 {
						if err := db.WithContext(ctx).Create(&models.Config{Key: fmt.Sprintf("k%d/%d", i, j), Value: "ok"}).Error; err != nil {
							t.Error(err)
							return
						}
					}
				})
			}
			for i := range n {
				if err := writer.enqueue(ctx, pendingLog{db: db, log: models.ChatLog{ID: uint(i + 1), Usage: models.Usage{TotalTokens: int64(i + 1)}}}); err != nil {
					t.Fatal(err)
				}
			}
			group.Wait()
			if err := writer.shutdown(ctx); err != nil {
				t.Fatal(err)
			}
			var count, tokens, configs int
			if err := pool.QueryRow("SELECT COUNT(*),SUM(total_tokens),(SELECT COUNT(*) FROM configs) FROM chat_logs").Scan(&count, &tokens, &configs); err != nil {
				t.Fatal(err)
			}
			st := sqlitex.Stats(pool)
			if count != n || tokens != n*(n+1)/2 || configs != 32 || st.Active || st.Busy != 0 || writer.failed.Load() != 0 {
				t.Fatalf("logs=%d tokens=%d configs=%d stats=%+v", count, tokens, configs, st)
			}
		})
	}
}

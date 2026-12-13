package service

import (
	"fmt"
	"path/filepath"
	"sync"
	"testing"
	"time"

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
			if err = db.AutoMigrate(&models.ChatLog{}, &models.PrivacyEvent{}, &models.Config{}); err != nil {
				t.Fatal(err)
			}
			cutoff := time.Now().UTC().Add(-time.Hour)
			old := make([]models.PrivacyEvent, 514)
			for i := range old {
				old[i] = models.PrivacyEvent{Trace: fmt.Sprint("old", i), CreatedAt: cutoff.Add(-time.Second)}
			}
			old[513].CreatedAt = cutoff
			if err = db.CreateInBatches(old, 128).Error; err != nil {
				t.Fatal(err)
			}
			ctx := t.Context()
			lost := AuditLost()
			writer := newLogWriterWithCapacity(32)
			var group sync.WaitGroup
			group.Go(func() {
				if err := DeletePrivacyEvents(ctx, db, cutoff, false); err != nil {
					t.Error(err)
				}
			})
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
				if err := writer.enqueue(ctx, pendingLog{db: db, event: &models.PrivacyEvent{Trace: fmt.Sprint(i)}}); err != nil {
					t.Fatal(err)
				}
			}
			group.Wait()
			if err := writer.shutdown(ctx); err != nil {
				t.Fatal(err)
			}
			for _, inclusive := range []bool{false, true} {
				expected := n + 1
				if inclusive {
					if err := DeletePrivacyEvents(ctx, db, cutoff, true); err != nil {
						t.Fatal(err)
					}
					expected = n
				}
				var count, tokens, events, configs int
				if err := pool.QueryRow("SELECT COUNT(*),SUM(total_tokens),(SELECT COUNT(*) FROM privacy_events),(SELECT COUNT(*) FROM configs) FROM chat_logs").Scan(&count, &tokens, &events, &configs); err != nil {
					t.Fatal(err)
				}
				st := sqlitex.Stats(pool)
				if count != n || tokens != n*(n+1)/2 || events != expected || configs != 32 || st.Active || st.Busy != 0 || writer.failed.Load() != 0 || AuditLost() != lost {
					t.Fatalf("logs=%d tokens=%d audits=%d configs=%d stats=%+v", count, tokens, events, configs, st)
				}
				if inclusive {
					t.Logf("logs=%d tokens=%d audits=%d configs=%d stats=%+v", count, tokens, events, configs, st)
				}
			}
		})
	}
}

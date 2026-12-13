package sqlitex

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"runtime"
	"slices"
	"sync"
	"testing"
	"time"
)

func TestWriterAdmission(t *testing.T) {
	db := Open(filepath.Join(t.TempDir(), "writer.db") + "?_txlock=immediate")
	defer db.Close()
	holder, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Rollback()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		tx, err := db.BeginTx(ctx, nil)
		if tx != nil {
			tx.Rollback()
		}
		done <- err
	}()
	deadline := time.Now().Add(time.Second)
	for !Waiting(db) {
		if time.Now().After(deadline) {
			t.Fatal("waiter not queued")
		}
		runtime.Gosched()
	}
	// A read-only transaction must not wait behind the writer.
	readCtx, stop := context.WithTimeout(t.Context(), time.Second)
	defer stop()
	read, err := db.BeginTx(readCtx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	if err = read.Rollback(); err != nil {
		t.Fatal(err)
	}
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if err = holder.Commit(); err != nil {
		t.Fatal(err)
	}
	st := Stats(db)
	if st.Active || st.Canceled != 1 || st.Writes != 1 || st.Waiting != 0 {
		t.Fatalf("%+v", st)
	}
}

func TestWriterExternalBusy(t *testing.T) {
	db := Open(filepath.Join(t.TempDir(), "busy.db") + "?_txlock=immediate")
	defer db.Close()
	db.SetMaxOpenConns(2)
	lock, err := db.Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	if _, err = lock.ExecContext(t.Context(), "BEGIN IMMEDIATE"); err != nil {
		t.Fatal(err)
	}
	defer lock.ExecContext(context.Background(), "ROLLBACK")
	if _, err = db.BeginTx(t.Context(), nil); !isBusy(err) {
		t.Fatalf("expected busy: %v", err)
	}
	if st := Stats(db); st.Retries != 3 || st.Busy != 1 || st.Active {
		t.Fatalf("%+v", st)
	}
	var ms int
	if err = db.QueryRow("PRAGMA busy_timeout").Scan(&ms); err != nil || ms != 5000 {
		t.Fatalf("timeout=%d err=%v", ms, err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Millisecond)
	defer cancel()
	if _, err = db.BeginTx(ctx, nil); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
}

// BenchmarkWriterContention isolates admission cost from schema setup.
// Compare identical connection limits, SQL, journaling and commit guards.
func BenchmarkWriterContention(b *testing.B) {
	Register()
	for _, mode := range []string{"delete", "wal"} {
		for _, scheduled := range []bool{false, true} {
			name := "native"
			if scheduled {
				name = "scheduled"
			}
			b.Run(mode+"/"+name, func(b *testing.B) {
				dsn := filepath.Join(b.TempDir(), "contend.db") + "?_txlock=immediate"
				if mode == "wal" {
					dsn += "&_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)"
				}
				var pool *sql.DB
				if scheduled {
					pool = Open(dsn)
				} else {
					var err error
					pool, err = sql.Open(DriverName, dsn)
					if err != nil {
						b.Fatal(err)
					}
					pool.SetMaxOpenConns(32)
					pool.SetMaxIdleConns(8)
				}
				defer pool.Close()
				if _, err := pool.Exec("CREATE TABLE items (id INTEGER PRIMARY KEY, value BLOB)"); err != nil {
					b.Fatal(err)
				}
				ctx := b.Context()
				waits := make([]time.Duration, b.N)
				var group sync.WaitGroup
				b.ResetTimer()
				for worker := range 8 {
					group.Go(func() {
						for i := worker; i < b.N; i += 8 {
							start := time.Now()
							tx, err := pool.BeginTx(ctx, nil)
							if err != nil {
								b.Error(err)
								return
							}
							if _, err = tx.ExecContext(ctx, "INSERT INTO items VALUES (?,zeroblob(1024))", i); err != nil {
								tx.Rollback()
								b.Error(err)
								return
							}
							if err = tx.Commit(); err != nil {
								b.Error(err)
								return
							}
							waits[i] = time.Since(start)
						}
					})
				}
				group.Wait()
				b.StopTimer()
				var n int
				if err := pool.QueryRow("SELECT count(*) FROM items").Scan(&n); err != nil || n != b.N {
					b.Fatalf("rows=%d err=%v", n, err)
				}
				slices.Sort(waits)
				b.ReportMetric(float64(waits[(99*b.N-1)/100].Microseconds()), "p99-us")
			})
		}
	}
}

// Deterministic arrivals behind one pinned owner: a continuous stream
// of admin writes must not starve either background class.
func TestWriterFairness(t *testing.T) {
	db := Open(filepath.Join(t.TempDir(), "fair.db") + "?_txlock=immediate")
	defer db.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	first, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer first.Rollback()
	order := make(chan int, 10)
	var group sync.WaitGroup
	for i := range 10 {
		p := ctx
		if i == 0 {
			p = Maintenance(ctx)
		}
		if i == 1 || i == 2 {
			p = Logging(ctx)
		}
		group.Go(func() {
			tx, err := db.BeginTx(p, nil)
			if err != nil {
				t.Error(err)
				return
			}
			order <- i
			if err := tx.Rollback(); err != nil {
				t.Error(err)
			}
		})
		for Stats(db).Waiting < i+1 {
			if ctx.Err() != nil {
				t.Fatal(ctx.Err())
			}
			runtime.Gosched()
		}
	}
	if err := first.Rollback(); err != nil {
		t.Fatal(err)
	}
	group.Wait()
	close(order)
	got := make([]int, 0, 10)
	for i := range order {
		got = append(got, i)
	}
	if !slices.Equal(got, []int{3, 1, 4, 0, 5, 2, 6, 7, 8, 9}) {
		t.Fatal(got)
	}
}

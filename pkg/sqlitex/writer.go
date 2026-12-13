package sqlitex

import (
	"container/list"
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"slices"
	"strconv"
	"sync"
	"time"

	gsqlite "github.com/glebarez/go-sqlite"
)

// Open isolates admission and metrics per pool. Raw connections from other
// pools/processes are still subject to SQLite's own locking and busy_timeout.
func Open(dsn string) *sql.DB {
	d := &guardedDriver{base: &gsqlite.Driver{}, writes: new(scheduler)}
	pool := sql.OpenDB(&connector{d, dsn})
	// One driver waiter occupies one connection; bound both together.
	pool.SetMaxOpenConns(32)
	pool.SetMaxIdleConns(8)
	return pool
}

type connector struct {
	d   *guardedDriver
	dsn string
}

func (c *connector) Driver() driver.Driver { return c.d }
func (c *connector) Connect(ctx context.Context) (driver.Conn, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return c.d.Open(c.dsn)
}

type priority uint8
type priorityKey struct{}

const (
	interactive priority = iota
	logging
	maintenance
)

func Logging(ctx context.Context) context.Context {
	return context.WithValue(ctx, priorityKey{}, logging)
}
func Maintenance(ctx context.Context) context.Context {
	return context.WithValue(ctx, priorityKey{}, maintenance)
}

// FIFO within classes; every non-empty queue gets a turn within seven
// grants even when all three classes are continuously backlogged.
var turns = [...]priority{interactive, logging, interactive, maintenance, interactive, logging, interactive}

type scheduler struct {
	mu                             sync.Mutex
	active                         bool
	next                           int
	queues                         [3]list.List
	count, busy, canceled, retries uint64
	wait, held                     [512]int64
}
type WriteStats struct {
	Retries  uint64 `json:"retries"`
	Waiting  int    `json:"waiting"`
	Active   bool   `json:"active"`
	Writes   uint64 `json:"writes"`
	Busy     uint64 `json:"busy"`
	Canceled uint64 `json:"canceled"`
	Samples  int    `json:"samples"`
	WaitP99  int64  `json:"wait_p99_us"`
	HoldP50  int64  `json:"hold_p50_us"`
	HoldP95  int64  `json:"hold_p95_us"`
	HoldP99  int64  `json:"hold_p99_us"`
}

func Stats(pool *sql.DB) WriteStats {
	d, ok := pool.Driver().(*guardedDriver)
	if !ok || d.writes == nil {
		return WriteStats{}
	}
	s := d.writes
	s.mu.Lock()
	out := WriteStats{Retries: s.retries, Active: s.active, Writes: s.count, Busy: s.busy, Canceled: s.canceled, Samples: int(min(s.count, uint64(len(s.held))))}
	for i := range s.queues {
		out.Waiting += s.queues[i].Len()
	}
	waits, holds := s.wait, s.held
	s.mu.Unlock()
	if n := out.Samples; n > 0 {
		slices.Sort(waits[:n])
		slices.Sort(holds[:n])
		out.WaitP99 = waits[(99*n-1)/100]
		out.HoldP50 = holds[(50*n-1)/100]
		out.HoldP95 = holds[(95*n-1)/100]
		out.HoldP99 = holds[(99*n-1)/100]
	}
	return out
}

func (s *scheduler) acquire(ctx context.Context, ready chan struct{}) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	if !s.active {
		s.active = true
		s.mu.Unlock()
		return nil
	}
	p, _ := ctx.Value(priorityKey{}).(priority)
	q := &s.queues[p]
	el := q.PushBack(ready)
	s.mu.Unlock()
	select {
	case <-ready:
		if err := ctx.Err(); err != nil {
			s.mu.Lock()
			s.canceled++
			s.nextLocked()
			s.mu.Unlock()
			return err
		}
		return nil
	case <-ctx.Done():
	}
	s.mu.Lock()
	s.canceled++
	// Cancellation can race a handoff. Return the grant rather than
	// removing a waiter already popped by the previous owner.
	select {
	case <-ready:
		s.nextLocked()
	default:
		q.Remove(el)
	}
	s.mu.Unlock()
	return ctx.Err()
}

func (s *scheduler) nextLocked() {
	for range turns {
		q := &s.queues[turns[s.next]]
		s.next = (s.next + 1) % len(turns)
		if e := q.Front(); e != nil {
			q.Remove(e).(chan struct{}) <- struct{}{}
			return
		}
	}
	s.active = false
}

func (s *scheduler) finish(queued, started time.Time, err error) {
	now := time.Now()
	s.mu.Lock()
	if !started.IsZero() {
		i := s.count % uint64(len(s.held))
		s.wait[i] = started.Sub(queued).Microseconds()
		s.held[i] = now.Sub(started).Microseconds()
		s.count++
	}
	if isBusy(err) {
		s.busy++
	}
	s.nextLocked()
	s.mu.Unlock()
}

// The underlying driver runs BEGIN with context.Background. Slice SQLite's
// native wait for cancellable admin calls only, before any user SQL runs.
// Never replay transaction bodies or COMMIT.
func (c *guardedConn) beginInteractive(ctx context.Context, b driver.ConnBeginTx, opts driver.TxOptions) (tx driver.Tx, err error) {
	// Connection-local metadata never waits on a database lock. Avoid
	// spawning a SQLite interrupt goroutine for this single integer.
	rows, err := c.QueryContext(context.Background(), "PRAGMA busy_timeout", nil)
	if err != nil {
		return nil, err
	}
	var val [1]driver.Value
	err = rows.Next(val[:])
	closeErr := rows.Close()
	if err != nil || closeErr != nil {
		return nil, errors.Join(err, closeErr)
	}
	ms, ok := val[0].(int64)
	if !ok {
		return nil, errors.New("sqlite: invalid busy_timeout")
	}
	const slice = 20
	if ms <= slice {
		return b.BeginTx(ctx, opts)
	}
	bg := context.Background()
	if _, err = c.ExecContext(bg, "PRAGMA busy_timeout=20", nil); err != nil {
		return nil, err
	}
	defer func() {
		restoreSQL := "PRAGMA busy_timeout=5000"
		if ms != 5000 {
			restoreSQL = "PRAGMA busy_timeout=" + strconv.FormatInt(ms, 10)
		}
		if _, restore := c.ExecContext(bg, restoreSQL, nil); restore != nil {
			if tx != nil {
				_ = tx.Rollback()
			}
			tx, err = nil, driver.ErrBadConn
		}
	}()
	for attempt := 0; attempt < min(4, int(ms/slice)); attempt++ {
		if err = ctx.Err(); err != nil {
			return nil, err
		}
		if attempt > 0 {
			c.writes.mu.Lock()
			c.writes.retries++
			c.writes.mu.Unlock()
		}
		tx, err = b.BeginTx(ctx, opts)
		if !isBusy(err) {
			return tx, err
		}
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	return nil, err
}

func isBusy(err error) bool {
	var code interface{ Code() int }
	return err != nil && errors.As(err, &code) && (code.Code()&255 == 5 || code.Code()&255 == 6)
}

// Waiting avoids sorting the timing ring on the maintenance hot path.
func Waiting(pool *sql.DB) bool {
	d, ok := pool.Driver().(*guardedDriver)
	if !ok || d.writes == nil {
		return false
	}
	s := d.writes
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.queues[interactive].Len()+s.queues[logging].Len() > 0
}

// RunMaintenance serializes a non-transactional write such as VACUUM.
// Pin its connection before admission: waiting for a free connection while
// holding the grant would deadlock a saturated pool. fn must not begin a tx.
func RunMaintenance(ctx context.Context, pool *sql.DB, fn func() error) (err error) {
	d, ok := pool.Driver().(*guardedDriver)
	if !ok || d.writes == nil {
		return fn()
	}
	queued := time.Now()
	if err = d.writes.acquire(Maintenance(ctx), make(chan struct{}, 1)); err != nil {
		return err
	}
	started := time.Now()
	defer func() { d.writes.finish(queued, started, err) }()
	return fn()
}

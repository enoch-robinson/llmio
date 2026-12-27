package handler

import (
	"context"
	"io"
	"sync"
	"sync/atomic"

	"github.com/atopos31/llmio/privacy"
	"github.com/atopos31/llmio/service"
)

// Limit concurrent inspection/response working sets independently of the
// per-document caps. Account 0 shares a limit but never a mapping. Reservations
// never wait while holding memory; the last consumer releases the charge.
type privacyPool struct {
	mu                  sync.Mutex
	used, total, perKey int
	keys                map[uint]int
}

var protectedTraffic = privacyPool{total: 1 << 30, perKey: 256 << 20, keys: make(map[uint]int)}

type privacyLease struct {
	pool  *privacyPool
	key   uint
	size  int
	users atomic.Int32
}

func (p *privacyPool) acquire(key uint, size int) *privacyLease {
	l := &privacyLease{pool: p, key: key}
	if !l.grow(size) {
		return nil
	}
	l.users.Store(1)
	return l
}

// Only the forwarding goroutine grows a reservation, before handing it off.
func (l *privacyLease) grow(n int) bool {
	p := l.pool
	p.mu.Lock()
	defer p.mu.Unlock()
	if n < 0 || n > p.total-p.used || n > p.perKey-p.keys[l.key] {
		return false
	}
	p.used += n
	p.keys[l.key] += n
	l.size += n
	return true
}
func (l *privacyLease) release() {
	if l == nil || l.users.Add(-1) != 0 {
		return
	}
	p := l.pool
	p.mu.Lock()
	defer p.mu.Unlock()
	p.used -= l.size
	p.keys[l.key] -= l.size
	if p.keys[l.key] == 0 {
		delete(p.keys, l.key)
	}
}

// Charge space for input, a rewritten view, and a projection/bridge copy.
// The 64 KiB floor covers small responses without another lock.
func (a *inspection) dispatch(ctx context.Context, input int) (context.Context, error) {
	a.lease = protectedTraffic.acquire(a.plan.Key, 3*input+64<<10)
	if a.lease == nil {
		return nil, privacy.Unavailable
	}
	var err error
	ctx, a.cancel, err = service.DispatchContext(ctx, a.plan)
	return ctx, err
}

type protectedReader struct {
	io.Reader
	lease     *privacyLease
	remaining int
}

func (r *protectedReader) Read(b []byte) (int, error) {
	n, err := r.Reader.Read(b)
	r.remaining -= n
	if r.remaining < 0 {
		step := max(64<<10, -r.remaining)
		if !r.lease.grow(3 * step) {
			return 0, privacy.Unavailable
		}
		r.remaining += step
	}
	return n, err
}

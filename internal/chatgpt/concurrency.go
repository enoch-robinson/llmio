package chatgpt

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"time"
)

type ConcurrencySettings struct {
	Concurrency       int `json:"concurrency"`
	FastConcurrency   int `json:"fast_concurrency"`
	DeviceConcurrency int `json:"device_concurrency"`
	QueueSize         int `json:"queue_size"`
	QueueSeconds      int `json:"queue_seconds"`
}

func (s ConcurrencySettings) fastLimit() int {
	if s.Concurrency == 0 {
		return s.FastConcurrency
	}
	return min(s.Concurrency, cmp.Or(s.FastConcurrency, s.Concurrency))
}

func (m *Manager) UpdateConcurrency(ctx context.Context, authorizedAt time.Time, settings ConcurrencySettings) error {
	if min(settings.Concurrency, settings.FastConcurrency, settings.DeviceConcurrency) < 0 ||
		min(settings.QueueSize, settings.QueueSeconds) < 1 ||
		max(settings.Concurrency, settings.FastConcurrency, settings.DeviceConcurrency, settings.QueueSize, settings.QueueSeconds) > 1024 {
		return ErrInvalid
	}
	if err := m.beginMutation(ctx); err != nil {
		return err
	}
	defer m.endMutation()
	m.mu.Lock()
	defer m.mu.Unlock()
	a := m.data
	if !a.View.granted() || authorizedAt.IsZero() || !authorizedAt.Equal(a.View.AuthorizedAt) {
		return ErrUnavailable
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	a.View.ConcurrencySettings = settings
	if m.pendingWrite != writeClean || m.save(a) != nil {
		return errors.New("could not persist ChatGPT concurrency settings")
	}
	m.wakeNextLocked()
	return nil
}

func (m *Manager) hasCapacityLocked() bool {
	limit := m.data.View.ConcurrencySettings.Concurrency
	return limit == 0 || m.active < limit
}

func (m *Manager) wakeNextLocked() {
	if len(m.queue) > 0 && m.hasCapacityLocked() {
		select {
		case m.queue[0] <- struct{}{}:
		default:
		}
	}
}

func (m *Manager) waitLocked(ctx context.Context) error {
	cfg := m.data.View.ConcurrencySettings
	if len(m.queue) >= cfg.QueueSize {
		return ErrBusy
	}
	ready := make(chan struct{}, 1)
	m.queue = append(m.queue, ready)
	defer func() {
		i := slices.Index(m.queue, ready)
		m.queue = slices.Delete(m.queue, i, i+1)
	}()
	wait, cancel := context.WithTimeout(ctx, time.Duration(cfg.QueueSeconds)*time.Second)
	defer cancel()
	for {
		m.mu.Unlock()
		select {
		case <-ready:
		case <-wait.Done():
		}
		m.mu.Lock()
		if err := ctx.Err(); err != nil {
			return admissionDenied{err}
		}
		if wait.Err() != nil {
			return ErrBusy
		}
		if m.hasCapacityLocked() {
			return nil
		}
	}
}

func (t boundTransport) reserve(ctx context.Context) error {
	m := t.manager
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := t.checkLocked(); err != nil {
		return admissionDenied{err}
	}
	cfg := m.data.View.ConcurrencySettings
	if limit := cfg.fastLimit(); t.fast && limit > 0 && m.fastActive >= limit {
		return admissionDenied{ErrFastBusy}
	}
	if cfg.Concurrency > 0 && (len(m.queue) > 0 || !m.hasCapacityLocked()) {
		defer m.wakeNextLocked()
		if err := m.waitLocked(ctx); err != nil {
			return err
		}
		if err := t.checkLocked(); err != nil {
			return admissionDenied{err}
		}
		cfg = m.data.View.ConcurrencySettings
		if limit := cfg.fastLimit(); t.fast && limit > 0 && m.fastActive >= limit {
			return ErrFastBusy
		}
	}
	if cfg.DeviceConcurrency > 0 && m.devices[t.DeviceID] >= cfg.DeviceConcurrency {
		return ErrBusy
	}
	if t.fast {
		m.fastActive++
	}
	m.active++
	m.devices[t.DeviceID]++
	return nil
}

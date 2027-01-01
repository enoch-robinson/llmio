package chatgpt

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"
)

func setConcurrency(t *testing.T, m *Manager, cfg ConcurrencySettings) {
	t.Helper()
	checkErr(t, m.UpdateConcurrency(t.Context(), m.Status().AuthorizedAt, cfg))
}

func TestConcurrencySettingsPersistence(t *testing.T) {
	m := responseManager(t)
	cfg := m.Status().ConcurrencySettings
	if cfg != (ConcurrencySettings{QueueSize: 20, QueueSeconds: 60}) {
		t.Fatalf("unexpected defaults: %+v", cfg)
	}
	cfg.Concurrency, cfg.FastConcurrency, cfg.DeviceConcurrency = 2, 3, 1
	cfg.QueueSize, cfg.QueueSeconds = 5, 12
	setConcurrency(t, m, cfg)
	fresh, err := Open(m.db, true)
	checkErr(t, err)
	s := fresh.Status()
	if s.ConcurrencySettings != cfg || s.FastConcurrency != 2 || s.Concurrency != 2 || s.DeviceConcurrency != 1 || s.QueueSize != 5 || s.QueueSeconds != 12 {
		t.Fatalf("settings did not survive restart: %+v, effective Fast %d", s.ConcurrencySettings, s.FastConcurrency)
	}
	cfg.Concurrency = 0
	setConcurrency(t, fresh, cfg)
	s = fresh.Status()
	if s.ConcurrencySettings != cfg || s.FastConcurrency != 3 || s.QueueSize != 0 || s.QueueSeconds != 0 {
		t.Fatal("removing total lost the independent limits or enabled the queue")
	}
	stale := m.Status()
	if err := m.UpdateConcurrency(t.Context(), stale.AuthorizedAt, cfg); err == nil || m.Status().ConcurrencySettings != stale.ConcurrencySettings {
		t.Fatal("failed write changed live settings")
	}
}

func TestConcurrencyInvalidUpdate(t *testing.T) {
	m := responseManager(t)
	s := m.Status()
	cfg := s.ConcurrencySettings
	cfg.DeviceConcurrency = -1
	if err := m.UpdateConcurrency(t.Context(), s.AuthorizedAt, cfg); err == nil {
		t.Fatal("negative limit accepted")
	}
	cfg.DeviceConcurrency = 1
	m.pendingWrite = retryProtection
	if err := m.UpdateConcurrency(t.Context(), s.AuthorizedAt, cfg); err == nil || m.pendingWrite != retryProtection || m.Status().ConcurrencySettings != s.ConcurrencySettings {
		t.Fatal("pending account protection overwritten")
	}
}

func TestConcurrencyLiveUpdate(t *testing.T) {
	for _, action := range []string{"disable", "raise", "release", "cancel"} {
		t.Run(action, func(t *testing.T) {
			m := responseManager(t)
			http.DefaultTransport = mockHTTP(quotaTestResponse("", make(http.Header)))
			tr := bindTest(t, m, 1)
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			active, err := tr.RoundTrip(responseRequest(ctx, "{}"))
			checkErr(t, err)
			defer active.Body.Close()
			cfg := ConcurrencySettings{Concurrency: 1, QueueSize: 1, QueueSeconds: 10}
			setConcurrency(t, m, cfg)
			queuedCtx, cancelQueued := context.WithCancel(ctx)
			defer cancelQueued()
			done := make(chan error, 1)
			go func() {
				res, err := tr.RoundTrip(responseRequest(queuedCtx, "{}"))
				if err == nil {
					res.Body.Close()
				}
				done <- err
			}()
			for m.Status().Queued != 1 {
				select {
				case err := <-done:
					t.Fatalf("request did not queue: %v", err)
				case <-ctx.Done():
					t.Fatal("request never queued")
				case <-time.After(time.Millisecond):
				}
			}
			if _, err := tr.RoundTrip(responseRequest(ctx, "{}")); !errors.Is(err, ErrBusy) {
				t.Fatalf("full queue: %v", err)
			}
			wantActive := 1
			var wantErr error
			switch action {
			case "cancel":
				cancelQueued()
				wantErr = context.Canceled
			case "release":
				active.Body.Close()
				wantActive = 0
			case "disable", "raise":
				cfg.Concurrency = 0
				if action == "raise" {
					cfg.Concurrency = 2
				}
				setConcurrency(t, m, cfg)
			}
			if err := <-done; !errors.Is(err, wantErr) {
				t.Fatalf("queued request: got %v, want %v", err, wantErr)
			}
			if s := m.Status(); s.Queued != 0 || s.Active != wantActive {
				t.Fatalf("queued=%d active=%d", s.Queued, s.Active)
			}
			active.Body.Close()
			if m.Status().Active != 0 {
				t.Fatal("in-flight request not released")
			}
		})
	}
}

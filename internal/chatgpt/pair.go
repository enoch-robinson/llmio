package chatgpt

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/atopos31/llmio/internal/siwc"
)

type pair struct {
	until     time.Time
	code      string
	attempt   *siwc.Attempt
	stopLocal func()
}

// The callback listener belongs only to this attempt. Closing the listener
// stops new connections without interrupting an already accepted callback.
func (m *Manager) clearPairLocked() {
	if m.pending != nil && m.pending.stopLocal != nil {
		m.pending.stopLocal()
	}
	m.pending = nil
}

func (m *Manager) Pair() string {
	code, _ := m.PairWithExpiry()
	return code
}

// PairWithExpiry returns the deadline of this exact pairing attempt.
func (m *Manager) PairWithExpiry() (string, time.Time) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.clearPairLocked()
	m.pending = &pair{until: time.Now().Add(5 * time.Minute), code: rand.Text()}
	return m.pending.code, m.pending.until
}

func (m *Manager) Cancel() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.clearPairLocked()
}

func (m *Manager) matches(code string) bool {
	return code != "" && m.pending != nil && time.Now().Before(m.pending.until) && subtle.ConstantTimeCompare([]byte(code), []byte(m.pending.code)) == 1
}

func (m *Manager) Start(code string, port uint16) (string, string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.matches(code) || port < 1024 || m.pending.attempt != nil {
		return "", "", ErrUnavailable
	}
	return m.startLocked(port)
}

func (m *Manager) StartLocal(port uint16, stop func()) (string, string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.clearPairLocked()
	m.pending = &pair{until: time.Now().Add(5 * time.Minute), stopLocal: stop}
	u, secret, err := m.startLocked(port)
	if err != nil {
		m.clearPairLocked()
	}
	return u, secret, err
}

func (m *Manager) startLocked(port uint16) (string, string, error) {
	var previous *siwc.Credentials
	if m.data.View.Connected {
		// Never expose a retained ID token in a browser URL or helper output.
		c := m.data.Credentials
		c.IDToken = ""
		c.Email = ""
		previous = &c
	}
	a, err := siwc.Begin(m.data.Host, fmt.Sprintf("http://127.0.0.1:%d/auth/callback", port), previous)
	if err != nil {
		return "", "", ErrUnavailable
	}
	m.pending.attempt = a
	m.pending.code = rand.Text()
	return a.URL(), m.pending.code, nil
}

func (m *Manager) Complete(ctx context.Context, secret, query string) error {
	q, err := url.ParseQuery(query)
	if err != nil {
		return ErrUnavailable
	}
	m.mu.Lock()
	if !m.matches(secret) || m.pending.attempt == nil {
		m.mu.Unlock()
		return ErrUnavailable
	}
	p := m.pending
	p.code = ""
	m.mu.Unlock()
	c, err := p.attempt.Exchange(ctx, q)
	if err != nil {
		m.mu.Lock()
		if m.pending == p {
			m.clearPairLocked()
		}
		m.mu.Unlock()
		return ErrUnavailable
	}
	saved := false
	defer func() {
		if !saved {
			_ = siwc.Revoke(context.WithoutCancel(ctx), c)
		}
	}()
	if err = m.beginMutation(ctx); err != nil {
		m.mu.Lock()
		if m.pending == p {
			m.clearPairLocked()
		}
		m.mu.Unlock()
		return err
	}
	defer m.endMutation()
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.pending != p {
		return ErrUnavailable
	}
	m.clearPairLocked()
	if time.Now().After(p.until) {
		return ErrUnavailable
	}
	a := m.data
	if a.View.Connected && (c.Subject != a.Credentials.Subject || c.ClientID != a.Credentials.ClientID) {
		return ErrUnavailable
	}
	id, err := m.provider()
	if err != nil {
		return ErrUnavailable
	}
	a.Credentials = c
	a.View = Status{ProviderID: id, Connected: true, Enabled: true, Status: "connected", ExpiresAt: c.ExpiresAt, Events: a.View.Events}
	a.View.AuthorizedAt = time.Now().UTC()
	if user, domain, ok := strings.Cut(c.Email, "@"); ok && user != "" {
		a.View.Email = string([]rune(user)[0]) + "***@" + domain
	}
	a.note("authorized")
	a.Synced = time.Time{}
	a.SyncFailed = false
	a.Restricted = false
	a.Exhausted, a.Temporary, a.Rejected = false, false, false
	err = m.save(a)
	saved = err == nil
	if saved {
		m.refreshAfter, m.refreshDelay = time.Time{}, 0
	}
	return err
}

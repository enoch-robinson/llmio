package chatgpt

import (
	"math"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/atopos31/llmio/internal/planbridge"
)

const (
	quotaSourceHeader   = "header"
	quotaSourceSSE      = "sse"
	quotaDiagnosticsTTL = 5 * time.Minute
	quotaNoResetTTL     = 15 * time.Minute
	maxQuotaWindows     = 8
)

// QuotaWindow is one observed upstream subscription rate-limit window.
type QuotaWindow struct {
	Minutes     int64      `json:"minutes"`
	UsedPercent float64    `json:"used_percent"`
	ResetAt     *time.Time `json:"reset_at,omitempty"`
	ObservedAt  time.Time  `json:"observed_at"`
	Source      string     `json:"source"`
}

// QuotaDiagnostics contains counts only; it never holds raw upstream data.
type QuotaDiagnostics struct {
	ExpiresAt  time.Time `json:"expires_at"`
	Responses  int64     `json:"responses"`
	Events     int64     `json:"events"`
	HeaderHits int64     `json:"header_hits"`
	SSEHits    int64     `json:"sse_hits"`
}

// QuotaSnapshot is the in-memory quota view for one authorized session.
type QuotaSnapshot struct {
	Windows     []QuotaWindow     `json:"windows"`
	Diagnostics *QuotaDiagnostics `json:"diagnostics,omitempty"`
}

type quotaInput struct {
	minutes     int64
	usedPercent float64
	resetAt     *time.Time
}

type quotaCache struct {
	grant   time.Time
	windows map[int64]QuotaWindow
}

func (c *quotaCache) clear() {
	c.grant = time.Time{}
	c.windows = nil
}

func (c *quotaCache) prune(now time.Time) {
	for minutes, w := range c.windows {
		if w.ResetAt != nil {
			if !w.ResetAt.After(now) {
				delete(c.windows, minutes)
			}
			continue
		}
		if !now.Before(w.ObservedAt.Add(quotaNoResetTTL)) {
			delete(c.windows, minutes)
		}
	}
}

func (c *quotaCache) apply(grant time.Time, inputs []quotaInput, source string, now time.Time) {
	if !c.grant.Equal(grant) || c.windows == nil {
		c.grant = grant
		c.windows = make(map[int64]QuotaWindow)
	}
	c.prune(now)
	for _, in := range inputs {
		if in.minutes <= 0 || in.usedPercent < 0 || in.usedPercent > 100 || math.IsNaN(in.usedPercent) || math.IsInf(in.usedPercent, 0) {
			continue
		}
		if in.resetAt != nil && !in.resetAt.After(now) {
			continue
		}
		next := QuotaWindow{
			Minutes:     in.minutes,
			UsedPercent: in.usedPercent,
			ResetAt:     cloneTime(in.resetAt),
			ObservedAt:  now,
			Source:      source,
		}
		if old, ok := c.windows[in.minutes]; ok {
			merged, ok := mergeQuotaWindow(old, next, now)
			if !ok {
				continue
			}
			next = merged
		}
		c.windows[in.minutes] = next
	}
	c.evict()
}

func mergeQuotaWindow(old, next QuotaWindow, now time.Time) (QuotaWindow, bool) {
	if old.ResetAt != nil && next.ResetAt == nil {
		// A missing reset must never erase an explicit reset. Keep the reset
		// and accept only non-decreasing usage for that known window.
		if next.UsedPercent < old.UsedPercent {
			return old, false
		}
		next.ResetAt = cloneTime(old.ResetAt)
		if !next.ResetAt.After(now) {
			return old, false
		}
		return next, true
	}
	if old.ResetAt != nil && next.ResetAt != nil {
		if next.ResetAt.Before(*old.ResetAt) {
			return old, false
		}
		if next.ResetAt.After(*old.ResetAt) {
			return next, true
		}
		// Same reset window: stale concurrent observations with lower usage
		// must not replace a newer/higher value.
		if next.UsedPercent < old.UsedPercent {
			return old, false
		}
		return next, true
	}
	if next.ResetAt != nil {
		return next, true
	}
	if next.ObservedAt.Before(old.ObservedAt) {
		return old, false
	}
	return next, true
}

func (c *quotaCache) evict() {
	for len(c.windows) > maxQuotaWindows {
		var oldestMinutes int64
		var oldestTime time.Time
		found := false
		for minutes, w := range c.windows {
			if !found || w.ObservedAt.Before(oldestTime) ||
				(w.ObservedAt.Equal(oldestTime) && minutes < oldestMinutes) {
				found = true
				oldestMinutes = minutes
				oldestTime = w.ObservedAt
			}
		}
		if !found {
			return
		}
		delete(c.windows, oldestMinutes)
	}
}

func cloneTime(t *time.Time) *time.Time {
	if t == nil {
		return nil
	}
	v := t.UTC()
	return &v
}

type quotaDiagnosticsState struct {
	grant      time.Time
	enabled    bool
	expiresAt  time.Time
	responses  int64
	events     int64
	headerHits int64
	sseHits    int64
}

func (d *quotaDiagnosticsState) clear() {
	*d = quotaDiagnosticsState{}
}

func (d *quotaDiagnosticsState) active(grant time.Time, now time.Time) bool {
	if !d.enabled {
		return false
	}
	if !now.Before(d.expiresAt) || !d.grant.Equal(grant) {
		d.clear()
		return false
	}
	return true
}

// Caller holds quotaMu.
func (m *Manager) quotaGrantLocked(authorizedAt time.Time) bool {
	return m != nil && !authorizedAt.IsZero() && m.quotaGrant.Equal(authorizedAt)
}

func (m *Manager) observeResponse(authorizedAt time.Time, header http.Header) {
	if m == nil || authorizedAt.IsZero() {
		return
	}
	windows := parseQuotaHeaders(header)
	m.quotaMu.Lock()
	defer m.quotaMu.Unlock()
	if !m.quotaGrantLocked(authorizedAt) {
		return
	}
	now := time.Now().UTC()
	if m.diagnostics.active(authorizedAt, now) {
		m.diagnostics.responses++
		if len(windows) > 0 {
			m.diagnostics.headerHits++
		}
		m.diagnosticsOn.Store(true)
	} else if m.diagnosticsOn.Load() {
		m.diagnosticsOn.Store(false)
	}
	if len(windows) > 0 {
		m.quota.apply(authorizedAt, windows, quotaSourceHeader, now)
	}
}

func (m *Manager) observeSSEEvent(authorizedAt time.Time) {
	if m == nil || authorizedAt.IsZero() || !m.diagnosticsOn.Load() {
		return
	}
	m.quotaMu.Lock()
	defer m.quotaMu.Unlock()
	if !m.quotaGrantLocked(authorizedAt) {
		return
	}
	now := time.Now().UTC()
	if m.diagnostics.active(authorizedAt, now) {
		m.diagnostics.events++
	} else {
		m.diagnosticsOn.Store(false)
	}
}

func (m *Manager) observeSSEQuota(authorizedAt time.Time, windows []planbridge.QuotaWindow) {
	if m == nil || authorizedAt.IsZero() || len(windows) == 0 {
		return
	}
	inputs := make([]quotaInput, 0, len(windows))
	for _, w := range windows {
		inputs = append(inputs, quotaInput{minutes: w.Minutes, usedPercent: w.UsedPercent, resetAt: w.ResetAt})
	}
	m.quotaMu.Lock()
	defer m.quotaMu.Unlock()
	if !m.quotaGrantLocked(authorizedAt) {
		return
	}
	now := time.Now().UTC()
	if m.diagnostics.active(authorizedAt, now) {
		m.diagnostics.sseHits++
		m.diagnosticsOn.Store(true)
	} else if m.diagnosticsOn.Load() {
		m.diagnosticsOn.Store(false)
	}
	m.quota.apply(authorizedAt, inputs, quotaSourceSSE, now)
}

// CurrentQuota reads the grant and its snapshot together, in save's lock order.
func (m *Manager) CurrentQuota() (*time.Time, QuotaSnapshot) {
	if m == nil {
		return nil, QuotaSnapshot{Windows: []QuotaWindow{}}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	view := m.data.View
	if !view.Connected || view.AuthorizedAt.IsZero() {
		return nil, QuotaSnapshot{Windows: []QuotaWindow{}}
	}
	return new(view.AuthorizedAt), m.Quota(view.AuthorizedAt)
}

// Quota returns the memory-only quota snapshot for the given authorization
// session. Mismatched or zero sessions always receive an empty window array.
func (m *Manager) Quota(authorizedAt time.Time) QuotaSnapshot {
	snap := QuotaSnapshot{Windows: []QuotaWindow{}}
	if m == nil || authorizedAt.IsZero() {
		return snap
	}
	m.quotaMu.Lock()
	defer m.quotaMu.Unlock()
	if !m.quotaGrantLocked(authorizedAt) {
		return snap
	}
	now := time.Now().UTC()
	if !m.quota.grant.Equal(authorizedAt) {
		m.quota.clear()
	} else if len(m.quota.windows) > 0 {
		m.quota.prune(now)
		windows := make([]QuotaWindow, 0, len(m.quota.windows))
		for _, w := range m.quota.windows {
			w.ResetAt = cloneTime(w.ResetAt)
			windows = append(windows, w)
		}
		sort.Slice(windows, func(i, j int) bool { return windows[i].Minutes < windows[j].Minutes })
		snap.Windows = windows
	}
	if m.diagnostics.active(authorizedAt, now) {
		snap.Diagnostics = &QuotaDiagnostics{
			ExpiresAt:  m.diagnostics.expiresAt,
			Responses:  m.diagnostics.responses,
			Events:     m.diagnostics.events,
			HeaderHits: m.diagnostics.headerHits,
			SSEHits:    m.diagnostics.sseHits,
		}
		m.diagnosticsOn.Store(true)
	} else if m.diagnosticsOn.Load() {
		m.diagnosticsOn.Store(false)
	}
	return snap
}

// SetDiagnostics enables or disables the 5-minute count-only diagnostic window
// for the current authorization session. It returns false for stale sessions.
func (m *Manager) SetDiagnostics(authorizedAt time.Time, enabled bool) bool {
	if m == nil || authorizedAt.IsZero() {
		return false
	}
	m.quotaMu.Lock()
	defer m.quotaMu.Unlock()
	if !m.quotaGrantLocked(authorizedAt) {
		return false
	}
	now := time.Now().UTC()
	if m.diagnostics.enabled && !now.Before(m.diagnostics.expiresAt) {
		m.diagnostics.clear()
		m.diagnosticsOn.Store(false)
	}
	if !enabled {
		m.diagnostics.clear()
		m.diagnosticsOn.Store(false)
		return true
	}
	if !m.diagnostics.enabled || !m.diagnostics.grant.Equal(authorizedAt) {
		m.diagnostics = quotaDiagnosticsState{
			grant:     authorizedAt,
			enabled:   true,
			expiresAt: now.Add(quotaDiagnosticsTTL),
		}
	}
	m.diagnosticsOn.Store(true)
	return true
}

func parseQuotaHeaders(header http.Header) []quotaInput {
	if len(header) == 0 {
		return nil
	}
	out := make([]quotaInput, 0, 2)
	for _, name := range []string{"primary", "secondary"} {
		if w, ok := parseQuotaHeaderWindow(header, name); ok {
			out = append(out, w)
		}
	}
	return out
}

func parseQuotaHeaderWindow(header http.Header, name string) (quotaInput, bool) {
	usedText, present, ok := headerField(header, "x-codex-"+name+"-used-percent")
	if !present || !ok {
		return quotaInput{}, false
	}
	used, ok := parseQuotaDecimal(usedText)
	if !ok || used < 0 || used > 100 {
		return quotaInput{}, false
	}
	minutesText, present, ok := headerField(header, "x-codex-"+name+"-window-minutes")
	if !present || !ok {
		return quotaInput{}, false
	}
	minutes, ok := parseQuotaPositiveInt(minutesText)
	if !ok {
		return quotaInput{}, false
	}
	var resetAt *time.Time
	if resetText, present, ok := headerField(header, "x-codex-"+name+"-reset-at"); present {
		if !ok {
			return quotaInput{}, false
		}
		t, ok := planbridge.ParseQuotaResetAt(resetText)
		if !ok {
			return quotaInput{}, false
		}
		resetAt = &t
	}
	return quotaInput{minutes: minutes, usedPercent: used, resetAt: resetAt}, true
}

func headerField(header http.Header, name string) (string, bool, bool) {
	var vals []string
	for k, v := range header {
		if strings.EqualFold(k, name) {
			vals = append(vals, v...)
		}
	}
	if len(vals) == 0 {
		return "", false, false
	}
	if len(vals) != 1 {
		return "", true, false
	}
	value := strings.TrimSpace(vals[0])
	if value == "" {
		return "", true, false
	}
	return value, true, true
}

func parseQuotaDecimal(s string) (float64, bool) {
	if s == "" {
		return 0, false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c < '0' || c > '9') && c != '.' && c != 'e' && c != 'E' && c != '+' && c != '-' {
			return 0, false
		}
	}
	f, err := strconv.ParseFloat(s, 64)
	if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
		return 0, false
	}
	return f, true
}

func parseQuotaPositiveInt(s string) (int64, bool) {
	if s == "" {
		return 0, false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return 0, false
		}
	}
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil || n <= 0 {
		return 0, false
	}
	return n, true
}

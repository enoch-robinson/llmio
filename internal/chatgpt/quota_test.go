package chatgpt

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/atopos31/llmio/internal/planbridge"
	"github.com/atopos31/llmio/internal/siwc"
)

func quotaSSE(name, data string) string {
	if name == "" {
		return "data: " + data + "\n\n"
	}
	return "event: " + name + "\ndata: " + data + "\n\n"
}

func quotaTestResponse(body string, header http.Header) func(*http.Request) (*http.Response, error) {
	return func(r *http.Request) (*http.Response, error) {
		if header == nil {
			header = make(http.Header)
		}
		return &http.Response{Request: r, StatusCode: 200, Header: header, Body: io.NopCloser(strings.NewReader(body))}, nil
	}
}

func quotaWindowByMinutes(t *testing.T, snap QuotaSnapshot, minutes int64) QuotaWindow {
	t.Helper()
	for _, w := range snap.Windows {
		if w.Minutes == minutes {
			return w
		}
	}
	t.Fatalf("window %d missing from %+v", minutes, snap.Windows)
	return QuotaWindow{}
}

func TestQuotaIgnoresFailedAttempts(t *testing.T) {
	for _, code := range []int{401, 403, 429, 500} {
		t.Run(strconv.Itoa(code), func(t *testing.T) {
			m := testManager(t)
			connect(t, m)
			auth := m.Status().AuthorizedAt
			header := http.Header{"X-Codex-Primary-Used-Percent": {"15"}, "X-Codex-Primary-Window-Minutes": {"300"}}
			m.observeResponse(auth, header)
			m.SetDiagnostics(auth, true)
			m.refresh = func(_ context.Context, c siwc.Credentials) (siwc.Credentials, error) {
				c.AccessToken = "rotated"
				c.ExpiresAt = time.Now().Add(time.Hour)
				return c, nil
			}
			old := http.DefaultTransport
			t.Cleanup(func() { http.DefaultTransport = old })
			http.DefaultTransport = mockHTTP(func(r *http.Request) (*http.Response, error) {
				if r.Header.Get("Authorization") == "Bearer rotated" {
					return quotaTestResponse("", nil)(r)
				}
				header.Set("X-Codex-Primary-Used-Percent", "100")
				return &http.Response{StatusCode: code, Header: header, Body: http.NoBody}, nil
			})
			req, _ := http.NewRequestWithContext(t.Context(), "POST", Base+"/responses", strings.NewReader(`{}`))
			res, err := bindTest(t, m, 1).RoundTrip(req)
			if res != nil {
				res.Body.Close()
			}
			if (err == nil) != (code == 401) {
				t.Fatalf("unexpected retry result: %v", err)
			}
			snap := m.Quota(auth)
			var want int64
			if code == 401 {
				want = 1 // only the successful retry
			}
			if quotaWindowByMinutes(t, snap, 300).UsedPercent != 15 || snap.Diagnostics == nil ||
				snap.Diagnostics.Responses != want || snap.Diagnostics.HeaderHits != 0 {
				t.Fatalf("windows=%+v diagnostics=%+v", snap.Windows, snap.Diagnostics)
			}
		})
	}
}

func TestQuotaHeadersValidationAndIsolation(t *testing.T) {
	m := testManager(t)
	connect(t, m)
	auth := m.Status().AuthorizedAt
	before := time.Now().Add(-time.Second)
	reset1 := time.Now().Add(time.Hour).UTC().Truncate(time.Second)
	reset2 := reset1.Add(2 * time.Hour)

	header := make(http.Header)
	header.Set("x-codex-primary-used-percent", "0")
	header.Set("x-codex-primary-window-minutes", "300")
	header.Set("x-codex-primary-reset-at", strconv.FormatInt(reset1.Unix(), 10))
	header.Set("X-Codex-Secondary-Used-Percent", "36.2")
	header.Set("X-Codex-Secondary-Window-Minutes", "10080")
	header.Set("X-Codex-Secondary-Reset-At", reset2.Format(time.RFC3339))
	header.Set("X-RateLimit-Remaining", "0")
	header.Set("Retry-After", "60")
	m.observeResponse(auth, header)
	snap := m.Quota(auth)
	if len(snap.Windows) != 2 || snap.Windows[0].Minutes != 300 || snap.Windows[1].Minutes != 10080 {
		t.Fatalf("windows = %+v", snap.Windows)
	}
	w := snap.Windows[0]
	if w.UsedPercent != 0 || w.ResetAt == nil || w.ResetAt.Unix() != reset1.Unix() || w.Source != "header" ||
		w.ObservedAt.Before(before) || w.ObservedAt.After(time.Now().Add(time.Second)) {
		t.Fatalf("primary window = %+v", w)
	}
	w = snap.Windows[1]
	if w.UsedPercent != 36.2 || w.ResetAt == nil || !w.ResetAt.Equal(reset2) || w.Source != "header" {
		t.Fatalf("secondary window = %+v", w)
	}
	raw, _ := json.Marshal(snap)
	if !strings.Contains(string(raw), `"windows":[`) || strings.Contains(string(raw), `"diagnostics"`) {
		t.Fatalf("snapshot JSON = %s", raw)
	}

	for name, wrong := range map[string]time.Time{
		"other": auth.Add(time.Second),
		"zero":  {},
	} {
		got := m.Quota(wrong)
		if got.Windows == nil || len(got.Windows) != 0 || got.Diagnostics != nil {
			t.Fatalf("%s session snapshot = %+v", name, got)
		}
		encoded, _ := json.Marshal(got)
		if !strings.Contains(string(encoded), `"windows":[]`) {
			t.Fatalf("%s empty windows encoded as %s", name, encoded)
		}
	}

	invalid := map[string]http.Header{
		"negative":         {"X-Codex-Primary-Used-Percent": {"-1"}, "X-Codex-Primary-Window-Minutes": {"60"}},
		"over_100":         {"X-Codex-Primary-Used-Percent": {"101"}, "X-Codex-Primary-Window-Minutes": {"60"}},
		"nan":              {"X-Codex-Primary-Used-Percent": {"NaN"}, "X-Codex-Primary-Window-Minutes": {"60"}},
		"percent_sign":     {"X-Codex-Primary-Used-Percent": {"5%"}, "X-Codex-Primary-Window-Minutes": {"60"}},
		"missing_minutes":  {"X-Codex-Primary-Used-Percent": {"5"}},
		"zero_minutes":     {"X-Codex-Primary-Used-Percent": {"5"}, "X-Codex-Primary-Window-Minutes": {"0"}},
		"fraction_minutes": {"X-Codex-Primary-Used-Percent": {"5"}, "X-Codex-Primary-Window-Minutes": {"1.5"}},
		"bad_reset":        {"X-Codex-Primary-Used-Percent": {"5"}, "X-Codex-Primary-Window-Minutes": {"60"}, "X-Codex-Primary-Reset-At": {"soon"}},
		"zero_reset":       {"X-Codex-Primary-Used-Percent": {"5"}, "X-Codex-Primary-Window-Minutes": {"60"}, "X-Codex-Primary-Reset-At": {"0"}},
		"duplicate":        {"X-Codex-Primary-Used-Percent": {"5", "6"}, "X-Codex-Primary-Window-Minutes": {"60"}},
		"past_reset":       {"X-Codex-Primary-Used-Percent": {"5"}, "X-Codex-Primary-Window-Minutes": {"60"}, "X-Codex-Primary-Reset-At": {strconv.FormatInt(time.Now().Add(-time.Hour).Unix(), 10)}},
	}
	for name, h := range invalid {
		m.observeResponse(auth, h)
		if got := m.Quota(auth); len(got.Windows) != 2 {
			t.Fatalf("%s changed windows: %+v", name, got.Windows)
		}
	}

	// A replacement grant clears both quota and diagnostics.
	m.mu.Lock()
	a := m.data
	a.View.AuthorizedAt = time.Now().UTC().Add(time.Minute)
	err := m.save(a)
	m.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	if got := m.Quota(auth); len(got.Windows) != 0 {
		t.Fatalf("old grant retained windows: %+v", got.Windows)
	}
	// Observations carried by requests from the replaced grant are rejected.
	nextAuth := a.View.AuthorizedAt
	oldHeader := http.Header{"X-Codex-Primary-Used-Percent": {"77"}, "X-Codex-Primary-Window-Minutes": {"60"}}
	m.observeResponse(auth, oldHeader)
	if got := m.Quota(nextAuth); len(got.Windows) != 0 {
		t.Fatalf("stale grant observation leaked: %+v", got.Windows)
	}
	m.observeResponse(nextAuth, oldHeader)
	if got := quotaWindowByMinutes(t, m.Quota(nextAuth), 60); got.UsedPercent != 77 {
		t.Fatalf("new grant observation missing: %+v", got)
	}
}

func TestQuotaSSEAllModesAndPrivacy(t *testing.T) {
	const secret = "SSE_QUOTA_SECRET"
	const quotaData = `{"type":"codex.rate_limits","secret":"` + secret + `","rate_limits":{"primary":{"used_percent":0,"window_minutes":300,"reset_at":4102444800},"secondary":{"used_percent":25,"window_minutes":10080}}}`
	created := quotaSSE("response.created", `{"type":"response.created","response":{"id":"resp_q","created_at":1700000000,"status":"in_progress","model":"m","output":[]}}`)
	completed := quotaSSE("response.completed", `{"type":"response.completed","response":{"id":"resp_q","created_at":1700000000,"status":"completed","model":"m","output":[],"usage":{"input_tokens":1,"output_tokens":2,"total_tokens":3}}}`)
	body := created + quotaSSE("codex.rate_limits", quotaData) + completed

	for _, tc := range []struct {
		name   string
		chat   bool
		stream bool
	}{
		{"responses_stream", false, true},
		{"responses_nonstream", false, false},
		{"chat_stream", true, true},
		{"chat_nonstream", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := testManager(t)
			connect(t, m)
			old := http.DefaultTransport
			t.Cleanup(func() { http.DefaultTransport = old })
			http.DefaultTransport = mockHTTP(quotaTestResponse(body, nil))
			s := m.Status()
			tr, err := m.Bind(s.ProviderID, 1, "visible", tc.chat, tc.stream)
			if err != nil {
				t.Fatal(err)
			}
			req, _ := http.NewRequestWithContext(t.Context(), "POST", Base+"/responses", strings.NewReader(`{"model":"visible"}`))
			res, err := tr.RoundTrip(req)
			if err != nil {
				t.Fatal(err)
			}
			out, err := io.ReadAll(res.Body)
			res.Body.Close()
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(out), secret) || strings.Contains(string(out), "codex.rate_limits") || strings.Contains(string(out), "used_percent") {
				t.Fatalf("quota leaked to device: %s", out)
			}
			snap := m.Quota(s.AuthorizedAt)
			if len(snap.Windows) != 2 {
				t.Fatalf("windows = %+v", snap.Windows)
			}
			for _, w := range snap.Windows {
				if w.Source != "sse" {
					t.Fatalf("source = %+v", w)
				}
			}
			primary := quotaWindowByMinutes(t, snap, 300)
			secondary := quotaWindowByMinutes(t, snap, 10080)
			if primary.UsedPercent != 0 || primary.ResetAt == nil || primary.ResetAt.Unix() != 4102444800 {
				t.Fatalf("primary = %+v", primary)
			}
			if secondary.UsedPercent != 25 || secondary.ResetAt != nil {
				t.Fatalf("secondary = %+v", secondary)
			}
		})
	}
}

func TestQuotaDiagnosticsAndPrivacy(t *testing.T) {
	m := testManager(t)
	connect(t, m)
	auth := m.Status().AuthorizedAt

	if snap := m.Quota(auth); snap.Diagnostics != nil {
		t.Fatalf("diagnostics enabled by default: %+v", snap.Diagnostics)
	}
	if m.SetDiagnostics(time.Time{}, true) || m.SetDiagnostics(auth.Add(time.Hour), true) {
		t.Fatal("stale diagnostics session accepted")
	}
	m.observeResponse(auth, http.Header{"X-Codex-Primary-Used-Percent": {"5"}, "X-Codex-Primary-Window-Minutes": {"60"}})
	if snap := m.Quota(auth); snap.Diagnostics != nil {
		t.Fatalf("diagnostics recorded while disabled: %+v", snap.Diagnostics)
	}

	before := time.Now().UTC()
	if !m.SetDiagnostics(auth, true) {
		t.Fatal("enable diagnostics failed")
	}
	snap := m.Quota(auth)
	if snap.Diagnostics == nil {
		t.Fatal("diagnostics missing")
	}
	if snap.Diagnostics.Responses != 0 || snap.Diagnostics.Events != 0 || snap.Diagnostics.HeaderHits != 0 || snap.Diagnostics.SSEHits != 0 {
		t.Fatalf("initial diagnostics = %+v", snap.Diagnostics)
	}
	if snap.Diagnostics.ExpiresAt.Before(before.Add(4*time.Minute+55*time.Second)) || snap.Diagnostics.ExpiresAt.After(time.Now().Add(5*time.Minute+time.Second)) {
		t.Fatalf("expires_at = %v", snap.Diagnostics.ExpiresAt)
	}

	const secret = "HEADER_AND_SSE_SECRET"
	const quotaData = `{"type":"codex.rate_limits","secret":"` + secret + `","rate_limits":{"secondary":{"used_percent":20,"window_minutes":10080}}}`
	body := quotaSSE("response.created", `{"type":"response.created","response":{"id":"r","status":"in_progress","output":[]}}`) +
		quotaSSE("codex.rate_limits", quotaData) +
		quotaSSE("response.completed", `{"type":"response.completed","response":{"id":"r","status":"completed","output":[],"usage":{"input_tokens":1,"output_tokens":1}}}`)
	header := http.Header{
		"X-Codex-Primary-Used-Percent":   {"10"},
		"X-Codex-Primary-Window-Minutes": {"300"},
		"X-Secret":                       {secret},
	}
	old := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = old })
	http.DefaultTransport = mockHTTP(quotaTestResponse(body, header))
	s := m.Status()
	tr, err := m.Bind(s.ProviderID, 1, "visible", false, true)
	if err != nil {
		t.Fatal(err)
	}
	req, _ := http.NewRequestWithContext(t.Context(), "POST", Base+"/responses", strings.NewReader(`{"model":"visible"}`))
	res, err := tr.RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}
	out, _ := io.ReadAll(res.Body)
	res.Body.Close()
	if strings.Contains(string(out), secret) {
		t.Fatalf("device output leaked secret: %s", out)
	}
	snap = m.Quota(auth)
	if snap.Diagnostics == nil {
		t.Fatal("diagnostics disappeared")
	}
	if snap.Diagnostics.Responses != 1 || snap.Diagnostics.Events != 3 || snap.Diagnostics.HeaderHits != 1 || snap.Diagnostics.SSEHits != 1 {
		t.Fatalf("diagnostics = %+v", snap.Diagnostics)
	}
	encoded, _ := json.Marshal(snap)
	if strings.Contains(string(encoded), secret) {
		t.Fatalf("snapshot leaked raw data: %s", encoded)
	}
	if !strings.Contains(string(encoded), `"expires_at":"`) || !strings.Contains(string(encoded), `"header_hits":1`) {
		t.Fatalf("snapshot JSON = %s", encoded)
	}

	if !m.SetDiagnostics(auth, false) {
		t.Fatal("disable diagnostics failed")
	}
	if snap := m.Quota(auth); snap.Diagnostics != nil {
		t.Fatalf("diagnostics persisted after disable: %+v", snap.Diagnostics)
	}
	m.observeResponse(auth, http.Header{"X-Codex-Primary-Used-Percent": {"6"}, "X-Codex-Primary-Window-Minutes": {"120"}})
	if snap := m.Quota(auth); snap.Diagnostics != nil {
		t.Fatalf("diagnostics restarted while disabled: %+v", snap.Diagnostics)
	}

	if !m.SetDiagnostics(auth, true) {
		t.Fatal("re-enable diagnostics failed")
	}
	m.quotaMu.Lock()
	m.diagnostics.expiresAt = time.Now().Add(-time.Second)
	m.quotaMu.Unlock()
	if snap := m.Quota(auth); snap.Diagnostics != nil {
		t.Fatalf("expired diagnostics still visible: %+v", snap.Diagnostics)
	}
	m.observeSSEEvent(auth)
	if snap := m.Quota(auth); snap.Diagnostics != nil {
		t.Fatalf("expired diagnostics recorded events: %+v", snap.Diagnostics)
	}
	if !m.SetDiagnostics(auth, true) {
		t.Fatal("restart diagnostics failed")
	}
	if snap := m.Quota(auth); snap.Diagnostics == nil || snap.Diagnostics.Events != 0 || snap.Diagnostics.Responses != 0 {
		t.Fatalf("diagnostics restart did not reset counts: %+v", snap.Diagnostics)
	}
}

func TestQuotaCacheBoundsResetAndOutOfOrder(t *testing.T) {
	m := testManager(t)
	connect(t, m)
	auth := m.Status().AuthorizedAt
	observe := func(minutes int64, used float64, reset *time.Time) {
		h := make(http.Header)
		h.Set("X-Codex-Primary-Used-Percent", strconv.FormatFloat(used, 'f', -1, 64))
		h.Set("X-Codex-Primary-Window-Minutes", strconv.FormatInt(minutes, 10))
		if reset != nil {
			h.Set("X-Codex-Primary-Reset-At", reset.UTC().Format(time.RFC3339))
		}
		m.observeResponse(auth, h)
	}

	reset1 := time.Now().Add(2 * time.Hour).UTC().Truncate(time.Second)
	observe(300, 10, &reset1)
	observe(300, 20, nil)
	w := quotaWindowByMinutes(t, m.Quota(auth), 300)
	if w.UsedPercent != 20 || w.ResetAt == nil || !w.ResetAt.Equal(reset1) {
		t.Fatalf("missing reset erased explicit reset: %+v", w)
	}
	observe(300, 15, nil)
	w = quotaWindowByMinutes(t, m.Quota(auth), 300)
	if w.UsedPercent != 20 || w.ResetAt == nil || !w.ResetAt.Equal(reset1) {
		t.Fatalf("late missing-reset low value replaced window: %+v", w)
	}
	observe(300, 25, &reset1)
	observe(300, 12, &reset1)
	w = quotaWindowByMinutes(t, m.Quota(auth), 300)
	if w.UsedPercent != 25 {
		t.Fatalf("same-reset stale low value overwrote: %+v", w)
	}
	reset2 := reset1.Add(time.Hour)
	observe(300, 1, &reset2)
	w = quotaWindowByMinutes(t, m.Quota(auth), 300)
	if w.UsedPercent != 1 || w.ResetAt == nil || !w.ResetAt.Equal(reset2) {
		t.Fatalf("new reset was not accepted: %+v", w)
	}
	observe(300, 80, &reset1)
	w = quotaWindowByMinutes(t, m.Quota(auth), 300)
	if w.UsedPercent != 1 || !w.ResetAt.Equal(reset2) {
		t.Fatalf("older reset overwrote newer reset: %+v", w)
	}

	// Reset expiry removes the cached window.
	observe(60, 10, &reset1)
	m.quotaMu.Lock()
	entry := m.quota.windows[60]
	entry.ResetAt = new(time.Now().Add(-time.Second).UTC())
	m.quota.windows[60] = entry
	m.quotaMu.Unlock()
	if snap := m.Quota(auth); hasQuotaMinutes(snap, 60) {
		t.Fatalf("expired reset window retained: %+v", snap.Windows)
	}

	// No-reset windows are short-lived snapshots.
	observe(120, 10, nil)
	m.quotaMu.Lock()
	entry = m.quota.windows[120]
	entry.ObservedAt = time.Now().Add(-16 * time.Minute).UTC()
	m.quota.windows[120] = entry
	m.quotaMu.Unlock()
	if snap := m.Quota(auth); hasQuotaMinutes(snap, 120) {
		t.Fatalf("old no-reset window retained: %+v", snap.Windows)
	}
	observe(121, 10, nil)
	m.quotaMu.Lock()
	entry = m.quota.windows[121]
	entry.ObservedAt = time.Now().Add(-14 * time.Minute).UTC()
	m.quota.windows[121] = entry
	m.quotaMu.Unlock()
	if snap := m.Quota(auth); !hasQuotaMinutes(snap, 121) {
		t.Fatalf("fresh no-reset window pruned: %+v", snap.Windows)
	}

	// The cache map is bounded and evicts the oldest observations.
	for i := 0; i < 24; i++ {
		time.Sleep(time.Microsecond)
		observe(600+int64(i), float64(i), nil)
	}
	snap := m.Quota(auth)
	if len(snap.Windows) > maxQuotaWindows {
		t.Fatalf("unbounded cache: %d windows", len(snap.Windows))
	}
	if !hasQuotaMinutes(snap, 623) {
		t.Fatalf("latest window evicted: %+v", snap.Windows)
	}
}

func hasQuotaMinutes(snap QuotaSnapshot, minutes int64) bool {
	for _, w := range snap.Windows {
		if w.Minutes == minutes {
			return true
		}
	}
	return false
}

func TestQuotaObservationDoesNotWaitForAccountMutex(t *testing.T) {
	m := testManager(t)
	connect(t, m)
	auth := m.Status().AuthorizedAt
	if !m.SetDiagnostics(auth, true) {
		t.Fatal("enable diagnostics failed")
	}
	header := http.Header{"X-Codex-Primary-Used-Percent": {"12"}, "X-Codex-Primary-Window-Minutes": {"300"}}

	// Hold the account lock as a long SQLite save would.
	m.mu.Lock()
	done := make(chan struct{})
	go func() {
		defer close(done)
		m.observeResponse(auth, header)
		m.observeSSEEvent(auth)
		m.observeSSEQuota(auth, []planbridge.QuotaWindow{{Minutes: 10080, UsedPercent: 9}})
		snap := m.Quota(auth)
		if len(snap.Windows) != 2 || snap.Diagnostics == nil ||
			snap.Diagnostics.Responses != 1 || snap.Diagnostics.Events != 1 || snap.Diagnostics.SSEHits != 1 {
			t.Errorf("snapshot while account lock held = %+v", snap)
		}
	}()
	select {
	case <-done:
	case <-time.After(time.Second):
		m.mu.Unlock()
		t.Fatal("quota observation waited for account mutex")
	}
	m.mu.Unlock()
}

func TestQuotaObservationConcurrentWithGrantSwitch(t *testing.T) {
	m := testManager(t)
	connect(t, m)
	auth := m.Status().AuthorizedAt
	m.SetDiagnostics(auth, true)
	header := http.Header{"X-Codex-Primary-Used-Percent": {"15"}, "X-Codex-Primary-Window-Minutes": {"300"}}
	stop := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			select {
			case <-stop:
				return
			default:
				m.observeResponse(auth, header)
				m.observeSSEEvent(auth)
				m.observeSSEQuota(auth, []planbridge.QuotaWindow{{Minutes: 10080, UsedPercent: 1}})
				at, snapshot := m.CurrentQuota()
				if at == nil || (!at.Equal(auth) && (len(snapshot.Windows) != 0 || snapshot.Diagnostics != nil)) {
					t.Errorf("inconsistent grant %v with snapshot %+v", at, snapshot)
					return
				}
			}
		}
	}()
	for i := 0; i < 20; i++ {
		m.mu.Lock()
		a := m.data
		a.View.AuthorizedAt = time.Now().UTC().Add(time.Duration(i+1) * time.Second)
		err := m.save(a)
		m.mu.Unlock()
		if err != nil {
			close(stop)
			<-done
			t.Fatal(err)
		}
	}
	close(stop)
	<-done
	// After the final grant switch, the old session has neither windows nor diagnostics.
	finalAuth := m.Status().AuthorizedAt
	if got := m.Quota(auth); len(got.Windows) != 0 || got.Diagnostics != nil {
		t.Fatalf("old grant retained state: %+v", got)
	}
	if got := m.Quota(finalAuth); len(got.Windows) != 0 || got.Diagnostics != nil {
		t.Fatalf("new grant inherited old observations: %+v", got)
	}
	m.observeResponse(finalAuth, header)
	if got := quotaWindowByMinutes(t, m.Quota(finalAuth), 300); got.UsedPercent != 15 {
		t.Fatalf("new grant observation = %+v", got)
	}
}

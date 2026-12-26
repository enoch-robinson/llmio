package chatgpt

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/atopos31/llmio/internal/planbridge"
	"github.com/atopos31/llmio/internal/siwc"
)

func mockFailure(t *testing.T, status int, code string) {
	t.Helper()
	old := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = old })
	http.DefaultTransport = mockHTTP(func(r *http.Request) (*http.Response, error) {
		body := `{"error":{"code":"` + code + `","message":"PRIVATE","param":"max_output_tokens"}}`
		if status == 200 {
			body = quotaSSE("response.failed", `{"type":"response.failed","response":{"status":"failed","error":{"code":"`+code+`","message":"PRIVATE"}}}`)
		}
		return &http.Response{StatusCode: status, Header: http.Header{"X-Request-Id": {"req_0123456789abcdef0123456789abcdef"}}, Body: io.NopCloser(strings.NewReader(body))}, nil
	})
}

func requestFailure(t *testing.T, m *Manager) error {
	t.Helper()
	req, _ := http.NewRequestWithContext(t.Context(), "POST", Base+"/responses", strings.NewReader("{}"))
	res, err := bindTest(t, m, 1).RoundTrip(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	out, err := io.ReadAll(res.Body)
	if strings.Contains(string(out), "PRIVATE") {
		t.Error("unfiltered stream")
	}
	return err
}

func TestCanFailoverBeforeSubscriptionOutput(t *testing.T) {
	const rejected = `{"error":{"code":"server_error"}}`
	for _, tc := range []struct {
		name, body string
		status     int
		want       bool
	}{
		{"unavailable", rejected, 503, true},
		{"message list", `{"error":{"message":["Unrecognized request argument supplied: top_k","fix it"]}}`, 503, true},
		{"nested usage", `{"error":{"message":[{"usage":{}}]}}`, 503, false},
		{"limited", "", 429, true},
		{"empty server error", "", 503, false},
		{"gateway timeout", rejected, 504, false},
		{"validation", rejected, 400, false},
		{"output", `{"output":["partial"],"error":{"code":"server_error"}}`, 503, false},
		{"usage", `{"error":{"code":"server_error"},"usage":{}}`, 429, false},
		{"duplicate", `{"error":{},"error":{}}`, 503, false},
		{"sse", "data: " + rejected + "\n\n", 503, false},
		{"truncated", rejected + strings.Repeat(" ", 16<<10), 503, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := testManager(t)
			connect(t, m)
			old := http.DefaultTransport
			t.Cleanup(func() { http.DefaultTransport = old })
			http.DefaultTransport = mockHTTP(func(*http.Request) (*http.Response, error) {
				return &http.Response{StatusCode: tc.status, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(tc.body))}, nil
			})
			err := requestFailure(t, m)
			if err == nil || CanFailover(err) != tc.want {
				t.Fatalf("unexpected failover decision: %v", err)
			}
		})
	}
}

func TestSubscriptionTimeoutBeforeTokenDispatch(t *testing.T) {
	m := testManager(t)
	connect(t, m)
	if err := m.beginMutation(t.Context()); err != nil {
		t.Fatal(err)
	}
	defer m.endMutation()
	old := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = old })
	http.DefaultTransport = mockHTTP(func(*http.Request) (*http.Response, error) {
		t.Fatal("unexpected POST while waiting for token")
		return nil, ErrResponse
	})
	tr := bindTest(t, m, 1)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Millisecond)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, "POST", Base+"/responses", strings.NewReader("{}"))
	if _, err := tr.RoundTrip(req); !AdmissionDenied(err) || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("waiting for token: %v", err)
	}
}

func TestSubscriptionRefreshBackoffBeforeDispatch(t *testing.T) {
	m := testManager(t)
	connect(t, m)
	m.mu.Lock()
	m.refreshAfter = time.Now().Add(time.Minute)
	m.data.Credentials.ExpiresAt = time.Now()
	m.mu.Unlock()
	if err := requestFailure(t, m); !errors.Is(err, ErrUnavailable) || !AdmissionDenied(err) {
		t.Fatalf("pre-dispatch refresh backoff: %v", err)
	}
}

func TestSubscriptionConnectionFailureReplay(t *testing.T) {
	m := testManager(t)
	connect(t, m)
	old := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = old })
	for _, op := range []string{"dial", "read", "write"} {
		http.DefaultTransport = mockHTTP(func(*http.Request) (*http.Response, error) {
			return nil, &net.OpError{Op: op, Err: io.ErrUnexpectedEOF}
		})
		err := requestFailure(t, m)
		if !errors.Is(err, ErrUnavailable) || CanFailover(err) != (op == "dial") {
			t.Errorf("unexpected failover for %s: %v", op, err)
		}
	}
}

func TestUpstreamFailureState(t *testing.T) {
	for _, tc := range []struct {
		status int
		code   string
		want   string
	}{
		{429, "usage_limit_exceeded", "exhausted"},
		{429, "subscription_sharing_usage_limit_exceeded", "exhausted"},
		{503, "subscription_sharing_usage_unavailable", "temporary"},
		{503, "subscription_sharing_user_unavailable", "temporary"},
		{403, "subscription_sharing_invalid_user", "reauthorize"},
		{400, "subscription_sharing_unsupported_capability", "connected"},
		{200, "usage_limit_exceeded", "exhausted"},
		{503, "usage_unavailable", "temporary"},
		{200, "user_unavailable", "temporary"},
		{200, "rate_limit_exceeded", "limited"},
		{200, "subscription_sharing_user_not_eligible", "restricted"},
		{200, "invalid_authentication", "reauthorize"},
		{400, "PRIVATE", "connected"},
	} {
		t.Run(tc.code, func(t *testing.T) {
			m := testManager(t)
			connect(t, m)
			mockFailure(t, tc.status, tc.code)
			err := requestFailure(t, m)
			s := m.Status()
			if s.Status != tc.want || (tc.status != 200 && err == nil) {
				t.Fatalf("status=%s err=%v", s.Status, err)
			}
			data, _ := json.Marshal(s.Events)
			if strings.Contains(string(data), "PRIVATE") || !strings.Contains(string(data), "req_0123456789abcdef0123456789abcdef") ||
				(tc.status != 200 && !strings.Contains(string(data), "max_output_tokens")) {
				t.Fatal("diagnostic missing or leaked")
			}
			if tc.want == "temporary" && (!s.RetryAt.After(time.Now()) || time.Until(s.RetryAt) > 15*time.Minute) {
				t.Fatal("missing bounded backoff")
			}
			if tc.want == "exhausted" {
				next, err := Open(m.db, true)
				if err != nil || next.Status().Status != "exhausted" || next.syncCatalog(t.Context(), false) == nil {
					t.Fatal("automatic recheck or restart cleared exhaustion")
				}
				http.DefaultTransport = mockHTTP(quotaTestResponse(`{"models":[]}`, nil))
				if next.Sync(t.Context()) != nil || next.Status().Status != "connected" {
					t.Fatal("manual recheck did not recover")
				}
			}
		})
	}
}

func TestSubscriptionAmbiguous401RefreshesOnNextRequest(t *testing.T) {
	m := testManager(t)
	connect(t, m)
	old := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = old })
	calls, refreshes := 0, 0
	m.refresh = func(_ context.Context, c siwc.Credentials) (siwc.Credentials, error) {
		refreshes++
		c.AccessToken = "rotated-access"
		return c, nil
	}
	http.DefaultTransport = mockHTTP(func(r *http.Request) (*http.Response, error) {
		calls++
		if calls == 1 {
			return &http.Response{StatusCode: 401, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(`{"error":{"code":"invalid_token"},"usage":{}}`))}, nil
		}
		if r.Header.Get("Authorization") != "Bearer rotated-access" {
			t.Error("reused rejected token")
		}
		return quotaTestResponse(quotaSSE("", `{"type":"response.completed","response":{"status":"completed","output":[]}}`), nil)(r)
	})
	if err := requestFailure(t, m); !errors.Is(err, ErrUnavailable) || CanFailover(err) || calls != 1 || refreshes != 0 {
		t.Fatalf("ambiguous 401: calls=%d refreshes=%d err=%v", calls, refreshes, err)
	}
	if err := requestFailure(t, m); err != nil || calls != 2 || refreshes != 1 {
		t.Fatalf("new request: calls=%d refreshes=%d err=%v", calls, refreshes, err)
	}
}

func TestRejectedTokenNotReused(t *testing.T) {
	m := testManager(t)
	connect(t, m)
	mockFailure(t, 401, "invalid_authentication")
	m.refresh = func(context.Context, siwc.Credentials) (siwc.Credentials, error) {
		return siwc.Credentials{}, ErrUnavailable
	}
	if requestFailure(t, m) == nil {
		t.Fatal("401 succeeded")
	}
	if _, err := m.token(t.Context(), m.Status().ProviderID, "", false); err == nil {
		t.Fatal("reused rejected access token during refresh backoff")
	}
}

func TestDirectRejectedTokenBackoff(t *testing.T) {
	m := testManager(t)
	connect(t, m)
	m.refresh = func(context.Context, siwc.Credentials) (siwc.Credentials, error) {
		return siwc.Credentials{}, ErrUnavailable
	}
	id := m.Status().ProviderID
	if _, err := m.token(t.Context(), id, m.data.Credentials.AccessToken, false); err == nil {
		t.Fatal("unexpected rotation")
	}
	if _, err := m.token(t.Context(), id, "", false); err == nil {
		t.Fatal("ordinary token lookup bypassed rejection")
	}
}

func TestRotationReturningRejectedToken(t *testing.T) {
	m := testManager(t)
	connect(t, m)
	m.refresh = func(_ context.Context, c siwc.Credentials) (siwc.Credentials, error) {
		return c, nil
	}
	id := m.Status().ProviderID
	if _, err := m.token(t.Context(), id, m.data.Credentials.AccessToken, false); err == nil {
		t.Fatal("unchanged rejected token returned for dispatch")
	}
}

func TestFailureScope(t *testing.T) {
	m := testManager(t)
	connect(t, m)
	session, token := m.session, m.data.Credentials.AccessToken
	m.refresh = func(_ context.Context, c siwc.Credentials) (siwc.Credentials, error) {
		c.AccessToken = "replacement"
		return c, nil
	}
	if err := m.Refresh(t.Context()); err != nil {
		t.Fatal(err)
	}
	m.failure(session, token, 200, "subscription_sharing_invalid_user", "", "", "", false)
	if m.Status().Status != "connected" {
		t.Fatal("late token failure invalidated rotated credentials")
	}
	next := m.data
	next.View.AuthorizedAt = next.View.AuthorizedAt.Add(time.Second)
	if err := m.save(next); err != nil {
		t.Fatal(err)
	}
	m.failure(session, token, 200, "subscription_sharing_usage_limit_exceeded", "", "", "", false)
	if m.Status().Status != "connected" {
		t.Fatal("late quota failure paused replacement grant")
	}
}

func TestFailureDuringRotation(t *testing.T) {
	for _, tc := range []struct {
		name, status string
	}{
		{"replacement", "connected"},
		{"exhausted", "exhausted"},
		{"unchanged", "reauthorize"},
		{"failed", "reauthorize"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := testManager(t)
			connect(t, m)
			session := m.session
			m.refresh = func(_ context.Context, c siwc.Credentials) (siwc.Credentials, error) {
				// An earlier stream fails while the refresh request is in flight.
				m.failure(session, c.AccessToken, 200, "invalid_authentication", "", "", "", false)
				if tc.name == "exhausted" {
					m.failure(session, c.AccessToken, 200, "usage_limit_exceeded", "", "", "", false)
				}
				if tc.name == "failed" {
					return siwc.Credentials{}, ErrUnavailable
				}
				if tc.name != "unchanged" {
					c.AccessToken = "rotated-access"
				}
				c.RefreshToken = "rotated-refresh"
				return c, nil
			}
			err := m.Refresh(t.Context())
			if (err != nil) != (tc.status == "reauthorize") || m.Status().Status != tc.status {
				t.Errorf("refresh: %v, status %s, want %s", err, m.Status().Status, tc.status)
			}
			next, err := Open(m.db, true)
			if err != nil || next.Status().Status != tc.status {
				t.Fatal("rotation status not durable")
			}
			if tc.name != "failed" && next.data.Credentials.RefreshToken != "rotated-refresh" {
				t.Fatal("lost rotated refresh token")
			}
			if tc.status != "reauthorize" && (next.data.Rejected || next.data.Credentials.AccessToken != "rotated-access") {
				t.Fatal("replacement bearer not saved")
			}
		})
	}
}

func TestPauseDuringRotationStopsDispatch(t *testing.T) {
	for _, mode := range []string{"automatic catalog", "inference"} {
		t.Run(mode, func(t *testing.T) {
			m := testManager(t)
			connect(t, m)
			m.data.Credentials.ExpiresAt = time.Now()
			session := m.session
			m.refresh = func(_ context.Context, c siwc.Credentials) (siwc.Credentials, error) {
				m.failure(session, c.AccessToken, 200, "invalid_authentication", "", "", "", false)
				m.failure(session, c.AccessToken, 200, "usage_limit_exceeded", "", "", "", false)
				c.AccessToken, c.RefreshToken = "rotated-access", "rotated-refresh"
				c.ExpiresAt = time.Now().Add(time.Hour)
				return c, nil
			}
			old := http.DefaultTransport
			t.Cleanup(func() { http.DefaultTransport = old })
			calls := 0
			http.DefaultTransport = mockHTTP(func(r *http.Request) (*http.Response, error) {
				calls++
				return quotaTestResponse(`{"models":[]}`, nil)(r)
			})
			var err error
			if mode == "inference" {
				err = requestFailure(t, m)
			} else {
				err = m.syncCatalog(t.Context(), false)
			}
			if err == nil || calls != 0 || m.Status().Status != "exhausted" {
				t.Fatalf("after pause: err=%v calls=%d status=%s", err, calls, m.Status().Status)
			}
			next, err := Open(m.db, true)
			if err != nil || next.Status().Status != "exhausted" || next.data.Credentials.RefreshToken != "rotated-refresh" {
				t.Fatal("pause or rotation not durable")
			}
			if next.Sync(t.Context()) != nil || calls != 1 || next.Status().Status != "connected" {
				t.Fatal("explicit recheck did not resume dispatch")
			}
		})
	}
}

func TestUnsavedRefreshPlanFailure(t *testing.T) {
	for code, want := range map[string]string{
		"subscription_sharing_usage_limit_exceeded": "exhausted",
		"subscription_sharing_user_not_eligible":    "restricted",
		"rate_limit_exceeded":                       "limited",
		"subscription_sharing_user_unavailable":     "temporary",
	} {
		t.Run(code, func(t *testing.T) {
			m := testManager(t)
			connect(t, m)
			m.data.Synced = time.Now()
			session, token := m.session, m.data.Credentials.AccessToken
			m.refresh = func(_ context.Context, c siwc.Credentials) (siwc.Credentials, error) {
				c.AccessToken, c.RefreshToken = "rotated-access", "rotated-refresh"
				return c, nil
			}
			m.version++ // simulate a failed version-checked write
			if m.Refresh(t.Context()) == nil || !m.unsaved {
				t.Fatal("rotation unexpectedly durable")
			}
			if code == "rate_limit_exceeded" {
				// The database might already be healthy when the late
				// decision arrives, before Run has retried the write.
				m.version--
			}
			m.failure(context.Background(), token, 200, "subscription_sharing_user_not_eligible", "", "", "", false)
			m.failure(session, token, 200, code, "", "", "", false)
			if _, err := m.Bind(m.Status().ProviderID, 1, "visible", false, true); err == nil {
				t.Fatal("dispatch with unsaved credentials")
			}
			if code != "rate_limit_exceeded" {
				m.version--
			}
			ctx, cancel := context.WithCancel(t.Context())
			cancel()
			m.Run(ctx) // first maintenance pass still runs on shutdown
			if m.unsaved || m.Status().Status != want {
				t.Fatalf("recovery lost plan decision: %s", m.Status().Status)
			}
			next, err := Open(m.db, true)
			if err != nil || next.Status().Status != want || next.data.Credentials.AccessToken != "rotated-access" ||
				next.data.Credentials.RefreshToken != "rotated-refresh" {
				t.Fatal("recovered grant was not persisted atomically")
			}
		})
	}
}

type inspectingBody struct {
	io.ReadCloser
	beforeRead func()
}

func (b inspectingBody) Read(p []byte) (int, error) {
	b.beforeRead()
	return b.ReadCloser.Read(p)
}

func TestErrorBodyIdleTimeout(t *testing.T) {
	for status, want := range map[int]string{401: "connected", 429: "limited", 500: "connected"} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			m := testManager(t)
			connect(t, m)
			m.idleTimeout = 40 * time.Millisecond
			m.refresh = func(context.Context, siwc.Credentials) (siwc.Credentials, error) {
				t.Fatal("unexpected refresh after timeout")
				return siwc.Credentials{}, ErrUnavailable
			}
			old := http.DefaultTransport
			t.Cleanup(func() { http.DefaultTransport = old })
			calls := 0
			http.DefaultTransport = mockHTTP(func(*http.Request) (*http.Response, error) {
				calls++
				r, w := io.Pipe()
				t.Cleanup(func() { w.Close() })
				body := inspectingBody{r, func() {
					m.mu.Lock()
					rejected := m.data.Rejected
					m.mu.Unlock()
					if rejected != (status == 401) {
						t.Error("401 bearer not blocked before error body read")
					}
				}}
				return &http.Response{StatusCode: status, Header: make(http.Header), Body: body}, nil
			})
			err := requestFailure(t, m)
			if !errors.Is(err, ErrIdleTimeout) || calls != 1 || m.Status().Status != want || len(m.slots) != 0 {
				t.Fatalf("got %v, calls=%d status=%s slots=%d", err, calls, m.Status().Status, len(m.slots))
			}
			if m.data.Rejected != (status == 401) {
				t.Fatal("wrong rejection after timeout")
			}
		})
	}
}

func TestCompletedResponseDoesNotWaitForEOF(t *testing.T) {
	m := testManager(t)
	connect(t, m)
	m.idleTimeout = 60 * time.Millisecond
	old := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = old })
	http.DefaultTransport = mockHTTP(func(*http.Request) (*http.Response, error) {
		r, w := io.Pipe()
		t.Cleanup(func() { w.Close() })
		go func() {
			_, _ = io.WriteString(w, quotaSSE("response.completed", `{"type":"response.completed","response":{"id":"resp_test","status":"completed","model":"visible","output":[]}}`))
		}()
		return &http.Response{StatusCode: 200, Header: make(http.Header), Body: r}, nil
	})
	for _, chat := range []bool{false, true} {
		for _, stream := range []bool{false, true} {
			tr, err := m.Bind(m.Status().ProviderID, 1, "visible", chat, stream)
			if err != nil {
				t.Fatal(err)
			}
			var observed error
			ctx := WithResponseOptions(t.Context(), false, nil, nil, func(err error) { observed = err })
			req, _ := http.NewRequestWithContext(ctx, "POST", Base+"/responses", strings.NewReader("{}"))
			res, err := tr.RoundTrip(req)
			if err != nil {
				t.Fatal(err)
			}
			out, err := io.ReadAll(res.Body)
			res.Body.Close()
			if err != nil || observed != nil || len(out) == 0 || len(m.slots) != 0 {
				t.Errorf("chat=%t stream=%t read=%v callback=%v slots=%d", chat, stream, err, observed, len(m.slots))
			}
		}
	}
}

func TestSubscriptionRouteHealth(t *testing.T) {
	m := testManager(t)
	connect(t, m)
	old := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = old })
	for _, tc := range []struct {
		name, event string
		cancel      bool
		want        string
	}{
		{"completed without counters", `{"type":"response.completed","response":{"status":"completed","output":[]}}`, false, "success"},
		{"failed without counters", `{"type":"response.failed","response":{"error":{"code":"server_error"}}}`, false, "failure"},
		{"top-level error", `{"type":"error","code":"server_error"}`, false, "failure"},
		{"canceled before reading", `{"type":"error","code":"server_error"}`, true, ""},
		{"invalid input", `{"type":"error","code":"context_length_exceeded"}`, false, ""},
		{"unclassified", `{"type":"error","code":"unknown_error"}`, false, ""},
		{"incomplete", `{"type":"response.incomplete","response":{"status":"incomplete"}}`, false, ""},
		{"malformed completion", `{"type":"response.completed","response":{"status":"completed","output":42}}`, false, ""},
		{"missing terminal", `{"type":"response.created"}`, false, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			http.DefaultTransport = mockHTTP(quotaTestResponse(quotaSSE("", tc.event), nil))
			for _, chat := range []bool{false, true} {
				for _, stream := range []bool{false, true} {
					tr, err := m.Bind(m.Status().ProviderID, 1, "visible", chat, stream)
					if err != nil {
						t.Fatal(err)
					}
					var got string
					ctx, cancel := context.WithCancel(t.Context())
					ctx = WithRouteHealth(ctx, func(healthy bool) {
						if healthy {
							got += "success"
						} else {
							got += "failure"
						}
					})
					req, _ := http.NewRequestWithContext(ctx, "POST", Base+"/responses", strings.NewReader("{}"))
					res, err := tr.RoundTrip(req)
					if err != nil {
						cancel()
						t.Fatal(err)
					}
					if got != "" {
						t.Error("headers alone changed route health")
					}
					if tc.cancel {
						cancel()
					}
					_, _ = io.Copy(io.Discard, res.Body) // aggregate failures return a read error
					res.Body.Close()
					cancel()
					if got != tc.want {
						t.Errorf("chat=%t stream=%t: health=%q want %q", chat, stream, got, tc.want)
					}
				}
			}
		})
	}
}

func TestResponseOptions(t *testing.T) {
	for _, tc := range []struct {
		body string
		want error
	}{
		{`{"type":"response.completed","response":{"status":"completed","usage":{"input_tokens":4,"output_tokens":3,"input_tokens_details":{"cached_tokens":2}}}}`, nil},
		{`{"type":"error","code":"PRIVATE","param":"PRIVATE"}`, ErrResponse},
		{`{"type":"error","code":"usage_limit_exceeded","param":"PRIVATE"}`, ErrExhausted},
		{`{"type":"error","code":"subscription_sharing_usage_limit_exceeded"}`, ErrExhausted},
		{`{"type":"error","code":"subscription_sharing_usage_unavailable"}`, ErrTemporary},
		{`{"type":"error","code":"subscription_sharing_user_unavailable"}`, ErrTemporary},
		{`{"type":"error","code":"subscription_sharing_invalid_user"}`, ErrUnavailable},
		{`{"type":"error","code":"subscription_sharing_unsupported_capability"}`, ErrInvalid},
	} {
		m := testManager(t)
		connect(t, m)
		old := http.DefaultTransport
		t.Cleanup(func() { http.DefaultTransport = old })
		http.DefaultTransport = mockHTTP(quotaTestResponse(quotaSSE("", tc.body), http.Header{"X-Request-Id": {"req_PRIVATE"}}))
		var usage [4]int64
		var failure error
		ctx := WithResponseOptions(t.Context(), false, nil,
			func(u planbridge.AggregateUsage) {
				usage = [4]int64{u.InputTokens, u.OutputTokens, u.TotalTokens, u.CachedTokens}
			},
			func(err error) { failure = err })
		tr, err := m.Bind(m.Status().ProviderID, 1, "visible", true, true)
		if err != nil {
			t.Fatal(err)
		}
		req, _ := http.NewRequestWithContext(ctx, "POST", Base+"/responses", strings.NewReader("{}"))
		res, err := tr.RoundTrip(req)
		if err != nil {
			t.Fatal(err)
		}
		out, err := io.ReadAll(res.Body)
		res.Body.Close()
		data, _ := json.Marshal(m.Status().Events)
		if err != nil || failure != tc.want || strings.Contains(string(data)+string(out), "PRIVATE") ||
			strings.Contains(string(out), `"usage"`) || (tc.want == nil && usage != [4]int64{4, 3, 7, 2}) {
			t.Fatalf("unexpected response options: usage=%v failure=%v err=%v", usage, failure, err)
		}
	}
}

func TestFailedSaveProtectsAccount(t *testing.T) {
	m := testManager(t)
	connect(t, m)
	m.version++
	mockFailure(t, 429, "rate_limit_exceeded")
	if requestFailure(t, m) == nil || m.Status().Status != "limited" {
		t.Fatal("failed persistence bypassed cooldown")
	}
}

func TestLocalQueueDiagnostic(t *testing.T) {
	t.Setenv("LLMIO_CHATGPT_QUEUE_SIZE", "20")
	t.Setenv("LLMIO_CHATGPT_IDLE_SECONDS", "11")
	m := testManager(t)
	connect(t, m)
	for range cap(m.queue) {
		m.queue <- struct{}{}
	}
	err := requestFailure(t, m)
	data, _ := json.Marshal(m.Status())
	if !errors.Is(err, ErrLimited) || err == ErrLimited || !strings.Contains(string(data), `"idle_seconds":11`) || !strings.Contains(string(data), `"queued":20`) {
		t.Fatal("no distinct busy error or queue diagnostic")
	}
}

func TestQueueCancellation(t *testing.T) {
	m := testManager(t)
	connect(t, m)
	for range cap(m.slots) {
		m.slots <- struct{}{}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	req, _ := http.NewRequestWithContext(ctx, "POST", Base+"/responses", strings.NewReader("{}"))
	_, err := bindTest(t, m, 1).RoundTrip(req)
	if !errors.Is(err, context.Canceled) || len(m.queue) != 0 || m.Status().Status != "connected" {
		t.Fatalf("queue cancellation changed admission: %v", err)
	}
}

func TestIdleConfiguration(t *testing.T) {
	m := testManager(t)
	for _, value := range []string{"0", "1025", "1s"} {
		t.Setenv("LLMIO_CHATGPT_IDLE_SECONDS", value)
		if _, err := Open(m.db, true); err == nil {
			t.Fatalf("invalid idle timeout accepted: %s", value)
		}
	}
}

func TestUpstreamIdle(t *testing.T) {
	for _, beforeHeaders := range []bool{true, false} {
		m := testManager(t)
		connect(t, m)
		m.idleTimeout = 25 * time.Millisecond
		old := http.DefaultTransport
		t.Cleanup(func() { http.DefaultTransport = old })
		http.DefaultTransport = mockHTTP(func(r *http.Request) (*http.Response, error) {
			if beforeHeaders {
				<-r.Context().Done()
				return nil, r.Context().Err()
			}
			reader, writer := io.Pipe()
			t.Cleanup(func() { writer.Close() })
			return &http.Response{StatusCode: 200, Header: make(http.Header), Body: reader}, nil
		})
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		var observed error
		ctx = WithResponseOptions(ctx, false, nil, nil, func(err error) { observed = err })
		req, _ := http.NewRequestWithContext(ctx, "POST", Base+"/responses", strings.NewReader("{}"))
		res, err := bindTest(t, m, 1).RoundTrip(req)
		if beforeHeaders {
			if !errors.Is(err, ErrIdleTimeout) {
				t.Fatalf("header timeout: %v", err)
			}
		} else {
			if err != nil {
				t.Fatal(err)
			}
			_, _ = io.ReadAll(res.Body)
			res.Body.Close()
			if !errors.Is(observed, ErrIdleTimeout) {
				t.Fatalf("body timeout: %v", observed)
			}
		}
		cancel()
		if len(m.slots) != 0 || len(m.devices) != 0 {
			t.Fatal("leaked admission")
		}
	}
}

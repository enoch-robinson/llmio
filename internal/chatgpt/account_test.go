package chatgpt

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/atopos31/llmio/internal/siwc"
	"github.com/atopos31/llmio/models"
	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
)

const keyEnv = "LLMIO_CREDENTIAL_ENCRYPTION_KEY"

func testManager(t *testing.T) *Manager {
	t.Helper()
	t.Setenv(keyEnv, base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{1}, 32)))
	t.Setenv(keyEnv+"_FILE", "")
	t.Setenv(keyEnv+"_PREVIOUS", "")
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "test.db")))
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, _ := db.DB()
	t.Cleanup(func() { sqlDB.Close() })
	if err := db.AutoMigrate(&models.Provider{}); err != nil {
		t.Fatal(err)
	}
	m, err := Open(db, true)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func connect(t *testing.T, m *Manager) {
	t.Helper()
	id, err := m.provider()
	if err != nil {
		t.Fatal(err)
	}
	a := m.data
	a.Credentials = siwc.Credentials{AccessToken: "secret-access", RefreshToken: "secret-refresh", ClientID: "oaiapp_123456789", IDToken: "secret-identity", Subject: "example", ExpiresAt: time.Now().Add(time.Hour)}
	a.View = Status{ProviderID: id, Status: "connected", Connected: true, Enabled: true, AuthorizedAt: time.Now().UTC(), Models: []Model{{ID: "visible"}}}
	if err := m.save(a); err != nil {
		t.Fatal(err)
	}
}

func bindTest(t *testing.T, m *Manager, device uint) http.RoundTripper {
	t.Helper()
	tr, err := m.Bind(m.Status().ProviderID, device, "visible", false, true)
	if err != nil {
		t.Fatal(err)
	}
	return tr
}

func TestDisconnectPersistsLocalRemovalOnRevokeFailure(t *testing.T) {
	m := testManager(t)
	connect(t, m)
	old := http.DefaultTransport
	defer func() { http.DefaultTransport = old }()
	called := false
	http.DefaultTransport = mockHTTP(func(req *http.Request) (*http.Response, error) {
		called = req.URL.Path == "/api/accounts/oauth/revoke"
		return &http.Response{StatusCode: 503, Header: make(http.Header), Body: http.NoBody}, nil
	})
	if err := m.Disconnect(t.Context()); err == nil || !called || m.Status().Connected {
		t.Fatal("expected local disconnect with revocation warning")
	}
	reopened, err := Open(m.db, true)
	if err != nil {
		t.Fatal(err)
	}
	if reopened.Status().Status != "disconnected" || reopened.data.Credentials.AccessToken != "" || reopened.data.Credentials.RefreshToken != "" {
		t.Fatal("local credentials survived failed remote revocation")
	}
}

func TestAccountSwitchBeforeRoundTrip(t *testing.T) {
	m := testManager(t)
	connect(t, m)
	old, transport := Default, http.DefaultTransport
	t.Cleanup(func() { Default, http.DefaultTransport = old, transport })
	Default = m
	s := m.Status()
	if !s.AllowsModel(s.ProviderID, "visible") {
		t.Fatal("account A missing model")
	}
	tr := bindTest(t, m, 1)
	var sent int
	http.DefaultTransport = mockHTTP(func(r *http.Request) (*http.Response, error) {
		if r.URL.String() == Base+"/responses" {
			sent++
		}
		return &http.Response{StatusCode: 200, Header: make(http.Header), Body: http.NoBody}, nil
	})
	if err := m.Disconnect(t.Context()); err != nil {
		t.Fatal(err)
	}
	connect(t, m)
	b := m.data
	b.Credentials.Subject = "other"
	b.Credentials.AccessToken = "second-account"
	if err := m.save(b); err != nil {
		t.Fatal(err)
	}
	if b.View.ProviderID != s.ProviderID {
		t.Fatal("must reuse provider ID")
	}
	r, _ := http.NewRequestWithContext(t.Context(), "POST", Base+"/responses", strings.NewReader(`{"model":"visible","input":"A only"}`))
	res, err := tr.RoundTrip(r)
	if res != nil {
		res.Body.Close()
	}
	if sent != 0 || !errors.Is(err, ErrUnavailable) {
		t.Fatalf("stale request dispatched after account switch: sends=%d err=%v", sent, err)
	}
}

func TestEncryptedRestartAndRotation(t *testing.T) {
	m := testManager(t)
	connect(t, m)
	if other, e := Open(m.db, false); e != nil || other != nil {
		t.Fatal("must require TOKEN")
	}
	var row record
	if err := m.db.First(&row).Error; err != nil {
		t.Fatal(err)
	}
	view, _ := json.Marshal(m.Status())
	if bytes.Contains(row.Sealed, []byte("secret-")) || bytes.Contains(view, []byte("secret-")) {
		t.Fatal("credential exposed")
	}
	restored, err := Open(m.db, true)
	if err != nil || restored.data.Host != m.data.Host || restored.data.Credentials.RefreshToken != "secret-refresh" {
		t.Fatal("restart failed", err)
	}
	t.Setenv(keyEnv, base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{2}, 32)))
	if _, err := Open(m.db, true); err == nil {
		t.Fatal("wrong key accepted")
	}
	t.Setenv(keyEnv+"_PREVIOUS", base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{1}, 32)))
	if _, err := Open(m.db, true); err != nil {
		t.Fatal(err)
	}
	t.Setenv(keyEnv+"_PREVIOUS", "")
	if _, err := Open(m.db, true); err != nil {
		t.Fatal(err)
	}
	if err := m.save(m.data); err == nil {
		t.Fatal("stale writer overwrote rotated key")
	}
}

func TestPairConsumedAndCancelled(t *testing.T) {
	m := testManager(t)
	connect(t, m)
	code := m.Pair()
	if _, _, err := m.Start(code, 0); err == nil {
		t.Fatal("invalid port")
	}
	u, secret, err := m.Start(code, 12345)
	raw, _ := json.Marshal(m.Status())
	if !strings.Contains(string(raw), `"pairing_started":true`) {
		t.Error("helper claim not visible")
	}
	if err != nil || strings.Contains(u, "secret-") {
		t.Fatal("unsafe start", err)
	}
	if _, _, err := m.Start(code, 12345); err == nil {
		t.Fatal("paired twice")
	}
	parsed, _ := url.Parse(u)
	if parsed.Query().Get("redirect_uri") != "http://127.0.0.1:12345/auth/callback" {
		t.Fatal("unexpected redirect")
	}
	if err := m.Complete(t.Context(), secret, "state=wrong"); err == nil || !m.Status().Connected {
		t.Fatal("invalid callback replaced active account")
	}
	m.Cancel()
	if m.Status().Pairing || m.Complete(t.Context(), secret, "code=abc") == nil {
		t.Fatal("accepted cancelled attempt")
	}
	code = m.Pair()
	u, secret, err = m.Start(code, 12345)
	if err != nil {
		t.Fatal(err)
	}
	parsed, _ = url.Parse(u)
	m.pending.until = time.Now().Add(-time.Second)
	transport := http.DefaultTransport
	defer func() { http.DefaultTransport = transport }()
	http.DefaultTransport = mockHTTP(func(*http.Request) (*http.Response, error) {
		t.Fatal("expired pairing reached token endpoint")
		return nil, ErrUnavailable
	})
	if m.Complete(t.Context(), secret, url.Values{"state": {parsed.Query().Get("state")}, "code": {"test"}}.Encode()) == nil {
		t.Fatal("accepted expired capability")
	}
	if _, ok := m.GuardRemoval(m.Status().ProviderID); ok {
		t.Fatal("allowed removal of bound provider")
	}
}

func TestSyncMustNotUndoTerminalRefresh(t *testing.T) {
	m := testManager(t)
	connect(t, m)
	start, done := make(chan struct{}), make(chan struct{})
	old := http.DefaultTransport
	defer func() { http.DefaultTransport = old }()
	http.DefaultTransport = mockHTTP(func(*http.Request) (*http.Response, error) {
		close(start)
		<-done
		return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(`{"models":[{"slug":"visible","visibility":"list"}]}`))}, nil
	})
	m.refresh = func(context.Context, siwc.Credentials) (siwc.Credentials, error) {
		return siwc.Credentials{}, siwc.ErrReauthorize
	}
	result := make(chan error, 1)
	go func() { result <- m.Sync(t.Context()) }()
	<-start
	err := m.Refresh(t.Context())
	close(done)
	syncErr := <-result
	s := m.Status()
	if err == nil || syncErr == nil || s.Status != "reauthorize" || s.AllowsModel(s.ProviderID, "visible") {
		t.Fatalf("stale sync restored status %s", s.Status)
	}
}

func TestCatalogNetworkFailure(t *testing.T) {
	m := testManager(t)
	connect(t, m)
	old := http.DefaultTransport
	defer func() { http.DefaultTransport = old }()
	http.DefaultTransport = mockHTTP(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 503, Header: make(http.Header), Body: http.NoBody}, nil
	})
	if err := m.Sync(t.Context()); err == nil || m.Status().Status != "sync_failed" || len(m.Status().Models) != 1 {
		t.Fatal("catalog failure hidden or last good models lost")
	}
}

func TestRestrictionPersistsUntilManualRecovery(t *testing.T) {
	m := testManager(t)
	connect(t, m)
	old := http.DefaultTransport
	defer func() { http.DefaultTransport = old }()
	code := "subscription_sharing_route_not_supported"
	calls := 0
	http.DefaultTransport = mockHTTP(func(req *http.Request) (*http.Response, error) {
		calls++
		if req.Method == "GET" {
			return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(`{"models":[{"slug":"visible","visibility":"list"}]}`))}, nil
		}
		return &http.Response{StatusCode: 403, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(`{"error":{"code":"` + code + `"}}`))}, nil
	})
	tr := bindTest(t, m, 1)
	send := func() {
		req, _ := http.NewRequestWithContext(t.Context(), "POST", Base+"/responses", strings.NewReader(`{}`))
		if _, err := tr.RoundTrip(req); !errors.Is(err, ErrRestricted) {
			t.Fatalf("expected policy denial: %v", err)
		}
	}
	send()
	if m.Status().Status != "connected" {
		t.Fatal("route denial must not restrict the account")
	}
	code = "subscription_sharing_user_not_eligible"
	send()
	send()
	next, err := Open(m.db, true)
	if err != nil {
		t.Fatal(err)
	}
	if next.Status().Status != "restricted" || next.syncCatalog(t.Context(), false) == nil || calls != 2 {
		t.Fatal("automatic retry during restriction")
	}
	// An overlapping inference 429 must not prevent an explicit account
	// recheck, but that recheck must not reset the inference cooldown.
	next.data.View.RetryAt = time.Now().Add(time.Minute)
	if err := next.Sync(t.Context()); err != nil || next.Status().Status != "limited" || calls != 3 {
		t.Fatal("failed explicit recovery", err)
	}
	if _, err := next.Bind(next.Status().ProviderID, 1, "visible", false, true); !errors.Is(err, ErrLimited) {
		t.Fatal("lost inference cooldown")
	}
}

func TestLatePlanSignalAfterTokenRotation(t *testing.T) {
	for _, code := range []int{403, 429} {
		t.Run(strconv.Itoa(code), func(t *testing.T) {
			m := testManager(t)
			connect(t, m)
			m.refresh = func(_ context.Context, c siwc.Credentials) (siwc.Credentials, error) {
				c.AccessToken = "rotated"
				return c, nil
			}
			old := http.DefaultTransport
			defer func() { http.DefaultTransport = old }()
			http.DefaultTransport = mockHTTP(func(r *http.Request) (*http.Response, error) {
				if err := m.Refresh(t.Context()); err != nil {
					t.Fatal(err)
				}
				return &http.Response{StatusCode: code, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(`{"error":{"code":"subscription_sharing_user_not_eligible"}}`))}, nil
			})
			tr := bindTest(t, m, 1)
			req, _ := http.NewRequestWithContext(t.Context(), "POST", Base+"/responses", strings.NewReader(`{}`))
			_, err := tr.RoundTrip(req)
			want := ErrRestricted
			if code == 429 {
				want = ErrLimited
			}
			_, bindErr := m.Bind(m.Status().ProviderID, 1, "visible", false, true)
			if !errors.Is(err, want) || !errors.Is(bindErr, want) {
				t.Fatalf("send=%v next admission=%v", err, bindErr)
			}
		})
	}
}

func TestLateRestrictionDoesNotCrossGrants(t *testing.T) {
	m := testManager(t)
	connect(t, m)
	tr := bindTest(t, m, 1)
	old := http.DefaultTransport
	defer func() { http.DefaultTransport = old }()
	http.DefaultTransport = mockHTTP(func(r *http.Request) (*http.Response, error) {
		m.mu.Lock()
		next := m.data
		next.View.AuthorizedAt = time.Now()
		next.Credentials.AccessToken = "new-grant"
		err := m.save(next)
		m.mu.Unlock()
		if err != nil {
			t.Fatal(err)
		}
		return &http.Response{StatusCode: 403, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(`{"error":{"code":"subscription_sharing_user_not_eligible"}}`))}, nil
	})
	req, _ := http.NewRequestWithContext(t.Context(), "POST", Base+"/responses", strings.NewReader(`{}`))
	if _, err := tr.RoundTrip(req); err == nil {
		t.Fatal("old request succeeded")
	}
	if s := m.Status(); s.Status != "connected" {
		t.Fatalf("old restriction affected new grant: %s", s.Status)
	}
}

func TestRestrictionWhileAcquiringToken(t *testing.T) {
	for _, retry := range []bool{false, true} {
		t.Run(strconv.FormatBool(retry), func(t *testing.T) {
			m := testManager(t)
			connect(t, m)
			if !retry {
				m.data.Credentials.ExpiresAt = time.Now()
			}
			entered, resume := make(chan struct{}), make(chan struct{})
			m.refresh = func(_ context.Context, c siwc.Credentials) (siwc.Credentials, error) {
				close(entered)
				<-resume
				c.ExpiresAt = time.Now().Add(time.Hour)
				c.AccessToken = "rotated"
				return c, nil
			}
			var sent atomic.Int32
			old := http.DefaultTransport
			defer func() { http.DefaultTransport = old }()
			http.DefaultTransport = mockHTTP(func(r *http.Request) (*http.Response, error) {
				if r.Header.Get("Authorization") == "Bearer rotated" {
					sent.Add(1)
					return &http.Response{StatusCode: 500, Header: make(http.Header), Body: http.NoBody}, nil
				}
				return &http.Response{StatusCode: 401, Header: make(http.Header), Body: http.NoBody}, nil
			})
			tr := bindTest(t, m, 1)
			req, _ := http.NewRequestWithContext(t.Context(), "POST", Base+"/responses", strings.NewReader(`{}`))
			result := make(chan error, 1)
			go func() { _, err := tr.RoundTrip(req); result <- err }()
			<-entered
			m.mu.Lock()
			a := m.data
			a.Restricted = true
			err := m.save(a)
			m.mu.Unlock()
			close(resume)
			if got := <-result; err != nil || !errors.Is(got, ErrRestricted) || sent.Load() != 0 {
				t.Fatalf("sent=%d err=%v save=%v", sent.Load(), got, err)
			}
		})
	}
}

func TestRefreshBackoff(t *testing.T) {
	m := testManager(t)
	connect(t, m)
	m.refresh = func(context.Context, siwc.Credentials) (siwc.Credentials, error) {
		return siwc.Credentials{}, ErrUnavailable
	}
	for _, delay := range []time.Duration{30, 60, 120, 240, 480, 900, 900} {
		m.refreshAfter = time.Time{}
		before := time.Now()
		if m.Refresh(t.Context()) == nil || m.refreshAfter.Before(before.Add(delay*time.Second)) ||
			m.refreshAfter.After(time.Now().Add(delay*time.Second)) {
			t.Fatalf("expected cooldown %ds, got %s", delay, time.Until(m.refreshAfter))
		}
	}
	m.refresh = func(_ context.Context, c siwc.Credentials) (siwc.Credentials, error) {
		return c, nil
	}
	if m.Refresh(t.Context()) == nil {
		t.Fatal("immediate retry bypassed cooldown")
	}
	m.refreshAfter = m.refreshAfter.Add(-time.Minute)
	if _, err := m.token(t.Context(), m.data.View.ProviderID, "secret-access", false); err == nil {
		t.Fatal("automatic retry bypassed backoff")
	}
	if err := m.Refresh(t.Context()); err != nil {
		t.Fatal(err)
	}
	m.refresh = func(context.Context, siwc.Credentials) (siwc.Credentials, error) {
		return siwc.Credentials{}, ErrUnavailable
	}
	if m.Refresh(t.Context()) == nil || time.Until(m.refreshAfter) > 30*time.Second {
		t.Fatal("successful refresh did not reset backoff")
	}
}

func TestConcurrentRefreshAndPersistentFailure(t *testing.T) {
	m := testManager(t)
	connect(t, m)
	m.data.Credentials.ExpiresAt = time.Now()
	var calls atomic.Int32
	m.refresh = func(ctx context.Context, c siwc.Credentials) (siwc.Credentials, error) {
		calls.Add(1)
		c.AccessToken = "next"
		c.RefreshToken = "rotated"
		c.ExpiresAt = time.Now().Add(time.Hour)
		return c, nil
	}
	id := m.Status().ProviderID
	var wg sync.WaitGroup
	for range 24 {
		wg.Go(func() {
			if tok, err := m.token(t.Context(), id, "secret-access", false); err != nil || tok != "next" {
				t.Error("failed refresh")
			}
		})
	}
	wg.Wait()
	r, err := Open(m.db, true)
	if err != nil || calls.Load() != 1 || r.data.Credentials.RefreshToken != "rotated" {
		t.Fatal("rotation not serialized", err)
	}
	r.refresh = func(context.Context, siwc.Credentials) (siwc.Credentials, error) {
		return siwc.Credentials{}, siwc.ErrReauthorize
	}
	if r.Refresh(t.Context()) == nil || r.Status().Status != "reauthorize" {
		t.Fatal("permanent failure not reported")
	}
}

type mockHTTP func(*http.Request) (*http.Response, error)

func (f mockHTTP) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestCatalogAndTransport(t *testing.T) {
	m := testManager(t)
	connect(t, m)
	old, transport := Default, http.DefaultTransport
	t.Cleanup(func() { Default, http.DefaultTransport = old, transport })
	Default = m
	status := 200
	calls := 0
	catalog := `{"models":[{"visibility":"list","slug":"visible","display_name":"Visible"},{"visibility":"hide","slug":"hidden"}]}`
	http.DefaultTransport = mockHTTP(func(r *http.Request) (*http.Response, error) {
		calls++
		if r.URL.Host != "api.openai.com" || r.Header.Get("Authorization") != "Bearer secret-access" || r.Header.Get("Cookie") != "" {
			t.Fatal("invalid outbound headers or host")
		}
		body := catalog
		if r.Method == "POST" {
			body = "data: [DONE]\n\n"
		}
		return &http.Response{StatusCode: status, Header: http.Header{"Location": {"https://example.com"}, "Retry-After": {"120"}}, Body: io.NopCloser(strings.NewReader(body))}, nil
	})
	if err := m.Sync(t.Context()); err != nil || len(m.Status().Models) != 1 || m.Status().Models[0].ID != "visible" {
		t.Fatal("bad catalog", err)
	}
	s := m.Status()
	if !s.AllowsModel(s.ProviderID, "visible") || s.AllowsModel(s.ProviderID, "hidden") || s.AllowsModel(s.ProviderID+1, "visible") {
		t.Fatal("catalog does not constrain the active provider and model")
	}
	catalog = "!"
	if m.Sync(t.Context()) == nil || len(m.Status().Models) != 1 {
		t.Fatal("lost cached models")
	}
	if s.SyncedAt.IsZero() || !m.Status().SyncedAt.Equal(s.SyncedAt) {
		t.Fatal("failed sync must retain the last successful catalog timestamp")
	}
	tr := bindTest(t, m, 1)
	send := func() error {
		r, _ := http.NewRequestWithContext(t.Context(), "POST", Base+"/responses", strings.NewReader(`{"model":"visible"}`))
		r.Header.Set("Cookie", "not-forwarded")
		res, err := tr.RoundTrip(r)
		if err == nil {
			defer res.Body.Close()
			if res.Request.Header.Get("Authorization") != "" || res.Header.Get("Location") != "" {
				t.Fatal("upstream data leaked")
			}
		}
		return err
	}
	if err := send(); err != nil {
		t.Fatal(err)
	}
	status = 307
	if send() == nil || calls != 4 {
		t.Fatal("followed redirect")
	}
	status = 429
	if !errors.Is(send(), ErrLimited) || !errors.Is(send(), ErrLimited) || calls != 5 || len(m.slots) != 0 {
		t.Fatal("rate limit not respected")
	}
}

func TestDeviceLimitsAndLogoutCancel(t *testing.T) {
	t.Setenv("LLMIO_CHATGPT_DEVICE_CONCURRENCY", "1")
	m := testManager(t)
	connect(t, m)
	old, transport := Default, http.DefaultTransport
	t.Cleanup(func() { Default, http.DefaultTransport = old, transport })
	Default = m
	var active []context.Context
	http.DefaultTransport = mockHTTP(func(r *http.Request) (*http.Response, error) {
		switch r.URL.String() {
		case Base + "/responses":
			active = append(active, r.Context())
		case "https://auth.openai.com/api/accounts/oauth/revoke":
		default:
			t.Fatal("unexpected destination")
		}
		return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: http.NoBody}, nil
	})
	send := func(id uint) error {
		r, _ := http.NewRequestWithContext(t.Context(), "POST", Base+"/responses", strings.NewReader("{}"))
		out, err := bindTest(t, m, id).RoundTrip(r)
		if err == nil {
			t.Cleanup(func() { out.Body.Close() })
		}
		return err
	}
	if send(1) != nil || !errors.Is(send(1), ErrLimited) || send(2) != nil || len(active) != 2 {
		t.Fatal("device isolation failed")
	}
	if err := m.Disconnect(t.Context()); err != nil {
		t.Fatal(err)
	}
	for _, ctx := range active {
		select {
		case <-ctx.Done():
		case <-time.After(time.Second):
			t.Fatal("active request survived logout")
		}
	}
}

func TestSlowRefreshDoesNotBlockStatus(t *testing.T) {
	m := testManager(t)
	connect(t, m)
	entered, release, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
	m.refresh = func(ctx context.Context, old siwc.Credentials) (siwc.Credentials, error) {
		close(entered)
		<-release
		return old, nil
	}
	go func() { defer close(done); _ = m.Refresh(t.Context()) }()
	<-entered
	defer func() { close(release); <-done }()
	view := make(chan Status, 1)
	go func() { view <- m.Status() }()
	select {
	case s := <-view:
		if !s.Connected {
			t.Fatal("lost active registration")
		}
	case <-time.After(time.Second):
		t.Fatal("refresh blocked status")
	}
}

func TestQueueDeadlineIsRateLimit(t *testing.T) {
	m := testManager(t)
	connect(t, m)
	old := Default
	Default = m
	defer func() { Default = old }()
	m.queueTimeout = time.Millisecond
	for range cap(m.slots) {
		m.slots <- struct{}{}
	}
	r, _ := http.NewRequestWithContext(t.Context(), "POST", Base+"/responses", strings.NewReader("{}"))
	_, err := bindTest(t, m, 1).RoundTrip(r)
	if !errors.Is(err, ErrLimited) {
		t.Fatalf("expected rate limit, got %v", err)
	}
}

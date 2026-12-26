package chatgpt

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/atopos31/llmio/internal/siwc"
)

func TestFastLogTimeBoundToGrant(t *testing.T) {
	m := testManager(t)
	connect(t, m)
	id := m.Status().ProviderID
	_, before, err := m.BindForLog(id, 1, "visible", false, false)
	if err != nil {
		t.Fatal(err)
	}
	// A request waiting to bind must use the replacement grant's window,
	// not the time it started waiting for the manager lock.
	m.mu.Lock()
	type binding struct {
		at  time.Time
		err error
	}
	done := make(chan binding, 1)
	go func() {
		_, at, err := m.BindForLog(id, 1, "visible", false, false)
		done <- binding{at, err}
	}()
	next := m.data
	next.View.AuthorizedAt = time.Now().UTC()
	err = m.save(next)
	m.mu.Unlock()
	result := <-done
	if err != nil || result.err != nil || !before.Before(next.View.AuthorizedAt) || result.at.Before(next.View.AuthorizedAt) {
		t.Fatalf("grant boundary: previous=%v authorized=%v new=%v err=%v %v", before, next.View.AuthorizedAt, result.at, err, result.err)
	}
}

func TestFastProbeRecovery(t *testing.T) {
	m := testManager(t)
	connect(t, m)
	old := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = old })
	stamp := m.Status().AuthorizedAt
	probe := func(response string) error {
		http.DefaultTransport = mockHTTP(quotaTestResponse(quotaSSE("response.completed", `{"response":`+response+`}`), nil))
		_, err := m.TestFast(t.Context(), stamp, "visible")
		return err
	}
	if err := probe(`{"status":"completed","service_tier":"fast","output":42}`); err == nil || m.Status().Models[0].FastStatus == "verified" {
		t.Error("invalid output verified Fast")
	}
	tr := bindTest(t, m, 1).(boundTransport)
	m.observeFast(&tr, "exhausted", "")
	for _, resp := range []string{`{"status":"completed"}`, `{"status":"completed","service_tier":"default"}`} {
		if err := probe(resp); err != nil || m.Status().Models[0].FastStatus != "exhausted" {
			t.Error("unconfirmed probe cleared Fast pause")
		}
	}
	http.DefaultTransport = mockHTTP(func(req *http.Request) (*http.Response, error) {
		m.observeFast(&tr, "exhausted", "")
		return quotaTestResponse(quotaSSE("response.completed", `{"response":{"status":"completed","service_tier":"fast"}}`), nil)(req)
	})
	if _, err := m.TestFast(t.Context(), stamp, "visible"); err != nil || m.Status().Models[0].FastStatus != "exhausted" {
		t.Error("late probe cleared newer exhaustion")
	}
	if err := probe(`{"status":"completed","service_tier":"fast"}`); err != nil || m.Status().Models[0].FastStatus != "verified" {
		t.Error("verified recovery did not clear Fast pause")
	}
	connect(t, m)
	m.observeFast(&tr, "verified", "")
	if m.Status().Models[0].FastStatus != "unknown" {
		t.Fatal("Fast evidence crossed authorization")
	}
}

func TestFastFallbackDispatchBudget(t *testing.T) {
	m := testManager(t)
	connect(t, m)
	old := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = old })
	calls := 0
	http.DefaultTransport = mockHTTP(func(req *http.Request) (*http.Response, error) {
		calls++
		return &http.Response{StatusCode: 401, Header: make(http.Header), Body: http.NoBody}, nil
	})
	m.refresh = func(_ context.Context, c siwc.Credentials) (siwc.Credentials, error) {
		c.AccessToken = "rotated"
		return c, nil
	}
	ctx := WithTier(t.Context(), "default", true, nil)
	req, _ := http.NewRequestWithContext(ctx, "POST", Base+"/responses", strings.NewReader(`{"service_tier":"default"}`))
	if _, err := bindTest(t, m, 1).RoundTrip(req); !errors.Is(err, ErrUnavailable) || calls != 1 || !m.data.Rejected {
		t.Fatalf("fallback replay or rejected token not blocked: %d %v", calls, err)
	}
	calls = 0
	m.refresh = func(_ context.Context, c siwc.Credentials) (siwc.Credentials, error) {
		c.AccessToken += "-next"
		return c, nil
	}
	if _, err := m.TestFast(t.Context(), m.Status().AuthorizedAt, "visible"); !errors.Is(err, ErrUnavailable) || calls != 1 {
		t.Fatalf("probe replay: %d %v", calls, err)
	}
}

func TestFastAmbiguousRejection(t *testing.T) {
	if !plainRejection([]byte(`{"error":{"message":"unsupported","type":"invalid_request_error","param":"service_tier","code":"unsupported_parameter"}}`)) {
		t.Fatal("ordinary unsupported_parameter response rejected")
	}
	m := testManager(t)
	connect(t, m)
	tr := bindTest(t, m, 1).(boundTransport)
	m.observeFast(&tr, "verified", "")
	old := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = old })
	for _, body := range []string{
		`{"error":{"code":"unsupported_parameter","param":"service_tier"},"usage":{"input_tokens":1}}`,
		`{"error":{"code":"unsupported_parameter","param":"service_tier"},"response":{"output":[]}}`,
		`{"error":{"code":"unsupported_parameter","param":"service_tier"}}{"output":[]}`,
		`{"error":{"code":"fast_usage_limit_exceeded"},"error":{"code":"unsupported_parameter","param":"service_tier"}}`,
		`{"error":{"code":"fast_usage_limit_exceeded","code":"unsupported_parameter","param":"service_tier"}}`,
		`{"error":{"type":"fast_usage_limit_exceeded","code":"unsupported_parameter","param":"service_tier"}}`,
		`{"error":{"code":"unsupported_parameter","Param":"tools","param":"service_tier"}}`,
		`{"error":{"code":"unsupported_parameter","param":"tools","p\u0061ram":"service_tier"}}`,
	} {
		http.DefaultTransport = mockHTTP(func(req *http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: 400, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body))}, nil
		})
		if _, err := m.TestFast(t.Context(), m.Status().AuthorizedAt, "visible"); err == nil || errors.Is(err, ErrFastRejected) {
			t.Error("ambiguous HTTP error allowed a standard retry")
		}
		if got := m.Status().Models[0].FastStatus; got != "verified" {
			t.Fatalf("ambiguous HTTP error changed evidence to %s", got)
		}
	}
}

func TestFastOnlyErrorOnImplicitTier(t *testing.T) {
	m := testManager(t)
	connect(t, m)
	for _, code := range []string{"fast_usage_limit_exceeded", "service_tier_usage_limit_exceeded"} {
		mockFailure(t, 429, code)
		if err := requestFailure(t, m); !errors.Is(err, ErrFastExhausted) || m.Status().Status != "connected" {
			t.Fatalf("%s paused the whole account", code)
		}
	}
	http.DefaultTransport = mockHTTP(quotaTestResponse(quotaSSE("response.completed", `{"response":{"status":"completed"}}`), nil))
	if err := requestFailure(t, m); err != nil {
		t.Fatal("standard dispatch blocked", err)
	}
}

func TestFastFailureIsolation(t *testing.T) {
	for _, tc := range []struct {
		code, param, account, model string
		status                      int
		want                        error
	}{
		{"unsupported_parameter", "service_tier", "connected", "unsupported", 400, ErrFastRejected},
		{"invalid_value", "service_tier", "connected", "unsupported", 422, ErrFastRejected},
		{"unsupported_parameter", "tools", "connected", "unknown", 400, ErrInvalid},
		{"unsupported_parameter", "service_tier", "connected", "unsupported", 200, ErrFastUnsupported},
		{"service_tier_not_allowed", "", "connected", "restricted", 403, ErrFastRestricted},
		{"fast_usage_limit_exceeded", "", "connected", "exhausted", 200, ErrFastExhausted},
		{"rate_limit_exceeded", "service_tier", "connected", "temporary", 429, ErrFastTemporary},
		{"rate_limit_exceeded", "", "limited", "unknown", 429, ErrLimited},
		{"subscription_sharing_usage_limit_exceeded", "service_tier", "exhausted", "unknown", 429, ErrExhausted},
		{"subscription_sharing_user_not_eligible", "service_tier", "restricted", "unknown", 403, ErrRestricted},
	} {
		t.Run(tc.code, func(t *testing.T) {
			m := testManager(t)
			connect(t, m)
			old := http.DefaultTransport
			t.Cleanup(func() { http.DefaultTransport = old })
			body := `{"error":{"code":"` + tc.code + `","param":"` + tc.param + `","message":"PRIVATE"}}`
			if tc.status == 200 {
				body = quotaSSE("response.failed", `{"type":"response.failed","response":`+body+`}`)
			}
			http.DefaultTransport = mockHTTP(func(req *http.Request) (*http.Response, error) {
				return &http.Response{StatusCode: tc.status, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body))}, nil
			})
			status, err := m.TestFast(t.Context(), m.Status().AuthorizedAt, "visible")
			s := m.Status()
			if !errors.Is(err, tc.want) || s.Status != tc.account || status != tc.model || s.Models[0].FastStatus != tc.model {
				t.Fatalf("got err=%v account=%s status=%s model=%s", err, s.Status, status, s.Models[0].FastStatus)
			}
		})
	}
}

func TestFastCapacityAndEvidence(t *testing.T) {
	t.Setenv("LLMIO_CHATGPT_FAST_CONCURRENCY", "1")
	m := testManager(t)
	connect(t, m)
	old := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = old })
	http.DefaultTransport = mockHTTP(quotaTestResponse(`{"models":[{"slug":"visible","visibility":"list","supported_service_tiers":["priority"]}]}`, nil))
	if m.Sync(t.Context()) != nil || m.Status().Models[0].FastStatus != "declared" {
		t.Fatal("catalog declaration not recognized")
	}
	http.DefaultTransport = mockHTTP(quotaTestResponse(quotaSSE("response.completed", `{"response":{"status":"completed","service_tier":"default","output":[]}}`), nil))
	stamp := m.Status().AuthorizedAt
	if _, err := m.TestFast(t.Context(), stamp.Add(time.Second), "visible"); err == nil {
		t.Fatal("accepted stale grant")
	}
	ctx := WithTier(t.Context(), "fast", false, nil)
	req, _ := http.NewRequestWithContext(ctx, "POST", Base+"/responses", strings.NewReader(`{"service_tier":"fast"}`))
	res, err := bindTest(t, m, 1).RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if _, err := m.TestFast(t.Context(), stamp, "visible"); !errors.Is(err, ErrFastBusy) || m.Status().FastActive != 1 {
		t.Fatal("missing independent Fast limit")
	}
	if err := requestFailure(t, m); err != nil {
		t.Fatalf("standard request blocked: %v", err)
	}
	res.Body.Close()
	status, err := m.TestFast(t.Context(), stamp, "visible")
	if err != nil || status != "downgraded" || m.Status().FastActive != 0 {
		t.Fatalf("speed evidence: %s %v", status, err)
	}
	http.DefaultTransport = mockHTTP(quotaTestResponse(quotaSSE("response.completed", `{"response":{"status":"completed","output":[]}}`), nil))
	if status, err = m.TestFast(t.Context(), stamp, "visible"); err != nil || status != "unknown" {
		t.Fatal("missing tier reported as verified")
	}
}

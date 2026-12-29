package service

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/atopos31/llmio/balancers"
	"github.com/atopos31/llmio/consts"
	"github.com/atopos31/llmio/internal/chatgpt"
	"github.com/atopos31/llmio/privacy"
	"github.com/atopos31/llmio/providers"
)

type canceledAttempt struct {
	status        int
	cancel        context.CancelFunc
	calls, closes int
}

func (a *canceledAttempt) RoundTrip(r *http.Request) (*http.Response, error) {
	a.calls++
	r.Body.Close()
	if a.status == 0 {
		if a.cancel == nil {
			return nil, context.Canceled
		}
		a.cancel()
		return nil, r.Context().Err()
	}
	return &http.Response{StatusCode: a.status, Header: make(http.Header), Body: a}, nil
}

func (a *canceledAttempt) Read([]byte) (int, error) {
	a.cancel()
	return 0, context.Canceled
}

func (a *canceledAttempt) Close() error {
	a.closes++
	return nil
}

func protectChat(t *testing.T, before *Before) {
	t.Helper()
	cfg := privacy.Default()
	cfg.Policies[0].Mode = "enforce"
	e, err := privacy.Compile(cfg, 1)
	requireNoError(t, err)
	old := engine.Swap(e)
	t.Cleanup(func() { engine.Store(old) })
	requireNoError(t, before.Protect(t.Context(), e.Match(42, before.Model)))
}

func TestChatAttemptInvalidActions(t *testing.T) {
	for _, result := range []chatResult{
		{}, {next: forwardResponse}, {next: sendRequest, route: removeRoute},
		{next: rejectLocal, route: keepRoute}, {next: retryChat}, {next: chatAction(255)},
	} {
		r := chatRequest{Before: &Before{}}
		a := chatAttempt{chatRequest: &r}
		route, err := a.advance(result)
		if !errors.Is(err, errInvalidChatTransition) || route != keepRoute || a.phase != attemptStopped || r.retry != 0 {
			t.Errorf("invalid action %d/%d: phase=%d route=%d retry=%d err=%v", result.next, result.route, a.phase, route, r.retry, err)
		}
	}
}

func TestChatAttemptTerminalActions(t *testing.T) {
	failure := chatFailure{cause: io.ErrUnexpectedEOF}
	for _, end := range []chatResult{
		{next: forwardResponse}, failure.reject(), failure.retry(removeRoute), stopWith(context.Canceled),
	} {
		r := chatRequest{Before: &Before{}}
		a := chatAttempt{chatRequest: &r}
		for range 2 {
			route, err := a.advance(chatResult{next: sendRequest})
			requireNoError(t, err)
			if route != keepRoute || a.phase != sendingAttempt || r.retry != 0 {
				t.Fatal("same-route send changed route or retry budget")
			}
		}
		if route, err := a.advance(end); route != end.route || (err != nil) != (end.next == stopChat) {
			t.Fatalf("end=%d err=%v", end.next, err)
		}
		wantRetry := 0
		if end.next == retryChat {
			wantRetry = 1
		}
		terminal := a.phase
		for _, late := range []chatResult{{next: sendRequest}, {next: forwardResponse}, failure.retry(reduceRoute), failure.reject(), stopWith(context.Canceled)} {
			if route, err := a.advance(late); !errors.Is(err, errInvalidChatTransition) || route != keepRoute || r.retry != wantRetry || a.phase != terminal {
				t.Fatalf("end=%d late=%d retry=%d err=%v", end.next, late.next, r.retry, err)
			}
		}
	}
}

func TestBalanceChatMixedTransport(t *testing.T) {
	for _, tc := range []struct {
		name         string
		err          error
		subscription bool
		fallback     bool
		next         chatAction
		route        routeAction
		attempts     int
	}{
		{"dial", &net.OpError{Op: "dial", Err: io.EOF}, false, false, retryChat, removeRoute, 1},
		{"lost response", &net.OpError{Op: "read", Err: io.EOF}, false, false, stopChat, removeRoute, 1},
		{"header timeout", errResponseHeaderTimeout, false, false, stopChat, removeRoute, 1},
		{"local denial", chatgpt.ErrBusy, true, false, rejectLocal, skipRoute, 0},
		{"denial after Fast POST", chatgpt.ErrBusy, true, true, retryChat, skipRoute, 1},
		{"admission timeout", errAdmissionTimeout, true, false, stopChat, keepRoute, 0},
		{"unmarked subscription failure", chatgpt.ErrResponse, true, false, stopChat, keepRoute, 1},
		{"tier rejected", chatgpt.ErrFastRejected, true, false, retryChat, skipRoute, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			plan := &privacy.Plan{Attempts: 1}
			if tc.fallback {
				plan.Attempts++ // Fast 派发和标准档预记各一次。
			}
			r := chatRequest{Before: &Before{plan: plan}, meta: &ProvidersWithMeta{mixed: true}}
			a := chatAttempt{chatRequest: &r, phase: sendingAttempt, subscription: tc.subscription, fallback: tc.fallback}
			result := a.transportError(t.Context(), tc.err)
			route, err := a.advance(result)
			if result.next != tc.next || route != tc.route || plan.Attempts != tc.attempts ||
				(err != nil) != (tc.next == stopChat) || (r.retry == 1) != (tc.next == retryChat) {
				t.Fatalf("next=%d route=%d attempts=%d retry=%d err=%v", result.next, route, plan.Attempts, r.retry, err)
			}
			if tc.subscription && err == nil {
				err = r.exhausted(t.Context(), a.log, nil)
			}
			if tc.subscription && !errors.Is(err, tc.err) {
				t.Fatalf("lost subscription error: %v", err)
			}
		})
	}
}

func TestBalanceChatAPIHeaderCancellation(t *testing.T) {
	setupBalanceTestDB(t)
	const proxy = "http://api-cancel.test.invalid"
	client := providers.GetClient(proxy)
	old := client.Transport
	defer func() { client.Transport = old }()
	before := relayInput()
	meta := relayTestMeta("https://example.invalid")
	meta.Breaker = true
	p := meta.ProviderMap[1]
	p.Proxy = proxy
	meta.ProviderMap[1] = p
	link := meta.ModelWithProviderMap[1]
	delete(meta.ModelWithProviderMap, 1)
	link.ID = uint(time.Now().UnixNano())
	meta.ModelWithProviderMap[link.ID] = link
	meta.WeightItems = map[uint]int{link.ID: 1}
	probe := balancers.BalancerWrapperBreaker(balancers.NewRotor(meta.WeightItems))
	if _, err := probe.Pop(); err != nil {
		t.Fatal(err)
	}
	for range balancers.MaxFailures - 1 {
		probe.RecordFailure(link.ID)
	}
	for _, retries := range []int{1, 2} {
		ctx, cancel := context.WithCancel(t.Context())
		attempt := &canceledAttempt{cancel: cancel}
		client.Transport = attempt
		meta.MaxRetry = retries
		err := chatFailureForTest(t, ctx, before, *deepCopyProvidersWithMeta(&meta))
		cancel()
		if retries == 1 {
			if relay, ok := errors.AsType[*RelayError](err); !ok || relay.Status != http.StatusBadGateway || !strings.Contains(err.Error(), "All retry failed") {
				t.Fatalf("exhausted request: %v", err)
			}
		} else if !errors.Is(err, context.Canceled) {
			t.Fatalf("remaining budget: %v", err)
		}
		if attempt.calls != 1 || !strings.Contains(err.Error(), errClientCancelReason) {
			t.Fatalf("calls=%d error=%v", attempt.calls, err)
		}
		if _, err := probe.Pop(); err != nil {
			t.Fatalf("client cancellation opened the breaker: %v", err)
		}
	}
	for _, row := range waitChatLogs(t, before.Model, 2) {
		if !strings.Contains(row.Error, "[upstream_request] "+errClientCancelReason) || row.Retry != 0 {
			t.Fatalf("unexpected cancellation log: %+v", row)
		}
	}
	client.Transport = &canceledAttempt{}
	meta.MaxRetry = 1
	err := chatFailureForTest(t, t.Context(), before, meta)
	if strings.Contains(err.Error(), errClientCancelReason) || !strings.Contains(err.Error(), context.Canceled.Error()) {
		t.Fatalf("unexpected upstream attribution: %v", err)
	}
	if _, err := probe.Pop(); err == nil {
		t.Fatal("upstream failure did not open the breaker")
	}
}

func TestBalanceChatMixedClientCancellation(t *testing.T) {
	setupBalanceTestDB(t)
	const proxy = "http://mixed-cancel.test.invalid"
	cases := []struct {
		status                          int
		stream, bridge, private, revoke bool
	}{
		{}, {status: 503}, {status: 200}, {status: 200, stream: true},
		{status: 200, bridge: true}, {private: true}, {private: true, revoke: true},
	}
	for _, tc := range cases {
		t.Run(fmt.Sprintf("%+v", tc), func(t *testing.T) {
			parent, cancel := context.WithCancel(t.Context())
			defer cancel()
			ctx := parent
			attempt := &canceledAttempt{status: tc.status, cancel: cancel}
			for _, client := range []*http.Client{providers.GetClient(proxy), providers.ProtectedClient(proxy)} {
				old := client.Transport
				client.Transport = attempt
				t.Cleanup(func() { client.Transport = old })
			}
			before := Before{Model: "test-model", Stream: tc.stream, raw: []byte(balanceTestBody)}
			meta := relayTestMeta("https://example.invalid")
			meta.mixed, meta.generation, meta.MaxRetry = true, routeGeneration.Load(), 3
			meta.Strategy = consts.BalancerLottery
			p := meta.ProviderMap[1]
			p.Proxy, p.ErrorMatcher = proxy, "unavailable"
			if tc.bridge {
				p.Type, p.ErrorMatcher = consts.StyleAnthropic, ""
			}
			meta.ProviderMap[1] = p
			if tc.private {
				protectChat(t, &before)
				revokeDispatch()
				dispatch, release, err := DispatchContext(parent, before.plan)
				requireNoError(t, err)
				defer release()
				ctx = dispatch
			}
			if tc.revoke {
				attempt.cancel = func() {
					revokeDispatch()
					select {
					case <-ctx.Done():
					case <-time.After(2 * time.Second):
						t.Error("policy change did not stop dispatch")
					}
				}
			}
			err := chatFailureForTest(t, ctx, before, meta)
			if attempt.calls != 1 || len(meta.WeightItems) != 1 || tc.status != 0 && attempt.closes != 1 {
				t.Errorf("calls=%d closes=%d remaining=%d", attempt.calls, attempt.closes, len(meta.WeightItems))
			}
			if tc.revoke {
				if parent.Err() != nil || !errors.Is(err, privacy.Unavailable) {
					t.Errorf("policy revocation: parent=%v err=%v", parent.Err(), err)
				}
			} else if !errors.Is(err, context.Canceled) || !strings.Contains(err.Error(), errClientCancelReason) {
				t.Errorf("expected client cancellation: %v", err)
			}
		})
	}
	protected, revoked := 0, 0
	for _, row := range waitChatLogs(t, "test-model", len(cases)) {
		switch row.Error {
		case privacy.Unavailable.Code:
			revoked++
		case errClientCancelReason:
			protected++
		default:
			if !strings.Contains(row.Error, errClientCancelReason) || strings.Contains(row.Error, "example.invalid") {
				t.Errorf("missing cancellation attribution: %s", row.Error)
			}
		}
	}
	if protected != 1 || revoked != 1 {
		t.Errorf("redacted cancellations=%d policy revocations=%d, want one each", protected, revoked)
	}
}

type slowRequestBuilder struct{ providers.OpenAI }

func (p *slowRequestBuilder) BuildReq(ctx context.Context, h http.Header, model string, raw []byte) (*http.Request, error) {
	time.Sleep(1050 * time.Millisecond)
	return p.OpenAI.BuildReq(ctx, h, model, raw)
}

func TestBalanceChatPrivacyDeadlineDuringBuild(t *testing.T) {
	setupBalanceTestDB(t)
	up, calls := newUpstream(t, http.StatusOK, "")
	before := Before{Model: "test-model", Stream: true, raw: []byte(balanceTestBody)}
	protectChat(t, &before)
	meta := relayTestMeta(up.URL)
	meta.mixed, meta.TimeOut, meta.generation = true, 1, routeGeneration.Load()
	meta.ParsedProviders = map[uint]providers.Provider{1: &slowRequestBuilder{providers.OpenAI{BaseURL: up.URL}}}
	err := chatFailureForTest(t, t.Context(), before, meta)
	if n := atomic.LoadInt32(calls); !strings.Contains(err.Error(), "retry time out") || before.plan.Attempts != 0 || n != 0 {
		t.Fatalf("preparation timeout: attempts=%d calls=%d err=%v", before.plan.Attempts, n, err)
	}
}

type blockedAdmission struct{}

func (blockedAdmission) RoundTrip(r *http.Request) (*http.Response, error) {
	<-r.Context().Done()
	return nil, chatgpt.ErrBusy
}

func TestDoWithHeaderTimeoutBeforeDispatch(t *testing.T) {
	client := &http.Client{Transport: blockedAdmission{}}
	req, _ := http.NewRequest(http.MethodPost, "https://example.invalid", nil)
	_, _, err := doWithHeaderTimeout(t.Context(), client, req, time.Millisecond)
	if !errors.Is(err, errResponseHeaderTimeout) || !errors.Is(err, errAdmissionTimeout) || chatgpt.CanFailover(err) {
		t.Fatalf("local admission timed out before POST: %v", err)
	}
}

func headerRequest(t *testing.T, ctx context.Context, timeout time.Duration, handler http.HandlerFunc) (*http.Response, error) {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	req, err := http.NewRequest(http.MethodGet, server.URL, nil)
	requireNoError(t, err)
	res, cancel, err := doWithHeaderTimeout(ctx, server.Client(), req, timeout)
	if err == nil {
		t.Cleanup(func() {
			res.Body.Close()
			cancel(nil)
		})
	}
	return res, err
}

func TestDoWithHeaderTimeoutFires(t *testing.T) {
	_, err := headerRequest(t, t.Context(), 100*time.Millisecond, func(w http.ResponseWriter, _ *http.Request) {
		time.Sleep(500 * time.Millisecond)
		w.WriteHeader(http.StatusOK)
	})
	if !errors.Is(err, errResponseHeaderTimeout) || errors.Is(err, context.Canceled) {
		t.Fatalf("want header timeout, not client cancellation: %v", err)
	}
}

func TestDoWithHeaderTimeoutZeroMeansNoLimit(t *testing.T) {
	res, err := headerRequest(t, t.Context(), 0, func(w http.ResponseWriter, _ *http.Request) {
		time.Sleep(250 * time.Millisecond)
		w.WriteHeader(http.StatusOK)
	})
	if err != nil || res.StatusCode != http.StatusOK {
		t.Fatalf("want 200 without timeout: res=%v err=%v", res, err)
	}
}

func TestDoWithHeaderTimeoutParentCancelNotMisreported(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	_, err := headerRequest(t, ctx, time.Hour, func(_ http.ResponseWriter, r *http.Request) {
		cancel()
		<-r.Context().Done()
	})
	if !errors.Is(err, context.Canceled) || errors.Is(err, errResponseHeaderTimeout) {
		t.Fatalf("want parent cancellation, not header timeout: %v", err)
	}
}

func slowSSE(chunks int, delay time.Duration, chunk string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		flush := w.(http.Flusher).Flush
		flush()
		for range chunks {
			time.Sleep(delay)
			io.WriteString(w, chunk)
			flush()
		}
		io.WriteString(w, "data: [DONE]\n\n")
	}
}

func checkStream(t *testing.T, res *http.Response, prefix string, chunks int) {
	t.Helper()
	body, err := io.ReadAll(res.Body)
	if err != nil || strings.Count(string(body), prefix) != chunks || !strings.Contains(string(body), "data: [DONE]") {
		t.Fatalf("expected %d chunks and [DONE], body=%s err=%v", chunks, body, err)
	}
}

func TestDoWithHeaderTimeoutBodyNotCutOff(t *testing.T) {
	const chunks = 8
	res, err := headerRequest(t, t.Context(), 150*time.Millisecond, slowSSE(chunks, 80*time.Millisecond, "data: chunk\n\n"))
	requireNoError(t, err)
	checkStream(t, res, "data: chunk", chunks)
}

func TestBalanceChatStreamEndToEnd(t *testing.T) {
	setupBalanceTestDB(t)
	const chunks = 5
	srv := httptest.NewServer(slowSSE(chunks, 40*time.Millisecond, "data: {\"choices\":[{\"delta\":{\"content\":\"c\"}}]}\n\n"))
	t.Cleanup(srv.Close)
	before := Before{Model: "test-model", Stream: true, raw: []byte(`{"model":"test-model","messages":[]}`)}
	meta := relayTestMeta(srv.URL + "/v1")
	res, log := chatOK(t, consts.StyleOpenAI, before, meta)
	checkStream(t, res, "data: {", chunks)
	if log.ProviderName != "relay-provider" || log.Retry != 0 {
		t.Errorf("unexpected provider=%s retry=%d", log.ProviderName, log.Retry)
	}
}

func TestBalanceChatFailoverOnFastFailure(t *testing.T) {
	setupBalanceTestDB(t)
	good, _ := newUpstream(t, http.StatusOK, "data: [DONE]\n\n")
	bad := httptest.NewServer(http.NotFoundHandler())
	bad.Close()
	before := Before{Model: "test-model", Stream: true, raw: []byte(`{"model":"test-model"}`)}
	meta := balanceTestMeta(bad.URL+"/v1", good.URL+"/v1")
	link := meta.ModelWithProviderMap[102]
	link.Backup = new(false)
	meta.ModelWithProviderMap[102] = link
	meta.ProviderMap[2] = testOpenAIProvider(2, "good-provider", good.URL+"/v1")
	meta.BackupWeightItems = nil
	meta.WeightItems = map[uint]int{101: 2, 102: 1}
	meta.Strategy = consts.BalancerRotor
	res, log := chatOK(t, consts.StyleOpenAI, before, meta)
	if log.ProviderName != "good-provider" || log.Backup || log.Retry != 1 || !strings.Contains(res.Request.URL.String(), good.URL) {
		t.Errorf("unexpected provider=%s retry=%d URL=%s", log.ProviderName, log.Retry, res.Request.URL)
	}
	failed := waitChatLogs(t, before.Model, 1)[0]
	if failed.ProviderName != "primary-provider" || !strings.Contains(failed.Error, "connection refused") {
		t.Errorf("unexpected fast failure: %+v", failed)
	}
}

package service

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/atopos31/llmio/consts"
	"github.com/atopos31/llmio/models"
	"gorm.io/gorm"
)

func relayTestMeta(baseURL string) ProvidersWithMeta {
	return ProvidersWithMeta{
		ModelWithProviderMap: map[uint]models.ModelWithProvider{
			1: {Model: gorm.Model{ID: 1}, ProviderID: 1, ProviderModel: "relay-model"},
		},
		WeightItems: map[uint]int{1: 1},
		ProviderMap: map[uint]models.Provider{
			1: testOpenAIProvider(1, "relay-provider", baseURL),
		},
		MaxRetry: 1,
		TimeOut:  5,
		Strategy: consts.BalancerRotor,
	}
}

func runRelayChat(t *testing.T, meta ProvidersWithMeta, style string, stream bool) (*http.Response, error) {
	t.Helper()
	before := Before{
		Model:  "test-model",
		Stream: stream,
		raw:    []byte(balanceTestBody),
	}
	res, _, id, cancel, err := BalanceChat(context.Background(), time.Now(), style, before, meta, models.ReqMeta{}, NewBridgeNotes())
	if err == nil {
		t.Cleanup(func() {
			AbandonLog(id)
			cancel(nil)
			if res != nil && res.Body != nil {
				_ = res.Body.Close()
			}
		})
	}
	return res, err
}

func jsonRelayMeta(t *testing.T, status int, retryAfter, body string) ProvidersWithMeta {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if retryAfter != "" {
			w.Header().Set("Retry-After", retryAfter)
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(srv.Close)
	return relayTestMeta(srv.URL)
}

func checkRelayStatus(t *testing.T, err error, want int) *RelayError {
	t.Helper()
	if err == nil {
		t.Fatal("expected error")
	}
	relayErr, ok := errors.AsType[*RelayError](err)
	if !ok {
		t.Fatalf("err = %T %v, want *RelayError", err, err)
	}
	if relayErr.Status != want {
		t.Errorf("Status = %d, want %d", relayErr.Status, want)
	}
	return relayErr
}

func stalledRelayMeta(t *testing.T, status int) ProvidersWithMeta {
	t.Helper()
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if status != 0 {
			w.WriteHeader(status)
			if f, ok := w.(http.Flusher); ok {
				f.Flush()
			}
		}
		select {
		case <-release:
		case <-r.Context().Done():
		case <-time.After(3 * time.Second):
		}
	}))
	t.Cleanup(func() {
		close(release)
		srv.Close()
	})
	return relayTestMeta(srv.URL)
}

func checkRelayTimeout(t *testing.T, meta ProvidersWithMeta, limit time.Duration) {
	t.Helper()
	start := time.Now()
	_, err := runRelayChat(t, meta, consts.StyleOpenAI, false)
	elapsed := time.Since(start)
	checkRelayStatus(t, err, http.StatusGatewayTimeout)
	if elapsed > limit {
		t.Fatalf("relay took %v, want at most %v", elapsed, limit)
	}
}

func TestRelaySuccessStatusBoundaries(t *testing.T) {
	tests := []struct {
		name                    string
		status                  int
		protected, subscription bool
		bridged                 bool
		want                    bool
	}{
		{name: "200 protected", status: http.StatusOK, protected: true, want: true},
		{name: "201 protected", status: http.StatusCreated, protected: true, want: false},
		{name: "202 protected", status: http.StatusAccepted, protected: true, want: false},
		{name: "201 ordinary same protocol", status: http.StatusCreated, want: true},
		{name: "202 ordinary same protocol", status: http.StatusAccepted, want: true},
		{name: "201 subscription", status: http.StatusCreated, subscription: true, want: false},
		{name: "201 bridged", status: http.StatusCreated, bridged: true, want: false},
		{name: "204 ordinary", status: http.StatusNoContent, want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := relaySuccessStatus(tt.status, tt.protected, tt.subscription, tt.bridged); got != tt.want {
				t.Fatalf("relaySuccessStatus = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestBalanceChatAcceptsCreatedAndAcceptedSameProtocol(t *testing.T) {
	setupBalanceTestDB(t)
	for _, status := range []int{http.StatusCreated, http.StatusAccepted} {
		t.Run(fmt.Sprintf("status-%d", status), func(t *testing.T) {
			meta := jsonRelayMeta(t, status, "", `{"ok":true}`)
			res, err := runRelayChat(t, meta, consts.StyleOpenAI, false)
			if err != nil {
				t.Fatalf("BalanceChat: %v", err)
			}
			if res.StatusCode != status {
				t.Fatalf("status = %d, want %d", res.StatusCode, status)
			}
			body, err := io.ReadAll(res.Body)
			if err != nil || string(body) != `{"ok":true}` {
				t.Fatalf("body = %q, err = %v", body, err)
			}
		})
	}
}

func TestBalanceChatRelayErrorStatuses(t *testing.T) {
	setupBalanceTestDB(t)
	tests := []struct {
		name           string
		status         int
		retryAfter     string
		wantStatus     int
		wantRetryAfter string
	}{
		{name: "bad request", status: http.StatusBadRequest, wantStatus: http.StatusBadRequest},
		{name: "unprocessable", status: http.StatusUnprocessableEntity, wantStatus: http.StatusUnprocessableEntity},
		{name: "rate limited", status: http.StatusTooManyRequests, retryAfter: "7", wantStatus: http.StatusTooManyRequests, wantRetryAfter: "7"},
		{name: "unsafe retry-after", status: http.StatusTooManyRequests, retryAfter: "1\r\nX-Injected: yes", wantStatus: http.StatusTooManyRequests},
		{name: "oversized retry-after", status: http.StatusTooManyRequests, retryAfter: "99999999999", wantStatus: http.StatusTooManyRequests},
		{name: "upstream unauthorized", status: http.StatusUnauthorized, wantStatus: http.StatusBadGateway},
		{name: "upstream forbidden", status: http.StatusForbidden, wantStatus: http.StatusBadGateway},
		{name: "upstream proxy auth", status: http.StatusProxyAuthRequired, wantStatus: http.StatusBadGateway},
		{name: "upstream 5xx", status: http.StatusInternalServerError, wantStatus: http.StatusBadGateway},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			body := fmt.Sprintf(`{"error":"upstream-%d"}`, tt.status)
			meta := jsonRelayMeta(t, tt.status, tt.retryAfter, body)
			_, err := runRelayChat(t, meta, consts.StyleOpenAI, false)
			relayErr := checkRelayStatus(t, err, tt.wantStatus)
			if relayErr.RetryAfter != tt.wantRetryAfter {
				t.Errorf("RetryAfter = %q, want %q", relayErr.RetryAfter, tt.wantRetryAfter)
			}
			if !strings.Contains(err.Error(), fmt.Sprintf("status: %d, body:", tt.status)) {
				t.Errorf("Error() = %q, want original upstream diagnostic", err.Error())
			}
		})
	}
}

func TestBalanceChatRelayErrorNetworkAndTimeout(t *testing.T) {
	setupBalanceTestDB(t)

	t.Run("network failure", func(t *testing.T) {
		bad := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
		url := bad.URL
		bad.Close()

		_, err := runRelayChat(t, relayTestMeta(url), consts.StyleOpenAI, false)
		checkRelayStatus(t, err, http.StatusBadGateway)
	})

	t.Run("header timeout", func(t *testing.T) {
		meta := stalledRelayMeta(t, 0)
		meta.TimeOut = 1
		checkRelayTimeout(t, meta, 2*time.Second)
	})
}

func TestBalanceChatRelayErrorEmptyPool(t *testing.T) {
	setupBalanceTestDB(t)
	meta := relayTestMeta("http://127.0.0.1:1")
	meta.WeightItems = map[uint]int{}
	meta.ModelWithProviderMap = map[uint]models.ModelWithProvider{}
	meta.ProviderMap = map[uint]models.Provider{}

	_, err := runRelayChat(t, meta, consts.StyleOpenAI, false)
	checkRelayStatus(t, err, http.StatusServiceUnavailable)
}

func TestBalanceChatErrorBodyReadBounded(t *testing.T) {
	setupBalanceTestDB(t)
	for _, tc := range []struct {
		name    string
		timeout int
	}{
		{name: "within remaining budget", timeout: 1},
		{name: "zero timeout uses short deadline", timeout: 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			meta := stalledRelayMeta(t, http.StatusServiceUnavailable)
			meta.TimeOut = tc.timeout
			checkRelayTimeout(t, meta, 2500*time.Millisecond)
		})
	}
}

func TestBalanceChatRetryHeaderUsesRemainingBudget(t *testing.T) {
	setupBalanceTestDB(t)
	var calls int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		n := atomic.AddInt32(&calls, 1)
		time.Sleep(600 * time.Millisecond)
		if n == 1 {
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = io.WriteString(w, `{"error":"slow-limited"}`)
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, `{"ok":true}`)
	}))
	t.Cleanup(srv.Close)

	meta := relayTestMeta(srv.URL)
	meta.MaxRetry = 2
	meta.TimeOut = 1
	checkRelayTimeout(t, meta, 1500*time.Millisecond)
}

func TestBalanceChatErrorMatcherReplaysSampledHead(t *testing.T) {
	setupBalanceTestDB(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		w.WriteHeader(http.StatusOK)
		f, _ := w.(http.Flusher)
		_, _ = io.WriteString(w, "HEAD-")
		if f != nil {
			f.Flush()
		}
		time.Sleep(errorMatcherStreamBudget + 150*time.Millisecond)
		_, _ = io.WriteString(w, "TAIL")
		if f != nil {
			f.Flush()
		}
	}))
	t.Cleanup(srv.Close)

	meta := relayTestMeta(srv.URL)
	p := meta.ProviderMap[1]
	p.ErrorMatcher = "quota exceeded"
	meta.ProviderMap[1] = p

	res, err := runRelayChat(t, meta, consts.StyleOpenAI, true)
	if err != nil {
		t.Fatalf("BalanceChat: %v", err)
	}
	body, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	if string(body) != "HEAD-TAIL" {
		t.Fatalf("body = %q, want sampled head replayed before remaining body", body)
	}
}

func TestBalanceChatDecisionInputErrorNotRelayError(t *testing.T) {
	setupBalanceTestDB(t)
	meta := jsonRelayMeta(t, http.StatusBadRequest, "", `{"error":{"message":"bad decision input"}}`)
	_, err := runRelayChat(t, meta, consts.StyleOpenAIDecisions, false)
	var inputErr *DecisionInputError
	if !errors.As(err, &inputErr) {
		t.Fatalf("err = %T %v, want *DecisionInputError", err, err)
	}
	var relayErr *RelayError
	if errors.As(err, &relayErr) {
		t.Fatalf("DecisionInputError must not be wrapped as RelayError: %v", err)
	}
}

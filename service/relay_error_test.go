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
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(status)
				_, _ = io.WriteString(w, `{"ok":true}`)
			}))
			t.Cleanup(srv.Close)

			res, err := runRelayChat(t, relayTestMeta(srv.URL), consts.StyleOpenAI, false)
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
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				if tt.retryAfter != "" {
					w.Header().Set("Retry-After", tt.retryAfter)
				}
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(tt.status)
				_, _ = fmt.Fprintf(w, `{"error":"upstream-%d"}`, tt.status)
			}))
			t.Cleanup(srv.Close)

			_, err := runRelayChat(t, relayTestMeta(srv.URL), consts.StyleOpenAI, false)
			if err == nil {
				t.Fatal("expected error")
			}
			var relayErr *RelayError
			if !errors.As(err, &relayErr) {
				t.Fatalf("err = %T %v, want *RelayError", err, err)
			}
			if relayErr.Status != tt.wantStatus {
				t.Errorf("Status = %d, want %d", relayErr.Status, tt.wantStatus)
			}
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
		var relayErr *RelayError
		if !errors.As(err, &relayErr) {
			t.Fatalf("err = %T %v, want *RelayError", err, err)
		}
		if relayErr.Status != http.StatusBadGateway {
			t.Fatalf("Status = %d, want 502", relayErr.Status)
		}
	})

	t.Run("header timeout", func(t *testing.T) {
		release := make(chan struct{})
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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

		meta := relayTestMeta(srv.URL)
		meta.TimeOut = 1
		start := time.Now()
		_, err := runRelayChat(t, meta, consts.StyleOpenAI, false)
		elapsed := time.Since(start)
		var relayErr *RelayError
		if !errors.As(err, &relayErr) {
			t.Fatalf("err = %T %v, want *RelayError", err, err)
		}
		if relayErr.Status != http.StatusGatewayTimeout {
			t.Fatalf("Status = %d, want 504", relayErr.Status)
		}
		if elapsed > 2*time.Second {
			t.Fatalf("header timeout took %v, want bounded by TimeOut", elapsed)
		}
	})
}

func TestBalanceChatRelayErrorEmptyPool(t *testing.T) {
	setupBalanceTestDB(t)
	meta := relayTestMeta("http://127.0.0.1:1")
	meta.WeightItems = map[uint]int{}
	meta.ModelWithProviderMap = map[uint]models.ModelWithProvider{}
	meta.ProviderMap = map[uint]models.Provider{}

	_, err := runRelayChat(t, meta, consts.StyleOpenAI, false)
	var relayErr *RelayError
	if !errors.As(err, &relayErr) {
		t.Fatalf("err = %T %v, want *RelayError", err, err)
	}
	if relayErr.Status != http.StatusServiceUnavailable {
		t.Fatalf("Status = %d, want 503", relayErr.Status)
	}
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
			release := make(chan struct{})
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusServiceUnavailable)
				if f, ok := w.(http.Flusher); ok {
					f.Flush()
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

			meta := relayTestMeta(srv.URL)
			meta.TimeOut = tc.timeout
			start := time.Now()
			_, err := runRelayChat(t, meta, consts.StyleOpenAI, false)
			elapsed := time.Since(start)
			var relayErr *RelayError
			if !errors.As(err, &relayErr) {
				t.Fatalf("err = %T %v, want *RelayError", err, err)
			}
			if relayErr.Status != http.StatusGatewayTimeout {
				t.Fatalf("Status = %d, want 504", relayErr.Status)
			}
			if elapsed > 2500*time.Millisecond {
				t.Fatalf("error body read took %v, want bounded short deadline", elapsed)
			}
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
	start := time.Now()
	_, err := runRelayChat(t, meta, consts.StyleOpenAI, false)
	elapsed := time.Since(start)
	var relayErr *RelayError
	if !errors.As(err, &relayErr) {
		t.Fatalf("err = %T %v, want *RelayError", err, err)
	}
	if relayErr.Status != http.StatusGatewayTimeout {
		t.Fatalf("Status = %d, want 504", relayErr.Status)
	}
	if elapsed > 1500*time.Millisecond {
		t.Fatalf("retry header wait took %v, want remaining budget", elapsed)
	}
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
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(w, `{"error":{"message":"bad decision input"}}`)
	}))
	t.Cleanup(srv.Close)

	_, err := runRelayChat(t, relayTestMeta(srv.URL), consts.StyleOpenAIDecisions, false)
	var inputErr *DecisionInputError
	if !errors.As(err, &inputErr) {
		t.Fatalf("err = %T %v, want *DecisionInputError", err, err)
	}
	var relayErr *RelayError
	if errors.As(err, &relayErr) {
		t.Fatalf("DecisionInputError must not be wrapped as RelayError: %v", err)
	}
}

package service

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// RelayError is the terminal error returned to ordinary relay requests when the
// candidate pool is empty or all attempts fail.
//
// Status is the client-facing HTTP status; RetryAfter is a sanitized
// delta-seconds value from the final 429 response, if any. Error() keeps
// the original diagnostic message so logs and clients do not gain new upstream
// body exposure.
type RelayError struct {
	Status     int
	RetryAfter string
	message    string
}

func (e *RelayError) Error() string {
	if e == nil {
		return ""
	}
	return e.message
}

// relayFailure records the classification metadata of the last failed attempt.
type relayFailure struct {
	status     int
	retryAfter string
	timedOut   bool
}

const maxSafeRetryAfterSeconds = 86400

// sanitizeRetryAfter accepts only a bounded non-negative delta-seconds value.
// Arbitrary upstream header text (including dates, signs, or injected lines)
// is dropped rather than reflected to clients.
func sanitizeRetryAfter(v string) string {
	v = strings.TrimSpace(v)
	if v == "" || len(v) > 10 {
		return ""
	}
	for i := 0; i < len(v); i++ {
		if v[i] < '0' || v[i] > '9' {
			return ""
		}
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 0 || n > maxSafeRetryAfterSeconds {
		return ""
	}
	return strconv.Itoa(n)
}

func isTimeoutFailure(err error) bool {
	if errors.Is(err, errResponseHeaderTimeout) ||
		errors.Is(err, errResponseBodyTimeout) ||
		errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	var netErr net.Error
	return errors.As(err, &netErr) && netErr.Timeout()
}

func relayErrorStatus(f relayFailure) int {
	// Supplier credential failures must not look like local auth failures:
	// clients might otherwise discard and replace their own API key.
	switch f.status {
	case http.StatusUnauthorized, http.StatusForbidden, http.StatusProxyAuthRequired:
		return http.StatusBadGateway
	}
	if f.status >= 400 && f.status <= 499 {
		return f.status
	}
	if f.timedOut {
		return http.StatusGatewayTimeout
	}
	return http.StatusBadGateway
}

func newRelayError(message string, failure relayFailure, hasFailure bool) *RelayError {
	status := http.StatusServiceUnavailable
	retryAfter := ""
	if hasFailure {
		status = relayErrorStatus(failure)
		if status == http.StatusTooManyRequests {
			retryAfter = sanitizeRetryAfter(failure.retryAfter)
		}
	}
	return &RelayError{Status: status, RetryAfter: retryAfter, message: message}
}

// 已派发的订阅及隐私请求保留原错误路径；派发前空池统一视为不可用。
func makeTerminalError(message string, failure relayFailure, hasFailure, relay bool) error {
	if !relay {
		return errors.New(message)
	}
	return newRelayError(message, failure, hasFailure)
}

// relaySuccessStatus reports whether an upstream response is a successful
// relay result. 201/202 are accepted only on ordinary same-protocol paths;
// protected, subscription and bridged paths keep their 200-only contract.
func relaySuccessStatus(status int, protected, subscription, bridged bool) bool {
	if status == http.StatusOK {
		return true
	}
	return !protected && !subscription && !bridged &&
		(status == http.StatusCreated || status == http.StatusAccepted)
}

// errorBodyReadTimeout bounds reading a non-success upstream response body.
// It is independent from the request-wide retry budget, and is shortened when
// less budget remains.
const errorBodyReadTimeout = time.Second

var errResponseBodyTimeout = errors.New("timeout reading upstream error body")

// readErrorBody reads up to errorBodyLimit bytes from a non-success response
// within the shorter of errorBodyReadTimeout and the remaining request budget.
// Canceling the attempt context unblocks a stalled upstream body read.
func readErrorBody(body io.Reader, cancel context.CancelCauseFunc, deadline time.Time) ([]byte, error) {
	timeout := errorBodyReadTimeout
	if !deadline.IsZero() {
		timeout = min(timeout, time.Until(deadline))
		if timeout <= 0 {
			cancel(errResponseBodyTimeout)
			return nil, errResponseBodyTimeout
		}
	}

	timer := time.AfterFunc(timeout, func() {
		cancel(errResponseBodyTimeout)
	})
	data, err := io.ReadAll(io.LimitReader(body, errorBodyLimit))
	// 完整读取优先。计时器只取消本次失败的请求，不影响下一次重试。
	if !timer.Stop() && err != nil {
		return data, errResponseBodyTimeout
	}
	return data, err
}

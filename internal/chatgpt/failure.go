package chatgpt

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"time"

	"github.com/atopos31/llmio/internal/planbridge"
)

// Remember where a failure occurred: the same public errors also occur after
// an SSE stream has started, when trying another provider would replay work.
type routeRejection struct{ error }

func (e routeRejection) Unwrap() error { return e.error }

type admissionDenied struct{ error }

func (e admissionDenied) Unwrap() error { return e.error }

// AdmissionDenied identifies local refusals before an inference POST.
// Unlike an HTTP rejection this does not spend the model's dispatch budget.
func AdmissionDenied(err error) bool {
	var denied admissionDenied
	return errors.As(err, &denied) || errors.Is(err, ErrBusy) || errors.Is(err, ErrFastBusy)
}

// CanFailover allows a different configured route, not a change of tier.
func CanFailover(err error) bool {
	var rejected routeRejection
	return errors.As(err, &rejected) || AdmissionDenied(err) || errors.Is(err, ErrFastRejected)
}

var (
	ErrExhausted   = errors.New("ChatGPT usage exhausted; manually recheck the subscription")
	ErrTemporary   = errors.New("ChatGPT usage temporarily unavailable")
	ErrBusy        = fmt.Errorf("local ChatGPT concurrency busy: %w", ErrLimited)
	ErrIdleTimeout = errors.New("ChatGPT upstream data idle timeout")
)

type responseOptions struct {
	includeUsage bool
	onIncomplete func(string)
	onUsage      func(planbridge.AggregateUsage)
	onFailure    func(error)
}

type responseOptionsKey struct{}

type routeHealthKey struct{}

// WithRouteHealth observes definitive subscription outcomes only. HTTP
// rejections are handled separately by the caller before any stream starts.
func WithRouteHealth(ctx context.Context, report func(healthy bool)) context.Context {
	return context.WithValue(ctx, routeHealthKey{}, report)
}

// WithResponseOptions carries the original client's preferences across request conversion.
func WithResponseOptions(ctx context.Context, includeUsage bool, onIncomplete func(string), onUsage func(planbridge.AggregateUsage), onFailure func(error)) context.Context {
	return context.WithValue(ctx, responseOptionsKey{}, responseOptions{includeUsage, onIncomplete, onUsage, onFailure})
}

var requestIDPattern = regexp.MustCompile(`^(req_)?[a-fA-F0-9]{32}$`)

func safeRequestID(id string) string {
	if requestIDPattern.MatchString(id) {
		return id
	}
	return ""
}

func safeParam(param string) string {
	switch param {
	case "model", "input", "messages", "instructions", "tools", "tool_choice", "parallel_tool_calls",
		"max_output_tokens", "max_tokens", "max_completion_tokens", "temperature", "top_p",
		"reasoning", "reasoning.effort", "text", "text.format", "store", "stream", "stream_options", "service_tier":
		return param
	}
	return ""
}

func safeCode(code string) string {
	switch code {
	case "usage_limit_exceeded", "usage_unavailable", "user_unavailable", "rate_limit_exceeded",
		"subscription_sharing_usage_limit_exceeded", "subscription_sharing_usage_unavailable",
		"subscription_sharing_user_unavailable", "subscription_sharing_invalid_user", "subscription_sharing_unsupported_capability",
		"subscription_sharing_user_not_eligible", "subscription_sharing_route_not_supported",
		"chatpass_v2_scope_not_authorized", "chatpass_v2_invalid_authorization_context",
		"invalid_authentication", "invalid_api_key", "invalid_token", "token_expired",
		"unsupported_parameter", "unsupported_value", "invalid_request_error", "invalid_value",
		"context_length_exceeded", "model_not_found", "server_error":
		return code
	}
	return ""
}

func classify(status int, code string) error {
	switch {
	case status == 401 || code == "subscription_sharing_invalid_user":
		return ErrUnavailable
	case code == "subscription_sharing_unsupported_capability":
		return ErrInvalid
	case code == "usage_limit_exceeded" || code == "subscription_sharing_usage_limit_exceeded":
		return ErrExhausted
	case code == "usage_unavailable" || code == "user_unavailable" ||
		code == "subscription_sharing_usage_unavailable" || code == "subscription_sharing_user_unavailable":
		return ErrTemporary
	case status == 429 || code == "rate_limit_exceeded":
		return ErrLimited
	case status == 403 || code == "subscription_sharing_user_not_eligible" || code == "subscription_sharing_route_not_supported" ||
		code == "chatpass_v2_scope_not_authorized" || code == "chatpass_v2_invalid_authorization_context":
		return ErrRestricted
	case code == "invalid_authentication" || code == "invalid_api_key" || code == "invalid_token" || code == "token_expired":
		return ErrUnavailable
	case status == 400 || status == 422 || code == "unsupported_parameter" || code == "unsupported_value" ||
		code == "invalid_request_error" || code == "invalid_value" || code == "context_length_exceeded" || code == "model_not_found":
		return ErrInvalid
	default:
		return ErrResponse
	}
}

func retryAt(header string, temporary bool) time.Time {
	now := time.Now()
	wait := now.Add(time.Minute)
	if n, err := strconv.ParseUint(header, 10, 32); err == nil {
		wait = now.Add(time.Duration(n) * time.Second)
	} else if d, err := http.ParseTime(header); err == nil {
		wait = d
	}
	if !wait.After(now) {
		wait = now.Add(time.Minute)
	}
	if temporary && wait.After(now.Add(15*time.Minute)) {
		wait = now.Add(15 * time.Minute)
	}
	return wait.UTC()
}

// Both HTTP and terminal SSE errors enter here. Only plan decisions survive
// token rotation; no decision survives a change of grant.
func (m *Manager) failure(session context.Context, token string, status int, code, param, requestID, retry string, rotating bool) error {
	code = safeCode(code)
	result := classify(status, code)
	plan := result == ErrLimited || result == ErrExhausted || result == ErrTemporary ||
		(result == ErrRestricted && code == "subscription_sharing_user_not_eligible")
	m.mu.Lock()
	defer m.mu.Unlock()
	a := m.data
	if session != m.session || (!plan && (token != a.Credentials.AccessToken || a.View.Status == "reauthorize")) {
		return result
	}
	switch result {
	case ErrUnavailable:
		a.Rejected = true
		if !rotating {
			a.View.Status = "reauthorize"
		}
	case ErrRestricted:
		switch code {
		case "subscription_sharing_user_not_eligible", "chatpass_v2_scope_not_authorized", "chatpass_v2_invalid_authorization_context":
			a.Restricted = true
			m.planRevision++
		}
	case ErrExhausted:
		a.Exhausted = true
		m.planRevision++
	case ErrLimited, ErrTemporary:
		if wait := retryAt(retry, result == ErrTemporary); wait.After(a.View.RetryAt) {
			a.View.RetryAt = wait
			a.Temporary = result == ErrTemporary
		}
	}
	action := "upstream_sse"
	if status != 200 {
		action = "upstream_" + strconv.Itoa(status)
	}
	a.note(action)
	event := &a.View.Events[0]
	event.Code, event.Param, event.RequestID = code, safeParam(param), safeRequestID(requestID)
	m.protect(a)
	return result
}

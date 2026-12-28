package chatgpt

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"time"

	"github.com/atopos31/llmio/internal/planbridge"
	"github.com/atopos31/llmio/internal/replay"
)

var (
	ErrFastBusy        = errors.New("ChatGPT Fast concurrency busy")
	ErrFastUnsupported = errors.New("ChatGPT Fast is not supported for this model")
	// Only an explicit HTTP parameter rejection can authorize a standard retry.
	ErrFastRejected   = fmt.Errorf("service_tier rejected: %w", ErrFastUnsupported)
	ErrFastRestricted = errors.New("ChatGPT Fast access restricted by plan or workspace")
	ErrFastExhausted  = errors.New("ChatGPT Fast allowance exhausted")
	ErrFastTemporary  = errors.New("ChatGPT Fast temporarily unavailable")
)

type tierKey struct{}
type tierOptions struct {
	fast     bool
	fallback bool
	onTier   func(string)
}

// WithTier is set after request validation; it is not a client-controlled header.
func WithTier(ctx context.Context, tier string, fallback bool, onTier func(string)) context.Context {
	return context.WithValue(ctx, tierKey{}, tierOptions{tier == "fast", fallback, onTier})
}

func declaredFast(raw json.RawMessage) string {
	var tiers []string
	if json.Unmarshal(raw, &tiers) == nil && (slices.Contains(tiers, "fast") || slices.Contains(tiers, "priority")) {
		return "declared"
	}
	return ""
}

func servedFast(actual string) string {
	switch actual {
	case "fast":
		return "verified"
	case "default":
		return "downgraded"
	default:
		return "unknown"
	}
}

// Observations are local to the active grant, not a durable account restriction.
type fastObservation struct {
	status   string
	until    time.Time
	revision uint64
}

var fastPauses = map[string]error{
	"temporary": ErrFastTemporary,
	"exhausted": ErrFastExhausted,
}

func (m *Manager) fastStateLocked(model string) fastObservation {
	v := m.fastEvidence[model]
	if !v.until.IsZero() && !time.Now().Before(v.until) {
		delete(m.fastEvidence, model)
		return fastObservation{}
	}
	return v
}

func (m *Manager) observeFast(t *boundTransport, status, retry string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.session != t.session {
		return
	}
	prev := m.fastStateLocked(t.model)
	recovered := t.probe && status == "verified" && prev.revision == t.probeRevision
	if !recovered && fastPauses[prev.status] != nil && status != "exhausted" && status != prev.status {
		return // A delayed response must not undo a newer pause.
	}
	m.fastRevision++
	v := fastObservation{status: status, revision: m.fastRevision}
	if status == "temporary" {
		v.until = retryAt(retry, true)
		if prev.until.After(v.until) {
			v.until = prev.until
		}
	}
	if m.fastEvidence == nil {
		m.fastEvidence = make(map[string]fastObservation)
	}
	m.fastEvidence[t.model] = v
}

// Only a complete, plain error envelope is safe to replay. In particular,
// usage, output, duplicate fields or contradictory signals are ambiguous.
// Struct decoding alone merges duplicate objects and folds key case.
func plainRejection(raw []byte) bool {
	fields, ok := replay.StrictError(raw)
	if !ok {
		return false
	}
	code, kind := fields["code"], fields["type"]
	if code != "" && kind != "" && kind != code && kind != "invalid_request_error" {
		return false
	}
	return fields["param"] == "" || fields["param"] == "service_tier"
}

func fastFailure(requested bool, status int, code, param string) error {
	if status == http.StatusUnauthorized {
		return nil
	}
	// Use explicit machine signals only. A generic 429 or plan-wide failure
	// still belongs to the account, even on a Fast request.
	switch code {
	case "fast_usage_limit_exceeded", "service_tier_usage_limit_exceeded":
		return ErrFastExhausted
	case "fast_unavailable", "service_tier_unavailable", "fast_rate_limit_exceeded":
		return ErrFastTemporary
	case "fast_not_allowed", "service_tier_not_allowed":
		return ErrFastRestricted
	}
	// Rejection of the parameter itself is not evidence against Fast unless
	// we actually requested it. In particular it never authorizes replay of
	// a standard request.
	if !requested {
		return nil
	}
	if code != "unsupported_service_tier" && code != "service_tier_not_supported" {
		if param != "service_tier" {
			return nil
		}
		switch code {
		case "rate_limit_exceeded":
			return ErrFastTemporary
		case "unsupported_parameter", "unsupported_value", "invalid_value", "subscription_sharing_unsupported_capability":
		default:
			return nil
		}
	}
	switch status {
	case 400, 422:
		return ErrFastRejected
	case 403:
		return ErrFastRestricted
	case 200:
		return ErrFastUnsupported
	}
	return nil
}

func fastErrorStatus(err error) string {
	switch {
	case errors.Is(err, ErrFastUnsupported):
		return "unsupported"
	case errors.Is(err, ErrFastRestricted):
		return "restricted"
	}
	for status, pause := range fastPauses {
		if errors.Is(err, pause) {
			return status
		}
	}
	return "unknown"
}

func (m *Manager) requestFailure(t *boundTransport, session context.Context, token string, status int, code, param, requestID, retry string, rotating bool, rejection []byte) error {
	if t != nil {
		if err := fastFailure(t.fast, status, code, param); err != nil {
			if err == ErrFastRejected && !plainRejection(rejection) {
				// An ambiguous error proves neither unsupported Fast nor safe replay.
				return ErrInvalid
			}
			m.observeFast(t, fastErrorStatus(err), retry)
			return err
		}
	}
	return m.failure(session, token, status, code, param, requestID, retry, rotating)
}

// TestFast is an explicit admin-only probe. Pin the grant before dispatch and
// reuse the normal transport, queue and credential protections. No user text,
// history, tool definitions or caller-selected URLs enter this request.
func (m *Manager) TestFast(ctx context.Context, authorized time.Time, model string) (string, error) {
	m.mu.Lock()
	t := boundTransport{manager: m, session: m.session, model: model, ProviderID: m.data.View.ProviderID, probe: true}
	if authorized.IsZero() || !authorized.Equal(m.data.View.AuthorizedAt) || t.checkLocked() != nil {
		m.mu.Unlock()
		return "unknown", ErrUnavailable
	}
	if m.probing {
		m.mu.Unlock()
		return "unknown", ErrFastBusy
	}
	m.probing = true
	t.probeRevision = m.fastStateLocked(model).revision
	m.mu.Unlock()
	defer func() {
		m.mu.Lock()
		m.probing = false
		m.mu.Unlock()
	}()
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	var terminalErr error
	var actual string
	ctx = WithResponseOptions(ctx, false, nil, nil, func(err error) { terminalErr = err })
	ctx = WithTier(ctx, "fast", false, func(tier string) { actual = tier })
	raw, _, _, err := planbridge.PrepareWithTier([]byte(`{"input":"Reply only with OK."}`), model, false, "fast")
	if err != nil {
		return "unknown", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, Base+"/responses", bytes.NewReader(raw))
	if err != nil {
		return "unknown", err
	}
	res, err := t.RoundTrip(req)
	if err == nil {
		_, err = io.Copy(io.Discard, res.Body)
		res.Body.Close()
		if terminalErr != nil {
			err = terminalErr
		}
	}
	if t.session.Err() != nil {
		return "unknown", ErrUnavailable
	}
	if err != nil {
		return fastErrorStatus(err), err
	}
	status := servedFast(actual)
	m.observeFast(&t, status, "")
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.session != t.session {
		return "unknown", ErrUnavailable
	}
	if current := m.fastStateLocked(model).status; fastPauses[current] != nil {
		return current, nil
	}
	return status, nil
}

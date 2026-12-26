package chatgpt

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/atopos31/llmio/internal/planbridge"
	"github.com/atopos31/llmio/internal/replay"
	"github.com/atopos31/llmio/internal/siwc"
)

var ErrLimited = errors.New("ChatGPT subscription rate limited")
var ErrForbidden = errors.New("ChatGPT requires an API key with full or explicit model access")
var ErrInvalid = errors.New("invalid ChatGPT request")
var ErrRestricted = errors.New("ChatGPT plan access restricted; check account eligibility and workspace policy")
var ErrResponse = errors.New("ChatGPT upstream response failed")

func denyRedirect(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

func (m *Manager) Sync(ctx context.Context) error {
	return m.syncCatalog(ctx, true)
}

func (m *Manager) syncCatalog(ctx context.Context, manual bool) error {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	m.mu.Lock()
	s, session, revision := m.data.status(), m.session, m.planRevision
	// Allow only an explicit catalog recheck while restricted. It never
	// clears an outstanding inference cooldown.
	paused := m.data.Restricted || m.data.Exhausted
	recheck := manual && paused
	if m.syncing || !s.Connected || s.Status == "reauthorize" || (!manual && paused) || (!recheck && s.RetryAt.After(time.Now())) {
		m.mu.Unlock()
		return ErrUnavailable
	}
	m.syncing = true
	m.mu.Unlock()
	unregister := context.AfterFunc(session, cancel)
	defer unregister()
	defer func() {
		m.mu.Lock()
		if m.session == session {
			m.syncing = false
		}
		m.mu.Unlock()
	}()
	req, err := http.NewRequestWithContext(ctx, "GET", Base+"/models", nil)
	if err != nil {
		return ErrUnavailable
	}
	res, err := m.send(req, s.ProviderID, session, nil, recheck)
	if err != nil {
		m.mu.Lock()
		defer m.mu.Unlock()
		a := m.data
		if session == m.session && a.status().Status == "connected" && !errors.Is(err, ErrLimited) {
			a.SyncFailed = true
			a.note("sync_failed")
			if saveErr := m.save(a); saveErr != nil {
				return saveErr
			}
		}
		return err
	}
	defer res.Body.Close()
	var list struct {
		Models []struct {
			Slug       string          `json:"slug"`
			Display    string          `json:"display_name"`
			Visibility string          `json:"visibility"`
			Tiers      json.RawMessage `json:"supported_service_tiers"`
		} `json:"models"`
	}
	err = json.NewDecoder(io.LimitReader(res.Body, 4<<20)).Decode(&list)
	m.mu.Lock()
	defer m.mu.Unlock()
	a := m.data
	if session != m.session || a.View.Status == "reauthorize" ||
		!a.View.Connected || a.View.ProviderID != s.ProviderID ||
		a.Credentials.AccessToken == "" || res.Request.Header.Get("Authorization") != "Bearer "+a.Credentials.AccessToken {
		return ErrUnavailable
	}
	if err != nil || list.Models == nil {
		a.SyncFailed = true
		a.note("sync_failed")
		if err := m.save(a); err != nil {
			return err
		}
		return ErrUnavailable
	}
	a.View.Models = nil
	for _, v := range list.Models {
		if v.Visibility == "list" && v.Slug != "" {
			a.View.Models = append(a.View.Models, Model{ID: v.Slug, Name: v.Display, FastStatus: declaredFast(v.Tiers)})
		}
	}
	a.SyncFailed = false
	if a.View.Status == "sync_failed" { // Records saved before catalog state was separated.
		a.View.Status = "connected"
	}
	if recheck && revision == m.planRevision {
		a.Restricted, a.Exhausted = false, false
	}
	a.Synced = time.Now().UTC()
	a.note("synced")
	return m.save(a)
}

func (m *Manager) send(req *http.Request, id uint, session context.Context, inference *boundTransport, recheck bool) (*http.Response, error) {
	token, err := m.sessionToken(req.Context(), session, id, "", false)
	if err != nil {
		return nil, admissionDenied{err}
	}
	client := http.Client{Transport: siwc.OfficialTransport(), CheckRedirect: denyRedirect}
	for attempt := 0; attempt < 2; attempt++ {
		// Check after every token acquisition: AfterFunc cancellation may still
		// be scheduled while logout and a new pairing have already completed.
		if session.Err() != nil {
			if attempt == 0 {
				return nil, admissionDenied{ErrUnavailable}
			}
			return nil, routeRejection{ErrUnavailable}
		}
		r := req.Clone(req.Context())
		r.Header = make(http.Header)
		if req.Body != nil {
			r.Body, err = req.GetBody()
			if err != nil {
				return nil, ErrUnavailable
			}
			r.Header.Set("Content-Type", "application/json")
			r.Header.Set("Accept", "text/event-stream")
		}
		r.Header.Set("Authorization", "Bearer "+token)
		// Token acquisition, including a 401 rotation, may have waited behind
		// another request that revoked access or exhausted the plan.
		m.mu.Lock()
		if session != m.session || m.data.Rejected || m.data.Credentials.AccessToken != token || m.data.View.Status == "reauthorize" {
			err = ErrUnavailable
		} else if inference != nil {
			err = inference.checkLocked()
		} else if !recheck && (m.data.Restricted || m.data.Exhausted || m.data.View.RetryAt.After(time.Now())) {
			err = ErrUnavailable
		}
		m.mu.Unlock()
		if err != nil {
			if r.Body != nil {
				r.Body.Close()
			}
			if attempt == 0 {
				return nil, admissionDenied{err}
			}
			return nil, routeRejection{err}
		}
		var timer *time.Timer
		if inference != nil {
			timer = time.AfterFunc(m.idleTimeout, inference.timeout)
		}
		res, err := client.Do(r)
		if timer != nil && !timer.Stop() {
			if res != nil {
				res.Body.Close()
			}
			return nil, ErrIdleTimeout
		}
		if err != nil {
			if req.Context().Err() != nil {
				return nil, req.Context().Err()
			}
			if inference != nil && replay.DialFailed(err) {
				return nil, routeRejection{ErrUnavailable}
			}
			return nil, ErrUnavailable
		}
		if inference != nil {
			body := &idleBody{Reader: res.Body, close: sync.OnceValue(res.Body.Close), wait: m.idleTimeout, timeout: inference.timeout}
			body.unregister = context.AfterFunc(req.Context(), func() { body.close() })
			res.Body = body
		}
		if res.StatusCode == http.StatusOK {
			res.Request = r
			return res, nil
		}
		if res.StatusCode == http.StatusUnauthorized {
			// Block the rejected bearer before waiting for an optional error
			// payload. Another request may already have rotated it.
			m.mu.Lock()
			a := m.data
			if session == m.session && token == a.Credentials.AccessToken && a.View.Status != "reauthorize" && !a.Rejected {
				a.Rejected = true
				m.protect(a)
			}
			m.mu.Unlock()
		}
		var denial struct {
			Error struct{ Code, Type, Param string }
		}
		var rejection []byte
		var body io.Reader = io.LimitReader(res.Body, 16<<10)
		routeFailure := res.StatusCode == 401 || res.StatusCode == 403 || res.StatusCode == 404 || res.StatusCode == 429 || res.StatusCode >= 500
		if inference != nil && (routeFailure || inference.fast && (res.StatusCode == 400 || res.StatusCode == 422)) {
			raw, readErr := io.ReadAll(io.LimitReader(res.Body, (16<<10)+1))
			if readErr == nil && len(raw) <= 16<<10 && replay.Rejection(res.StatusCode, res.Header.Get("Content-Type"), raw) {
				rejection = raw
			}
			body = bytes.NewReader(raw)
		}
		decodeErr := json.NewDecoder(body).Decode(&denial)
		res.Body.Close()
		if decodeErr != nil {
			denial.Error.Code, denial.Error.Type, denial.Error.Param = "", "", ""
		}
		if denial.Error.Code == "" {
			denial.Error.Code = denial.Error.Type
		}
		rotating := res.StatusCode == 401 && attempt == 0
		failure := m.requestFailure(inference, session, token, res.StatusCode, denial.Error.Code, denial.Error.Param,
			res.Header.Get("X-Request-Id"), res.Header.Get("Retry-After"), rotating, rejection)
		if errors.Is(decodeErr, ErrIdleTimeout) || context.Cause(req.Context()) == ErrIdleTimeout {
			return nil, ErrIdleTimeout
		}
		rejected := routeFailure && rejection != nil
		if rotating {
			if inference != nil && !rejected {
				return nil, failure
			}
			if inference != nil && (inference.fallback || inference.probe) {
				// The rejected bearer is blocked; the next request can refresh
				// it. Never spend a second POST on a fallback or manual probe.
				return nil, failure
			}
			token, err = m.sessionToken(req.Context(), session, id, token, false)
			if err != nil {
				return nil, routeRejection{err}
			}
			continue
		}
		if rejected {
			return nil, routeRejection{failure}
		}
		return nil, failure
	}
	return nil, ErrUnavailable
}

type boundTransport struct {
	manager       *Manager
	session       context.Context
	model         string
	ProviderID    uint
	DeviceID      uint
	Chat, Stream  bool
	fast, probe   bool
	fallback      bool
	probeRevision uint64
	timeout       func()
}

// Bind checks the model and captures its account session in one critical
// section, before the gateway starts preparing the body. Provider IDs survive
// logout and therefore cannot identify the authorized account on their own.
func (m *Manager) Bind(providerID, deviceID uint, model string, chat, stream bool) (http.RoundTripper, error) {
	tr, _, err := m.BindForLog(providerID, deviceID, model, chat, stream)
	return tr, err
}

// BindForLog captures the usage window timestamp under the same lock as
// grant replacement. Waiting for that lock may span a new authorization.
func (m *Manager) BindForLog(providerID, deviceID uint, model string, chat, stream bool) (http.RoundTripper, time.Time, error) {
	if m == nil || deviceID == 0 {
		return nil, time.Time{}, ErrUnavailable
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	t := boundTransport{manager: m, session: m.session, model: model, ProviderID: providerID, DeviceID: deviceID, Chat: chat, Stream: stream}
	if err := t.checkLocked(); err != nil {
		return nil, time.Time{}, err
	}
	return t, time.Now(), nil
}

// RouteAvailable is a local prefilter, not a grant. BindForLog still pins and
// checks the account at dispatch. Avoid building the management status (which
// copies the whole catalog and computes every model's Fast state) per request.
func (m *Manager) RouteAvailable(providerID uint, model string) bool {
	if m == nil {
		return false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	t := boundTransport{manager: m, session: m.session, ProviderID: providerID, model: model}
	return t.checkLocked() == nil
}

// Caller holds manager.mu. Use the same admission rules on either side of
// the queue, even if another request has just changed the account state.
func (t boundTransport) checkLocked() error {
	if t.session != t.manager.session {
		return ErrUnavailable
	}
	s := t.manager.data.status()
	if s.Status == "restricted" {
		return ErrRestricted
	}
	if s.Status == "exhausted" {
		return ErrExhausted
	}
	if !s.AllowsModel(t.ProviderID, t.model) {
		return ErrUnavailable
	}
	if s.Status == "limited" {
		return ErrLimited
	}
	if s.Status == "temporary" {
		return ErrTemporary
	}
	if t.fast && !t.probe {
		switch t.manager.fastStateLocked(t.model).status {
		case "exhausted":
			return ErrFastExhausted
		case "temporary":
			return ErrFastTemporary
		}
	}
	return nil
}

// Arm only while waiting for upstream bytes, never while downstream is slow.
type idleBody struct {
	io.Reader
	close      func() error
	unregister func() bool
	wait       time.Duration
	timeout    func()
}

func (b *idleBody) Read(p []byte) (int, error) {
	timer := time.AfterFunc(b.wait, b.timeout)
	n, err := b.Reader.Read(p)
	if !timer.Stop() {
		b.timeout()
		return n, ErrIdleTimeout
	}
	return n, err
}

func (b *idleBody) Close() error {
	b.unregister()
	return b.close()
}

type heldBody struct {
	io.ReadCloser
	release func()
	ctx     context.Context
	onIdle  func()
}

func (b *heldBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if context.Cause(b.ctx) == ErrIdleTimeout {
		b.onIdle()
	}
	return n, err
}

func (b *heldBody) Close() error {
	defer b.release()
	return b.ReadCloser.Close()
}

// RoundTrip receives a credential-free prepared request. Only the private
// upstream clone carries authorization. Never forward response headers.
func (t boundTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.Body != nil {
		defer req.Body.Close()
	}
	m, session := t.manager, t.session
	if m == nil || req.URL.String() != Base+"/responses" || req.Method != "POST" || req.GetBody == nil {
		return nil, ErrUnavailable
	}
	if err := req.Context().Err(); err != nil {
		return nil, admissionDenied{err}
	}
	speed, _ := req.Context().Value(tierKey{}).(tierOptions)
	t.fast, t.fallback = speed.fast, speed.fallback
	m.mu.Lock()
	err := t.checkLocked()
	if err == nil && t.fast && m.fastActive >= m.fastLimit {
		err = ErrFastBusy
	}
	m.mu.Unlock()
	if err != nil {
		return nil, admissionDenied{err}
	}
	callCtx, stop := context.WithCancelCause(req.Context())
	t.timeout = func() { stop(ErrIdleTimeout) }
	unregister := context.AfterFunc(session, func() { stop(context.Canceled) })
	closeCall := func() { unregister(); stop(context.Canceled) }
	req = req.WithContext(callCtx)
	select {
	case m.queue <- struct{}{}:
	default:
		closeCall()
		return nil, ErrBusy
	}
	ctx, cancel := context.WithTimeout(req.Context(), m.queueTimeout)
	defer cancel()
	select {
	case m.slots <- struct{}{}:
		<-m.queue
	case <-ctx.Done():
		<-m.queue
		parentErr := callCtx.Err()
		closeCall()
		if parentErr != nil {
			return nil, admissionDenied{parentErr}
		}
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return nil, ErrBusy
		}
		return nil, admissionDenied{ctx.Err()}
	}
	m.mu.Lock()
	if err := t.checkLocked(); err != nil {
		m.mu.Unlock()
		<-m.slots
		closeCall()
		return nil, admissionDenied{err}
	}
	if m.perDevice > 0 && m.devices[t.DeviceID] >= m.perDevice {
		m.mu.Unlock()
		<-m.slots
		closeCall()
		return nil, ErrBusy
	}
	if t.fast {
		if m.fastActive >= m.fastLimit {
			m.mu.Unlock()
			<-m.slots
			closeCall()
			return nil, ErrFastBusy
		}
		m.fastActive++
	}
	m.devices[t.DeviceID]++
	m.mu.Unlock()
	release := sync.OnceFunc(func() {
		closeCall()
		m.mu.Lock()
		if t.fast {
			m.fastActive--
		}
		m.devices[t.DeviceID]--
		if m.devices[t.DeviceID] == 0 {
			delete(m.devices, t.DeviceID)
		}
		m.mu.Unlock()
		<-m.slots
	})
	res, err := m.send(req, t.ProviderID, session, &t, false)
	if err != nil {
		release()
		return nil, err
	}
	token := strings.TrimPrefix(res.Request.Header.Get("Authorization"), "Bearer ")
	requestID := safeRequestID(res.Header.Get("X-Request-Id"))
	res.Request = req
	res.Header = make(http.Header)
	res.Trailer = nil
	res.ContentLength = -1
	res.Header.Set("Content-Type", "application/json")
	if t.Stream {
		res.Header.Set("Content-Type", "text/event-stream")
	}
	opts, ok := callCtx.Value(responseOptionsKey{}).(responseOptions)
	if !ok {
		opts.includeUsage = true // compatibility for callers of Bind without options
	}
	report, _ := callCtx.Value(routeHealthKey{}).(func(bool))
	failed := false
	onFailure := func(code, param string) {
		failed = true
		// ErrResponse alone also covers unclassified errors. Only an explicit
		// server fault is evidence against the entire association.
		if report != nil && code == "server_error" && callCtx.Err() == nil {
			report(false)
		}
		err := m.requestFailure(&t, session, token, 200, code, param, requestID, "", false, nil)
		if opts.onFailure != nil {
			opts.onFailure(err)
		}
	}
	onIdle := sync.OnceFunc(func() {
		if opts.onFailure != nil {
			opts.onFailure(ErrIdleTimeout)
		}
	})
	context.AfterFunc(callCtx, release)
	onTier := func(actual string) {
		if t.fast && !t.probe && !failed {
			m.observeFast(&t, servedFast(actual), "")
		}
		if speed.onTier != nil {
			speed.onTier(actual)
		}
	}
	observer := planbridge.ResponseObserver{
		OnFailure: onFailure, OnIncomplete: opts.onIncomplete, OnUsage: opts.onUsage, OnTier: onTier,
	}
	if report != nil {
		observer.OnCompleted = func() {
			if callCtx.Err() == nil {
				report(true)
			}
		}
	}
	res.Body = &heldBody{planbridge.AdaptWithObserver(res.Body, t.Chat, t.Stream, opts.includeUsage, observer), release, callCtx, onIdle}
	return res, nil
}

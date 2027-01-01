package chatgpt

import (
	"bytes"
	"cmp"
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
	id, session, revision := m.data.View.ProviderID, m.session, m.planRevision
	// Allow only an explicit catalog recheck while restricted. It never
	// clears an outstanding inference cooldown.
	recheck := manual && m.data.planBlock() != ""
	if m.syncing || !m.data.syncAllowed(recheck) {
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
	res, err := m.send(req, id, session, nil, recheck)
	if err != nil {
		m.mu.Lock()
		defer m.mu.Unlock()
		if session == m.session && m.data.status().Status == "connected" && !errors.Is(err, ErrLimited) {
			return m.syncFailedLocked(err)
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
	const maxCatalogBytes = 4 << 20
	raw, err := io.ReadAll(io.LimitReader(res.Body, maxCatalogBytes+1))
	if err == nil && len(raw) <= maxCatalogBytes {
		err = json.Unmarshal(raw, &list)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	a := m.data
	if session != m.session || !a.View.granted() || a.View.ProviderID != id ||
		a.Credentials.AccessToken == "" || res.Request.Header.Get("Authorization") != "Bearer "+a.Credentials.AccessToken {
		return ErrUnavailable
	}
	if err != nil || list.Models == nil {
		return m.syncFailedLocked(ErrUnavailable)
	}
	a.View.Models = nil
	for _, v := range list.Models {
		if v.Visibility == "list" && v.Slug != "" {
			a.View.Models = append(a.View.Models, Model{ID: v.Slug, Name: v.Display, FastStatus: declaredFast(v.Tiers)})
		}
	}
	a.SyncFailed = false
	if recheck && revision == m.planRevision {
		a.Restricted, a.Exhausted = false, false
	}
	a.Synced = time.Now().UTC()
	a.note("synced")
	return m.save(a)
}

func (m *Manager) syncFailedLocked(cause error) error {
	a := m.data
	a.SyncFailed = true
	a.note("sync_failed")
	if err := m.save(a); err != nil {
		return err
	}
	return cause
}

func dispatchRefusal(attempt int, err error) error {
	if attempt == 0 {
		return admissionDenied{err}
	}
	return routeRejection{err}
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
			return nil, dispatchRefusal(attempt, ErrUnavailable)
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
		if !m.currentBearerLocked(session, token) || m.data.Rejected {
			err = ErrUnavailable
		} else if inference != nil {
			err = inference.checkLocked()
		} else if !m.data.syncAllowed(recheck) {
			err = ErrUnavailable
		}
		m.mu.Unlock()
		if err != nil {
			if r.Body != nil {
				r.Body.Close()
			}
			return nil, dispatchRefusal(attempt, err)
		}
		var timer *time.Timer
		if inference != nil {
			inference.applyCacheOptions(r)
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
			if m.currentBearerLocked(session, token) {
				m.rejectBearerLocked()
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
		code := cmp.Or(denial.Error.Code, denial.Error.Type)
		rotating := res.StatusCode == 401 && attempt == 0
		failure := m.requestFailure(inference, session, token, res.StatusCode, code, denial.Error.Param,
			res.Header.Get("X-Request-Id"), res.Header.Get("Retry-After"), rotating, rejection)
		if errors.Is(decodeErr, ErrIdleTimeout) || context.Cause(req.Context()) == ErrIdleTimeout {
			return nil, ErrIdleTimeout
		}
		rejected := routeFailure && rejection != nil
		if rotating {
			if inference != nil && (!rejected || inference.fallback || inference.probe) {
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
	authorizedAt  time.Time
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
	t.authorizedAt = m.data.View.AuthorizedAt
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
	if !s.AllowsModel(t.ProviderID, t.model) {
		return cmp.Or(planBlocks[s.Status], ErrUnavailable)
	}
	switch s.Status {
	case "limited":
		return ErrLimited
	case "temporary":
		return ErrTemporary
	}
	if t.fast && !t.probe {
		return fastPauses[t.manager.fastStateLocked(t.model).status]
	}
	return nil
}

func (t boundTransport) admit(reserve bool) error {
	m := t.manager
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := t.checkLocked(); err != nil {
		return admissionDenied{err}
	}
	if reserve && m.perDevice > 0 && m.devices[t.DeviceID] >= m.perDevice {
		return ErrBusy
	}
	if t.fast && m.fastLimit > 0 && m.fastActive >= m.fastLimit {
		if !reserve {
			return admissionDenied{ErrFastBusy}
		}
		return ErrFastBusy
	}
	if !reserve {
		return nil
	}
	if t.fast {
		m.fastActive++
	}
	m.active++
	m.devices[t.DeviceID]++
	return nil
}

func (t boundTransport) reserve(ctx context.Context) error {
	m := t.manager
	if m.slots == nil {
		return t.admit(true)
	}
	select {
	case m.queue <- struct{}{}:
	default:
		return ErrBusy
	}
	wait, cancel := context.WithTimeout(ctx, m.queueTimeout)
	defer cancel()
	select {
	case m.slots <- struct{}{}:
		<-m.queue
	case <-wait.Done():
		<-m.queue
		if err := ctx.Err(); err != nil {
			return admissionDenied{err}
		}
		return ErrBusy
	}
	if err := t.admit(true); err != nil {
		<-m.slots
		return err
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
	if err := t.admit(false); err != nil {
		return nil, err
	}
	callCtx, stop := context.WithCancelCause(req.Context())
	t.timeout = func() { stop(ErrIdleTimeout) }
	unregister := context.AfterFunc(session, func() { stop(context.Canceled) })
	closeCall := func() { unregister(); stop(context.Canceled) }
	req = req.WithContext(callCtx)
	if err := t.reserve(callCtx); err != nil {
		closeCall()
		return nil, err
	}
	release := sync.OnceFunc(func() {
		closeCall()
		m.mu.Lock()
		if t.fast {
			m.fastActive--
		}
		m.active--
		m.devices[t.DeviceID]--
		if m.devices[t.DeviceID] == 0 {
			delete(m.devices, t.DeviceID)
		}
		m.mu.Unlock()
		if m.slots != nil {
			<-m.slots
		}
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

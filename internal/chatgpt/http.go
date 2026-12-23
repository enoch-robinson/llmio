package chatgpt

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/atopos31/llmio/internal/planbridge"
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
	s, session := m.data.status(), m.session
	// Allow only an explicit catalog recheck while restricted. It never
	// clears an outstanding inference cooldown.
	recheck := manual && s.Status == "restricted"
	if m.syncing || !s.Connected || s.Status == "reauthorize" || (!manual && m.data.Restricted) || (!recheck && s.RetryAt.After(time.Now())) {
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
	res, err := m.send(req, s.ProviderID, session, nil)
	if err != nil {
		m.mu.Lock()
		defer m.mu.Unlock()
		a := m.data
		if session == m.session && a.View.Status == "connected" && !a.Restricted && !errors.Is(err, ErrLimited) {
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
			Slug       string `json:"slug"`
			Display    string `json:"display_name"`
			Visibility string `json:"visibility"`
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
			a.View.Models = append(a.View.Models, Model{v.Slug, v.Display})
		}
	}
	a.SyncFailed = false
	if a.View.Status == "sync_failed" { // Records saved before catalog state was separated.
		a.View.Status = "connected"
	}
	if manual && s.Status == "restricted" {
		a.Restricted = false
	}
	a.Synced = time.Now().UTC()
	a.note("synced")
	return m.save(a)
}

func (m *Manager) send(req *http.Request, id uint, session context.Context, inference *boundTransport) (*http.Response, error) {
	token, err := m.token(req.Context(), id, "")
	if err != nil {
		return nil, err
	}
	client := http.Client{Transport: siwc.OfficialTransport(), CheckRedirect: denyRedirect}
	for attempt := 0; attempt < 2; attempt++ {
		// Check after every token acquisition: AfterFunc cancellation may still
		// be scheduled while logout and a new pairing have already completed.
		if session.Err() != nil {
			return nil, ErrUnavailable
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
		if inference != nil {
			m.mu.Lock()
			err = inference.checkLocked()
			m.mu.Unlock()
			if err != nil {
				if r.Body != nil {
					r.Body.Close()
				}
				return nil, err
			}
		}
		res, err := client.Do(r)
		if err != nil {
			return nil, ErrUnavailable
		}
		if res.StatusCode == http.StatusOK {
			if inference != nil {
				m.observeResponse(inference.authorizedAt, res.Header)
			}
			res.Request = r
			return res, nil
		}
		var denial struct {
			Error struct {
				Code string `json:"code"`
			} `json:"error"`
		}
		if res.StatusCode == http.StatusForbidden {
			_ = json.NewDecoder(io.LimitReader(res.Body, 16<<10)).Decode(&denial)
		}
		res.Body.Close()
		if res.StatusCode == 401 && attempt == 0 {
			token, err = m.token(req.Context(), id, token)
			if err != nil {
				return nil, err
			}
			continue
		}
		m.mu.Lock()
		a := m.data
		// An eligibility decision and a cooldown belong to the grant, not
		// to the token used by a particular in-flight request. A stale 401
		// must still never invalidate a successful token rotation.
		planSignal := res.StatusCode == http.StatusTooManyRequests ||
			(res.StatusCode == http.StatusForbidden && denial.Error.Code == "subscription_sharing_user_not_eligible")
		if session == m.session && (planSignal || a.Credentials.AccessToken == token) && a.View.Status != "reauthorize" {
			switch res.StatusCode {
			case 401:
				a.View.Status = "reauthorize"
			case 403:
				// A route-specific 403 does not necessarily disable the account.
				switch denial.Error.Code {
				case "subscription_sharing_user_not_eligible", "chatpass_v2_scope_not_authorized", "chatpass_v2_invalid_authorization_context":
					a.Restricted = true
				}
			case 429:
				wait := time.Now().Add(time.Minute)
				h := res.Header.Get("Retry-After")
				if n, e := strconv.ParseUint(h, 10, 32); e == nil {
					wait = time.Now().Add(time.Duration(n) * time.Second)
				} else if d, e := http.ParseTime(h); e == nil {
					wait = d
				}
				if wait.After(a.View.RetryAt) {
					a.View.RetryAt = wait.UTC()
				}
			}
			a.note("upstream_" + strconv.Itoa(res.StatusCode))
			err = m.save(a)
		}
		m.mu.Unlock()
		if err != nil {
			return nil, err
		}
		if res.StatusCode == 429 {
			return nil, ErrLimited
		}
		if res.StatusCode == 403 {
			return nil, ErrRestricted
		}
		if res.StatusCode == 400 || res.StatusCode == 422 {
			return nil, ErrInvalid
		}
		return nil, ErrUnavailable
	}
	return nil, ErrUnavailable
}

type boundTransport struct {
	manager      *Manager
	session      context.Context
	authorizedAt time.Time
	model        string
	ProviderID   uint
	DeviceID     uint
	Chat, Stream bool
}

// Bind checks the model and captures its account session in one critical
// section, before the gateway starts preparing the body. Provider IDs survive
// logout and therefore cannot identify the authorized account on their own.
func (m *Manager) Bind(providerID, deviceID uint, model string, chat, stream bool) (http.RoundTripper, error) {
	if m == nil || deviceID == 0 {
		return nil, ErrUnavailable
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	t := boundTransport{manager: m, session: m.session, authorizedAt: m.data.View.AuthorizedAt, model: model, ProviderID: providerID, DeviceID: deviceID, Chat: chat, Stream: stream}
	if err := t.checkLocked(); err != nil {
		return nil, err
	}
	return t, nil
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
	if !s.AllowsModel(t.ProviderID, t.model) {
		return ErrUnavailable
	}
	if s.Status == "limited" {
		return ErrLimited
	}
	return nil
}

type heldBody struct {
	io.ReadCloser
	release func()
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
	m.mu.Lock()
	err := t.checkLocked()
	m.mu.Unlock()
	if err != nil {
		return nil, err
	}
	callCtx, stop := context.WithCancel(req.Context())
	unregister := context.AfterFunc(session, stop)
	closeCall := func() { unregister(); stop() }
	req = req.WithContext(callCtx)
	select {
	case m.queue <- struct{}{}:
	default:
		closeCall()
		return nil, ErrLimited
	}
	ctx, cancel := context.WithTimeout(req.Context(), m.queueTimeout)
	defer cancel()
	select {
	case m.slots <- struct{}{}:
		<-m.queue
	case <-ctx.Done():
		<-m.queue
		closeCall()
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return nil, ErrLimited
		}
		return nil, ctx.Err()
	}
	m.mu.Lock()
	if err := t.checkLocked(); err != nil {
		m.mu.Unlock()
		<-m.slots
		closeCall()
		return nil, err
	}
	if m.perDevice > 0 && m.devices[t.DeviceID] >= m.perDevice {
		m.mu.Unlock()
		<-m.slots
		closeCall()
		return nil, ErrLimited
	}
	m.devices[t.DeviceID]++
	m.mu.Unlock()
	release := sync.OnceFunc(func() {
		closeCall()
		m.mu.Lock()
		m.devices[t.DeviceID]--
		if m.devices[t.DeviceID] == 0 {
			delete(m.devices, t.DeviceID)
		}
		m.mu.Unlock()
		<-m.slots
	})
	res, err := m.send(req, t.ProviderID, session, &t)
	if err != nil {
		release()
		return nil, err
	}
	res.Request = req
	res.Header = make(http.Header)
	res.Trailer = nil
	res.ContentLength = -1
	res.Header.Set("Content-Type", "application/json")
	if t.Stream {
		res.Header.Set("Content-Type", "text/event-stream")
	}
	observer := &planbridge.Observer{
		OnEvent: func() { m.observeSSEEvent(t.authorizedAt) },
		OnQuota: func(windows []planbridge.QuotaWindow) { m.observeSSEQuota(t.authorizedAt, windows) },
	}
	res.Body = &heldBody{planbridge.AdaptWithObserver(res.Body, t.Chat, t.Stream, observer), release}
	return res, nil
}

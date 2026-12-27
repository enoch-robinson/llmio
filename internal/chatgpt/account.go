// Package chatgpt owns the single personal subscription on this gateway.
// Only the encrypted record is durable. Provider.Config never contains credentials.
package chatgpt

import (
	"cmp"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/atopos31/llmio/consts"
	"github.com/atopos31/llmio/internal/siwc"
	"github.com/atopos31/llmio/models"
	"github.com/google/uuid"
	"gorm.io/gorm"
)

const Base = "https://api.openai.com/v1"

var ErrUnavailable = errors.New("ChatGPT subscription unavailable")

type record struct {
	ID      uint `gorm:"primaryKey"`
	Version uint64
	Sealed  []byte
}

func (record) TableName() string { return "chatgpt_credentials" }

type Model struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	FastStatus string `json:"fast_status,omitempty"`
}
type Event struct {
	Time      time.Time `json:"time"`
	Action    string    `json:"action"`
	Code      string    `json:"code,omitempty"`
	Param     string    `json:"param,omitempty"`
	RequestID string    `json:"request_id,omitempty"`
}
type Status struct {
	Enabled        bool      `json:"enabled"`
	Connected      bool      `json:"connected"`
	Pairing        bool      `json:"pairing"`
	PairingStarted bool      `json:"pairing_started"`
	LocalPending   bool      `json:"local_pending"`
	Syncing        bool      `json:"syncing"`
	SyncedAt       time.Time `json:"synced_at,omitzero"`
	AuthorizedAt   time.Time `json:"authorized_at"`
	ProviderID     uint      `json:"provider_id"`
	Email          string    `json:"email"`
	ExpiresAt      time.Time `json:"expires_at"`
	LastRefresh    time.Time `json:"last_refresh"`
	Status         string    `json:"status"`
	KeyMode        string    `json:"key_mode,omitempty"`
	Models         []Model   `json:"models"`
	Events         []Event   `json:"events"`
	RetryAt        time.Time `json:"retry_at"`

	Active            int `json:"active"`
	Queued            int `json:"queued"`
	Concurrency       int `json:"concurrency"`
	QueueSize         int `json:"queue_size"`
	QueueSeconds      int `json:"queue_seconds"`
	DeviceConcurrency int `json:"device_concurrency"`
	IdleSeconds       int `json:"idle_seconds"`
	FastConcurrency   int `json:"fast_concurrency"`
	FastActive        int `json:"fast_active"`
}

func (s Status) granted() bool {
	return s.Connected && s.Status != "reauthorize"
}

// CatalogAvailable excludes grants that require explicit action to resume.
// A transient cooldown does not change model visibility.
func (s Status) CatalogAvailable() bool {
	return s.granted() && planBlocks[s.Status] == nil
}

var planBlocks = map[string]error{
	"restricted": ErrRestricted,
	"exhausted":  ErrExhausted,
}

// AllowsModel checks the last successfully fetched catalog. It never triggers
// discovery from the inference path or publishes an unlisted upstream model.
func (s Status) AllowsModel(providerID uint, model string) bool {
	return s.CatalogAvailable() && providerID == s.ProviderID &&
		slices.ContainsFunc(s.Models, func(v Model) bool { return v.ID == model })
}

type account struct {
	Host        string
	Credentials siwc.Credentials
	Synced      time.Time
	SyncFailed  bool
	Restricted  bool
	Exhausted   bool
	Temporary   bool
	Rejected    bool
	View        Status
}

func (a account) disconnected() account {
	return account{Host: a.Host, View: Status{Enabled: true, Status: "disconnected", Events: a.View.Events}}
}

func (a account) planBlock() string {
	if a.Restricted {
		return "restricted"
	}
	if a.Exhausted {
		return "exhausted"
	}
	return ""
}

func (a account) syncAllowed(recheck bool) bool {
	return a.View.granted() && (recheck || a.planBlock() == "" && !a.View.RetryAt.After(time.Now()))
}

func (a *account) note(action string) {
	a.View.Events = append([]Event{{Time: time.Now().UTC(), Action: action}}, a.View.Events...)
	a.View.Events = a.View.Events[:min(50, len(a.View.Events))]
}

type Manager struct {
	db           *gorm.DB
	key          cipher.AEAD
	keyMode      string
	mu           sync.Mutex
	data         account
	version      uint64
	pending      *pair
	refresh      func(context.Context, siwc.Credentials) (siwc.Credentials, error)
	refreshAfter time.Time
	refreshDelay time.Duration
	slots        chan struct{}
	queue        chan struct{}
	queueTimeout time.Duration
	idleTimeout  time.Duration
	perDevice    int
	devices      map[uint]int
	fastLimit    int
	fastActive   int
	fastEvidence map[string]fastObservation
	fastRevision uint64
	probing      bool
	session      context.Context
	endSession   context.CancelFunc
	// Serialize credential mutations, not status reads or stream cleanup.
	mutations    chan struct{}
	unsaved      bool
	dirty        bool
	planRevision uint64
	syncing      bool
}

// Default is initialized once at startup, before routes are served.
var Default *Manager

func Open(db *gorm.DB, admin bool) (*Manager, error) {
	return open(db, admin, "", false)
}

// OpenManaged enables automatic local key management when no explicit key is
// configured. An empty dir keeps automatic key generation disabled.
func OpenManaged(db *gorm.DB, admin bool, dir string) (*Manager, error) {
	return open(db, admin, dir, true)
}

func open(db *gorm.DB, admin bool, dir string, auto bool) (*Manager, error) {
	const env = "LLMIO_CREDENTIAL_ENCRYPTION_KEY"
	if !admin || strings.EqualFold(strings.TrimSpace(os.Getenv("LLMIO_CHATGPT_DISABLED")), "true") {
		return nil, nil
	}
	key := os.Getenv(env)
	if path := os.Getenv(env + "_FILE"); path != "" {
		b, err := os.ReadFile(path)
		if err != nil || key != "" {
			return nil, errors.New("invalid ChatGPT key file configuration")
		}
		key = strings.TrimSpace(string(b))
		if key == "" && auto {
			return nil, errors.New("invalid ChatGPT key file configuration")
		}
	}
	mode := ""
	var raw []byte
	if key != "" {
		var err error
		raw, err = base64.StdEncoding.DecodeString(key)
		if err != nil || len(raw) != 32 {
			return nil, errors.New("ChatGPT key must be 32 base64-encoded bytes")
		}
		mode = keyModeCustom
	} else if auto && dir != "" {
		if err := validateKeyDir(dir); err != nil {
			return nil, err
		}
		existing, err := hasCredentialRecord(db)
		if err != nil {
			return nil, err
		}
		raw, err = ensureAutoKey(dir, existing)
		if err != nil {
			return nil, err
		}
		mode = keyModeAuto
	} else {
		return nil, nil
	}
	if err := db.AutoMigrate(&record{}); err != nil {
		return nil, err
	}
	limits := []int{4, 20, 60, 0, 120, 0}
	for i, name := range []string{"CONCURRENCY", "QUEUE_SIZE", "QUEUE_SECONDS", "DEVICE_CONCURRENCY", "IDLE_SECONDS", "FAST_CONCURRENCY"} {
		if value := os.Getenv("LLMIO_CHATGPT_" + name); value != "" {
			n, err := strconv.Atoi(value)
			if err != nil || n < 1 || n > 1024 {
				return nil, fmt.Errorf("invalid LLMIO_CHATGPT_%s: expected 1..1024", name)
			}
			limits[i] = n
		}
	}
	m := &Manager{db: db, keyMode: mode, mutations: make(chan struct{}, 1), refresh: siwc.Refresh, slots: make(chan struct{}, limits[0]), queue: make(chan struct{}, limits[1]),
		queueTimeout: time.Duration(limits[2]) * time.Second, perDevice: limits[3], idleTimeout: time.Duration(limits[4]) * time.Second, devices: make(map[uint]int)}
	m.fastLimit = min(cap(m.slots), cmp.Or(limits[5], cap(m.slots)))
	m.session, m.endSession = context.WithCancel(context.Background())
	var err error
	m.key, err = newCipher(raw)
	if err != nil {
		return nil, err
	}
	var r record
	if err = db.Limit(1).Find(&r, 1).Error; err != nil {
		return nil, err
	}
	if r.ID == 0 {
		a := account{Host: "urn:uuid:" + uuid.NewString()}
		return m, m.save(a.disconnected())
	}
	m.version = r.Version
	if m.load(r, m.key) {
		return m, nil
	}
	// Offline rotation: provide the previous key for one restart only.
	if prev, e := base64.StdEncoding.DecodeString(os.Getenv(env + "_PREVIOUS")); e == nil && len(prev) == 32 {
		if old, e := newCipher(prev); e == nil && m.load(r, old) {
			return m, m.save(m.data)
		}
	}
	return nil, errors.New("cannot decrypt ChatGPT credentials; restore the original encryption key")
}

func newCipher(key []byte) (cipher.AEAD, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCMWithRandomNonce(block)
}
func aad(version uint64) []byte { return fmt.Appendf(nil, "llmio:chatgpt:1:%d", version) }
func (m *Manager) load(r record, key cipher.AEAD) bool {
	raw, err := key.Open(nil, nil, r.Sealed, aad(r.Version))
	return err == nil && json.Unmarshal(raw, &m.data) == nil
}

// Caller holds mu. Publish only after a successful version-checked write.
func (m *Manager) save(a account) error {
	raw, err := json.Marshal(a)
	if err != nil {
		return ErrUnavailable
	}
	v := m.version + 1
	r := record{1, v, m.key.Seal(nil, nil, raw, aad(v))}
	var result *gorm.DB
	if m.version == 0 {
		result = m.db.Create(&r)
	} else {
		result = m.db.Model(&record{}).Where("id = 1 AND version = ?", m.version).Updates(&r)
	}
	if result.Error != nil || result.RowsAffected != 1 {
		return ErrUnavailable
	}
	if m.data.View.Connected && (!a.View.Connected || !a.View.AuthorizedAt.Equal(m.data.View.AuthorizedAt)) {
		// A replacement grant also invalidates any in-flight catalog sync.
		m.endSession()
		m.fastEvidence = nil
		m.syncing = false
		m.session, m.endSession = context.WithCancel(context.Background())
	}
	m.version, m.data = v, a
	m.unsaved = false
	m.dirty = false
	return nil
}

// Unlike granting access, a protective state must take effect even when the
// database is unavailable. Run retries the same state without unblocking it.
func (m *Manager) protect(a account) {
	if m.unsaved {
		// Merge late grant decisions into the pending rotation. Persisting
		// its transient reauthorize marker would strand the new credentials.
		m.data = a
		m.retryRotationLocked()
		return
	}
	if m.save(a) != nil {
		m.data, m.dirty = a, true
	}
}

func (m *Manager) retryRotationLocked() {
	a := m.data
	a.View.Status = "connected"
	a.note("refresh_saved")
	_ = m.save(a) // On failure retain the blocked state and retry in Run.
}

func (m *Manager) beginMutation(ctx context.Context) error {
	select {
	case m.mutations <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
func (m *Manager) endMutation() { <-m.mutations }

// GuardRemoval closes the gap between checking the binding and deleting the
// provider. The returned release must be deferred until the deletion finishes.
func (m *Manager) GuardRemoval(id uint) (func(), bool) {
	if m == nil {
		return func() {}, true
	}
	m.mu.Lock()
	if m.data.View.Connected && m.data.View.ProviderID == id {
		m.mu.Unlock()
		return nil, false
	}
	return m.mu.Unlock, true
}

func (m *Manager) Status() Status {
	if m == nil {
		return Status{Status: "disabled", Models: []Model{}, Events: []Event{}}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	s := m.data.status()
	s.Active, s.Queued = len(m.slots), len(m.queue)
	s.FastActive, s.FastConcurrency = m.fastActive, m.fastLimit
	s.Models = append([]Model{}, s.Models...)
	for i, model := range s.Models {
		s.Models[i].FastStatus = cmp.Or(m.fastStateLocked(model.ID).status, model.FastStatus, "unknown")
	}
	s.Concurrency, s.QueueSize = cap(m.slots), cap(m.queue)
	s.QueueSeconds, s.IdleSeconds = int(m.queueTimeout/time.Second), int(m.idleTimeout/time.Second)
	s.DeviceConcurrency = m.perDevice
	s.KeyMode = m.keyMode
	s.SyncedAt = m.data.Synced
	s.Pairing = m.pending != nil && time.Now().Before(m.pending.until)
	s.PairingStarted = s.Pairing && m.pending.attempt != nil
	s.LocalPending = s.Pairing && m.pending.stopLocal != nil
	// The helper's finish handler starts the initial sync just after saving
	// the grant. Keep polling across that gap, including after a restart.
	s.Syncing = m.syncing || (s.Connected && s.Status == "connected" && m.data.Synced.IsZero())
	if s.Events == nil {
		s.Events = []Event{}
	}

	return s
}

// Catalog refreshes and rate limits must never override an invalid grant.
func (a account) status() Status {
	s := a.View
	switch block := a.planBlock(); {
	case !s.granted():
	case block != "":
		s.Status = block
	case s.RetryAt.After(time.Now()):
		s.Status = "limited"
		if a.Temporary {
			s.Status = "temporary"
		}
	case a.SyncFailed && s.Status == "connected":
		s.Status = "sync_failed"
	}
	return s
}

func (m *Manager) currentBearerLocked(session context.Context, token string) bool {
	return session == m.session && token == m.data.Credentials.AccessToken && m.data.View.Status != "reauthorize"
}

func (m *Manager) rejectBearerLocked() {
	a := m.data
	if !a.Rejected {
		a.Rejected = true
		m.protect(a)
	}
}

// Token refresh is serialized with reauthorization and logout. The caller's
// observed token prevents a burst of stale 401s from rotating credentials twice.
func (m *Manager) token(ctx context.Context, id uint, rejected string, manual bool) (string, error) {
	return m.sessionToken(ctx, nil, id, rejected, manual)
}

func (m *Manager) sessionToken(ctx, session context.Context, id uint, rejected string, manual bool) (string, error) {
	if m == nil {
		return "", ErrUnavailable
	}
	if err := m.beginMutation(ctx); err != nil {
		return "", err
	}
	defer m.endMutation()
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return "", err
	}
	a := m.data
	if (session != nil && session != m.session) || !a.View.granted() || id != a.View.ProviderID {
		return "", ErrUnavailable
	}
	c := a.Credentials
	if !a.Rejected && rejected != c.AccessToken && time.Until(c.ExpiresAt) > 2*time.Minute {
		return c.AccessToken, nil
	}
	after := m.refreshAfter
	if manual && m.refreshDelay > 30*time.Second {
		// Keep the original manual retry guard, even during a long outage.
		after = after.Add(30*time.Second - m.refreshDelay)
	}
	if time.Now().Before(after) {
		return "", ErrUnavailable
	}
	if !manual && rejected != "" && rejected == c.AccessToken {
		m.rejectBearerLocked()
	}
	// A client disconnect must not lose a newly rotated refresh token.
	refreshCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 20*time.Second)
	defer cancel()
	m.mu.Unlock()
	next, err := m.refresh(refreshCtx, c)
	m.mu.Lock()
	return m.finishRefreshLocked(c.AccessToken, next, err)
}

func (m *Manager) finishRefreshLocked(previous string, next siwc.Credentials, err error) (string, error) {
	a := m.data
	// Pairing and logout are serialized with refresh. A concurrent rejection
	// here applies to the old bearer, not a successful replacement.
	if err == nil && a.Rejected && (next.AccessToken == previous || next.AccessToken == "") {
		// A successful refresh response is not enough if it cannot replace
		// the rejected bearer. Preserve a rotated refresh token for recovery.
		a.Credentials.RefreshToken = next.RefreshToken
		err = ErrUnavailable
	}
	if err != nil {
		m.refreshDelay = min(15*time.Minute, max(30*time.Second, 2*m.refreshDelay))
		m.refreshAfter = time.Now().Add(m.refreshDelay)
		if a.View.Status == "reauthorize" || errors.Is(err, siwc.ErrReauthorize) {
			a.View.Status = "reauthorize"
		} else {
			a.View.Status = "refresh_failed"
		}
		a.note(a.View.Status)
		m.protect(a)
		return "", ErrUnavailable
	}
	m.refreshAfter, m.refreshDelay = time.Time{}, 0
	a.Credentials = next
	a.Rejected = false
	a.View.ExpiresAt = next.ExpiresAt
	a.View.LastRefresh = time.Now().UTC()
	a.View.Status = "connected"
	a.note("refreshed")
	if err := m.save(a); err != nil {
		// Keep the replacement, but do not dispatch until it is durable.
		a.View.Status = "reauthorize"
		a.note("refresh_save_failed")
		m.data = a
		m.unsaved = true
		return "", err
	}
	return next.AccessToken, nil
}

func (m *Manager) Refresh(ctx context.Context) error {
	m.mu.Lock()
	id, old, session := m.data.View.ProviderID, m.data.Credentials.AccessToken, m.session
	m.mu.Unlock()
	_, err := m.sessionToken(ctx, session, id, old, true)
	return err
}

func (m *Manager) Disconnect(ctx context.Context) error {
	if err := m.beginMutation(ctx); err != nil {
		return err
	}
	defer m.endMutation()
	m.mu.Lock()
	m.clearPairLocked()
	old := m.data
	a := old.disconnected()
	a.note("disconnected")
	if err := m.save(a); err != nil {
		m.mu.Unlock()
		return err
	}
	m.mu.Unlock()
	if old.View.Connected && siwc.Revoke(ctx, old.Credentials) != nil {
		m.mu.Lock()
		defer m.mu.Unlock()
		a.note("revoke_failed")
		if err := m.save(a); err != nil {
			return err
		}
		return errors.New("local credentials cleared; revoke access in ChatGPT settings")
	}
	return nil
}

func (m *Manager) Run(ctx context.Context) {
	t := time.NewTicker(time.Minute)
	defer t.Stop()
	for {
		m.mu.Lock()
		if m.unsaved {
			m.retryRotationLocked()
		} else if m.dirty {
			_ = m.save(m.data)
		}
		s, synced := m.data.status(), m.data.Synced
		if m.pending != nil && time.Now().After(m.pending.until) {
			m.clearPairLocked()
		}
		m.mu.Unlock()
		if s.CatalogAvailable() && !s.RetryAt.After(time.Now()) {
			if time.Since(synced) > 6*time.Hour {
				_ = m.syncCatalog(ctx, false)
			} else if time.Until(s.ExpiresAt) < 2*time.Minute {
				_, _ = m.token(ctx, s.ProviderID, "", false)
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

func (m *Manager) provider() (uint, error) {
	var p models.Provider
	err := m.db.Where("type = ?", consts.StyleChatGPT).FirstOrCreate(&p, models.Provider{
		Name: "ChatGPT OAuth", Type: consts.StyleChatGPT, Config: `{"base_url":"` + Base + `"}`,
	}).Error
	return p.ID, err
}

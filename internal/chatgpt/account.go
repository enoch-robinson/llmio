// Package chatgpt owns the single personal subscription on this gateway.
// Only the encrypted record is durable. Provider.Config never contains credentials.
package chatgpt

import (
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
	"sync/atomic"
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
	ID   string `json:"id"`
	Name string `json:"name"`
}
type Event struct {
	Time   time.Time `json:"time"`
	Action string    `json:"action"`
}
type Status struct {
	Enabled        bool      `json:"enabled"`
	Connected      bool      `json:"connected"`
	Pairing        bool      `json:"pairing"`
	PairingStarted bool      `json:"pairing_started"`
	LocalPending   bool      `json:"local_pending"`
	Syncing        bool      `json:"syncing"`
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
}

// AllowsModel checks the last successfully fetched catalog. It never triggers
// discovery from the inference path or publishes an unlisted upstream model.
func (s Status) AllowsModel(providerID uint, model string) bool {
	return s.Connected && s.Status != "reauthorize" && s.Status != "restricted" && providerID == s.ProviderID &&
		slices.ContainsFunc(s.Models, func(v Model) bool { return v.ID == model })
}

type account struct {
	Host        string
	Credentials siwc.Credentials
	Synced      time.Time
	SyncFailed  bool
	Restricted  bool
	View        Status
}

func (a *account) note(action string) {
	a.View.Events = append([]Event{{time.Now().UTC(), action}}, a.View.Events...)
	if len(a.View.Events) > 50 {
		a.View.Events = a.View.Events[:50]
	}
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
	slots        chan struct{}
	queue        chan struct{}
	queueTimeout time.Duration
	perDevice    int
	devices      map[uint]int
	session      context.Context
	endSession   context.CancelFunc
	// Serialize credential mutations, not status reads or stream cleanup.
	mutations chan struct{}
	unsaved   bool
	syncing   bool

	// Lock order: mu before quotaMu. Quota/diagnostic observation only takes
	// quotaMu so it never waits for a credential save holding mu during SQLite I/O.
	quotaMu       sync.Mutex
	quotaGrant    time.Time
	quota         quotaCache
	diagnostics   quotaDiagnosticsState
	diagnosticsOn atomic.Bool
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
	limits := []int{4, 20, 60, 0}
	for i, name := range []string{"CONCURRENCY", "QUEUE_SIZE", "QUEUE_SECONDS", "DEVICE_CONCURRENCY"} {
		if value := os.Getenv("LLMIO_CHATGPT_" + name); value != "" {
			n, err := strconv.Atoi(value)
			if err != nil || n < 1 || n > 1024 {
				return nil, fmt.Errorf("invalid LLMIO_CHATGPT_%s: expected 1..1024", name)
			}
			limits[i] = n
		}
	}
	m := &Manager{db: db, keyMode: mode, mutations: make(chan struct{}, 1), refresh: siwc.Refresh, slots: make(chan struct{}, limits[0]), queue: make(chan struct{}, limits[1]),
		queueTimeout: time.Duration(limits[2]) * time.Second, perDevice: limits[3], devices: make(map[uint]int)}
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
		a := account{Host: "urn:uuid:" + uuid.NewString(), View: Status{Enabled: true, Status: "disconnected"}}
		return m, m.save(a)
	}
	m.version = r.Version
	if m.load(r, m.key) {
		m.syncQuotaGrant(m.data.View.AuthorizedAt, false)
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
		m.syncing = false
		m.session, m.endSession = context.WithCancel(context.Background())
	}
	grantChanged := m.data.View.Connected != a.View.Connected || !m.data.View.AuthorizedAt.Equal(a.View.AuthorizedAt)
	m.version, m.data = v, a
	m.syncQuotaGrant(a.View.AuthorizedAt, grantChanged)
	m.unsaved = false
	return nil
}

// syncQuotaGrant publishes the current authorization session to the short
// quota lock and clears stale observations on session changes.
func (m *Manager) syncQuotaGrant(authorizedAt time.Time, force bool) {
	m.quotaMu.Lock()
	defer m.quotaMu.Unlock()
	if !force && m.quotaGrant.Equal(authorizedAt) {
		return
	}
	m.quotaGrant = authorizedAt
	m.quota.clear()
	m.diagnostics.clear()
	m.diagnosticsOn.Store(false)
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
	s.KeyMode = m.keyMode
	s.Pairing = m.pending != nil && time.Now().Before(m.pending.until)
	s.PairingStarted = s.Pairing && m.pending.attempt != nil
	s.LocalPending = s.Pairing && m.pending.stopLocal != nil
	// The helper's finish handler starts the initial sync just after saving
	// the grant. Keep polling across that gap, including after a restart.
	s.Syncing = m.syncing || (s.Connected && s.Status == "connected" && m.data.Synced.IsZero())
	if s.Events == nil {
		s.Events = []Event{}
	}
	if s.Models == nil {
		s.Models = []Model{}
	}
	return s
}

// Catalog refreshes and rate limits must never override an invalid grant.
func (a account) status() Status {
	s := a.View
	switch {
	case !s.Connected || s.Status == "reauthorize":
	case a.Restricted:
		s.Status = "restricted"
	case s.RetryAt.After(time.Now()):
		s.Status = "limited"
	case a.SyncFailed && s.Status == "connected":
		s.Status = "sync_failed"
	}
	return s
}

// Token refresh is serialized with reauthorization and logout. The caller's
// observed token prevents a burst of stale 401s from rotating credentials twice.
func (m *Manager) token(ctx context.Context, id uint, rejected string) (string, error) {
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
	if !a.View.Connected || id != a.View.ProviderID || a.View.Status == "reauthorize" {
		return "", ErrUnavailable
	}
	c := a.Credentials
	if rejected != c.AccessToken && time.Until(c.ExpiresAt) > 2*time.Minute {
		return c.AccessToken, nil
	}
	if time.Now().Before(m.refreshAfter) {
		return "", ErrUnavailable
	}
	// A client disconnect must not lose a newly rotated refresh token.
	refreshCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 20*time.Second)
	defer cancel()
	m.mu.Unlock()
	next, err := m.refresh(refreshCtx, c)
	m.mu.Lock()
	a = m.data
	if err != nil {
		m.refreshAfter = time.Now().Add(30 * time.Second)
		a.View.Status = "refresh_failed"
		if errors.Is(err, siwc.ErrReauthorize) {
			a.View.Status = "reauthorize"
		}
		a.note(a.View.Status)
		if err := m.save(a); err != nil {
			return "", err
		}
		return "", ErrUnavailable
	}
	a.Credentials = next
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
	id, old := m.data.View.ProviderID, m.data.Credentials.AccessToken
	m.mu.Unlock()
	_, err := m.token(ctx, id, old)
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
	a := account{Host: old.Host, View: Status{Enabled: true, Status: "disconnected", Events: old.View.Events}}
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
			a := m.data
			a.View.Status = "connected"
			a.note("refresh_saved")
			_ = m.save(a)
		}
		s, synced := m.data.status(), m.data.Synced
		if m.pending != nil && time.Now().After(m.pending.until) {
			m.clearPairLocked()
		}
		m.mu.Unlock()
		if s.Connected && s.Status != "reauthorize" && s.Status != "restricted" && !s.RetryAt.After(time.Now()) {
			if time.Since(synced) > 6*time.Hour {
				_ = m.syncCatalog(ctx, false)
			} else if time.Until(s.ExpiresAt) < 2*time.Minute {
				_, _ = m.token(ctx, s.ProviderID, "")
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

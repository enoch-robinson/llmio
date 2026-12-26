package service

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/atopos31/llmio/consts"
	"github.com/atopos31/llmio/models"
	"github.com/atopos31/llmio/pkg/sqlitex"
	"github.com/atopos31/llmio/privacy"
	"github.com/tidwall/gjson"
	"gorm.io/gorm"
)

var engine atomic.Pointer[privacy.Engine]
var policyMu sync.Mutex
var ErrRevision = errors.New("privacy version conflict")
var ErrUncheckedDomainsRequired = errors.New("update the client to support unchecked domain restrictions and send supports_unchecked_domains: true")

func PrivacyEngine() *privacy.Engine { return engine.Load() }

// Configured installations can mount a key outside the DB volume. Otherwise
// a new installation creates a private sidecar, never recreated for existing data.
func policyCipher(create bool) (cipher.AEAD, error) {
	path := os.Getenv("LLMIO_PRIVACY_KEY_FILE")
	managed := path == ""
	if managed {
		path = models.DBPath + ".privacy.key"
	}
	key, err := os.ReadFile(path)
	if managed && create && os.IsNotExist(err) {
		key = make([]byte, 32)
		rand.Read(key)
		f, e := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if e != nil {
			return nil, e
		}
		_, err = f.Write(key)
		if e = f.Close(); err == nil {
			err = e
		}
	}
	if err != nil || len(key) != 32 {
		return nil, errors.New("privacy key missing or invalid")
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCMWithRandomNonce(block)
}

// A non-JSON prefix inside the sealed payload makes older JSON-only readers
// fail closed instead of silently treating a restricted exception as global.
const domainPolicyPrefix = "LLMIO-PRIVACY/2\n"

func needsDomainFormat(c privacy.Config) bool {
	return slices.ContainsFunc(c.Policies, func(p privacy.Policy) bool {
		return len(p.UncheckedDomains) != 0
	})
}

func decodePolicy(raw []byte) (privacy.Config, error) {
	body, versioned := bytes.CutPrefix(raw, []byte(domainPolicyPrefix))
	var c privacy.Config
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.DisallowUnknownFields()
	if !json.Valid(body) || decoder.Decode(&c) != nil || len(c.Policies) == 0 || needsDomainFormat(c) != versioned {
		return privacy.Config{}, errors.New("invalid or unsupported privacy policy format")
	}
	return c, nil
}

func readPolicy(db *gorm.DB, version uint) (privacy.Config, uint, error) {
	def := privacy.Default()
	var row models.PrivacyRevision
	q := db.Order("version desc")
	if version > 0 {
		q = q.Where("version = ?", version)
	}
	tx := q.Limit(1).Find(&row)
	if tx.Error != nil {
		return def, 0, tx.Error
	}
	if tx.RowsAffected == 0 {
		if version != 0 {
			return def, 0, ErrRevision
		}
		return def, 0, nil
	}
	a, err := policyCipher(false)
	if err != nil {
		return def, 0, err
	}
	raw, err := a.Open(nil, nil, row.Payload, []byte(strconv.Itoa(int(row.Version))))
	if err != nil {
		return def, 0, errors.New("privacy policy cannot be decrypted")
	}
	cfg, err := decodePolicy(raw)
	if err != nil {
		return def, 0, err
	}
	return cfg, row.Version, nil
}
func InitPrivacy(db *gorm.DB, authenticated bool) error {
	policyMu.Lock()
	defer policyMu.Unlock()
	c, v, err := readPolicy(db, 0)
	if err != nil {
		return err
	}
	e, err := privacy.Compile(c, v)
	if err != nil {
		return err
	}
	if e.Active() && !authenticated {
		return errors.New("privacy enforcement requires TOKEN")
	}
	engine.Store(e)
	revokeDispatch()
	return nil
}
func PublicPrivacy(db *gorm.DB) (privacy.Config, uint, error) {
	c, v, err := readPolicy(db, 0)
	for i := range c.Policies {
		p := &c.Policies[i]
		for j, r := range p.Rules {
			if r.Word != "" {
				p.Rules[j].Word = "••••"
			}
			if r.Pattern != "" {
				p.Rules[j].Pattern = "••••"
			}
		}
		for j := range p.FieldAllow {
			p.FieldAllow[j].Value = "••••"
		}
		for _, vs := range p.Allow {
			for j := range vs {
				vs[j] = "••••"
			}
		}
	}
	return c, v, err
}
func uniqueKind(rules []privacy.Rule, kind string) bool {
	n := 0
	for _, r := range rules {
		if r.Kind == kind {
			n++
		}
	}
	return n == 1
}
func MergePrivate(c *privacy.Config, old privacy.Config) error {
	for i := range c.Policies {
		p := &c.Policies[i]
		var prev privacy.Policy
		for _, o := range old.Policies {
			if o.Name == p.Name {
				prev = o
				break
			}
		}
		for j, r := range p.Rules {
			if r.Word == "••••" || r.Pattern == "••••" {
				if j >= len(prev.Rules) || prev.Rules[j].Kind != r.Kind || len(p.Rules) < len(prev.Rules) && !uniqueKind(prev.Rules, r.Kind) {
					return ErrRevision
				}
				if r.Word == "••••" {
					p.Rules[j].Word = prev.Rules[j].Word
				}
				if r.Pattern == "••••" {
					p.Rules[j].Pattern = prev.Rules[j].Pattern
				}
			}
		}
		for j, x := range p.FieldAllow {
			if x.Value != "••••" {
				continue
			}
			// A hidden value may survive a reorder, never a change of scope.
			found := false
			for _, oldField := range prev.FieldAllow {
				if oldField.ID == x.ID && oldField.Kind == x.Kind && oldField.Path == x.Path {
					p.FieldAllow[j].Value = oldField.Value
					found = true
					break
				}
			}
			if !found {
				return ErrRevision
			}
		}
		for k, vs := range p.Allow {
			for j, v := range vs {
				if v == "••••" {
					if j >= len(prev.Allow[k]) || len(vs) < len(prev.Allow[k]) {
						return ErrRevision
					}
					vs[j] = prev.Allow[k][j]
				}
			}
		}
	}
	return nil
}

// PrivacyRoute is the small, non-secret projection used by the policy editor.
// Never return the provider config, customer headers or extra_body.
type PrivacyRoute struct {
	ModelID    uint   `json:"-"`
	ID         uint   `json:"id"`
	ProviderID uint   `json:"provider_id"`
	Provider   string `json:"provider"`
	Model      string `json:"model"`
	Backup     bool   `json:"backup"`
	Enabled    bool   `json:"enabled"`
}

func PrivacyRoutes(db *gorm.DB) ([]PrivacyRoute, error) {
	rows := []PrivacyRoute{}
	err := db.Model(&models.ModelWithProvider{}).
		Select("model_with_providers.id, model_id, provider_id, providers.name AS provider, models.name AS model, backup, status AS enabled").
		Joins("JOIN models ON models.id = model_with_providers.model_id AND models.deleted_at IS NULL").
		Joins("JOIN providers ON providers.id = model_with_providers.provider_id AND providers.deleted_at IS NULL").
		Order("model_with_providers.id").Scan(&rows).Error
	return rows, err
}

// Keys without dedicated bindings share one evaluation per route. Restricting
// them to an allowlist only requires summing the corresponding model totals.
func KeyCoverage(engine *privacy.Engine, routes []PrivacyRoute, keys []models.AuthKey) map[uint]privacy.Coverage {
	// Only unrestricted keys can reuse a whole-route result. For restricted
	// keys compute each requested model once per class, including empty sets.
	var byModel map[string][]int
	type group struct {
		all    *privacy.Coverage
		models map[string]privacy.Coverage
	}
	classes := make(map[uint64]*group)
	out := make(map[uint]privacy.Coverage, len(keys))
	for _, k := range keys {
		class := engine.KeyClass(k.ID)
		g := classes[class]
		if g == nil {
			g = &group{}
			classes[class] = g
		}
		var summary privacy.Coverage
		if k.AllowAll != nil && *k.AllowAll {
			if g.all == nil {
				for _, r := range routes {
					if r.Enabled {
						engine.AddRoute(&summary, "auth_key_ids", k.ID, r.Model, r.ProviderID, r.ID)
					}
				}
				g.all = new(summary)
			}
			summary = *g.all
		} else {
			if byModel == nil {
				byModel = make(map[string][]int)
				for i, r := range routes {
					if r.Enabled {
						byModel[r.Model] = append(byModel[r.Model], i)
					}
				}
			}
			if g.models == nil {
				g.models = make(map[string]privacy.Coverage)
			}
			seen := make(map[string]bool)
			for _, name := range k.Models {
				if seen[name] {
					continue
				}
				seen[name] = true
				one, ok := g.models[name]
				if !ok {
					for _, i := range byModel[name] {
						r := routes[i]
						engine.AddRoute(&one, "auth_key_ids", k.ID, name, r.ProviderID, r.ID)
					}
					g.models[name] = one
				}
				summary.Merge(one)
			}
		}
		out[k.ID] = summary
	}
	return out
}

// Validate on write, not on the forwarding path. A typo in a binding would
// otherwise silently leave the intended route unprotected.
func validateBindings(db *gorm.DB, c privacy.Config) error {
	providers := map[uint]bool{}
	domains := map[string]bool{}
	for _, d := range c.Destinations {
		domains[d.Domain] = true
	}
	hasLinks := false
	for _, p := range c.Policies {
		for _, d := range p.UncheckedDomains {
			if !domains[d] {
				return errors.New("unknown unchecked domain")
			}
		}
		for _, id := range p.Bind.Providers {
			providers[id] = true
		}
		hasLinks = hasLinks || len(p.Bind.Associations) != 0
	}
	if len(providers) > 0 {
		var ids []uint
		if err := db.Model(&models.Provider{}).Pluck("id", &ids).Error; err != nil {
			return err
		}
		for _, id := range ids {
			delete(providers, id)
		}
		if len(providers) > 0 {
			return errors.New("unknown provider binding")
		}
	}
	if hasLinks {
		rows, err := PrivacyRoutes(db)
		if err != nil {
			return err
		}
		owners := make(map[uint]uint, len(rows))
		for _, r := range rows {
			owners[r.ID] = r.ProviderID
		}
		for _, p := range c.Policies {
			for _, id := range p.Bind.Associations {
				if owners[id] == 0 || len(p.Bind.Providers) > 0 && !slices.Contains(p.Bind.Providers, owners[id]) {
					return errors.New("unknown or mismatched association binding")
				}
			}
		}
	}
	return nil
}

var ErrBoundRoute = errors.New("update the privacy policy before moving this association")

// Serialize identity changes with publication: a successful binding check
// must not race a move of the same link to a different model or provider.
func UpdateRoute(ctx context.Context, id uint, updates models.ModelWithProvider) error {
	var policy *string
	var fallback *bool
	if updates.TierPolicy != "" {
		policy = &updates.TierPolicy
	}
	if updates.FastFallback {
		fallback = &updates.FastFallback
	}
	return UpdateRouteWithTier(ctx, id, updates, policy, fallback)
}

// UpdateRouteWithTier distinguishes omitted fields from explicit resets by old and new clients.
func UpdateRouteWithTier(ctx context.Context, id uint, updates models.ModelWithProvider, policy *string, fallback *bool) error {
	policyMu.Lock()
	defer policyMu.Unlock()
	current, err := gorm.G[models.ModelWithProvider](models.DB).Where("id = ?", id).First(ctx)
	if err != nil {
		return err
	}
	moving := updates.ModelID != 0 && updates.ModelID != current.ModelID || updates.ProviderID != 0 && updates.ProviderID != current.ProviderID
	if moving && PrivacyEngine().ReferencesAssociation(id) {
		return ErrBoundRoute
	}
	if err := models.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		providerID := current.ProviderID
		if updates.ProviderID != 0 {
			providerID = updates.ProviderID
		}
		// A legacy administrator can explicitly move a route but cannot send
		// subscription-only fields. Reset omitted values only when leaving
		// the subscription; still reject explicit nonempty settings below.
		clearTier := false
		if providerID != current.ProviderID && (current.TierPolicy != "" || current.FastFallback) {
			var target models.Provider
			if err := tx.Select("type").First(&target, providerID).Error; err != nil {
				return err
			}
			if target.Type != consts.StyleChatGPT {
				current.TierPolicy, current.FastFallback = "", false
				clearTier = true
			}
		}
		if policy != nil {
			current.TierPolicy = *policy
		}
		if fallback != nil {
			current.FastFallback = *fallback
		}
		if err := validateRouteTier(tx, providerID, current.TierPolicy, current.FastFallback); err != nil {
			return err
		}
		updates.TierPolicy, updates.FastFallback = "", false
		if _, err := gorm.G[models.ModelWithProvider](tx).Where("id = ?", id).Updates(ctx, updates); err != nil {
			return err
		}
		if clearTier || policy != nil || fallback != nil {
			if err := tx.Model(&models.ModelWithProvider{}).Where("id = ?", id).
				Select("tier_policy", "fast_fallback").Updates(&current).Error; err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		return err
	}
	InvalidateModelRouteCache()
	return nil
}
func PreviewEngine(db *gorm.DB, c privacy.Config) (*privacy.Engine, error) {
	old, v, err := readPolicy(db, 0)
	if err != nil {
		return nil, err
	}
	if err := MergePrivate(&c, old); err != nil {
		return nil, err
	}
	if err := validateBindings(db, c); err != nil {
		return nil, err
	}
	return privacy.Compile(c, v)
}
func PublishPrivacy(db *gorm.DB, c privacy.Config, expect, rollback uint) (uint, error) {
	return PublishPrivacyForClient(db, c, expect, rollback, true)
}

func PublishPrivacyForClient(db *gorm.DB, c privacy.Config, expect, rollback uint, supportsUncheckedDomains bool) (uint, error) {
	policyMu.Lock()
	defer policyMu.Unlock()
	old, v, err := readPolicy(db, 0)
	if err != nil {
		return 0, err
	}
	if v != expect {
		return 0, ErrRevision
	}
	if !supportsUncheckedDomains && needsDomainFormat(old) {
		return 0, ErrUncheckedDomainsRequired
	}
	if rollback != 0 {
		c, _, err = readPolicy(db, rollback)
	} else {
		err = MergePrivate(&c, old)
	}
	if err != nil {
		return 0, err
	}
	next := v + 1
	e, err := privacy.Compile(c, next)
	if err != nil {
		return 0, err
	}
	if err := validateBindings(db, c); err != nil {
		return 0, err
	}
	dest, err := PrivacyDestinations(db)
	if err != nil {
		return 0, err
	}
	for _, d := range c.Destinations {
		match := false
		for _, candidate := range dest {
			candidate.Domain = d.Domain
			if candidate == d {
				match = true
				break
			}
		}
		if !match {
			return 0, errors.New("endpoint changed; reselect the destination")
		}
	}
	a, err := policyCipher(v == 0)
	if err != nil {
		return 0, err
	}
	raw, err := json.Marshal(c)
	if err != nil {
		return 0, err
	}
	if needsDomainFormat(c) {
		raw = append([]byte(domainPolicyPrefix), raw...)
	}
	row := models.PrivacyRevision{Version: next, Payload: a.Seal(nil, nil, raw, []byte(strconv.Itoa(int(next))))}
	row.Policies = len(c.Policies)
	row.Destinations = len(c.Destinations)
	row.Rollback = rollback
	if err = db.Create(&row).Error; err != nil {
		return 0, err
	}
	engine.Store(e)
	revokeDispatch()
	return next, nil
}
func hashProxy(proxy string) string {
	if proxy == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(proxy))
	return hex.EncodeToString(sum[:])
}
func PrivacyDestinations(db *gorm.DB) ([]privacy.Destination, error) {
	var ps []models.Provider
	if err := db.Find(&ps).Error; err != nil {
		return nil, err
	}
	out := make([]privacy.Destination, 0, len(ps)+1)
	for _, p := range ps {
		if !ValidCountEndpoint(gjson.Get(p.Config, "base_url").Str) {
			continue
		}
		out = append(out, privacy.Destination{Provider: p.ID, Protocol: p.Type, BaseURL: gjson.Get(p.Config, "base_url").Str, ProxyHash: hashProxy(p.Proxy)})
	}
	var row models.Config
	if err := db.Where("key = ?", models.KeyAnthropicCountTokens).Limit(1).Find(&row).Error; err != nil {
		return nil, err
	}
	if base := gjson.Get(row.Value, "base_url").Str; ValidCountEndpoint(base) {
		out = append(out, privacy.Destination{Protocol: "count_tokens", BaseURL: base})
	}
	return out, nil
}
func privacyDomain(p *privacy.Plan, provider models.Provider) string {
	return p.Domain(provider.ID, provider.Type, gjson.Get(provider.Config, "base_url").Str, hashProxy(provider.Proxy))
}
func restrictRoutes(meta *ProvidersWithMeta, p *privacy.Plan, style string) error {
	// Intersect before preferring the direct protocol. Mutate only the
	// per-request weight maps: cached providers are shared between tenants.
	direct := false
	for id, link := range meta.ModelWithProviderMap {
		provider, ok := meta.ProviderMap[link.ProviderID]
		if !ok || !p.PermitsCandidate(privacyDomain(p, provider), provider.ID, id) {
			delete(meta.WeightItems, id)
			delete(meta.BackupWeightItems, id)
		} else if provider.Type == style {
			direct = true
		}
	}
	if direct && (meta.preferDirect == nil || *meta.preferDirect) {
		for id, link := range meta.ModelWithProviderMap {
			if typ := meta.ProviderMap[link.ProviderID].Type; typ != style && typ != consts.StyleChatGPT {
				delete(meta.WeightItems, id)
				delete(meta.BackupWeightItems, id)
			}
		}
	}
	if len(meta.WeightItems)+len(meta.BackupWeightItems) == 0 {
		return privacy.Unavailable
	}
	return nil
}

// ConditionalRoutes resolves the pool once for requests without a baseline.
// A provider rule on an unrelated model must not change this request's
// headers, retention, session handling or response protocol.
func (b Before) ConditionalRoutes(ctx context.Context, style string, p *privacy.Plan) (*ProvidersWithMeta, bool, error) {
	b.plan = p
	meta, err := ProvidersWithMetaBymodelsName(ctx, style, b)
	if err != nil {
		return nil, false, err
	}
	for _, pool := range []map[uint]int{meta.WeightItems, meta.BackupWeightItems} {
		for id := range pool {
			if p.AppliesTo(meta.ModelWithProviderMap[id].ProviderID, id) {
				return meta, true, nil
			}
		}
	}
	return meta, false, nil
}

func (b *Before) Protect(ctx context.Context, p *privacy.Plan) error {
	b.plan = p
	b.protected = true
	b.SessionID = ""
	if p.HasRoutes() && !p.NeedsPreflight() {
		b.original, b.raw = b.raw, nil
		return nil
	}
	original := b.raw
	if err := b.prepareBody(ctx); err != nil {
		return err
	}
	if p.HasRoutes() || p.Route != "" {
		b.original = original
	}
	return nil
}

func (b *Before) prepareBody(ctx context.Context) error {
	body, err := b.plan.Prepare(ctx, b.raw)
	if err != nil {
		return err
	}
	b.prepared = nil
	if body.Segmented() {
		b.prepared = body
		b.raw = nil
	} else {
		b.raw, err = body.Bytes()
	}
	return err
}

// The balancer works on a value copy of Before. Each candidate gets a fresh
// inspection of the caller bytes, never a translated or healed prior attempt.
func (b *Before) prepareRoute(ctx context.Context, base *privacy.Plan, provider, link uint) error {
	start := time.Now()
	prev := b.plan
	b.plan = base.ForRoute(provider, link)
	b.plan.Profile = prev.Profile
	b.plan.Attempts = prev.Attempts
	if prev.Attempts > 0 {
		// Do not archive content under a weaker policy after failover.
		b.plan.Store = false
	}
	b.raw, b.prepared = b.original, nil
	err := b.prepareBody(ctx)
	b.plan.RouteDuration = prev.RouteDuration + time.Since(start)
	if err == nil && b.plan.Route != base.Route {
		return privacy.Unavailable
	}
	return err
}
func (b *Before) SafeInput(ctx context.Context) ([]byte, error) {
	if b.plan == nil || !b.plan.Store {
		return nil, nil
	}
	// For a conditional route, the handler retains the caller bytes, not
	// the balancer's private copy. Project them with the winning policy.
	if b.original != nil {
		return b.plan.Projection(ctx, b.original)
	}
	raw := b.raw
	if b.prepared != nil {
		var err error
		raw, err = b.prepared.Bytes()
		if err != nil {
			return nil, err
		}
	}
	return b.plan.Projection(ctx, raw)
}
func (p *Before) Release() {
	p.plan.ReleaseInput()
	p.plan = nil
	p.prepared = nil
	p.original = nil
	p.ClearRaw()
}

func SafeSource(h http.Header) http.Header {
	dst := http.Header{}
	// Do not forward arbitrary header values, not even a caller's User-Agent.
	for _, k := range []string{"Accept", "Content-Type"} {
		if v := h.Get(k); v == "application/json" || v == "text/event-stream" {
			dst.Set(k, v)
		}
	}
	return dst
}
func ValidCountEndpoint(base string) bool {
	u, err := url.Parse(base)
	return err == nil && u.Host != "" && u.User == nil && u.RawQuery == "" && u.Fragment == "" && (u.Scheme == "http" || u.Scheme == "https")
}
func safeEndpoint(req *http.Request, provider models.Provider, model string) bool {
	if provider.Proxy != "" {
		u, err := url.Parse(provider.Proxy)
		if err != nil || u.Host == "" {
			return false
		}
	}
	if strings.ContainsAny(model, "%?#\\") || strings.Contains(model, "..") {
		return false
	}
	base, err := url.Parse(gjson.Get(provider.Config, "base_url").Str)
	if err != nil || base.Host == "" || base.User != nil || base.Fragment != "" || base.RawQuery != "" {
		return false
	}
	return req.URL.Scheme == base.Scheme && req.URL.Host == base.Host && req.URL.User == nil && strings.HasPrefix(req.URL.Path, strings.TrimSuffix(base.Path, "/")+"/")
}
func PrivateResponseHeaders(h http.Header) http.Header {
	out := http.Header{"Cache-Control": {"no-store"}}
	if strings.HasPrefix(strings.ToLower(h.Get("Content-Type")), "text/event-stream") {
		out.Set("Content-Type", "text/event-stream")
	} else {
		out.Set("Content-Type", "application/json")
	}
	return out
}

var auditLost atomic.Uint64

func AuditLost() uint64 { return auditLost.Load() }
func RecordPrivacy(p *privacy.Plan, model, protocol, outcome string, duration time.Duration) {
	counts, _ := json.Marshal(p.Counts)
	ev := models.PrivacyEvent{Trace: p.Trace, CreatedAt: time.Now(), Version: p.Version, KeyID: p.Key, Model: model, Protocol: protocol, ProviderID: p.ProviderID, AssociationID: p.AssociationID, Domain: p.DomainUsed, Enforced: p.Enforce, Counts: string(counts), Masked: p.Masked, Warned: p.Warned, Restored: p.Restored, Missing: p.Missing, Attempts: p.Attempts, Partial: p.Partial, Outcome: outcome, InspectUS: duration.Microseconds()}
	if p.Profile != (privacy.ScanProfile{}) {
		ev.Profile, _ = json.Marshal(p.Profile)
	}
	if len(p.Issues) > 0 {
		ev.Issues, _ = json.Marshal(p.Issues)
	}
	ev.Details, ev.DetailsUntil = p.AuditDetails(ev.CreatedAt)
	if originals, ttl := p.TakeOriginals(); len(originals) > 0 {
		if err := sealOriginals(&ev, originals, ttl); err != nil {
			slog.Warn("privacy original encryption failed; only masked details saved")
		}
	}
	if err := theLogWriter.enqueue(context.Background(), pendingLog{db: models.DB, event: &ev}); err != nil {
		n := auditLost.Add(1)
		if n == 1 || n%logDropLogEvery == 0 {
			slog.Warn("privacy audit unavailable", "lost_total", n)
		}
	}
}

// DeletePrivacyEvents uses a fixed cutoff and commits each indexed prefix
// separately, so cancellation leaves a resumable prefix deletion.
func DeletePrivacyEvents(ctx context.Context, db *gorm.DB, cutoff time.Time, inclusive bool) error {
	ctx = sqlitex.Maintenance(ctx)
	predicate := "created_at < ?"
	if inclusive {
		predicate = "created_at <= ?"
	}
	const batch = 256
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		ids := db.WithContext(ctx).Model(&models.PrivacyEvent{}).Select("rowid").Where(predicate, cutoff).Order("created_at").Limit(batch)
		result := db.WithContext(ctx).Where("rowid IN (?)", ids).Delete(&models.PrivacyEvent{})
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected < batch {
			return nil
		}
	}
}

func expirePrivacyDetails(ctx context.Context, db *gorm.DB, now time.Time) error {
	db = db.WithContext(sqlitex.Maintenance(ctx))
	const batch = 256
	for _, column := range []string{"original_until", "details_until"} {
		clear := map[string]any{"original_cipher": nil, "original_until": nil, "original_count": 0}
		if column == "details_until" {
			clear["details"] = nil
			clear["false_positives"] = nil
			clear["details_until"] = nil
		}
		for {
			ids := db.Model(&models.PrivacyEvent{}).Select("rowid").Where(column+" <= ?", now).Order(column).Limit(batch)
			result := db.Model(&models.PrivacyEvent{}).Where("rowid IN (?)", ids).Updates(clear)
			if result.Error != nil {
				return result.Error
			}
			if result.RowsAffected < batch {
				break
			}
		}
	}
	return nil
}

func ExpirePrivacy(ctx context.Context) {
	for {
		c, _, err := readPolicy(models.DB.WithContext(ctx), 0)
		if err == nil {
			err = DeletePrivacyEvents(ctx, models.DB, time.Now().AddDate(0, 0, -c.RetentionDays), false)
		}
		if err == nil {
			err = expirePrivacyDetails(ctx, models.DB, time.Now())
		}
		if err != nil && ctx.Err() == nil {
			slog.Warn("privacy retention failed", "error", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Hour):
		}
	}
}

func (b *Before) ForLog(ctx context.Context) (Before, bool) {
	safe := Before{Stream: b.Stream, protected: true}
	enabled, _ := ctx.Value(consts.ContextKeyAuthKeyIOLog).(bool)
	if enabled && b.plan.Store {
		if body, err := b.SafeInput(ctx); err == nil {
			safe.raw = body
			return safe, true
		}
	}
	return safe, false
}
func FailProtected(id uint) {
	if log, ok := theRecorder.get(id); ok {
		log.Status = consts.StatusError
		log.Error = "[response_stream] invalid protected response"
		if err := enqueueLog(context.Background(), log, false, nil, nil); err != nil {
			AbandonLog(id)
		}
	}
}
func (b *Before) Reroute(ctx context.Context, target string) error {
	b.Model = target
	return b.plan.Include(ctx, target, b.original, &b.raw)
}

// DispatchContext binds a request to the current policy and endpoint
// generation. Publishing a change cancels outstanding protected transports;
// checks before each attempt reject work derived from a stale route cache.
var dispatch = struct {
	sync.Mutex
	ctx    context.Context
	cancel context.CancelFunc
}{}

func revokeDispatch() {
	dispatch.Lock()
	defer dispatch.Unlock()
	if dispatch.cancel != nil {
		dispatch.cancel()
	}
	dispatch.ctx, dispatch.cancel = context.WithCancel(context.Background())
}
func DispatchContext(parent context.Context, p *privacy.Plan) (context.Context, func(), error) {
	dispatch.Lock()
	defer dispatch.Unlock()
	if p.Engine != PrivacyEngine() || dispatch.ctx == nil {
		return nil, nil, privacy.Unavailable
	}
	// Revoking a dispatch is not a disconnect of the parent HTTP request.
	ctx, cancel := context.WithCancelCause(parent)
	stop := context.AfterFunc(dispatch.ctx, func() { cancel(privacy.Unavailable) })
	return ctx, func() { stop(); cancel(nil) }, nil
}

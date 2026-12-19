// Package privacy inspects gateway traffic. Compiled policies are immutable;
// reversible state belongs to a single request, never to a key or a worker.
package privacy

import (
	"errors"
	"fmt"
	"maps"
	"math/bits"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync"
)

type Failure struct {
	Status int
	Code   string
}

func (e *Failure) Error() string { return e.Code }

var (
	Blocked     = &Failure{400, "privacy_blocked"}
	Invalid     = &Failure{400, "privacy_invalid"}
	Opaque      = &Failure{422, "privacy_uninspectable"}
	Limit       = &Failure{413, "privacy_limit"}
	Unavailable = &Failure{503, "privacy_unavailable"}
	BadResponse = &Failure{502, "privacy_restore_failed"}
)

type Action struct {
	Action  string   `json:"action"`
	Domains []string `json:"domains,omitempty"`
}
type Binding struct {
	Providers    []uint   `json:"provider_ids,omitempty"`
	Associations []uint   `json:"association_ids,omitempty"`
	Keys         []uint   `json:"auth_key_ids,omitempty"`
	Models       []string `json:"models,omitempty"`
}
type Rule struct {
	Kind       string `json:"kind"`
	Pattern    string `json:"pattern,omitempty"`
	Word       string `json:"word,omitempty"`
	IgnoreCase bool   `json:"ignore_case,omitempty"`
	Whole      bool   `json:"whole,omitempty"`
}
type Permission struct {
	Tool string `json:"tool"`
	Path string `json:"path"`
	Kind string `json:"kind"`
}
type Policy struct {
	AllowUnchecked       []string            `json:"allow_unchecked,omitempty"`
	UncheckedDomains     []string            `json:"unchecked_domains,omitempty"`
	Name                 string              `json:"name"`
	Mode                 string              `json:"mode"`
	Bind                 Binding             `json:"bind"`
	Secrets              bool                `json:"secrets"`
	CredentialScope      string              `json:"credential_scope,omitempty"`
	UnlabeledCredentials bool                `json:"unlabeled_credentials,omitempty"`
	HexCredentialFields  []string            `json:"hex_credential_fields,omitempty"`
	Personal             bool                `json:"personal"`
	OmitNames            bool                `json:"omit_names,omitempty"`
	OmitAddresses        bool                `json:"omit_addresses,omitempty"`
	Infrastructure       bool                `json:"infrastructure"`
	Rules                []Rule              `json:"rules,omitempty"`
	FieldAllow           []FieldException    `json:"field_allow,omitempty"`
	Allow                map[string][]string `json:"allow,omitempty"`
	Actions              map[string]Action   `json:"actions,omitempty"`
	Domains              []string            `json:"domains,omitempty"`
	Associations         []uint              `json:"association_ids,omitempty"`
	RouteTo              string              `json:"route_to,omitempty"`
	Retention            string              `json:"retention,omitempty"`
	NoRestore            bool                `json:"no_restore,omitempty"`
	Tools                []Permission        `json:"tool_fields,omitempty"`
	NER                  string              `json:"ner,omitempty"`
	Threshold            float64             `json:"threshold,omitempty"`
	OCR                  bool                `json:"ocr,omitempty"`
}
type Destination struct {
	Provider  uint   `json:"provider_id"` // 0 is the dedicated count_tokens endpoint.
	Protocol  string `json:"protocol"`
	BaseURL   string `json:"base_url"`
	Domain    string `json:"domain"`
	ProxyHash string `json:"proxy_hash,omitempty"`
}
type Config struct {
	Audit         AuditSettings `json:"audit,omitzero"`
	Policies      []Policy      `json:"policies"`
	Destinations  []Destination `json:"destinations"`
	RetentionDays int           `json:"retention_days"`
}

func Default() Config {
	return Config{Policies: []Policy{{Name: "default", Mode: "off", Secrets: true, CredentialScope: "focused", OmitNames: true, OmitAddresses: true, Retention: "metadata"}}, RetentionDays: 30}
}

type compiledRule struct {
	Rule
	re     *regexp.Regexp
	prefix string
}
type compiled struct {
	index uint8
	Policy
	hexFields  map[string]bool
	fields     map[fieldMatch]bool
	rules      []compiledRule
	dictionary *dictionary
}

// Compile caps enabled policies at 64. A bit retains its original position,
// so intersections never change policy order or duplicate repeated bindings.
type bindings[T comparable] struct {
	any     uint64
	byValue map[T]uint64
}

func (b *bindings[T]) add(values []T, bit uint64) {
	if len(values) == 0 {
		b.any |= bit
		return
	}
	if b.byValue == nil {
		b.byValue = make(map[T]uint64, len(values))
	}
	for _, v := range values {
		b.byValue[v] |= bit
	}
}
func (b *bindings[T]) mask(v T) uint64 { return b.any | b.byValue[v] }

type Engine struct {
	history                func() *historyIndex
	audit                  AuditSettings
	keys, providers, links bindings[uint]
	models                 bindings[string]
	direct                 map[string]uint64
	enforcing              uint64
	Version                uint
	policies               []compiled
	destinations           map[uint]Destination
}

var identifier = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_-]{0,47}$`)

func Compile(c Config, version uint) (*Engine, error) {
	if len(c.Policies) == 0 || len(c.Policies) > 64 || c.RetentionDays < 1 || c.RetentionDays > 365 {
		return nil, errors.New("require 1–64 policies and retention of 1–365 days")
	}
	if err := c.Audit.normalize(c.RetentionDays); err != nil {
		return nil, err
	}
	e := &Engine{history: sync.OnceValue(newHistoryIndex), audit: c.Audit, Version: version, direct: map[string]uint64{}, destinations: map[uint]Destination{}}
	for _, d := range c.Destinations {
		u, err := url.Parse(d.BaseURL)
		if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Scheme != "https" && u.Scheme != "http") || !identifier.MatchString(d.Domain) || d.Protocol == "" || e.destinations[d.Provider].Domain != "" {
			return nil, errors.New("invalid or duplicate trusted destination")
		}
		e.destinations[d.Provider] = d
	}
	names := map[string]bool{}
	nfields := 0
	nrules := 0
	for i, p := range c.Policies {
		if p.Name == "" || len(p.Name) > 80 || names[p.Name] || !slices.Contains([]string{"off", "observe", "enforce"}, p.Mode) {
			return nil, fmt.Errorf("policy %d: invalid name or mode", i+1)
		}
		names[p.Name] = true
		if !slices.Contains([]string{"", "expanded", "focused"}, p.CredentialScope) {
			return nil, errors.New("invalid credential scope")
		}
		if len(p.AllowUnchecked) > len(optionalChecks) {
			return nil, errors.New("too many unchecked content categories")
		}
		for _, kind := range p.AllowUnchecked {
			if !slices.Contains(optionalChecks, kind) {
				return nil, errors.New("invalid unchecked content category")
			}
		}
		p.AllowUnchecked = slices.Clone(p.AllowUnchecked)
		for _, d := range p.UncheckedDomains {
			if !identifier.MatchString(d) {
				return nil, errors.New("invalid unchecked domain")
			}
		}
		p.UncheckedDomains = slices.Clone(p.UncheckedDomains)
		if !slices.Contains([]string{"", "off", "optional", "required"}, p.NER) || p.Threshold < 0 || p.Threshold > 1 || !slices.Contains([]string{"", "metadata", "sanitized"}, p.Retention) {
			return nil, errors.New("invalid detector or retention")
		}
		if p.Mode != "enforce" && p.RouteTo != "" && p.Mode != "off" {
			return nil, errors.New("routing requires enforcement")
		}
		for _, d := range p.Domains {
			if !identifier.MatchString(d) {
				return nil, errors.New("invalid domain")
			}
		}
		for k, a := range p.Actions {
			if !identifier.MatchString(k) || !slices.Contains([]string{"warn", "mask", "block", "trusted_only"}, a.Action) || a.Action == "trusted_only" && len(a.Domains) == 0 {
				return nil, errors.New("invalid action or missing domains")
			}
			for _, d := range a.Domains {
				if !identifier.MatchString(d) {
					return nil, errors.New("invalid action domain")
				}
			}
		}
		if p.Bind.routeScoped() && p.RouteTo != "" {
			return nil, errors.New("route-bound policy cannot change the model after selection")
		}
		for _, ids := range [][]uint{p.Bind.Providers, p.Bind.Associations} {
			if slices.Contains(ids, uint(0)) {
				return nil, errors.New("invalid provider or association binding")
			}
		}
		for _, id := range p.Associations {
			if id == 0 {
				return nil, errors.New("invalid association ID")
			}
		}
		for _, id := range p.Bind.Keys {
			if id == 0 {
				return nil, errors.New("invalid key ID")
			}
		}
		for _, model := range p.Bind.Models {
			if model == "" {
				return nil, errors.New("invalid model")
			}
		}
		for _, f := range p.Tools {
			if f.Tool == "" || !strings.HasPrefix(f.Path, "/") || !identifier.MatchString(f.Kind) {
				return nil, errors.New("invalid tool permission")
			}
		}
		// A caller may keep editing a draft after publishing it.
		p.Bind.Keys = slices.Clone(p.Bind.Keys)
		p.Bind.Providers = slices.Clone(p.Bind.Providers)
		p.Bind.Associations = slices.Clone(p.Bind.Associations)
		p.Bind.Models = slices.Clone(p.Bind.Models)
		p.Tools = slices.Clone(p.Tools)
		p.Associations = slices.Clone(p.Associations)
		p.Domains = slices.Clone(p.Domains)
		p.Rules = slices.Clone(p.Rules)
		p.Actions = maps.Clone(p.Actions)
		for k, a := range p.Actions {
			a.Domains = slices.Clone(a.Domains)
			p.Actions[k] = a
		}
		p.Allow = maps.Clone(p.Allow)
		for k, allow := range p.Allow {
			p.Allow[k] = slices.Clone(allow)
		}
		nfields += len(p.FieldAllow)
		if nfields > 256 {
			return nil, errors.New("too many field exceptions")
		}
		p.FieldAllow = slices.Clone(p.FieldAllow)
		pc := compiled{Policy: p}
		if len(p.HexCredentialFields) > 0 {
			if len(p.HexCredentialFields) > 32 {
				return nil, fmt.Errorf("policy %d: at most 32 hex credential fields", i+1)
			}
			pc.HexCredentialFields = slices.Clone(p.HexCredentialFields)
			pc.hexFields = make(map[string]bool, len(p.HexCredentialFields))
			for _, name := range p.HexCredentialFields {
				lower := strings.ToLower(name)
				if !identifier.MatchString(name) || pc.hexFields[lower] {
					return nil, fmt.Errorf("policy %d: invalid or duplicate hex credential field", i+1)
				}
				pc.hexFields[lower] = true
			}
		}
		if err := pc.compileFields(); err != nil {
			return nil, err
		}
		nrules += len(p.Rules)
		if nrules > 256 {
			return nil, errors.New("too many custom rules")
		}
		for j, r := range p.Rules {
			if !identifier.MatchString(r.Kind) || (r.Word == "") == (r.Pattern == "") || len(r.Pattern)+len(r.Word) > 512 {
				return nil, fmt.Errorf("policy %d rule %d: use one word or RE2 pattern", i+1, j+1)
			}
			cr := compiledRule{Rule: r, prefix: r.Word}
			if r.Pattern != "" || r.IgnoreCase {
				pattern := r.Pattern
				if r.Word != "" {
					pattern = regexp.QuoteMeta(r.Word)
				}
				if r.IgnoreCase {
					pattern = "(?i)" + pattern
				}
				re, err := regexp.Compile(pattern)
				if err != nil || re.MatchString("") {
					return nil, fmt.Errorf("policy %d rule %d: invalid or empty match", i+1, j+1)
				}
				cr.re = re
				cr.prefix, _ = re.LiteralPrefix()
			}
			pc.rules = append(pc.rules, cr)
		}
		if p.Mode != "off" {
			pc.dictionary = buildDictionary(pc.rules)
			pc.index = uint8(len(e.policies))
			bit := uint64(1) << len(e.policies)
			b := p.Bind
			e.keys.add(b.Keys, bit)
			e.providers.add(b.Providers, bit)
			e.links.add(b.Associations, bit)
			e.models.add(b.Models, bit)
			if p.Mode == "enforce" {
				e.enforcing |= bit
			}
			if len(b.Keys)+len(b.Models)+len(b.Providers)+len(b.Associations) == 1 {
				switch {
				case len(b.Keys) == 1:
					e.direct["auth_key_ids"] |= bit
				case len(b.Models) == 1:
					e.direct["models"] |= bit
				case len(b.Providers) == 1:
					e.direct["provider_ids"] |= bit
				case len(b.Associations) == 1:
					e.direct["association_ids"] |= bit
				}
			}
			e.policies = append(e.policies, pc)
		}
	}
	return e, nil
}
func (e *Engine) Active() bool { return e != nil && len(e.policies) > 0 }
func (b Binding) routeScoped() bool {
	return len(b.Providers) != 0 || len(b.Associations) != 0
}

func (b Binding) matchesRoute(provider, association uint) bool {
	return (len(b.Providers) == 0 || slices.Contains(b.Providers, provider)) &&
		(len(b.Associations) == 0 || slices.Contains(b.Associations, association))
}

func (p *Plan) addPolicy(rule *compiled) {
	p.policies = append(p.policies, rule)
	p.scoped = p.scoped || len(rule.fields) > 0
	p.Store = p.Store && rule.Retention == "sanitized"
	p.RestoreText = p.RestoreText && !rule.NoRestore
	p.OCR = p.OCR && rule.OCR
	p.Enforce = p.Enforce || rule.Mode == "enforce"
}

func (e *Engine) newPlan(key uint) *Plan {
	return &Plan{Engine: e, scoped: e.audit.enabled(), Key: key, Store: true, RestoreText: true, OCR: true}
}

// Match resolves the request-wide policies, including for the independent
// count_tokens endpoint, which has no generation provider or model link.
func (e *Engine) Match(key uint, model string) *Plan {
	return e.match(key, model, false)
}

// MatchRequest also collects conditional policies. These must be resolved
// against the actual generation route before inspecting the outbound body.
func (e *Engine) MatchRequest(key uint, model string) *Plan {
	return e.match(key, model, true)
}

func (e *Engine) match(key uint, model string, generation bool) *Plan {
	if !e.Active() {
		return nil
	}
	var plan *Plan
	mask := e.keys.mask(key) & e.models.mask(model)
	if !generation {
		mask &= e.providers.any & e.links.any
	}
	for ; mask != 0; mask &= mask - 1 {
		p := &e.policies[bits.TrailingZeros64(mask)]
		conditional := p.Bind.routeScoped()
		if plan == nil {
			plan = e.newPlan(key)
		}
		if conditional {
			plan.conditional = append(plan.conditional, p)
		} else {
			plan.addPolicy(p)
		}
	}
	return plan
}

func (p *Plan) HasRoutes() bool   { return len(p.conditional) != 0 }
func (p *Plan) HasBaseline() bool { return len(p.policies) != 0 }

func (p *Plan) AppliesTo(provider, association uint) bool {
	if p.HasBaseline() {
		return true
	}
	for _, rule := range p.conditional {
		if rule.Bind.matchesRoute(provider, association) {
			return true
		}
	}
	return false
}

// Most policies need only one scan, after selection. Only baseline actions
// that can change the candidate set require an earlier content decision.
func (p *Plan) NeedsPreflight() bool {
	for _, rule := range p.policies {
		if rule.RouteTo != "" || rule.Mode == "enforce" && len(rule.AllowUnchecked) > 0 && len(rule.UncheckedDomains) > 0 {
			return true
		}
		for _, action := range rule.Actions {
			if action.Action == "trusted_only" {
				return true
			}
		}
	}
	return false
}

// ForRoute deliberately inherits only policy references and preflight
// constraints. No previous attempt's labels, counters or grants survive.
func (p *Plan) ForRoute(provider, association uint) *Plan {
	next := p.Engine.newPlan(p.Key)
	next.Trace, next.Route = p.Trace, p.Route
	next.ProviderID, next.AssociationID = provider, association
	next.constraints = slices.Clone(p.constraints)
	next.Store = p.Store
	for _, rule := range p.policies {
		next.addPolicy(rule)
	}
	for _, rule := range p.conditional {
		if rule.Bind.matchesRoute(provider, association) {
			next.addPolicy(rule)
		}
	}
	if !next.HasBaseline() {
		// An unmatched member of a mixed pool still uses guarded transport.
		next.Store = false
	}
	return next
}
func (p *Plan) Sources() []string {
	names := make([]string, 0, len(p.policies))
	for _, rule := range p.policies {
		names = append(names, rule.Name)
	}
	return names
}
func (p *Plan) Domain(id uint, protocol, base, proxyHash string) string {
	d, ok := p.destinations[id]
	if !ok || d.Protocol != protocol || d.BaseURL != base || d.ProxyHash != proxyHash {
		return ""
	}
	return d.Domain
}
func (p *Plan) PermitsCandidate(domain string, provider, association uint) bool {
	for _, rule := range p.conditional {
		if rule.Bind.matchesRoute(provider, association) && !rule.permits(domain, association) {
			return false
		}
	}
	return p.Permits(domain, association)
}
func (rule *compiled) permits(domain string, association uint) bool {
	if rule.Mode != "enforce" {
		return true
	}
	return (len(rule.Domains) == 0 || slices.Contains(rule.Domains, domain)) &&
		(len(rule.Associations) == 0 || slices.Contains(rule.Associations, association))
}

func (p *Plan) Permits(domain string, association uint) bool {
	for _, rule := range p.policies {
		if !rule.permits(domain, association) {
			return false
		}
	}
	for _, domains := range p.constraints {
		if !slices.Contains(domains, domain) {
			return false
		}
	}
	return true
}
func (p *Plan) AllowsTool(name, path, kind string) bool {
	if !p.HasBaseline() || name == "" || path == "" || kind == "MIXED" {
		return false
	}
	for _, part := range strings.Split(strings.ToLower(path), "/") {
		switch part {
		case "url", "uri", "command", "cmd", "shell", "host", "endpoint", "script":
			return false
		}
	}
	for _, rule := range p.policies {
		if !slices.Contains(rule.Tools, Permission{name, path, kind}) {
			return false
		}
	}
	return true
}

func (e *Engine) ReferencesAssociation(id uint) bool {
	if !e.Active() {
		return false
	}
	for _, rule := range e.policies {
		if slices.Contains(rule.Bind.Associations, id) || slices.Contains(rule.Associations, id) {
			return true
		}
	}
	return false
}

// ReferencesModel prevents an alias change from silently dropping a
// published policy or retargeting a protected reroute.
func (e *Engine) ReferencesModel(name string) bool {
	if !e.Active() || name == "" {
		return false
	}
	for _, p := range e.policies {
		if p.RouteTo == name || slices.Contains(p.Bind.Models, name) {
			return true
		}
	}
	return false
}

package privacy

import "slices"

// Coverage counts configured generation routes, not content matches or
// destination authorizations. Key-specific additions require a known key.
type Coverage struct {
	Total       int  `json:"total"`
	Enforce     int  `json:"enforce"`
	Observe     int  `json:"observe"`
	Conditional int  `json:"conditional"`
	Direct      bool `json:"direct"`
	Shared      bool `json:"shared"`
}

func (e *Engine) AddRoute(c *Coverage, scope string, key uint, model string, provider, link uint) {
	c.Total++
	if !e.Active() {
		return
	}
	enforce, observe, conditional := false, false, false
	for i := range e.policies {
		p := &e.policies[i]
		b := p.Bind
		if !b.matchesRoute(provider, link) || len(b.Models) > 0 && !slices.Contains(b.Models, model) {
			continue
		}
		if len(b.Keys) > 0 {
			if scope != "auth_key_ids" {
				conditional = true
				continue
			}
			if !slices.Contains(b.Keys, key) {
				continue
			}
		}
		only := len(b.Keys)+len(b.Models)+len(b.Providers)+len(b.Associations) == 1
		if only && (scope == "models" && len(b.Models) == 1 || scope == "provider_ids" && len(b.Providers) == 1 || scope == "auth_key_ids" && len(b.Keys) == 1 ||
			scope == "association_ids" && len(b.Associations) == 1) {
			c.Direct = true
		} else {
			c.Shared = true
		}
		enforce = enforce || p.Mode == "enforce"
		observe = observe || p.Mode == "observe"
	}
	if conditional {
		c.Conditional++
	}
	if enforce {
		c.Enforce++
	} else if observe {
		c.Observe++
	}
}

func (c *Coverage) Merge(other Coverage) {
	c.Total += other.Total
	c.Enforce += other.Enforce
	c.Observe += other.Observe
	c.Conditional += other.Conditional
	c.Shared = c.Shared || other.Shared
	c.Direct = c.Direct || other.Direct
}

func (e *Engine) BoundKeys() map[uint]bool {
	keys := map[uint]bool{}
	for i := range e.policies {
		for _, key := range e.policies[i].Bind.Keys {
			keys[key] = true
		}
	}
	return keys
}

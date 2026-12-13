package privacy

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

// KeyClass is an opaque set of policies within this engine snapshot. It
// allows bulk-bound keys with identical permissions to share coverage.
func (e *Engine) KeyClass(key uint) uint64 {
	if e == nil {
		return 0
	}
	return e.keys.byValue[key]
}

func (e *Engine) AddRoute(c *Coverage, scope string, key uint, model string, provider, link uint) {
	c.Total++
	if !e.Active() {
		return
	}
	mask := e.models.mask(model) & e.providers.mask(provider) & e.links.mask(link)
	if scope == "auth_key_ids" {
		mask &= e.keys.mask(key)
	} else {
		if mask&^e.keys.any != 0 {
			c.Conditional++
		}
		mask &= e.keys.any
	}
	if mask == 0 {
		return
	}
	direct := e.direct[scope]
	c.Direct = c.Direct || mask&direct != 0
	c.Shared = c.Shared || mask&^direct != 0
	if mask&e.enforcing != 0 {
		c.Enforce++
	} else {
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

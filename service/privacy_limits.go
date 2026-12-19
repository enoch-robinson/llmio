package service

import "gorm.io/gorm"

// Keep the rollback comparison independent of private policy and endpoint fields.
type revisionLimits struct {
	Version       uint               `json:"version"`
	RetentionDays int                `json:"retention_days"`
	Audit         auditLimits        `json:"audit"`
	Policies      []policyLimits     `json:"policies"`
	Destinations  []destinationLimit `json:"destinations"`
}

type auditLimits struct {
	Level         string `json:"level"`
	Days          int    `json:"days"`
	OriginalHours int    `json:"original_hours"`
}

type policyLimits struct {
	Name             string                 `json:"name"`
	Mode             string                 `json:"mode"`
	Bind             limitBinding           `json:"bind"`
	Secrets          bool                   `json:"secrets,omitempty"`
	Personal         bool                   `json:"personal,omitempty"`
	Infrastructure   bool                   `json:"infrastructure,omitempty"`
	Domains          []string               `json:"domains,omitempty"`
	UncheckedDomains []string               `json:"unchecked_domains,omitempty"`
	AllowUnchecked   []string               `json:"allow_unchecked,omitempty"`
	Associations     []uint                 `json:"association_ids,omitempty"`
	Actions          map[string]limitAction `json:"actions,omitempty"`
}

type limitBinding struct {
	Providers    []uint   `json:"provider_ids,omitempty"`
	Associations []uint   `json:"association_ids,omitempty"`
	Keys         []uint   `json:"auth_key_ids,omitempty"`
	Models       []string `json:"models,omitempty"`
}

type limitAction struct {
	Action  string   `json:"action"`
	Domains []string `json:"domains"`
}

type destinationLimit struct {
	Provider uint   `json:"provider_id"`
	Domain   string `json:"domain"`
}

// PrivacyRevisionLimits reads only the requested revision, never the current fallback.
func PrivacyRevisionLimits(db *gorm.DB, version uint) (revisionLimits, error) {
	if version == 0 {
		return revisionLimits{}, ErrRevision
	}
	cfg, v, err := readPolicy(db, version)
	if err != nil {
		return revisionLimits{}, err
	}
	result := revisionLimits{
		Version:       v,
		RetentionDays: cfg.RetentionDays,
		Audit: auditLimits{
			Level:         cfg.Audit.Level,
			Days:          cfg.Audit.Days,
			OriginalHours: cfg.Audit.OriginalHours,
		},
		Policies:     make([]policyLimits, 0, len(cfg.Policies)),
		Destinations: make([]destinationLimit, 0, len(cfg.Destinations)),
	}
	for _, p := range cfg.Policies {
		limits := policyLimits{
			Name:             p.Name,
			Mode:             p.Mode,
			Bind:             limitBinding(p.Bind),
			Secrets:          p.Secrets,
			Personal:         p.Personal,
			Infrastructure:   p.Infrastructure,
			Domains:          p.Domains,
			UncheckedDomains: p.UncheckedDomains,
			AllowUnchecked:   p.AllowUnchecked,
			Associations:     p.Associations,
			Actions:          make(map[string]limitAction),
		}
		for kind, action := range p.Actions {
			if action.Action == "trusted_only" {
				limits.Actions[kind] = limitAction{Action: action.Action, Domains: action.Domains}
			}
		}
		result.Policies = append(result.Policies, limits)
	}
	for _, d := range cfg.Destinations {
		result.Destinations = append(result.Destinations, destinationLimit{Provider: d.Provider, Domain: d.Domain})
	}
	return result, nil
}

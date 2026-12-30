package models

type CacheDiagnostic struct {
	SessionPolicy        string `json:"session_policy"`
	KeyPresent           bool   `json:"key_present"`
	UpstreamKeyPresent   bool   `json:"upstream_key_present"`
	KeyChanged           *bool  `json:"key_changed,omitempty"`
	SessionHeaderApplied bool   `json:"session_header_applied"`
	CacheMode            string `json:"cache_mode"`
	ExplicitBreakpoints  int    `json:"explicit_breakpoints"`
	SkipReason           string `json:"skip_reason,omitempty"`
}

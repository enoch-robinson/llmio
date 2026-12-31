package models

type ResponsesDiagnostic struct {
	KeyPresent           *bool  `json:"key_present,omitempty"`
	UpstreamKeyPresent   *bool  `json:"upstream_key_present,omitempty"`
	KeyChanged           *bool  `json:"key_changed,omitempty"`
	SessionHeaderPresent bool   `json:"session_header_present"`
	RandomFallback       bool   `json:"random_fallback"`
	SessionSource        string `json:"session_source"`
	PreviousKey          string `json:"previous_key,omitempty"`
	PreviousHeader       string `json:"previous_header,omitempty"`
	Tools                string `json:"tools,omitempty"`
	Instructions         string `json:"instructions,omitempty"`
	Reasoning            string `json:"reasoning,omitempty"`
	History              string `json:"history,omitempty"`
}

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

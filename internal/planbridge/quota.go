package planbridge

import (
	"bytes"
	"encoding/json"
	"errors"
	"math"
	"strconv"
	"strings"
	"time"
)

// QuotaWindow is a validated rate-limit window parsed from a supported Codex
// SSE metadata event. It never contains raw upstream payload.
type QuotaWindow struct {
	Minutes     int64
	UsedPercent float64
	ResetAt     *time.Time
}

type codexRateLimitsEnvelope struct {
	Type             string          `json:"type"`
	LimitName        string          `json:"limit_name"`
	MeteredLimitName string          `json:"metered_limit_name"`
	RateLimits       json.RawMessage `json:"rate_limits"`
}

type codexRateLimits struct {
	LimitName        string          `json:"limit_name"`
	MeteredLimitName string          `json:"metered_limit_name"`
	Primary          json.RawMessage `json:"primary"`
	Secondary        json.RawMessage `json:"secondary"`
}

type codexRateWindow struct {
	UsedPercent   *float64      `json:"used_percent"`
	WindowMinutes *int64        `json:"window_minutes"`
	ResetAt       *quotaResetAt `json:"reset_at"`
}

type quotaResetAt struct {
	time.Time
}

func (r *quotaResetAt) UnmarshalJSON(data []byte) error {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 {
		return errors.New("empty quota reset time")
	}
	if trimmed[0] == '"' {
		var text string
		if err := json.Unmarshal(trimmed, &text); err != nil {
			return err
		}
		t, ok := ParseQuotaResetAt(text)
		if !ok {
			return errors.New("invalid quota reset time")
		}
		r.Time = t
		return nil
	}
	var unix int64
	if err := json.Unmarshal(trimmed, &unix); err != nil {
		return err
	}
	t, ok := unixQuotaResetAt(unix)
	if !ok {
		return errors.New("invalid quota reset time")
	}
	r.Time = t
	return nil
}

// ParseQuotaResetAt parses a supported reset timestamp from header text:
// RFC3339 or positive Unix seconds. It does not guess other formats.
func ParseQuotaResetAt(text string) (time.Time, bool) {
	text = strings.TrimSpace(text)
	if text == "" {
		return time.Time{}, false
	}
	for _, layout := range []string{time.RFC3339, time.RFC3339Nano} {
		if t, err := time.Parse(layout, text); err == nil {
			return validQuotaResetTime(t.UTC())
		}
	}
	if !allDigits(text) {
		return time.Time{}, false
	}
	n, err := strconv.ParseInt(text, 10, 64)
	if err != nil {
		return time.Time{}, false
	}
	return unixQuotaResetAt(n)
}

func unixQuotaResetAt(n int64) (time.Time, bool) {
	if n <= 0 || n > 253402300799 {
		return time.Time{}, false
	}
	return validQuotaResetTime(time.Unix(n, 0).UTC())
}

func validQuotaResetTime(t time.Time) (time.Time, bool) {
	if t.IsZero() || t.Year() < 1970 || t.Year() > 9999 {
		return time.Time{}, false
	}
	return t, true
}

func allDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func (a *adapter) observeEvent(ev *sseEvent) (bool, []QuotaWindow) {
	if a.observer != nil && a.observer.OnEvent != nil {
		a.observer.OnEvent()
	}
	isQuota, windows := parseCodexRateLimitsEvent(ev)
	if isQuota && len(windows) > 0 && a.observer != nil && a.observer.OnQuota != nil {
		a.observer.OnQuota(windows)
	}
	return isQuota, windows
}

func parseCodexRateLimitsEvent(ev *sseEvent) (bool, []QuotaWindow) {
	if ev == nil {
		return false, nil
	}
	quotaNamed := ev.name == "codex.rate_limits"
	if ev.name != "" && ev.name != "message" && !quotaNamed {
		return false, nil
	}
	var env codexRateLimitsEnvelope
	if err := json.Unmarshal(ev.data, &env); err != nil {
		// A malformed optional field must not make the payload public.
		isQuota, _ := quotaDataKind(ev.data)
		return quotaNamed || isQuota, nil
	}
	if ev.name == "" || ev.name == "message" {
		if env.Type != "codex.rate_limits" {
			return false, nil
		}
		quotaNamed = true
	} else if quotaNamed && env.Type != "" && env.Type != "codex.rate_limits" {
		return true, nil
	}
	if !quotaNamed {
		return false, nil
	}
	if namedQuotaScope(env.LimitName, env.MeteredLimitName) {
		return true, nil
	}
	if !rawPresent(env.RateLimits) {
		return true, nil
	}
	var limits codexRateLimits
	if json.Unmarshal(env.RateLimits, &limits) != nil {
		return true, nil
	}
	if namedQuotaScope(limits.LimitName, limits.MeteredLimitName) {
		return true, nil
	}
	windows := make([]QuotaWindow, 0, 2)
	if w, ok := parseRateLimitWindow(limits.Primary); ok {
		windows = append(windows, w)
	}
	if w, ok := parseRateLimitWindow(limits.Secondary); ok {
		windows = append(windows, w)
	}
	return true, windows
}

func namedQuotaScope(names ...string) bool {
	for _, name := range names {
		if strings.TrimSpace(name) != "" {
			return true
		}
	}
	return false
}

func parseRateLimitWindow(raw json.RawMessage) (QuotaWindow, bool) {
	if !rawPresent(raw) {
		return QuotaWindow{}, false
	}
	var w codexRateWindow
	if json.Unmarshal(raw, &w) != nil || w.UsedPercent == nil || w.WindowMinutes == nil {
		return QuotaWindow{}, false
	}
	used := *w.UsedPercent
	minutes := *w.WindowMinutes
	if math.IsNaN(used) || math.IsInf(used, 0) || used < 0 || used > 100 || minutes <= 0 {
		return QuotaWindow{}, false
	}
	var resetAt *time.Time
	if w.ResetAt != nil {
		t := w.ResetAt.Time
		resetAt = &t
	}
	return QuotaWindow{Minutes: minutes, UsedPercent: used, ResetAt: resetAt}, true
}
func quotaDataKind(data []byte) (isQuota, decided bool) {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return false, false
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	tok, err := dec.Token()
	if err != nil {
		return false, false
	}
	if delim, ok := tok.(json.Delim); !ok || delim != '{' {
		return false, false
	}
	for dec.More() {
		keyTok, err := dec.Token()
		if err != nil {
			return false, false
		}
		key, ok := keyTok.(string)
		if !ok {
			return false, false
		}
		if key == "type" {
			valTok, err := dec.Token()
			if err != nil {
				return false, false
			}
			value, ok := valTok.(string)
			if !ok {
				return false, false
			}
			return value == "codex.rate_limits", true
		}
		var skip json.RawMessage
		if err := dec.Decode(&skip); err != nil {
			return false, false
		}
	}
	return false, false
}

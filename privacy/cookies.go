package privacy

import (
	"regexp"
	"strings"
)

var (
	cookieHeader = regexp.MustCompile(`(?i)\bcookie[ \t]*:[ \t]*`)
	sessionName  = regexp.MustCompile(`(?i)^(?:__host-|__secure-)?(?:sid|sess|session|sess_?id|session_?id|connect\.sid|jsessionid|phpsessid|[a-z0-9]+_session|sysauth)$`)
)

// Inspect pairs only in a Cookie or Set-Cookie header or JSON field.
// Preferences, attributes and unrelated lines have no session context.
func (s *scanner) sessionCookies(r *ruleScan, field bool) {
	text := r.text
	for pos := 0; pos < len(text) && s.err == nil; {
		if !field {
			h := cookieHeader.FindStringIndex(text[pos:])
			if h == nil {
				return
			}
			pos += h[1]
		}
		field = false
		for pos < len(text) && s.err == nil {
			sep := strings.IndexAny(text[pos:], ";\r\n")
			if sep < 0 {
				sep = len(text) - pos
			}
			s.sessionPair(r, text[pos:pos+sep], pos+sep)
			pos += sep
			if pos == len(text) {
				return
			}
			pos++
			if text[pos-1] != ';' {
				break
			}
		}
	}
}

func (s *scanner) sessionPair(r *ruleScan, pair string, end int) {
	name, value, ok := strings.Cut(pair, "=")
	if !ok || !sessionName.MatchString(strings.Trim(name, " \t")) {
		return
	}
	value = strings.TrimLeft(value, " \t")
	if len(value) > 0 && (value[0] == '"' || value[0] == '\'') {
		value = value[1:]
	}
	start := end - len(value)
	if i := strings.IndexAny(value, " \t\"',"); i >= 0 {
		value = value[:i]
	}
	if len(value) > 0 {
		s.record(r, "TOKEN", start, start+len(value))
	}
}

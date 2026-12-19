package privacy

import (
	"encoding/json"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// Nested records retain their protocol rule independently of the grammar
// that decoded the enclosing literal.
type literalSource uint8

const (
	literalNone literalSource = iota
	literalJSON
	literalCode
)

func (s *scanner) literalEmitter(emit credentialEmitter, source literalSource) credentialEmitter {
	return func(kind, rule string, start, end int) {
		s.literalSource = source
		emit(kind, rule, start, end)
		s.literalSource = literalNone
	}
}

// Parse each enabled scope once, then apply its policies independently.
// Only the parsers supply spans. Syntax preconditions below can skip work,
// but cannot produce a finding or switch to a legacy detector.
func (s *scanner) parsed(text, key string) error {
	// Display scans must still cover credentials and personal data even
	// when the corresponding request-side policy switches are off.
	expanded, focused, personal, infra := s.projection, false, s.projection, false
	for _, p := range s.plan.policies {
		if p.Secrets && !s.projection {
			if p.CredentialScope == "focused" {
				focused = true
			} else {
				expanded = true
			}
		}
		personal = personal || p.Personal
		infra = infra || p.Infrastructure
	}
	// The plain walker admits no personal field names. Without these
	// bytes neither a mailbox, a numeric identity nor a URL query can parse.
	if s.indexed && s.flags&(flagAt|flagDigit|flagSeparator) == 0 {
		personal = false
	}
	var pass struct {
		seen    map[match]bool
		focused bool
	}
	dispatch := func(kind, rule string, start, end int) {
		if s.err != nil {
			return
		}
		m := match{start: start, end: end, kind: kind}
		if pass.seen[m] {
			return
		}
		if len(pass.seen) >= 4096 {
			s.err = Limit
			return
		}
		if pass.seen == nil {
			pass.seen = make(map[match]bool)
		}
		pass.seen[m] = true
		s.auditRule = rule
		for _, p := range s.plan.policies {
			if s.projection {
				s.hit(p, text, kind, start, end)
				return
			}
			enabled := p.Secrets && (p.CredentialScope == "focused") == pass.focused
			switch rule {
			case "ip_address":
				enabled = p.Infrastructure
			case "mailbox", "card_field", "phone_field", "identity_field":
				enabled = p.Personal
			}
			if enabled {
				s.hit(p, text, kind, start, end)
				if s.err != nil {
					return
				}
			}
		}
	}
	emit := dispatch
	if len(s.markers) > 0 {
		emit = func(kind, rule string, start, end int) {
			i := sort.Search(len(s.markers), func(i int) bool { return s.markers[i].end > start })
			for _, tag := range s.markers[i:] {
				if tag.start >= end {
					break
				}
				// Fragments around a marker are not independent literals.
				s.literalSource = literalNone
				if start < tag.start {
					dispatch(kind, rule, start, tag.start)
				}
				start = tag.end
			}
			if start < end {
				dispatch(kind, rule, start, end)
			}
		}
	}
	if expanded || focused {
		at := time.Now()
		input := s.credentialInput(text)
		code := strings.Contains(text, "=") && strings.ContainsAny(text, "\"'`")
		if expanded {
			parseCredentials(input, key, emit)
			if code && s.err == nil {
				parseCode(text, emit)
			}
		}
		if focused && s.err == nil {
			pass.focused = true
			clear(pass.seen)
			// Only the grammar can attest an escaped literal.
			jsonLiteral, codeLiteral := emit, emit
			if strings.Contains(text, `\`) {
				jsonLiteral = s.literalEmitter(emit, literalJSON)
				if code {
					codeLiteral = s.literalEmitter(emit, literalCode)
				}
			}
			parseScopedCredentials(input, key, emit, jsonLiteral)
			if code && s.err == nil {
				parseScopedCode(text, emit, codeLiteral)
			}
		}
		s.plan.Profile.Credentials += time.Since(at)
	}
	if s.err == nil && (personal || infra) {
		at := time.Now()
		parsePersonal(text, key, personal, infra, emit)
		if personal {
			s.plan.Profile.Personal += time.Since(at)
		} else {
			s.plan.Profile.Other += time.Since(at)
		}
	}
	return s.err
}

// Embedded literals retain their escapes for restoration. Reconstruct the
// decoded alias on each hit (also on history replay), never in the index.
func (s *scanner) rememberLiteralAlias(text string, start, end int) {
	if start == 0 || end == len(text) || !strings.Contains(text[start:end], `\`) {
		return
	}
	raw := text[start:end]
	var value string
	switch s.auditRule {
	case "code_literal":
		if text[start-1] == '`' {
			return
		}
		v, err := strconv.Unquote(text[start-1 : end+1])
		if err != nil {
			return
		}
		value = v
	case "structured_field", "http_auth", "jwt_structure", "private_key", "url_credential":
		if s.literalSource == literalCode {
			v, err := strconv.Unquote(`"` + raw + `"`)
			if err != nil {
				return
			}
			value = v
		} else if json.Unmarshal([]byte(`"`+raw+`"`), &value) != nil {
			return
		}
	default:
		return
	}
	if value != "" && value != raw && utf8.ValidString(value) {
		s.rememberSensitive(value)
		s.plan.rememberMixed(value, true)
	}
}

// Brackets in a gateway marker are illegal in URL userinfo. Keep the
// original byte positions so a masked password cannot hide new query
// fields. Only substitute verified markers inside an authority, never
// caller-provided text. All policy and alias work uses the original bytes.
func (s *scanner) credentialInput(text string) string {
	if len(s.markers) == 0 || !strings.Contains(text, "://") {
		return text
	}
	var input []byte
	var pos, authority, end int
	for _, tag := range s.markers {
		if tag.start >= pos {
			line, _, _ := strings.Cut(text[tag.start:], "\n")
			pos = tag.start + len(line) + 1
			start := strings.LastIndexByte(text[:tag.start], '\n') + 1
			raw := text[start : pos-1]
			scheme, rest, ok := strings.Cut(raw, "://")
			if !ok {
				authority, end = 0, 0
				continue
			}
			authority = start + len(scheme) + 3
			if i := strings.IndexAny(rest, "/?#"); i >= 0 {
				rest = rest[:i]
			}
			end = authority + strings.LastIndexByte(rest, '@')
		}
		if tag.start >= authority && tag.end <= end {
			if input == nil {
				input = []byte(text)
			}
			for i := tag.start; i < tag.end; i++ {
				input[i] = 'x'
			}
		}
	}
	if input != nil {
		return view(input)
	}
	return text
}

// parseCredentialURL emits only two component types: a password after the
// userinfo colon and a query value after '='. Only the latter maps '+' to
// space. Decode the original span once, never a surrounding URL or alias.
func (s *scanner) rememberURLAlias(text string, start, end int, focused bool) {
	raw := text[start:end]
	if start == 0 || !strings.ContainsAny(raw, "%+") {
		return
	}
	var value string
	var err error
	switch text[start-1] {
	case ':':
		value, err = url.PathUnescape(raw)
	case '=':
		value, err = url.QueryUnescape(raw)
	default:
		return
	}
	if err != nil || value == "" || value == raw || !utf8.ValidString(value) {
		return
	}
	s.rememberSensitive(value)
	if !s.projection {
		s.plan.rememberMixed(value, focused)
	}
}

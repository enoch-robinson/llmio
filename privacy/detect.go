package privacy

import (
	"context"
	"hash"
	"strings"
	"unicode"
	"unicode/utf8"
)

type match struct {
	start, end int
	kind       string
	exact      credentialSet
	focused    bool
}

// Copies are a second pass within the same stage. They share its budget
// and never upgrade a forwarding scan to a reversible input scan.
type scanStage uint8

const (
	inputScan scanStage = iota
	forwardScan
)

const (
	maxScanHits   = 4096
	maxScanWork   = 256 << 20
	maxValueBytes = 1 << 20
)

func copyWord(r rune) bool {
	return unicode.IsLetter(r) || unicode.IsNumber(r) || unicode.IsMark(r) || unicode.Is(unicode.Pc, r)
}

func boundary(s string, start, end int) bool {
	before, _ := utf8.DecodeLastRuneInString(s[:start])
	after, _ := utf8.DecodeRuneInString(s[end:])
	return !copyWord(before) && !copyWord(after)
}

type scanner struct {
	analysis                  *analysisCollector
	history                   historyScan
	shortClean                [8]cleanScalar
	nextClean                 int
	clean                     cleanScalar
	container                 string
	auditField                int
	auditRole                 string
	auditPath, auditRule      string
	auditKey                  bool
	literalSource             literalSource
	tagMAC                    hash.Hash
	path                      string
	scalarBytes, segmentStart int
	blocks                    []textField
	plan                      *Plan
	ctx                       context.Context
	hits                      []match
	markers                   []match
	count                     int
	stage                     scanStage
	knownOnly                 bool
	convertedChat             bool
	err                       error
}

func (s *scanner) countHit() error {
	s.count++
	if s.count > maxScanHits {
		return Limit
	}
	return nil
}

// Work is cumulative across forwarding attempts, including a failed search.
func (p *Plan) chargeWork(size int) error {
	p.work += size
	if p.work > maxScanWork {
		return Limit
	}
	return nil
}

func (p *compiled) actionFor(kind string) Action {
	act := p.Actions[kind]
	if p.Mode == "observe" {
		act.Action = "observe"
	} else if act.Action == "" {
		act.Action = "mask"
	}
	return act
}

func (s *scanner) hit(policy *compiled, text, kind string, start, end int) {
	if s.err != nil || start >= end {
		return
	}
	if s.history.pending != nil {
		s.rememberMatch(policy, kind, start, end)
	}
	m := match{start: start, end: end, kind: kind}
	m.focused = policy.CredentialScope == "focused" && credentialClass(kind) != 0
	// The enclosing authorization mask protects payload copies even
	// when the payload's own policy only warns or exempts it.
	if n := len(s.hits); s.auditRule == "http_auth" && n > 0 {
		outer := s.hits[n-1]
		if outer.focused == m.focused && outer.start < start && outer.end >= end {
			s.plan.rememberMixed(text[start:end], m.focused)
		}
	}
	if s.exempt(policy, m, text[start:end]) {
		return
	}
	if err := s.countHit(); err != nil {
		s.err = err
		return
	}
	if !s.applyPolicy(policy, text, m) {
		return
	}
	if m.focused && s.literalSource != literalNone {
		s.rememberLiteralAlias(text, start, end)
	}
	if s.auditRule == "url_credential" {
		s.rememberURLAlias(text, start, end, m.focused)
	}
	if s.stage == forwardScan && text[start:end] != "[REDACTED]" {
		// Forwarding-only values never receive a reversible tag.
		s.plan.rememberScopedLiteral(text[start:end], kind, m.focused)
	}
	s.hits = append(s.hits, m)
}

// Both input and forwarding evaluate destination restrictions. Only the
// initial request contributes detector counts and audit details.
func (s *scanner) applyPolicy(policy *compiled, text string, m match) bool {
	p := s.plan
	act := policy.actionFor(m.kind)
	if s.stage == inputScan {
		if p.preview != nil && !s.knownOnly {
			p.preview.record(policy, m.kind, act.Action)
		}
		if p.Counts == nil {
			p.Counts = map[string]int{}
		}
		p.Counts[m.kind]++
		if s.tracking() {
			s.auditMatch(policy, text, m.kind, m.start, m.end)
		}
	}
	if policy.Mode == "enforce" && policy.RouteTo != "" {
		if p.Route != "" && p.Route != policy.RouteTo {
			s.err = Unavailable
			return false
		}
		p.Route = policy.RouteTo
	}
	switch act.Action {
	case "block":
		s.err = Blocked
	case "trusted_only":
		p.constraints = append(p.constraints, act.Domains)
	case "observe", "warn":
		p.Warned++
	default:
		return true
	}
	return false
}

// An alias or nested payload is not a single-category restoration grant,
// even when an earlier scalar already created a tag for the same bytes.
func (p *Plan) rememberMixed(value string, focused bool) {
	p.rememberScopedLiteral(value, "MIXED", focused)
	if tag := p.copies[value].tag; tag != "" {
		prev := p.values[tag]
		prev.Kind, prev.exact = "MIXED", 0
		p.values[tag] = prev
	}
}

func (s *scanner) detect(text, key string) error {
	if text == "" {
		return nil
	}
	if s.ctx.Err() != nil {
		return Unavailable
	}
	if s.knownOnly {
		if n := len(s.plan.copies); n > 1 && s.plan.excludes(text) {
			// Keep the same virtual work budget as individual searches.
			if n > (maxScanWork-s.plan.work)/len(text) {
				return Limit
			}
			return s.plan.chargeWork(len(text) * n)
		}
		for v, rule := range s.plan.copies {
			if err := s.known(text, v, rule); err != nil {
				return err
			}
		}
		return nil
	}
	if len(text) <= 128 && (s.stage == forwardScan || key == "@key" || key == "role") {
		return s.shortRules(text, key)
	}
	if len(text) >= 2048 && len(text) <= 256<<10 && !strings.Contains(text, Prefix) {
		return s.historyRules(text, key)
	}
	return s.parsed(text, key)
}

func (s *scanner) known(text, v string, rule copyRule) error {
	if err := s.plan.chargeWork(len(text)); err != nil {
		return err
	}
	if len(text) >= 512 && len(v) <= 128 && strings.Contains(v, "@") && !strings.Contains(text, "@") {
		return nil
	}
	bounded := rule.scope == copyFocused
	kind := rule.alias
	for offset := 0; offset < len(text); {
		i := strings.Index(text[offset:], v)
		if i < 0 {
			break
		}
		i += offset
		if rule.tag != "" && offset == 0 {
			kind = s.plan.values[rule.tag].Kind
		}
		if (!bounded || boundary(text, i, i+len(v))) && !s.exemptKnown(v, kind, rule.alias, i, i+len(v)) {
			if err := s.countHit(); err != nil {
				return err
			}
			s.hits = append(s.hits, match{start: i, end: i + len(v), kind: kind, focused: bounded})
		}
		// Overlapping copies can start one byte after the previous hit.
		// Count the bytes rechecked by the next search against the budget.
		offset = i + 1
		if len(v) > 1 {
			if err := s.plan.chargeWork(len(v) - 1); err != nil {
				return err
			}
		}
	}
	return nil
}

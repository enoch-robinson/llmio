package privacy

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"hash"
	"strings"
	"sync/atomic"
	"time"
)

// ScanProfile aggregates rule execution across input and forwarding checks.
// Store durations in nanoseconds so short fields accumulate before rounding.
type ScanProfile struct {
	Credentials time.Duration `json:"credentials_ns"`
	Personal    time.Duration `json:"personal_ns"`
	Other       time.Duration `json:"other_ns"`
	Eligible    int           `json:"eligible"`
	Reused      int           `json:"reused"`
	ReusedBytes int           `json:"reused_bytes"`
	Local       int           `json:"local"`
}

// One bounded index per compiled engine. Entries never retain source strings,
// replacements, restored values or policy decisions. Collisions only evict.
// Expiry limits reuse; publishing or rolling back creates a fresh engine.
type historyIndex struct {
	secret [32]byte
	slots  [4096]atomic.Pointer[historyEntry]
}

func newHistoryIndex() *historyIndex {
	h := new(historyIndex)
	rand.Read(h.secret[:])
	return h
}

type historyEntry struct {
	digest  [32]byte
	expires time.Time
	matches []historyMatch
}

type historyMatch struct {
	why           evidence
	policy        uint8
	literalSource literalSource
	kind, rule    string
	start, end    int
}

type historyScan struct {
	mac     hash.Hash
	scratch []byte
	pending *historyEntry
}

// Include all inputs to the deterministic rules, including policy order and
// the consumed match budget. Protocol walking, table decoding, known-value
// propagation, field exceptions and IO projections are never memoized.
func (s *scanner) historyRules(text, key string) error {
	switch key {
	case "content", "text", "input", "output", "system", "instructions":
	default:
		return s.rules(text, key)
	}
	p := s.plan
	if p.Engine == nil || p.history == nil || p.Key == 0 || len(p.policies) == 0 || !s.cacheableRules() {
		return s.rules(text, key)
	}
	h := p.history()
	if s.history.mac == nil {
		s.history.scratch = make([]byte, 4096)
		s.history.mac = hmac.New(sha256.New, h.secret[:])
	}
	mac := s.history.mac
	mac.Reset()
	var header [76]byte
	binary.LittleEndian.PutUint64(header[:], uint64(p.Key))
	binary.LittleEndian.PutUint16(header[8:], uint16(s.count))
	header[10] = byte(len(p.policies))
	header[11] = byte(len(key))
	for i, r := range p.policies {
		header[12+i] = r.index
	}
	mac.Write(header[:12+len(p.policies)])
	mac.Write([]byte(key))
	// Reuse one request-local buffer rather than copying each full scalar.
	for rest := text; len(rest) > 0; {
		n := copy(s.history.scratch, rest)
		mac.Write(s.history.scratch[:n])
		rest = rest[n:]
	}
	var digest [32]byte
	mac.Sum(digest[:0])
	slot := &h.slots[int(binary.LittleEndian.Uint16(digest[:]))%len(h.slots)]
	p.Profile.Eligible++
	if entry := slot.Load(); entry != nil && entry.digest == digest && time.Now().Before(entry.expires) {
		p.Profile.Reused++
		p.Profile.ReusedBytes += len(text)
		s.auditKey = false
		for _, m := range entry.matches {
			s.auditRule = m.rule
			s.literalSource = m.literalSource
			s.hitWithEvidence(&p.Engine.policies[m.policy], text, m.kind, m.start, m.end, m.why)
			s.literalSource = literalNone
			if s.err != nil {
				return s.err
			}
		}
		return nil
	}
	s.history.pending = &historyEntry{digest: digest}
	err := s.rules(text, key)
	if entry := s.history.pending; err == nil && entry != nil {
		entry.expires = time.Now().Add(5 * time.Minute)
		slot.Store(entry)
	}
	s.history.pending = nil
	return err
}

// Capture only built-in rule identifiers and byte ranges. Replaying hit
// derives audit role/path, original excerpts and actions from this request.
func (s *scanner) rememberMatch(p *compiled, kind string, start, end int, why evidence) {
	entry := s.history.pending
	if len(entry.matches) >= 8 {
		s.history.pending = nil
		return
	}
	entry.matches = append(entry.matches, historyMatch{
		policy: p.index, kind: kind, rule: s.auditRule, start: start, end: end, why: why,
		literalSource: s.literalSource,
	})
}

func (s *scanner) cacheableRules() bool {
	for _, p := range s.plan.policies {
		if len(p.fields) != 0 || len(p.Allow) != 0 {
			return false
		}
	}
	return true
}

func (s *scanner) canIndex(text string) bool {
	return !s.indexed && !s.projection && len(text) >= 2048 && len(text) <= 256<<10 && !strings.Contains(text, Prefix)
}

// The complete marker changes per request, but the short segments either
// side of it, JSON keys and roles often recur hundreds of times in one walk.
type cleanScalar struct {
	text, key string
	count     int
}

func (s *scanner) shortRules(text, key string) error {
	current := cleanScalar{text, key, s.count}
	for _, entry := range s.shortClean {
		if entry == current {
			s.plan.Profile.Local++
			return nil
		}
	}
	if err := s.rules(text, key); err != nil {
		return err
	}
	if s.count == current.count && s.cacheableRules() {
		s.shortClean[s.nextClean] = current
		s.nextClean = (s.nextClean + 1) % len(s.shortClean)
	}
	return nil
}

// During propagation the dictionary can grow when overlapping spans merge.
// Any match needs both enough bytes and the suffix shared by every literal.
// A short suffix lets strings.Contains use the platform's vectorized search.
type literalFilter struct {
	count, shortest int
	suffix          string
}

func (f *literalFilter) excludes(text string, known map[string]string) bool {
	if len(known) != f.count {
		// Fall back after growth rather than repeatedly rebuilding the filter.
		if f.count != 0 {
			return false
		}
		f.count = len(known)
		f.shortest = maxBody
		first := true
		for v := range known {
			f.shortest = min(f.shortest, len(v))
			if first {
				first = false
				f.suffix = v[max(0, len(v)-4):]
			} else {
				for !strings.HasSuffix(v, f.suffix) {
					f.suffix = f.suffix[1:]
				}
			}
		}
	}
	return len(text) < f.shortest || !strings.Contains(text, f.suffix)
}

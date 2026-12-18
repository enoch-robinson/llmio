package privacy

import (
	"regexp"
	"strings"
)

// Keep the two searches independent: consuming a quoted value in the bare
// search would hide nested assignments. Only a complete quoted candidate owns
// its prefix. Truncated strings, query values and inner labels still get the
// normal fallback, including on the dense (non-indexed) scan.
func (s *scanner) credentialAssignments(r *ruleScan, starts *candidateStarts) {
	if r.flags&flagQuote == 0 {
		s.applyAt(r, "SECRET", starts, assignmentRule, assignmentCandidate)
		return
	}
	var quoted map[int]int
	s.applyAt(r, "SECRET", starts, quotedRule, func(c candidate) (int, int) {
		if quoted == nil {
			quoted = make(map[int]int)
		}
		quoted[c.start] = c.end
		a, b := c.keep(!parallelLabels(c))
		if a < b {
			if inner, ok := bearerInner(c.text, c.start, c.end); ok {
				if len(r.policy.Allow) == 0 && len(r.policy.fields) == 0 || !s.credentialExempt(r, "SECRET", a, b) {
					quoted[inner] = c.end
				}
			}
		}
		return a, b
	})
	s.applyAt(r, "SECRET", starts, assignmentRule, func(c candidate) (int, int) {
		if c.end <= quoted[c.start] {
			return 0, 0
		}
		return assignmentCandidate(c)
	})
}

func bearerInner(text string, start, end int) (int, bool) {
	if end-start < 7 || !strings.EqualFold(text[start:start+6], "bearer") {
		return 0, false
	}
	i := start + 6
	if strings.IndexByte(" \t\r\n\f", text[i]) < 0 {
		return 0, false
	}
	for i < end && strings.IndexByte(" \t\r\n\f", text[i]) >= 0 {
		i++
	}
	return i, i < end
}

// Mirror the exception check performed when the quoted value is recorded.
// If the complete value is allowed or exempted, the inner bearer token keeps
// its independent SECRET evaluation.
func (s *scanner) credentialExempt(r *ruleScan, kind string, start, end int) bool {
	if s.projection {
		return false
	}
	text := r.text
	if w := s.width; w != nil && w.view != nil {
		text, start, end = w.view.raw, w.view.offset(start), w.view.offset(end)
	}
	value := text[start:end]
	for _, allowed := range r.policy.Allow[kind] {
		if allowed == value {
			return true
		}
	}
	if len(r.policy.fields) == 0 {
		return false
	}
	return r.policy.fields[fieldMatch{s.exactPath(start, end), kind, value}]
}

// A pair of sentence labels has different leading words but repeats the
// entire multi-word subject. Require quoted mapping syntax on both sides;
// a credential field or a passphrase on its own is not evidence of UI text.
var labelSentence = regexp.MustCompile(`^\p{Lu}\p{Ll}+ \p{Ll}+(?: \p{Ll}+)+$`)

func parallelLabels(c candidate) bool {
	if c.end-c.start > 128 || !labelSentence.MatchString(c.value()) {
		return false
	}
	q := c.text[c.start-1]
	before, ok := strings.CutSuffix(strings.TrimRight(c.text[:c.start-1], " \t"), ":")
	if !ok {
		return false
	}
	before = strings.TrimRight(before, " \t")
	if len(before) < 2 || before[len(before)-1] != q {
		return false
	}
	end := len(before) - 1
	base := max(0, end-129)
	i := strings.LastIndexByte(before[base:end], q)
	if i < 0 {
		return false
	}
	prev := strings.TrimRight(before[:base+i], " \t")
	next := strings.TrimLeft(c.text[c.fullEnd:], " \t")
	if len(prev) > 0 && !strings.ContainsAny(prev[len(prev)-1:], "{,\r\n") ||
		len(next) > 0 && !strings.ContainsAny(next[:1], "},\r\n") {
		return false
	}
	key := before[base+i+1 : end]
	if !labelSentence.MatchString(key) {
		return false
	}
	left, subject, _ := strings.Cut(key, " ")
	right, other, _ := strings.Cut(c.value(), " ")
	return left != right && subject == other
}

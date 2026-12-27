package privacy

import (
	"regexp"
	"slices"
	"strings"
)

// Compile both forms from one expression. The suffix search is anchored
// to a proven candidate start but never truncates the value.
type anchoredRule struct{ full, at *regexp.Regexp }

var (
	labelRule      = anchored(keyLabel)
	spokenRule     = anchored(spokenKey)
	describedRule  = anchored(describedKey)
	authRule       = anchored(authKey)
	assignmentRule = anchored(assignment)
	quotedRule     = anchored(quotedAssignment)
	wordsRule      = anchored(words)
)

func anchored(rx *regexp.Regexp) anchoredRule {
	return anchoredRule{rx, regexp.MustCompile(`\A(?:` + rx.String() + `)`)}
}

const (
	sparseMin = 2048
	// The shortest provider prefixes are three bytes (sk-, SG., hf_).
	minKeyPayload  = 8
	minProviderKey = 3 + minKeyPayload
)

// A negative count requests the original full scan. Keep small lists inline;
// dense source fields can grow up to the existing candidate limit.
type candidateStarts struct {
	offsets [64]int
	dense   []int
	n       int
}

func (a *candidateStarts) add(i int) {
	if a.n < 0 || a.n == 4096 {
		a.n = -1
		return
	}
	if a.n < len(a.offsets) {
		a.offsets[a.n] = i
	} else {
		if a.dense == nil {
			a.dense = append(make([]int, 0, 128), a.offsets[:]...)
		}
		a.dense = append(a.dense, i)
	}
	a.n++
}

func (a *candidateStarts) positions() []int {
	if a.dense != nil {
		return a.dense
	}
	return a.offsets[:a.n]
}

// The unquoted English alternatives start at a word-initial "api".
// Reverse labels, service_api_key and dense input use the full search.
func (a *candidateStarts) addLabel(text string, i int) {
	if a.n < 0 || i > 0 && (asciiLetter(text[i-1]) || decimal(text[i-1])) {
		return
	}
	if i > 0 && text[i-1] == '_' ||
		i >= 7 && strings.EqualFold(text[i-7:i], "chiave ") ||
		i >= 7 && strings.EqualFold(text[i-7:i], "as the ") ||
		i >= 8 && strings.EqualFold(text[i-8:i], "as your ") ||
		i >= 9 && strings.EqualFold(text[i-9:i], "clave de ") {
		a.n = -1
		return
	}
	a.add(i)
}

// Return the value offset only if the separator excludes both prose
// alternatives. addLabel already checked the word boundary.
func directKey(text string, start int) int {
	i := start + 3
	if i < len(text) && (text[i] == ' ' || text[i] == '_' || text[i] == '-') {
		i++
	}
	if i+3 >= len(text) || !strings.EqualFold(text[i:i+3], "key") {
		return 0
	}
	end := i + 3
	if text[end] == ':' || text[end] == '=' {
		return end + 1
	}
	// With whitespace, a bare "=value" can also be conversational.
	// Only skip the prose rules if the equals sign is a separate token.
	for end < len(text) && (text[end] == ' ' || text[end] == '\t') {
		end++
	}
	if end < len(text) && (text[end] == ':' || text[end] == '=' && end+1 < len(text) && text[end+1] == ' ') {
		return end + 1
	}
	return 0
}

// If the entire value is one whitespace-delimited provider key, its
// alphabet excludes every label delimiter. Reuse this exact match for
// both rules, but still apply them in their original order. For embedded
// keys, Bearer, punctuation or mixed tokens let the label regexp decide.
func (p *providerTokens) wholeKey(text string, pos int) providerSpan {
	if p.n <= 0 {
		return providerSpan{}
	}
	for pos < len(text) && text[pos] == ' ' {
		pos++
	}
	i, found := slices.BinarySearchFunc(p.spans[:p.n], pos, func(s providerSpan, pos int) int { return s.start - pos })
	if !found {
		return providerSpan{}
	}
	span := &p.spans[i]
	if !span.whole {
		token := text[pos:span.end]
		span.whole = len(api.FindString(token)) == len(token)
	}
	return *span
}

// A direct assignment excludes both conversational alternatives.
// For the label itself, reuse the provider span only when the value
// consists entirely of that key. Return the untrimmed end to preserve
// the regexp's non-overlapping search order.
func (s *scanner) applyDirect(r *ruleScan, rule anchoredRule, start int) (end int, handled bool) {
	pos := directKey(r.text, start)
	if pos == 0 {
		return 0, false
	}
	switch rule.full {
	case spokenKey, describedKey:
		return 0, true
	case keyLabel:
		span := r.providers.wholeKey(r.text, pos)
		if span.whole {
			s.record(r, "API_KEY", span.start, providerEnd(candidate{text: r.text, end: span.end}))
			return span.end, true
		}
	}
	return 0, false
}

// Include a query delimiter left out of the label index. In access_token
// and refresh_token the assignment index points at the suffix "token".
func queryStart(text string, start int) int {
	if start >= 3 && start+6 <= len(text) && strings.EqualFold(text[start:start+6], "secret") {
		end := start
		if text[end-1] == '_' || text[end-1] == '-' {
			end--
		}
		if end >= 6 && strings.EqualFold(text[end-6:end], "client") {
			start = end - 6
		} else if end >= 3 && strings.EqualFold(text[end-3:end], "api") {
			start = end - 3
		}
	} else if start >= 7 && strings.EqualFold(text[start-7:start], "access_") {
		start -= 7
	} else if start >= 8 && strings.EqualFold(text[start-8:start], "refresh_") {
		start -= 8
	}
	if start > 0 && (text[start-1] == '?' || text[start-1] == '&') {
		return start - 1
	}
	return -1
}

func (s *scanner) applyAt(r *ruleScan, kind string, starts *candidateStarts, rule anchoredRule, accept func(candidate) (int, int)) {
	if s.err != nil {
		return
	}
	if starts.n < 0 || s.count+starts.n > maxScanHits {
		s.apply(r, kind, rule.full, accept)
		return
	}
	end := 0
	for _, start := range starts.positions() {
		if s.err != nil {
			return
		}
		if start < end {
			continue
		}
		// Query alternatives include the delimiter, which precedes the
		// indexed label. Only consume it if the query grammar matches.
		if rule.full == keyLabel || rule.full == assignment {
			if q := queryStart(r.text, start); q >= end {
				if pair := rule.at.FindStringSubmatchIndex(r.text[q:]); pair != nil {
					end = q + pair[1]
					s.recordPair(r, kind, pair, q, accept)
					continue
				}
			}
		}
		if starts == &r.api {
			if stop, handled := s.applyDirect(r, rule, start); handled {
				end = stop
				continue
			}
		}
		if (rule.full == assignment || rule.full == quotedAssignment || rule.full == keyLabel) && syntaxOnly(r.text, start, rule) {
			continue
		}
		if pair := rule.at.FindStringSubmatchIndex(r.text[start:]); pair != nil {
			end = start + pair[1]
			s.recordPair(r, kind, pair, start, accept)
		}
	}
}

// Every provider prefix contains '-', '_', 'A' or 'S' (flagAPI).
// The whole pattern is whitespace-free, so a token containing one
// or more of these markers needs only one search. A dense field
// falls back to the full rule rather than dropping later candidates.
type providerSpan struct {
	start, end int
	whole      bool
}

type providerTokens struct {
	spans      [64]providerSpan
	n, until   int
	maxMatches int
}

func (p *providerTokens) add(text string, at int) {
	if p.n < 0 || at < p.until {
		return
	}
	end := at + 1
	for end < len(text) && text[end] > ' ' {
		end++
	}
	p.until = end
	if end-at <= minKeyPayload {
		return
	}
	start := at
	for start > 0 && text[start-1] > ' ' {
		start--
	}
	if end-start < minProviderKey {
		return
	}
	// All provider formats require a contiguous eight-byte payload
	// (escaped underscores only increase the encoded length).
	if !providerPayload(text[at+1 : end]) {
		return
	}
	if p.n == len(p.spans) {
		p.n = -1
		return
	}
	p.spans[p.n].start, p.spans[p.n].end = start, end
	p.n++
	// If a token might exhaust the global candidate budget, let the full
	// matcher count even rejected matches before any policy action runs.
	p.maxMatches += (end - start) / minProviderKey
}

func (s *scanner) providerKeys(r *ruleScan) {
	if s.err != nil {
		return
	}
	if !r.indexedHints && len(r.text) >= sparseMin {
		r.indexHints()
	}
	if !r.indexedHints || r.providers.n < 0 || s.count+r.providers.maxMatches > maxScanHits {
		s.apply(r, "API_KEY", api, apiCandidate)
		return
	}
	for _, span := range r.providers.spans[:r.providers.n] {
		for start := span.start; span.end-start >= minProviderKey; {
			pair := []int{0, span.end - start}
			if !span.whole {
				pair = api.FindStringIndex(r.text[start:span.end])
			}
			if pair == nil {
				break
			}
			s.recordPair(r, "API_KEY", pair, start, apiCandidate)
			if s.err != nil {
				return
			}
			start += pair[1]
		}
	}
}

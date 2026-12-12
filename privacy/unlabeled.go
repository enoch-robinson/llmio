package privacy

import (
	"math/bits"
	"strings"
)

// A separate opt-in policy: a random-looking identifier is not proof that it
// is a credential. Scan whole tokens, never a matching substring of a long ID.
var credentialBytes = func() (table [256]bool) {
	for _, c := range []byte("abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789_!$%#^&*()+.~-") {
		table[c] = true
	}
	return
}()

func (s *scanner) unlabeled(p *compiled, text string, labeled map[match]bool) {
	for i := 0; i < len(text); {
		if !credentialBytes[text[i]] {
			i++
			continue
		}
		start := i
		for i < len(text) && credentialBytes[text[i]] {
			i++
		}
		if i-start < 8 {
			continue
		}
		end := i
		query := start > 1 && text[start-1] == '=' && queryParameter(text, start-1)
		if query {
			if cut := strings.IndexAny(text[start:end], "&#"); cut >= 0 {
				end = start + cut
				if end == start {
					continue
				}
			}
		}
		if text[end-1] == '.' {
			end--
		}
		if end-start < 8 || end-start > 128 {
			continue
		}
		// Do not take a fragment of an address, path or escaped sequence.
		if !standaloneCredential(text, start, i) {
			continue
		}
		// In delimited records an empty element can precede a value.
		// Restrict splitting to the three-letter segment + qualifier form.
		if v := text[start:end]; len(v) >= 15 && v[3] == '+' && decimal(v[4]) && v[5:7] == "++" && allCaps(v[:3]) {
			start += 7
		}
		if text[start] == '(' && text[end-1] == ')' {
			start++
			end--
		}
		if end-start < 8 {
			continue
		}
		v := text[start:end]
		kind := credentialShape(v, 0)
		if kind == "" && query && credentialLink(text, start-1) && credentialShape(v, 10) != "" {
			kind = "SECRET"
		}
		if kind == "" && prefixedCredential(v) {
			kind = "API_KEY"
		}
		if kind != "" {
			// Do not extend an explicit label over its surrounding punctuation.
			if labeled[match{start: start, end: end, kind: kind}] ||
				text[end-1] == ')' && labeled[match{start: start, end: end - 1, kind: kind}] ||
				text[start] == '*' && labeled[match{start: start + 1, end: end, kind: kind}] {
				continue
			}
			s.hit(p, text, kind, start, end)
			if s.err != nil {
				return
			}
		}
	}
}

func allCaps(s string) bool {
	for i := range len(s) {
		if s[i] < 'A' || s[i] > 'Z' {
			return false
		}
	}
	return true
}

func standaloneCredential(text string, start, end int) bool {
	if start > 0 {
		switch text[start-1] {
		case '@', '\\':
			return false
		case '/':
			// A financial message field can begin with :NN:/.
			if start < 5 || text[start-5] != ':' || text[start-2] != ':' || !decimal(text[start-4]) || !decimal(text[start-3]) {
				return false
			}
		}
	}
	if end == len(text) {
		return true
	}
	switch text[end] {
	case '@', '/':
		return false
	case '\\':
		return strings.HasPrefix(text[end:], "\\\n") || strings.HasPrefix(text[end:], "\\\r\n")
	}
	return true
}

func decimal(b byte) bool { return b >= '0' && b <= '9' }

// suffixMin is nonzero only for an independently checked prefix payload.
func credentialShape(v string, suffixMin int) string {
	var seen [2]uint64
	var upper, lower, digits, changes, special, separators int
	hex := true
	previous := byte(0)
	for i := 0; i < len(v); i++ {
		c := v[i]
		seen[c>>6] |= 1 << (c & 63)
		var class byte
		switch {
		case c >= 'a' && c <= 'z':
			lower++
			class = 'a'
			hex = hex && c <= 'f'
		case c >= 'A' && c <= 'Z':
			upper++
			class = 'A'
			hex = hex && c <= 'F'
		case decimal(c):
			digits++
			class = '0'
		default:
			hex = false
			class = '!'
			switch c {
			case '-', '_', '.':
				separators++
			case '~':
				return ""
			case '(', ')':
				// Parentheses alone are weak evidence: common in prose and code.
			case '+', '*':
				if i == 0 {
					special++
				}
			default:
				special++
			}
		}
		if i > 0 && previous != class {
			changes++
		}
		previous = class
	}
	if lower < 2 || upper < 2 || digits < 1 || changes*2 < len(v) {
		return ""
	}
	distinct := bits.OnesCount64(seen[0]) + bits.OnesCount64(seen[1])
	if suffixMin != 0 {
		if len(v) >= suffixMin && digits >= 2 && distinct >= suffixMin-2 && upper+lower+digits+separators == len(v) && !strings.Contains(v, ".") {
			return "API_KEY"
		}
		return ""
	}
	// Mixed-case hex is atypical for normal checksums. Shorter URL-safe
	// strings need additional structure to avoid alphanumeric account IDs.
	switch {
	case hex && len(v) >= 32 && len(v) <= 64 && distinct >= 14:
		return "API_KEY"
	case !hex && digits >= 2 && lower >= 4 && upper >= 4 && upper+lower+digits+separators == len(v):
		if len(v) >= 40 && distinct >= 30 || len(v) >= 28 && separators > 0 && separators <= 2 && distinct >= 22 {
			return "API_KEY"
		}
	case len(v) < 10:
		// Short identifiers are ubiquitous. Require all distinct bytes and
		// a class change at every position, including a symbol and two digits.
		if special > 0 && digits >= 2 && distinct == len(v) && changes == len(v)-1 {
			return "SECRET"
		}
	case len(v) < 28 && distinct*10 >= len(v)*7 && (special > 0 ||
		separators == 1 && strings.Contains(v, "_") && changes*3 >= len(v)*2 && distinct == len(v)):
		return "SECRET"
	}
	return ""
}

// A prefix alone is not sufficient for the optional unlabeled rule.
// Check the suffix independently so underscores and letters from the
// label cannot make a counter, a constant or an example look random.
func prefixedCredential(v string) bool {
	if len(v) < 14 {
		return false
	}
	var payload string
	minimum := 12
	switch {
	case strings.HasPrefix(v, "shpat_"):
		payload, minimum = v[6:], 8
	case strings.HasPrefix(v, "sk_ant_"):
		payload, minimum = v[7:], 8
	case strings.HasPrefix(v, "sk_test_"):
		payload = v[8:]
	case strings.HasPrefix(v, "tok_"), strings.HasPrefix(v, "api_"):
		payload = v[4:]
	case strings.HasPrefix(v, "secret_"):
		payload = v[7:]
	default:
		return false
	}
	return credentialShape(payload, minimum) != ""
}

// Only raw query values have '&' and '#' delimiters. A free-form
// credential can contain either as part of the value.
func queryParameter(text string, equals int) bool {
	for i := equals - 1; i >= 0; i-- {
		switch c := text[i]; {
		case c == '?' || c == '&':
			return i+1 < equals
		case asciiLetter(c) || decimal(c) || c == '_' || c == '-' || c == '.':
		default:
			return false
		}
	}
	return false
}

// Short high-variation codes are plausible credentials on an authentication
// or sharing endpoint. Never use a following parameter to supply entropy.
// Bound the backward search even for a query with many small parameters.
func credentialLink(text string, equals int) bool {
	prefix := text[max(0, equals-512):equals]
	q := strings.LastIndexByte(prefix, '?')
	if q <= 0 || strings.ContainsAny(prefix[q+1:], " \t\r\n#\"'") {
		return false
	}
	name := prefix[max(q, strings.LastIndexByte(prefix, '&'))+1:]
	if !(strings.EqualFold(name, "code") || strings.EqualFold(name, "access") || strings.EqualFold(name, "t") || strings.EqualFold(name, "k")) {
		return false
	}
	path := strings.TrimSuffix(prefix[:q], "/")
	slash := strings.LastIndexByte(path, '/')
	if slash < 0 {
		return false
	}
	endpoint := path[slash+1:]
	return strings.EqualFold(endpoint, "reset") || strings.EqualFold(endpoint, "share") || strings.EqualFold(endpoint, "callback") || strings.EqualFold(endpoint, "authorize")
}

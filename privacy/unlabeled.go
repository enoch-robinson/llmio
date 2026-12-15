package privacy

import (
	"math"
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

func (r *ruleScan) shouldScanUnlabeled() bool {
	if !r.policy.UnlabeledCredentials || r.flags&flagDigit == 0 || len(r.text) < 8 {
		return false
	}
	// Lowercase base36 service keys can lack capitals even in the field name.
	return r.flags&flagUpper != 0 || len(r.text) >= 24 &&
		(serviceKeyLabel(strings.ToLower(r.key)) || has(r.text, "_key", "-key"))
}

func (s *scanner) unlabeled(p *compiled, text, key string, labeled map[match]bool) {
	for i := 0; i < len(text); i++ {
		if !credentialBytes[text[i]] {
			continue
		}
		if text[i] == '-' || text[i] == 's' || text[i] == 'e' {
			if n := publicEncoding(text[i:]); n > 0 {
				i += n - 1
				continue
			}
		}
		start := i
		// The first byte was checked above. The loop increment consumes
		// the delimiter after the run, keeping i as the exclusive end.
		i++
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
		// Negative context applies only to weak shape guesses. Explicit labels,
		// provider prefixes, link rules and independently matched values still win.
		if kind != "" && identifierLabel(adjacentLabel(text, key, start)) {
			kind = ""
		}
		if kind == "" && query && credentialLink(text, start-1) && credentialShape(v, 10) != "" {
			kind = "SECRET"
		}
		if kind == "" && prefixedCredential(v) {
			kind = "API_KEY"
		}
		if kind == "" {
			if why := randomEvidence(v); why&entropyEvidence != 0 &&
				!labeled[match{start: start, end: end, kind: "SECRET"}] && !labeled[match{start: start, end: end, kind: "API_KEY"}] {
				var cue evidence
				if len(v) >= 32 && why&variationEvidence != 0 {
					cue = credentialCue(text, key, start, end)
				} else if serviceKeyAssignment(text, key, start, end) {
					cue = labelEvidence
				}
				if cue != 0 {
					s.assess(p, text, "API_KEY", "random_token", start, end, why|cue)
				}
				if s.err != nil {
					return
				}
			}
			continue
		}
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

// Precompute x*log2(x) to avoid logarithms in the request path.
var entropyMass = func() (mass [65]float64) {
	for n := 1; n < len(mass); n++ {
		mass[n] = float64(n) * math.Log2(float64(n))
	}
	return
}()

// Only consider base62 candidates missed by the existing shapes. Short or
// lowercase tokens require a complete service key assignment at the caller.
func randomEvidence(v string) evidence {
	if len(v) < 24 || len(v) > 64 {
		return 0
	}
	var freq [128]uint8
	var upper, lower, digits, changes, run int
	var previous byte
	hex := true
	var repeated float64
	for i := range len(v) {
		b := v[i]
		var class byte
		switch {
		case decimal(b):
			digits++
			class = '0'
		case b >= 'a' && b <= 'z':
			lower++
			class = 'a'
			hex = hex && b <= 'f'
		case b >= 'A' && b <= 'Z':
			upper++
			class = 'A'
			hex = hex && b <= 'F'
		default:
			return 0
		}
		if i > 0 {
			if previous != class {
				changes++
			}
			if b == v[i-1]+1 || b+1 == v[i-1] {
				run++
				if run >= 5 {
					return 0
				}
			} else {
				run = 0
			}
		}
		previous = class
		freq[b]++
		n := freq[b]
		if n > 4 {
			return 0
		}
		repeated += entropyMass[n] - entropyMass[n-1]
	}
	if hex || lower < 6 || digits < 3 {
		return 0
	}
	why := formatEvidence
	if upper >= 6 && changes*2 >= len(v) {
		why |= variationEvidence
	}
	minEntropy := 4.5
	if upper == 0 {
		minEntropy = 4.0
	} else if len(v) < 32 {
		minEntropy = 4.2
	}
	if entropyMass[len(v)]-repeated >= minEntropy*float64(len(v)) {
		why |= entropyEvidence
	}
	return why
}

// Read only the adjacent label. A nearby identifier must not suppress a
// credential in the next field, and quoted JSON and raw logs share the rule.
func adjacentLabel(text, key string, start int) string {
	left := strings.TrimRight(text[max(0, start-64):start], " \t\"'`")
	if left == "" {
		if start <= 64 {
			return strings.ToLower(key)
		}
		return ""
	}
	left = strings.TrimRight(strings.TrimSuffix(left, "："), " :=\t\"'`")
	idx := strings.LastIndexAny(left, " \t\r\n,{?&\"'`|[") + 1
	label := strings.ToLower(left[idx:])
	// A bare ID field is structural; "ID" in a prose phrase is ambiguous.
	if label == "id" && idx > 0 && left[idx-1] == ' ' {
		return ""
	}
	return label
}

func identifierLabel(label string) bool {
	if strings.HasSuffix(label, "_id") || strings.HasSuffix(label, "-id") {
		return true
	}
	if strings.HasSuffix(label, "-key") {
		label = label[:len(label)-4] + "_key"
	}
	switch label {
	case "id", "traceid", "requestid", "orderid", "spanid", "buildid", "checksum", "digest", "sha1", "sha256", "sha384", "sha512", "commit", "uuid", "etag", "md5", "fingerprint", "wallet_address", "ssh-ed25519", "ssh-rsa", "cache_key", "public_key", "partition_key", "primary_key", "sort_key", "object_key":
		return true
	}
	return false
}

func serviceKeyLabel(label string) bool {
	return (strings.HasSuffix(label, "_key") || strings.HasSuffix(label, "-key")) && !identifierLabel(label)
}

func serviceKeyAssignment(text, key string, start, end int) bool {
	if start == 0 && end == len(text) {
		return serviceKeyLabel(strings.ToLower(key))
	}
	left := text[max(0, start-64):start]
	if len(left) > 0 && (left[len(left)-1] == '"' || left[len(left)-1] == '\'') {
		if end == len(text) || text[end] != left[len(left)-1] {
			return false
		}
		left = left[:len(left)-1]
	} else if !tokenBoundary(candidate{text: text, end: end}) {
		return false
	}
	left = strings.TrimRight(left, " \t")
	if len(left) < 2 || (left[len(left)-1] != '=' && left[len(left)-1] != ':') {
		return false
	}
	name := strings.TrimRight(left[:len(left)-1], " \t")
	name = strings.TrimSuffix(strings.TrimSuffix(name, `"`), `'`)
	name = name[strings.LastIndexAny(name, " \t\r\n,{\"'")+1:]
	return len(name) > 4 && serviceKeyLabel(strings.ToLower(name))
}

func credentialCue(text, key string, start, end int) evidence {
	label := adjacentLabel(text, key, start)
	if identifierLabel(label) {
		return 0
	}
	switch label {
	case "bearer", "auth", "apikey", "key", "signingkey", "密钥", "密鑰", "令牌", "凭据", "憑證":
		return labelEvidence
	}
	if secretName.MatchString(label) || strings.HasSuffix(label, "_key") || strings.HasSuffix(label, "-key") {
		return labelEvidence
	}
	// A standalone pasted literal or a pair of credentials is stronger
	// evidence than a token embedded in prose. Keep both windows bounded.
	if start <= 16 && len(text)-end <= 16 && strings.TrimSpace(text[:start]) == "`" && strings.TrimSpace(text[end:]) == "`" {
		return contextEvidence
	}
	// A quoted high-entropy configuration literal can lack an explicit
	// credential label. Require the longer token shape and a matching quote.
	if end-start >= 40 && label != "" && start > 0 && end < len(text) &&
		(text[start-1] == '"' || text[start-1] == '\'') && text[start-1] == text[end] {
		before := strings.TrimRight(text[max(0, start-16):start-1], " \t")
		if strings.HasSuffix(before, ":") || strings.HasSuffix(before, "=") {
			return contextEvidence
		}
	}
	left := strings.ToLower(text[max(0, start-128):start])
	if label == "is" {
		prefix := strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(left), "is"))
		if secretName.MatchString(prefix[strings.LastIndexAny(prefix, " \t\r\n")+1:]) {
			return labelEvidence
		}
	}
	if has(left, "key pair", "keypair", "token pair", "credential pair") ||
		strings.Contains(left, "pair") && has(left, "rotate", "secret", "credential", " key") {
		return contextEvidence
	}
	return 0
}

// Only the weak random-token scanner skips a complete, delimited public
// encoding. The private-key, provider, assignment and custom rules still run.
func publicEncoding(text string) int {
	if strings.HasPrefix(text, "ssh-") || strings.HasPrefix(text, "ecdsa-") {
		alg, rest, ok := strings.Cut(text[:min(48, len(text))], " ")
		if !ok {
			return 0
		}
		switch alg {
		case "ssh-ed25519", "ssh-rsa", "ecdsa-sha2-nistp256", "ecdsa-sha2-nistp384", "ecdsa-sha2-nistp521":
		default:
			return 0
		}
		if !strings.HasPrefix(rest, "AAAA") {
			return 0
		}
		start := len(alg) + 1
		n := base64Span(text[start:], false)
		if n >= 48 {
			return start + n
		}
		return 0
	}
	if !strings.HasPrefix(text, "-----BEGIN ") {
		return 0
	}
	for _, label := range []string{"PUBLIC KEY", "RSA PUBLIC KEY", "CERTIFICATE", "CERTIFICATE REQUEST"} {
		head := "-----BEGIN " + label + "-----"
		if !strings.HasPrefix(text, head) {
			continue
		}
		body := text[len(head):]
		n := base64Span(body, true)
		tail := "-----END " + label + "-----"
		if n >= 48 && strings.HasPrefix(body[n:], tail) {
			return len(head) + n + len(tail)
		}
	}
	return 0
}

func base64Span(text string, lines bool) int {
	padding := 0
	for i := 0; i < len(text); i++ {
		if i >= 64<<10 {
			return 0
		}
		c := text[i]
		switch {
		case lines && (c == '\r' || c == '\n'):
		case c == '=' && padding < 2:
			padding++
		case padding == 0 && (asciiLetter(c) || decimal(c) || c == '+' || c == '/'):
		default:
			return i
		}
	}
	return len(text)
}

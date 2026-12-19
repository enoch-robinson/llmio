package privacy

import (
	"regexp"
	"slices"
	"strings"
)

// Accept adjacent <name> and <value> elements, including namespaced
// versions. Never scan across an intervening element to find the value.
const (
	xmlNS    = `(?:[a-z_][a-z0-9_.-]*:)?`
	xmlName  = `<` + xmlNS + `name>\s*`
	xmlValue = `\s*</` + xmlNS + `name>\s*<` + xmlNS + `value>`
)
const quotedValue = `(?:"((?:\\.|[^"\\])+)"|'((?:\\.|[^'\\])+)')`

var (
	// Match query assignments before the free-form alternatives so the
	// next parameter remains visible to the same rule, even for repeats.
	queryAPI         = `(?i)[?&]api[_-]?key=([^&#"'\s,;{}<>]+)`
	queryToken       = `(?i)[?&](?:(?:(?:access|refresh)_)?token|access[_-]?key|(?:(?:client|api)[_-]?)?secret|password|passwd|db[_-]pass|passphrase|pwd)=([^&#"'\s,;{}<>]+)`
	basicAuth        = regexp.MustCompile(`(?i)\Aauthorization[ \t]*:[ \t]*basic[ \t]+([a-z0-9+/]{4,}={0,2})(?:[\s"';,]|\z)`)
	envReference     = regexp.MustCompile(`\A\$\{[A-Za-z_][A-Za-z0-9_]*\}(?:[\s;,]|\z)`)
	envDefault       = regexp.MustCompile(`\A\$\{[A-Za-z_][A-Za-z0-9_]*:?-(?:` + quotedValue + `|([^{}"']+))\}`)
	envDefaultPrefix = regexp.MustCompile(`\A\$\{[A-Za-z_][A-Za-z0-9_]*:?-["']?\z`)
	secretName       = regexp.MustCompile(`(?i)(?:^|[._-])(?:cv[vc]2?|api[_-]?key|access[_-]?key|private[_-]?key|(?:client[_-]?)?secret|secret[_-]key|token|password|passwd|db[_-]pass|passphrase|passcode|access[_-]?code|pwd|credential|authorization|mnemonic|seed)$`)
	assignmentName   = `(?i)(?:api[_-]?key|access[_-]?key|private[_-]?key|(?:\b|_)secret[_-]key|secret|token|password|passwd|db[_-]pass|passphrase|pwd|credential|authorization|mnemonic|seed|密码|密钥|助记词)`
	assignmentPrefix = assignmentName + `["']?\s*(?::=|[:=])\s*`
	assignmentEnd    = regexp.MustCompile(assignmentName + `\z`)
	assignment       = regexp.MustCompile(queryAPI + "|" + queryToken + "|" + assignmentPrefix + `["']?(?:Bearer\s+)?([^"'\s,;{}]+)`)
	quotedAssignment = regexp.MustCompile(assignmentPrefix + quotedValue)
	words            = regexp.MustCompile(`(?i)(?:mnemonic|seed|助记词)["']?\s*[:=]\s*["']?([a-z]+(?: +[a-z]+){11,24})`)
	pem              = regexp.MustCompile(`(?s)-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----.*?-----END [A-Z0-9 ]*PRIVATE KEY-----`)
	// Markdown escapes in a key are part of the source span, but each
	// escaped underscore counts as only one character toward the minimum.
	api = regexp.MustCompile(`(?:(?:[sr]k\\?_test\\?_|whsec\\?_)[A-Za-z0-9]{20,}|sk-(?:[A-Za-z0-9_-]|\\_){8,}|` +
		`(?:gh[pousr]\\?_|github\\?_pat\\?_|glpat-|AIza|xox[baprs]-|[sr]k\\?_live\\?_|hf\\?_|gsk\\?_|xai-|npm\\?_|pypi-|dop\\?_v1\\?_|SG\.|cf[kaotu]+\\?_|oc\\?_sk\\?_|AKIA|ASIA)` +
		`(?:[a-zA-Z0-9_./+=-]|\\_){8,})`)
	// Short English compounds such as "risk-adjusted" contain a spurious
	// sk- prefix. Only disambiguate this handful of whole-word stems.
	compound          = regexp.MustCompile(`^(?:[Rr]i|[Dd]i|[Tt]a|[Mm]a|[Dd]e)sk-[A-Za-z][a-z]{7,14}$`)
	buildLog          = regexp.MustCompile(`^x?task-[a-z]{2,12}-[0-9]{1,3}\.log$`)
	jwt               = regexp.MustCompile(`eyJ[A-Za-z0-9_-]{6,}\.[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+`)
	bearer            = regexp.MustCompile(`(?i)\bbearer[ \t]+([A-Za-z0-9._~+/=-]+)`)
	bearerDescription = regexp.MustCompile(`(?i)(?:\(|(?:\A|\n)[ \t]{0,16}(?://|#|/\*))[ \t]{0,16}(?:synthetic|mock|test)[ \t]{1,16}\z`)
	wallet            = regexp.MustCompile(`\b(?:[5KL][1-9A-HJ-NP-Za-km-z]{50,51}|xprv[1-9A-HJ-NP-Za-km-z]{100,110}|(?:suiprivkey1|nsec1|ed25519:|ed25519-priv-0x)[a-zA-Z0-9]{32,})\b`)
	uriPass           = regexp.MustCompile(`://[^/\s:@]+:([^/\s@]+)@`)

	// Additional explicit labels do not require a provider-specific prefix.
	apiField = regexp.MustCompile(`(?i)(?:^|[._-])api[_-]?key$`)
	keyLabel = regexp.MustCompile(queryAPI + "|" + `(?i)(?:(?:\b|_)api[_-]?key|\b(?:api +key|api\\_key|api[- ](?:sleutel|schlüssel)|clé d['’]api|clave de api|chiave api))` +
		`(?: suivante| is| for integration)?["']?\s*(?::=|[:=])\s*(?:` + quotedValue + `|["']?(?:Bearer[ \t]+)?([^"'\s,;{}<>]+))`)
	noteField   = regexp.MustCompile(`(?:^|[\r\n])NTE\|[0-9]{1,4}\|(?:[A-Z]?\|)?[ \t]*$`)
	xmlKey      = regexp.MustCompile(`(?i)(?:<(?:[a-z0-9_-]+:)?api[_-]?key>|` + xmlName + `api[ _-]?key` + xmlValue + `)\s*([^<>\s]+)`)
	recordKey   = regexp.MustCompile(`(?i)\{\d{1,5}:api[ _-]?key\}[ \t]*([^\s{}<>;,]+)`)
	xmlPassword = regexp.MustCompile(`(?i)(?:<(?:[a-z0-9_-]+:)?(?:password|passwd|passphrase)>|` + xmlName + `(?:password|passwd|passphrase)` + xmlValue + `)([^<>]+)</`)
	passLabel   = regexp.MustCompile(`(?i)\b(?:password is|wachtwoord|passwort(?: lautet)?|mot de passe|contraseña(?: de acceso)?|clave de acceso|pascode)["']?\s*[:=](?:\*\*[ \t]+)?\s*(?:"((?:\\.|[^"\\])+)"|'((?:\\.|[^'\\])+)'|([^"'\s,;{}]+))`)
	// With no assignment separator, require a quoted password or a
	// token-like value. An instruction such as "password is required"
	// must not make the following word a secret.
	passwordPrefix = `(?i)\b(?:password|passwort|wachtwoord|contraseña|mot de passe)(?: is(?: currently| now)?| (?:was|has been) (?:set|reset|changed) to| ist| lautet)?[ \t]+`
	spokenPassword = regexp.MustCompile(passwordPrefix + quotedValue)
	barePassword   = regexp.MustCompile(passwordPrefix + `([^"'\s,;<>]{8,})`)
	spokenKey      = regexp.MustCompile(`(?i)\b(?:api[ _-]?(?:key|sleutel|schlüssel)|clé d['’]api|clave de api|chiave api)(?:` +
		` (?:is|ist)[ \t]+` + quotedValue + `|` +
		`(?: is| ist)?[ \t]+["'(]?([a-z0-9_./+=-]{15,}[a-z0-9_=/-]))`)
	// An HTTP scheme and its credential must be on the same line.
	apiScheme   = `(?i)apikey[ \t]+(?:` + quotedValue + `|([^"'\s,;{}<>]+))`
	authKey     = regexp.MustCompile(`(?i)authorization[ \t]*[:=][ \t]*` + apiScheme)
	authValue   = regexp.MustCompile(`\A[ \t]*` + apiScheme)
	authPayload = regexp.MustCompile(`(?i)\A[ \t]*(?:(?:bearer|basic)[ \t]+([a-z0-9._~+/-]+=*)|` + apiScheme + `)[ \t]*\z`)
	// An explicit access code is often much shorter than an API key.
	accessCodePrefix = `(?i)\b(?:passcode|access[ _-]?code)(?: is)?["']?[\s:=]+`
	quotedCode       = regexp.MustCompile(accessCodePrefix + quotedValue)
	accessCode       = regexp.MustCompile(accessCodePrefix + `([^"'\s,;{}<>]{4,})`)
	accountAPIKey    = regexp.MustCompile(`\bSK[A-Za-z0-9]{32}\b`)
	cardCode         = regexp.MustCompile(`(?i)\b(?:cvv|cvc)2?["']?\s*(?:[:=]|is\b|è)\s*["']?(\d{3,4})\b`)
	// Require an explicit relation to a key. IDs, UUIDs and hex digests
	// with no such context are common in ordinary support tickets.
	describedKey = regexp.MustCompile("(?i)\\b([a-z0-9_./+=-]{8,})`? as (?:the|your) api[ _-]?key header\\b|" + `(?i)\bapi(?:[ -]|\\?_)?key["']?(?:` +
		` means (?:the |a )?unique identifier(?:,|[^\n.]{0,120}with a value of)|` +
		` for [^\n:*]{1,64}\*\*\r?\n|` +
		`,? please\?\r?\n[^\n]{0,64}(?:it's|it is|here it is)|` +
		`\s+\((?:e\.g\.|for example))\s*["']?([a-z0-9_.+=/-]{7,}[a-z0-9_+=/-])|` +
		`["']([a-z0-9_.+=/-]{16,})["'] (?:is the|indica l['’])\s*api[ _-]?key\b`)
	describedPasswordPrefix = `(?i)\b(?:` +
		`(?:cvv|cvc)2?\s+(?:is|è)\s+\*?|` +
		`password (?:for [^:\n]{1,96}:|of [^:\n]{1,96}, with the value)|` +
		`wachtwoord (?:voor [^:\n]{1,96}:|te bevestigen:|\(bijv\.)|` +
		`contraseña para [^:\n]{1,96}:)\s*`
	describedPassword       = regexp.MustCompile(describedPasswordPrefix + `([^"'\s,;<>]{8,})`)
	describedQuotedPassword = regexp.MustCompile(describedPasswordPrefix + quotedValue)
)

// These phrases have no provider prefix. Require an explicit relation
// to a credential and a token-like value, not just a long word or ID.
const (
	serviceValue = `(?:` + quotedValue + `|([a-z0-9_./+=-]{11,}[a-z0-9_+=/-]))`
	serviceScope = `[ \t]+for[ \t]+[a-z0-9_.-]{1,64}[ \t]*[:=][ \t]*`
)

var (
	serviceToken  = regexp.MustCompile(`(?i)\b(?:token[ \t]+is|invalid[ \t]+token)[ \t]+` + serviceValue)
	accessToken   = regexp.MustCompile(`(?i)\baccess[ \t]+token[ \t]+is[ \t]+` + proseValue)
	serviceKey    = regexp.MustCompile(`(?i)(?:\b|_)key` + serviceScope + serviceValue)
	serviceSecret = regexp.MustCompile(`(?i)\bcredentials` + serviceScope + serviceValue)
)

// Require a relationship to the value, not just "key" or "secret" somewhere
// in the sentence. Parentheses must close; an incomplete bare token is not
// evidence for masking a prefix. Keep Markdown and sentence stops outside.
const (
	proseToken = `([a-z0-9_./+=-]{6,}[a-z0-9_+=/-])`
	proseValue = "(?:`" + proseToken + "`|" + proseToken + ")"
)

var (
	// A recognizable prefix is supporting evidence for a short value only
	// in the explicit contexts below. Do not shorten the standalone rule.
	shortProvider       = regexp.MustCompile(`^(?:gh[pousr]_|github_pat_|glpat-|xox[baprs]-|sk_(?:ant|test|live)_|shpat_|hf_)`)
	keyInstruction      = regexp.MustCompile(`(?i)\b(?:(?:my|your)[ \t]+key[ \t]+is|set[ \t]+(?:the[ \t]+)?key[ \t]+to)[ \t]+` + proseValue)
	secretInstruction   = regexp.MustCompile(`(?i)\b(?:the|my|your)[ \t]+secret[ \t]+(?:is[ \t]+)?` + proseValue)
	authenticateWith    = regexp.MustCompile(`(?i)\buse[ \t]+` + proseValue + `[ \t]+to[ \t]+authenticate\b`)
	parenthesizedKey    = regexp.MustCompile(`(?i)(?:\b|_)api[_ -]?key[ \t]*\(` + proseToken + `\)`)
	parenthesizedSecret = regexp.MustCompile(`(?i)(?:\b|_)secret[_ -]?key[ \t]*\(` + proseToken + `\)`)
	parenthesizedToken  = regexp.MustCompile(`(?i)(?:\b|_)token[ \t]*\(` + proseToken + `\)`)
)

func proseCandidate(c candidate) (int, int) {
	if c.end == c.fullEnd && !tokenBoundary(c) {
		return 0, 0
	}
	v := c.value()
	if (strings.HasPrefix(v, "SG.") || strings.HasPrefix(v, "sk-")) && len(v) >= 7 && len(v)-3 < minKeyPayload && strings.ContainsAny(v[3:], "abcdefghijklmnopqrstuvwxyz") && strings.ContainsAny(v[3:], "ABCDEFGHIJKLMNOPQRSTUVWXYZ") {
		return c.start, c.end
	}
	if prefix := shortProvider.FindString(v); prefix != "" && len(v)-len(prefix) < minKeyPayload {
		suffix := v[len(prefix):]
		return c.keep(len(suffix) >= 4 && strings.ContainsAny(suffix, "abcdefghijklmnopqrstuvwxyz") &&
			(strings.ContainsAny(suffix, "ABCDEFGHIJKLMNOPQRSTUVWXYZ") || hasDigits(suffix[:len(suffix)-1], 1)))
	}
	if len(v) < 8 {
		return 0, 0
	}
	var upper, lower, digits int
	var internalUpper bool
	for i := c.start; i < c.end; i++ {
		switch ch := c.text[i]; {
		case ch >= 'A' && ch <= 'Z':
			upper++
			internalUpper = internalUpper || lower > 0 || digits > 0
		case ch >= 'a' && ch <= 'z':
			lower++
		case decimal(ch):
			digits++
		}
	}
	// Exclude instructions, plain identifiers, and version strings.
	if internalUpper && lower > 0 && upper >= 2 && (digits > 0 || strings.Contains(v, "_")) {
		return c.start, c.end
	}
	// A mixed suffix may have a single capital and an embedded digit.
	// Exclude terminal version numbers and title-cased keyboard shortcuts.
	sep := strings.IndexAny(v, "_-")
	if sep < 2 || len(v)-sep < 5 {
		return 0, 0
	}
	suffix := v[sep+1:]
	if digits > 0 {
		return c.keep(internalUpper && lower > 0 && hasDigits(suffix[:len(suffix)-1], 1))
	}
	return c.keep(internalUpper && upper >= 2 && strings.ContainsAny(suffix[1:], "ABCDEFGHIJKLMNOPQRSTUVWXYZ") && strings.ContainsAny(suffix, "abcdefghijklmnopqrstuvwxyz"))
}

func tokenBoundary(c candidate) bool {
	if c.end == len(c.text) {
		return true
	}
	if c.text[c.end] == '.' && c.end+1 < len(c.text) && c.text[c.end+1] > ' ' {
		return false
	}
	return strings.IndexByte(" \t\r\n,;.)]}'\"`", c.text[c.end]) >= 0
}

func accessCandidate(c candidate) (int, int) {
	// The existing "token is" rule already handles long bare values
	// containing a digit. Do not count a single TOKEN twice.
	if c.end == c.fullEnd && len(c.value()) >= 12 && hasDigits(c.value(), 1) {
		return 0, 0
	}
	return proseCandidate(c)
}

func serviceCandidate(c candidate) (int, int) {
	if c.end < c.fullEnd {
		return c.start, c.end
	}
	// A run cut by punctuation inside a token is not an exact boundary.
	if c.end < len(c.text) && strings.IndexByte(" \t\r\n,;.)]}'\"`", c.text[c.end]) < 0 {
		return 0, 0
	}
	var letter, digit bool
	for i := c.start; i < c.end; i++ {
		letter = letter || asciiLetter(c.text[i])
		digit = digit || decimal(c.text[i])
	}
	return c.keep(letter && digit)
}

func (s *scanner) serviceCredentials(r *ruleScan) {
	if len(r.text) < 12 || r.flags&(flagDigit|flagQuote|flagUpper) == 0 {
		return
	}
	kelvin := r.flags&flagUnicode != 0 && strings.Contains(r.text, "K")
	token := r.hinted(&tokenHint) || kelvin
	key := r.hinted(&keyHint) || kelvin
	if token && r.possible(" is", "\tis", "invalid") {
		s.apply(r, "TOKEN", serviceToken, serviceCandidate)
	}
	if r.flags&flagSeparator != 0 && r.hinted(&scopeHint) {
		if key {
			s.apply(r, "API_KEY", serviceKey, serviceCandidate)
		}
		if r.hinted(&credsHint) {
			s.apply(r, "SECRET", serviceSecret, serviceCandidate)
		}
	}
	if r.flags&(flagUpper|flagDigit) == 0 {
		return
	}
	if token && r.possible("access") {
		s.apply(r, "TOKEN", accessToken, accessCandidate)
	}
	if key && (!r.indexedHints || r.keySpace || kelvin) && r.possible("my", "your", "set") {
		s.apply(r, "API_KEY", keyInstruction, proseCandidate)
	}
	if r.hinted(&credsHint) && r.possible("the", "my", "your") {
		s.apply(r, "SECRET", secretInstruction, proseCandidate)
	}
	if r.hinted(&authHint) {
		s.apply(r, "SECRET", authenticateWith, proseCandidate)
	}
	if (key || token) && strings.IndexByte(r.text, '(') >= 0 {
		if token && r.beforeParen("token") {
			s.apply(r, "TOKEN", parenthesizedToken, proseCandidate)
		}
		if key && r.beforeParen("key") {
			s.apply(r, "API_KEY", parenthesizedKey, proseCandidate)
			s.apply(r, "SECRET", parenthesizedSecret, proseCandidate)
		}
	}
}

// A colon in a timestamp, amount or bank field is not an assignment.
// Check the same name grammar on the left of a separator before the
// full-value scans. Non-ASCII endings and dense input fall back to RE2.
func (a *candidateStarts) indexAssignments(text string) {
	checks := 0
	for _, sep := range []byte{':', '='} {
		for pos := 0; pos < len(text); {
			i := strings.IndexByte(text[pos:], sep)
			if i < 0 {
				break
			}
			end := pos + i
			pos = end + 1
			for end > 0 && strings.IndexByte(" \t\n\r\f", text[end-1]) >= 0 {
				end--
			}
			if end > 0 && (text[end-1] == '"' || text[end-1] == '\'') {
				end--
			}
			if end < 3 {
				continue
			}
			if text[end-1] >= 128 {
				a.n = -1
				return
			}
			if !asciiLetter(text[end-1]) {
				continue
			}
			// No assignment name contains whitespace. Include the longest
			// label even with Unicode folds and preserve suffix matches.
			start := end
			for start > 0 && end-start < 48 && text[start-1] > ' ' {
				start--
			}
			// The only three-byte assignment name is pwd. In particular,
			// the standalone word "Key" in "API Key:" is not a SECRET alias.
			if end-start <= 3 && !strings.EqualFold(text[start:end], "pwd") {
				continue
			}
			checks++
			if checks > 8+len(text)/8 {
				a.n = -1
				return
			}
			if len(text) < sparseMin {
				if assignmentEnd.MatchString(text[start:end]) {
					a.n = -1
					return
				}
				continue
			}
			// Fast path for unambiguous, complete identifiers. Suffixes,
			// alternate spellings and Unicode use the full assignment grammar.
			switch text[start:end] {
			case "token", "secret", "password", "api_key", "apiKey", "credential":
				a.add(start)
				if a.n < 0 {
					return
				}
				continue
			}
			if pair := assignmentEnd.FindStringIndex(text[start:end]); pair != nil {
				a.add(start + pair[0])
				if a.n < 0 {
					return
				}
			}
		}
	}
	// We visited colons and equals signs separately. Restore source order
	// before consuming overlapping matches.
	slices.Sort(a.positions())
}

func (r *ruleScan) walletHint() bool {
	text, flags := r.text, r.flags
	if r.hinted(&xprvHint) || r.hinted(&walletLabel) {
		return true
	}
	if flags&flagWallet == 0 {
		return false
	}
	// The remaining wallet forms require at least 51 base58 bytes.
	// Check the run length here; the regex validates the alphabet.
	for _, lead := range []byte{'5', 'K', 'L'} {
		for pos := 0; pos+51 <= len(text); {
			next := strings.IndexByte(text[pos:], lead)
			if next < 0 {
				break
			}
			pos += next
			end := pos + 51
			if end > len(text) {
				break
			}
			for pos++; pos < end; pos++ {
				if !decimal(text[pos]) && !asciiLetter(text[pos]) {
					break
				}
			}
			if pos == end {
				return true
			}
		}
	}
	return false
}

// Preserve the generic SECRET action on existing aliases. Newly
// supported spaced and Markdown-escaped field names share the table
// header grammar and do not change the meaning of existing names.
func (s *scanner) credentialField(r *ruleScan, key string) {
	text := r.text
	if strings.EqualFold(key, "bearer") && diverseHex(text) {
		s.record(r, "TOKEN", 0, len(text))
		return
	}
	switch key {
	case "密码", "密碼", "登录密码", "登入密碼", "口令", "パスワード", "비밀번호":
		s.record(r, "SECRET", 0, len(text))
		return
	}
	if !secretName.MatchString(key) {
		if keyName.MatchString(key) {
			s.record(r, "API_KEY", 0, len(text))
		}
		return
	}
	k := "SECRET"
	switch strings.ToLower(key) {
	case "api_key", "apikey":
		k = "API_KEY"
	case "authorization":
		if pair := authValue.FindStringSubmatchIndex(text); pair != nil {
			s.recordPair(r, "API_KEY", pair, 0, nil)
		}
		// Keep the whole-field SECRET decision and its exceptions. Merging
		// overlapping hits otherwise loses the bare value for later copies.
		before := len(s.hits)
		s.record(r, "SECRET", 0, len(text))
		if pair := authPayload.FindStringSubmatchIndex(text); pair != nil {
			a, b := capturedSpan(pair)
			if s.width != nil && s.width.view != nil {
				view := s.width.view
				text, a, b = view.raw, view.offset(a), view.offset(b)
			}
			s.rememberSensitive(text[a:b])
			if !s.projection && len(s.hits) > before {
				// A copy does not acquire a single-category tool permission.
				s.plan.rememberLiteral(text[a:b], "MIXED")
			}
		}
		return
	case "db_password":
		k = "DB_PASSWORD"
	case "private_key", "privatekey":
		k = "PRIVATE_KEY"
	}
	// Retain SECRET enforcement on aliases previously covered only by
	// the generic credential rule, including service.api_key.
	if k == "SECRET" && apiField.MatchString(key) {
		s.record(r, "API_KEY", 0, len(text))
	}
	s.record(r, k, 0, len(text))
}

func (s *scanner) credentials(r *ruleScan, key string) {
	text, flags := r.text, r.flags
	if flags&flagDigit != 0 && flags&flagPassLabel != 0 && r.passwordLabel() && has(text, "cv", "CV", "Cv", "cV") {
		s.apply(r, "SECRET", cardCode, nil)
	}
	if flags&(flagDigit|flagQuote) != 0 && r.hinted(&codeHint) {
		if flags&flagQuote != 0 {
			s.apply(r, "SECRET", quotedCode, nil)
		}
		if flags&flagDigit != 0 {
			s.apply(r, "SECRET", accessCode, codeCandidate)
		}
	}
	if !s.indexed && key != "" {
		s.auditRule = "credential_field"
		s.credentialField(r, key)
		s.auditRule = "credentials"
	}
	const localHints = flagDigit | flagUnicode | flagSecretPrefix
	if flags&localHints == localHints {
		s.localPasswords(r)
	}
	if flags&flagSecretPrefix != 0 && strings.Contains(text, "PRIVATE KEY") {
		s.apply(r, "PRIVATE_KEY", pem, nil)
	}
	hasAPI := r.hinted(&apiHint)
	if flags&flagSeparator != 0 && has(text, ":", "=") {
		s.auditRule = "assignment"
		if hasAPI {
			if strings.Contains(text, "{") && strings.Contains(text, "}") {
				s.apply(r, "API_KEY", recordKey, nil)
			}
			s.applyAt(r, "API_KEY", &r.api, labelRule, keyLabelCandidate)
		}
		if r.passwordLabel() {
			s.apply(r, "SECRET", passLabel, labelCandidate)
		}
		if !r.indexedAssignments {
			r.assignments.indexAssignments(text)
			r.indexedAssignments = true
		}
		starts := &r.assignments
		if starts.n != 0 {
			if hasAPI && r.hinted(&authHint) {
				s.applyAt(r, "API_KEY", starts, authRule, nil)
			}
			s.credentialAssignments(r, starts)
			if r.possible("mnemonic", "seed", "助记词") {
				s.applyAt(r, "PRIVATE_KEY", starts, wordsRule, nil)
			}
		}
	}
	s.auditRule = "credentials"
	if flags&flagQuote != 0 && r.passwordLabel() && has(text, "\"", "'") {
		s.apply(r, "SECRET", describedQuotedPassword, nil)
		s.apply(r, "SECRET", spokenPassword, nil)
	}
	if len(text) >= 34 && flags&flagAPI != 0 && strings.Contains(text, "SK") {
		s.apply(r, "API_KEY", accountAPIKey, nil)
	}
	if hasAPI && (len(text) >= 20 && flags&flagDigit != 0 || flags&flagQuote != 0 && has(text, "'", "\"")) {
		s.applyAt(r, "API_KEY", &r.api, spokenRule, spokenKeyCandidate)
	}
	if len(text) >= 20 && flags&flagDigit != 0 && hasAPI {
		if flags&flagQuote != 0 && has(text, "\"", "'") && r.possible(" is the", " indica l") {
			s.apply(r, "API_KEY", describedKey, containsDigit)
		} else {
			s.applyAt(r, "API_KEY", &r.api, describedRule, containsDigit)
		}
	}
	if flags&flagDigit != 0 && len(text) >= 15 && r.passwordLabel() {
		s.apply(r, "SECRET", barePassword, looksLikePassword)
		s.apply(r, "SECRET", describedPassword, looksLikePassword)
	}
	if strings.Contains(text, "<") && strings.Contains(text, ">") {
		s.apply(r, "API_KEY", xmlKey, nil)
		s.apply(r, "SECRET", xmlPassword, nil)
	}
	if flags&flagSeparator != 0 && strings.Contains(text, "://") {
		s.apply(r, "PASSWORD", uriPass, nil)
	}
	cookieField := !s.indexed && (strings.EqualFold(key, "cookie") || strings.EqualFold(key, "set-cookie"))
	if cookieField || flags&flagSeparator != 0 && (r.hinted(&cookieHint) || flags&flagUnicode != 0 && strings.Contains(text, "K")) {
		s.auditRule = "cookie"
		s.sessionCookies(r, cookieField)
	}
	if flags&flagUpper != 0 && strings.IndexByte(text, 'J') >= 0 && strings.Contains(text, "eyJ") {
		s.auditRule = "jwt"
		s.apply(r, "TOKEN", jwt, nil)
		s.apply(r, "TOKEN", signedPair, signedPairCandidate)
	}
	if r.hinted(&bearerHint) {
		s.auditRule = "bearer"
		s.apply(r, "TOKEN", bearer, bearerCandidate)
		if flags&flagSeparator != 0 && len(text) >= 39 {
			s.apply(r, "TOKEN", bearerField, hexField)
		}
	}
	if flags&flagAPI != 0 && len(text) >= 11 && (has(text, "_", "-") || strings.Contains(text, "AKIA") || strings.Contains(text, "ASIA") || strings.Contains(text, "AIza") || strings.Contains(text, "SG.")) {
		s.auditRule = "provider_key"
		s.providerKeys(r)
	}
	s.auditRule = "credentials"
	if len(text) >= 50 && flags&flagDigit != 0 && r.hinted(&credsHint) && r.possible("rotated", "issued", "generated") {
		s.apply(r, "SECRET", rotatedCredential, hexField)
	}
	s.serviceCredentials(r)
	if len(text) >= 37 && r.walletHint() {
		s.apply(r, "PRIVATE_KEY", wallet, nil)
	}
}

// In prose, require digits for unquoted codes so instructions such as
// "passcode is required" are not treated as credentials.
func codeCandidate(c candidate) (int, int) {
	if c.text[c.end-1] == '.' {
		c.end--
	}
	return c.keep(len(c.value()) >= 4 && hasDigits(c.value(), 1))
}

// Keep the period inside a quoted value or a dotted token. A final
// sentence stop is not part of an unquoted provider key.
func providerEnd(c candidate) int {
	if c.text[c.end-1] == '.' && (c.end == len(c.text) || c.text[c.end] <= ' ') {
		return c.end - 1
	}
	return c.end
}

// A closing quote proves that the explicit "is" or "ist" alternative
// matched. Bare conversational values still require a numeric signal.
func spokenKeyCandidate(c candidate) (int, int) {
	return c.keep(c.end < c.fullEnd || hasDigits(c.value(), 1))
}

// A generic assignment stops at '{'. A simple unquoted shell reference
// has no credential, but a default may contain one. Keep unknown forms
// eligible for the normal rule; never exempt an enclosing quoted literal.
func shellValue(c candidate) (int, int) {
	if c.start > 0 && (c.text[c.start-1] == '"' || c.text[c.start-1] == '\'') {
		return c.start, c.end
	}
	suffix := c.text[c.start:]
	if strings.HasPrefix(suffix, "${{") {
		if a, b, ok := workflowValue(c.text, c.start); ok {
			return a, b
		}
	}
	if envReference.MatchString(suffix) || envDefaultPrefix.MatchString(suffix) {
		return 0, 0
	}
	if pair := envDefault.FindStringSubmatchIndex(suffix); pair != nil {
		a, b := capturedSpan(pair)
		return c.start + a, c.start + b
	}
	return c.start, c.end
}

// The generic assignment rule also covers API keys. Both hits must
// agree on the value span without trimming punctuation from passwords.
func assignmentCandidate(c candidate) (int, int) {
	if a, b, ok := codeAssignment(c); ok {
		return a, b
	}
	if c.value() == "$" {
		return shellValue(c)
	}
	if strings.EqualFold(c.value(), "basic") {
		if pair := basicAuth.FindStringSubmatchIndex(c.text[c.fullStart:]); pair != nil {
			return c.fullStart + pair[2], c.fullStart + pair[3]
		}
	}
	// The database diagnostic reports whether a password was used.
	if c.fullStart >= 7 && (strings.EqualFold(c.value(), "YES)") || strings.EqualFold(c.value(), "NO)")) &&
		strings.EqualFold(c.text[c.fullStart-7:c.start], "(using password: ") {
		return 0, 0
	}
	// Keep SECRET enforcement on the credential, not the literal scheme.
	if strings.EqualFold(c.value(), "apikey") {
		if pair := authRule.at.FindStringSubmatchIndex(c.text[c.fullStart:]); pair != nil {
			a, b := capturedSpan(pair)
			return c.fullStart + a, c.fullStart + b
		}
	}
	if strings.EqualFold(c.text[c.fullStart:c.fullStart+3], "api") {
		return keyLabelValue(c)
	}
	return c.start, c.end
}

func keyLabelCandidate(c candidate) (int, int) {
	if a, b, ok := codeAssignment(c); ok {
		return a, b
	}
	return keyLabelValue(c)
}

func keyLabelValue(c candidate) (int, int) {
	if c.value() == "$" {
		return shellValue(c)
	}
	if c.text[c.start-1] == '"' || c.text[c.start-1] == '\'' {
		return c.start, c.end
	}
	// Only a recognized record can use pipes as field separators.
	// Ordinary free-form keys can include them.
	if i := strings.IndexByte(c.value(), '|'); i >= 0 && noteField.MatchString(c.text[max(0, c.fullStart-32):c.fullStart]) {
		c.end = c.start + i
		if i == 0 {
			return 0, 0
		}
	}
	if c.text[c.end-1] == '.' {
		if pair := api.FindStringIndex(c.value()); pair != nil && pair[0] == 0 && pair[1] == len(c.value()) {
			c.end = providerEnd(c)
		}
	}
	return labelCandidate(c)
}

func bearerCandidate(c candidate) (int, int) {
	// Technical nouns can themselves be short tokens. Require a modified
	// noun phrase in parentheses or a comment, not just a scheme and word.
	v := c.value()
	if !strings.EqualFold(v, "identity") && !strings.EqualFold(v, "identities") &&
		!strings.EqualFold(v, "credentials") && !strings.EqualFold(v, "tokens") {
		return c.start, c.end
	}
	tail := strings.TrimLeft(c.text[c.end:], " \t")
	if tail != "" && tail[0] != ')' && tail[0] != '\n' && !strings.HasPrefix(tail, "\r\n") && !strings.HasPrefix(tail, "*/") {
		return c.start, c.end
	}
	return c.keep(!bearerDescription.MatchString(c.text[max(0, c.fullStart-64):c.fullStart]))
}

func apiCandidate(c candidate) (int, int) {
	c.end = providerEnd(c)
	const maxBuildKey = len("sk-") + 12 + len("-") + 3
	if c.start < 2 || len(c.value()) > maxBuildKey || !strings.HasPrefix(c.value(), "sk-") {
		return c.start, c.end
	}
	// The sk- match ends before .log. Require the complete build basename
	// and a short run number; paths can still contain actual provider keys.
	start, end := c.start-2, c.end+len(".log")
	if start > 0 && c.text[start-1] == 'x' {
		start--
	}
	if end <= len(c.text) &&
		(start == 0 || c.text[start-1] <= ' ' || c.text[start-1] == '/') &&
		(end == len(c.text) || c.text[end] <= ' ') && buildLog.MatchString(c.text[start:end]) {
		return 0, 0
	}
	return c.keep(!(compound.MatchString(c.text[c.start-2:c.end]) && boundary(c.text, c.start-2, c.end)))
}

func labelCandidate(c candidate) (int, int) {
	// Preserve enclosing punctuation when a label itself is parenthesized.
	if c.fullStart > 0 && c.text[c.fullStart-1] == '(' && len(c.value()) > 1 && c.text[c.end-1] == ')' && !strings.Contains(c.value(), "(") {
		c.end--
	}
	return c.start, c.end
}

func looksLikePassword(c candidate) (int, int) {
	label := strings.TrimRight(c.text[c.fullStart:c.start], " \t")
	reset := len(label) >= 3 && strings.EqualFold(label[len(label)-3:], " to") ||
		len(label) >= 4 && strings.EqualFold(label[len(label)-4:], " now")
	if reset && (strings.HasPrefix(c.value(), "https://") || strings.HasPrefix(c.value(), "http://")) {
		return 0, 0
	}
	if c.text[c.end-1] == '.' {
		c.end--
	}
	if strings.HasPrefix(c.value(), "“") && strings.HasSuffix(c.value(), "”") {
		c.start += len("“")
		c.end -= len("”")
	}
	if c.text[c.start] == '(' && c.text[c.end-1] == ')' {
		c.start++
		c.end--
	}
	v := c.value()
	if reset && alphanumericPassword(v) {
		return c.start, c.end
	}
	return c.keep(len(v) >= 8 && hasDigits(v, 1) && strings.ContainsAny(v, "!@#$%^&*_+()") && strings.ContainsAny(v, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ"))
}

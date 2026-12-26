package privacy

import (
	"context"
	"hash"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/language"
)

type match struct {
	start, end int
	kind       string
	exact      credentialSet
	focused    bool
}

var (
	cardValue     = regexp.MustCompile(`^(?:\d[ -]?){11,18}\d$`)
	passportValue = regexp.MustCompile(`^[a-zA-Z0-9]{6,12}$`)
	identity      = regexp.MustCompile(`(\b\d{6}[ -]?\d{8}[ -]?\d{3}[\dXx])(?:\b|[A-Za-z_])`)
	// A value explicitly labeled as a payment card may contain transcription
	// errors. Without payment context require a valid Luhn check digit.
	adjacentCard = regexp.MustCompile(`\b(\d{17}[\dXx])[/,，;\t ]{1,3}(62\d{14}(?:\d{3})?)(?:\b|[A-Za-z_])`)
	trailingCard = regexp.MustCompile(`\b((?:\d[ -]?){12,18}\d)\s*\p{Han}{1,7}的银行卡`)
	labeledCard  = regexp.MustCompile(`(?i)(?:银行卡号?|卡号|(?:这张|这个|的)卡|汇款到|收款卡` +
		`|(?:credit|debit|bank)[ _-]?card(?:[ _-]?(?:numbers?|nummer|information|no\.?))?` +
		`|card[ _-]?(?:numbers?|nummer)|kaartnummer|número de tarjeta` +
		`|tarjeta de crédito(?: utilizad[ao] para la compra(?: es)?)?` +
		`|(?:numero |n\. )?carta di credito(?: utilizzat[oa] per l['’]acquisto)?|(?:numero|n\.) carta` +
		`|kreditkarte(?:nnummer)?|carte (?:bancaire|de crédit))[\s:=：,"'*(]*` +
		`(?:(?:e\.g\.|ad esempio,|such as)\s+)?((?:\d[ -]?){12,18}\d)(?:\b|[A-Za-z_])`)
	// A truncated final group is sensitive only with an explicit card label.
	cardFragment = regexp.MustCompile(`(?i)\b(?:credit|debit)[ _-]?card[ _-]?number["']?\s*[:=]\s*["']?(\d{4}-\d{4}-\d{4}-)(?:[;|,"'\s]|$)`)
	// An account label alone is ambiguous. Require four groups of four.
	accountCard = regexp.MustCompile(`(?i)\baccount type:[ \t]*(?:credit|debit) card[ \t]*\r?\n[ \t]*account number:[ \t]*(\d{8,12})\b|\b(?:account number|kontonummer)[\s:="]+(\d{4}(?:[ -]\d{4}){3})\b`)
	card        = regexp.MustCompile(`\b(?:\d[ -]?){12,18}\d\b`)

	personalID = regexp.MustCompile(`(?i)\b(?:persoonlijke? identificatienummer|persönliche identifikationsnummer)[\s:=]+(\d{9,11})\b`)
	ssn        = regexp.MustCompile(`(?i)\b(?:ssn|social security number)[\s:=]+((?:\*\* )?\*(?: ?\*){2} *- *\* ?\* *- *(?:\*\* )?\d{4})\b|` +
		`\bpersönliche identifikationsnummer(?: der [\p{L} ]{1,36})?[\s:=]+([A-Z]{2} ?\d{6} ?[A-Z])\b|` +
		`\b(?:ssn(?: \(numéro d['’]assurance sociale\))?` +
		`|numero di previdenza sociale["']?(?: indica)?|nif/cif(?: número)?|social security number` +
		`|national insurance number|codice fiscale|seguro social|burgerservicenummer|número de identificación fiscal)` +
		`(?: of [\p{L} .'-]{1,64} is| del prestatario| is| of)?[\s:="'>*(]*` +
		`(\*{3}-\*{2}-\d{4}|[A-Z]{2} ?\d{2} ?\d{2} ?\d{2} ?[A-Z]|[A-Z]{6}\d{2}[A-Z]\d{2}[A-Z]\d{3}[A-Z]|\d{6}-\d{4}|\d{9}|\d{15})\b|\b\d{3}-\d{2}-\d{4}\b|(?-i:\b` + fiscalCode + `\b)`)
	passportExample = regexp.MustCompile(`(?i)\bpaspoortnummer:[^\r\n<>]{1,120}?\bvoorbeeld:\s*([A-Z]\d{8})\b`)
	passport        = regexp.MustCompile(`(?i)` + xmlName + `passport(?:[ _-]?number)?` + xmlValue + `\s*([A-Z0-9]{6,12})\s*</` +
		`|\bPASS\.[A-Z]{2}\|\d{1,5}=([A-Z0-9]{6,12})\b|` +
		`(?:pasaporte(?: número)?(?: de (?:la |el )?(?:remitente|titular))?` +
		`|passeport(?: n°)?(?: de (?:l['’]|la )?(?:expéditeur|titulaire))?` +
		`|passaporto|reisepass(?:nummer)?|reisdocumentnummer|paspoort(?:nummer)?|passnummer` +
		`|passport(?:(?:[ _-]?|[ \t]*\r?\n[ \t]*)id[ _-]?number|[ _-]?(?:number|nummer|no\.?))?` +
		`(?: associated with (?:the )?(?:order|account) is` +
		`| of (?:the )?(?:primary driver|named insured|holder)(?: is)?| \(for [a-z ]{1,48}\)| is| of)?` +
		`|(?:护照|護照)\p{Han}{0,6}|パスポート(?:番号)?)[\s:=："'#>(,*]*` +
		`(?:\|\d{1,5}=|means |(?:ad esempio|par exemple), )?([A-Z0-9]{6,12})\b` +
		`|(?:证件号码?|證件號碼?)[\s:=："']*([A-Z]\d{8})\b`)
	birth = regexp.MustCompile(`(?i)(?:birthday|dob|生日)[\s:="']*(\d{4}[-./年]\d{1,2}[-./月]\d{1,2}日?)`)

	iban      = regexp.MustCompile(`\b(?i:IBAN)\d{15,30}\b|\b(?i:IBAN)?[A-Za-z]{2}\d{2}(?: ?[0-9A-Za-z]){11,30}\b`)
	ibanLabel = regexp.MustCompile(`(?im)(?:^:25:(?:\d{1,20} )?|\bIBAN(?: del prestatore| controparte| für [\p{L} ]{1,36} lautet)?[\s:="'>*]*)\z`)
	// A label is required for all checksum exceptions. Prefer a complete
	// national format over abbreviated/transcribed numeric account tails.
	ibanTranscription = regexp.MustCompile(`^(?:DE\d{18,22}|NL\d{2}[A-Z]{4}\d{9,14}|FR\d{22,28}|IT\d{2}[A-Z]\d{14,26})$`)
	mac               = regexp.MustCompile(`\b(?:[0-9a-fA-F]{2}[:-]){5}[0-9a-fA-F]{2}\b`)
	infra             = regexp.MustCompile(`(?:/(?:Users|home)/|[A-Za-z]:\\Users\\|(?:s3|gs)://)([^\\/ \r\n]+)|(?:[A-Za-z0-9_.-]+@[A-Za-z0-9_.-]+)|\b(?:\d{1,3}\.){3}\d{1,3}\b`)
)

func luhn(s string) bool {
	sum, n := 0, 0
	for i := len(s) - 1; i >= 0; i-- {
		if s[i] == '-' || s[i] == ' ' {
			continue
		}
		v := int(s[i] - '0')
		if n%2 == 1 {
			v *= 2
			if v > 9 {
				v -= 9
			}
		}
		sum += v
		n++
	}
	return n >= 13 && n <= 19 && sum%10 == 0
}
func idCheck(s string) bool {
	if len(s) != 18 {
		s = strings.ReplaceAll(strings.ReplaceAll(s, " ", ""), "-", "")
		if len(s) != 18 {
			return false
		}
	}
	sum := 0
	for i, w := range [...]int{7, 9, 10, 5, 8, 4, 2, 1, 6, 3, 7, 9, 10, 5, 8, 4, 2} {
		sum += int(s[i]-'0') * w
	}
	return strings.EqualFold(s[17:], "10X98765432"[sum%11:sum%11+1])
}
func ibanCheck(s string) bool {
	acc := 0
	for i := 4; i < len(s)+4; i++ {
		v := s[i%len(s)]
		if v >= 'a' && v <= 'z' {
			v -= 'a' - 'A'
		}
		switch {
		case v == ' ':
			continue
		case v <= '9':
			acc = (acc*10 + int(v-'0')) % 97
		default:
			acc = (acc*100 + int(v-'A') + 10) % 97
		}
	}
	return acc == 1
}

// Match each country/check-digit prefix independently: a preceding reference
// or a second account must not get consumed by a greedy alphanumeric tail.
func (s *scanner) ibans(p *compiled, text string, field bool) {
	remaining := 4096 - s.count
	for offset := 0; offset < len(text); {
		pair := iban.FindStringIndex(text[offset:])
		if pair == nil {
			return
		}
		if remaining == 0 {
			s.err = Limit
			return
		}
		remaining--
		start, end := offset+pair[0], offset+pair[1]
		// Some bank records concatenate the field name and the value.
		// Keep the label in place for restoration and field-level permissions.
		if strings.EqualFold(text[start:start+4], "IBAN") {
			start += 4
			if decimal(text[start]) {
				s.hit(p, text, "IBAN", start, end)
				if s.err != nil {
					return
				}
				offset = end
				continue
			}
		}
		// A new account inside this candidate can only start after a space.
		offset = end
		if space := strings.IndexByte(text[start:end], ' '); space >= 0 {
			offset = start + space + 1
		}
		labeled := field || ibanLabel.MatchString(text[max(0, start-48):start])
		// Back off at word breaks, e.g. before a trailing currency code.
		fallback := 0
		for end-start >= 15 {
			v := text[start:end]
			if len(v)-strings.Count(v, " ") < 15 {
				break
			}
			if ibanCheck(v) {
				// A digest can pass mod 97 by chance. For an unlabeled
				// account, also require a country code (including XK).
				region, err := language.ParseRegion(v[:2])
				if labeled || err == nil && region.IsCountry() {
					fallback = end
				}
				break
			}
			if labeled {
				compact := strings.ToUpper(strings.ReplaceAll(v, " ", ""))
				if ibanFormat.MatchString(compact) {
					fallback = end
					break
				}
				if fallback == 0 && ibanTranscription.MatchString(compact) {
					fallback = end
				}
			}
			pos := strings.LastIndexByte(v, ' ')
			if pos < 0 {
				break
			}
			end = start + pos
		}
		if fallback != 0 {
			s.hit(p, text, "IBAN", start, fallback)
		}
		if s.err != nil {
			return
		}
	}
}

// Only recognize equivalent field names on the structured JSON path.
// Reuse the textual label grammar, and require an exact whole-field match
// so a key cannot cause a second hit on a number already matched in prose.
func (s *scanner) regionalField(p *compiled, key, raw string) {
	text := strings.TrimSpace(raw)
	if len(text) == 0 || len(text) > 256 {
		return
	}
	var kind string
	switch strings.ToLower(key) {
	case "address", "street_address", "streetaddress", "home_address", "homeaddress", "shipping_address", "shippingaddress", "billing_address", "billingaddress", "地址", "住址", "家庭住址", "收货地址", "收貨地址":
		kind = "ADDRESS"
	case "passport", "passport_number", "passportnumber", "passport_no", "passportno", "护照号", "护照号码", "護照號", "護照號碼", "パスポート番号", "여권번호":
		kind = "PASSPORT"
	case "手机号", "手機號碼", "电话号码", "電話號碼", "電話番号", "phone", "phone_number", "phonenumber", "telephone", "mobile":
		kind = "PHONE"
	case "ssn", "social_security_number", "national_insurance_number", "codice_fiscale":
		kind = "SSN"
	case "银行卡号", "信用卡号", "信用卡號", "card_number", "credit_card_number", "debit_card_number", "cardnumber":
		kind = "CARD"
	default:
		return
	}
	if s.includesPersonal(p, kind) && contextualValue(kind, text) {
		start := strings.Index(raw, text)
		s.hit(p, raw, kind, start, start+len(text))
	}
}

// JSON fields and tabular columns share value checks. The scalar scan
// follows in either case; do not count a value twice if it can stand alone.
func contextualValue(kind, v string) bool {
	if kind == "ADDRESS" {
		return len(v) <= 256 && streetAddress.MatchString(v)
	}
	if len(v) == 0 || len(v) > 64 {
		return false
	}
	switch kind {
	case "PASSPORT":
		return passportValue.MatchString(v) && hasDigits(v, 1)
	case "CARD":
		return cardValue.MatchString(v) && !luhn(v)
	case "SSN":
		if fiscalShape.MatchString(v) {
			return !validFiscalCode(v)
		}
		return matchesLabeledValue(ssn, "SSN: ", v)
	case "PHONE":
		return matchesLabeledValue(phone, "Phone: ", v)
	}
	return false
}

func matchesLabeledValue(rx *regexp.Regexp, label, text string) bool {
	if span := rx.FindStringIndex(text); span != nil && span[0] == 0 && span[1] == len(text) {
		return false
	}
	m := rx.FindStringSubmatchIndex(label + text)
	if len(m) == 0 {
		return false
	}
	a, b := capturedSpan(m)
	return a == len(label) && b == len(label)+len(text)
}

// An adjacent valid identity and card-like 62-series PAN are common in
// delimited payment records. Do not classify arbitrary order numbers by BIN.
func (s *scanner) adjacentCards(p *compiled, text string) {
	pairs := adjacentCard.FindAllStringSubmatchIndex(text, 4097-s.count)
	if len(pairs) >= 4097-s.count {
		s.err = Limit
		return
	}
	for _, pair := range pairs {
		if idCheck(text[pair[2]:pair[3]]) && (pair[1] > pair[5] || !luhn(text[pair[4]:pair[5]])) {
			s.hit(p, text, "CARD", pair[4], pair[5])
		}
		if s.err != nil {
			return
		}
	}
}
func boundary(s string, start, end int) bool {
	before, _ := utf8.DecodeLastRuneInString(s[:start])
	after, _ := utf8.DecodeRuneInString(s[end:])
	word := func(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' }
	return !word(before) && !word(after)
}

func copyBoundary(s string, start, end int) bool {
	word := func(r rune) bool {
		return unicode.IsLetter(r) || unicode.IsNumber(r) || unicode.IsMark(r) || unicode.Is(unicode.Pc, r)
	}
	before, _ := utf8.DecodeLastRuneInString(s[:start])
	after, _ := utf8.DecodeRuneInString(s[end:])
	return !word(before) && !word(after)
}

func has(s string, needles ...string) bool {
	for _, n := range needles {
		if strings.Contains(s, n) {
			return true
		}
	}
	return false
}

type scanner struct {
	width                          *widthMatches
	history                        historyScan
	shortClean                     [8]cleanScalar
	nextClean                      int
	literals                       literalFilter
	cleanText, cleanKey            string
	cleanCount                     int
	container                      string
	auditField                     int
	auditRole                      string
	auditPath, auditRule           string
	auditKey                       bool
	literalSource                  literalSource
	tagMAC                         hash.Hash
	path                           string
	scalarBytes, segmentStart      int
	blocks                         []textField
	plan                           *Plan
	flags                          uint16
	indexed                        bool
	ctx                            context.Context
	hits                           []match
	markers                        []match
	count                          int
	projection, recheck, knownOnly bool
	convertedChat                  bool
	err                            error
}

func (s *scanner) rememberSensitive(value string) {
	p := s.plan
	if (s.projection || p.Store || p.preview != nil) && !p.sensitive[value] {
		if p.sensitive == nil {
			p.sensitive = make(map[string]bool)
		}
		p.sensitiveBytes += len(value)
		if p.sensitiveBytes > 1<<20 || len(p.sensitive) >= 4096 {
			p.Partial = true
			if s.projection {
				s.err = Limit
			}
		} else {
			p.sensitive[strings.Clone(value)] = true
		}
	}
}

func (s *scanner) hit(policy *compiled, text, kind string, start, end int) {
	s.hitWithEvidence(policy, text, kind, start, end, 0)
}
func (s *scanner) hitWithEvidence(policy *compiled, text, kind string, start, end int, why evidence) {
	if s.err != nil || start >= end {
		return
	}
	p := s.plan
	if w := s.width; w != nil {
		if v := w.view; v != nil {
			text, start, end = v.raw, v.offset(start), v.offset(end)
			if w.seen[match{start: start, end: end, kind: kind}] {
				return
			}
		} else {
			if len(w.seen) >= 4096 {
				s.err = Limit
				return
			}
			w.seen[match{start: start, end: end, kind: kind}] = true
		}
	}
	if s.history.pending != nil {
		s.rememberMatch(policy, kind, start, end, why)
	}
	s.rememberSensitive(text[start:end])
	focused := !s.projection && policy.CredentialScope == "focused" && credentialClass(kind) != 0
	// The enclosing authorization value has already been dispatched.
	// Its actual mask protects copies even if the payload's own policy
	// only warns or permits it.
	if n := len(s.hits); !s.projection && s.auditRule == "http_auth" && n > 0 {
		outer := s.hits[n-1]
		if outer.focused == focused && outer.start < start && outer.end >= end {
			p.rememberMixed(text[start:end], focused)
		}
	}
	if !s.projection && (slices.Contains(policy.Allow[kind], text[start:end]) || s.exempt(policy, kind, text[start:end], start, end)) {
		if p.preview != nil {
			p.preview.record(policy, kind, "exempt")
		}
		return
	}
	s.count++
	if s.count > 4096 {
		s.err = Limit
		return
	}
	act := policy.Actions[kind]
	mask := s.projection
	if p.preview != nil && !s.knownOnly && !s.recheck {
		action := act.Action
		switch {
		case s.projection:
			action = "display_only"
		case policy.Mode == "observe":
			action = "observe"
		case action == "":
			action = "mask"
		}
		p.preview.record(policy, kind, action)
	}
	if !s.projection {
		if !s.recheck {
			if p.Counts == nil {
				p.Counts = map[string]int{}
			}
			p.Counts[kind]++
			if s.tracking() {
				s.auditMatch(policy, text, kind, start, end, why)
			}
		}
		if policy.Mode == "enforce" {
			if policy.RouteTo != "" {
				if p.Route != "" && p.Route != policy.RouteTo {
					s.err = Unavailable
					return
				}
				p.Route = policy.RouteTo
			}
			switch act.Action {
			case "block":
				s.err = Blocked
				return
			case "trusted_only":
				p.constraints = append(p.constraints, act.Domains)
			case "warn":
				p.Warned++
			default:
				mask = true
			}
		} else {
			p.Warned++
		}
	}
	if mask {
		if focused && s.literalSource != literalNone {
			s.rememberLiteralAlias(text, start, end)
		}
		if s.auditRule == "url_credential" {
			s.rememberURLAlias(text, start, end, focused)
		}
		if s.recheck && text[start:end] != "[REDACTED]" {
			// Forwarding-only values never receive a reversible tag.
			p.rememberScopedLiteral(text[start:end], kind, focused)
		}
		s.hits = append(s.hits, match{start: start, end: end, kind: kind, focused: focused})
	}
}

// An alias or nested payload is not a single-category restoration grant,
// even when an earlier scalar already created a tag for the same bytes.
func (p *Plan) rememberMixed(value string, focused bool) {
	p.rememberScopedLiteral(value, "MIXED", focused)
	if tag := p.known[value]; tag != "" {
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
		if s.projection {
			for v := range s.plan.sensitive {
				if err := s.known(text, v, "REDACTED"); err != nil {
					return err
				}
			}
			return nil
		}
		for v, kind := range s.plan.propagate {
			if _, ok := s.plan.known[v]; !ok {
				if err := s.known(text, v, kind); err != nil {
					return err
				}
			}
		}
		if n := len(s.plan.known); n >= 16 && s.literals.excludes(text, s.plan.known) {
			// Keep the same virtual work budget as individual searches.
			if n > ((256<<20)-s.plan.work)/len(text) {
				return Limit
			}
			s.plan.work += n * len(text)
			return nil
		}
		for v, tag := range s.plan.known {
			if err := s.known(text, v, s.plan.values[tag].Kind); err != nil {
				return err
			}
		}
		return nil
	}
	if !s.indexed && !s.projection && len(text) <= 128 && (s.recheck || key == "@key" || key == "role") {
		return s.shortRules(text, key)
	}
	if s.canIndex(text) {
		return s.historyRules(text, key)
	}
	return s.rules(text, key)
}

// A username may start with a common letter in a large field. Search for
// the separator first, then check the entire literal (including its case).
// Fall back to the standard substring search on dense decoys or long values.
func indexKnown(text, value string) int {
	if len(value) > len(text) {
		return -1
	}
	if len(text) >= 512 && len(value) <= 128 {
		if at := strings.IndexByte(value, '@'); at >= 0 {
			end := len(text) - len(value) + 1
			start := 0
			for range 32 {
				i := strings.IndexByte(text[start+at:end+at], '@')
				if i < 0 {
					return -1
				}
				start += i
				if text[start:start+len(value)] == value {
					return start
				}
				start++
			}
			if i := strings.Index(text[start:], value); i >= 0 {
				return start + i
			}
			return -1
		}
	}
	return strings.Index(text, value)
}

func (s *scanner) known(text, v, kind string) error {
	s.plan.work += len(text)
	if s.plan.work > 256<<20 {
		return Limit
	}
	bounded := s.plan.bounded[v]
	for offset := 0; offset < len(text); {
		i := indexKnown(text[offset:], v)
		if i < 0 {
			break
		}
		i += offset
		if (!bounded || copyBoundary(text, i, i+len(v))) && !s.exemptKnown(v, kind, i, i+len(v)) {
			s.count++
			if s.count > 4096 {
				return Limit
			}
			s.hits = append(s.hits, match{start: i, end: i + len(v), kind: kind, focused: bounded})
		}
		// Overlapping copies can start one byte after the previous hit.
		// Count the bytes rechecked by the next search against the budget.
		offset = i + 1
		if len(v) > 1 {
			s.plan.work += len(v) - 1
			if s.plan.work > 256<<20 {
				return Limit
			}
		}
	}
	return nil
}

// Patterns for fields and prose use the first participating capture
// as the value. A bare match has no participating capture.
func capturedSpan(pair []int) (int, int) {
	for j := 2; j < len(pair); j += 2 {
		if pair[j] >= 0 {
			return pair[j], pair[j+1]
		}
	}
	return pair[0], pair[1]
}

func (s *scanner) rules(text, key string) error {
	s.auditKey = key == "@key"
	if !s.projection {
		return s.parsed(text, key)
	}
	if err := s.parsed(text, key); err != nil {
		return err
	}
	return s.displayRules(text, key)
}

func (s *scanner) displayRules(text, key string) error {
	flags := s.flags
	if !s.indexed {
		// The full JSON walker has no byte index. Never exclude a rule
		// on the basis of missing index information.
		flags = ^uint16(0)
	}
	var index scalarIndex
	index.init(text, flags)
	var folded *widthView
	var alternate *scalarIndex
	alternateKey := key
	if flags&flagUnicode != 0 {
		folded = foldWidth(text)
	}
	if !s.indexed && len(key) >= 3 {
		if k := foldWidth(key); k != nil {
			alternateKey = k.text
			if folded == nil {
				folded = &widthView{raw: text, text: text}
			}
		}
	}
	if folded != nil {
		alternate = new(scalarIndex)
		alternate.init(folded.text, ^uint16(0))
	}
	for _, p := range s.plan.policies {
		if folded != nil {
			s.width = &widthMatches{seen: make(map[match]bool)}
		}
		s.builtins(&ruleScan{policy: p, scalarIndex: &index}, key)
		if folded != nil {
			s.width.view = folded
			if s.err == nil {
				s.builtins(&ruleScan{policy: p, scalarIndex: alternate}, alternateKey)
			}
			s.width = nil
		}
		if s.err != nil {
			return s.err
		}
		if len(p.rules) > 0 {
			if err := s.customRules(p, text); err != nil {
				return err
			}
		}
	}
	return s.err
}

func (index *scalarIndex) init(text string, flags uint16) {
	index.text, index.flags = text, flags
	if len(text) < sparseMin || flags&flagUnicode != 0 && has(text, "K", "ſ", "’", "'") {
		index.api.n = -1
	}
}

func (s *scanner) builtins(r *ruleScan, key string) {
	r.key = key
	r.checkUnlabeled = r.shouldScanUnlabeled()
	p := r.policy
	s.credentials(r, key)
	if p.UnlabeledCredentials && s.err == nil {
		s.auditRule = "log_key"
		s.logKey(r, key)
	}
	if p.hexFields != nil && s.err == nil {
		s.auditRule = "hex"
		s.hexCredentials(r, key)
	}
	if r.checkUnlabeled && s.err == nil {
		s.auditRule = "unlabeled"
		s.unlabeled(p, r.text, key, r.labeled)
	}
	if s.err == nil {
		s.personal(r, key)
	}
	if p.Infrastructure && s.err == nil {
		s.infrastructure(r)
	}
}

func (s *scanner) customRules(p *compiled, text string) error {
	s.plan.work += len(p.rules) * len(text)
	if s.plan.work > 256<<20 {
		return Limit
	}
	var candidates ruleBits
	indexed := p.dictionary != nil && len(text) >= 256
	if indexed {
		candidates = p.dictionary.candidates(text)
	}
	for i, r := range p.rules {
		if s.err != nil {
			return s.err
		}
		if (indexed && !candidates.has(i)) || (!indexed && !r.possible(text)) {
			continue
		}
		if s.tracking() {
			s.auditRule = "custom:" + strconv.Itoa(i+1)
		}
		if r.re != nil {
			pairs := r.re.FindAllStringIndex(text, 4097-s.count)
			if len(pairs) >= 4097-s.count {
				return Limit
			}
			for _, pair := range pairs {
				if !r.Whole || boundary(text, pair[0], pair[1]) {
					s.hit(p, text, r.Kind, pair[0], pair[1])
				}
			}
		} else {
			for pos := 0; pos < len(text) && s.err == nil; {
				i := strings.Index(text[pos:], r.Word)
				if i < 0 {
					break
				}
				i += pos
				pos = i + len(r.Word)
				if !r.Whole || boundary(text, i, pos) {
					s.hit(p, text, r.Kind, i, pos)
				}
			}
		}
	}

	return nil
}

// Digits inside an alphanumeric identifier need not trigger every phone,
// card, identity, date and bank rule. Skip only a run of at most 12 digits
// flanked by three ASCII letters on the left and two on the right:
//   - neither end is a number boundary or a grouping separator;
//   - a glued card needs at least 13 digits; tax and insurance identifiers
//     end with one letter or have a separator between digit groups;
//   - an IBAN starts with exactly two letters, possibly after "IBAN".
//
// Passport, credential and MAC rules are independent of this filter.
func embeddedDigits(text string, start, end int) bool {
	if end-start > 12 || start < 3 || end+2 > len(text) {
		return false
	}
	if !asciiLetter(text[start-1]) || !asciiLetter(text[start-2]) || !asciiLetter(text[start-3]) ||
		!asciiLetter(text[end]) || !asciiLetter(text[end+1]) {
		return false
	}
	return start < 6 || !strings.EqualFold(text[start-6:start-2], "IBAN")
}

func asciiLetter(b byte) bool { return b|32 >= 'a' && b|32 <= 'z' }

// Numeric formats require adjacent digits or a single space or hyphen
// between digits. Only discard a whole run when neither can match.
func numberAt(text string, i int) bool {
	if !decimal(text[i]) || i > 0 && decimal(text[i-1]) || i+1 >= len(text) {
		return false
	}
	if !decimal(text[i+1]) {
		return i+2 < len(text) && (text[i+1] == ' ' || text[i+1] == '-') && decimal(text[i+2])
	}
	end := i + 2
	for end < len(text) && decimal(text[end]) {
		end++
	}
	return !embeddedDigits(text, i, end)
}

func (r *ruleScan) hasNumericPair() bool {
	if r.indexedHints {
		return r.numeric
	}
	for i := 0; i < len(r.text); i++ {
		if decimal(r.text[i]) && numberAt(r.text, i) {
			return true
		}
	}
	return false
}

// Adjacent octet separators are always three bytes apart. A lone colon
// on each of many lines is not enough to justify a full MAC scan.
func macHint(text string) bool {
	for _, sep := range []byte{':', '-'} {
		for pos := 2; pos+14 < len(text); {
			i := strings.IndexByte(text[pos:len(text)-14], sep)
			if i < 0 {
				break
			}
			pos += i
			if text[pos+3] == ':' || text[pos+3] == '-' {
				return true
			}
			pos++
		}
	}
	return false
}

func hasDigits(text string, minDigits int) bool {
	for i := 0; i < len(text); i++ {
		if text[i] >= '0' && text[i] <= '9' {
			minDigits--
			if minDigits == 0 {
				return true
			}
		}
	}
	return false
}

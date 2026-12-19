package privacy

import (
	"regexp"
	"strings"
)

// One policy, one scalar. Explicit matches must stay local to this policy:
// warn, observe and field exceptions may all leave scanner.hits empty.
type ruleScan struct {
	key            string
	checkUnlabeled bool
	policy         *compiled
	labeled        map[match]bool
	mailboxes      map[[2]int]bool
	*scalarIndex
}

// All policies inspect identical bytes. Only these input-derived hints
// can be shared; actions, exceptions and labeled spans are policy-local.
type scalarIndex struct {
	text               string
	lower              string
	flags              uint16
	grams              uint16
	indexedHints       bool
	keySpace           bool
	api                candidateStarts
	numeric            bool
	providers          providerTokens
	assignments        candidateStarts
	indexedAssignments bool
}

func (s *scanner) record(r *ruleScan, kind string, a, b int) {
	s.hit(r.policy, r.text, kind, a, b)
	if (kind == "SECRET" || kind == "API_KEY") && b-a >= 8 && r.checkUnlabeled {
		if r.labeled == nil {
			r.labeled = make(map[match]bool)
		}
		r.labeled[match{start: a, end: b, kind: kind}] = true
	}
}

// A rule may validate or narrow a captured value using the surrounding
// match. All offsets refer to the original scalar, including after trimming.
type candidate struct {
	text               string
	start, end         int
	fullStart, fullEnd int
}

func (c candidate) keep(ok bool) (int, int) {
	if !ok {
		return 0, 0
	}
	return c.start, c.end
}

func (c candidate) value() string { return c.text[c.start:c.end] }

func (s *scanner) apply(r *ruleScan, kind string, rx *regexp.Regexp, accept func(candidate) (int, int)) {
	if s.err != nil {
		return
	}
	remaining := 4097 - s.count
	pairs := rx.FindAllStringSubmatchIndex(r.text, remaining)
	if len(pairs) >= remaining {
		s.err = Limit
		return
	}
	for _, pair := range pairs {
		s.recordPair(r, kind, pair, 0, accept)
	}
}

// Convert offsets from a suffix scan before checking context or applying
// policy. All matches must use offsets in the original decoded scalar.
func (s *scanner) recordPair(r *ruleScan, kind string, pair []int, base int, accept func(candidate) (int, int)) {
	a, b := capturedSpan(pair)
	a, b = a+base, b+base
	if accept != nil {
		c := candidate{r.text, a, b, base + pair[0], base + pair[1]}
		a, b = accept(c)
		if a >= b {
			return
		}
	}
	s.record(r, kind, a, b)
}

func containsDigit(c candidate) (int, int) { return c.keep(hasDigits(c.value(), 1)) }

// Omission is local to built-in detectors. Explicit actions, custom rules,
// other policies and the sanitized log projection remain authoritative.
func (s *scanner) includesPersonal(p *compiled, kind string) bool {
	omitted := kind == "PERSON" && p.OmitNames || kind == "ADDRESS" && p.OmitAddresses
	if s.projection || !omitted {
		return true
	}
	return p.Actions[kind].Action != ""
}

func (s *scanner) personal(r *ruleScan, key string) {
	text, flags := r.text, r.flags
	if flags&flagUnicode != 0 || flags&flagDigit != 0 {
		s.chineseIdentifiers(r, key)
	}
	if flags&flagAt != 0 {
		s.emails(r)
	}
	if !s.indexed && flags&flagDigit != 0 && key != "" {
		s.regionalField(r.policy, key, text)
	}
	if flags&flagDigit != 0 && len(text) >= 8 && r.hasNumericPair() {
		s.numbers(r, key)
	}
	if flags&flagDigit != 0 && len(text) >= 6 && r.passportLabel() && r.possible("pass.", "passport", "pasaport", "passeport", "passaporto", "reisepass", "reisdocument", "paspoort", "passnummer", "护照", "護照", "パスポート", "证件号", "證件號") {
		s.apply(r, "PASSPORT", passport, containsDigit)
		if strings.Contains(text, ":") && has(text, "vo", "Vo", "vO", "VO") {
			s.apply(r, "PASSPORT", passportExample, nil)
		}
	}
	if flags&flagDigit != 0 && len(text) >= 12 && s.includesPersonal(r.policy, "ADDRESS") {
		s.postalAddresses(r)
	}
	if flags&flagMAC != 0 && len(text) >= 17 && macHint(text) {
		s.apply(r, "MAC", mac, macCandidate)
	}
}

// Every Latin label in labeledCard contains "ard" (card), "art"
// (carta, carte, kaart, Karte) or "arj" (tarjeta). Plain "ar" is
// frequent in financial prose and is not enough to run that expression.
func cardLabelHint(text string) bool {
	if has(text, "卡", "汇款") {
		return true
	}
	for i := 2; i < len(text); i++ {
		if text[i-2]|32 == 'a' && text[i-1]|32 == 'r' {
			switch text[i] | 32 {
			case 'd', 't', 'j':
				return true
			}
		}
	}
	return false
}
func (s *scanner) numbers(r *ruleScan, key string) {
	text, flags := r.text, r.flags
	if len(text) >= sparseMin && onlyHexAssignments(text) {
		return
	}
	dense, bank := numericCandidates(text)
	if dense && hasDigits(text, 8) {
		s.apply(r, "PHONE", phone, r.phoneCandidate)
		if has(text, "(0", "-") {
			s.apply(r, "PHONE", recordPhone, completePhoneField)
		}
		s.apply(r, "CARD", card, r.validCard)
		if strings.Contains(text, "62") && len(text) >= 35 {
			s.adjacentCards(r.policy, text)
		}
		if cardLabelHint(text) {
			if strings.Contains(text, "银行卡") {
				s.apply(r, "CARD", trailingCard, unmatchedCard)
			}
			s.apply(r, "CARD", labeledCard, labeledCardCandidate)
			if strings.Contains(text, "-") {
				s.apply(r, "CARD", cardFragment, nil)
			}
		}
		if has(text, "cc", "CC", "Cc", "cC", "ko", "Ko", "KO", "kO") {
			s.apply(r, "CARD", accountCard, unmatchedCard)
		}
		s.apply(r, "ID", identity, validIdentity)
		if has(text, "mm", "mM", "MM", "Mm") {
			s.apply(r, "ID", personalID, nil)
		}
	}
	if dense || strings.Contains(text, "*") && (strings.Contains(text, "**") || hasDigits(text, 6)) {
		s.apply(r, "SSN", ssn, ssnCandidate)
	}
	if bank && len(text) >= 15 {
		s.ibans(r.policy, text, strings.EqualFold(key, "iban"))
		if flags&flagSeparator != 0 && strings.Contains(text, ":") {
			s.apply(r, "IBAN", bankRecord, joinedAccount)
		}
	}
	if dense && (flags&flagSeparator != 0 || flags&flagMAC != 0 || flags&flagUnicode != 0 || has(text, ".", "/")) {
		s.apply(r, "BIRTHDAY", birth, nil)
	}
}

func (r *ruleScan) phoneCandidate(c candidate) (int, int) {
	if len(c.value()) == 11 && c.value()[0] == '1' && hasDigits(c.value(), 11) {
		switch c.numericField(r.key) {
		case "size", "file_size", "filesize", "size_bytes", "content-length", "content_length":
			return 0, 0
		}
	}
	return c.keep(!interchangeReference(c.text, c.start, c.end))
}
func validIdentity(c candidate) (int, int) { return c.keep(idCheck(c.value())) }

func (r *ruleScan) validCard(c candidate) (int, int) {
	if !luhn(c.value()) {
		// A preceding quantity may be consumed by the grouped-card regexp.
		// Recover a complete 16-digit PAN rather than masking the quantity.
		if _, tail, ok := strings.Cut(c.value(), " "); ok && len(tail) == 16 && hasDigits(tail, 16) && luhn(tail) && !zeroCard(tail) {
			return c.end - 16, c.end
		}
		return 0, 0
	}
	if c.unmarkedZeroCard() {
		cardField := cardName.MatchString(r.key) || strings.EqualFold(r.key, "card") || strings.EqualFold(r.key, "pan")
		return c.keep(cardField && strings.TrimSpace(c.text) == c.value())
	}
	return c.keep(!c.developmentNumber() && !c.processMemory() && !c.moduleTimestamp() && !c.numericMetadata(r.key))
}

// Avoid double counting a card already found by the generic Luhn rule.
func unmatchedCard(c candidate) (int, int) { return c.keep(!luhn(c.value()) || c.unmarkedZeroCard()) }
func labeledCardCandidate(c candidate) (int, int) {
	// A trailing ASCII letter hides even valid cards from the bare rule.
	if c.fullEnd > c.end {
		return c.start, c.end
	}
	return unmatchedCard(c)
}

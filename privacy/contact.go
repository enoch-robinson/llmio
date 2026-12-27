package privacy

import (
	"regexp"
	"strings"
)

var (
	email              = regexp.MustCompile(`[A-Za-z0-9.!#$%&'*+/=?^_` + "`" + `{|}~-]+@[a-zA-Z0-9-]+(?:\.[a-zA-Z0-9-]+)+`)
	extendedMailbox    = regexp.MustCompile(mailboxLocal + mailboxDomain)
	placeholderMailbox = regexp.MustCompile(mailboxLocal + `\[[\p{L}0-9 _-]{1,79}\](?:\.[a-zA-Z0-9-]+)+`)
	// A single-label internal mail host requires an explicit field label.
	internalEmail = regexp.MustCompile(mailboxLocal + `[a-zA-Z][a-zA-Z0-9-]{1,62}\.?$`)
	emailField    = regexp.MustCompile(`(?i)\be-?mail[\t ]*[:=][\t ]*$`)
	// UNB starts an EDIFACT interchange. Only consider unambiguous numeric
	// routing fields, not free text or communication (COM) segments.
	documentRef       = regexp.MustCompile(`^BGM\+\d{2,3}$`)
	trailerRef        = regexp.MustCompile(`^UNZ\+\d{1,6}$`)
	partyRef          = regexp.MustCompile(`^NAD\+(?:BY|SU|DP|IV|ST|SE|CN|CZ)$`)
	productRef        = regexp.MustCompile(`^LIN\+\d{1,6}\+$`)
	interchangePrefix = regexp.MustCompile(`^UNB\+UNO[A-Z]:[0-9]{1,3}(?:\+[0-9]{1,35}(?::[0-9]{1,8})?){0,4}$`)
	// The label is part of the match, but only the phone value is tagged.
	// Explicit group sizes avoid treating dates as phone numbers.
	// Printed mobile numbers sometimes include the domestic trunk prefix.
	trunkMobile = `\+(?:81 ?\(0\) ?[789]0[ -]\d{4}[ -]\d{4}|82 ?\(0\) ?10[ -]\d{4}[ -]\d{4}|` +
		`(?:61 ?\(0\) ?4|886 ?\(0\) ?9)\d{2}[ -]\d{3}[ -]\d{3})`
	internationalGroups = trunkMobile + `|\+\d{2} \d{2} \d{3} \d{2} \d{2}|\+\d{2} \d{2}-\d{2} \d{2} \d{2}|` +
		`\+\d{2} ?\(0\) ?(?:\d{1,4} \d{3,5} \d{2,3} \d{2}|\d{2,4} \d{5} \d{2}|\d{9,10})`
	localGroups = `\[\+\d{2}\] (?:\d{2}-\d{7}|\d{5} \d{6})|\d{2} \d{3} \d{3} \d{2}|\d{2}(?: \d{2}){3} \d|` +
		`\d{3}-\d{3}-\d{3}-\d{4}(?:x\d{1,6})?|\d{4}-\d{2}-\d{7}|\d-\d{3}-\d{3}-\d{3}`
	// The short four-four form must follow longer variants such as 1234-5678 9876.
	labeledPhone = `(?i:\b(?:phone(?:(?:[ -]|\\?_)?number| at)?|contactgegevens|telefax|op nummer|unter der nummer|al numero|call us at|` +
		`contact (?:number|details)|emergency contact|uns unter|contattare|servizio clienti (?:è|al)|llamándonos al|(?:servicio|atención) al cliente al|con nosotros al|` +
		`t[eé]l(?:ephone(?:[ _-]?number)?|[eé]f[oó]no(?: de contacto)?|efon(?:nummer)?|efoon(?:nummer)?)?|numero verde|téléphone)["'}]?[\s.:=>"*]*` +
		`(?:_(\d{3}-\d{3}-\d{4})_|` +
		`((?:` + internationalGroups + `|` + localGroups + `|` +
		`\d{3}-\d{3}-\d{4}(?:[xX]\d{1,6})?|\[\+\d{1,3}\] \d(?: \d{2}){4}|\+\d{2}[ -]\d[ -]\d{8}|\+?\d{5}(?: \d{2}){3}|` +
		`\(\d{2,5}\) ?\d{5,8}|\d{2}-\d{3} \d{2} \d{2}|\d{4}-\d{3} \d{2}|` +
		`\(\d{2,3}\)[ -]?\d{3,4}[ -]\d{4}|\+?\d{9,15}|` +
		`\+?\d{1,5}[ -]\d{2,4}[ -]\d{2,4}[ -]\d{3,4}|\+?\d{2,5}[ -]\d{3,4}[ -]\d{3,4}|` +
		`\d{2,4}[ -]\d{6,8}|\d{3}(?:[ -]\d{2}){3}|` +
		`\d{4}-\d{4})(?:[xX]\d{1,6})?)\b))`
	// Only accept these less distinctive formats as a whole record field.
	// Check the right delimiter separately so the next field can reuse it.
	recordPhone = regexp.MustCompile(`(?:^|[\n|])(\(0\d{3,4}\) \d{5,7}|0\d{1,2}-\d{2,3} \d{2} \d{2})\b`)
	// Keep full international matches before shorter national formats.
	phone = regexp.MustCompile(labeledPhone + `|(?:` + internationalGroups + `)\b|((?:\+?86[ -]?)?\b1[3-9]\d[ -]?\d{4}[ -]?\d{4})(?:\b|[A-Za-z_])|` +
		`\b0(?:\d{3}[ -]\d{3}[ -]\d{4}|\d{2} \d{4} \d{4}|\d{4} \d{3} \d{3})\b|` +
		`(?:\+?1[ .-]?)?\(\d{3}\)[ .-]?\d{3}[ .-]\d{4}(?:[xX]\d{1,6})?\b|` +
		`(?:\+?1[ .-])?\b[2-9]\d{2}[-. ]\d{3}[-. ]\d{4}(?:[xX]\d{1,6})?\b|` +
		`(?:\+33[ .-]?(?:\(0\) ?)?|\b0)[1-9](?:[ .-]\d{2}){4}\b|` +
		`\+34[ -]\d{3}(?:[ -]\d{2}){3}\b|` +
		`\+(?:33|34|39|44|49|52)[ -]\d{2}[ -]\d{7,8}\b|` +
		`\+(?:31|39|44|49)[ -]?(?:\(0\) ?)?(?:\d{1,4}[ -]\d{5,8}|\d{2,4}[ -]\d{3,4}[ -]\d{3,4})\b|` +
		`\b0(?:\d-\d{8}|\d{2}-\d{7}|\d{3}-\d{6}|\d{4} \d{6})\b|` +
		`\+[1-9]\d{0,2}[ -](?:\d{2,4}[ -]){1,3}\d{3,4}\b|\+[1-9]\d{0,2}[ -]?\d{7,12}\b`)
)

const mailboxLocal = `(?:[\p{Latin}\p{M}0-9.!#$%&'*+/=?^_` + "`" + `{|}~-]|\\_)+@`
const mailboxDomain = `[a-zA-Z0-9-]+(?:\.[a-zA-Z0-9-]+)+`

func asciiMailbox(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= 128 {
			return false
		}
	}
	return true
}

func completePhoneField(c candidate) (int, int) {
	return c.keep(c.end == len(c.text) || strings.ContainsRune("\r\n|", rune(c.text[c.end])))
}

// A separator plus a numeric interchange identifier looks like an E.164
// phone. Bound the look-back and require a complete, delimited field.
func interchangeReference(text string, a, b int) bool {
	if text[a] != '+' || a < 5 || b == len(text) || !strings.ContainsRune("+:'", rune(text[b])) {
		return false
	}
	for i := a + 1; i < b; i++ {
		if !decimal(text[i]) {
			return false
		}
	}
	start := max(0, a-256)
	if j := strings.LastIndexAny(text[start:a], "\n'"); j >= 0 {
		start += j + 1
	} else if start != 0 {
		return false
	}
	// Check the segment and qualifier on both sides. A communications
	// qualifier (:TE), a second plus or free text is not routing evidence.
	prefix := text[start:a]
	switch {
	case strings.HasPrefix(prefix, "UNB+"):
		return (text[b] != ':' || b+1 < len(text) && (text[b+1] == ':' || decimal(text[b+1]))) && interchangePrefix.MatchString(prefix)
	case strings.HasPrefix(prefix, "BGM+"):
		return text[b] == '+' && documentRef.MatchString(prefix)
	case strings.HasPrefix(prefix, "UNZ+"):
		return text[b] == '\'' && trailerRef.MatchString(prefix)
	case strings.HasPrefix(prefix, "NAD+"):
		return strings.HasPrefix(text[b:], "::") && partyRef.MatchString(prefix)
	case strings.HasPrefix(prefix, "LIN+"):
		return (strings.HasPrefix(text[b:], ":IN'") || strings.HasPrefix(text[b:], ":EN'")) && productRef.MatchString(prefix)
	}
	return false
}

func (s *scanner) emails(r *ruleScan) {
	text := r.text
	// Cache only a complete ASCII grammar match within this scalar.
	// Surrounding delimiters and policy decisions still run per occurrence.
	var lastMailbox string
	growAt := len(s.hits) + 32
	inQuery := false
	for start := 0; start < len(text); {
		i := strings.IndexByte(text[start:], '@')
		if i < 0 {
			return
		}
		i += start
		a, b := i, i+1
		for a > start && text[a-1] > ' ' && text[a-1] != '@' {
			a--
		}
		for b < len(text) && text[b] > ' ' && text[b] != '@' {
			b++
		}
		// In a request target, isolate the current parameter before
		// applying the mailbox grammar. Keep '=' and '+' in the local part.
		if a != start {
			inQuery = false
		}
		local := text[a:i]
		if q := strings.IndexByte(local, '?'); q >= 0 && (q == 0 || strings.IndexByte(local[:q], '/') >= 0) {
			inQuery = true
			a += q + 1
		}
		if inQuery {
			if strings.IndexByte(text[a:i], '#') >= 0 {
				inQuery = false
			} else {
				param := a + strings.LastIndexByte(text[a:i], '&') + 1
				if eq := strings.IndexByte(text[param:i], '='); eq > 0 && param+eq+1 < i {
					a = param + eq + 1
				}
			}
		}
		rx := email
		if i+1 < len(text) && text[i+1] == '[' {
			// A placeholder may contain spaces, but never span records.
			if j := strings.IndexAny(text[i+2:min(len(text), i+82)], "]@\r\n"); j > 0 && text[i+2+j] == ']' {
				b = i + 3 + j
				for b < len(text) && text[b] > ' ' && text[b] != '@' {
					b++
				}
				rx = placeholderMailbox
			}
		} else if strings.Contains(text[a:i], `\_`) || !asciiMailbox(text[a:i]) {
			rx = extendedMailbox
		}
		if rx == email && lastMailbox != "" && text[a:b] == lastMailbox {
			// Grow only after observing a dense run of actual masked matches.
			if len(s.hits) == growAt && cap(s.hits) < maxScanHits && len(text)-a > 1024 {
				n := min(maxScanHits-len(s.hits), strings.Count(text[a:], lastMailbox))
				if n > 64 && len(s.hits)+n > cap(s.hits) {
					hits := make([]match, len(s.hits), len(s.hits)+n)
					copy(hits, s.hits)
					s.hits = hits
				}
				growAt = -1
			}
			s.mailbox(r, mailboxStart(text, a, i, b), i, b)
			if s.err != nil {
				return
			}
			start = i + 1
			continue
		}
		pair := rx.FindStringIndex(text[a:b])
		if rx == email && pair != nil && pair[0] == 0 && pair[1] == b-a {
			lastMailbox = text[a:b]
		}
		if pair == nil && a < i {
			pair = internalEmail.FindStringIndex(text[a:b])
			if pair != nil && !emailField.MatchString(text[max(0, a+pair[0]-32):a+pair[0]]) {
				pair = nil
			}
			if pair != nil && text[b-1] == '.' {
				pair[1]--
			}
		}
		if pair != nil {
			left, right := a+pair[0], a+pair[1]
			s.mailbox(r, mailboxStart(text, left, i, right), i, right)
		}
		start = i + 1
		if s.err != nil {
			return
		}
	}
}

func mailboxStart(text string, left, i, right int) int {
	// Keep paired Markdown/quote delimiters outside the address.
	// Apostrophes, plus signs and equals signs inside a mailbox are legal.
	after := right
	for left+1 < i && after < len(text) && text[left] == text[after] && (text[left] == '*' || text[left] == '\'' || text[left] == '_' || text[left] == '`') {
		left++
		after++
	}
	if j := strings.LastIndexByte(text[left:i], '='); j >= 0 {
		key := text[left : left+j]
		bar := strings.LastIndexByte(key, '|')
		field := key[bar+1:]
		if left+j+1 < i && (strings.EqualFold(strings.TrimPrefix(key, "."), "email") || (bar >= 0 && len(field) > 0 && len(field) <= 5 && strings.Trim(field, "0123456789") == "")) {
			left += j + 1
		}
	}
	if right < len(text) && text[right] == '\'' && (strings.HasPrefix(text[left:i], "COM+") || strings.HasPrefix(text[left:i], "PER+")) {
		if j := strings.IndexByte(text[left+4:i], '+'); j > 0 && j <= 3 && left+5+j < i {
			left += 5 + j
		}
	}
	return left
}

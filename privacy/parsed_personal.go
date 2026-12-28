package privacy

import (
	"net/mail"
	"net/netip"
	"net/url"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// key must be the decoded member name of a JSON scalar, never a label
// inferred from text. Offsets refer to the original scalar's UTF-8 bytes.
func parsePersonal(text, key string, personal, infra bool, emit func(kind, rule string, start, end int)) {
	if !personal && !infra {
		return
	}
	if personal {
		switch key {
		case "card", "pan", "card_number", "cardNumber", "credit_card_number", "creditCardNumber", "debit_card_number", "debitCardNumber", "银行卡号", "信用卡号", "信用卡號":
			if parsedPAN(text) {
				emit("CARD", "card_field", 0, len(text))
				return
			}
		case "phone", "phone_number", "phoneNumber", "telephone", "mobile", "mobile_number", "手机号", "手機號碼", "电话号码", "電話號碼":
			if parsedPhone(text) {
				emit("PHONE", "phone_field", 0, len(text))
				return
			}
		}
	}

	// A mailbox needs @, an absolute URL or IPv6 needs :, and IPv4 and
	// identity numbers need digits. Only decode boundaries around these
	// bytes, then consume the entire token even if parsing fails.
	for pos := 0; pos < len(text); {
		offset := strings.IndexAny(text[pos:], "@:0123456789")
		if offset < 0 {
			break
		}
		pos += offset
		start := pos
		for start > 0 {
			r, size := utf8.DecodeLastRuneInString(text[:start])
			if personalBoundary(r) {
				break
			}
			start -= size
		}
		pos++
		for pos < len(text) {
			r, size := utf8.DecodeRuneInString(text[pos:])
			if personalBoundary(r) {
				break
			}
			pos += size
		}
		token := text[start:pos]
		if personal && strings.Contains(token, "?") && strings.Contains(token, ":") && strings.Contains(token, "=") {
			parseURLMailboxes(token, start, emit)
			continue
		}
		switch token[len(token)-1] {
		case '.', ',', ';', '!', '?':
			token = token[:len(token)-1]
		}
		if len(token) == 0 || len(token) > 254 {
			continue
		}
		// IPv6 requires at least two colons; IPv4 requires three dots.
		// Leave address validation to netip, including mapped IPv6.
		if infra && len(token) <= 45 && (strings.Count(token, ":") >= 2 || strings.Count(token, ".") == 3) {
			if addr, err := netip.ParseAddr(token); err == nil && addr.Zone() == "" {
				emit("INFRA", "ip_address", start, start+len(token))
				continue
			}
		}
		if personal {
			switch {
			case parsedCNIdentity(token):
				emit("ID", "identity_field", start, start+len(token))
			case parsedMailbox(token):
				emit("EMAIL", "mailbox", start, start+len(token))
			}
		}
	}
}

func personalBoundary(r rune) bool {
	switch r {
	case '，', '。', '：', '；', '！', '？', '、':
		return true
	}
	return unicode.IsSpace(r)
}

func parseURLMailboxes(token string, start int, emit func(kind, rule string, start, end int)) {
	u, err := url.Parse(token)
	if err != nil || !u.IsAbs() || u.Hostname() == "" || u.RawQuery == "" {
		return
	}
	values, err := url.ParseQuery(u.RawQuery)
	if err != nil {
		return
	}
	// ParseQuery preserves value order per key, but not raw byte positions.
	// Consume each key's values in wire order, including duplicate keys.
	pos := start + strings.IndexByte(token, '?') + 1
	for pair := range strings.SplitSeq(u.RawQuery, "&") {
		end := pos + len(pair)
		pos = end + 1
		if pair == "" {
			continue
		}
		key, raw, _ := strings.Cut(pair, "=")
		name, err := url.QueryUnescape(key)
		if err != nil || len(values[name]) == 0 {
			return
		}
		value := values[name][0]
		values[name] = values[name][1:]
		if len(value) <= 254 && parsedMailbox(value) {
			emit("EMAIL", "mailbox", end-len(raw), end)
		}
	}
}

// net/mail accepts display names, comments, single-label domains and
// path/assignment punctuation in local parts. Use a narrower mailbox grammar.
func parsedMailbox(token string) bool {
	local, domain, ok := strings.Cut(token, "@")
	if !ok || len(local) > 64 {
		return false
	}
	addr, err := mail.ParseAddress(token)
	if err != nil || addr.Address != token {
		return false
	}
	for _, c := range local {
		if !unicode.IsLetter(c) && !unicode.IsDigit(c) && c != '.' && c != '_' && c != '-' && c != '+' {
			return false
		}
	}
	labels := 0
	var last string
	for label := range strings.SplitSeq(domain, ".") {
		if len(label) == 0 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		for _, c := range label {
			if !unicode.IsLetter(c) && !unicode.IsDigit(c) && c != '-' {
				return false
			}
		}
		labels++
		last = label
	}
	for _, c := range last {
		if !unicode.IsLetter(c) {
			return false
		}
	}
	return labels >= 2 && len(last) >= 2
}

func parsedDigits(s string) bool {
	for i := range len(s) {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return len(s) != 0
}

func parsedPAN(s string) bool {
	if len(s) < 13 || len(s) > 19 {
		return false
	}
	if !parsedDigits(s) {
		// Only accept complete, consistently grouped 4-4-4-4 values.
		if len(s) != 19 || (s[4] != ' ' && s[4] != '-') || s[9] != s[4] || s[14] != s[4] {
			return false
		}
		s = s[:4] + s[5:9] + s[10:14] + s[15:]
		if !parsedDigits(s) {
			return false
		}
	}
	// Luhn checksum on the normalized digits.
	sum := 0
	for i := range len(s) {
		v := int(s[i] - '0')
		if (len(s)-i)%2 == 0 {
			v *= 2
			if v > 9 {
				v -= 9
			}
		}
		sum += v
	}
	return sum%10 == 0 && strings.Count(s, s[:1]) != len(s)
}

func parsedPhone(s string) bool {
	// International E.164 notation, mainland mobile or NANP national form.
	if len(s) >= 9 && len(s) <= 16 && s[0] == '+' {
		return s[1] != '0' && parsedDigits(s[1:])
	}
	switch len(s) {
	case 11:
		return parsedDigits(s) && s[0] == '1' && s[1] >= '3'
	case 10:
		return parsedDigits(s) && s[0] >= '2' && s[3] >= '2'
	}
	return false
}

func parsedCNIdentity(s string) bool {
	if len(s) != 18 || !parsedDigits(s[:17]) || s[14:17] == "000" {
		return false
	}
	// GB/T 2260 province-level administrative divisions.
	switch (s[0]-'0')*10 + s[1] - '0' {
	case 11, 12, 13, 14, 15, 21, 22, 23, 31, 32, 33, 34, 35, 36, 37,
		41, 42, 43, 44, 45, 46, 50, 51, 52, 53, 54, 61, 62, 63, 64, 65, 71, 81, 82:
	default:
		return false
	}
	if date, err := time.Parse("20060102", s[6:14]); err != nil || date.Year() < 1800 || date.After(time.Now()) {
		return false
	}
	sum := 0
	for i, w := range [...]int{7, 9, 10, 5, 8, 4, 2, 1, 6, 3, 7, 9, 10, 5, 8, 4, 2} {
		sum += int(s[i]-'0') * w
	}
	return strings.EqualFold(s[17:], "10X98765432"[sum%11:sum%11+1])
}

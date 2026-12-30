package privacy

import (
	"net/mail"
	"net/url"
	"strings"
	"unicode"
	"unicode/utf8"
)

func parseMailboxes(text string, emit credentialEmitter) {
	for pos := 0; pos < len(text); {
		offset := strings.IndexAny(text[pos:], "@:")
		if offset < 0 {
			break
		}
		pos += offset
		start := pos
		for start > 0 {
			r, size := utf8.DecodeLastRuneInString(text[:start])
			if mailboxBoundary(r) {
				break
			}
			start -= size
		}
		pos++
		for pos < len(text) {
			r, size := utf8.DecodeRuneInString(text[pos:])
			if mailboxBoundary(r) {
				break
			}
			pos += size
		}
		token := text[start:pos]
		if strings.Contains(token, "?") && strings.Contains(token, ":") && strings.Contains(token, "=") {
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
		if parsedMailbox(token) {
			emit("EMAIL", "mailbox", start, start+len(token))
		}
	}
}

func mailboxBoundary(r rune) bool {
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

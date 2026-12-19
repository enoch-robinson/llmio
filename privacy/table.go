package privacy

import (
	"regexp"
	"strings"
)

const (
	keyColumn        = `api(?:[ -]|\\?_)?key`
	secretColumn     = `密码|密碼|登录密码|登入密碼|パスワード|비밀번호|cv[vc]2?|passcode|access[ _-]?code|password|passwd|passphrase|pwd|wachtwoord|passwort|contraseña|mot de passe|client[ _-]?secret|access[ _-]?token`
	phoneColumn      = `手机号|手機號碼|电话号码|電話號碼|電話番号|phone(?:[ _-]?number)?|telephone|telefonnummer|téléphone|teléfono|telefono|telefoonnummer`
	passportColumn   = `护照号码?|護照號碼?|パスポート番号|여권번호|passport(?:[ _-]?number)?|passeport|passnummer|pasaporte`
	cardColumn       = `银行卡号|信用卡号|信用卡號|(?:credit[ _-]?|debit[ _-]?)?card[ _-]?number|kredietkaartnummer|kreditkartennummer|numéro de carte de crédit|número de tarjeta`
	ssnColumn        = `ssn|nss|social[ _-]?security[ _-]?number|codice fiscale`
	personalColumn   = `(?:` + phoneColumn + `|` + passportColumn + `|` + cardColumn + `|` + ssnColumn + `)`
	credentialColumn = `(?:` + keyColumn + `|` + secretColumn + `)`
)

func headerPattern(names string) *regexp.Regexp {
	return regexp.MustCompile(`(?i)(?:^|[,;\t]) *"?` + names + `"? *(?:[,;\t]|$)`)
}

var (
	headerCredential = headerPattern(credentialColumn)
	headerPersonal   = headerPattern(personalColumn)
	keyName          = regexp.MustCompile(`(?i)^(?:` + keyColumn + `)$`)
	secretNameColumn = regexp.MustCompile(`(?i)^(?:` + secretColumn + `)$`)
	phoneName        = regexp.MustCompile(`(?i)^(?:` + phoneColumn + `)$`)
	groupedCard      = regexp.MustCompile(`^\d{4}(?:[ -]\d{4}){2}[ -]\d{3,4}$`)
	cardName         = regexp.MustCompile(`(?i)^(?:` + cardColumn + `)$`)
	ssnName          = regexp.MustCompile(`(?i)^(?:` + ssnColumn + `)$`)
	passportName     = regexp.MustCompile(`(?i)^(?:` + passportColumn + `)$`)
)

func columnKind(name string, secrets, personal bool) string {
	if len(name) > 32 {
		return ""
	}
	switch {
	case secrets && keyName.MatchString(name):
		return "API_KEY"
	case secrets && secretNameColumn.MatchString(name):
		return "SECRET"
	case personal && phoneName.MatchString(name):
		return "PHONE"
	case personal && cardName.MatchString(name):
		return "CARD"
	case personal && ssnName.MatchString(name):
		return "SSN"
	case personal && passportName.MatchString(name):
		return "PASSPORT"
	}
	return ""
}

// tableColumns recognizes a table embedded in a message. Work on source
// offsets so the quoting, delimiters and line endings survive substitution.
// A blank line or a line without the delimiter ends the table.
func (s *scanner) tableColumns(p *compiled, text string) error {
	secrets, personal := p.Secrets || s.projection, p.Personal || s.projection
	var cols [128]string
	var delim byte
	lastCard := -1
	for pos := 0; pos < len(text); {
		if s.ctx.Err() != nil {
			return Unavailable
		}
		line, _, more := strings.Cut(text[pos:], "\n")
		if delim != 0 && strings.IndexByte(line, delim) < 0 && !strings.HasPrefix(line, `"`) {
			delim = 0
		}
		if delim == 0 {
			if !more {
				return nil
			}
			pos += len(line) + 1
			line = strings.TrimSuffix(line, "\r")
			if !possibleHeader(line) {
				continue
			}
			var header string
			if secrets {
				header = headerCredential.FindString(line)
			}
			if header == "" && personal {
				header = headerPersonal.FindString(line)
			}
			if header == "" {
				continue
			}
			d := header[0]
			if !separator(d) {
				d = header[len(header)-1]
			}
			if !separator(d) {
				continue
			}
			clear(cols[:])
			lastCard = -1
			for col, at := 0, 0; at < len(line); col++ {
				start, end, next, ok := tableCell(line, at, d)
				if !ok {
					// Some pasted exports omit the very last header quote.
					// Accept only a complete credential name after the quote;
					// no extra columns or data cells can be swallowed.
					if line[at] != '"' || len(line)-at > 33 || columnKind(line[at+1:], secrets, personal) == "" {
						return Opaque
					}
					start, end, next = at+1, len(line), len(line)
				}
				at = next
				name := strings.TrimSpace(line[start:end])
				if kind := columnKind(name, secrets, personal); kind != "" {
					if col >= len(cols) {
						return Limit
					}
					delim = d
					cols[col] = kind
					if kind == "CARD" && at == len(line) && line[at-1] != d {
						lastCard = col
					}
				}
			}
			continue
		}
		for col := 0; pos < len(text); col++ {
			start, end, next, ok := tableCell(text, pos, delim)
			if !ok {
				// A pasted excerpt may end inside an unrelated cell.
				// Only tolerate EOF if no later row/column could be hidden.
				if (col >= len(cols) || cols[col] == "") && !strings.ContainsAny(text[pos:], "\n\r"+string(delim)) {
					return nil
				}
				return Opaque
			}
			var kind string
			if col < len(cols) {
				kind = cols[col]
			}
			// A missing cell can shift a trailing card column left by one.
			// Require full card grouping and an otherwise unclassified final cell.
			if kind == "" && col+1 == lastCard && (next == len(text) && text[next-1] != delim || text[next-1] == '\n') && groupedCard.MatchString(strings.TrimSpace(text[start:end])) {
				kind = "CARD"
			}
			if kind != "" && end > start {
				// Existing tags are checked by scanText. Do not remask one
				// on retry, or lose the header for later untrusted rows.
				value := text[start:end]

				// Spaces belong to a password, but only delimit a number.
				valid := kind == "SECRET" || kind == "API_KEY"
				if !valid {
					trimmed := strings.TrimSpace(value)
					start += strings.Index(value, trimmed)
					end = start + len(trimmed)
					value = trimmed
					valid = contextualValue(kind, value)
					// Zero masks pass Luhn but no longer match the bare rule.
					if kind == "CARD" && zeroCard(value) && cardValue.MatchString(value) {
						valid = true
					}
				}
				_, tagged := s.plan.values[value]
				if valid && (!s.recheck || !tagged) {
					previous := len(s.hits)
					s.hit(p, text, kind, start, end)
					if s.err != nil {
						return s.err
					}
					// The source spelling is needed to replay the CSV. A plain
					// copy elsewhere contains a single quote, not a doubled one.
					if strings.Contains(value, `""`) {
						if len(value) > 1<<20 {
							return Limit
						}
						literal := strings.ReplaceAll(value, `""`, `"`)
						s.rememberSensitive(literal)
						if len(s.hits) > previous && !s.projection {
							s.plan.rememberLiteral(literal, kind)
						}
					}
				}
			}
			pos = next
			if pos == len(text) || text[pos-1] == '\n' {
				break
			}
		}
	}
	return nil
}

// None of the column names allow assignment or function punctuation.
// Reject whole lines of source without invoking both header regexes.
func possibleHeader(line string) bool {
	found, possible := false, true
	for i := 0; i < len(line); i++ {
		switch line[i] {
		case ',', ';', '\t':
			if possible && i > 0 && !separator(line[i-1]) {
				return true
			}
			found, possible = true, true
		case ':', '=', '(', ')', '{', '}', '[', ']', '.':
			possible = false
		}
	}
	return found && possible && len(line) > 0 && !separator(line[len(line)-1])
}

func separator(b byte) bool { return b == ',' || b == ';' || b == '\t' }

// A quoted cell may contain a comma, a newline, or a doubled quote.
func tableCell(text string, pos int, delim byte) (start, end, next int, ok bool) {
	start = pos
	if text[pos] == '"' {
		start++
		pos++
		for {
			i := strings.IndexByte(text[pos:], '"')
			if i < 0 {
				return
			}
			end = pos + i
			pos = end + 1
			if pos == len(text) || text[pos] != '"' {
				break
			}
			pos++
		}
		for pos < len(text) && (text[pos] == ' ' || text[pos] == '\r') {
			pos++
		}
		if pos < len(text) && text[pos] != delim && text[pos] != '\n' {
			return
		}
	} else {
		for pos < len(text) && text[pos] != delim && text[pos] != '\n' {
			pos++
		}
		end = pos
		if end > start && text[end-1] == '\r' {
			end--
		}
	}
	return start, end, min(pos+1, len(text)), true
}

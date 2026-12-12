package privacy

import (
	"regexp"
	"strings"
)

const (
	nationalIBAN = `(?:DE\d{20}|NL\d{2}[A-Z]{4}\d{10}|IT\d{2}[A-Z]\d{10}[A-Z0-9]{12}|GB\d{2}[A-Z]{4}\d{14}|ES\d{22}|FR\d{12}[A-Z0-9]{11}\d{2})`
	fiscalCode   = `[A-Za-z]{6}\d{2}[A-Za-z]\d{2}[A-Za-z]\d{3}[A-Za-z]`
)

var (
	ibanFormat = regexp.MustCompile(`^` + nationalIBAN + `$`)
	// Some bank exports concatenate a numeric reference, an IBAN and a
	// routing code. Only split complete tagged lines at known country lengths.
	bankRecord  = regexp.MustCompile(`(?m)^:\d{2}[A-Z]?:(?:\d{1,20})?(` + nationalIBAN + `)(?:[A-Z]{2}[A-Z0-9]{6}(?:[A-Z0-9]{3})?)?\r?$`)
	fiscalShape = regexp.MustCompile(`^` + fiscalCode + `$`)
)

func joinedAccount(c candidate) (int, int) {
	// The ordinary IBAN scan handles values with word boundaries on both sides.
	glued := decimal(c.text[c.start-1]) || c.end < c.fullEnd && c.text[c.end] != '\r'
	return c.keep(glued && ibanCheck(c.value()))
}

func ssnCandidate(c candidate) (int, int) {
	// Explicit labels also protect transcription errors. The only bare
	// 16-byte alternative is the Italian tax code.
	return c.keep(c.start > c.fullStart || len(c.value()) != 16 || validFiscalCode(c.value()))
}

// Input has already matched fiscalCode (ASCII). Validate the encoded
// birth date and the Italian codice fiscale control letter. The day is
// offset by 40 for one of the two encodings; the year has only two digits.
func validFiscalCode(v string) bool {
	v = strings.ToUpper(v)
	month := strings.IndexByte("ABCDEHLMPRST", v[8])
	if month < 0 {
		return false
	}
	day := int(v[9]-'0')*10 + int(v[10]-'0')
	if day > 40 {
		day -= 40
	}
	maxDay := [...]int{31, 28, 31, 30, 31, 30, 31, 31, 30, 31, 30, 31}[month]
	if month == 1 && (int(v[6]-'0')*10+int(v[7]-'0'))%4 == 0 {
		maxDay++
	}
	if day < 1 || day > maxDay {
		return false
	}
	// On odd (one-based) positions digits 0-9 use the same weights as A-J.
	odd := [...]int{1, 0, 5, 7, 9, 13, 15, 17, 19, 21, 2, 4, 18, 20, 11, 3, 6, 8, 12, 14, 16, 10, 22, 25, 24, 23}
	sum := 0
	for i := range 15 {
		n := int(v[i] - 'A')
		if decimal(v[i]) {
			n = int(v[i] - '0')
		}
		if i%2 == 0 {
			n = odd[n]
		}
		sum += n
	}
	return sum%26 == int(v[15]-'A')
}

package privacy

import "strings"

func providerPayload(text string) bool {
	n := 0
	for i := 0; i < len(text); i++ {
		b := text[i]
		if asciiLetter(b) || decimal(b) || strings.IndexByte(`_./+=-\`, b) >= 0 {
			n++
			if n >= minKeyPayload {
				return true
			}
		} else {
			n = 0
		}
	}
	return false
}

// Numeric rules (other than IBANs and masked SSNs) all require at least
// six digits within 32 bytes. A file full of small line numbers doesn't.
// An IBAN starts with two ASCII letters followed by two digits, including
// inside bank records. Keep the regex validators as the source of truth.
func numericCandidates(text string) (dense, bank bool) {
	var recent [5]int
	n := 0
	for i := 0; i < len(text); i++ {
		if !decimal(text[i]) {
			continue
		}
		if n >= 5 && i-recent[n%5] < 32 {
			dense = true
		}
		if !bank && possibleBankPrefix(text, i) {
			bank = true
		}
		if dense && bank {
			break
		}
		recent[n%5] = i
		n++
	}
	return dense, bank
}

// The IBAN label can be glued to the country code or directly
// to the account digits. A bank record can have preceding digits.
func possibleBankPrefix(text string, i int) bool {
	if i < 2 || i+1 >= len(text) || !decimal(text[i+1]) || !asciiLetter(text[i-1]) || !asciiLetter(text[i-2]) {
		return false
	}
	return i == 2 || !asciiLetter(text[i-3]) ||
		i >= 4 && strings.EqualFold(text[i-4:i], "iban") ||
		i >= 6 && strings.EqualFold(text[i-6:i-2], "iban")
}

// Build one cheap view for phrase rules. Unicode case folding can change
// byte lengths, so unsupported folds use the original regexes instead.
// Only use necessary substrings; actual matches always use original bytes.
func (r *ruleScan) phrases() string {
	if r.lower != "" {
		return r.lower
	}
	if len(r.text) < 512 || len(r.text) > 1<<20 || strings.Contains(r.text, "ſ") || strings.Contains(r.text, "K") {
		return ""
	}
	r.lower = strings.ToLower(r.text)
	return r.lower
}

func (r *ruleScan) possible(words ...string) bool {
	lower := r.phrases()
	return lower == "" || has(lower, words...)
}

func (r *ruleScan) beforeParen(word string) bool {
	text := r.phrases()
	if text == "" {
		return true
	}
	for {
		i := strings.Index(text, word)
		if i < 0 {
			return false
		}
		text = strings.TrimLeft(text[i+len(word):], " \t")
		// All three parenthesized forms require at least seven
		// payload bytes and a closing ')'. Empty calls are common in code.
		if len(text) >= 9 && text[0] == '(' && !strings.ContainsAny(text[1:8], ") \t\r\n") {
			return true
		}
	}
}

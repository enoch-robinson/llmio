package privacy

import "strings"

// The index is a necessary condition, never proof of a match. Keep a
// single list of hints for the byte-pair index and the exact substring
// check. The index can be coarser (e.g. multiple labels share a bit).
type prefixHint struct {
	flag         uint16
	bit          uint16
	lower, upper []string
}

// Index the boundary between the first two UTF-8 characters. A suffix
// like 令 also occurs in ordinary text such as 命令. Share the rare PEM
// flag without sending these pairs through the ASCII trigram scanner.
var localPassportLabels = []string{"护照", "護照", "证件号", "證件號", "パスポート"}
var localPasswordLabels = []string{"密码", "密碼", "口令", "パスワード", "비밀번호"}

func init() {
	for _, label := range append(localPassportLabels, localPasswordLabels...) {
		indexHint(prefixHint{flag: flagSecretPrefix, lower: []string{label[1:4]}})
	}
}

var (
	usccHint     = foldedHint(flagScope, "scc")
	addressHint  = foldedHint(flagScope, "ddr", "hip", "liv")
	authHint     = foldedHint(flagScope, "aut")
	tokenHint    = foldedHint(flagScope, "oke")
	scopeHint    = foldedHint(flagScope, "for")
	keyHint      = foldedHint(flagScope, "key")
	credsHint    = foldedHint(flagScope, "cre")
	cookieHint   = foldedHint(flagBearer, "ook")
	codeHint     = foldedHint(flagPassLabel, "ode")
	bearerHint   = foldedHint(flagBearer, "bea")
	apiHint      = foldedHint(flagKeyLabel, "api")
	passportHint = foldedHint(flagPassLabel, "ass", "asa", "asp", "eis")
	passwordHint = foldedHint(flagPassLabel, "ass", "wac", "ntr", "cvv", "cvc", "lav", "asc")
	xprvHint     = indexHint(prefixHint{flag: flagXprv, lower: []string{"xprv"}})
	walletLabel  = indexHint(prefixHint{flag: flagKeyLabel, lower: []string{"suiprivkey1", "nsec1", "ed25519"}})
)

// Generate ASCII case variants once. Unicode folds which change the byte
// length (e.g. ſ in "pass") need an explicit fallback before this check.
func foldedHint(flag uint16, grams ...string) prefixHint {
	h := prefixHint{flag: flag, lower: grams}
	for _, g := range grams {
		if len(g) != 3 || strings.Trim(g, "abcdefghijklmnopqrstuvwxyz") != "" {
			panic("privacy: folded index expects three lowercase ASCII letters")
		}
		for mask := 1; mask < 8; mask++ {
			b := [3]byte{g[0], g[1], g[2]}
			for i := range b {
				if mask&(1<<i) != 0 {
					b[i] -= 'a' - 'A'
				}
			}
			h.upper = append(h.upper, string(b[:]))
		}
	}
	return indexHint(h)
}

// For long fields, check all possible label trigrams in one pass. ASCII
// case variants share their low five bits. Other bytes can collide, so
// verify the letters before indexing a start. Longer literal hints also
// need an exact check, regardless of case.
func gramIndex(a, b, c byte) uint16 {
	return uint16(a&31)<<10 | uint16(b&31)<<5 | uint16(c&31)
}

var gramHints = func() (table [1 << 15]uint16) {
	for i, h := range []*prefixHint{&codeHint, &bearerHint, &apiHint, &passportHint, &passwordHint, &xprvHint, &walletLabel, &cookieHint, &tokenHint, &scopeHint, &keyHint, &credsHint, &authHint, &addressHint, &usccHint} {
		if i >= 16 {
			panic("privacy: widen trigram bitset before adding hints")
		}
		h.bit = 1 << i
		for _, word := range h.lower {
			tail := word[len(word)-3:]
			table[gramIndex(tail[0], tail[1], tail[2])] |= h.bit
		}
	}
	return
}()

// Reuse the plain JSON byte-pair index. An aligned pair can contain
// either the first two or the last two bytes of a label trigram. Check
// those two starts only; keep original byte offsets for all detectors.
func (r *scalarIndex) indexHints() {
	const labels = flagPassLabel | flagKeyLabel | flagBearer | flagXprv | flagScope
	text := r.text
	for i := 0; i+1 < len(text); i += 2 {
		pair := pairClasses[uint16(text[i])|uint16(text[i+1])<<8]
		if pair&(labels|flagDigit|flagAPI) == 0 {
			continue
		}
		if pair&labels != 0 {
			if i > 0 {
				r.checkGram(i - 1)
			}
			if i+2 < len(text) {
				r.checkGram(i)
			}
		}
		if pair&flagDigit != 0 && !r.numeric {
			r.numeric = numberAt(text, i) || numberAt(text, i+1)
		}
		if pair&flagAPI != 0 {
			if classes[text[i]]&flagAPI != 0 {
				r.providers.add(text, i)
			} else {
				r.providers.add(text, i+1)
			}
		}
	}
	// The final unpaired byte cannot start a digit pair, a provider
	// prefix (8 more bytes required), or a trigram.
	r.indexedHints = true
}

func (r *scalarIndex) checkGram(i int) {
	text := r.text
	bits := gramHints[gramIndex(text[i], text[i+1], text[i+2])]
	if bits == 0 {
		return
	}
	if !asciiLetter(text[i]) || !asciiLetter(text[i+1]) || !asciiLetter(text[i+2]) {
		bits &= xprvHint.bit | walletLabel.bit
	}
	r.grams |= bits
	if bits&keyHint.bit != 0 && i+3 < len(text) && (text[i+3] == ' ' || text[i+3] == '\t') {
		r.keySpace = true
	}
	if bits&apiHint.bit != 0 {
		r.api.addLabel(text, i)
	}
}

func (r *ruleScan) hinted(h *prefixHint) bool {
	if r.flags&h.flag == 0 {
		return false
	}
	if h.bit != 0 && len(r.text) >= sparseMin {
		if !r.indexedHints {
			r.indexHints()
		}
		if r.grams&h.bit == 0 {
			return false
		}
		if len(h.upper) > 0 {
			return true
		}
	}
	return has(r.text, h.lower...) || r.flags&flagUpper != 0 && has(r.text, h.upper...)
}

func (r *ruleScan) passportLabel() bool {
	return r.flags&flagUnicode != 0 && (strings.Contains(r.text, "ſ") ||
		r.flags&flagSecretPrefix != 0 && has(r.text, localPassportLabels...)) || r.hinted(&passportHint)
}

func (r *ruleScan) passwordLabel() bool {
	return r.flags&flagUnicode != 0 && strings.Contains(r.text, "ſ") || r.hinted(&passwordHint)
}

// Most tokens do not even contain a possible rule prefix. Classify bytes
// while checking the plain JSON string, once regardless of the rule count.
const (
	flagControl uint16 = 1 << iota
	flagDigit
	flagAPI
	flagWallet
	flagSeparator
	flagAt
	flagSecretPrefix
	flagScope
	flagUnicode
	flagMAC
	flagUpper
	flagQuote
	flagBearer
	flagXprv
	flagPassLabel
	flagKeyLabel
)

var classes = func() (c [256]uint16) {
	for i := range 32 {
		c[i] = flagControl
	}
	for i := 128; i < 256; i++ {
		c[i] = flagUnicode
	}
	add := func(chars string, bit uint16) {
		for _, v := range []byte(chars) {
			c[v] |= bit
		}
	}
	add("0123456789", flagDigit)
	add("-_AS", flagAPI)
	add("5KL:", flagWallet)
	add(":=", flagSeparator)
	add("\"'", flagQuote)
	add("@", flagAt)
	add("P", flagSecretPrefix)
	add(":-", flagMAC)
	add("ABCDEFGHIJKLMNOPQRSTUVWXYZ", flagUpper)
	return
}()

// Every occurrence of at least three bytes contains one aligned pair
// among its last three bytes, regardless of its starting offset.
var pairClasses = func() (table [1 << 16]uint16) {
	for i := range table {
		table[i] = classes[byte(i)] | classes[byte(i>>8)]
	}
	return
}()

// Package initialization only. Index the final trigram, not common
// opening pairs such as "ui" in "suiprivkey1" and ordinary English.
func indexHint(h prefixHint) prefixHint {
	for _, variants := range [][]string{h.lower, h.upper} {
		for _, v := range variants {
			for i := len(v) - 3; i < len(v)-1; i++ {
				pairClasses[uint16(v[i])|uint16(v[i+1])<<8] |= h.flag
			}
		}
	}
	return h
}

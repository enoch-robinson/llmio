package privacy

import (
	"math/bits"
	"regexp"
	"strings"
)

var (
	// A signed cookie may have two base64url segments, unlike a three-part
	// JWT. Keep it distinct so a JWT is never shortened to its first pair.
	signedPair        = regexp.MustCompile(`eyJ[A-Za-z0-9_-]{13,}\.[A-Za-z0-9_-]{16,}`)
	rotatedCredential = regexp.MustCompile(`(?i)\b(?:rotated|issued|generated)[ \t]+credential[ \t]+([a-f0-9]{32})`)
	bearerField       = regexp.MustCompile(`(?i)(?:^|[\s|?&\[,{"])bearer["']?[ \t]*[:=][ \t]*["']?([0-9a-f]{32})`)
	// "key" is ambiguous. Only accept a standalone structured field, and
	// only when the policy opts in to unlabeled credential detection.
	opaqueKey = regexp.MustCompile(`(?i)(?:^[ \t]*|[?&|{,\[]|["'][ \t]+|\s["']|\[[a-z0-9_.@-]{1,32}[ \t]+)["']?key["']?[ \t]*[:=][ \t]*["']?([0-9a-f]{32})`)
)

func signedPairCandidate(c candidate) (int, int) {
	if c.start > 0 && strings.IndexByte(" \t\r\n:=\"'`({[,", c.text[c.start-1]) < 0 {
		return 0, 0
	}
	return c.keep(logValueEnd(c))
}

func logValueEnd(c candidate) bool {
	if c.end < len(c.text) && strings.IndexByte("&#|", c.text[c.end]) >= 0 {
		return true
	}
	return tokenBoundary(c)
}

func hexField(c candidate) (int, int) {
	return c.keep(logValueEnd(c) && diverseHex(c.value()))
}

func diverseHex(v string) bool {
	return bits.OnesCount32(hexSymbols(v)) >= 12
}

func businessHex(v string) bool {
	symbols := hexSymbols(v)
	return symbols&0x3ff != 0 && symbols>>10 != 0 && bits.OnesCount32(symbols) >= 8
}

func hexSymbols(v string) uint32 {
	if len(v) != 32 {
		return 0
	}
	// Don't mistake a low-diversity sentinel, number or counter for a key.
	var seen uint32
	for i := range len(v) {
		b := v[i]
		if decimal(b) {
			seen |= 1 << (b - '0')
		} else if b|32 >= 'a' && b|32 <= 'f' {
			seen |= 1 << ((b | 32) - 'a' + 10)
		} else {
			return 0
		}
	}
	return seen
}

func (s *scanner) logKey(r *ruleScan, key string) {
	if !s.indexed && strings.EqualFold(key, "key") && diverseHex(r.text) {
		s.record(r, "API_KEY", 0, len(r.text))
	}
	if len(r.text) < 36 || r.flags&flagSeparator == 0 || r.flags&flagDigit == 0 {
		return
	}
	if r.hinted(&keyHint) || r.flags&flagUnicode != 0 && strings.Contains(r.text, "K") {
		s.apply(r, "API_KEY", opaqueKey, hexField)
	}
}

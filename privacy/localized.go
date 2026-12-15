package privacy

import (
	"regexp"
	"strings"
)

// Use literal searches for the common no-label case. Match the suffix only
// at a proven label, keeping byte offsets in the original UTF-8 string.
var localPasswordSuffix = regexp.MustCompile(`\A[ \t　]*(?:(?:是|为|為|は|는)[ \t　]*[：:=]?|[：:=])[ \t　]*(?:"([^"\r\n]+)"|'([^'\r\n]+)'|“([^“”\r\n]+)”|「([^「」\r\n]+)」|([^\s　"'“「,;，。；、：！？<>]{8,}))`)

func (s *scanner) localPasswords(r *ruleScan) {
	// Bound overlapping bare values (e.g. repeated labels without spaces).
	// Do not skip nested labels: the outer value may fail its evidence check.
	budget := 4*len(r.text) + 4096
	for _, label := range localPasswordLabels {
		for offset := 0; offset < len(r.text) && s.err == nil; {
			i := strings.Index(r.text[offset:], label)
			if i < 0 {
				break
			}
			offset += i + len(label)
			// Existing assignment rules handle Chinese 密码: and 密码=.
			if label == "密码" {
				tail := strings.TrimLeft(r.text[offset:], " \t")
				if len(tail) > 0 && (tail[0] == ':' || tail[0] == '=') {
					continue
				}
			}
			pair := localPasswordSuffix.FindStringSubmatchIndex(r.text[offset:])
			if pair == nil {
				continue
			}
			budget -= pair[1]
			if budget < 0 {
				s.err = Limit
				return
			}
			s.recordPair(r, "SECRET", pair, offset, localizedPasswordCandidate)
		}
	}
}

// Require both a specific password context and a mixed value. Avoid
// matching lengths, dates, environment references or ordinary words.
func alphanumericPassword(v string) bool {
	if len(v) < 8 || len(v) > 128 {
		return false
	}
	letters, digits := 0, 0
	for i := range len(v) {
		switch ch := v[i]; {
		case ch >= '0' && ch <= '9':
			digits++
		case ch|32 >= 'a' && ch|32 <= 'z':
			letters++
		default:
			return false
		}
	}
	return letters >= 3 && digits >= 4
}

func localizedPasswordCandidate(c candidate) (int, int) {
	if c.end == c.fullEnd {
		if strings.Contains(c.value(), "://") {
			return 0, 0
		}
		if alphanumericPassword(c.value()) {
			return c.start, c.end
		}
		return looksLikePassword(c)
	}
	v := c.value()
	// A quoted password requirement such as “至少8位” is not a credential.
	return c.keep(len(v) >= 6 && hasDigits(v, 1) && strings.ContainsAny(v, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ!@#$%^&*_+"))
}

// Shared by explicit postal fields and contextual address candidates.
var streetAddress = regexp.MustCompile(`(?i)^(?:` +
	`[\p{Han}0-9]{2,48}(?:路|街|胡同|巷|道|弄|里|村|段)[0-9]{1,6}(?:号|號)[\p{Han}0-9A-Za-z -]*` +
	`|[0-9]{1,6}[a-z]? +[a-z0-9.' -]{1,64} +(?:street|st|road|rd|avenue|ave|lane|ln|boulevard|blvd|drive|dr|court|ct|way|parkway|pkwy|place|pl)\.?(?:[ ,]+[a-z0-9.#' -][a-z0-9.,#' -]*)?)$`)

// Only score new prose candidates. Existing field matches never depend on
// these cues. Require a complete value up to a line or record delimiter.
var addressLine = regexp.MustCompile(`(?i)(?:(?:\b(?:shipping |billing |home |postal |street )?address|地址|住址)[ \t]*[:：=][ \t]*|` +
	`(?:\bship to|\bdeliver to|寄到|送到)[ \t:：]*)([^\r\n;；。<>"|]{1,256})(?:[\r\n;；。<>"|]|$)`)
var addressDetail = regexp.MustCompile(`(?i)(?:\b(?:unit|suite|apt)\.? +[a-z0-9]|[市区區县縣].*[路街巷里]|[0-9][室楼樓幢])`)

func (s *scanner) postalAddresses(r *ruleScan) {
	text := r.text
	if !has(text, "地址", "住址", "寄到", "送到") {
		// Reuse the shared trigram index for address, ship to and deliver to.
		if !r.hinted(&addressHint) || !r.possible("address", "ship to", "deliver to") {
			return
		}
	}
	remaining := 4097 - s.count
	pairs := addressLine.FindAllStringSubmatchIndex(text, remaining)
	if len(pairs) >= remaining {
		s.err = Limit
		return
	}
	for _, pair := range pairs {
		a, b := pair[2], pair[3]
		v := strings.TrimRight(text[a:b], " \t")
		if !contextualValue("ADDRESS", v) {
			continue
		}
		label := text[pair[0]:a]
		why := formatEvidence
		if has(label, "地址", "住址") || strings.Contains(strings.ToLower(label), "address") {
			why |= labelEvidence
		} else {
			why |= deliveryEvidence
			if addressDetail.MatchString(v) {
				why |= unitEvidence
			}
		}
		s.assess(r.policy, text, "ADDRESS", "address_context", a, a+len(v), why)
		if s.err != nil {
			return
		}
	}
}

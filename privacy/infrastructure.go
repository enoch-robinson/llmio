package privacy

import (
	"net/netip"
	"strings"
)

// Preserve both decisions if the categories have independent actions,
// exceptions or tool permissions. Only identical default spans collapse.
func (s *scanner) mailbox(r *ruleScan, a, at, b int) {
	if r.versionReference(a, at, b) {
		return
	}
	p := r.policy
	s.hit(p, r.text, "EMAIL", a, b)
	if p.Infrastructure && p.Personal && len(p.Tools) == 0 && len(p.fields) == 0 && len(p.Allow) == 0 &&
		p.Actions["EMAIL"].Action == "" && p.Actions["INFRA"].Action == "" {
		if r.mailboxes == nil {
			r.mailboxes = make(map[[2]int]bool)
		}
		r.mailboxes[[2]int{a, b}] = true
	}
}

func (s *scanner) infrastructure(r *ruleScan) {
	text := r.text
	// Parse IPv6 before IPv4 so a mapped address is one span.
	var mapped map[int]bool
	if strings.Count(text, ":") >= 2 {
		for i := 0; i < len(text) && s.err == nil; {
			if !ipByte(text[i]) {
				i++
				continue
			}
			a := i
			for i < len(text) && ipByte(text[i]) {
				i++
			}
			if i < len(text) && (asciiLetter(text[i]) || text[i] == '_') {
				continue
			}
			if a > 0 && (asciiLetter(text[a-1]) || text[a-1] == '_') {
				// Allow a label delimiter ("ip:2001:db8::1"), but not an
				// identifier joined directly to the address.
				if text[a] != ':' {
					continue
				}
				a++
			}
			token := strings.TrimSuffix(text[a:i], ".")
			// Bare :: is also a common namespace separator in source.
			if token == "::" && !(a > 0 && text[a-1] == '[' && i < len(text) && text[i] == ']') {
				continue
			}
			if len(token) < 2 || len(token) > 45 || strings.Count(token, ":") < 2 {
				continue
			}
			addr, err := netip.ParseAddr(token)
			if err != nil || !addr.Is6() {
				continue
			}
			if dot := strings.IndexByte(token, '.'); dot >= 0 {
				if mapped == nil {
					mapped = make(map[int]bool)
				}
				mapped[a+strings.LastIndexByte(token[:dot], ':')+1] = true
			}
			s.hit(r.policy, text, "INFRA", a, a+len(token))
		}
	}
	s.apply(r, "INFRA", infra, func(c candidate) (int, int) {
		if c.start != c.fullStart {
			return c.start, c.end
		}
		if i := strings.IndexByte(c.value(), '@'); i >= 0 {
			return c.keep(!r.mailboxes[[2]int{c.start, c.end}] && !r.versionReference(c.start, c.start+i, c.end))
		}
		addr, err := netip.ParseAddr(c.value())
		return c.keep(err == nil && addr.Is4() && !mapped[c.start])
	})
}

func ipByte(c byte) bool {
	lower := c | 32
	return c == ':' || c == '.' || decimal(c) || lower >= 'a' && lower <= 'f'
}

package privacy

import "strings"

// An explicit business field provides stronger context than a generic
// "key" label. Require a full 128-bit hex value and exclude counters and
// low-diversity sentinels. Never classify a bare digest by its shape alone.
func (p *compiled) hexField(name string) bool {
	if len(name) == 0 || len(name) > 48 {
		return false
	}
	if p.hexFields[name] {
		return true
	}
	// Only ASCII identifiers can be configured. In particular do not fold
	// Unicode lookalikes into a configured name.
	var lower [48]byte
	for i := range len(name) {
		c := name[i]
		if c >= 128 {
			return false
		}
		if c >= 'A' && c <= 'Z' {
			c += 32
		}
		lower[i] = c
	}
	return p.hexFields[string(lower[:len(name)])]
}

// Read the whole assignment name, including paired quotes, before matching.
// A suffix of a dotted key, larger identifier or query value is not a field.
func assignmentField(text string, sep int) string {
	end := sep
	for end > 0 && (text[end-1] == ' ' || text[end-1] == '\t') {
		end--
	}
	var quote byte
	if end > 0 && (text[end-1] == '"' || text[end-1] == '\'') {
		quote = text[end-1]
		end--
	}
	start := end
	for start > 0 && end-start <= 48 {
		b := text[start-1]
		if !asciiLetter(b) && !decimal(b) && b != '-' && b != '_' {
			break
		}
		start--
	}
	boundary := start
	if quote != 0 {
		if start == 0 || text[start-1] != quote {
			return ""
		}
		boundary--
	}
	if boundary > 0 && strings.IndexByte(" \t\r\n?&|{[(,;", text[boundary-1]) < 0 {
		return ""
	}
	return text[start:end]
}

func (s *scanner) hexCredentials(r *ruleScan, key string) {
	text := r.text
	if len(text) < 32 || r.flags&flagDigit == 0 {
		return
	}
	if len(text) == 32 {
		if r.policy.hexField(key) && businessHex(text) {
			s.record(r, "SECRET", 0, 32)
		}
		return
	}
	if r.flags&flagSeparator == 0 {
		return
	}
	// Two byte searches keep the common sparse case vectorized. Each pass
	// advances past the separator, even on malformed input.
	for _, sep := range [2]byte{'=', ':'} {
		for pos := 1; pos+32 < len(text) && s.err == nil; {
			offset := strings.IndexByte(text[pos:], sep)
			if offset < 0 {
				break
			}
			at := pos + offset
			pos = at + 1
			start := pos
			for start < len(text) && (text[start] == ' ' || text[start] == '\t') {
				start++
			}
			if start < len(text) && (text[start] == '"' || text[start] == '\'') {
				start++
			}
			end := start + 32
			if end > len(text) {
				break
			}
			if logValueEnd(candidate{text: text, end: end}) && businessHex(text[start:end]) && r.policy.hexField(assignmentField(text, at)) {
				s.record(r, "SECRET", start, end)
			}
		}
	}
}

// When every digit belongs to a short run within an isolated hex assignment,
// none can form a grouped number, date, or a standalone tax identifier.
// A leading pair of letters + two digits could be an IBAN. Numeric prefixes,
// uncertain boundaries, and any other digits must keep the full scan.
// This is independent of policy matches: a masked value may still block.
func onlyHexAssignments(text string) bool {
	for i := 0; i < len(text); i++ {
		if !decimal(text[i]) {
			continue
		}
		start := i
		for start > 0 && i-start < 32 && text[start-1]|32 >= 'a' && text[start-1]|32 <= 'f' {
			start--
		}
		if start == 0 || strings.IndexByte("=:\"'", text[start-1]) < 0 || start+32 > len(text) {
			return false
		}
		value := text[start : start+32]
		if i-start == 2 && decimal(value[3]) || !logValueEnd(candidate{text: text, end: start + 32}) {
			return false
		}
		run := 0
		for j := range len(value) {
			b := value[j]
			if decimal(b) {
				run++
				if run >= 8 {
					return false
				}
			} else if b|32 >= 'a' && b|32 <= 'f' {
				run = 0
			} else {
				return false
			}
		}
		i = start + 31
	}
	return true
}

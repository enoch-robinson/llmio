package privacy

import (
	"bytes"
	"context"
	"encoding/binary"
	"strings"
	"unicode/utf8"

	"github.com/tidwall/gjson"
)

// Common JSON text requests do not need a DOM or a second parse of each
// enclosing object. This indexer admits only a deliberately small grammar.
// Unusual fields, escaped input, nested tool payloads and media go through
// the full protocol walker before any policy decision is made.
type span struct {
	flags      uint16
	start, end int
	key        string
}
type plain struct {
	flags  uint16
	b      []byte
	at     int
	fields [64]span
	n      int
}

func (d *plain) peek() byte {
	for d.at < len(d.b) {
		c := d.b[d.at]
		switch c {
		case ' ', '\n', '\r', '\t':
			d.at++
		default:
			return c
		}
	}
	return 0
}
func (d *plain) quoted() (string, bool) {
	d.at++
	n := bytes.IndexByte(d.b[d.at:], '"')
	if n < 0 {
		return "", false
	}
	b := d.b[d.at : d.at+n]
	d.at += n + 1
	if bytes.IndexByte(b, '\\') >= 0 {
		return "", false
	}
	text := view(b)
	var flags uint16
	for len(b) >= 8 {
		flags |= pairClasses[binary.LittleEndian.Uint16(b)] | pairClasses[binary.LittleEndian.Uint16(b[2:])] |
			pairClasses[binary.LittleEndian.Uint16(b[4:])] | pairClasses[binary.LittleEndian.Uint16(b[6:])]
		b = b[8:]
	}
	for len(b) >= 2 {
		flags |= pairClasses[binary.LittleEndian.Uint16(b)]
		b = b[2:]
	}
	if len(b) == 1 {
		flags |= classes[b[0]]
	}
	if flags&flagControl != 0 {
		return "", false
	}
	d.flags = flags
	return text, true
}
func (d *plain) value(name string, depth int) bool {
	if depth > 8 {
		return false
	}
	switch c := d.peek(); c {
	case '"':
		start := d.at + 1
		text, ok := d.quoted()
		if !ok || d.n == len(d.fields) || dataURI(text) {
			return false
		}
		if name == "content" || name == "input" {
			t := strings.TrimSpace(text)
			if len(t) > 0 && (t[0] == '{' || t[0] == '[') {
				return false
			}
		}
		d.fields[d.n] = span{d.flags, start, d.at - 1, name}
		d.n++
		return true
	case '{':
		d.at++
		var keys [12]string
		if d.peek() == '}' {
			d.at++
			return true
		}
		for n := 0; n < len(keys); n++ {
			if d.peek() != '"' {
				return false
			}
			key, ok := d.quoted()
			if !ok || d.peek() != ':' {
				return false
			}
			for i := 0; i < n; i++ {
				if keys[i] == key {
					return false
				}
			}
			keys[n] = key
			d.at++
			switch key {
			case "model", "role", "messages", "content", "system", "stream", "stream_options", "include_usage", "input", "instructions", "temperature", "max_tokens", "max_completion_tokens", "top_p":
			default:
				return false
			}
			if !d.value(key, depth+1) {
				return false
			}
			switch d.peek() {
			case '}':
				d.at++
				return true
			case ',':
				d.at++
			default:
				return false
			}
		}
	case '[':
		if name != "messages" {
			return false
		}
		d.at++
		if d.peek() == ']' {
			d.at++
			return true
		}
		for {
			if d.peek() != '{' || !d.value("", depth+1) {
				return false
			}
			switch d.peek() {
			case ']':
				d.at++
				return true
			case ',':
				d.at++
			default:
				return false
			}
		}
	default:
		start := d.at
		for d.at < len(d.b) && d.b[d.at] > ' ' && d.b[d.at] != ',' && d.b[d.at] != '}' && d.b[d.at] != ']' {
			d.at++
		}
		b := d.b[start:d.at]
		if len(b) == 0 || len(b) > 7 || !gjson.ValidBytes(b) {
			return false
		}
		return true
	}
	return false
}
func (p *Plan) simple(ctx context.Context, raw []byte, prepared *Body) ([]byte, bool, error) {
	if p.scoped || len(raw) > maxBody || !utf8.Valid(raw) {
		return nil, false, nil
	}
	for _, pol := range p.policies {
		if len(pol.rules) > 0 || pol.NER == "required" || pol.NER == "optional" {
			return nil, false, nil
		}
	}
	d := plain{b: raw}
	if d.peek() != '{' || !d.value("", 0) || d.peek() != 0 || d.at != len(raw) {
		return nil, false, nil
	}
	s := scanner{ctx: ctx, plan: p}
	var edits []patch
	for _, f := range d.fields[:d.n] {
		text := view(raw[f.start:f.end])
		s.flags, s.indexed = f.flags, true
		if err := s.detect(text, f.key); err != nil {
			return nil, true, err
		}
		if len(s.hits) == 0 {
			continue
		}
		if f.key == "model" || f.key == "role" {
			s.auditPath = "/" + f.key
			return nil, true, s.reject("immutable")
		}
		matches := merged(s.hits)
		if len(edits) == 0 && len(matches) > 32 {
			edits = make([]patch, 0, len(matches))
		}
		for _, m := range matches {
			tag, err := s.tag(m, text[m.start:m.end])
			if err != nil {
				return nil, true, err
			}
			// Patches are immutable, including across GetBody retries.
			var value []byte
			if n := len(edits); n != 0 && string(edits[n-1].value) == tag {
				value = edits[n-1].value
			} else {
				value = []byte(tag)
			}
			edits = append(edits, patch{f.start + m.start, f.start + m.end, value})
		}
		s.hits = nil
	}
	if len(edits) == 0 {
		return raw, true, nil
	}
	if len(raw)*len(p.known) > 256<<20 {
		return nil, true, Limit
	}
	// Values found by context can occur before the finding as well.
	// Original patches are ordered and disjoint. Each value visits its
	// occurrences left to right; the cursor never has to move backwards.
	original := len(edits)
	first := 0
	for _, f := range d.fields[:d.n] {
		text := view(raw[f.start:f.end])
		for first < original && edits[first].end <= f.start {
			first++
		}
		extra := len(edits)
		for v, tag := range p.known {
			cursor := first
			previous := edits[extra:]
			var replacement []byte
			for off := 0; off < len(text); {
				j := indexKnown(text[off:], v)
				if j < 0 {
					break
				}
				j += off
				off = j + len(v)
				if f.key == "model" || f.key == "role" {
					s.auditPath = "/" + f.key
					return nil, true, s.reject("immutable")
				}
				start := f.start + j
				for cursor < original && edits[cursor].end <= start {
					cursor++
				}
				if cursor < original && edits[cursor].start <= start && start+len(v) <= edits[cursor].end {
					continue
				}
				// Earlier values may have added overlapping spans in this field.
				if !covered(previous, start, start+len(v)) {
					if len(edits) >= 4096 {
						return nil, true, Limit
					}
					if replacement == nil {
						replacement = []byte(tag)
					}
					edits = append(edits, patch{start, start + len(v), replacement})
					p.Masked++
				}
			}
		}
	}
	if err := sortPatches(edits); err != nil {
		return nil, true, err
	}
	if prepared != nil && p.Route == "" && gjson.Get(view(raw), "model").Type == gjson.String {
		prepared.edits = edits
		return raw, true, nil
	}
	b, err := apply(raw, edits)
	return b, true, err
}
func covered(edits []patch, a, b int) bool {
	for _, e := range edits {
		if e.start <= a && b <= e.end {
			return true
		}
	}
	return false
}

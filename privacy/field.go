package privacy

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"

	"github.com/tidwall/gjson"
)

// FieldException binds one complete decoded string to a canonical JSON
// Pointer. ID is stable across editing and reordering of a redacted draft.
type FieldException struct {
	ID    string `json:"id"`
	Kind  string `json:"kind"`
	Path  string `json:"path"`
	Value string `json:"value"`
}
type fieldMatch struct{ path, kind, value string }

func immutableField(key string) bool {
	switch key {
	case "model", "id", "call_id", "name", "type", "role", "tool_call_id", "tool_use_id",
		"enum", "required", "signature", "thoughtSignature", "thought_signature", "finish_reason":
		return true
	}
	return false
}

func validPointer(path string) bool {
	if !strings.HasPrefix(path, "/") || len(path) > 1024 || strings.ContainsAny(path, "*\r\n\x00") {
		return false
	}
	for i := 0; i < len(path); i++ {
		if path[i] == '~' {
			i++
			if i == len(path) || path[i] != '0' && path[i] != '1' {
				return false
			}
		}
	}
	return true
}

func (c *compiled) compileFields() error {
	if len(c.FieldAllow) == 0 {
		return nil
	}
	ids := map[string]bool{}
	c.fields = make(map[fieldMatch]bool, len(c.FieldAllow))
	for _, x := range c.FieldAllow {
		key := fieldMatch{x.Path, x.Kind, x.Value}
		if !identifier.MatchString(x.ID) || ids[x.ID] || !identifier.MatchString(x.Kind) || !validPointer(x.Path) || x.Value == "" || len(x.Value) > 4096 || x.Value == "••••" || c.fields[key] {
			return errors.New("invalid or duplicate field exception")
		}
		ids[x.ID] = true
		c.fields[key] = true
	}
	return nil
}

func pointerChild(parent, key string) string {
	if parent == "#" || len(parent)+len(key)+1 > 1024 {
		return "#"
	}
	return parent + "/" + pointerToken(key)
}

func pointerToken(key string) string {
	return strings.ReplaceAll(strings.ReplaceAll(key, "~", "~0"), "/", "~1")
}

func (s *scanner) enterPath(key string, index bool) (string, string) {
	auditParent := s.auditPath
	if s.stage != displayScan && (!s.knownOnly || s.plan.preview != nil) {
		s.auditPath = auditChild(auditParent, key, index)
	}
	parent := s.path
	if s.plan.scoped && s.stage != displayScan {
		s.path = pointerChild(parent, key)
	}
	return parent, auditParent
}

func (s *scanner) child(key string, v gjson.Result, name string, index, sealed bool, nested, depth int, edits *[]patch) error {
	parent, auditParent := s.enterPath(key, index)
	err := s.walk(v, name, sealed, nested, depth, edits)
	s.path, s.auditPath = parent, auditParent
	return err
}

// A hit spanning two adjacent blocks can never use one block's exception.
type textField struct{ start, end, index int }

func (s *scanner) exactPath(start, end int) string {
	if !s.plan.scoped || s.stage == displayScan || start == end {
		return ""
	}
	start += s.segmentStart
	end += s.segmentStart
	if len(s.blocks) > 0 {
		for _, b := range s.blocks {
			if b.start == start && b.end == end {
				return pointerChild(s.path, strconv.Itoa(b.index)) + "/text"
			}
			if b.start > start {
				break
			}
		}
		return ""
	}
	if start == 0 && end == s.scalarBytes {
		return s.path
	}
	return ""
}

func (s *scanner) exempt(c *compiled, m match, value string) bool {
	// Global allowances take precedence. Only a field exception protects
	// copies elsewhere, without granting restoration for this occurrence.
	if !slices.Contains(c.Allow[m.kind], value) {
		if len(c.fields) == 0 || !c.fields[fieldMatch{s.exactPath(m.start, m.end), m.kind, value}] {
			return false
		}
		if c.Mode == "enforce" {
			s.plan.rememberScopedLiteral(value, m.kind, m.focused)
		}
	}
	if s.plan.preview != nil {
		s.plan.preview.record(c, m.kind, "exempt")
	}
	return true
}

type copyRule struct {
	tag, alias string
	scope      copyScope
}

type copyScope uint8

const (
	copyDerived copyScope = iota
	copyFocused
	copyExpanded
)

// A single expanded mask wins, irrespective of policy order or where a copy was found.
func (r *copyRule) include(focused bool) {
	if !focused {
		r.scope = copyExpanded
	} else if r.scope == copyDerived {
		r.scope = copyFocused
	}
}

type copyIndex struct {
	copies   map[string]copyRule
	shortest int
	suffix   string
}

// During propagation the dictionary can grow when overlapping spans merge.
// Any match needs both enough bytes and the suffix shared by every literal.
func (d *copyIndex) setCopy(owned string, rule copyRule) {
	if d.copies == nil {
		d.copies = make(map[string]copyRule)
		d.shortest = len(owned)
		d.suffix = owned[max(0, len(owned)-4):]
	} else {
		d.shortest = min(d.shortest, len(owned))
		for !strings.HasSuffix(owned, d.suffix) {
			d.suffix = d.suffix[1:]
		}
	}
	d.copies[owned] = rule
}

func (d *copyIndex) excludes(text string) bool {
	return len(text) < d.shortest || !strings.Contains(text, d.suffix)
}

func (p *Plan) rememberScopedLiteral(value, kind string, focused bool) {
	prev := p.copies[value]
	rule := prev
	if rule.alias != "" {
		kind = mergeKind(rule.alias, kind)
	}
	rule.alias = kind
	rule.include(focused)
	if rule != prev {
		p.setCopy(strings.Clone(value), rule)
	}
}

func (s *scanner) exemptKnown(v, kind, alias string, start, end int) bool {
	if s.stage == displayScan || alias != kind || kind == "MIXED" {
		return false
	}
	key := fieldMatch{s.exactPath(start, end), kind, v}
	for _, c := range s.plan.policies {
		if c.Mode == "enforce" && !c.fields[key] {
			return false
		}
	}
	return true
}

// PreviewDocument runs the input decision, including reroutes, then builds
// a separate non-reversible view even for fields permitted in cleartext.
func (p *Plan) PreviewDocument(ctx context.Context, raw []byte) ([]byte, error) {
	p.preview = new(previewTrace)
	out, err := p.Inspect(ctx, raw)
	if err != nil {
		return nil, err
	}
	if p.Route != "" {
		if err = p.Include(ctx, p.Route, raw, &out); err != nil {
			return nil, err
		}
	}
	// A skipped field cannot be safely displayed. Preserve the forwarding
	// decision without exposing the sample or misreporting a projection failure.
	if len(p.Issues) > 0 {
		return nil, nil
	}
	safe, err := p.Projection(ctx, raw)
	if err == Opaque {
		// A stricter logging projection must not turn a pass into a rejection.
		p.Store = false
		return nil, nil
	}
	return safe, err
}

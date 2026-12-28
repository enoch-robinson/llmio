package privacy

import (
	"context"
	"slices"
	"strings"
)

type PreviewDecision struct {
	Kind    string          `json:"kind"`
	Action  string          `json:"action"`
	Sources []PreviewSource `json:"sources,omitempty"`
}

type PreviewSource struct {
	Policy string `json:"policy"`
	Action string `json:"action"`
}

// PreviewChange groups actual outbound replacements, not detector hits.
// Path is a sanitized protocol path, never an input JSON pointer.
type PreviewChange struct {
	Path   string `json:"path"`
	Kind   string `json:"kind"`
	Origin string `json:"origin"`
	Count  int    `json:"count"`
}

type previewTrace struct {
	decisions map[string]map[PreviewSource]bool
	changes   []PreviewChange
	omitted   int
}

// PreviewDocument evaluates the same policies as forwarding. Only the
// decision and the sanitized locations of changes leave the plan.
func (p *Plan) PreviewDocument(ctx context.Context, raw []byte) error {
	p.preview = new(previewTrace)
	out, err := p.Inspect(ctx, raw)
	if err != nil || p.Route == "" {
		return err
	}
	return p.Include(ctx, p.Route, raw, &out)
}

func (t *previewTrace) change(path, kind, origin string) {
	if path == "" {
		path = "/"
	}
	for i, row := range t.changes {
		if row.Path == path && row.Kind == kind && row.Origin == origin {
			t.changes[i].Count++
			return
		}
	}
	if len(t.changes) == 32 {
		t.omitted++
		return
	}
	t.changes = append(t.changes, PreviewChange{path, kind, origin, 1})
}

// PreviewChanges returns up to 32 groups and the number of replacements
// not represented in them. Ordinary forwarding does not collect a trace.
func (p *Plan) PreviewChanges() ([]PreviewChange, int) {
	if p.preview == nil {
		return nil, 0
	}
	return slices.Clone(p.preview.changes), p.preview.omitted
}

func (t *previewTrace) record(p *compiled, kind, action string) {
	if t.decisions == nil {
		t.decisions = make(map[string]map[PreviewSource]bool)
	}
	if t.decisions[kind] == nil {
		t.decisions[kind] = make(map[PreviewSource]bool)
	}
	t.decisions[kind][PreviewSource{p.Name, action}] = true
}

// PreviewDecisions folds overlapping policies in stable order. A field
// exception can coexist with masked occurrences of the same category.
func (p *Plan) PreviewDecisions() []PreviewDecision {
	var rows []PreviewDecision
	if p.preview == nil {
		return nil
	}
	for kind, sources := range p.preview.decisions {
		row := PreviewDecision{Kind: kind}
		exempt := false
		for _, action := range []string{"exempt", "observe", "warn", "trusted_only", "mask", "block"} {
			for _, policy := range p.policies {
				source := PreviewSource{policy.Name, action}
				if sources[source] {
					row.Sources = append(row.Sources, source)
					row.Action = action
					exempt = exempt || action == "exempt"
				}
			}
		}
		if exempt && row.Action == "mask" {
			row.Action = "mixed"
		}
		rows = append(rows, row)
	}
	slices.SortFunc(rows, func(a, b PreviewDecision) int { return strings.Compare(a.Kind, b.Kind) })
	return rows
}

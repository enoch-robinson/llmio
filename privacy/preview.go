package privacy

import (
	"slices"
	"strings"
)

// PreviewDecision is a per-category policy summary, not a copy of the
// outgoing payload. In particular the display projection masks more data.
type PreviewDecision struct {
	Kind    string          `json:"kind"`
	Action  string          `json:"action"`
	Sources []PreviewSource `json:"sources,omitempty"`
}

type PreviewSource struct {
	Policy string `json:"policy"`
	Action string `json:"action"`
}

type previewTrace map[string]map[PreviewSource]bool

func (t previewTrace) record(p *compiled, kind, action string) {
	if t[kind] == nil {
		t[kind] = make(map[PreviewSource]bool)
	}
	if action != "display_only" {
		t[kind][PreviewSource{p.Name, action}] = true
	}
}

// PreviewDecisions folds overlapping policies in stable order. A field
// exception can coexist with masked occurrences of the same category.
func (p *Plan) PreviewDecisions() []PreviewDecision {
	var rows []PreviewDecision
	for kind, sources := range p.preview {
		row := PreviewDecision{Kind: kind, Action: "display_only"}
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

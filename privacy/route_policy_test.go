package privacy

import (
	"slices"
	"testing"
)

func TestPrivacyRouteIntersection(t *testing.T) {
	base := policy()
	base.Retention = "sanitized"
	base.Tools = []Permission{{Tool: "deliver", Path: "/address", Kind: "EMAIL"}}
	base.Associations = []uint{11, 12, 21}
	edge := Policy{
		Name: "edge", Mode: "enforce", Bind: Binding{Keys: []uint{7}, Models: []string{"m"}, Providers: []uint{1}},
		Domains: []string{"trusted"}, NoRestore: true, Retention: "metadata",
	}
	link := Policy{Name: "line", Mode: "enforce", Bind: Binding{Associations: []uint{11}}, Personal: true, Retention: "sanitized",
		Actions: map[string]Action{"EMAIL": {Action: "warn"}}}
	engine := engineFor(t, base, edge, link)
	edge.Bind.Providers[0] = 2
	link.Bind.Associations[0] = 12
	for _, tc := range []struct {
		key, provider, id uint
		model             string
		names             []string
	}{
		{7, 1, 11, "m", []string{"test", "edge", "line"}},
		{7, 1, 12, "m", []string{"test", "edge"}},
		{7, 2, 21, "m", []string{"test"}},
		{8, 1, 11, "m", []string{"test", "line"}},
		{7, 1, 11, "other", []string{"test", "line"}},
	} {
		p := engine.MatchRequest(tc.key, tc.model)
		selected := p.ForRoute(tc.provider, tc.id)
		edgeApplies := slices.Contains(tc.names, "edge")
		if !slices.Equal(selected.Sources(), tc.names) || p.PermitsCandidate("", tc.provider, tc.id) == edgeApplies || !p.PermitsCandidate("trusted", tc.provider, tc.id) || selected.Permits("trusted", 22) {
			t.Fatalf("scope or destination constraints lost: %+v", tc)
		}
		if selected.Store == edgeApplies || selected.RestoreText == edgeApplies || selected.AllowsTool("deliver", "/address", "EMAIL") != (len(tc.names) == 1) {
			t.Fatalf("privileges not intersected: %+v", tc)
		}
		inspect(t, selected, `{"text":"alice@example.net"}`)
		if selected.Masked != 1 {
			t.Errorf("weaker action removed baseline mask: %+v", tc)
		}
	}
}

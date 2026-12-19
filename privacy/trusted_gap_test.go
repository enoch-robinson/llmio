package privacy

import "testing"

func TestTrustedGapConfig(t *testing.T) {
	c := Default()
	p := &c.Policies[0]
	if p.Mode != "off" || !p.Secrets || p.Personal || p.CredentialScope != "focused" || p.Retention != "metadata" {
		t.Fatal("unexpected default detectors")
	}
	for _, scope := range []string{"focused", "expanded", "", "invalid"} {
		p.CredentialScope = scope
		if _, err := Compile(c, 1); (err != nil) != (scope == "invalid") {
			t.Errorf("scope %q: %v", scope, err)
		}
	}
	p.CredentialScope = ""
	p.AllowUnchecked = []string{"image"}
	p.UncheckedDomains = []string{"bad.domain"}
	if _, err := Compile(c, 1); err == nil {
		t.Error("invalid unchecked domain accepted")
	}
}

func TestTrustedGapRouting(t *testing.T) {
	base := policy()
	base.Retention = "sanitized"
	base.AllowUnchecked = []string{"reference", "image"}
	base.UncheckedDomains = []string{"both", "base", "outside"}
	base.Domains = []string{"both", "base", "route"}
	route := base
	route.Name = "conditional"
	route.Bind.Providers = []uint{2}
	route.UncheckedDomains = []string{"both", "route", "outside"}
	e := engineFor(t, base, route)
	base.UncheckedDomains[0] = "edited"
	p := e.MatchRequest(1, "m")
	if !p.NeedsPreflight() {
		t.Error("missing baseline preflight")
	}
	inspect(t, p, `{"content":"hello"}`)
	if p.Restricted() || !p.Permits("route", 1) || !p.Store {
		t.Fatal("restricted clean text")
	}
	for _, raw := range []string{`{"image_url":"data:image/png;base64,opaque"}`, `{"previous_response_id":"abc"}`} {
		p = e.MatchRequest(1, "m")
		inspect(t, p, raw)
		if !p.Partial || p.Store || !p.Restricted() || p.PermitsCandidate("route", 2, 1) || !p.PermitsCandidate("both", 2, 1) {
			t.Fatal("preflight did not restrict gap", raw)
		}
		q := p.ForRoute(2, 1)
		if q.Store || q.Permits("route", 1) {
			t.Fatal("lost preflight restrictions")
		}
		inspect(t, q, raw)
		if q.Store || !q.Permits("both", 1) || q.Permits("base", 1) || q.Permits("route", 1) || q.Permits("outside", 1) || !p.Permits("base", 1) {
			t.Fatal("incorrect route intersection")
		}
	}
	if _, err := e.Match(1, "m").Inspect(t.Context(), []byte(`{"file_id":"abc"}`)); err != Opaque {
		t.Fatal("unlisted gap allowed", err)
	}
}

func TestTrustedGapRecheckAndCount(t *testing.T) {
	rule := policy()
	rule.Retention = "sanitized"
	rule.AllowUnchecked = []string{"reference"}
	rule.UncheckedDomains = []string{"inside"}
	raw := `{"previous_response_id":"abc"}`
	e := engineFor(t, rule)
	p := e.Match(1, "m")
	inspect(t, p, raw)
	if p.Permits("", 0) || !p.Permits("inside", 0) || p.Store {
		t.Error("count endpoint restriction lost")
	}
	p = e.MatchRequest(1, "m")
	inspect(t, p, `{"content":"hello"}`)
	if _, err := p.Recheck(t.Context(), []byte(raw), "outside", 1, "m"); err != Unavailable || p.Store {
		t.Error("recheck gap escaped", err)
	}
	rule.Mode = "observe"
	p = engineFor(t, rule).Match(1, "m")
	inspect(t, p, raw)
	if p.NeedsPreflight() || p.Restricted() || !p.Permits("", 0) || p.Store {
		t.Fatal("observation changed routing or stored unchecked text")
	}
}

func TestTrustedGapReroute(t *testing.T) {
	src := policy()
	src.Bind.Models = []string{"m"}
	src.RouteTo = "target"
	src.AllowUnchecked = []string{"reference"}
	src.UncheckedDomains = []string{"src", "both"}
	dst := policy()
	dst.Name = "destination"
	dst.Bind.Models = []string{"target"}
	dst.AllowUnchecked = src.AllowUnchecked
	dst.UncheckedDomains = []string{"dst", "both"}
	p := engineFor(t, src, dst).MatchRequest(1, "m")
	raw := `{"content":"alice@example.org","previous_response_id":"abc"}`
	out := inspect(t, p, raw)
	if p.Route != "target" {
		t.Fatal("expected reroute")
	}
	if err := p.Include(t.Context(), p.Route, []byte(raw), &out); err != nil || p.Permits("src", 1) || p.Permits("dst", 1) || !p.Permits("both", 1) {
		t.Fatal("reroute lost policy intersection", err)
	}
}

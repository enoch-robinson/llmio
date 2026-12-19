package privacy

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/tidwall/gjson"
)

// Isolate the display-only rules for classification: the full projection
// also includes parsed hits, sometimes on the very same bytes.
func credentialDisplayHits(t testing.TB, p *Plan, text, key string) []match {
	t.Helper()
	s := p.displayScanner(t.Context())
	if err := s.displayRules(text, key); err != nil {
		t.Fatal(err)
	}
	return s.hits
}

func credentialProjection(t testing.TB, p *Plan, raw []byte) []byte {
	t.Helper()
	out, err := p.Projection(t.Context(), raw)
	if err != nil || !json.Valid(out) {
		t.Fatalf("projection: %v: %s", err, out)
	}
	return out
}

func checkCredentialDisplay(t *testing.T, p *Plan, text, value, kind string) {
	t.Helper()
	hits := merged(credentialDisplayHits(t, p, text, "content"))
	want := text
	if value == "" {
		if len(hits) != 0 {
			t.Errorf("unexpected display hits in %.100q: %v", text, hits)
		}
	} else {
		start := strings.Index(text, value)
		if start < 0 || len(hits) != 1 || hits[0].start != start || hits[0].end != start+len(value) || kind != "" && hits[0].kind != kind {
			t.Errorf("display hits for %q at %d: %v, want %s", value, start, hits, kind)
		}
		want = strings.Replace(text, value, "[REDACTED]", 1)
	}
	out := credentialProjection(t, p, contextPayload(t, text))
	if got := gjson.GetBytes(out, "content").Str; got != want {
		t.Errorf("display of %q: got %.140q, want %.140q", value, strings.TrimSpace(got), strings.TrimSpace(want))
	}
}

func checkCredentialRequestUnchanged(t *testing.T, p *Plan, raw []byte) {
	t.Helper()
	out, err := p.Inspect(t.Context(), raw)
	if err != nil || !bytes.Equal(out, raw) || len(p.Counts) != 0 || len(p.known) != 0 || p.Masked != 0 || p.trail != nil {
		t.Fatalf("unexpected request detection: %v %v", p.Counts, err)
	}
	checked, err := p.Recheck(t.Context(), out, "", 1, "m")
	if err != nil || !bytes.Equal(checked, raw) || len(p.Counts) != 0 {
		t.Fatalf("unexpected recheck detection: %v %v", p.Counts, err)
	}
}

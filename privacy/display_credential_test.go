package privacy

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/tidwall/gjson"
)

func merged(hits []match) []match {
	s := scanner{stage: displayScan, hits: hits}
	return s.takeSpans("")
}

// Isolate the display-only rules for classification: the full projection
// also includes parsed hits, sometimes on the very same bytes.
func credentialDisplayHits(t testing.TB, p *Plan, text, key string) []match {
	t.Helper()
	s := p.displayScanner(t.Context())
	requireNoError(t, s.displayRules(text, key))
	return s.hits
}

func projectJSON[T string | []byte](t testing.TB, p *Plan, raw T) []byte {
	t.Helper()
	out, err := p.Projection(t.Context(), []byte(raw))
	if err != nil || !json.Valid(out) {
		t.Fatalf("projection: %v: %s", err, out)
	}
	return out
}

func checkCredentialDisplay(t *testing.T, p *Plan, text, value, kind string) {
	t.Helper()
	hits := merged(credentialDisplayHits(t, p, text, "content"))
	checkDisplaySpan(t, p, hits, text, strings.Index(text, value), value, kind)
}

// Keep the source of hits explicit: some fixtures exercise display-only
// detectors, others require the full parsed and display projection.
func checkDisplaySpan(t *testing.T, p *Plan, hits []match, text string, start int, value, kind string) {
	t.Helper()
	want := text
	if value == "" {
		if len(hits) != 0 {
			t.Errorf("unexpected display hits in %.100q: %v", text, hits)
		}
	} else {
		if start < 0 || start > len(text) || !strings.HasPrefix(text[start:], value) {
			t.Fatalf("fixture missing %q at %d", value, start)
		}
		end := start + len(value)
		if len(hits) != 1 || hits[0].start != start || hits[0].end != end || kind != "" && hits[0].kind != kind {
			t.Errorf("display hits for %q at %d: %v, want %s", value, start, hits, kind)
		}
		want = text[:start] + "[REDACTED]" + text[end:]
	}
	out := projectJSON(t, p, contextPayload(t, text))
	if got := gjson.GetBytes(out, "content").Str; got != want {
		t.Errorf("display of %q: got %.140q, want %.140q", value, strings.TrimSpace(got), strings.TrimSpace(want))
	}
}

func checkCredentialRequestUnchanged(t *testing.T, p *Plan, raw []byte) {
	t.Helper()
	out, err := p.Inspect(t.Context(), raw)
	if err != nil || !bytes.Equal(out, raw) || len(p.Counts) != 0 || len(p.copies) != 0 || p.Masked != 0 || p.trail != nil {
		t.Fatalf("unexpected request detection: %v %v", p.Counts, err)
	}
	checked, err := p.Recheck(t.Context(), out, "", 1, "m")
	if err != nil || !bytes.Equal(checked, raw) || len(p.Counts) != 0 {
		t.Fatalf("unexpected recheck detection: %v %v", p.Counts, err)
	}
}

func checkDisplayOnlyCredential(t *testing.T, cfg Policy, before, value, after, kind string) {
	t.Helper()
	display := engineFor(t, cfg)
	cfg.Actions = map[string]Action{kind: {Action: "block"}}
	block := engineFor(t, cfg)
	for _, n := range []int{0, 4096, 4097} {
		text := strings.Repeat(" ", n) + before + value + after
		checkCredentialDisplay(t, display.Match(1, "m"), text, value, kind)
		checkCredentialRequestUnchanged(t, block.Match(1, "m"), contextPayload(t, text))
	}
}

func checkCredentialNegative(t *testing.T, e *Engine, text string) {
	t.Helper()
	raw := contextPayload(t, text)
	checkCredentialDisplay(t, e.Match(1, "m"), text, "", "")
	if out := inspect(t, e.Match(1, "m"), string(raw)); !bytes.Equal(out, raw) {
		t.Errorf("unexpected request change for %q", text)
	}
}

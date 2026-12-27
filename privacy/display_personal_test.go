package privacy

import (
	"bytes"
	"testing"

	"github.com/tidwall/gjson"
)

func checkUnchangedProjection(t *testing.T, e *Engine, text string) {
	t.Helper()
	raw := mustJSON(t, map[string]string{"content": text})
	if got := projectJSON(t, e.Match(1, "m"), raw); !bytes.Equal(got, raw) {
		t.Errorf("unexpected display change for %q", text)
	}
}

func personalDisplayHits(t *testing.T, p *Plan, text, key string) []match {
	t.Helper()
	s := p.displayScanner(t.Context())
	requireNoError(t, s.scanField(text, key))
	return merged(s.hits)
}

func checkPersonalSpan(t *testing.T, p *Plan, kind, before, value, after string) {
	t.Helper()
	text := before + value + after
	h := personalDisplayHits(t, p, text, "content")
	if len(h) != 1 || h[0].kind != kind || h[0].start != len(before) || h[0].end != len(before)+len(value) {
		t.Errorf("%s %q: incorrect display spans %+v", kind, value, h)
	}
	out := projectJSON(t, p, contextPayload(t, text))
	if gjson.GetBytes(out, "content").Str != before+"[REDACTED]"+after {
		t.Errorf("%s %q: incorrect projection %s", kind, value, out)
	}
}

func personalRequestUnchanged(t *testing.T, p *Plan, raw []byte) {
	t.Helper()
	if out := inspect(t, p, string(raw)); !bytes.Equal(out, raw) || len(p.Counts) != 0 || len(p.copies) != 0 || p.Masked != 0 {
		t.Fatalf("display-only evidence affected request: %s %v", out, p.Counts)
	}
}

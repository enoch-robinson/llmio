package privacy

import (
	"bytes"
	"encoding/json"
	"testing"

	"github.com/tidwall/gjson"
)

func personalProjection(t *testing.T, p *Plan, raw string) []byte {
	t.Helper()
	out, err := p.Projection(t.Context(), []byte(raw))
	if err != nil || !json.Valid(out) {
		t.Fatalf("projection: %v, %q", err, out)
	}
	return out
}

func personalDisplayHits(t *testing.T, p *Plan, text, key string) []match {
	t.Helper()
	s := p.displayScanner(t.Context())
	if err := s.scanField(text, key); err != nil {
		t.Fatal(err)
	}
	return merged(s.hits)
}

func checkPersonalSpan(t *testing.T, p *Plan, kind, before, value, after string) {
	t.Helper()
	text := before + value + after
	h := personalDisplayHits(t, p, text, "content")
	if len(h) != 1 || h[0].kind != kind || h[0].start != len(before) || h[0].end != len(before)+len(value) {
		t.Errorf("%s %q: incorrect display spans %+v", kind, value, h)
	}
	out := personalProjection(t, p, string(contextPayload(t, text)))
	if gjson.GetBytes(out, "content").Str != before+"[REDACTED]"+after {
		t.Errorf("%s %q: incorrect projection %s", kind, value, out)
	}
}

func personalRequestUnchanged(t *testing.T, p *Plan, raw []byte) {
	t.Helper()
	if out := inspect(t, p, string(raw)); !bytes.Equal(out, raw) || len(p.Counts) != 0 || len(p.known) != 0 || p.Masked != 0 {
		t.Fatalf("display-only evidence affected request: %s %v", out, p.Counts)
	}
}

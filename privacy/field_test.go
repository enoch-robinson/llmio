package privacy

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/tidwall/gjson"
)

func TestPrivacyFieldAllow(t *testing.T) {
	const email = "public@example.org"
	cfg := policy()
	cfg.Retention = "sanitized"
	cfg.FieldAllow = []FieldException{{"public", "EMAIL", "/messages/1/content", email}}
	e := engineFor(t, cfg)
	cfg.FieldAllow[0].Path = "/messages/0/content"
	raw := `{"model":"alias","messages":[{"content":"public@example.org"},{"content":"public\u0040example.org"}]}`
	p := e.Match(42, "alias")
	b := inspect(t, p, raw)
	if !strings.HasPrefix(gjson.GetBytes(b, "messages.0.content").Str, Prefix) || gjson.GetBytes(b, "messages.1.content").Str != email || p.Masked != 1 {
		t.Fatalf("field scope: %s", b)
	}
	safe, err := p.Projection(t.Context(), b)
	if err != nil || bytes.Contains(safe, []byte("public")) {
		t.Fatalf("projection: %v %s", err, safe)
	}
	converted, err := p.Recheck(t.Context(), []byte(`{"system":"public@example.org"}`), "", 1, "alias")
	if err != nil || bytes.Contains(converted, []byte(email)) {
		t.Fatalf("exception survived path change: %s %v", converted, err)
	}
	for _, s := range []string{`{"messages":[{},{"content":"to public@example.org"}]}`, `{"messages":[{},{"content":"other@example.org"}]}`, `{"messages":[{},{"content":[{"text":"public@example.org"}]}]}`} {
		if b := inspect(t, e.Match(1, "m"), s); !bytes.Contains(b, []byte(Prefix)) {
			t.Fatalf("partial match %s", b)
		}
	}
}

func TestPrivacyFieldAllowBoundaries(t *testing.T) {
	cfg := policy()
	cfg.FieldAllow = []FieldException{
		{"token", "SECRET", "/arguments/a~1b~0c/password", "not-a-formatted-secret"},
		{"email", "EMAIL", "/content/0/text", "public@example.org"},
	}
	e := engineFor(t, cfg)
	p := e.Match(1, "test")
	raw := `{"arguments":"{\"a/b~c\":{\"password\":\"not-a-formatted-secret\"}}","other":"not-a-formatted-secret"}`
	b := inspect(t, p, raw)
	if bytes.Count(b, []byte("not-a-formatted-secret")) != 1 || !strings.HasPrefix(gjson.GetBytes(b, "other").Str, Prefix) {
		t.Fatalf("nested escaped pointer: %s", b)
	}
	if b := inspect(t, e.Match(1, "m"), `{"content":[{"text":"public@"},{"text":"example.org"}]}`); bytes.Contains(b, []byte("public@")) {
		t.Fatalf("cross-block exemption %s", b)
	}
	if b := inspect(t, e.Match(1, "m"), `{"content":[{"text":"public@example.org"},{"text":" and more"}]}`); !bytes.Contains(b, []byte("public@")) {
		t.Fatalf("whole single block: %s", b)
	}
	other := policy()
	other.Name = "mandatory"
	other.Actions = map[string]Action{"EMAIL": {Action: "block"}}
	_, err := engineFor(t, cfg, other).Match(1, "m").Inspect(t.Context(), []byte(`{"content":[{"text":"public@example.org"}]}`))
	if err != Blocked {
		t.Fatalf("bypassed another policy: %v", err)
	}
	other.Actions = map[string]Action{"EMAIL": {Action: "trusted_only", Domains: []string{"local"}}}
	p = engineFor(t, cfg, other).Match(1, "m")
	inspect(t, p, `{"content":[{"text":"public@example.org"}]}`)
	if p.Permits("", 1) {
		t.Fatal("cancelled destination check")
	}
}

func TestPrivacyFieldAllowValidation(t *testing.T) {
	for _, path := range []string{"", "messages/1", "/messages/*/text", "/messages/~2", "/messages/~", strings.Repeat("/x", 513)} {
		c := Default()
		c.Policies[0].FieldAllow = []FieldException{{"id", "EMAIL", path, "demo@example.org"}}
		if _, err := Compile(c, 1); err == nil {
			t.Errorf("accepted %q", path)
		}
	}
	c := Default()
	c.Policies[0].FieldAllow = []FieldException{{"id", "EMAIL", "/note", "a@b.org"}, {"id", "EMAIL", "/other", "b@c.org"}}
	if _, err := Compile(c, 1); err == nil {
		t.Fatal("accepted duplicate id")
	}
}

func TestPrivacyFieldPreview(t *testing.T) {
	cfg := policy()
	cfg.FieldAllow = []FieldException{{"public", "EMAIL", "/messages/1/content", "public@example.org"}}
	p := engineFor(t, cfg).Match(42, "m")
	out, err := p.PreviewDocument(t.Context(), []byte(`{"messages":[{"content":"public@example.org"},{"content":"public@example.org"}]}`))
	if err != nil || p.Masked != 1 || !json.Valid(out) || bytes.Contains(out, []byte("public")) || bytes.Contains(out, []byte(Prefix)) {
		t.Fatalf("preview %s %v", out, err)
	}
}

func TestPrivacyFieldAllowAfterMarker(t *testing.T) {
	const public = "public@example.org"
	cfg := policy()
	cfg.FieldAllow = []FieldException{{"public", "EMAIL", "/content/1/text", public}}
	p := engineFor(t, cfg).Match(1, "m")
	raw := `{"content":[{"text":"other@example.org "},{"text":"public@example.org"},{"text":" public@example.org"}]}`
	b := inspect(t, p, raw)
	assert := func(b []byte) {
		t.Helper()
		if gjson.GetBytes(b, "content.1.text").Str != public || bytes.Count(b, []byte(public)) != 1 || bytes.Count(b, []byte(Prefix)) != 2 {
			t.Fatalf("wrong field after marker: %s", b)
		}
	}
	assert(b)
	checked, err := p.Recheck(t.Context(), b, "", 1, "m")
	if err != nil {
		t.Fatal(err)
	}
	assert(checked)
	// A new, non-exempt occurrence immediately following an existing label
	// must be checked at its absolute offset in the joined text.
	tag := strings.TrimSpace(gjson.GetBytes(b, "content.0.text").Str)
	extra := `{"content":[{"text":"public@example.org"},{"text":"` + tag + `"},{"text":"public@example.org"}]}`
	checked, err = p.Recheck(t.Context(), []byte(extra), "", 1, "m")
	if err != nil || bytes.Contains(checked, []byte(public)) || gjson.GetBytes(checked, "content.1.text").Str != tag {
		t.Fatalf("shape or scope changed: %s %v", checked, err)
	}
}

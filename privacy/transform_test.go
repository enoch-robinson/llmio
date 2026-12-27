package privacy

import (
	"bytes"
	"fmt"
	"strings"
	"testing"

	"github.com/tidwall/gjson"
)

func TestNestedRewriteAndRestoreBytes(t *testing.T) {
	cfg := policy()
	cfg.Tools = []Permission{{"send", "/password", "SECRET"}}
	e := mustCompile(t, Config{Policies: []Policy{cfg}, Audit: AuditSettings{Level: "original"}, RetentionDays: 7}, 1)
	p := e.Match(1, "m")
	const args = `  { "password" : "demo-987", "n":1.20e+3, "untouched":"\u0061" } `
	raw := fmt.Sprintf(`{ "copy":"demo-987", "arguments" : %q, "other":"\u0062" }`, args)
	out := inspect(t, p, raw)
	tag := gjson.GetBytes(out, "copy").Str
	if !strings.HasPrefix(tag, Prefix) || string(out) != strings.ReplaceAll(raw, "demo-987", tag) || p.Masked != 2 || p.Counts["SECRET"] != 1 {
		t.Fatalf("rewrite: %s, counts=%v masked=%d", out, p.Counts, p.Masked)
	}
	checked, err := p.Recheck(t.Context(), out, "", 1, "m")
	if err != nil || !bytes.Equal(checked, out) || len(p.trail.hits) != 1 || p.trail.hits[0].Path != "/arguments/password" {
		t.Fatalf("recheck: %v, audit=%+v", err, p.trail)
	}
	p.ReleaseInput()
	const response = `{ "output":[{"type":"function_call","name":"send", "arguments":%q}], "id":"\u0062" }`
	got, err := p.Restore(fmt.Appendf(nil, response, strings.ReplaceAll(args, "demo-987", tag)))
	if err != nil || string(got) != fmt.Sprintf(response, args) || p.Restored != 1 {
		t.Fatalf("restore: %v %s", err, got)
	}
	for _, invalid := range []string{`{"password":`, `[]`, `{"password":"a","pass\u0077ord":"b"}`} {
		if b, err := p.Restore(fmt.Appendf(nil, response, invalid)); err != BadResponse || b != nil {
			t.Fatalf("invalid arguments: %v %s", err, b)
		}
	}
}

func TestRestoreResponseEnvelope(t *testing.T) {
	mapped, _ := terminalPlan(t)
	for _, tc := range []struct {
		body                      string
		direct, http, withMapping error
	}{
		{` {"error":null,"status":"ok"} `, nil, nil, nil},
		{`{"er\u0072or":false}`, nil, BadResponse, BadResponse},
		{`{"status":"f\u0061iled"}`, nil, BadResponse, BadResponse},
		{`{"response":{"error":{}}}`, nil, nil, BadResponse},
		{`{"type":"error"}`, BadResponse, BadResponse, BadResponse},
		{`{"type":"response.failed"}`, BadResponse, BadResponse, BadResponse},
	} {
		for _, p := range []*Plan{new(Plan), mapped} {
			direct, http := tc.direct, tc.http
			if p.HasMapping() {
				direct, http = tc.withMapping, tc.withMapping
			}
			body := []byte(tc.body)
			if out, err := p.Restore(body); err != direct || err == nil && !bytes.Equal(out, body) {
				t.Errorf("Restore(%s) mapped=%t: %v, want %v", tc.body, p.HasMapping(), err, direct)
			}
			raw, out, err := p.RestoreResponse(bytes.NewReader(body))
			if err != http {
				t.Errorf("RestoreResponse(%s) mapped=%t: %v, want %v", tc.body, p.HasMapping(), err, http)
			} else if err != nil && (raw != nil || out != nil) {
				t.Errorf("rejected response returned bytes: %s", tc.body)
			} else if err == nil && (!bytes.Equal(raw, body) || !bytes.Equal(out, body)) {
				t.Errorf("passthrough changed bytes: %s", tc.body)
			}
		}
	}
}

func TestCopySnapshotAndBudget(t *testing.T) {
	cfg := policy()
	cfg.CredentialScope = "focused"
	p := engineFor(t, cfg).Match(1, "m")
	body := inspect(t, p, `{"password":"demo-987"}`)
	tag := gjson.GetBytes(body, "password").Str
	reset := p.SnapshotPreflight()
	raw := []byte(`{"content":"https://example.org/?password=demo%2D987","password":"attempt-only","copy":"attempt-only"}`)
	out, err := p.Recheck(t.Context(), raw, "", 1, "m")
	if err != nil || bytes.Count(out, []byte("[REDACTED]")) != 3 || p.values[tag].Kind != "MIXED" || len(p.values) != 1 {
		t.Fatalf("attempt: %v %s", err, out)
	}
	work := p.work
	reset()
	if work == 0 || p.work != work || p.HasMapping() || p.values[tag].Kind != "SECRET" || len(p.copies) != 1 {
		t.Fatal("reset lost work or retained attempt-specific grants")
	}
	out, err = p.Recheck(t.Context(), []byte(`{"copy":"attempt-only xdemo-987 demo-987"}`), "", 1, "m")
	if err != nil || string(out) != `{"copy":"attempt-only xdemo-987 [REDACTED]"}` {
		t.Fatalf("retry: %v %s", err, out)
	}
}

func TestNestedDepthAndJoinedAudit(t *testing.T) {
	e := mustCompile(t, Config{Policies: []Policy{policy()}, Audit: AuditSettings{Level: "details"}, RetentionDays: 7}, 1)
	p := e.Match(1, "m")
	inspect(t, p, `{"messages":[{"role":"user","content":[{"text":"前 demo@"},{"text":"example.org"}]}]}`)
	if p.trail == nil || len(p.trail.hits) != 1 {
		t.Fatal("missing cross-block finding")
	}
	hit := p.trail.hits[0]
	if hit.Path != "/messages/0/content/0/text…" || hit.Offset != len("前 ") || hit.Role != "user" {
		t.Fatal(hit)
	}
	raw := `{"password":"demo-987"}`
	for range 8 {
		raw = fmt.Sprintf(`{"arguments":%q}`, raw)
	}
	if out := inspect(t, e.Match(1, "m"), raw); bytes.Contains(out, []byte("demo-987")) {
		t.Fatal("missed deepest allowed value")
	}
	if out, err := e.Match(1, "m").Inspect(t.Context(), fmt.Appendf(nil, `{"arguments":%q}`, raw)); err != Invalid || out != nil {
		t.Fatalf("depth limit: %v", err)
	}
}

func BenchmarkNestedArguments(b *testing.B) {
	cfg := policy()
	cfg.Tools = []Permission{{"send", "/password", "SECRET"}}
	e := engineFor(b, cfg)
	args := `{"password":"demo-987","note":"` + strings.Repeat("plain text ", 6000) + `"}`
	raw := fmt.Appendf(nil, `{"arguments":%q,"copy":"demo-987"}`, args)
	b.Run("Inspect", func(b *testing.B) {
		for b.Loop() {
			p := e.Match(1, "m")
			out, err := p.Inspect(b.Context(), raw)
			if err != nil || p.Masked != 2 || bytes.Contains(out, []byte("demo-987")) {
				b.Fatal(err, p.Masked)
			}
		}
	})
	p := e.Match(1, "m")
	masked := inspect(b, p, string(raw))
	resp := fmt.Appendf(nil, `{"output":[{"type":"function_call","name":"send","arguments":%s}]}`, gjson.GetBytes(masked, "arguments").Raw)
	b.Run("Restore", func(b *testing.B) {
		for b.Loop() {
			p.Restored = 0
			out, err := p.Restore(resp)
			if err != nil || p.Restored != 1 || !bytes.Contains(out, []byte("demo-987")) {
				b.Fatal(err, p.Restored)
			}
		}
	})
}

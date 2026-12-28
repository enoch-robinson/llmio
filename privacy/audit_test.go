package privacy

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/atopos31/llmio/consts"
	"github.com/tidwall/gjson"
)

func TestAuditDetails(t *testing.T) {
	raw := []byte(`{"messages":[{"role":"user","content":"privateNote alice@example.org alice@example.org bob@example.org"}],"sensitiveKey":{"password":"privateToken"}}`)
	for _, mode := range []string{"observe", "enforce"} {
		for _, level := range []string{"", "details", "context"} {
			t.Run(mode+"/"+level, func(t *testing.T) {
				c := Default()
				c.Policies[0].Mode = mode
				c.Policies[0].Personal = true
				c.Policies[0].CredentialScope = "expanded"
				c.Audit = AuditSettings{Level: level, Days: 2}
				e := mustCompile(t, c, 7)
				p := e.Match(1, "m")
				out, err := p.Inspect(t.Context(), raw)
				if err != nil || bytes.Equal(out, raw) != (mode == "observe") || p.Counts["EMAIL"] != 3 {
					t.Fatalf("%v %v", err, p.Counts)
				}
				now := time.Now()
				data, until := p.AuditDetails(now)
				if level == "" {
					if data != nil || until != nil {
						t.Fatal("unexpected collection")
					}
					return
				}
				if !until.Equal(now.AddDate(0, 0, 2)) {
					t.Fatal(until)
				}
				for _, word := range []string{"privateNote", "privateToken", "sensitiveKey", "alice", "bob", "example.org"} {
					if strings.Contains(string(data), word) {
						t.Fatal("raw input persisted", word)
					}
				}
				hits := p.trail.hits
				if len(hits) != 3 || hits[0].Role != "user" || hits[0].Count != 2 || hits[0].Value == hits[1].Value || hits[0].Path != "/messages/0/content" || hits[2].Path != "/*/password" || hits[2].Rule != "structured_field" || (hits[0].Context != "") != (level == "context") {
					t.Fatalf("%s", data)
				}
				if hits[2].MatchBasis != "structured_field" || hits[2].ContextType != "structured" || hits[2].FieldIndex == hits[0].FieldIndex {
					t.Fatalf("field metadata: %s", data)
				}
			})
		}
	}
}

func TestAuditCrossKindField(t *testing.T) {
	cfg := Default()
	cfg.Policies[0].Personal = true
	cfg.Policies[0].CredentialScope = "expanded"
	cfg.Policies[0].Mode = "observe"
	cfg.Audit = AuditSettings{Level: "details"}
	e := mustCompile(t, cfg, 1)
	p := e.Match(1, "m")
	inspect(t, p, `{"password":"alice@example.org"}`)
	hits := p.trail.hits
	if len(hits) != 2 || hits[0].Kind != "SECRET" || hits[1].Kind != "EMAIL" || hits[0].FieldIndex != hits[1].FieldIndex || hits[0].Offset != hits[1].Offset {
		t.Fatal(hits)
	}
}

func TestAuditOverlappingPolicies(t *testing.T) {
	mask, warn, allow := policy(), policy(), policy()
	mask.Name, warn.Name, allow.Name = "mask", "warn", "allow"
	warn.Actions = map[string]Action{"EMAIL": {Action: "warn"}}
	allow.Allow = map[string][]string{"EMAIL": {"a@b.co"}}
	e := mustCompile(t, Config{Policies: []Policy{mask, warn, allow}, RetentionDays: 30, Audit: AuditSettings{Level: "details"}}, 1)
	var previous string
	for _, n := range []int{2, 2048, 2049} {
		p := e.Match(1, "m")
		raw := contextPayload(t, strings.Repeat("李明 a@b.co ", n))
		out, err := p.Inspect(t.Context(), raw)
		if n == 2049 {
			if err != Limit {
				t.Fatal("expected parser hit limit", err)
			}
			continue
		}
		tag := p.copies["a@b.co"].tag
		if err != nil || p.Counts["EMAIL"] != 2*n || p.Warned != n || p.Masked != n || tag == "" || tag == previous ||
			gjson.GetBytes(out, "content").Str != strings.Repeat("李明 "+tag+" ", n) {
			t.Fatalf("unexpected mapping, counts or action: %v %v", err, p.Counts)
		}
		previous = tag
		if hits := p.trail.hits; len(hits) != 2 || hits[0].Policy != "mask" || hits[1].Policy != "warn" {
			t.Fatal("wrong policies in audit")
		}
	}
}

func TestAuditHistoryMetadata(t *testing.T) {
	cfg := Default()
	cfg.Policies[0].Personal = true
	cfg.Policies[0].Mode = "observe"
	cfg.Audit = AuditSettings{Level: "details"}
	e := mustCompile(t, cfg, 793)
	for i, role := range []string{"tool", "user"} {
		p := e.Match(1, "m")
		text := strings.Repeat("privateNote\n", 220) + "alice@example.org"
		raw := mustJSON(t, map[string]any{"messages": []map[string]string{{"role": role, "content": text}}})
		inspect(t, p, string(raw))
		data, _ := p.AuditDetails(time.Now())
		var hits []struct {
			Detector string `json:"detector_version"`
			Field    *int   `json:"field_index"`
			Context  string `json:"context_type"`
		}
		requireNoError(t, json.Unmarshal(data, &hits))
		if e.Version != 793 || p.Profile.Reused != i || len(hits) != 1 {
			t.Fatal(p.Profile, string(data))
		}
		h := hits[0]
		if h.Field == nil || h.Detector != consts.Version || h.Context != []string{"tool_output", ""}[i] {
			t.Fatal(string(data))
		}
		if bytes.Contains(data, []byte("privateNote")) || bytes.Contains(data, []byte("alice")) || !bytes.Contains(data, []byte(`"match_basis":"mailbox"`)) {
			t.Fatal("unexpected detail", string(data))
		}
	}
}

func TestAuditExplanation(t *testing.T) {
	for _, tc := range []struct{ rule, prefix, value, context string }{
		{"mailbox", `const privateVar = "`, "a@b.co", "code"},
		{"mailbox", "$ export NAME=", "a@b.co", "terminal"},
		{"http_auth", "Authorization: Bearer ", "privateNote", "http"},
		{"mailbox", "My email is ", "a@b.co", "prose"},
		{"mailbox", `{"privateVar":"`, "a@b.co", "structured"},
		{"mailbox", "/home/privateDir/", "a@b.co", "file_path"},
		{"mailbox", "const privateVar = 1\n", "a@b.co", ""},
	} {
		if got := auditContextType(tc.rule, "user", tc.prefix+tc.value, len(tc.prefix)); got != tc.context {
			t.Errorf("%s context %q, want %q", tc.rule, got, tc.context)
		}
	}
}

func TestAuditLimits(t *testing.T) {
	cfg := Default()
	cfg.Policies[0].Personal = true
	cfg.Policies[0].Mode = "observe"
	cfg.Audit = AuditSettings{Level: "details", Limit: 2, Separate: true}
	e := mustCompile(t, cfg, 1)
	p := e.Match(1, "m")
	_, err := p.Inspect(t.Context(), []byte(`{"input":"a@b.co a@b.co a@b.co sample"}`))
	if err != nil || p.Counts["EMAIL"] != 3 || len(p.trail.hits) != 2 || p.trail.hits[1].Offset != 7 || p.trail.hits[1].Rule != "mailbox" || p.trail.hits[1].Value != 1 {
		t.Fatalf("%v %#v", err, p.trail)
	}
	cfg.Audit.Limit = 101
	if _, err := Compile(cfg, 1); err == nil {
		t.Fatal("uncapped hit list")
	}
}

func TestOriginalBounds(t *testing.T) {
	cfg := Default()
	cfg.Policies[0].Mode = "observe"
	cfg.Policies[0].Personal = false
	cfg.Audit = AuditSettings{Level: "original", Context: 1}
	e := mustCompile(t, cfg, 1)
	p := e.Match(1, "m")
	text := "前" + strings.Repeat("测", 1500) + "后"
	for i := range 10 {
		sc := scanner{plan: p, auditField: i}
		sc.auditMatch(p.policies[0], text, "SECRET", len("前"), len(text)-len("后"))
	}
	items, ttl := p.TakeOriginals()
	if len(items) != 7 || len(p.trail.hits) != 10 || ttl != 24*time.Hour {
		t.Fatal(len(items), len(p.trail.hits), ttl)
	}
	if items[0].Before != "前" || items[0].After != "后" || items[0].Match != strings.Repeat("测", 1365) || !items[0].Truncated {
		t.Fatal("invalid UTF-8 clipping")
	}
	if again, _ := p.TakeOriginals(); len(again) > 0 {
		t.Fatal("retained originals after handoff")
	}
}

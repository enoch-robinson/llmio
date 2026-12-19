package privacy

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/atopos31/llmio/consts"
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
				e, err := Compile(c, 7)
				if err != nil {
					t.Fatal(err)
				}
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
				if _, err = p.Projection(t.Context(), raw); err != nil {
					t.Fatal(err)
				}
				if after, _ := p.AuditDetails(now); !bytes.Equal(data, after) {
					t.Fatal("projection changed audit")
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
	cfg.Policies[0].Rules = []Rule{{Kind: "PROJECT", Word: "alice@example.org"}}
	cfg.Audit = AuditSettings{Level: "details"}
	e, err := Compile(cfg, 1)
	if err != nil {
		t.Fatal(err)
	}
	p := e.Match(1, "m")
	inspect(t, p, `{"password":"alice@example.org"}`)
	hits := p.trail.hits
	if len(hits) != 2 || hits[0].Kind != "SECRET" || hits[1].Kind != "EMAIL" || hits[0].FieldIndex != hits[1].FieldIndex || hits[0].Offset != hits[1].Offset {
		t.Fatal(hits)
	}
}

func TestAuditHistoryMetadata(t *testing.T) {
	cfg := Default()
	cfg.Policies[0].Personal = true
	cfg.Policies[0].Mode = "observe"
	cfg.Audit = AuditSettings{Level: "details"}
	e, err := Compile(cfg, 793)
	if err != nil {
		t.Fatal(err)
	}
	for i, role := range []string{"tool", "user"} {
		p := e.Match(1, "m")
		text := strings.Repeat("privateNote\n", 220) + "alice@example.org"
		raw, err := json.Marshal(map[string]any{"messages": []map[string]string{{"role": role, "content": text}}})
		if err != nil {
			t.Fatal(err)
		}
		inspect(t, p, string(raw))
		data, _ := p.AuditDetails(time.Now())
		var hits []struct {
			Detector string `json:"detector_version"`
			Field    *int   `json:"field_index"`
			Context  string `json:"context_type"`
		}
		if err := json.Unmarshal(data, &hits); err != nil {
			t.Fatal(err)
		}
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
	for _, tc := range []struct{ rule, kind, prefix, value, basis, context string }{
		{"provider_key", "API_KEY", `const privateVar = "`, "sk-privateNote", "provider_prefix", "code"},
		{"assignment", "SECRET", "$ export PASSWORD=", "privateNote", "credential_assignment", "terminal"},
		{"bearer", "TOKEN", "Authorization: Bearer ", "privateNote", "bearer_scheme", "http"},
		{"bearer", "TOKEN", "Bearer ", "privateNote", "bearer_scheme", ""},
		{"bearer", "TOKEN", `const header = "Bearer `, "privateNote", "bearer_scheme", "code"},
		{"personal", "CARD", "My card is ", "4111-1111 1111-1111", "card_checksum", "prose"},
		{"personal", "CARD", `{"privateVar":"`, "4111111111111112", "card_pattern", "structured"},
		{"personal", "CARD", "", "411111111111111;", "card_pattern", ""},
		{"custom:1", "CARD", "/home/privateDir/", "4111111111111111", "", "file_path"},
		{"personal", "EMAIL", "const privateVar = 1\n", "privateNote", "", ""},
	} {
		if got := auditBasis(tc.rule, tc.kind, tc.value); got != tc.basis {
			t.Errorf("%s basis %q, want %q", tc.rule, got, tc.basis)
		}
		if got := auditContextType(tc.rule, "user", tc.prefix+tc.value, len(tc.prefix)); got != tc.context {
			t.Errorf("%s context %q, want %q", tc.rule, got, tc.context)
		}
	}
}

func TestAuditLimits(t *testing.T) {
	cfg := Default()
	cfg.Policies[0].Personal = true
	cfg.Policies[0].Mode = "observe"
	cfg.Policies[0].Rules = []Rule{{Kind: "PROJECT", Word: "sample"}}
	cfg.Audit = AuditSettings{Level: "details", Limit: 2, Separate: true}
	e, err := Compile(cfg, 1)
	if err != nil {
		t.Fatal(err)
	}
	p := e.Match(1, "m")
	_, err = p.Inspect(t.Context(), []byte(`{"input":"a@b.co a@b.co a@b.co sample"}`))
	if err != nil || p.Counts["PROJECT"] != 0 || p.Counts["EMAIL"] != 3 || len(p.trail.hits) != 2 || p.trail.hits[1].Offset != 7 || p.trail.hits[1].Rule != "mailbox" || p.trail.hits[1].Value != 1 {
		t.Fatalf("%v %#v", err, p.trail)
	}
	cfg.Audit.Limit = 101
	if _, err = Compile(cfg, 1); err == nil {
		t.Fatal("uncapped hit list")
	}
}

func TestOriginalBounds(t *testing.T) {
	cfg := Default()
	cfg.Policies[0].Mode = "observe"
	cfg.Policies[0].Personal = false
	cfg.Audit = AuditSettings{Level: "original", Context: 1}
	e, err := Compile(cfg, 1)
	if err != nil {
		t.Fatal(err)
	}
	p := e.Match(1, "m")
	text := "前" + strings.Repeat("测", 1500) + "后"
	for i := range 10 {
		sc := scanner{plan: p, auditField: i}
		sc.auditMatch(p.policies[0], text, "SECRET", len("前"), len(text)-len("后"), 0)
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

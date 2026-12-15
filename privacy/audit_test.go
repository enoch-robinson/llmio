package privacy

import (
	"bytes"
	"strings"
	"testing"
	"time"
)

func TestAuditDetails(t *testing.T) {
	raw := []byte(`{"messages":[{"role":"user","content":"privateNote alice@example.org alice@example.org bob@example.org"}],"sensitiveKey":{"password":"privateToken"}}`)
	for _, mode := range []string{"observe", "enforce"} {
		for _, level := range []string{"", "details", "context"} {
			t.Run(mode+"/"+level, func(t *testing.T) {
				c := Default()
				c.Policies[0].Mode = mode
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
				if len(hits) != 3 || hits[0].Role != "user" || hits[0].Count != 2 || hits[0].Value == hits[1].Value || hits[0].Path != "/messages/0/content" || hits[2].Path != "/*/password" || hits[2].Rule != "credential_field" || (hits[0].Context != "") != (level == "context") {
					t.Fatalf("%s", data)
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

func TestAuditLimits(t *testing.T) {
	cfg := Default()
	cfg.Policies[0].Mode = "observe"
	cfg.Policies[0].Rules = []Rule{{Kind: "PROJECT", Word: "sample"}}
	cfg.Audit = AuditSettings{Level: "details", Limit: 2, Separate: true}
	e, err := Compile(cfg, 1)
	if err != nil {
		t.Fatal(err)
	}
	p := e.Match(1, "m")
	_, err = p.Inspect(t.Context(), []byte(`{"input":"sample sample sample"}`))
	if err != nil || p.Counts["PROJECT"] != 3 || len(p.trail.hits) != 2 || p.trail.hits[1].Offset != 7 || p.trail.hits[1].Rule != "custom:1" || p.trail.hits[1].Value != 1 {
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

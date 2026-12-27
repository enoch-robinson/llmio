package privacy

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"
)

func BenchmarkIncrementalHistory(b *testing.B) {
	for _, mode := range []string{"cold", "growing", "mixed", "propagation"} {
		b.Run(mode, func(b *testing.B) {
			e := engineFor(b, policy())
			var messages []map[string]string
			for i := 0; i < 96; i++ {
				text := fmt.Sprintf("// file %d\n", i) + strings.Repeat("struct Config { api_key: String, token: String, }\nlet credential = fetch_token();\n", 55)
				if mode == "mixed" {
					text += fmt.Sprintf("\nmail user%d@example.org", i)
				}
				if mode == "propagation" {
					text = fmt.Sprintf("password = \"value%04dABC!\"\n", i) + strings.Repeat("part of the code without credentials\n", 96)
				}
				messages = append(messages, map[string]string{"role": "tool", "content": text})
			}
			raw, _ := json.Marshal(map[string]any{"messages": messages})
			// Append a new user turn while preserving the original tool history.
			prefix := string(raw[:len(raw)-2])
			b.SetBytes(int64(len(raw)))
			b.ReportAllocs()
			var key uint = 1
			turn := 0
			for b.Loop() {
				turn++
				if mode == "cold" {
					key++
				}
				input := []byte(fmt.Sprintf(`%s,{"role":"user","content":"turn %d"}]}`, prefix, turn))
				p := e.Match(key, "m")
				out, err := p.Inspect(b.Context(), input)
				if err != nil {
					b.Fatal(err)
				}
				if _, err = p.Recheck(b.Context(), out, "", 1, "m"); err != nil {
					b.Fatal(err)
				}
				if mode == "mixed" || mode == "propagation" {
					if p.Masked != 96 {
						b.Fatal(p.Masked)
					}
				} else if p.Masked != 0 {
					b.Fatal(p.Counts)
				}
			}
		})
	}
}

func TestHistoryReplaysInCurrentContext(t *testing.T) {
	cfg := Default()
	cfg.Policies[0].Personal = true
	cfg.Policies[0].Mode = "enforce"
	cfg.Audit = AuditSettings{Level: "context", Days: 1}
	e := mustCompile(t, cfg, 1)
	text := strings.Repeat("ordinary code\n", 180) + "alice@example.org"
	raw := func(role, body string) string {
		b, _ := json.Marshal(map[string]any{"messages": []map[string]string{{"role": role, "content": body}}})
		return string(b)
	}
	first := e.Match(1, "m")
	inspect(t, first, raw("tool", text))
	second := e.Match(1, "m")
	out := inspect(t, second, raw("user", text))
	if first.Profile.Eligible != 1 || first.Profile.Reused != 0 || second.Profile.Reused != 1 || second.Profile.ReusedBytes != len(text) || second.Counts["EMAIL"] != 1 || second.Masked != 1 || strings.Contains(string(out), "alice@") || first.copies["alice@example.org"].tag == second.copies["alice@example.org"].tag {
		t.Fatal(first.Profile, second.Profile, second.Counts)
	}
	if second.trail == nil || len(second.trail.hits) != 1 || second.trail.hits[0].Role != "user" || second.trail.hits[0].Rule != "mailbox" {
		t.Fatal("stale audit context")
	}
	other := e.Match(2, "m")
	inspect(t, other, raw("user", text))
	if other.Profile.Reused != 0 {
		t.Fatal("shared across keys")
	}
	changed, err := second.Recheck(t.Context(), []byte(raw("user", text+"\nAuthorization: Bearer other-secret-44")), "", 1, "m")
	if err != nil || strings.Contains(string(changed), "other-secret-44") || second.Profile.Reused != 1 {
		t.Fatal("stale forwarding result", err)
	}
}

func TestHistoryIsolation(t *testing.T) {
	deny := policy()
	deny.Name = "strict"
	deny.Bind.Models = []string{"strict"}
	deny.Actions = map[string]Action{"EMAIL": {Action: "block"}}
	e := engineFor(t, policy(), deny)
	text := strings.Repeat("ordinary code\n", 180)
	raw := contextPayload(t, text+"alice@example.org")
	inspect(t, e.Match(1, "m"), string(raw))
	strict := e.Match(1, "strict")
	if _, err := strict.Inspect(t.Context(), raw); err != Blocked || strict.Profile.Reused != 0 {
		t.Fatal("policy order", err, strict.Profile)
	}
	clean := contextPayload(t, text+"sample-abc-553")
	inspect(t, e.Match(1, "m"), string(clean))
	next := e.Match(1, "m")
	combined := strings.TrimSuffix(strings.TrimSpace(string(clean)), "}") + `,"password":"sample-abc-553"}`
	if out := inspect(t, next, combined); next.Profile.Reused != 1 || strings.Contains(string(out), "sample-abc-553") {
		t.Fatal("missed propagation", next.Profile, next.Masked)
	}
	allowed := policy()
	allowed.Allow = map[string][]string{"EMAIL": {"alice@example.org"}}
	p := engineFor(t, allowed).Match(1, "m")
	inspect(t, p, string(raw))
	if p.Profile.Eligible != 0 || p.Masked != 0 {
		t.Fatal("exception cached")
	}
}

func TestHistoryBoundedConcurrentReplay(t *testing.T) {
	e := engineFor(t, policy())
	for _, n := range []int{1, 9} {
		raw := string(contextPayload(t, strings.Repeat("ordinary code\n", 180)+strings.Repeat("alice@example.org ", n)))
		inspect(t, e.Match(1, "m"), raw)
		for i := range 8 {
			t.Run(fmt.Sprintf("%d/%d", n, i), func(t *testing.T) {
				t.Parallel()
				p := e.Match(1, "m")
				inspect(t, p, raw)
				if p.Counts["EMAIL"] != n || p.Masked != n || n > 8 && p.Profile.Reused != 0 {
					t.Fatal(p.Counts, p.Profile)
				}
			})
		}
	}
}

// A candidate that was safe at the beginning of a document may exhaust
// the remaining budget later. A hit must not bypass this check.
func TestHistoryBudgetAndExpiration(t *testing.T) {
	e := engineFor(t, policy())
	text := strings.Repeat("ordinary code\n", 180) + "alice@example.org"
	scan := func(count int) (ScanProfile, error) {
		p := e.Match(1, "m")
		s := scanner{ctx: t.Context(), plan: p, count: count}
		err := s.detect(text, "content")
		return p.Profile, err
	}
	if profile, err := scan(0); err != nil || profile.Eligible != 1 {
		t.Fatal(profile, err)
	}
	if profile, err := scan(4096); err != Limit || profile.Reused != 0 {
		t.Fatal(profile, err)
	}
	if profile, err := scan(0); err != nil || profile.Reused != 1 {
		t.Fatal(profile, err)
	}
	h := e.history()
	for i := range h.slots {
		if entry := h.slots[i].Load(); entry != nil {
			expired := *entry
			expired.expires = time.Time{}
			h.slots[i].Store(&expired)
		}
	}
	if profile, err := scan(0); err != nil || profile.Reused != 0 {
		t.Fatal(profile, err)
	}
}

func TestHistoryLongObjectGuards(t *testing.T) {
	e := engineFor(t, policy())
	for _, field := range []string{
		`"type":"redacted_thinking"`, `"\u0074ype":"input_file"`,
		`"thought":true`, `"th\u006fught":true`,
		`"thoughtSignature":"signed"`, `"thought_signature":"signed"`,
		`"thought\u0053ignature":"signed"`, `"\u0074hought_signature":"signed"`,
	} {
		for _, size := range []int{0, 512, 4000} {
			raw := fmt.Sprintf(`{"messages":[{"content":"%salice@example.org",%s}]}`, strings.Repeat(" ", size), field)
			p := e.Match(1, "m")
			if _, err := p.Inspect(t.Context(), []byte(raw)); err != Opaque {
				t.Fatalf("%s size %d: %v", field, size, err)
			}
		}
	}
}

func TestHistoryShortSegments(t *testing.T) {
	e := engineFor(t, policy())
	p := e.Match(1, "m")
	raw := `{"messages":[{"role":"user","content":"password = \"example-919\""}]}`
	out := inspect(t, p, raw)
	tag := p.copies["example-919"].tag
	if tag == "" {
		t.Fatal("expected mapping")
	}
	// A repeated safe prefix must not exempt new bytes after a marker
	// or an unknown marker in the next message.
	msg := fmt.Sprintf(`{"content":"password = \"%s\""}`, tag)
	repeated := `{"messages":[` + strings.Repeat(msg+`,`, 8) + `{"content":"password = \"` + tag + `\"\nAuthorization: Bearer different-777"}]}`
	checked, err := p.Recheck(t.Context(), []byte(repeated), "", 1, "m")
	if err != nil || p.Profile.Local == 0 || strings.Contains(string(checked), "different-777") || strings.Count(string(checked), tag) != 9 {
		t.Fatal(err, p.Profile)
	}
	if _, err = p.Recheck(t.Context(), []byte(strings.Replace(string(out), tag, Prefix+"unknown]]", 1)), "", 1, "m"); err != Opaque {
		t.Fatal("unverified marker", err)
	}
}

func TestPropagationFilter(t *testing.T) {
	p := engineFor(t, policy()).Match(1, "m")
	s := scanner{ctx: t.Context(), plan: p, knownOnly: true}
	for i := range 32 {
		v := fmt.Sprintf("value%02d.example", i)
		if _, err := s.tag(match{kind: "SECRET"}, v); err != nil {
			t.Fatal(err)
		}
	}
	clean := strings.Repeat("other words ", 200)
	if err := s.detect(clean, "content"); err != nil || len(s.hits) != 0 || p.work != 32*len(clean) {
		t.Fatal(err, p.work)
	}
	if err := s.detect(clean+"value23.example", "content"); err != nil || len(s.hits) != 1 || s.hits[0].start != len(clean) {
		t.Fatal(err, s.hits)
	}
	// Dictionary growth must invalidate both length and shared suffix.
	if _, err := s.tag(match{kind: "SECRET"}, "tiny"); err != nil {
		t.Fatal(err)
	}
	if err := s.detect("tiny", "content"); err != nil || len(s.hits) != 2 {
		t.Fatal(err, s.hits)
	}
	s = scanner{ctx: t.Context(), plan: p, knownOnly: true}
	p.work = (256 << 20) - 1
	if err := s.detect("x", "content"); err != Limit {
		t.Fatal("work budget", err)
	}
}

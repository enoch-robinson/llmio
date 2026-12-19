package privacy

import (
	"bytes"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/tidwall/gjson"
)

func TestEnhancedRecognition(t *testing.T) {
	cfg := policy()
	cfg.Infrastructure = true
	e := engineFor(t, cfg)
	for _, tc := range []struct{ before, value, after, kind string }{
		{"外部：", "ａｌｉｃｅ＠ｅｘａｍｐｌｅ．ｏｒｇ", " 完成", "EMAIL"},
		{"生日：", "２０００年１月２日", "。", "BIRTHDAY"},
		{"生日：", "2000年1月2日", "。", "BIRTHDAY"},
		{"token = \"", "ＡｂＣ１２３４５", "\"", "SECRET"},
		{"ｔｏｋｅｎ＝", "abcd-1234", "", "SECRET"},
		{"http://[", "2001:db8::1", "]:8080/a", "INFRA"},
		{"host ", "::ffff:192.0.2.1", "/128", "INFRA"},
		{"ip:", "2001:db8::1", "", "INFRA"},
		{"listen [", "::", "]:443", "INFRA"},
		{"peer [", "fe80::abcd", "%eth0]:443", "INFRA"},
		{"IP: ", "192.0.2.1", ":443", "INFRA"},
		{"联系地址：", "杭州市西湖区示例路12号", "。", "ADDRESS"},
		{"Shipping address: ", "123 Example Street", "\n", "ADDRESS"},
		{"", "alice@example.org", "", "EMAIL"},
	} {
		for _, pad := range []string{"", strings.Repeat("x ", 1300)} {
			for range 2 {
				p := e.Match(1, "m")
				// A parsed token can share the same span with a display SECRET.
				text := pad + tc.before + tc.value + tc.after
				s := p.displayScanner(t.Context())
				if err := s.displayRules(text, "content"); err != nil {
					t.Fatal(err)
				}
				projected := personalProjection(t, p, string(contextPayload(t, text)))
				if len(s.hits) != 1 || s.hits[0].kind != tc.kind || s.hits[0].start != len(pad+tc.before) || text[s.hits[0].start:s.hits[0].end] != tc.value || gjson.GetBytes(projected, "content").Str != pad+tc.before+"[REDACTED]"+tc.after {
					t.Fatalf("%s: %+v", tc.value, s.hits)
				}
				// Use a complete field for reversible masking, independent of display labels.
				raw, err := json.Marshal(map[string]string{"content": pad, "password": tc.value})
				if err != nil {
					t.Fatal(err)
				}
				out := inspect(t, p, string(raw))
				tag := p.known[tc.value]
				if tag == "" || gjson.GetBytes(out, "password").Str != tag || p.Masked != 1 {
					t.Fatalf("structured %s: %v", tc.value, p.Counts)
				}
				checked, err := p.Recheck(t.Context(), out, "", 1, "m")
				if err != nil || !bytes.Equal(checked, out) {
					t.Errorf("recheck %s %v", tc.value, err)
				}
				p.Activate(checked)
				if restored, err := p.expand(tag); err != nil || restored != tc.value {
					t.Errorf("restore %s: %v", tc.value, err)
				}
			}
		}
	}
	for _, text := range []string{"999.999.999.999", "v1.2.3.4", "std::env::var()", "12:33:44", "地址：订单 123", "address: 192.999.0.1", "123 Example Street"} {
		p := e.Match(1, "m")
		if h := personalDisplayHits(t, p, text, "content"); len(h) != 0 {
			t.Errorf("unexpected %s: %+v", text, h)
		}
	}
}

func wordPolicy(n int) Policy {
	cfg := policy()
	for i := range n {
		cfg.Rules = append(cfg.Rules, Rule{Kind: "INTERNAL", Word: fmt.Sprintf("example-private-%03d", i)})
	}
	return cfg
}

func BenchmarkPolicyDictionary(b *testing.B) {
	for _, n := range []int{1, 16, 64, 256} {
		for _, hits := range []bool{false, true} {
			b.Run(fmt.Sprintf("%d/hits=%t", n, hits), func(b *testing.B) {
				cfg := wordPolicy(n)
				text := strings.Repeat("let example = normal_value();\n", 16000)
				if hits {
					text += " example-private-000 "
				}
				p := engineFor(b, cfg).Match(1, "m")
				b.ReportAllocs()
				for b.Loop() {
					s := p.displayScanner(b.Context())
					if err := s.customRules(p.policies[0], text); err != nil || (len(s.hits) > 0) != hits {
						b.Fatal(err)
					}
				}
			})
		}
	}
}

func TestDictionaryEquivalence(t *testing.T) {
	cfg := wordPolicy(248)
	cfg.Rules = append(cfg.Rules,
		Rule{Kind: "SMALL", Word: "he"}, Rule{Kind: "BIG", Word: "she"},
		Rule{Kind: "OTHER", Word: "she"}, Rule{Kind: "WHOLE", Word: "he", Whole: true},
		Rule{Kind: "LOCAL", Word: "内部项目"}, Rule{Kind: "FOLDED", Word: "KeyX", IgnoreCase: true},
		Rule{Kind: "ALT", Pattern: `(abc|def)[0-9]+`}, Rule{Kind: "PREFIX", Pattern: `internal-system-[0-9]+`})
	e := engineFor(t, cfg)
	original := engineFor(t, cfg)
	if e.policies[0].dictionary == nil {
		t.Fatal("index not compiled")
	}
	original.policies[0].dictionary = nil
	for i := range original.policies[0].rules {
		original.policies[0].rules[i].prefix = ""
	}
	for _, text := range []string{"she he 内部项目 KEYx abc17 def12 internal-system-32", "example-private-000 example-private-063 example-private-127 example-private-200 example-private-247", "she", "nothing"} {
		for _, pad := range []string{"", strings.Repeat("x ", 1024)} {
			var previous []match
			for i, engine := range []*Engine{original, e} {
				p := engine.Match(1, "m")
				s := p.displayScanner(t.Context())
				if err := s.customRules(p.policies[0], pad+text); err != nil {
					t.Fatal(err)
				}
				if i == 1 && !slices.Equal(previous, s.hits) {
					t.Fatalf("ordered spans: %v vs %v", previous, s.hits)
				}
				previous = s.hits
			}
		}
	}
	cfg.Actions = map[string]Action{"PREFIX": {Action: "block"}}
	p := engineFor(t, cfg).Match(1, "m")
	prefix := strings.Repeat("z", 1024) + " "
	checkPersonalSpan(t, p, "PREFIX", prefix, "internal-system-42", "")
	personalRequestUnchanged(t, p, contextPayload(t, prefix+"internal-system-42"))
}

func TestWideFieldAndExplicitActions(t *testing.T) {
	rule := policy()
	rule.Actions = map[string]Action{"SECRET": {Action: "block"}}
	e := engineFor(t, rule)
	for _, raw := range []string{`{"ｐａｓｓｗｏｒｄ":"sample-value"}`, `{"content":"ｐａｓｓｗｏｒｄ＝sample-value"}`} {
		p := e.Match(1, "m")
		personalRequestUnchanged(t, p, []byte(raw))
		got := personalProjection(t, p, raw)
		if bytes.Contains(got, []byte("sample-value")) || bytes.Count(got, []byte("[REDACTED]")) != 1 {
			t.Errorf("wide password: %s", got)
		}
	}
	if _, err := e.Match(1, "m").Inspect(t.Context(), []byte(`{"password":"sample-value"}`)); err != Blocked {
		t.Error(err)
	}
}
func TestWidthOriginalAndPolicy(t *testing.T) {
	const mail = "ａｌｉｃｅ＠ｅｘａｍｐｌｅ．ｏｒｇ"
	cfg := Default()
	cfg.Policies[0].Personal = true
	cfg.Policies[0].Mode = "enforce"
	cfg.Audit = AuditSettings{Level: "original", Days: 1}
	e, err := Compile(cfg, 1)
	if err != nil {
		t.Fatal(err)
	}
	for _, size := range []int{0, 1, 62, 63, 64, 65, 127, 128, 2048} {
		prefix := strings.Repeat("ｘ", size) + " 甲："
		text := prefix + mail + " <bob@example.org>"
		raw := contextPayload(t, prefix+"alice@example.org bob@example.org")
		for range 2 {
			p := e.Match(1, "m")
			h := personalDisplayHits(t, p, text, "content")
			if len(h) != 2 || h[0].kind != "EMAIL" || h[1].kind != "EMAIL" || h[0].start != len(prefix) || text[h[0].start:h[0].end] != mail || text[h[1].start:h[1].end] != "bob@example.org" {
				t.Fatalf("original offsets: %d %+v", size, h)
			}
			inspect(t, p, string(raw))
			if p.Counts["EMAIL"] != 2 || p.trail == nil || len(p.trail.hits) != 2 {
				t.Fatal(size, p.Counts)
			}
			originals, _ := p.TakeOriginals()
			found := false
			for i, orig := range originals {
				if orig.Match == "alice@example.org" && p.trail.hits[i].Offset == len(prefix) {
					found = true
				}
			}
			if !found {
				t.Fatal("incorrect original or offset", size)
			}
		}
	}
	rule := policy()
	const parsedMail = "alice@example.org"
	rule.FieldAllow = []FieldException{{"public", "EMAIL", "/content", parsedMail}}
	p := engineFor(t, rule).Match(1, "m")
	raw := contextPayload(t, parsedMail)
	if !bytes.Equal(inspect(t, p, string(raw)), raw) {
		t.Fatal("raw exception lost")
	}
	if out, err := p.Recheck(t.Context(), []byte(`{"system":"`+parsedMail+`"}`), "", 1, "m"); err != nil || bytes.Contains(out, []byte(parsedMail)) {
		t.Fatal("scope leaked", err)
	}
	rule = policy()
	rule.Infrastructure = true
	rule.Actions = map[string]Action{"INFRA": {Action: "block"}}
	e = engineFor(t, rule)
	for _, value := range []string{mail, "[2001:db8::8]"} {
		p := e.Match(1, "m")
		personalRequestUnchanged(t, p, contextPayload(t, value))
		if out := personalProjection(t, p, string(contextPayload(t, value))); !bytes.Contains(out, []byte("[REDACTED]")) {
			t.Fatal(value)
		}
	}
	p = e.Match(1, "m")
	inspect(t, p, string(contextPayload(t, parsedMail)))
	if p.Counts["EMAIL"] != 1 || p.Counts["INFRA"] != 0 {
		t.Fatal(p.Counts)
	}
	if _, err := e.Match(1, "m").Inspect(t.Context(), contextPayload(t, "2001:db8::8")); err != Blocked {
		t.Fatal(err)
	}
}

func TestAddressEvidence(t *testing.T) {
	e := engineFor(t, policy())
	for _, tc := range []struct {
		text string
		hits int
	}{
		{"Ship to 123 Example Street", 0}, {"Ship to 123 Example Street, Unit 4", 1},
		{"送到示例路12号", 0}, {"送到西湖区示例路12号", 1},
		{"地址：示例路12号", 1}, {"shipping address: example@example.org", 0},
	} {
		p := e.Match(1, "m")
		h := personalDisplayHits(t, p, tc.text, "content")
		count := 0
		for _, m := range h {
			if m.kind == "ADDRESS" {
				count++
			}
		}
		if count != tc.hits {
			t.Error(tc.text, h)
		}
	}
}

func FuzzWidthSpans(f *testing.F) {
	for _, seed := range []string{"生日：２０００年１月２日", strings.Repeat("Ａ", 130) + "甲＠B", strings.Repeat("a", 63) + "ｘｙ" + strings.Repeat("b", 128) + "Ｚ", "plain"} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, text string) {
		if len(text) > 8192 || !utf8.ValidString(text) {
			return
		}
		v := foldWidth(text)
		if v == nil {
			return
		}
		pos := 0
		for i, c := range text {
			if c >= 0xff01 && c <= 0xff5e {
				c -= 0xfee0
			}
			if v.offset(pos) != i || !strings.HasPrefix(v.text[pos:], string(c)) {
				t.Fatalf("incorrect source offset at %d", i)
			}
			pos += utf8.RuneLen(c)
		}
		if pos != len(v.text) || v.offset(pos) != len(text) {
			t.Fatal("incorrect final offset")
		}
	})
}

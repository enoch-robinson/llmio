package privacy

import (
	"bytes"
	"crypto/ed25519"
	"crypto/x509"
	encodingpem "encoding/pem"
	"net/url"
	"strings"
	"testing"

	"github.com/tidwall/gjson"
)

func focusedPolicy() Policy {
	p := policy()
	p.CredentialScope = "focused"
	return p
}

func TestFocusedTextPreviewPropagation(t *testing.T) {
	const text = `{"password":"if","token":"displayOnly","note":"diff if gift displayOnly"}`
	for _, reroute := range []bool{false, true} {
		source := focusedPolicy()
		source.Bind.Models = []string{"source"}
		target := policy()
		target.Name, target.Bind.Models = "destination", []string{"target"}
		want := 2
		if reroute {
			source.RouteTo = "target"
			want = 6
		}
		e := engineFor(t, source, target)
		p := e.MatchRequest(1, "source")
		display, err := p.Preview(t.Context(), text)
		if err != nil || p.Route != source.RouteTo || p.Masked != want || strings.Contains(display, "displayOnly") {
			t.Errorf("reroute=%v: %v route=%q masks=%d display=%q", reroute, err, p.Route, p.Masked, display)
		}
		if !reroute && p.copies["displayOnly"].tag != "" {
			t.Fatal("display-only finding became a request replacement")
		}
	}
	p := engineFor(t, focusedPolicy()).Match(1, "m")
	if _, err := p.Preview(t.Context(), "Authorization: Bearer lp1\n"+Prefix+"unknown]]"); err != Opaque {
		t.Errorf("unverified marker accepted: %v", err)
	}
}

func TestFocusedAmbiguousBindings(t *testing.T) {
	for _, raw := range []string{
		`{"messages":[{"content":"const token=\"if\";"},{"content":"diff if gift"}]}`,
		`{"messages":[{"content":"token := \"if\""},{"content":"diff if gift"}]}`,
		`{"tool_calls":[{"function":{"arguments":"{\"seed\":\"test\"}"}}],"content":"latest test"}`,
		`{"note":"{\"nested\":[{\"token\":\"opaque-1\",\"pwd\":\"short\"}]}","secret":"opaque-2","credential":"opaque-3"}`,
		`{"text":"let seed = 'opaque-4'; const SECRET = 'random-5'; var pwd = 'another-6';"}`,
	} {
		p := engineFor(t, focusedPolicy()).Match(1, "m")
		if out := inspect(t, p, raw); string(out) != raw || p.Masked != 0 || len(p.Counts) != 0 {
			t.Errorf("unexpected rewrite: %s", out)
		}
		if display, err := p.Projection(t.Context(), []byte(raw)); err != nil || !bytes.Contains(display, []byte("[REDACTED]")) {
			t.Errorf("missing display protection: %v %s", err, display)
		}
		if out, err := p.Recheck(t.Context(), []byte(raw), "", 1, "m"); err != nil || string(out) != raw {
			t.Errorf("unexpected recheck: %v %s", err, out)
		}
	}
}

func TestFocusedHistoryAndForwarding(t *testing.T) {
	cfg := focusedPolicy()
	e := engineFor(t, cfg)
	src := strings.Repeat("// unrelated code\n", 130) + `const token="abc"; const password="if";`
	raw := mustJSON(t, map[string]string{"content": src, "note": "abc diff if中 if\u0301 gift if"})
	for i := range 2 {
		p := e.Match(1, "m")
		out := inspect(t, p, string(raw))
		tag := p.copies["if"].tag
		if p.Profile.Reused != i || tag == "" || p.Masked != 2 || gjson.GetBytes(out, "note").Str != "abc diff if中 if\u0301 gift "+tag {
			t.Errorf("wrong history replay: %+v %q", p.Profile, gjson.GetBytes(out, "note").Str)
		}
		checked, err := p.Recheck(t.Context(), []byte(`{"token":"abc","api_key":"test","note":"latest test diff if"}`), "", 1, "m")
		if err != nil || string(checked) != `{"token":"abc","api_key":"[REDACTED]","note":"latest [REDACTED] diff [REDACTED]"}` || len(p.values) != 1 {
			t.Errorf("forwarded copy or restoration grant: %v %s", err, checked)
		}
	}
}

func TestFocusedURLQueryScope(t *testing.T) {
	for _, scope := range []string{"focused", "expanded", ""} {
		cfg := policy()
		cfg.CredentialScope = scope
		e := engineFor(t, cfg)
		for _, field := range []string{"seed", "mnemonic", "credential", "secret", "%53eed", "token", "pwd"} {
			raw := `{"text":"https://example.test/render?` + field + `=test","note":"test"}`
			p := e.Match(1, "m")
			out := inspect(t, p, raw)
			if scope == "focused" && (field == "seed" || field == "%53eed") {
				if string(out) != raw {
					t.Errorf("%q %s: %s", scope, field, out)
				}
			} else if tag := p.copies["test"].tag; tag == "" || string(out) != strings.ReplaceAll(raw, "test", tag) {
				t.Errorf("%q %s: %s", scope, field, out)
			}
		}
	}
}

func TestFocusedURLSeedProtocol(t *testing.T) {
	for _, value := range []string{"https://example.test/?seed=Authorization%3A+Bearer+if", "not Authorization: Bearer if"} {
		raw := `{"text":"https://example.test/?seed=` + url.QueryEscape(value) + `","note":"if"}`
		p := engineFor(t, focusedPolicy()).Match(1, "m")
		if out := inspect(t, p, raw); string(out) != raw {
			t.Errorf("accepted nested or partial protocol: %s", out)
		}
	}
	for _, value := range []string{
		"Authorization: Bearer protocolOnly",
		"https://alice:protocolOnly@example.test",
		"eyJhbGciOiJIUzI1NiJ9.e30.YWJj",
	} {
		raw := `{"text":"https://example.test/?seed=` + url.QueryEscape(value) + `","note":"copy ` + value + `"}`
		p := engineFor(t, focusedPolicy()).Match(1, "m")
		out := inspect(t, p, raw)
		if bytes.Contains(out, []byte(url.QueryEscape(value))) || bytes.Contains(out, []byte(value)) {
			t.Errorf("missed seed protocol: %s", out)
		}
	}
}

func TestFocusedCodeProtocolAlias(t *testing.T) {
	for _, literal := range []string{`\x69f`, `\u0069f`} {
		src := strings.Repeat(" ", 2100) + `const token = "Authorization: Bearer ` + literal + `";`
		raw := mustJSON(t, map[string]string{"text": src, "note": "if"})
		e := engineFor(t, focusedPolicy())
		for i := range 2 {
			p := e.Match(1, "m")
			out := inspect(t, p, string(raw))
			tag := p.copies["if"].tag
			if p.Profile.Reused != i || tag == "" || p.values[tag].Kind != "MIXED" || gjson.GetBytes(out, "note").Str != tag ||
				gjson.GetBytes(out, "text").Str != strings.Replace(src, literal, p.copies[literal].tag, 1) || p.copies[literal].tag == "" {
				t.Errorf("%s replay=%d note=%q masks=%d", literal, i, gjson.GetBytes(out, "note").Str, p.Masked)
			}
		}
		p := e.Match(1, "m")
		out, err := p.Recheck(t.Context(), raw, "", 1, "m")
		if err != nil || gjson.GetBytes(out, "note").Str != "[REDACTED]" || gjson.GetBytes(out, "text").Str != strings.Replace(src, literal, "[REDACTED]", 1) || len(p.values) != 0 {
			t.Errorf("%s recheck=%v note=%q", literal, err, gjson.GetBytes(out, "note").Str)
		}
	}
}

func TestFocusedAliases(t *testing.T) {
	for _, src := range []string{
		`https://user:%69f@example.test`,
		`https://example.test/?access_token=%69f`,
		`{"password":"\u0069f"}`,
		`const api_key="\u0069f";`,
		`{"token":"Authorization:\u0020Bearer \u0069f"}`,
	} {
		raw := mustJSON(t, map[string]string{"note": src, "copy": "diff if gift"})
		p := engineFor(t, focusedPolicy()).Match(1, "m")
		out := inspect(t, p, string(raw))
		tag := p.copies["if"].tag
		if tag == "" || p.values[tag].Kind != "MIXED" || gjson.GetBytes(out, "copy").Str != "diff "+tag+" gift" {
			t.Errorf("alias lost or got tool authority: %s", out)
		}
	}
}

func TestFocusedAliasProvenance(t *testing.T) {
	const literal = `\u0069f`
	for _, tc := range []struct {
		src   string
		alias bool
	}{
		{`https://h/?api_key=\u0069f&x=1`, false},
		{`{"inner":"https://h/?api_key=\u0069f&x=1"}`, true},
		{`{"authorization":"Bearer \u0069f"}`, true},
		{`{"password":"\u0069f"}`, true},
		{`const api_key="\u0069f";`, true},
		{"const token=`https://h/?api_key=\\u0069f&x=1`;", false},
	} {
		e := engineFor(t, focusedPolicy())
		raw := mustJSON(t, map[string]string{"text": strings.Repeat(" ", 2100) + tc.src, "note": "if", "copy": literal})
		for i := range 2 {
			p := e.Match(1, "m")
			out := inspect(t, p, string(raw))
			if p.Profile.Reused != i || strings.Contains(gjson.GetBytes(out, "text").Str, literal) ||
				gjson.GetBytes(out, "copy").Str == literal || (gjson.GetBytes(out, "note").Str != "if") != tc.alias {
				t.Errorf("source %q replay=%d: note=%q copy=%q", tc.src, i, gjson.GetBytes(out, "note").Str, gjson.GetBytes(out, "copy").Str)
			}
		}
	}
}

func TestFocusedNoAliasFromMarkerFragment(t *testing.T) {
	p := engineFor(t, focusedPolicy()).Match(1, "m")
	tag := gjson.GetBytes(inspect(t, p, `{"password":"initial"}`), "password").Str
	for _, src := range []string{
		`{"password":"\u0069f` + tag + `suffix"}`,
		`{"password":"prefix` + tag + `\u0069f"}`,
		`const token="https://h/?api_key=prefix` + tag + `\u0069f";`,
	} {
		raw := mustJSON(t, map[string]string{"text": src, "note": "if"})
		out, err := p.Recheck(t.Context(), raw, "", 1, "m")
		if err != nil || gjson.GetBytes(out, "note").Str != "if" || !bytes.Contains(out, []byte(tag)) || strings.Contains(gjson.GetBytes(out, "text").Str, `\u0069f`) {
			t.Errorf("fragment seeded an alias: %v %s", err, out)
		}
	}
}

func TestFocusedCopyScope(t *testing.T) {
	raw := `{"content":"password = 'if';","note":"diff gift caféif if中 _if if2 if","copy":"if"}`
	for _, scope := range []string{"focused", "", "expanded"} {
		cfg := policy()
		cfg.CredentialScope = scope
		p := engineFor(t, cfg).Match(1, "m")
		out := inspect(t, p, raw)
		tag := gjson.GetBytes(out, "copy").Str
		if !strings.HasPrefix(tag, Prefix) || !strings.Contains(gjson.GetBytes(out, "content").Str, tag) {
			t.Fatalf("missing password or copy: %s", out)
		}
		want := "diff gift caféif if中 _if if2 " + tag
		if scope != "focused" {
			want = strings.ReplaceAll(gjson.Get(raw, "note").Str, "if", tag)
		}
		if got := gjson.GetBytes(out, "note").Str; got != want {
			t.Errorf("scope %q: %s", scope, got)
		}
	}
}

func TestFocusedCopyAndDisplayBoundaries(t *testing.T) {
	// A whole-word display rule and a focused copy do not use the same
	// Unicode word definition. Exercise both ends of the same literal.
	cfg := focusedPolicy()
	cfg.Rules = []Rule{{Kind: "CUSTOM", Word: "demo", Whole: true}}
	e := engineFor(t, cfg)
	for _, tc := range []struct {
		name, neighbor string
		copy, display  bool
	}{
		{"letter", "中", false, false},
		{"digit", "２", false, false},
		{"underscore", "_", false, false},
		{"mark", "\u0301", false, true},
		{"connector", "\u203f", false, true},
		{"number", "Ⅳ", false, true},
		{"punctuation", "-", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			note := tc.neighbor + "demo demo" + tc.neighbor
			raw := `{"model":"alias","content":"password='demo'","instructions":"` + note + `"}`
			for _, scoped := range []bool{false, true} {
				p := e.Match(1, "m")
				p.scoped = scoped
				out := inspect(t, p, raw)
				want := note
				if tc.copy {
					want = strings.ReplaceAll(note, "demo", p.copies["demo"].tag)
				}
				if got := gjson.GetBytes(out, "instructions").Str; got != want || p.copies["demo"].tag == "" {
					t.Fatalf("scoped=%v copy=%q want=%q", scoped, got, want)
				}
			}
			out := projectJSON(t, e.Match(1, "m"), contextPayload(t, note))
			want := note
			if tc.display {
				want = strings.ReplaceAll(note, "demo", "[REDACTED]")
			}
			if got := gjson.GetBytes(out, "content").Str; got != want {
				t.Fatalf("display=%q want=%q", got, want)
			}
		})
	}
}

func TestFocusedOverlappingCopies(t *testing.T) {
	for _, scope := range []string{"focused", "expanded", ""} {
		cfg := policy()
		cfg.CredentialScope = scope
		e := engineFor(t, cfg)
		for _, fields := range []string{
			`"note":"aa-bb-cc","after":"xaa-bb-ccy"`,
			`"after":"xaa-bb-ccy","note":"aa-bb-cc"`,
		} {
			p := e.Match(1, "m")
			out := inspect(t, p, `{"password":"aa-bb","api_key":"bb-cc",`+fields+`}`)
			tag := gjson.GetBytes(out, "note").Str
			want, forwarded := "xaa-bb-ccy", "xaa-bb-ccy"
			if scope != "focused" {
				want, forwarded = "x"+tag+"y", "x[REDACTED]y"
			}
			if !strings.HasPrefix(tag, Prefix+"MIXED:") || gjson.GetBytes(out, "after").Str != want {
				t.Errorf("scope=%q overlap: %s", scope, out)
			}
			checked, err := p.Recheck(t.Context(), []byte(`{"after":"xaa-bb-ccy","note":"aa-bb-cc"}`), "", 1, "m")
			if err != nil || gjson.GetBytes(checked, "after").Str != forwarded || gjson.GetBytes(checked, "note").Str != "[REDACTED]" {
				t.Errorf("scope=%q recheck: %v %s", scope, err, checked)
			}
		}
	}
}

func TestFocusedPolicyUnion(t *testing.T) {
	raw := `{"password":"if","token":"v42","note":"gift if av42"}`
	for _, mode := range []string{"observe", "enforce"} {
		other := policy()
		other.Name, other.Mode, other.CredentialScope = "other", mode, "expanded"
		for _, configs := range [][]Policy{{other, focusedPolicy()}, {focusedPolicy(), other}} {
			p := engineFor(t, configs...).Match(1, "m")
			out := inspect(t, p, raw)
			pass := gjson.GetBytes(out, "password").Str
			token := gjson.GetBytes(out, "token").Str
			want := "gift " + pass + " av42"
			if mode == "enforce" {
				want = "g" + pass + "t " + pass + " a" + token
			}
			if !strings.HasPrefix(pass, Prefix) || (token == "v42") != (mode == "observe") || gjson.GetBytes(out, "note").Str != want {
				t.Errorf("%s: %s", mode, out)
			}
		}
	}
}

func TestFocusedProtocolInsideExpandedField(t *testing.T) {
	for _, value := range []string{"Authorization: Bearer if", "https://alice:if@example.test"} {
		for _, mode := range []string{"observe", "enforce"} {
			focused := focusedPolicy()
			focused.Name, focused.Mode = "focus", mode
			raw := `{"token":"` + value + `","note":"gift if"}`
			p := engineFor(t, policy(), focused).Match(1, "m")
			out := inspect(t, p, raw)
			want := "gift if"
			if mode == "enforce" {
				want = "gift " + p.copies["if"].tag
			}
			if !strings.HasPrefix(gjson.GetBytes(out, "token").Str, Prefix) || gjson.GetBytes(out, "note").Str != want {
				t.Errorf("%s: %s", mode, out)
			}
		}
	}
}

func TestFocusedProtocolAndSchema(t *testing.T) {
	for _, value := range []string{
		"Authorization: Bearer protocolOnly",
		"https://alice:protocolOnly@example.test",
		"eyJhbGciOiJIUzI1NiJ9.e30.YWJj",
	} {
		for _, input := range []map[string]string{
			{"token": value}, {"text": `const token="` + value + `";`},
			{"note": `{"nested":{"seed":"` + value + `"}}`},
			{"note": `{"nested":["` + value + `"]}`},
		} {
			raw := mustJSON(t, input)
			p := engineFor(t, focusedPolicy()).Match(1, "m")
			if out := inspect(t, p, string(raw)); bytes.Contains(out, []byte(value)) || p.Masked == 0 {
				t.Errorf("missed protocol: %s", out)
			}
		}
	}
	for _, key := range []string{"password", "api_key", "client_secret", "access_token"} {
		raw := `{"` + key + `":"v1","text":"const ` + key + ` = 'v2';","note":"{\"nested\":{\"` + key + `\":\"v3\"}}"}`
		p := engineFor(t, focusedPolicy()).Match(1, "m")
		if out := inspect(t, p, raw); p.Masked != 3 {
			t.Errorf("missing dedicated field: %s", out)
		}
	}
}

func TestFocusedPrivateKeyAndFieldException(t *testing.T) {
	der, err := x509.MarshalPKCS8PrivateKey(ed25519.NewKeyFromSeed(make([]byte, ed25519.SeedSize)))
	requireNoError(t, err)
	key := encodingpem.EncodeToMemory(&encodingpem.Block{Type: "PRIVATE KEY", Bytes: der})
	raw := mustJSON(t, map[string]string{
		"seed": string(key), "arguments": `{"password":"if"}`, "note": "diff if gift",
	})
	cfg := focusedPolicy()
	cfg.FieldAllow = []FieldException{{"sample", "SECRET", "/arguments/password", "if"}}
	p := engineFor(t, cfg).Match(1, "m")
	out := inspect(t, p, string(raw))
	if p.Masked != 2 || !strings.HasPrefix(gjson.GetBytes(out, "seed").Str, Prefix+"PRIVATE_KEY:") ||
		gjson.GetBytes(out, "arguments").Str != `{"password":"if"}` || gjson.GetBytes(out, "note").Str != "diff "+p.copies["if"].tag+" gift" {
		t.Errorf("private key or exception scope: %s", out)
	}
}

func TestFocusedEnvironmentTokenFallback(t *testing.T) {
	e := engineFor(t, focusedPolicy())
	for _, tc := range []struct{ src, value string }{
		{`const token=process.env.APP_TOKEN||"test-only";`, "test-only"},
		{`const token = process.env.FIRST || process.env.SECOND || 'demo-246';
const data = await fetch(url);`, "demo-246"},
		{`token := process.env.FIRST || process.env.SECOND || "if"`, "if"},
		{`let token = process.env.FIRST ?? process.env.SECOND ?? 'if';`, "if"},
	} {
		raw := mustJSON(t, map[string]any{"messages": []map[string]string{{"role": "tool", "content": tc.src}}, "metadata": map[string]string{"ref": tc.value}})
		p := e.Match(1, "m")
		out := inspect(t, p, string(raw))
		tag := gjson.GetBytes(out, "metadata.ref").Str
		if p.Masked != 2 || !strings.HasPrefix(tag, Prefix+"TOKEN:") || !strings.Contains(gjson.GetBytes(out, "messages.0.content").Str, tag) {
			t.Errorf("missing token or metadata copy: %s", out)
		}
	}
	for _, src := range []string{
		`const token='if';`, `const token = parser.kind || 'if';`,
		`token = process.env.X || parser.kind || "if"`, `token = parser.kind ?? process.env.X ?? 'if';`,
		`token = process.env.X.more || 'if';`, `token = other.process.env.X || "if"`,
		`token = process.env || 'if';`, `token = process.env.X ?? process.env.Y || 'if';`,
		`const seed = process.env.X || "if";`, `const secret = process.env.X ?? 'if';`,
		`// const token=process.env.X||"if";`, `/* const token=process.env.X ?? 'if'; */`,
	} {
		raw := mustJSON(t, map[string]string{"content": src, "note": "diff if gift"})
		if out := inspect(t, e.Match(1, "m"), string(raw)); !bytes.Equal(raw, out) {
			t.Errorf("not a complete environment fallback: %s", out)
		}
	}
}

package privacy

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/tidwall/gjson"
)

func TestCredentialCodeExpressions(t *testing.T) {
	for _, mode := range []string{"observe", "enforce"} {
		cfg := policy()
		cfg.Mode = mode
		cfg.Actions = map[string]Action{"SECRET": {Action: "block"}, "API_KEY": {Action: "block"}}
		e := engineFor(t, cfg)
		for _, text := range []string{
			`struct CredentialInput { api_key: String, secret: String, }`,
			`let mut credential = seeded_state();`,
			`let token = config.token;`,
			`let token = std::env::var("APP_TOKEN")?;`,
			`const token: string = process.env.APP_TOKEN!;`,
			`let token = state.credentials.token.clone();`,
			`const password = options.password;`,
			`api_key: Option<SecretString>,`,
			`let secret = config.secret.as_ref().unwrap();`,
			`const apiKey = process.env.API_KEY;`,
			`credential = client.credentials.getToken();`,
			`token = std::env::var("TOKEN").unwrap();`,
			`apiKey := os.Getenv("API_KEY")`,
			`Client { token: self.token.clone(), secret: cfg.secret, }`,
			`const apiKey = config.apiKey;`,
			`token = os.environ["API_TOKEN"]`,
			`password = get_password()`,
			`api_key = os.getenv("API_KEY")`,
			`const token = process.env.API_TOKEN;`,
			`String password = System.getenv("DB_PASSWORD");`,
			`secret = os.Getenv("API_SECRET")`,
			`type Config = { apiKey: string; password: string; }`,
			`def login(password: str, token: str):`,
			`export API_KEY=${API_KEY}`,
			`token = $API_TOKEN`,
			`api_key = cfg.api_key`,
			`api_key: Option<String>,`,
			`secret = TextEdit::new("");`,
		} {
			p := e.Match(1, "m")
			raw := contextPayload(t, text)
			out, err := p.Inspect(t.Context(), raw)
			if err != nil || len(p.Counts) != 0 || !bytes.Equal(out, raw) {
				t.Errorf("%s %s: %v %v", mode, text, p.Counts, err)
			}
		}
	}
}

func TestCredentialCodeLiterals(t *testing.T) {
	e := engineFor(t, policy())
	for _, tc := range []struct{ before, value, after string }{
		{`mut().unwrap().secret = TextEdit::new("`, `test-secret`, `");`},
		{`let secret = Some(String::from("`, `demo456!pass`, `"));`},
		{`token = std::env::var("TOKEN").unwrap_or("`, `fallback-123`, `");`},
		{`const token: string = process.env.APP_TOKEN! ?? "`, `fallback-123`, `";`},
		{`client = Client(access_token=os.environ.get('SQ_TOKEN', '`, `fallback-123`, `'))`},
		{`password := "`, `demo456!pass`, `"`},
		{`password = `, `config.Abc123secret`, ``},
		{`password: str = "`, `demo456!pass`, `"`},
		{`password: str = os.getenv("PASSWORD", "`, `demo456!pass`, `")`},
		{`let token = String::from("`, `demo456!pass`, `");`},
		{`api_key = os.getenv("API_KEY", "`, `fallback123`, `")`},
		{`password = "`, `config.token`, `";`},
		{`secret = "`, `seeded_state()`, `"`},
		{`api_key: "`, `String`, `",`},
		{`https://example.org/?token=`, `config.token`, `&a=1`},
		{`API_KEY=`, `abc.example.org`, ``},
		{`password=`, `alpha()`, ``},
		{`token = `, `sk-1234567890abcdef`, `;`},
	} {
		for _, fill := range []string{"", strings.Repeat("plain ", 800)} {
			raw := contextPayload(t, fill+tc.before+tc.value+tc.after)
			p := e.Match(1, "m")
			out := inspect(t, p, string(raw))
			checked, err := p.Recheck(t.Context(), out, "", 1, "m")
			if err != nil || !bytes.Equal(checked, out) {
				t.Errorf("recheck changed %s: %v", tc.before, err)
			}
			tag := p.known[tc.value]
			if tag == "" || gjson.GetBytes(out, "content").Str != fill+tc.before+tag+tc.after {
				t.Errorf("wrong span for %s (%d): %v", tc.before, len(fill), p.Counts)
			}
		}
	}
}

func TestCredentialToolCodeAndPolicy(t *testing.T) {
	cfg := policy()
	cfg.Actions = map[string]Action{"SECRET": {Action: "block"}}
	cfg.Allow = map[string][]string{"SECRET": {"test-secret"}}
	e := engineFor(t, cfg)
	raw := `{"messages":[{"role":"tool","content":"struct Input {\n api_key: String,\n secret: String,\n}\nlet mut credential = seeded_state();\ncredential.secret = TextEdit::new(\"test-secret\");"}]}`
	p := e.Match(1, "m")
	if out := inspect(t, p, raw); string(out) != raw || len(p.Counts) != 0 {
		t.Fatalf("unexpected code hit: %v", p.Counts)
	}
	for _, input := range []string{
		strings.Replace(raw, "test-secret", "another-value", 1),
		`{"secret":"seeded_state()"}`,
		`{"messages":[{"role":"tool","content":"let password = \"get_password()\";"}]}`,
	} {
		if _, err := e.Match(1, "m").Inspect(t.Context(), []byte(input)); err != Blocked {
			t.Errorf("expected block, got %v", err)
		}
	}
}

func BenchmarkCodeHistory(b *testing.B) {
	e := engineFor(b, policy())
	for _, variant := range []string{"unique", "repeat", "mixed"} {
		var messages []map[string]string
		for i := range 96 {
			var part strings.Builder
			for j := range 32 {
				n := i*32 + j
				if variant == "repeat" {
					n = j
				}
				fmt.Fprintf(&part, "struct Input%d { api_key: String, secret: String, }\nlet mut credential = seeded_state();\nlet token = config.token;\napi_key = os.getenv(\"API_KEY\")\n", n)
			}
			if variant == "mixed" {
				fmt.Fprintf(&part, "contact user%d@example.org\n", i)
			}
			messages = append(messages, map[string]string{"role": "tool", "content": part.String()})
		}
		raw, _ := json.Marshal(map[string]any{"messages": messages})
		b.Run(variant, func(b *testing.B) {
			b.SetBytes(int64(len(raw)))
			b.ReportAllocs()
			for b.Loop() {
				p := e.Match(1, "m")
				out, err := p.Inspect(b.Context(), raw)
				if err != nil {
					b.Fatal(err)
				}
				if _, err = p.Recheck(b.Context(), out, "", 1, "m"); err != nil {
					b.Fatal(err)
				}
				if (variant == "mixed" && p.Masked != 96) || (variant != "mixed" && p.Masked != 0) {
					b.Fatal(p.Counts)
				}
			}
		})
	}
}

func TestCredentialExpressionPairs(t *testing.T) {
	e := engineFor(t, policy())
	for _, label := range []string{"api_key", "token", "credential", "secret", "password"} {
		for _, pair := range []struct{ ref, literal string }{
			{`os.getenv("TOKEN")`, `os.getenv("TOKEN", "sample-pass-44")`},
			{`config.secret`, `"sample-pass-44"`},
			{`process.env.TOKEN`, `process.env.TOKEN ?? "sample-pass-44"`},
			{`os.environ["TOKEN"]`, `os.environ["TOKEN"] or "sample-pass-44"`},
			{`getToken()`, `getToken() || "sample-pass-44"`},
			{`std::env::var("TOKEN").unwrap()`, `std::env::var("TOKEN").unwrap_or("sample-pass-44")`},
			{`String::new()`, `String::from("sample-pass-44")`},
		} {
			for _, prefix := range []string{"", strings.Repeat("let credential = seeded_state();\n", 145)} {
				text := prefix + label + " = " + pair.ref + ";\n" + label + " = " + pair.literal + ";"
				p := e.Match(1, "m")
				out := inspect(t, p, string(contextPayload(t, text)))
				tag := p.known["sample-pass-44"]
				if tag == "" || len(p.known) != 1 || gjson.GetBytes(out, "content").Str != strings.Replace(text, "sample-pass-44", tag, 1) {
					t.Errorf("%s %s length %d: %v", label, pair.literal, len(text), p.Counts)
				}
			}
		}
	}
}

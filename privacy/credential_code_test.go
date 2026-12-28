package privacy

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

func TestCredentialCodeExpressions(t *testing.T) {
	for _, mode := range []string{"observe", "enforce"} {
		cfg := policy()
		cfg.Mode = mode
		cfg.Actions = map[string]Action{"SECRET": {Action: "block"}, "API_KEY": {Action: "block"}}
		e := engineFor(t, cfg)
		for _, text := range []string{
			"const secret = await getSecret();\nconst data = await fetch(url);",
			"token: string\nname: string",
			"password: &str\ntoken: Option<String>",
			"password = null\nfoo = null",
			"token = None",
			"token: ${{ secrets.CI_TOKEN }}\nrun: echo $HOME",
			"Authorization: Bearer ${{ secrets.API_KEY }}",
			`token = context.request.headers.get('Authorization')`,
			`const apiKey = await request.headers.get("X-API-Key");`,
			`DB_PASS=${PGPASSWORD}`,
			`DB_PASS = os.getenv("DB_PASS")`,
			`const token = process.env["APP_TOKEN"];`,
			`const token = process.env.FIRST || process.env.SECOND;`,
			`String password = System.getProperty("db.password");`,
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

func TestCredentialRustToolReferences(t *testing.T) {
	for _, mode := range []string{"observe", "enforce"} {
		cfg := policy()
		cfg.Mode = mode
		cfg.Actions = map[string]Action{"SECRET": {Action: "block"}, "API_KEY": {Action: "block"}}
		e := engineFor(t, cfg)
		for _, text := range []string{
			`credential: Credential::dev_fixture(),`,
			"let api_key = api_key.ok_or_else(|| {\n anyhow::anyhow!(\"missing\")\n})?;",
		} {
			for _, fill := range []string{"", strings.Repeat("plain ", 800)} {
				raw := fmt.Sprintf(`{"messages":[{"role":"tool","content":%q}]}`, fill+text)
				p := e.Match(1, "m")
				out, err := p.Inspect(t.Context(), []byte(raw))
				if err != nil || string(out) != raw || len(p.Counts) != 0 {
					t.Errorf("%s %s (%d): %v %v", mode, text, len(fill), p.Counts, err)
				}
			}
		}
	}
}

func TestCredentialToolReferences(t *testing.T) {
	e := engineFor(t, policy())
	for _, text := range []string{
		`let cancel = CancelToken::new();`,
		`CancelToken::new(),`,
		`CancelToken::new()`,
		"fn cancel() -> CancelToken {\n    CancelToken::new() \r\n}",
		"CancelToken::new()\nnext()",
		`fn cancel() -> CancelToken { CancelToken::new() }`,
		`Some(CancelToken::new())`,
		`const token = requestTokenRef.current;`,
		`const token = requestTokenRef.current!;`,
		`const token = requestTokenRef?.current;`,
		`const token: string = requestTokenRef.current;`,
	} {
		for _, fill := range []string{"", strings.Repeat("plain ", 800)} {
			raw := fmt.Sprintf(`{"messages":[{"role":"tool","content":%q}]}`, fill+text)
			p := e.Match(1, "m")
			if out := inspect(t, p, raw); string(out) != raw || len(p.Counts) != 0 {
				t.Errorf("%s (%d): %v", text, len(fill), p.Counts)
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
	for _, value := range []string{"test-secret", "another-value"} {
		input := []byte(strings.Replace(raw, "test-secret", value, 1))
		p := e.Match(1, "m")
		checkCredentialRequestUnchanged(t, p, input)
	}
	checkCredentialRequestUnchanged(t, e.Match(1, "m"), contextPayload(t, `const secret = "test-secret";`))
	for _, input := range []string{
		`{"messages":[{"role":"tool","content":"const secret = \"another-value\";"}]}`,
		`{"secret":"seeded_state()"}`,
		`{"db_pass":"short"}`,
		`{"secret_key":"abc123"}`,
		`{"token":"string"}`,
		`{"password":"null"}`,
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
		raw, err := json.Marshal(map[string]any{"messages": messages})
		if err != nil {
			b.Fatal(err)
		}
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

package privacy

import (
	"strings"
	"testing"
)

func TestParsedCodeBindings(t *testing.T) {
	for _, tc := range []struct{ src, kind, value string }{
		{"package p\nvar API_KEY string = \"测试值\"\n", "API_KEY", "测试值"},
		{"// 中文\r\nfuncName := 1\r\npassword := `a\r\nb`", "SECRET", "a\r\nb"},
		{`func main() { password := "x" }`, "SECRET", "x"},
		{`const clientSecret = "a\"b";`, "SECRET", `a\"b`},
		{`let mut api_key = "q";`, "API_KEY", "q"},
		{`const apiKey = 'a\'bc';`, "API_KEY", `a\'bc`},
		{`const token=process.env.APP_TOKEN||"test-only";`, "TOKEN", "test-only"},
		{"const token = process.env.FIRST || process.env.SECOND || 'demo-246';\nconst data = await fetch(url);", "TOKEN", "demo-246"},
		{`let password=cfg.primary??backup??'演示';`, "SECRET", "演示"},
		{`apiKey=a??"fallback"`, "API_KEY", "fallback"},
		{`db_password = "example"`, "DB_PASSWORD", "example"},
		{"password = \"demo-only\"\r\npart of the code without credentials", "SECRET", "demo-only"},
		{`let api_key = api_key.ok_or_else(|| {
		   let password = "inside";
		   anyhow::anyhow!("missing")
		})?;`, "SECRET", "inside"},
		{`let credential = Credential::dev_fixture();
				password = "after";`, "SECRET", "after"},
		{`let token = process.env.FIRST ?? process.env.SECOND ?? 'if';`, "TOKEN", "if"},
	} {
		count := 0
		parser := credentialParser{emit: func(kind, rule string, start, end int) {
			count++
			if kind != tc.kind || rule != "code_literal" || start != strings.Index(tc.src, tc.value) || end != start+len(tc.value) {
				t.Errorf("%q: got %s %s [%d:%d]", tc.src, kind, rule, start, end)
			}
		}}
		parser.code(tc.src)
		if count != 1 {
			t.Errorf("%q: got %d bindings", tc.src, count)
		}
	}
}

func TestParsedCodeNonBindings(t *testing.T) {
	for _, src := range []string{
		`func() { token = "x" }()`,
		`let token: &str = "example";`,
		`const token = first || second.value || "default";`,
		`const token = ref || 'z';`,
		`token = process.env.X || parser.kind || "if"`,
		`const seed = process.env.X || 'if';`,
		`credential: Credential::dev_fixture("sample"),`,
		`let token = config.token; let secret = Some("value");`,
		`let api_key = api_key.ok_or_else(|| { anyhow::anyhow!("missing") })?;`,
		`INFO token = "value";`, `Please set password = "example" before continuing.`,
		`Example: token = "value"`, `let doc = r#""; token = "value"; ""#;`,
		`const my_api_key = "x";`, `token`, `token = ""`, `password == "x"`,
		`log.info("token = \"value\"");`, `login(token = "value");`,
		`/* let token = "x"; */`, "// comment\n// password = \"x\"",
		"const doc = `\nlet token = \"x\";\n`;",
		`const doc = 'a; let token = "x";';`,
		`token = "x" + suffix;`, `let secret = "x".to_owned();`,
		"password = \"prefix\"\n  + suffix;\nplain text", `password = "prefix" trailing prose`,
		"const password = \"role\"\n  in permissions;", "const password = \"example\"\n  instanceof String;",
		`const token = get().value || "no";`, `token = a || get() || "no";`,
		`let token = a ?? load() ?? 'no';`, `token = a == b || "no";`,
		`const token = a || b;`, `const token = a || "x" || "no";`,
		`token = a && b || "no";`, `token = a ?? b || 'no';`,
		`let token = a | | 'no';`, `let token = a ?/* gap */? 'no';`,
		`let token = a ?? '';`, `// const token = a || 'no';`,
		"const token = a || `${value}`;",
		`log("const token = a || 'no';");`, `const token=a??'no'+suffix;`,
		`let token = "unterminated`, `let token = "x" trailing words`,
		strings.Repeat("(", 1000000) + `token = "x"`,
	} {
		parser := credentialParser{emit: func(kind, rule string, start, end int) {
			t.Errorf("unexpected %s %s [%d:%d] in %.80q", kind, rule, start, end, src)
		}}
		parser.code(src)
	}
}

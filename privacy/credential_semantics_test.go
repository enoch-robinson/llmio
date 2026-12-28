package privacy

import (
	"bytes"
	"strings"
	"testing"

	"github.com/tidwall/gjson"
)

func TestCredentialAssignmentSemantics(t *testing.T) {
	for _, mode := range []string{"observe", "enforce"} {
		cfg := policy()
		cfg.Mode = mode
		e := mustCompile(t, Config{
			Policies: []Policy{cfg}, RetentionDays: 30,
			Audit: AuditSettings{Level: "details", Days: 1},
		}, 1)
		long := strings.Repeat("line\n", 500)
		for _, text := range []string{
			`"Hide access token": "Show access token"`,
			`"Reveal account password": "Conceal account password"`,
			long + `"Reveal account password": "Conceal account password",`,
			`this.#csrfToken = session.csrfToken;`,
			`this.#csrfToken = session.csrfToken`,
			`client.accessToken = response.accessToken;`,
			`client.accessToken = response.accessToken`,
			"function sync(client, response) {\n  client.accessToken = response.accessToken\n}",
			"function sync(client, account) {\n  client.password = account.password\n}",
			"def sync(client, response):\n    client.access_token = response.access_token",
			"def sync(client, account):\n    client.password = account.password",
			"const client = makeClient()\nclient.access_token = response.access_token",
			"client = build_client()\nclient.password = account.password",
			long + `client.accessToken=response.accessToken;`,
		} {
			raw := mustJSON(t, map[string]any{"messages": []map[string]string{{"role": "tool", "content": text}}})
			checkCredentialRequestUnchanged(t, e.Match(1, "m"), raw)
		}
		for _, text := range []string{
			"if (password === undefined) return;",
			"if (password == undefined) return;",
			"if (apiKey === undefined) return;",
			"if(password===undefined)return;",
			"if password == None:\n    return",
			"if (config.password === expected.password) return;",
			long + "if (password === undefined) return;",
			long + "if (apiKey === undefined) return;",
			"ｉｆ (ｐａｓｓｗｏｒｄ ＝＝＝ ｕｎｄｅｆｉｎｅｄ) return;",
			long + "ｉｆ (ｐａｓｓｗｏｒｄ ＝＝＝ ｕｎｄｅｆｉｎｅｄ) return;",
			`if (password === "hardcoded-secret") return;`,
			`if (password == 'hardcoded-secret') return;`,
			`if(password==="hardcoded-secret")return;`,
			`if(password===123456)return;`,
			`if (password == 123456) return;`,
			`if (password === (123456)) return;`,
			long + `if (password == 123456) return;`,
			`if (ｐａｓｓｗｏｒｄ ＝＝＝ １２３４５６) return;`,
			long + `if (password === "hardcoded-secret") return;`,
			`if (ｐａｓｓｗｏｒｄ ＝＝＝ "hardcoded-secret") return;`,
			`if (ｐａｓｓｗｏｒｄ ＝＝＝ "ｓｅｃｒｅｔ１２３") return;`,
			`if (apiKey === "hardcoded-secret") return;`,
			`if (token === "Bearer abcdefghijklmnop") return;`,
			`if (password === sk-1234567890abcdef) return;`,
			`if (password === config.password ?? "backup value") return;`,
			`TOKEN==abc`,
			`TOKEN==123456`,
			long + `TOKEN==abc`,
		} {
			checkCredentialRequestUnchanged(t, e.Match(1, "m"), contextPayload(t, text))
		}
		check := func(raw []byte, path, kind, value string) {
			t.Helper()
			p := e.Match(1, "m")
			text := gjson.GetBytes(raw, path).Str
			out := inspect(t, p, string(raw))
			if p.Counts[kind] != 1 || p.trail == nil || len(p.trail.hits) != 1 || p.trail.hits[0].Count != 1 || p.trail.hits[0].Offset != strings.Index(text, value) {
				t.Fatalf("incorrect audit of %q: %v", text, p.Counts)
			}
			if mode == "observe" {
				if !bytes.Equal(raw, out) {
					t.Fatal("observe changed payload")
				}
			} else if tag := p.copies[value].tag; tag == "" || gjson.GetBytes(out, path).Str != strings.Replace(text, value, tag, 1) {
				t.Fatalf("wrong masking span for %q", text)
			}
			if checked, err := p.Recheck(t.Context(), out, "", 1, "m"); err != nil || !bytes.Equal(checked, out) {
				t.Fatalf("recheck changed payload: %v", err)
			}
		}
		for _, value := range []string{
			"backup value",
			"account.password",
			"response.accessToken",
			"hardcoded-secret",
			"account.test123",
			"session.csrfToken",
			"123",
			"Show access token",
			"Some other phrase",
			"unfinished",
			`one \"two\" three`,
			"two words",
		} {
			text := `password = "` + value + `"`
			raw := mustJSON(t, map[string]any{"messages": []map[string]string{{"role": "tool", "content": text}}})
			check(raw, "messages.0.content", "SECRET", value)
		}
		for _, value := range []string{"=abc", "abc123"} {
			check(contextPayload(t, "https://example.test/?token="+value), "content", "TOKEN", value)
		}
	}
}

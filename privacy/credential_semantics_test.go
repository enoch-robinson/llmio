package privacy

import (
	"bytes"
	"encoding/json"
	"maps"
	"strings"
	"testing"

	"github.com/tidwall/gjson"
)

func TestCredentialAssignmentSemantics(t *testing.T) {
	for _, mode := range []string{"observe", "enforce"} {
		cfg := policy()
		cfg.Mode = mode
		e, err := Compile(Config{
			Policies: []Policy{cfg}, RetentionDays: 30,
			Audit: AuditSettings{Level: "details", Days: 1},
		}, 1)
		if err != nil {
			t.Fatal(err)
		}
		for _, tc := range []struct{ name, text, sensitive string }{
			{"labels", `"Hide access token": "Show access token"`, ""},
			{"other labels", `"Reveal account password": "Conceal account password"`, ""},
			{"indexed labels", strings.Repeat("line\n", 500) + `"Reveal account password": "Conceal account password",`, ""},
			{"private member", `this.#csrfToken = session.csrfToken;`, ""},
			{"private no semicolon", `this.#csrfToken = session.csrfToken`, ""},
			{"other receiver", `client.accessToken = response.accessToken;`, ""},
			{"no semicolon member", `client.accessToken = response.accessToken`, ""},
			{"function member", "function sync(client, response) {\n  client.accessToken = response.accessToken\n}", ""},
			{"function property", "function sync(client, account) {\n  client.password = account.password\n}", ""},
			{"python member", "def sync(client, response):\n    client.access_token = response.access_token", ""},
			{"python property", "def sync(client, account):\n    client.password = account.password", ""},
			{"adjacent code", "const client = makeClient()\nclient.access_token = response.access_token", ""},
			{"python adjacent code", "client = build_client()\nclient.password = account.password", ""},
			{"indexed member", strings.Repeat("line\n", 500) + `client.accessToken=response.accessToken;`, ""},
			{"fallback", `client.accessToken = response.accessToken ?? "backup value";`, "backup value"},
			{"no semicolon fallback", "function sync(client, response) {\n  client.accessToken = response.accessToken ?? \"backup value\"\n}", "backup value"},
			{"properties", `service.password=account.password`, "account.password"},
			{"spaced properties", `service.password = account.password`, "account.password"},
			{"indented properties", `  service.password = account.password`, "account.password"},
			{"neighbor equality", "digest = abc==\nservice.password = account.password", "account.password"},
			{"neighbor brace", "region = {\nservice.password = account.password", "account.password"},
			{"trailing brace", "service.password = account.password\nregion = {}", "account.password"},
			{"unrelated call", "note = word()\nservice.password = account.password", "account.password"},
			{"compact member", `client.accessToken=response.accessToken`, "response.accessToken"},
			{"hardcoded member", `client.accessToken = "hardcoded-secret"`, "hardcoded-secret"},
			{"python literal", "def sync(client):\n    client.password = 'hardcoded-secret'", "hardcoded-secret"},
			{"different field", `service.password = account.test123;`, "account.test123"},
			{"literal", `this.#csrfToken = "session.csrfToken";`, "session.csrfToken"},
			{"dotenv", `TOKEN=session.csrfToken`, "session.csrfToken"},
			{"short", `password = "123"`, "123"},
			{"phrase", `"password": "Show access token"`, "Show access token"},
			{"field", `"access_token": "Show access token"`, "Show access token"},
			{"different subject", `"Current access token": "Some other phrase"`, "Some other phrase"},
			{"unterminated", `token = "unfinished`, "unfinished"},
			{"escaped", `password = "one \"two\" three"`, `one \"two\" three`},
			{"mixed", "this.#csrfToken = session.csrfToken;\nconst password = 'two words';", "two words"},
		} {
			t.Run(mode+"/"+tc.name, func(t *testing.T) {
				raw, err := json.Marshal(map[string]any{"messages": []map[string]string{{"role": "tool", "content": tc.text}}})
				if err != nil {
					t.Fatal(err)
				}
				p := e.Match(1, "m")
				out, err := p.Inspect(t.Context(), raw)
				if err != nil {
					t.Fatal(err)
				}
				if tc.sensitive == "" {
					if len(p.Counts) != 0 || p.trail != nil || !bytes.Equal(raw, out) {
						t.Errorf("unexpected detection: %v", p.Counts)
					}
					return
				}
				if p.Counts["SECRET"] != 1 {
					t.Errorf("want one credential, got %v", p.Counts)
				}
				if p.trail == nil || len(p.trail.hits) != 1 || p.trail.hits[0].Count != 1 ||
					p.trail.hits[0].Offset != strings.Index(tc.text, tc.sensitive) {
					t.Error("expected a single audit hit at the literal value")
				}
				if mode == "observe" {
					if !bytes.Equal(raw, out) {
						t.Error("observe changed payload")
					}
					return
				}
				got := gjson.GetBytes(out, "messages.0.content").String()
				if tag := p.known[tc.sensitive]; tag == "" || got != strings.Replace(tc.text, tc.sensitive, tag, 1) {
					t.Error("wrong masking span")
				}
				if checked, err := p.Recheck(t.Context(), out, "", 1, "m"); err != nil || !bytes.Equal(checked, out) {
					t.Errorf("recheck changed payload: %v", err)
				}
			})
		}
	}
}

func TestCredentialSourceComparisons(t *testing.T) {
	long := strings.Repeat("line\n", 500)
	for _, mode := range []string{"observe", "enforce"} {
		cfg := policy()
		cfg.Mode = mode
		e, err := Compile(Config{
			Policies: []Policy{cfg}, RetentionDays: 30,
			Audit: AuditSettings{Level: "details", Days: 1},
		}, 1)
		if err != nil {
			t.Fatal(err)
		}
		for _, tc := range []struct {
			name      string
			text      string
			sensitive string
			counts    map[string]int
		}{
			{"short equality", "if (password === undefined) return;", "", nil},
			{"short loose equality", "if (password == undefined) return;", "", nil},
			{"apiKey comparison", "if (apiKey === undefined) return;", "", nil},
			{"unspaced condition", "if(password===undefined)return;", "", nil},
			{"python comparison", "if password == None:\n    return", "", nil},
			{"property comparison", "if (config.password === expected.password) return;", "", nil},
			{"long indexed", long + "if (password === undefined) return;", "", nil},
			{"long apiKey", long + "if (apiKey === undefined) return;", "", nil},
			{"fullwidth", "ｉｆ (ｐａｓｓｗｏｒｄ ＝＝＝ ｕｎｄｅｆｉｎｅｄ) return;", "", nil},
			{"long fullwidth", long + "ｉｆ (ｐａｓｓｗｏｒｄ ＝＝＝ ｕｎｄｅｆｉｎｅｄ) return;", "", nil},
			{"literal equality", `if (password === "hardcoded-secret") return;`, "hardcoded-secret", map[string]int{"SECRET": 1}},
			{"literal loose equality", `if (password == 'hardcoded-secret') return;`, "hardcoded-secret", map[string]int{"SECRET": 1}},
			{"literal no spaces", `if(password==="hardcoded-secret")return;`, "hardcoded-secret", map[string]int{"SECRET": 1}},
			{"numeric equality", `if(password===123456)return;`, "123456", map[string]int{"SECRET": 1}},
			{"numeric loose equality", `if (password == 123456) return;`, "123456", map[string]int{"SECRET": 1}},
			{"numeric punctuation", `if (password === (123456)) return;`, "123456", map[string]int{"SECRET": 1}},
			{"long numeric", long + `if (password == 123456) return;`, "123456", map[string]int{"SECRET": 1}},
			{"fullwidth numeric", `if (ｐａｓｓｗｏｒｄ ＝＝＝ １２３４５６) return;`, "１２３４５６", map[string]int{"SECRET": 1}},
			{"long literal", long + `if (password === "hardcoded-secret") return;`, "hardcoded-secret", map[string]int{"SECRET": 1}},
			{"fullwidth literal", `if (ｐａｓｓｗｏｒｄ ＝＝＝ "hardcoded-secret") return;`, "hardcoded-secret", map[string]int{"SECRET": 1}},
			{"fullwidth literal value", `if (ｐａｓｓｗｏｒｄ ＝＝＝ "ｓｅｃｒｅｔ１２３") return;`, "ｓｅｃｒｅｔ１２３", map[string]int{"SECRET": 1}},
			{"apiKey literal", `if (apiKey === "hardcoded-secret") return;`, "hardcoded-secret", map[string]int{"API_KEY": 1, "SECRET": 1}},
			{"independent bearer", `if (token === "Bearer abcdefghijklmnop") return;`, "Bearer abcdefghijklmnop", map[string]int{"SECRET": 1, "TOKEN": 1}},
			{"independent provider key", `if (password === sk-1234567890abcdef) return;`, "sk-1234567890abcdef", map[string]int{"API_KEY": 1}},
			{"comparison fallback", `if (password === config.password ?? "backup value") return;`, "backup value", map[string]int{"SECRET": 1}},
			{"compact config", `TOKEN==abc`, "=abc", map[string]int{"SECRET": 1}},
			{"compact numeric", `TOKEN==123456`, "=123456", map[string]int{"SECRET": 1}},
			{"long compact config", long + `TOKEN==abc`, "=abc", map[string]int{"SECRET": 1}},
			{"url query", `https://example.test/?token==abc`, "=abc", map[string]int{"SECRET": 1}},
			{"url query plain", `https://example.test/?token=abc123`, "abc123", map[string]int{"SECRET": 1}},
		} {
			t.Run(mode+"/"+tc.name, func(t *testing.T) {
				raw := contextPayload(t, tc.text)
				p := e.Match(1, "m")
				out := inspect(t, p, string(raw))
				if !maps.Equal(p.Counts, tc.counts) {
					t.Errorf("counts = %v, want %v", p.Counts, tc.counts)
				}
				if tc.sensitive == "" {
					if p.trail != nil || !bytes.Equal(raw, out) {
						t.Error("unexpected detection or change")
					}
					return
				}
				offset := strings.Index(tc.text, tc.sensitive)
				if offset < 0 {
					t.Fatalf("sensitive value %q missing from fixture", tc.sensitive)
				}
				if len(tc.counts) == 1 && tc.counts["SECRET"] == 1 {
					if p.trail == nil || len(p.trail.hits) != 1 || p.trail.hits[0].Count != 1 || p.trail.hits[0].Offset != offset {
						t.Error("expected a single audit hit at the literal value")
					}
				}
				if mode == "observe" {
					if !bytes.Equal(raw, out) {
						t.Error("observe changed payload")
					}
					return
				}
				got := gjson.GetBytes(out, "content").String()
				if tag := p.known[tc.sensitive]; tag == "" || got != strings.Replace(tc.text, tc.sensitive, tag, 1) {
					t.Error("wrong masking span")
				}
				if checked, err := p.Recheck(t.Context(), out, "", 1, "m"); err != nil || !bytes.Equal(checked, out) {
					t.Errorf("recheck changed payload: %v", err)
				}
			})
		}
	}
}

func TestCredentialQuotedBearer(t *testing.T) {
	const secret = "abcdefghijklmnop"
	for _, mode := range []string{"observe", "enforce"} {
		for _, text := range []string{
			`token = "Bearer ` + secret + `"`,
			strings.Repeat("line\n", 500) + `token = "Bearer ` + secret + `"`,
			`token = "Ｂｅａｒｅｒ ` + secret + `"`,
		} {
			cfg := policy()
			cfg.Mode = mode
			e, err := Compile(Config{Policies: []Policy{cfg}, RetentionDays: 30}, 1)
			if err != nil {
				t.Fatal(err)
			}
			raw, err := json.Marshal(map[string]any{"messages": []map[string]string{{"role": "tool", "content": text}}})
			if err != nil {
				t.Fatal(err)
			}
			p := e.Match(1, "m")
			out, err := p.Inspect(t.Context(), raw)
			if err != nil {
				t.Fatal(err)
			}
			if p.Counts["SECRET"] != 1 || p.Counts["TOKEN"] != 1 || len(p.Counts) != 2 {
				t.Errorf("%s: want one SECRET and one TOKEN, got %v", mode, p.Counts)
			}
			if mode == "observe" {
				if !bytes.Equal(raw, out) {
					t.Error("observe changed payload")
				}
				continue
			}
			if bytes.Contains(out, []byte(secret)) {
				t.Errorf("%s: inner bearer value exposed: %s", mode, out)
			}
			if checked, err := p.Recheck(t.Context(), out, "", 1, "m"); err != nil || !bytes.Equal(checked, out) {
				t.Errorf("recheck changed payload: %v", err)
			}
		}
	}

	// Allowing the complete quoted value must not disable protection of the
	// inner bearer value under an independent policy.
	cfg := policy()
	cfg.Allow = map[string][]string{"SECRET": {"Bearer " + secret}}
	cfg.Actions = map[string]Action{"SECRET": {Action: "block"}, "TOKEN": {Action: "warn"}}
	e, err := Compile(Config{Policies: []Policy{cfg}, RetentionDays: 30}, 1)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(map[string]any{"messages": []map[string]string{{"role": "tool", "content": `token = "Bearer ` + secret + `"`}}})
	if _, err := e.Match(1, "m").Inspect(t.Context(), raw); err != Blocked {
		t.Errorf("allowed full value disabled inner credential protection: %v", err)
	}

	// The independent TOKEN detector remains authoritative.
	cfg = policy()
	cfg.Actions = map[string]Action{"TOKEN": {Action: "block"}}
	e, err = Compile(Config{Policies: []Policy{cfg}, RetentionDays: 30}, 1)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.Match(1, "m").Inspect(t.Context(), raw); err != Blocked {
		t.Errorf("quoted Bearer lost independent TOKEN blocking: %v", err)
	}
}

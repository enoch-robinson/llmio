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
				p := e.Match(1, "m")
				checkCredentialDisplay(t, p, tc.text, tc.sensitive, "SECRET")
				// Exercise request auditing separately on a parsed literal.
				text := tc.text
				if tc.sensitive != "" {
					text = `password = "` + tc.sensitive + `"`
				}
				raw, err := json.Marshal(map[string]any{"messages": []map[string]string{{"role": "tool", "content": text}}})
				if err != nil {
					t.Fatal(err)
				}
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
					p.trail.hits[0].Offset != strings.Index(text, tc.sensitive) {
					t.Error("expected a single audit hit at the literal value")
				}
				if mode == "observe" {
					if !bytes.Equal(raw, out) {
						t.Error("observe changed payload")
					}
					return
				}
				got := gjson.GetBytes(out, "messages.0.content").String()
				if tag := p.known[tc.sensitive]; tag == "" || got != strings.Replace(text, tc.sensitive, tag, 1) {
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
				checkCredentialDisplay(t, p, tc.text, tc.sensitive, "")
				counts := map[string]int{}
				for _, hit := range credentialDisplayHits(t, p, tc.text, "content") {
					counts[hit.kind]++
				}
				if !maps.Equal(counts, tc.counts) {
					t.Errorf("display hits = %v, want %v", counts, tc.counts)
				}
				if strings.HasPrefix(tc.text, "https://") {
					out := inspect(t, p, string(raw))
					if p.Counts["TOKEN"] != 1 || p.trail == nil || len(p.trail.hits) != 1 || p.trail.hits[0].Offset != strings.Index(tc.text, tc.sensitive) {
						t.Fatal("wrong parsed URL audit")
					}
					tag := p.known[tc.sensitive]
					if mode == "observe" && !bytes.Equal(raw, out) || mode == "enforce" && (tag == "" || gjson.GetBytes(out, "content").Str != strings.Replace(tc.text, tc.sensitive, tag, 1)) {
						t.Fatalf("wrong URL policy: %s", out)
					}
					if checked, err := p.Recheck(t.Context(), out, "", 1, "m"); err != nil || !bytes.Equal(checked, out) {
						t.Fatalf("URL recheck: %s %v", checked, err)
					}
				} else {
					checkCredentialRequestUnchanged(t, p, raw)
				}
			})
		}
	}
}

func TestCredentialQuotedBearer(t *testing.T) {
	const secret = "abcdefghijklmnop"
	for _, mode := range []string{"observe", "enforce"} {
		cfg := policy()
		cfg.Mode = mode
		e := engineFor(t, cfg)
		for _, text := range []string{
			`token = "Bearer ` + secret + `"`,
			strings.Repeat("line\n", 500) + `token = "Bearer ` + secret + `"`,
			`token = "Ｂｅａｒｅｒ ` + secret + `"`,
		} {
			p := e.Match(1, "m")
			full := strings.Split(text, `"`)[1]
			checkCredentialDisplay(t, p, text, full, "MIXED")
		}
		p := e.Match(1, "m")
		raw := []byte(`{"messages":[{"role":"tool","authorization":"Bearer ` + secret + `"}]}`)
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

	// Allowing the complete quoted value must not disable protection of the
	// inner bearer value under an independent policy.
	cfg := policy()
	cfg.Allow = map[string][]string{"SECRET": {"Bearer " + secret}}
	cfg.Actions = map[string]Action{"SECRET": {Action: "block"}, "TOKEN": {Action: "block"}}
	e, err := Compile(Config{Policies: []Policy{cfg}, RetentionDays: 30}, 1)
	if err != nil {
		t.Fatal(err)
	}
	raw := []byte(`{"messages":[{"role":"tool","authorization":"Bearer ` + secret + `"}]}`)
	if _, err := e.Match(1, "m").Inspect(t.Context(), raw); err != Blocked {
		t.Errorf("allowed full value disabled inner credential protection: %v", err)
	}

	// The independent TOKEN detector remains authoritative.
	cfg = policy()
	cfg.Actions = map[string]Action{"TOKEN": {Action: "block"}, "SECRET": {Action: "warn"}}
	e, err = Compile(Config{Policies: []Policy{cfg}, RetentionDays: 30}, 1)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.Match(1, "m").Inspect(t.Context(), raw); err != Blocked {
		t.Errorf("quoted Bearer lost independent TOKEN blocking: %v", err)
	}
}

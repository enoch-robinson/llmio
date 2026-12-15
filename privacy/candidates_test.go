package privacy

import (
	"bytes"
	"encoding/json"
	"maps"
	"strings"
	"testing"
)

// An index may reject impossible matches only. Compare actual detected
// values and counts, not the randomized tags or the order of map iteration.
func TestDenseCandidatesMatchShortInput(t *testing.T) {
	e := engineFor(t, policy())
	for _, sample := range []string{
		`Clé d’API : demo1234`,
		`The token is AbCd123456789012`,
		`"AbCd123456789012" is the api key`,
		`?api_key=alpha()&token=config.token`,
		`api_key: "config.token"`,
		`api_key = os.getenv("SERVICE", "fallback-456")`,
		`token = getToken() || "demo-123"`,
		`api_key := "test-developer-value"`,
		"password = 'sample secret'",
		"token\t (aBcD1234567890)",
		"fetch_token(); token() token(sk-Abcd)",
		"api_key() secret_key() secret_key(sk-Abcd)",
		"secret_key   (ghp_ABC12345)",
		`credential = String::from("value-with-dashes")`,
		`API key: Bearer sk-12345678`,
		`sk-12345678`,
		`IBANDE57123456781234567890`,
		`IBANIT00A1234567890123456789012`,
		`SSN: ***-**-1234`,
		`Phone: 1234-5678`,
		`birthday: 2000年1月2日`,
		"name,api_key\nQA,abc-987654",
	} {
		base := e.Match(1, "m")
		inspect(t, base, string(contextPayload(t, sample)))
		if len(base.known) == 0 {
			t.Errorf("empty reference result for %s", sample)
			continue
		}
		for _, n := range []int{64, 65, 160} {
			prefix := strings.Repeat("let credential = seeded_state(); api_key: String, token = config.token;\n", n)
			p := e.Match(1, "m")
			inspect(t, p, string(contextPayload(t, prefix+sample)))
			if !maps.Equal(p.Counts, base.Counts) || len(p.known) != len(base.known) {
				t.Errorf("%s n=%d counts %v vs %v", sample, n, p.Counts, base.Counts)
			}
			for value := range base.known {
				if p.known[value] == "" {
					t.Errorf("lost span for %s", sample)
				}
			}
		}
	}
}

func TestRepeatedFieldsRemainIndependent(t *testing.T) {
	text := strings.Repeat("let credential = seeded_state(); ", 24)
	raw, _ := json.Marshal(map[string]any{"messages": []map[string]string{{"content": text}, {"content": text}, {"secret": text}}})
	p := engineFor(t, policy()).Match(1, "m")
	out := inspect(t, p, string(raw))
	if p.Counts["SECRET"] != 1 || bytes.Contains(out, []byte(text)) || p.Masked != 3 {
		t.Fatal("field key or propagation lost", p.Counts, p.Masked)
	}
	cfg := policy()
	email := strings.Repeat("ordinary ", 100) + "a@example.org"
	cfg.Mode = "observe"
	p = engineFor(t, cfg).Match(1, "m")
	raw, _ = json.Marshal(map[string]any{"messages": []map[string]string{{"content": email}, {"content": email}}})
	if !bytes.Equal(inspect(t, p, string(raw)), raw) || p.Counts["EMAIL"] != 2 {
		t.Fatal("repeated observations lost", p.Counts)
	}
}

func FuzzPrivacyCandidateFilters(f *testing.F) {
	for _, seed := range []string{"A,Password,B", `token = config.token`, `sk-12345678`, "DE57123456781234567890", "SSN: ***-**-1234", "Phone: 1234-5678", "birthday: 2000年1月2日", "IT00A1234567890123456789012", "api_key: String,"} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, text string) {
		if len(text) > 8192 {
			return
		}
		if !possibleHeader(text) && strings.ContainsAny(text, ",;\t") && (headerCredential.MatchString(text) || headerPersonal.MatchString(text)) {
			t.Fatal("header")
		}
		dense, bank := numericCandidates(text)
		if !bank && (iban.MatchString(text) || bankRecord.MatchString(text)) {
			t.Fatal("bank")
		}
		if !dense && (phone.MatchString(text) || identity.MatchString(text) || birth.MatchString(text) || card.MatchString(text) || !strings.Contains(text, "*") && ssn.MatchString(text)) {
			t.Fatal("number")
		}
		if !providerPayload(text) && api.MatchString(text) {
			t.Fatal("provider")
		}
	})
}

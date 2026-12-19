package privacy

import (
	"bytes"
	"maps"
	"testing"
)

func TestPrivacyExactCredentialEvidence(t *testing.T) {
	cfg := policy()
	cfg.Tools = []Permission{{"lookup", "/query", "API_KEY"}, {"lookup", "/query", "SECRET"}, {"lookup", "/query", "TOKEN"}}
	const key = "ghp_mYk9rZnuQ9"
	for _, tc := range []struct {
		name, doc string
		want      map[string]int
	}{
		{"fast", `{"content":"api_key='` + key + `'; password='` + key + `'"}`, map[string]int{"API_KEY": 1, "SECRET": 1}},
		{"same literal", `{"a":"` + key + `","api_key":"` + key + `","password":"` + key + `","copy":"` + key + `"}`, map[string]int{"API_KEY": 1, "SECRET": 1}},
		{"two categories across fields", `{"password":"Zt72XpLn","api_key":"Zt72XpLn"}`, map[string]int{"SECRET": 1, "API_KEY": 1}},
		{"joined", `{"content":[{"type":"text","text":"api_key='ghp_mY"},{"type":"text","text":"k9rZnuQ9'; password='` + key + `'"}]}`, map[string]int{"API_KEY": 1, "SECRET": 1}},
		{"three kinds", `{"api_key":"` + key + `","password":"` + key + `","content":"Authorization: Bearer ` + key + `"}`, map[string]int{"API_KEY": 1, "SECRET": 1, "TOKEN": 1}},
		{"partial", `{"authorization":"Bearer ` + key + `"}`, nil},
		{"personal", `{"api_key":"person@example.com"}`, nil},
		{"conflict before", `{"password":"person@example.com","api_key":"person@example.com"}`, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := engineFor(t, cfg).Match(1, "m")
			inspect(t, p, tc.doc)
			if got := p.MaskedCredentialCounts(); !maps.Equal(got, tc.want) {
				t.Errorf("masked classes %v, want %v", got, tc.want)
			}
			if len(p.active) != 1 {
				t.Fatalf("want one masked value, got %d", len(p.active))
			}
			for tag, s := range p.active {
				if s.Kind != "MIXED" {
					t.Fatal("lost MIXED restriction")
				}
				raw := []byte(`{"choices":[{"message":{"tool_calls":[{"function":{"name":"lookup","arguments":"{\"query\":\"` + tag + `\"}"}}]}}]}`)
				out, err := p.Restore(raw)
				if err != nil || !bytes.Equal(out, raw) {
					t.Errorf("mixed credential restored to tool: %v", err)
				}
			}
		})
	}
}

func TestPrivacyExactCredentialExceptions(t *testing.T) {
	cfg := policy()
	cfg.Allow = map[string][]string{"SECRET": {"sample123"}}
	cfg.Actions = map[string]Action{"TOKEN": {Action: "warn"}}
	p := engineFor(t, cfg).Match(1, "m")
	inspect(t, p, `{"password":"sample123","api_key":"sample123","content":"Authorization: Bearer ghp_D2t9men8kLx4","other":{"api_key":"ghp_D2t9men8kLx4"}}`)
	if got := p.MaskedCredentialCounts(); !maps.Equal(got, map[string]int{"API_KEY": 2}) {
		t.Errorf("included exempt or warn-only hit: %v", got)
	}
}

package privacy

import (
	"bytes"
	"strings"
	"testing"

	"github.com/tidwall/gjson"
)

func checkAPIKeyRoundTrip(t *testing.T, p *Plan, value string) {
	t.Helper()
	raw := mustJSON(t, map[string]string{"api_key": value})
	out := inspect(t, p, string(raw))
	tag := p.copies[value].tag
	if tag == "" || p.values[tag].Kind != "API_KEY" || p.Counts["API_KEY"] != 1 || gjson.GetBytes(out, "api_key").Str != tag {
		t.Fatalf("wrong API_KEY span or count: %v", p.Counts)
	}
	if restoreContent(t, p, tag) != value {
		t.Error("API_KEY round trip failed")
	}
}

func TestPrivacyAPIKeyAssignmentActions(t *testing.T) {
	for _, kind := range []string{"API_KEY", "SECRET"} {
		cfg := policy()
		cfg.Actions = map[string]Action{kind: {Action: "block"}}
		e := engineFor(t, cfg)
		for _, raw := range []string{
			`{"content":"api_key: AB12CD34"}`,
			`{"content":"Service_API_KEY=\"test key\""}`,
			`{"content":"apiKey=AB12CD34"}`,
			`{"content":"api-key: AB12CD34"}`,
		} {
			p := e.Match(1, "m")
			checkCredentialRequestUnchanged(t, p, []byte(raw))
		}
		for _, raw := range []string{`{"content":"Authorization: ApiKey AB12CD34"}`, `{"authorization":"ApiKey AB12CD34"}`} {
			if _, err := e.Match(1, "m").Inspect(t.Context(), []byte(raw)); err != Blocked {
				t.Errorf("%s: %s: %v", kind, raw, err)
			}
		}
		_, err := e.Match(1, "m").Inspect(t.Context(), []byte(`{"api-key":"AB12CD34"}`))
		if kind == "API_KEY" && err != Blocked || kind == "SECRET" && err != nil {
			t.Errorf("wrong structured field action for %s: %v", kind, err)
		}
	}
	cfg := policy()
	cfg.Tools = []Permission{{"lookup", "/query", "API_KEY"}, {"lookup", "/query", "SECRET"}}
	p := engineFor(t, cfg).Match(1, "m")
	const key = "AKIA" + "0123456789ABCDEF"
	const header = "ApiKey " + key
	inspect(t, p, `{"authorization":"`+header+`"}`)
	k := p.values[p.copies[header].tag].Kind
	if k != "MIXED" || p.AllowsTool("lookup", "/query", k) {
		t.Fatal("overlap changed tool permissions")
	}
}

func TestPrivacyExplicitAPIKeyValues(t *testing.T) {
	const key = "AB12CD34"
	for _, value := range []string{key, "demo secret.|", "a2V5OnNlY3JldA==", "AKIA" + strings.Repeat("DEMO", 4), `ghp\_abCD12\_34567`, `sk-AbC12\_DeF567`, "demo98765|part"} {
		checkAPIKeyRoundTrip(t, engineFor(t, policy()).Match(1, "m"), value)
	}
	for _, name := range []string{"API Key", `api\_key`} {
		raw := mustJSON(t, map[string]string{name: key})
		p := engineFor(t, policy()).Match(1, "m")
		if out := inspect(t, p, string(raw)); p.copies[key].tag == "" || p.Counts["API_KEY"] == 0 || bytes.Contains(out, []byte(key)) {
			t.Errorf("unprotected field %q", name)
		}
	}
	for _, text := range []string{`API Key "name" is a column`, `API key is required`, `API key is not "different"`, `API keys are "optional"`, `:59A:AB12CD34`, `RAPIDS/AB12CD34`, `: GBP` + "\n: AB12CD34"} {
		raw := contextPayload(t, text)
		if out := inspect(t, engineFor(t, policy()).Match(1, "m"), string(raw)); !bytes.Equal(out, raw) {
			t.Errorf("unexpected match %q", text)
		}
	}
}

func TestAuthorizationValuePropagation(t *testing.T) {
	for _, scheme := range []string{"Bearer", "Basic", "ApiKey"} {
		t.Run(scheme, func(t *testing.T) {
			const value = "ZGVtbzpvbmx5"
			header := scheme + " " + value
			raw := `{"before":"` + value + `","headers":{"Authorization":"` + header + `"},"after":"copy ` + value + `"}`
			kind := "TOKEN"
			if scheme == "ApiKey" {
				kind = "API_KEY"
			}
			checkAuthorizationCopies(t, raw, header, value, kind, "result")
		})
	}
}

func TestQuotedBearerProtectionBoundary(t *testing.T) {
	const value = "syntheticBearerValue42"
	text := value + ` password: "Bearer ` + value + `" ` + value
	full := "Bearer " + value
	raw := []byte(`{"before":"` + value + `","authorization":"` + full + `","after":"` + value + `"}`)

	cfg := policy()
	cfg.Actions = map[string]Action{"TOKEN": {Action: "warn"}}
	p := engineFor(t, cfg).Match(1, "m")
	original := contextPayload(t, text)
	checkCredentialRequestUnchanged(t, p, original)
	out := inspect(t, p, string(raw))
	if tag := p.copies[full].tag; tag == "" || bytes.Contains(out, []byte(full)) {
		t.Fatalf("quoted Bearer escaped masking: %s", out)
	}

	cfg.Allow = map[string][]string{"SECRET": {full}}
	cfg.Actions = nil
	p = engineFor(t, cfg).Match(1, "m")
	out = inspect(t, p, string(raw))
	inner := p.copies[value].tag
	if inner == "" || p.values[inner].Kind != "TOKEN" {
		t.Fatalf("allowed full value exposed inner value: %s", out)
	}
	if string(out) != strings.ReplaceAll(string(raw), value, inner) {
		t.Fatalf("inner value did not propagate to copies: %s", out)
	}

	split := []byte(`{"content":[{"text":"password: \""},{"text":"` + full + `"},{"text":"\""}]}`)
	p = engineFor(t, cfg).Match(1, "m")
	checkCredentialRequestUnchanged(t, p, split)
	// An exception for the complete header must not apply to the payload.
	cfg.Allow = nil
	cfg.FieldAllow = []FieldException{{"header", "SECRET", "/content/1/authorization", full}}
	blocks := `{"content":[{"text":"password: \""},{"authorization":"` + full + `"},{"text":"\""}]}`
	p = engineFor(t, cfg).Match(1, "m")
	out = inspect(t, p, blocks)
	if tag := p.copies[value].tag; tag == "" || gjson.GetBytes(out, "content.1.authorization").Str != "Bearer "+tag {
		t.Error("whole-block exception changed inner credential protection")
	}

	for _, action := range []string{"mask", "warn", "block"} {
		cfg := policy()
		cfg.Actions = map[string]Action{"TOKEN": {Action: "block"}, "SECRET": {Action: action}}
		if action == "block" {
			cfg.Allow = map[string][]string{"SECRET": {full}}
		}
		e := engineFor(t, cfg)
		for _, doc := range [][]byte{raw, []byte(`{"messages":[{"role":"tool","authorization":"` + full + `"}]}`)} {
			if _, err := e.Match(1, "m").Inspect(t.Context(), doc); err != Blocked {
				t.Fatalf("SECRET %s disabled independent TOKEN block: %v", action, err)
			}
		}
	}
}

func TestPrivacyAPIKeySchemePolicies(t *testing.T) {
	for _, text := range []string{"Authorization: ApiKey\nHost: localhost", "authorization: apikeys AB12CD34", "password=ApiKey AB12CD34", "authorization: ApiKey", "authorization: Bearer AB12CD34"} {
		raw := contextPayload(t, text)
		p := engineFor(t, policy()).Match(1, "m")
		if text == "authorization: Bearer AB12CD34" {
			inspect(t, p, string(raw))
			if p.Counts["TOKEN"] != 1 || len(p.Counts) != 1 || p.copies["AB12CD34"].tag == "" {
				t.Error(p.Counts)
			}
		} else {
			checkCredentialRequestUnchanged(t, p, raw)
		}
	}
}

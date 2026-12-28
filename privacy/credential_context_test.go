package privacy

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/tidwall/gjson"
)

// Preserve literal '&' so query separators stay unescaped on the wire.
func contextPayload(t *testing.T, text string) []byte {
	t.Helper()
	var b bytes.Buffer
	encoder := json.NewEncoder(&b)
	encoder.SetEscapeHTML(false)
	requireNoError(t, encoder.Encode(map[string]string{"content": text}))
	return b.Bytes()
}

func checkCredentialRequestUnchanged(t *testing.T, p *Plan, raw []byte) {
	t.Helper()
	out, err := p.Inspect(t.Context(), raw)
	if err != nil || !bytes.Equal(out, raw) || len(p.Counts) != 0 || len(p.copies) != 0 || p.Masked != 0 || p.trail != nil {
		t.Fatalf("unexpected request detection: %v %v", p.Counts, err)
	}
	checked, err := p.Recheck(t.Context(), out, "", 1, "m")
	if err != nil || !bytes.Equal(checked, raw) || len(p.Counts) != 0 {
		t.Fatalf("unexpected recheck detection: %v %v", p.Counts, err)
	}
}

func TestPrivacyCredentialQueryActions(t *testing.T) {
	for _, fill := range []string{"", strings.Repeat("plain ", 700)} {
		const url = "/v1?api_key=first123&api_key=next456&token=last789&password=first%26v2&api_secret=second&lang=zh"
		p := engineFor(t, policy()).Match(1, "m")
		relative := contextPayload(t, fill+url)
		checkCredentialRequestUnchanged(t, p, relative)
		raw := contextPayload(t, fill+"\nhttps://example.test"+url)
		out := inspect(t, p, string(raw))
		for _, value := range []string{"first123", "next456", "last789", "first%26v2", "second"} {
			if p.copies[value].tag == "" {
				t.Errorf("missing query value %q", value)
			}
		}
		if len(p.copies) != 6 || p.copies["first&v2"].alias != "MIXED" || !strings.HasSuffix(gjson.GetBytes(out, "content").Str, "&lang=zh") {
			t.Errorf("wrong query spans %v", p.Counts)
		}
		for _, kind := range []string{"API_KEY", "TOKEN"} {
			cfg := policy()
			cfg.Allow = map[string][]string{kind: {"first123"}}
			cfg.Actions = map[string]Action{kind: {Action: "block"}}
			if _, err := engineFor(t, cfg).Match(1, "m").Inspect(t.Context(), raw); err != Blocked {
				t.Errorf("%s: %v", kind, err)
			}
		}
	}
}

func TestPrivacyCredentialContextPolicy(t *testing.T) {
	cfg := policy()
	cfg.Actions = map[string]Action{"TOKEN": {Action: "block"}}
	e := engineFor(t, cfg)
	for _, raw := range []string{
		`{"cookie":"lang=en; sid=session42"}`,
		`{"Set-Cookie":"__Host-session=quoted42; Secure"}`,
		`{"content":"coOKie: theme=dark; SID=session42; lang=en"}`,
	} {
		p := e.Match(1, "m")
		checkCredentialRequestUnchanged(t, p, []byte(raw))
	}
	if _, err := e.Match(1, "m").Inspect(t.Context(), contextPayload(t, "Authorization: Bearer session42")); err != Blocked {
		t.Fatal(err)
	}
	cfg = policy()
	cfg.Actions = map[string]Action{"API_KEY": {Action: "block"}}
	e = engineFor(t, cfg)
	for _, text := range []string{"API_KEY=${CONFIG:-demo456}", `API_KEY=${KEY-"abc xyz"}`, `API_KEY="${KEY}"`, "API_KEY=YES"} {
		raw := contextPayload(t, text)
		p := e.Match(1, "m")
		if text == `API_KEY="${KEY}"` {
			if _, err := p.Inspect(t.Context(), raw); err != Blocked {
				t.Errorf("parsed quoted literal: %v", err)
			}
		} else {
			checkCredentialRequestUnchanged(t, p, raw)
		}
		parsed := mustJSON(t, map[string]string{"api_key": text})
		if _, err := e.Match(1, "m").Inspect(t.Context(), parsed); err != Blocked {
			t.Errorf("missed block: %s", text)
		}
	}
}

func TestPrivacyCredentialColumnRecheck(t *testing.T) {
	p := engineFor(t, policy()).Match(1, "m")
	out := inspect(t, p, `{"password":"firstSecret","content":"name,password\nAda,\"firstSecret\""}`)
	body := contextPayload(t, gjson.GetBytes(out, "content").Str+"\nBob,newSecret")
	checked, err := p.Recheck(t.Context(), body, "", 1, "m")
	if err != nil || !bytes.Equal(checked, body) || p.copies["firstSecret"].tag == "" || !bytes.Contains(checked, []byte(p.copies["firstSecret"].tag)) {
		t.Fatalf("lost header or token: %s %v", checked, err)
	}
}

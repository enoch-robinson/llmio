package privacy

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/tidwall/gjson"
)

// Preserve literal '&' so long queries exercise the byte index, too.
func contextPayload(t *testing.T, text string) []byte {
	t.Helper()
	var b bytes.Buffer
	encoder := json.NewEncoder(&b)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(map[string]string{"content": text}); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func TestPrivacyCredentialBoundaries(t *testing.T) {
	e := engineFor(t, policy())
	for _, tc := range []struct{ before, value, after, kind string }{
		{"paste my key ", "XyAbc01GHi52Jklo", " as the api_key header", "API_KEY"},
		{"Use `", "AbCd12FgHi", "` as your API key header", "API_KEY"},
		{"Authorization: Basic ", "dGVzdDphYmMxMjM=", "\nHost: example.test", "SECRET"},
		{"curl -H 'authorization: basic ", "ZXhhbXBsZTozNA==", "' https://example.test", "SECRET"},
		{"Set-Cookie: sid=", "s%3AabcDEF_123.Z98==", "; Path=/; HttpOnly", "TOKEN"},
		{"Cookie: theme=dark; connect.sid=", "sess-JPQ3jv0a", "; lang=en", "TOKEN"},
		{"Cookie: JSESSIONID=", "session_AB1234", "; theme=light", "TOKEN"},
		{"Cookie: pgadmin_session=", "somerandomid", "; path=/", "TOKEN"},
		{"click https://test.invalid/reset?token=", "A1f+abc%2FDef", "&lang=en", "SECRET"},
		{"API_KEY=${SERVICE_KEY:-", "secret123", "}", "MIXED"},
		{"password=${DB_PASS-\"", "secret with spaces", "\"}", "SECRET"},
		{"GET /v1/?access_token=", "secret123", "&lang=en", "SECRET"},
		{"GET /v1/?refresh_token=", "secret456", "&lang=en", "SECRET"},
		{"GET /v1/?api_key=", "k12345", "&lang=zh#part", "MIXED"},
		{"https://example.test/?lang=en&api-key=", "k+%2F12345==", "#top", "MIXED"},
		{"API Key: ", "pass&word=value#1", " ", "API_KEY"},
		{"API_KEY=", "a#b&c", " ", "MIXED"},
		{"deployed ", "sk_test_abcDEF87654321AbcDef98", " today", "API_KEY"},
		{"signing key ", "whsec_abcDEF87654321AbcDef98", " today", "API_KEY"},
	} {
		for _, fill := range []string{"", strings.Repeat("just text ", 430)} {
			checkCredentialDisplay(t, e.Match(1, "m"), fill+tc.before+tc.value+tc.after, tc.value, tc.kind)
		}
	}
}

func TestPrivacyCredentialNonValues(t *testing.T) {
	e := engineFor(t, policy())
	for _, text := range []string{
		"export API_KEY=${SERVICE_KEY}", "CI_TOKEN=${CI_TOKEN}", "DB_PASSWORD=${DB_PASS}",
		"Access denied for user 'etl' (using password: YES)", "(using password: NO)",
		"Cookie: theme=light; lang=en; remember_me=1", "Set-Cookie: sid=; Max-Age=0",
		"request id=AB12CD34", "use the same identifier as the API key header", "sk_test_short", "whsec_short",
	} {
		checkCredentialDisplay(t, e.Match(1, "m"), text, "", "")
		checkCredentialRequestUnchanged(t, e.Match(1, "m"), contextPayload(t, text))
	}
}

func TestPrivacyCredentialQueryActions(t *testing.T) {
	for _, fill := range []string{"", strings.Repeat("plain ", 700)} {
		const url = "/v1?api_key=first123&api_key=next456&token=last789&lang=zh"
		p := engineFor(t, policy()).Match(1, "m")
		relative := contextPayload(t, fill+url)
		if got := gjson.GetBytes(credentialProjection(t, p, relative), "content").Str; got != fill+"/v1?api_key=[REDACTED]&api_key=[REDACTED]&token=[REDACTED]&lang=zh" {
			t.Error("wrong display query spans")
		}
		checkCredentialRequestUnchanged(t, p, relative)
		raw := contextPayload(t, fill+"\nhttps://example.test"+url)
		out := inspect(t, p, string(raw))
		if len(p.known) != 3 || p.known["first123"] == "" || p.known["next456"] == "" || p.known["last789"] == "" || !strings.HasSuffix(gjson.GetBytes(out, "content").Str, "&lang=zh") {
			t.Errorf("wrong query spans %v", p.Counts)
		}
		for _, kind := range []string{"API_KEY", "TOKEN"} {
			cfg := policy()
			cfg.Allow = map[string][]string{kind: {"first123"}}
			cfg.Actions = map[string]Action{kind: {Action: "block"}}
			if _, err := engineFor(t, cfg).Match(1, "m").Prepare(t.Context(), raw); err != Blocked {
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
		if !bytes.Contains(credentialProjection(t, p, []byte(raw)), []byte("[REDACTED]")) {
			t.Error("missing cookie mask", raw)
		}
		checkCredentialRequestUnchanged(t, p, []byte(raw))
	}
	if _, err := e.Match(1, "m").Prepare(t.Context(), contextPayload(t, "Authorization: Bearer session42")); err != Blocked {
		t.Fatal(err)
	}
	cfg = policy()
	cfg.Actions = map[string]Action{"API_KEY": {Action: "block"}}
	e = engineFor(t, cfg)
	for _, text := range []string{"API_KEY=${CONFIG:-demo456}", `API_KEY=${KEY-"abc xyz"}`, `API_KEY="${KEY}"`, "API_KEY=YES"} {
		raw := contextPayload(t, text)
		p := e.Match(1, "m")
		if !bytes.Contains(credentialProjection(t, p, raw), []byte("[REDACTED]")) {
			t.Error("missing display mask", text)
		}
		if text == `API_KEY="${KEY}"` {
			if _, err := p.Prepare(t.Context(), raw); err != Blocked {
				t.Errorf("parsed quoted literal: %v", err)
			}
		} else {
			checkCredentialRequestUnchanged(t, p, raw)
		}
		parsed, err := json.Marshal(map[string]string{"api_key": text})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := e.Match(1, "m").Prepare(t.Context(), parsed); err != Blocked {
			t.Errorf("missed block: %s", text)
		}
	}
}

func TestPrivacyServiceCredentials(t *testing.T) {
	for _, tc := range []struct{ before, value, after, kind string }{
		{"My service token is ", "exampleApp4KEY6k09B", ".", "TOKEN"},
		{"Invalid token ", "AbC4wXy62f88", " for analytics", "TOKEN"},
		{"Credentials for store-api: ", "ab1W9of8.Xb32", "; done", "SECRET"},
		{"The API key for dev: ", "xT9-_abCD5tH", " (use locally)", "API_KEY"},
		{"key for workspace-2 = ", "dG9rZW4yNDU2==", "\n", "API_KEY"},
		{"key for production: \"", "Secret seed 41", "\"", "API_KEY"},
	} {
		for _, fill := range []string{"", strings.Repeat("simple words ", 330)} {
			cfg := policy()
			raw := contextPayload(t, fill+tc.before+tc.value+tc.after)
			p := engineFor(t, cfg).Match(1, "m")
			checkCredentialDisplay(t, p, fill+tc.before+tc.value+tc.after, tc.value, tc.kind)
			cfg.Actions = map[string]Action{tc.kind: {Action: "block"}}
			checkCredentialRequestUnchanged(t, engineFor(t, cfg).Match(1, "m"), raw)
		}
	}
	e := engineFor(t, policy())
	for _, v := range []string{"The token is invalid", "key for account: invalid", "invalid token received from client", "my token is 2026-10-12", "credentials for test: https://docs.example.com", "key for status: see_documentation", "invalid token abc123", "token is 1234567890123456", "somekey for release: draftVersion17", "a token is automatically renewed"} {
		raw := contextPayload(t, v)
		checkCredentialDisplay(t, e.Match(1, "m"), v, "", "")
		if out := inspect(t, e.Match(1, "m"), string(raw)); !bytes.Equal(raw, out) {
			t.Errorf("unexpected %q", v)
		}
	}
}

func TestPrivacyCredentialProse(t *testing.T) {
	for _, tc := range []struct{ before, value, after, kind string }{
		{"My key is ", "rp_Qm9Ak", ". Next", "API_KEY"},
		{"Set the KEY to ", "service_QjKb", " and retry", "API_KEY"},
		{"Use ", "Zt72XpLn", " to authenticate.", "SECRET"},
		{"Here's the secret ", "ci_A9mZ7", ", keep it safe", "SECRET"},
		{"Access token is ", "xy_kPWqv", ".", "TOKEN"},
		{"Access token is ", "tokenvalue123", ".", "TOKEN"},
		{"Set SHOP_SECRET_KEY=", "qz_tEs01", ";", "SECRET"},
		{"SERVICE_API_KEY (", "qa_XzL4a", ") changes", "API_KEY"},
		{"My CI_TOKEN (", "Azm4rXS9", ")", "TOKEN"},
		{"secret_key (", "Ma9wLq21", ")", "SECRET"},
		{"My key is ", "ghp_mZqv", ".", "API_KEY"},
		{"Use ", "xoxb-KmBz", " to authenticate", "SECRET"},
		{"MY KEY IS ", "rp_Qm9Ak", ".", "API_KEY"},
		{"My key is `", "rp_Qm9Ak", "`.", "API_KEY"},
		{"USE ", "MzP0w32F", " TO AUTHENTICATE", "SECRET"},
	} {
		cfg := policy()
		e := engineFor(t, cfg)
		cfg.Actions = map[string]Action{tc.kind: {Action: "block"}}
		block := engineFor(t, cfg)
		for _, n := range []int{0, 4096, 4097} {
			prefix := strings.Repeat(" ", n) + tc.before
			raw := contextPayload(t, prefix+tc.value+tc.after)
			p := e.Match(1, "m")
			checkCredentialDisplay(t, p, prefix+tc.value+tc.after, tc.value, tc.kind)
			checkCredentialRequestUnchanged(t, block.Match(1, "m"), raw)
		}
	}
	e := engineFor(t, policy())
	for _, text := range []string{
		"My key is missing", "my key is Version2026", "set the key to false", "set the key to Ctrl-Shift",
		"use OAuth2.0 to authenticate", "use OpenIDConnect to authenticate", "use CLIENT_ID to authenticate",
		"Use the browser to authenticate", "use sso_Login to authenticate", "access token is expired",
		"My key is ghp_docs", "use xoxb-example to authenticate", "my key is ghp_AB12", "the secret ingredient", "monkey is rp_Qm9Ak", "SECRET_KEY=${BUILD_SECRET}",
		"SECRET_KEY_ID=env_test_38", "notsecret_key=draftVersion17", "TOKEN (optional)",
		"my key is AbCdEf32@domain", "my key is rp_Qm9Ak!continued", "my key is rp_Qm9Ak.example/status?view",
	} {
		raw := contextPayload(t, text)
		checkCredentialDisplay(t, e.Match(1, "m"), text, "", "")
		if out := inspect(t, e.Match(1, "m"), string(raw)); !bytes.Equal(raw, out) {
			t.Errorf("unexpected mask: %q", text)
		}
	}
	cfg := policy()
	cfg.Actions = map[string]Action{"SECRET": {Action: "block"}}
	p := engineFor(t, cfg).Match(1, "m")
	legacy := []byte(`{"shop_secret_key":"abc123"}`)
	if bytes.Contains(credentialProjection(t, p, legacy), []byte("abc123")) {
		t.Error("missing display secret")
	}
	checkCredentialRequestUnchanged(t, p, legacy)
	if _, err := engineFor(t, cfg).Match(1, "m").Prepare(t.Context(), []byte(`{"secret_key":"abc123"}`)); err != Blocked {
		t.Errorf("missing JSON secret_key block: %v", err)
	}
}

func TestPrivacyCredentialProseOverlap(t *testing.T) {
	const key = "ghp_Zi5nmEBpeX7Q"
	for _, tc := range []struct{ text, kind string }{
		{"Use " + key + " to authenticate", "SECRET"},
		{"SERVICE_TOKEN (" + key + ")", "TOKEN"},
		{"Access token is " + key, "TOKEN"},
		{"SERVICE_SECRET_KEY=" + key, "SECRET"},
	} {
		raw := contextPayload(t, tc.text)
		cfg := policy()
		cfg.Tools = []Permission{{"lookup", "/value", tc.kind}, {"lookup", "/value", "API_KEY"}}
		p := engineFor(t, cfg).Match(1, "m")
		checkCredentialDisplay(t, p, tc.text, key, "MIXED")
		hits := credentialDisplayHits(t, p, tc.text, "content")
		if len(hits) != 2 || !(hits[0].kind == tc.kind && hits[1].kind == "API_KEY" || hits[1].kind == tc.kind && hits[0].kind == "API_KEY") || p.AllowsTool("lookup", "/value", merged(hits)[0].kind) {
			t.Errorf("wrong overlap: %s %v", tc.text, hits)
		}
		for _, kind := range []string{"API_KEY", tc.kind} {
			cfg.Actions = map[string]Action{kind: {Action: "block"}}
			checkCredentialRequestUnchanged(t, engineFor(t, cfg).Match(1, "m"), raw)
		}
	}
}

func TestPrivacyShortCredentialContext(t *testing.T) {
	for _, tc := range []struct{ before, value, after, kind string }{
		{"My key is ", "hf_AxyR", ".", "API_KEY"},
		{"Use ", "sk-aBcX", " to authenticate", "SECRET"},
		{"The secret ", "SG.AqWz", " was rotated", "SECRET"},
		{"Set the key to ", "xy-nRzQh", " now", "API_KEY"},
		{"Token (", "svc_q4Vn", ")", "TOKEN"},
		{"ACCESS TOKEN IS ", "ci_Dk7fn", ".", "TOKEN"},
		{"My key is ", "secret_Mk3a", ",", "API_KEY"},
		{"My key is ", "shpat_w7qm", ".", "API_KEY"},
		{"My key is ", "gho_4bn5", ".", "API_KEY"},
	} {
		cfg := policy()
		e := engineFor(t, cfg)
		cfg.Actions = map[string]Action{tc.kind: {Action: "block"}}
		block := engineFor(t, cfg)
		for _, n := range []int{0, 4096, 4097} {
			before := strings.Repeat(" ", n) + tc.before
			raw := contextPayload(t, before+tc.value+tc.after)
			p := e.Match(1, "m")
			checkCredentialDisplay(t, p, before+tc.value+tc.after, tc.value, tc.kind)
			checkCredentialRequestUnchanged(t, block.Match(1, "m"), raw)
		}
	}
	e := engineFor(t, policy())
	for _, text := range []string{
		"my key is hf_docs", "my key is sk-test", "Access token is inactive", "Token (optional)",
		"set the key to Ctrl-Shift", "use api_v2client to authenticate", "my key is abc_Prod2",
		"my key is cmd-Shift", "my key is foo_1234", "my key is shpat_1234", "my key is ghp_AB12",
		"access token is utf-8", "my key is api_K9qA@domain", "use sso_Login to authenticate",
	} {
		raw := contextPayload(t, text)
		checkCredentialDisplay(t, e.Match(1, "m"), text, "", "")
		if !bytes.Equal(inspect(t, e.Match(1, "m"), string(raw)), raw) {
			t.Errorf("unexpected match %s", text)
		}
	}
}

func TestPrivacyOptInPrefixedCredentials(t *testing.T) {
	cfg := policy()
	cfg.UnlabeledCredentials = true
	opt := engineFor(t, cfg)
	standard := engineFor(t, policy())
	for _, v := range []string{"shpat_2XaUhn8r", "sk_ant_m8GqnR4K", "tok_J9xY3kAV6efQ", "secret_m2ZR8Y5ayzPQ", "api_aY2mRx83QbKn"} {
		raw := contextPayload(t, "see `"+v+"`.")
		if !bytes.Equal(inspect(t, standard.Match(1, "m"), string(raw)), raw) {
			t.Error("not opt-in", v)
		}
		p := opt.Match(1, "m")
		checkCredentialDisplay(t, standard.Match(1, "m"), "see `"+v+"`.", "", "")
		checkCredentialDisplay(t, p, "see `"+v+"`.", v, "")
		checkCredentialRequestUnchanged(t, p, raw)
	}
	for _, text := range []string{"api_ReleaseNotes2026", "api_ClientV2Handler", "secret_EXAMPLE_VALUE1", "tok_123456789012", "sk_ant_sample01", "shpat_Example1", "pk_live_Example2", "sku_aY2mRx83QbKn", "/api_aY2mRx83QbKn"} {
		raw := contextPayload(t, text)
		checkCredentialDisplay(t, opt.Match(1, "m"), text, "", "")
		if !bytes.Equal(inspect(t, opt.Match(1, "m"), string(raw)), raw) {
			t.Error("unexpected", text)
		}
	}
}

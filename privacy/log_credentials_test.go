package privacy

import (
	"bytes"
	"strings"
	"testing"

	"github.com/tidwall/gjson"
)

const (
	logHex          = "4b2e130f9a64c853d179fe813c20b6da"
	signedPairValue = "eyJzdWIiOiJsb2NhbCIsInYiOjF9.bXZfZVJGa2l0YS0yMg"
)

func TestPrivacyLogCredentials(t *testing.T) {
	for _, tc := range []struct {
		before, value, after, kind string
		opt                        bool
	}{
		{"audit: rotated credential ", logHex, " for service", "SECRET", false},
		{"issued credential ", logHex, ".", "SECRET", false},
		{"event|bearer=", logHex, " state=ok", "TOKEN", false},
		{`"Bearer":"`, logHex, `"`, "TOKEN", false},
		{"GET /?bearer=", logHex, "&v=1", "TOKEN", false},
		{"GET /?x=", signedPairValue, "&v=1", "TOKEN", false},
		{`meta="`, signedPairValue, `"`, "TOKEN", false},
		{`"key":"`, logHex, `"`, "API_KEY", true},
		{"event|key=", logHex, " msg=ok", "API_KEY", true},
		{`[service@42 key="`, logHex, `" state="ok"]`, "API_KEY", true},
		{`user="abc" key="`, logHex, `"`, "API_KEY", true},
	} {
		cfg := policy()
		cfg.UnlabeledCredentials = tc.opt
		e := engineFor(t, cfg)
		cfg.Actions = map[string]Action{tc.kind: {Action: "block"}}
		block := engineFor(t, cfg)
		for _, n := range []int{0, 4096, 4097} {
			start := strings.Repeat(" ", n) + tc.before
			raw := contextPayload(t, start+tc.value+tc.after)
			p := e.Match(1, "m")
			checkCredentialDisplay(t, p, start+tc.value+tc.after, tc.value, tc.kind)
			checkCredentialRequestUnchanged(t, block.Match(1, "m"), raw)
		}
	}
}

func TestPrivacyLogCredentialNegatives(t *testing.T) {
	for _, opt := range []bool{false, true} {
		cfg := policy()
		cfg.UnlabeledCredentials = opt
		e := engineFor(t, cfg)
		texts := []string{logHex, "md5=" + logHex, "meta=" + logHex, "ref=" + logHex, "cache_key=" + logHex, "cache key=" + logHex, "sort-key=" + logHex, "public.key=" + logHex, "key=" + strings.Repeat("a1", 16), "key=" + logHex + "extra", "event|key=" + logHex + "/more", "rotated credential identifier", "bearer=disabled", "rotated credential " + logHex + "f", "eyJabc.def", "prefixeyJabcdefghijklmnop.abcdefghijklmnop", "eyJabcdefghijklmnop.short", "eyJabcdefghijklmnop.abcdefghijklmnop/next"}
		if !opt {
			texts = append(texts, "key="+logHex)
		}
		for _, s := range texts {
			checkCredentialDisplay(t, e.Match(1, "m"), s, "", "")
			raw := contextPayload(t, s)
			if out := inspect(t, e.Match(1, "m"), string(raw)); !bytes.Equal(raw, out) {
				t.Errorf("unexpected mask %q (opt=%v)", s, opt)
			}
		}
	}
}

func TestPrivacyLogQueryBoundaries(t *testing.T) {
	const key = "ghp_abcD3fGhiJk4567"
	const mailbox = "ops+tag=x@company.test"
	for _, n := range []int{0, 4096, 4097} {
		cfg := policy()
		cfg.UnlabeledCredentials = true
		before := strings.Repeat(" ", n) + "GET /log?ref="
		text := before + key + "&tag=ok&client_secret=" + logHex + "&ACCESS_KEY=" + signedPairValue + "&reply_to=" + mailbox + "&final=1 HTTP/1.1"
		raw := contextPayload(t, text)
		p := engineFor(t, cfg).Match(1, "m")
		out := credentialProjection(t, p, raw)
		want := text
		for _, v := range []string{key, logHex, signedPairValue, mailbox} {
			want = strings.ReplaceAll(want, v, "[REDACTED]")
		}
		var secrets []string
		for _, hit := range credentialDisplayHits(t, p, text, "content") {
			if hit.kind == "SECRET" {
				secrets = append(secrets, text[hit.start:hit.end])
			}
		}
		if gjson.GetBytes(out, "content").Str != want || len(secrets) != 2 || secrets[0] != logHex || secrets[1] != signedPairValue {
			t.Errorf("query not preserved at %d: %v", n, secrets)
		}
		cfg.Allow = map[string][]string{"SECRET": {logHex}}
		cfg.Actions = map[string]Action{"SECRET": {Action: "block"}}
		absolute := contextPayload(t, strings.Repeat(" ", n)+"https://example.test/log?client_secret="+logHex+"&ACCESS_KEY="+signedPairValue)
		if _, err := engineFor(t, cfg).Match(1, "m").Prepare(t.Context(), absolute); err != Blocked {
			t.Errorf("second parameter not blocked: %v", err)
		}
	}
	e := engineFor(t, policy())
	for _, tc := range []struct{ prefix, value, after string }{
		{"client_secret=", "foo&part=bar#ok", ""},
		{"?client_secret=", "abc%26d%23e==", "&page=2"},
		{"?access-key=", "first", "#part"},
		{"?client-secret=", "secret1", "&key=x"},
		{"?clientSecret=", "a%26b", "&v=1"},
		{"Contact ", "part?x=name&part=y@company.test", ""},
	} {
		p := e.Match(1, "m")
		checkCredentialDisplay(t, p, tc.prefix+tc.value+tc.after, tc.value, "")
	}
}

func TestPrivacyLogCredentialFields(t *testing.T) {
	for _, opt := range []bool{false, true} {
		cfg := policy()
		cfg.UnlabeledCredentials = opt
		e := engineFor(t, cfg)
		for _, name := range []string{"key", "BeArEr", "cache_key", "meta"} {
			p := e.Match(1, "m")
			raw := `{"` + name + `":"` + logHex + `"}`
			out := credentialProjection(t, p, []byte(raw))
			checkCredentialRequestUnchanged(t, p, []byte(raw))
			expected := name == "BeArEr" || (name == "key" && opt)
			if bytes.Contains(out, []byte(logHex)) == expected {
				t.Errorf("field %q opt=%v: %v", name, opt, p.Counts)
			}
		}
	}
}

func TestPrivacyLogQueryMultipleMailboxes(t *testing.T) {
	cfg := policy()
	cfg.UnlabeledCredentials = true
	p := engineFor(t, cfg).Match(1, "m")
	text := "GET /v2?notify=ops@company.test&ref=ghp_mYk9rZnuQ9&next=qa+1@company.test&tag=ok HTTP/1.1"
	out := credentialProjection(t, p, contextPayload(t, text))
	for _, v := range []string{"ops@company.test", "ghp_mYk9rZnuQ9", "qa+1@company.test"} {
		text = strings.Replace(text, v, "[REDACTED]", 1)
	}
	if gjson.GetBytes(out, "content").Str != text {
		t.Error("changed request target")
	}
}

func TestPrivacyLogLinkParameter(t *testing.T) {
	const value = "Qm7pB4dLwX8"
	for _, opt := range []bool{false, true} {
		cfg := policy()
		cfg.UnlabeledCredentials = opt
		e := engineFor(t, cfg)
		for _, tc := range []struct {
			before, after string
			sensitive     bool
		}{
			{"https://files.example.test/share?id=9&access=", "&expires=never", true},
			{"https://files.example.test/share?k=", "", true},
			{"GET /v1/reset?uid=123&t=", "&lang=en HTTP/1.1", true},
			{"/oauth/callback?code=", "&state=hello", true},
			{"/oauth/callback?code=", "#part", true},
			{"/assets?code=", "&state=hello", false},
			{"/callback?page=", "&lang=en", false},
			{"/callback?code=", "", true},
			{"/orders?route=/reset&code=", "", false},
		} {
			raw := contextPayload(t, tc.before+value+tc.after)
			p := e.Match(1, "m")
			checkCredentialRequestUnchanged(t, p, raw)
			want := ""
			if opt && tc.sensitive {
				want = value
			}
			checkCredentialDisplay(t, p, tc.before+value+tc.after, want, "")
		}
	}
}

func TestPrivacyLogQuerySecrets(t *testing.T) {
	for _, fill := range []string{"", strings.Repeat(" ", 4097)} {
		p := engineFor(t, policy()).Match(1, "m")
		raw := contextPayload(t, fill+"https://db.test/v?user=demo&password=first%26v2&api_secret=second&lang=fr")
		out := inspect(t, p, string(raw))
		if p.known["first%26v2"] == "" || p.known["second"] == "" || !bytes.Contains(out, []byte("&lang=fr")) {
			t.Fatalf("wrong query boundaries: %v", p.Counts)
		}
	}
}

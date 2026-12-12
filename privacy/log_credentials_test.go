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
			out := inspect(t, p, string(raw))
			tag := p.known[tc.value]
			if tag == "" || p.Counts[tc.kind] != 1 || gjson.GetBytes(out, "content").Str != start+tag+tc.after {
				t.Errorf("span or category %q at %d: %v", tc.before, n, p.Counts)
			}
			if _, err := block.Match(1, "m").Prepare(t.Context(), raw); err != Blocked {
				t.Errorf("missed %s block: %v", tc.kind, err)
			}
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
		out := inspect(t, p, string(raw))
		want := text
		for _, v := range []string{key, logHex, signedPairValue, mailbox} {
			tag := p.known[v]
			if tag == "" {
				t.Errorf("missing exact mapping for %s (%d): %v", v, n, p.Counts)
			}
			want = strings.ReplaceAll(want, v, tag)
		}
		if gjson.GetBytes(out, "content").Str != want || p.Counts["SECRET"] != 2 {
			t.Errorf("query not preserved at %d: %v", n, p.Counts)
		}
		cfg.Allow = map[string][]string{"SECRET": {logHex}}
		cfg.Actions = map[string]Action{"SECRET": {Action: "block"}}
		if _, err := engineFor(t, cfg).Match(1, "m").Prepare(t.Context(), raw); err != Blocked {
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
		out := inspect(t, p, string(contextPayload(t, tc.prefix+tc.value+tc.after)))
		if tag := p.known[tc.value]; tag == "" || gjson.GetBytes(out, "content").Str != tc.prefix+tag+tc.after {
			t.Error("wrong assignment boundary:", tc.prefix)
		}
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
			out := inspect(t, p, raw)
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
	out := inspect(t, p, string(contextPayload(t, text)))
	for _, v := range []string{"ops@company.test", "ghp_mYk9rZnuQ9", "qa+1@company.test"} {
		tag := p.known[v]
		if tag == "" {
			t.Fatalf("lost parameter boundaries %v", p.Counts)
		}
		text = strings.Replace(text, v, tag, 1)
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
			out := inspect(t, p, string(raw))
			tag := p.known[value]
			if opt && tc.sensitive {
				if tag == "" || gjson.GetBytes(out, "content").Str != tc.before+tag+tc.after {
					t.Errorf("missed link %q%q", tc.before, tc.after)
				}
			} else if !bytes.Equal(out, raw) {
				t.Errorf("unexpected match %q opt=%v", tc.before, opt)
			}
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

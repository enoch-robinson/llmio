package privacy

import (
	"bytes"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/tidwall/gjson"
)

// A long field can contain mostly prose, a few provider keys and a
// completely unrelated number. Never infer permission from a nearby key.
func TestPrivacySparseIdentifiers(t *testing.T) {
	const key = "AKIA0123456789ABCDEF"
	filler := strings.Repeat("Ordinary prose with no numeric value. ", 120)
	e := engineFor(t, policy())
	for _, tc := range []struct{ kind, before, value, after string }{
		{"PHONE", "Phone", "01234567890", "."},
		{"PHONE", " ", "13800138000", "A"},
		{"PHONE", "tel: ", "+33 1 23 45 67 89", "."},
		{"CARD", "CreditCardNumber", "1234567890123", "ABC"},
		{"CARD", "Card Number: ", "1234-5678-9012-3456", " "},
		{"CARD", " ", "4 1 1 1 1 1 1 1 1 1 1 1 1 1 1 1", "."},
		{"IBAN", " ", "GB82WEST12345698765432", "."},
		{"IBAN", "IBAN", "DE5712345678ABCDEFGHIJ", "."},
		{"IBAN", "iBaN", "GB82WEST12345698765432", "."},
		{"SSN", "SSN: ", "AB123456C", "."},
		{"SSN", " ", "RSSMRA80A01H501U", "."},
		{"ID", " ", "11010519491231002X", "."},
		{"BIRTHDAY", "DOB: ", "1998-01-01", "."},
		{"MAC", " ", "AA:BB-CC:DD:EE:FF", "."},
		{"PASSPORT", "Passport: ", "ABC123456DE", "."},
	} {
		text := filler + " API Key: " + key + ". " + tc.before + tc.value + tc.after + filler + " " + key
		p := e.Match(1, "m")
		out := credentialProjection(t, p, contextPayload(t, text))
		hits := credentialDisplayHits(t, p, text, "content")
		if !slices.ContainsFunc(hits, func(h match) bool { return h.kind == tc.kind && text[h.start:h.end] == tc.value }) || bytes.Contains(out, []byte(tc.value)) || bytes.Contains(out, []byte(key)) {
			t.Errorf("missed %s %q, hits=%v", tc.kind, tc.before, hits)
		}
	}
}

func TestPrivacySparseKeyBoundaries(t *testing.T) {
	const key = "AKIA0123456789ABCDEF"
	const second = "ghp_demo12345"
	filler := strings.Repeat("plain words and short phrases. ", 160)
	cfg := policy()
	cfg.UnlabeledCredentials = true
	e := engineFor(t, cfg)
	for _, tc := range []struct{ text, value string }{
		{"aPi KeY: " + key + ".", key},
		{"api_key: short123", "short123"},
		{"API Key: aPIKey=nextvalue", "aPIKey=nextvalue"},
		{"my_API_KEY=short123", "short123"},
		{"aPI key is demoABCDEFG123456", "demoABCDEFG123456"},
		{"Api Key (e.g. abcdefg123456789)", "abcdefg123456789"},
		{"API Key means the unique identifier, demo12345678", "demo12345678"},
		{"chiave api: demo1234", "demo1234"},
		{"clave de api: demo1234", "demo1234"},
		{"Clé d’API : demo1234", "demo1234"},
		{`"0123456789abcdef" is the API Key`, "0123456789abcdef"},
		{"API Key:" + strings.Repeat(" ", 5000) + "novalue123", "novalue123"},
		{"notapi key: short123", ""},
		{"risk-adjusted scenario", ""},
		{"xghp_12345678", "ghp_12345678"},
		{"hf_12345678", "hf_12345678"},
		{"SK" + strings.Repeat("aB2C", 8), "SK" + strings.Repeat("aB2C", 8)},
		{"nsec1" + strings.Repeat("a", 32), "nsec1" + strings.Repeat("a", 32)},
		{"L" + strings.Repeat("a", 50), "L" + strings.Repeat("a", 50)},
		{"CVV: 123", "123"},
		{"Paſſport: A12345678", "A12345678"},
		{"Bearer abc.def", "abc.def"},
		{"prefix" + second + ";" + key, second},
		{"foo" + key + "!" + second, second},
		{"sk-abcdefgh!sk-ijklmnop", "sk-ijklmnop"},
		{"SG.abcdEFG123.part456.", "SG.abcdEFG123.part456"},
		{"x" + strings.Repeat("a", 4095) + "AIzaABC12345", "AIzaABC12345"},
		{strings.Repeat("API key: test1234 ", 100) + "api key: last12345", "last12345"},
		{strings.Repeat("ghp_demo12345 ", 100) + "sk-last12345", "sk-last12345"},
	} {
		text := tc.text + " " + filler + tc.text
		p := e.Match(1, "m")
		hits := credentialDisplayHits(t, p, text, "content")
		if !slices.Equal(hits, credentialDisplayHits(t, p, text, "text")) {
			t.Errorf("display field scans disagree for %.40q", tc.text)
		}
		out := gjson.GetBytes(credentialProjection(t, p, contextPayload(t, text)), "content").Str
		if tc.value == "" {
			if len(hits) != 0 || out != text {
				t.Errorf("unexpected display mask %.40q", tc.text)
			}
		} else if !slices.ContainsFunc(merged(hits), func(h match) bool { return text[h.start:h.end] == tc.value }) || strings.Contains(out, tc.value) {
			t.Errorf("incorrect detection %.40q: %v", tc.text, hits)
		}
	}
}

func TestPrivacySparsePolicyAndLimits(t *testing.T) {
	filler := strings.Repeat("simple prose. ", 360)
	const v = "AKIA0123456789ABCDEF"
	cfg := policy()
	cfg.Allow = map[string][]string{"API_KEY": {v}}
	strict := policy()
	strict.Name = "strict"
	strict.Actions = map[string]Action{"API_KEY": {Action: "block"}}
	e := engineFor(t, cfg, strict)
	for _, text := range []string{filler + v, filler + "API Key: short123", filler + "api_key=short123", filler + strings.Repeat("API Key: short123 ", 65)} {
		raw := contextPayload(t, text)
		p := e.Match(1, "m")
		checkCredentialRequestUnchanged(t, p, raw)
		if !bytes.Contains(credentialProjection(t, p, raw), []byte("[REDACTED]")) {
			t.Fatal("missing display hit")
		}
		raw = contextPayload(t, text+"\nhttps://example.test/?api_key="+v)
		if _, err := e.Match(1, "m").Prepare(t.Context(), raw); err != Blocked {
			t.Fatalf("missed block: %v", err)
		}
	}
	// A single whitespace-free token may still contain many distinct matches.
	raw := contextPayload(t, filler+strings.Repeat("sk-12345678!", 4097))
	p := engineFor(t, policy()).Match(1, "m")
	checkCredentialRequestUnchanged(t, p, raw)
	if _, err := p.Projection(t.Context(), raw); err != Limit {
		t.Fatalf("candidate cap: %v", err)
	}
}

func TestPrivacySparseAssignments(t *testing.T) {
	e := engineFor(t, policy())
	fill := strings.Repeat("these are ordinary words. ", 180)
	for _, tc := range []struct {
		text   string
		values []string
	}{
		{`prod_api_key=demo123; password: "two words"; next_token=abcDEF`, []string{"demo123", "two words", "abcDEF"}},
		{`password="password=inner"`, []string{"password=inner"}},
		{"api_key=\t" + strings.Repeat(" ", 4100) + "shortkey", []string{"shortkey"}},
		{"密码: 口令示例; pwd=abc123", []string{"口令示例", "abc123"}},
		{"paſſword: demo1234", []string{"demo1234"}},
		{"mnemonic: one two three four five six seven eight nine ten eleven twelve", []string{"one two three four five six seven eight nine ten eleven twelve"}},
		{strings.Repeat("token=a1 ", 66) + " password=tail", []string{"a1", "tail"}},
	} {
		p := e.Match(1, "m")
		text := fill + tc.text
		hits := merged(credentialDisplayHits(t, p, text, "content"))
		out := credentialProjection(t, p, contextPayload(t, text))
		for _, v := range tc.values {
			if !slices.ContainsFunc(hits, func(h match) bool { return text[h.start:h.end] == v }) || bytes.Contains(out, []byte(v)) {
				t.Errorf("missed assignment %q: %v", v, hits)
			}
		}
	}
}

func TestPrivacyAPIKeyCandidateOverlap(t *testing.T) {
	const first = "AKIA0123456789ABCDEF"
	const second = "ASIA0123456789ABCDEF"
	e := engineFor(t, policy())
	for _, tc := range []struct {
		text string
		keys []string
		hits int
	}{
		{"API Key: " + first + ". API KEY= " + second + ".", []string{first, second}, 4},
		{"aPi kEY:    " + first + "   " + second, []string{first, second}, 3},
		{"API Key: " + first + "!" + second, []string{first + "!" + second}, 3},
		{"apiKey: " + first, []string{first}, 2},
		{"API_KEY: " + first + ".", []string{first}, 2},
		{"API key: " + first + " API key is " + second, []string{first, second}, 4},
		{"API key: " + first + " API key: demo123", []string{first, "demo123"}, 3},
		{"API key: Bearer " + first, []string{first}, 2},
		{"API key: " + first + "; Token: abcdef", []string{first, "abcdef"}, 2},
		{"API Key: " + first + "." + second, []string{first + "." + second}, 2},
		{"API Key: sk-12345678.", []string{"sk-12345678."}, 2},
		{"api key: " + strings.Repeat(" ", 8192) + first, []string{first}, 2},
	} {
		var reference map[string]int
		for _, size := range []int{0, 4096, 4097} {
			text := strings.Repeat(" ", size) + tc.text
			p := e.Match(1, "m")
			out := credentialProjection(t, p, contextPayload(t, text))
			hits := credentialDisplayHits(t, p, text, "content")
			counts := map[string]int{}
			for _, hit := range hits {
				counts[hit.kind]++
			}
			spans := merged(hits)
			if size == 0 {
				reference = counts
			}
			if counts["API_KEY"] != tc.hits || !maps.Equal(reference, counts) || len(spans) != len(tc.keys) {
				t.Errorf("wrong hits for %.45q, size %d: %v, output %.120s", tc.text, size, counts, bytes.TrimSpace(out))
			}
			for i, key := range tc.keys {
				if i >= len(spans) || text[spans[i].start:spans[i].end] != key || bytes.Contains(out, []byte(key)) {
					t.Errorf("bad span for %.45q size %d", tc.text, size)
				}
			}
		}
	}
}

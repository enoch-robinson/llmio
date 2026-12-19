package privacy

import (
	"bytes"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/tidwall/gjson"
)

func TestPrivacyCredentialContext(t *testing.T) {
	e := engineFor(t, policy())
	key := "SK" + strings.Repeat("aB3d", 8)
	const token = "z97n8W9cA3jB1127xyzw"
	for _, tc := range []struct{ kind, before, value, after string }{
		{"API_KEY", "issued ", key, "."},
		{"API_KEY", `"API Key" means the unique identifier, `, token, ", issued to a partner."},
		{"API_KEY", `"API Key" means the unique identifier used to authorize a service, with a value of "`, token, `".`},
		{"API_KEY", "**API Key for Application Status**\n\n", token, "\n"},
		{"API_KEY", "api_key (e.g. ", "XySecret4.ABC_EF09", ")."},
		{"SECRET", "Password for account: \"", "two words", "\"."},
		{"SECRET", "Password of the employee, with the value '", "two words", "'."},
		{"API_KEY", `api\_key (e.g. `, "DE4MOXYZ", ")."},
		{"API_KEY", "Agent: May I have your api_key, please?\n16:00 | Customer: Sure, it's ", token, "\n"},
		{"API_KEY", `"`, token, `" indica l'API key univoca.`},
		{"SECRET", "Password for electronic version: ", "abc#3XYz", "."},
		{"SECRET", "The password of the employee, with the value ", "demo!9XYZ", ", was changed."},
		{"SECRET", "Contraseña para acceder al historial: ", "demo%2XXy", "\n"},
		{"SECRET", "Wachtwoord voor online toegang is: ", "sample1!XYZ", " "},
		{"SECRET", "wachtwoord (bijv. ", "exampleA0!(", " )."},
		{"SECRET", "wachtwoord te bevestigen: ", "word_8ABC", "."},
	} {
		checkCredentialDisplay(t, e.Match(1, "m"), tc.before+tc.value+tc.after, tc.value, tc.kind)
	}
	for _, text := range []string{
		"TASK" + strings.Repeat("aB3d", 8), key + "abcdef", "SK" + strings.Repeat("a", 31),
		"checksum " + token, "Password for this system: required",
		"Check password policy: version2026", "password for portal: 2026-12-12",
		"Password expired. Reference number: Example7!4", "API Key means a unique identifier, assigned by the system.",
		"Password for service: https://example.org/help2", "Session ID: " + strings.Repeat("ab91", 9),
	} {
		p := e.Match(1, "m")
		checkCredentialDisplay(t, p, text, "", "")
		checkCredentialRequestUnchanged(t, p, contextPayload(t, text))
	}
}

func TestPrivacyCredentialColumns(t *testing.T) {
	cfg := policy()
	cfg.Retention = "sanitized"
	e := engineFor(t, cfg)
	for _, tc := range []struct {
		text   string
		values []string
	}{
		{"\"Surname, given name\",Password\n\"Lee, Chris\",sample123", []string{"sample123"}},
		{"Report\n\nName,Password,City\r\n\"Lee, Chris\",\"alpha, beta\",Paris\r\nJo,s3cond,Rome\r\n\nthanks,all,here", []string{"alpha, beta", "s3cond"}},
		{"\"api\\_key\",\"password\",\"name\"\n\"Xy123ABC\",\"Pa\"\"ss,word\",\"Max\"", []string{"Xy123ABC", `Pa""ss,word`}},
		{"user\tapi_key\tpassword\nname\tvalue0000\t\"multi\nline\"\nname2\tvalue0001\tother", []string{"value0000", "multi\nline", "value0001", "other"}},
		{"Naam;Wachtwoord;Plaats\nJan;test-secret;London", []string{"test-secret"}},
		{"Name,Password,Street Address\nJane,demo-key,Road 10, Berlin", []string{"demo-key"}},
		{"Name,CVC2,CVV\r\nLee,0123,456", []string{"0123", "456"}},
		{"\"Name\",\"CVV\n\"Lee\",\"123\"\n\"Kim\",\"045\"", []string{"123", "045"}},
	} {
		p := e.Match(1, "m")
		raw, err := json.Marshal(map[string]string{"content": tc.text, "note": tc.values[0]})
		if err != nil {
			t.Fatal(err)
		}
		out := credentialProjection(t, p, raw)
		checkCredentialRequestUnchanged(t, p, raw)
		expected := tc.text
		for _, v := range tc.values {
			if bytes.Contains(out, []byte(v)) {
				t.Fatalf("exposed %q in %s", v, out)
			}
			expected = strings.ReplaceAll(expected, v, "[REDACTED]")
		}
		if gjson.GetBytes(out, "content").Str != expected || gjson.GetBytes(out, "note").Str != "[REDACTED]" || bytes.Count(out, []byte("[REDACTED]")) != len(tc.values)+1 {
			t.Fatalf("bad offsets/counts: %s", out)
		}
	}
	for _, text := range []string{"User,Password hint\nAlice,pet name", "Reset your password, please\nNext, item", "User,Password\n\nCity,Country\nRome,Italy"} {
		raw := contextPayload(t, text)
		if out := credentialProjection(t, e.Match(1, "m"), raw); !bytes.Equal(raw, out) {
			t.Errorf("not a credential: %s", out)
		}
	}
	for _, tc := range []struct {
		text string
		want error
	}{
		{strings.Repeat("name,", 128) + "password\n" + strings.Repeat("Ada,", 128) + "hidden", Limit},
		{"Name,Password\nAda,\"not closed", Opaque},
		{"\"user,other,Password\nAda,Lee,hidden", Opaque},
	} {
		raw := contextPayload(t, tc.text)
		checkCredentialRequestUnchanged(t, e.Match(1, "m"), raw)
		if _, err := e.Match(1, "m").Projection(t.Context(), raw); err != tc.want {
			t.Errorf("malformed table: %v, want %v", err, tc.want)
		}
	}
	cfg.Actions = map[string]Action{"API_KEY": {Action: "block"}}
	p := engineFor(t, cfg).Match(1, "m")
	checkCredentialRequestUnchanged(t, p, []byte(`{"content":"name,api_key\nadmin,private123"}`))
	if _, err := p.Inspect(t.Context(), []byte(`{"api_key":"private123"}`)); err != Blocked {
		t.Fatalf("action ignored: %v", err)
	}
}

func TestPrivacyCredentialColumnRecheck(t *testing.T) {
	p := engineFor(t, policy()).Match(1, "m")
	out := inspect(t, p, `{"password":"firstSecret","content":"name,password\nAda,\"firstSecret\""}`)
	body := contextPayload(t, gjson.GetBytes(out, "content").Str+"\nBob,newSecret")
	checked, err := p.Recheck(t.Context(), body, "", 1, "m")
	if err != nil || !bytes.Equal(checked, body) || p.known["firstSecret"] == "" || !bytes.Contains(checked, []byte(p.known["firstSecret"])) {
		t.Fatalf("lost header or token: %s %v", checked, err)
	}
	safe, err := p.Projection(t.Context(), body)
	if err != nil || gjson.GetBytes(safe, "content").Str != "name,password\nAda,\"[REDACTED]\"\nBob,[REDACTED]" {
		t.Fatalf("unsafe projection: %s %v", safe, err)
	}
}

func TestPrivacyCredentialColumnEscapes(t *testing.T) {
	const raw = `{"before":"Pa\"ss","content":"name,password\nAda,\"Pa\"\"ss\""}`
	p := engineFor(t, policy()).Match(1, "m")
	checkCredentialRequestUnchanged(t, p, []byte(raw))
	safe, err := p.Projection(t.Context(), []byte(raw))
	if err != nil || bytes.Contains(safe, []byte("Pa")) || bytes.Count(safe, []byte("[REDACTED]")) != 2 {
		t.Errorf("projection: %s %v", safe, err)
	}
}

func TestPrivacyAssignmentSeparators(t *testing.T) {
	e := engineFor(t, policy())
	for _, label := range []string{"API_KEY", "acceſſ-Key", "privatekey", "SeCrEt", "token", "paſſword", "passwd", "passphrase", "pwd", "credential", "authorization", "mnemonic", "seed", "密码", "密钥", "助记词"} {
		for _, sep := range []string{"=", "\"\f\n\t:", "'" + strings.Repeat(" ", 64) + "="} {
			checkCredentialDisplay(t, e.Match(1, "m"), "12:30:01 ref=0 :20:123\n"+label+sep+`"demo 123"`, "demo 123", "")
		}
	}
}

func TestPrivacyAPIKeyBoundaries(t *testing.T) {
	for _, enhanced := range []bool{false, true} {
		cfg := policy()
		cfg.UnlabeledCredentials = enhanced
		e := engineFor(t, cfg)
		for _, tc := range []struct{ before, key, after string }{
			{"API Key suivante : ", "AIzaDemo_1379ABCdef9876543210aabbccddEFGxy", ". Next."},
			{"Issued ", "AKIA0123456789ABCDEF", ".\nNext"},
			{"API Key: ", "SG.demoDemo12.part56789", ". "},
			{`API Key: "`, `SG.demoDemo12.part56789.`, `".`},
			{`API Key: "`, `abc 123|456`, `".`},
			{"NTE|1|API Key: ", "sg.demo98765_part", "|||||\r\n"},
			{"NTE|12||API Key: ", "demo98765_part", "|user|status"},
			{"API Key: ", "demo98765|part", " "},
			{"Loan Application ID: ", `AIzaAabbcc12\_dEf34\_Ghi56JkL7890`, "."},
			{"issued ", `ghp\_abCD12\_34567`, "."},
			{"issued ", `sk\_live\_aB1c2d3E4f5G6h7I`, "."},
			{"issued ", `sk-AbC12\_DeF567`, `\folder`},
		} {
			p := e.Match(1, "m")
			checkCredentialDisplay(t, p, tc.before+tc.key+tc.after, tc.key, "API_KEY")
			raw, err := json.Marshal(map[string]string{"api_key": tc.key})
			if err != nil {
				t.Fatal(err)
			}
			out := inspect(t, p, string(raw))
			tag := p.known[tc.key]
			if tag == "" || p.values[tag].Kind != "API_KEY" || gjson.GetBytes(out, "api_key").Str != tag {
				t.Errorf("enhanced=%t, %q: wrong span %s", enhanced, tc.before, out)
				continue
			}
			restored, err := p.Restore([]byte(`{"choices":[{"message":{"content":"` + tag + `"}}]}`))
			if err != nil || gjson.GetBytes(restored, "choices.0.message.content").Str != tc.key {
				t.Fatalf("round trip failed: %v", err)
			}
		}
		for _, text := range []string{`ghp\_short`, `sk\_live\_test`, `foo\_bar\_ABCDEF12345`, `api_key_status: active`, `RAPIDS/AB12CD34`, `:59A:AB12CD34`, `NTE|12|ID: AB12CD34|||`} {
			raw := contextPayload(t, text)
			checkCredentialDisplay(t, e.Match(1, "m"), text, "", "")
			if got := inspect(t, e.Match(1, "m"), string(raw)); !bytes.Equal(raw, got) {
				t.Errorf("unexpected match %s", got)
			}
		}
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
			hits := credentialDisplayHits(t, p, gjson.Get(raw, "content").Str, "content")
			if !slices.ContainsFunc(hits, func(h match) bool { return h.kind == kind }) {
				t.Errorf("missing display %s: %s", kind, raw)
			}
			checkCredentialRequestUnchanged(t, p, []byte(raw))
		}
		if _, err := e.Match(1, "m").Prepare(t.Context(), []byte(`{"authorization":"ApiKey AB12CD34"}`)); err != Blocked {
			t.Errorf("missed %s block: %v", kind, err)
		}
		_, err := e.Match(1, "m").Prepare(t.Context(), []byte(`{"api-key":"AB12CD34"}`))
		if kind == "API_KEY" && err != Blocked || kind == "SECRET" && err != nil {
			t.Errorf("wrong structured field action for %s: %v", kind, err)
		}
	}
	cfg := policy()
	cfg.Tools = []Permission{{"lookup", "/query", "API_KEY"}, {"lookup", "/query", "SECRET"}}
	p := engineFor(t, cfg).Match(1, "m")
	checkCredentialDisplay(t, p, "api_key: AKIA0123456789ABCDEF", "AKIA0123456789ABCDEF", "MIXED")
	inspect(t, p, `{"authorization":"ApiKey AKIA0123456789ABCDEF"}`)
	k := p.values[p.known["ApiKey AKIA0123456789ABCDEF"]].Kind
	if k != "MIXED" || p.AllowsTool("lookup", "/query", k) {
		t.Fatal("overlap changed tool permissions")
	}
}

func TestPrivacyAPIKeyOverlappingSpans(t *testing.T) {
	const key = "AKIA0123456789ABCDEF"
	for _, tc := range []struct{ before, value, after string }{
		{"api_key: ", key, ". Next"},
		{"NTE|1|api_key: ", key, "|user|status"},
		{"API Key: Bearer ", key, "\n"},
		{`api_key: "`, key + ".", `"`},
		{"password: ", key + ".", ""},
	} {
		p := engineFor(t, policy()).Match(1, "m")
		checkCredentialDisplay(t, p, tc.before+tc.value+tc.after, tc.value, "MIXED")
	}
}

// Exercise overlapping API labels, provider prefixes and numeric candidates
// on the same 64 KiB input size as BenchmarkInspectionLatency.
func BenchmarkAPILatency(b *testing.B) {
	benchmarkAssignments(b, policy(), " API Key: AKIA0123456789ABCDE%c. ", "API_KEY")
}

func BenchmarkHexFieldLatency(b *testing.B) {
	cfg := policy()
	cfg.HexCredentialFields = []string{"handoff", "ticket", "device_ref", "relay"}
	b.Run("API", func(b *testing.B) { benchmarkAssignments(b, cfg, " API Key: AKIA0123456789ABCDE%c. ", "API_KEY") })
	b.Run("Hex", func(b *testing.B) {
		benchmarkAssignments(b, cfg, " ticket=47ae82e609cadb03511f9caa62cdf5%x ", "SECRET")
	})
}

func benchmarkAssignments(b *testing.B, cfg Policy, format, kind string) {
	e := engineFor(b, cfg)
	var data strings.Builder
	data.WriteString(`{"model":"test","messages":[{"role":"user","content":"`)
	for i := range 16 {
		data.WriteString(strings.Repeat("the quick brown fox jumps over the lazy dog. ", 89))
		fmt.Fprintf(&data, format, 'A'+i%8)
	}
	data.WriteString(strings.Repeat(" ", (64<<10)-data.Len()-4))
	data.WriteString(`"}]}`)
	raw := []byte(data.String())
	text := gjson.GetBytes(raw, "messages.0.content").Str
	spans := merged(credentialDisplayHits(b, e.Match(1, "test"), text, "content"))
	distinct := map[string]bool{}
	for _, span := range spans {
		if span.kind != kind {
			b.Fatalf("got %s, want %s", span.kind, kind)
		}
		distinct[text[span.start:span.end]] = true
	}
	if len(spans) != 16 || len(distinct) != 8 {
		b.Fatalf("wrong display spans: %d, distinct: %d", len(spans), len(distinct))
	}
	samples := make([]int64, 0, 16384)
	b.SetBytes(int64(len(raw)))
	b.ReportAllocs()
	for b.Loop() {
		start := time.Now()
		p := e.Match(1, "test")
		out := credentialProjection(b, p, raw)
		if bytes.Count(out, []byte("[REDACTED]")) != 16 {
			b.Fatal("wrong display mask count")
		}
		if len(samples) < cap(samples) {
			samples = append(samples, time.Since(start).Nanoseconds())
		}
	}
	slices.Sort(samples)
	b.ReportMetric(float64(samples[len(samples)*99/100])/1000, "µs-p99")
}

func TestPrivacyExplicitAPIKeyValues(t *testing.T) {
	const key = "AB12CD34"
	for _, tc := range []struct{ before, value, after string }{
		{`My API key is "`, key, `".`},
		{`API key is '`, `demo secret.|`, `'.`},
		{`API_KEY is "`, `abc0123456789def.second part`, `".`},
		{`API-Schlüssel ist "`, `demoOnly`, `".`},
		{`Authorization: ApiKey `, key, "\r\nX-Next: OK"},
		{"authorization:\tapiKEY  ", `a2V5OnNlY3JldA==`, " "},
		{`Authorization: ApiKey "`, `demo key`, `".`},
	} {
		for _, fill := range []string{"", strings.Repeat("plain words ", 350)} {
			p := engineFor(t, policy()).Match(1, "m")
			text := fill + tc.before + tc.value + tc.after
			hits := credentialDisplayHits(t, p, text, "content")
			if !slices.ContainsFunc(hits, func(h match) bool { return h.kind == "API_KEY" && text[h.start:h.end] == tc.value }) {
				t.Errorf("missing display API_KEY: %q", tc.before)
			}
			if strings.HasPrefix(strings.ToLower(tc.before), "authorization:") {
				spans := merged(hits)
				if len(spans) != 1 || spans[0].kind != "MIXED" || text[spans[0].start:spans[0].end] != tc.value {
					t.Errorf("wrong scheme span: %v", spans)
				}
				if bytes.Contains(credentialProjection(t, p, contextPayload(t, text)), []byte(tc.value)) {
					t.Error("scheme projection leak")
				}
			} else {
				checkCredentialDisplay(t, p, text, tc.value, "API_KEY")
			}
			raw, err := json.Marshal(map[string]string{"api_key": tc.value})
			if err != nil {
				t.Fatal(err)
			}
			inspect(t, p, string(raw))
			tag := p.known[tc.value]
			if tag == "" || p.Counts["API_KEY"] != 1 {
				t.Fatal("missing API_KEY")
			}
			restored, err := p.Restore([]byte(`{"choices":[{"message":{"content":"` + tag + `"}}]}`))
			if err != nil || gjson.GetBytes(restored, "choices.0.message.content").Str != tc.value {
				t.Errorf("round trip %q: %v", tc.before, err)
			}
		}
	}
	for _, name := range []string{"API Key", `api\_key`} {
		raw, err := json.Marshal(map[string]string{name: key})
		if err != nil {
			t.Fatal(err)
		}
		p := engineFor(t, policy()).Match(1, "m")
		if out := inspect(t, p, string(raw)); p.known[key] == "" || p.Counts["API_KEY"] == 0 || bytes.Contains(out, []byte(key)) {
			t.Errorf("unprotected field %q", name)
		}
	}
	for _, text := range []string{`API Key "name" is a column`, `API key is required`, `API key is not "different"`, `API keys are "optional"`, `:59A:AB12CD34`, `RAPIDS/AB12CD34`, `: GBP` + "\n: AB12CD34"} {
		raw := contextPayload(t, text)
		checkCredentialDisplay(t, engineFor(t, policy()).Match(1, "m"), text, "", "")
		if out := inspect(t, engineFor(t, policy()).Match(1, "m"), string(raw)); !bytes.Equal(out, raw) {
			t.Errorf("unexpected match %q", text)
		}
	}
}

func TestAuthorizationValuePropagation(t *testing.T) {
	for _, scheme := range []string{"Bearer", "Basic", "ApiKey"} {
		const value = "ZGVtbzpvbmx5"
		header := scheme + " " + value
		raw := `{"before":"` + value + `","headers":{"Authorization":"` + header + `"},"after":"copy ` + value + `"}`
		p := engineFor(t, policy()).Match(1, "m")
		out := inspect(t, p, raw)
		if bytes.Contains(out, []byte(value)) || p.known[header] == "" || p.known[value] == "" {
			t.Errorf("%s: missing protection for header or copy", scheme)
		}
		if p.values[p.known[value]].Kind != "MIXED" {
			t.Error("propagated copy acquired single-category permission")
		}
		checked, err := p.Recheck(t.Context(), []byte(`{"result":"`+value+`"}`), "", 1, "m")
		if err != nil || bytes.Contains(checked, []byte(value)) {
			t.Errorf("%s: copy visible on recheck: %v", scheme, err)
		}
		cfg := policy()
		cfg.Mode = "observe"
		if string(inspect(t, engineFor(t, cfg).Match(1, "m"), raw)) != raw {
			t.Error("observe altered a copy")
		}
		cfg = policy()
		cfg.Actions = map[string]Action{"SECRET": {Action: "warn"}, "TOKEN": {Action: "warn"}, "API_KEY": {Action: "warn"}}
		if string(inspect(t, engineFor(t, cfg).Match(1, "m"), raw)) != raw {
			t.Error("warning altered a copy")
		}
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
	if got := gjson.GetBytes(credentialProjection(t, p, original), "content").Str; got != `[REDACTED] password: "[REDACTED]" [REDACTED]` {
		t.Error(got)
	}
	checkCredentialRequestUnchanged(t, p, original)
	out := inspect(t, p, string(raw))
	if tag := p.known[full]; tag == "" || bytes.Contains(out, []byte(full)) {
		t.Fatalf("quoted Bearer escaped masking: %s", out)
	}

	cfg.Allow = map[string][]string{"SECRET": {full}}
	cfg.Actions = nil
	p = engineFor(t, cfg).Match(1, "m")
	out = inspect(t, p, string(raw))
	inner := p.known[value]
	if inner == "" || p.values[inner].Kind != "TOKEN" {
		t.Fatalf("allowed full value exposed inner value: %s", out)
	}
	if string(out) != strings.ReplaceAll(string(raw), value, inner) {
		t.Fatalf("inner value did not propagate to copies: %s", out)
	}

	// The display walker joins adjacent text blocks, but prose must
	// not turn into a parsed request header.
	split := []byte(`{"content":[{"text":"password: \""},{"text":"` + full + `"},{"text":"\""}]}`)
	p = engineFor(t, cfg).Match(1, "m")
	if got := credentialProjection(t, p, split); gjson.GetBytes(got, "content.1.text").Str != "[REDACTED]" {
		t.Fatalf("split projection: %s", got)
	}
	checkCredentialRequestUnchanged(t, p, split)
	// An exception for the complete header must not apply to the payload.
	cfg.Allow = nil
	cfg.FieldAllow = []FieldException{{"header", "SECRET", "/content/1/authorization", full}}
	blocks := `{"content":[{"text":"password: \""},{"authorization":"` + full + `"},{"text":"\""}]}`
	p = engineFor(t, cfg).Match(1, "m")
	out = inspect(t, p, blocks)
	if tag := p.known[value]; tag == "" || gjson.GetBytes(out, "content.1.authorization").Str != "Bearer "+tag {
		t.Error("whole-block exception changed inner credential protection")
	}

	cfg = policy()
	cfg.Actions = map[string]Action{"TOKEN": {Action: "block"}}
	if _, err := engineFor(t, cfg).Match(1, "m").Prepare(t.Context(), raw); err != Blocked {
		t.Fatalf("independent TOKEN block lost: %v", err)
	}
}

func TestPrivacyAPIKeySchemePolicies(t *testing.T) {
	for _, kind := range []string{"SECRET", "API_KEY"} {
		cfg := policy()
		cfg.Actions = map[string]Action{kind: {Action: "block"}}
		e := engineFor(t, cfg)
		for _, raw := range []string{`{"content":"Authorization: ApiKey AB12CD34"}`, `{"authorization":"ApiKey AB12CD34"}`} {
			if _, err := e.Match(1, "m").Prepare(t.Context(), []byte(raw)); err != Blocked {
				t.Errorf("%s: %s: %v", kind, raw, err)
			}
		}
	}
	for _, text := range []string{"Authorization: ApiKey\nHost: localhost", "authorization: apikeys AB12CD34", "password=ApiKey AB12CD34", "authorization: ApiKey", "authorization: Bearer AB12CD34"} {
		raw := contextPayload(t, text)
		p := engineFor(t, policy()).Match(1, "m")
		hits := credentialDisplayHits(t, p, text, "content")
		if slices.ContainsFunc(hits, func(h match) bool { return h.kind == "API_KEY" }) || !slices.ContainsFunc(hits, func(h match) bool { return h.kind == "SECRET" }) {
			t.Errorf("%q: %v", text, hits)
		}
		if text == "authorization: Bearer AB12CD34" {
			inspect(t, p, string(raw))
			if p.Counts["TOKEN"] != 1 || len(p.Counts) != 1 || p.known["AB12CD34"] == "" {
				t.Error(p.Counts)
			}
		} else {
			checkCredentialRequestUnchanged(t, p, raw)
		}
	}
}

package privacy

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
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
		p := e.Match(1, "m")
		raw, _ := json.Marshal(map[string]string{"content": tc.before + tc.value + tc.after})
		out := inspect(t, p, string(raw))
		tag := p.known[tc.value]
		if tag == "" || p.values[tag].Kind != tc.kind || gjson.GetBytes(out, "content").Str != tc.before+tag+tc.after {
			t.Errorf("%s: wrong boundaries or category: %s %v", tc.before, out, p.Counts)
		}
	}
	for _, text := range []string{
		"TASK" + strings.Repeat("aB3d", 8), key + "abcdef", "SK" + strings.Repeat("a", 31),
		"checksum " + token, "Password for this system: required",
		"Check password policy: version2026", "password for portal: 2026-12-12",
		"Password expired. Reference number: Example7!4", "API Key means a unique identifier, assigned by the system.",
		"Password for service: https://example.org/help2", "Session ID: " + strings.Repeat("ab91", 9),
	} {
		p := e.Match(1, "m")
		raw, _ := json.Marshal(map[string]string{"content": text})
		if out := inspect(t, p, string(raw)); !bytes.Equal(out, raw) {
			t.Errorf("unexpected match %s", out)
		}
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
		raw, _ := json.Marshal(map[string]string{"content": tc.text, "note": tc.values[0]})
		out := inspect(t, p, string(raw))
		expected := tc.text
		for _, v := range tc.values {
			tag := p.known[v]
			if tag == "" || bytes.Contains(out, []byte(v)) {
				t.Fatalf("exposed %q in %s", v, out)
			}
			expected = strings.ReplaceAll(expected, v, tag)
		}
		if gjson.GetBytes(out, "content").Str != expected || p.Masked != len(tc.values)+1 {
			t.Fatalf("bad offsets/counts: %s %d", out, p.Masked)
		}
		safe, err := p.Projection(t.Context(), raw)
		if err != nil || bytes.Contains(safe, []byte(tc.values[0])) {
			t.Errorf("unsafe projection: %s %v", safe, err)
		}
	}
	for _, text := range []string{"User,Password hint\nAlice,pet name", "Reset your password, please\nNext, item", "User,Password\n\nCity,Country\nRome,Italy"} {
		raw, _ := json.Marshal(map[string]string{"content": text})
		if out := inspect(t, e.Match(1, "m"), string(raw)); !bytes.Equal(raw, out) {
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
		raw, _ := json.Marshal(map[string]string{"content": tc.text})
		if _, err := e.Match(1, "m").Inspect(t.Context(), raw); err != tc.want {
			t.Errorf("malformed table: %v, want %v", err, tc.want)
		}
	}
	cfg.Actions = map[string]Action{"API_KEY": {Action: "block"}}
	p := engineFor(t, cfg).Match(1, "m")
	if _, err := p.Inspect(t.Context(), []byte(`{"content":"name,api_key\nadmin,private123"}`)); err != Blocked {
		t.Fatalf("action ignored: %v", err)
	}
}

func TestPrivacyCredentialColumnRecheck(t *testing.T) {
	p := engineFor(t, policy()).Match(1, "m")
	out := inspect(t, p, `{"content":"name,password\nAda,\"firstSecret\""}`)
	body, _ := json.Marshal(map[string]string{"content": gjson.GetBytes(out, "content").Str + "\nBob,newSecret"})
	checked, err := p.Recheck(t.Context(), body, "", 1, "m")
	if err != nil || bytes.Contains(checked, []byte("newSecret")) || !bytes.Contains(checked, []byte(p.known["firstSecret"])) {
		t.Fatalf("lost header or token: %s %v", checked, err)
	}
	safe, err := p.Projection(t.Context(), body)
	if err != nil || bytes.Contains(safe, []byte("newSecret")) || bytes.Contains(safe, []byte(Prefix)) {
		t.Fatalf("unsafe projection: %s %v", safe, err)
	}
}

func TestPrivacyCredentialColumnEscapes(t *testing.T) {
	const raw = `{"before":"Pa\"ss","content":"name,password\nAda,\"Pa\"\"ss\""}`
	p := engineFor(t, policy()).Match(1, "m")
	out := inspect(t, p, raw)
	if p.known[`Pa"ss`] == "" || p.known[`Pa""ss`] == "" || p.Masked != 2 {
		t.Errorf("escaped cell and its literal duplicate: %s", out)
	}
	safe, err := p.Projection(t.Context(), []byte(raw))
	if err != nil || bytes.Contains(safe, []byte("Pa")) {
		t.Errorf("projection: %s %v", safe, err)
	}
}

func TestPrivacyAssignmentSeparators(t *testing.T) {
	e := engineFor(t, policy())
	for _, label := range []string{"API_KEY", "acceſſ-Key", "privatekey", "SeCrEt", "token", "paſſword", "passwd", "passphrase", "pwd", "credential", "authorization", "mnemonic", "seed", "密码", "密钥", "助记词"} {
		for _, sep := range []string{"=", "\"\f\n\t:", "'" + strings.Repeat(" ", 64) + "="} {
			raw, _ := json.Marshal(map[string]string{"content": "12:30:01 ref=0 :20:123\n" + label + sep + `"demo 123"`})
			p := e.Match(1, "m")
			got := inspect(t, p, string(raw))
			if p.known["demo 123"] == "" || bytes.Contains(got, []byte("demo")) {
				t.Fatalf("unprotected label %s with %q: %s", label, sep, got)
			}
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
			raw, _ := json.Marshal(map[string]string{"content": tc.before + tc.key + tc.after})
			p := e.Match(1, "m")
			out := inspect(t, p, string(raw))
			tag := p.known[tc.key]
			if tag == "" || p.values[tag].Kind != "API_KEY" || gjson.GetBytes(out, "content").Str != tc.before+tag+tc.after {
				t.Errorf("enhanced=%t, %q: wrong span %s", enhanced, tc.before, out)
				continue
			}
			restored, err := p.Restore([]byte(`{"choices":[{"message":{"content":"` + tag + `"}}]}`))
			if err != nil || gjson.GetBytes(restored, "choices.0.message.content").Str != tc.key {
				t.Fatalf("round trip failed: %v", err)
			}
		}
		for _, text := range []string{`ghp\_short`, `sk\_live\_test`, `foo\_bar\_ABCDEF12345`, `api_key_status: active`, `RAPIDS/AB12CD34`, `:59A:AB12CD34`, `NTE|12|ID: AB12CD34|||`} {
			raw, _ := json.Marshal(map[string]string{"content": text})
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
			`{"api-key":"AB12CD34"}`,
		} {
			if _, err := e.Match(1, "m").Prepare(t.Context(), []byte(raw)); err != Blocked {
				t.Errorf("missed %s block: %s: %v", kind, raw, err)
			}
		}
	}
	cfg := policy()
	cfg.Tools = []Permission{{"lookup", "/query", "API_KEY"}, {"lookup", "/query", "SECRET"}}
	p := engineFor(t, cfg).Match(1, "m")
	inspect(t, p, `{"content":"api_key: AKIA0123456789ABCDEF"}`)
	k := p.values[p.known["AKIA0123456789ABCDEF"]].Kind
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
		raw, _ := json.Marshal(map[string]string{"content": tc.before + tc.value + tc.after})
		out := inspect(t, p, string(raw))
		tag := p.known[tc.value]
		if tag == "" || p.values[tag].Kind != "MIXED" || gjson.GetBytes(out, "content").Str != tc.before+tag+tc.after {
			t.Errorf("wrong overlapping span %q: %s", tc.before, out)
		}
	}
}

// Exercise overlapping API labels, provider prefixes and numeric candidates
// on the same 64 KiB input size as BenchmarkInspectionLatency.
func BenchmarkAPILatency(b *testing.B) {
	benchmarkAssignments(b, policy(), " API Key: AKIA0123456789ABCDE%c. ")
}

func BenchmarkHexFieldLatency(b *testing.B) {
	cfg := policy()
	cfg.HexCredentialFields = []string{"handoff", "ticket", "device_ref", "relay"}
	b.Run("API", func(b *testing.B) { benchmarkAssignments(b, cfg, " API Key: AKIA0123456789ABCDE%c. ") })
	b.Run("Hex", func(b *testing.B) { benchmarkAssignments(b, cfg, " ticket=47ae82e609cadb03511f9caa62cdf5%x ") })
}

func benchmarkAssignments(b *testing.B, cfg Policy, format string) {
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
	samples := make([]int64, 0, 16384)
	b.ReportAllocs()
	for b.Loop() {
		start := time.Now()
		p := e.Match(1, "test")
		body, err := p.Prepare(b.Context(), raw)
		if err != nil {
			b.Fatal(err)
		}
		if err := body.Replay(new(http.Request), "provider-model"); err != nil {
			b.Fatal(err)
		}
		p.ActivatePrepared()
		if p.Masked != 16 || len(p.active) != 8 {
			b.Fatal("wrong mask count", p.Masked, len(p.active))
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
			raw, _ := json.Marshal(map[string]string{"content": fill + tc.before + tc.value + tc.after})
			p := engineFor(t, policy()).Match(1, "m")
			out := inspect(t, p, string(raw))
			tag := p.known[tc.value]
			if tag == "" || p.Counts["API_KEY"] == 0 || gjson.GetBytes(out, "content").Str != fill+tc.before+tag+tc.after {
				t.Errorf("wrong capture %q length=%d: %v", tc.before, len(fill), p.Counts)
				continue
			}
			if strings.HasPrefix(strings.ToLower(tc.before), "authorization:") && p.values[tag].Kind != "MIXED" {
				t.Errorf("scheme did not retain SECRET and API_KEY restrictions: %v", p.Counts)
			}
			safe, err := p.Projection(t.Context(), raw)
			if err != nil || bytes.Contains(safe, []byte(tc.value)) {
				t.Errorf("projection: %q: %v", tc.before, err)
			}
			restored, err := p.Restore([]byte(`{"choices":[{"message":{"content":"` + tag + `"}}]}`))
			if err != nil || gjson.GetBytes(restored, "choices.0.message.content").Str != tc.value {
				t.Errorf("round trip %q: %v", tc.before, err)
			}
		}
	}
	for _, name := range []string{"API Key", `api\_key`} {
		raw, _ := json.Marshal(map[string]string{name: key})
		p := engineFor(t, policy()).Match(1, "m")
		if out := inspect(t, p, string(raw)); p.known[key] == "" || p.Counts["API_KEY"] == 0 || bytes.Contains(out, []byte(key)) {
			t.Errorf("unprotected field %q", name)
		}
	}
	for _, text := range []string{`API Key "name" is a column`, `API key is required`, `API key is not "different"`, `API keys are "optional"`, `:59A:AB12CD34`, `RAPIDS/AB12CD34`, `: GBP` + "\n: AB12CD34"} {
		raw, _ := json.Marshal(map[string]string{"content": text})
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
	raw, _ := json.Marshal(map[string]string{"content": text})
	full := "Bearer " + value

	cfg := policy()
	cfg.Actions = map[string]Action{"TOKEN": {Action: "warn"}}
	p := engineFor(t, cfg).Match(1, "m")
	out := inspect(t, p, string(raw))
	if tag := p.known[full]; tag == "" || bytes.Contains(out, []byte(full)) {
		t.Fatalf("quoted Bearer escaped masking: %s", out)
	}

	cfg.Allow = map[string][]string{"SECRET": {full}}
	p = engineFor(t, cfg).Match(1, "m")
	out = inspect(t, p, string(raw))
	inner := p.known[value]
	if inner == "" || p.values[inner].Kind != "SECRET" {
		t.Fatalf("allowed full value exposed inner value: %s", out)
	}
	if got, want := gjson.GetBytes(out, "content").Str, strings.ReplaceAll(text, value, inner); got != want {
		t.Fatalf("inner value did not propagate to copies: %s", out)
	}

	// The quoted span can be exactly one block, even though it is only a
	// substring of the concatenated message. An exception for that block
	// must not apply to the inner value.
	cfg.Allow = nil
	cfg.FieldAllow = []FieldException{{"header", "SECRET", "/content/1/text", full}}
	blocks := `{"content":[{"text":"password: \""},{"text":"` + full + `"},{"text":"\""}]}`
	p = engineFor(t, cfg).Match(1, "m")
	out = inspect(t, p, blocks)
	if tag := p.known[value]; tag == "" || gjson.GetBytes(out, "content.1.text").Str != "Bearer "+tag {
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
		raw, _ := json.Marshal(map[string]string{"content": text})
		p := engineFor(t, policy()).Match(1, "m")
		inspect(t, p, string(raw))
		if p.Counts["API_KEY"] != 0 || p.Counts["SECRET"] == 0 {
			t.Errorf("%q: %v", text, p.Counts)
		}
	}
}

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

func TestPrivacyExplicitCredentialDetails(t *testing.T) {
	e := engineFor(t, policy())
	for _, tc := range []struct{ label, value, kind string }{
		{"Passport ID Number: ", "AB1234YZ", "PASSPORT"},
		{"ID Type: Passport\nID Number: ", "AB1234YZ", "PASSPORT"},
		{"CVV: ", "012", "SECRET"},
		{"CVV è ", "023", "SECRET"},
		{"CVC2 = ", "1234", "SECRET"},
		{"codice CVV è *", ")*AxBdef2%Zg", "SECRET"},
	} {
		raw, _ := json.Marshal(map[string]string{"content": tc.label + tc.value + " "})
		p := e.Match(1, "m")
		out := inspect(t, p, string(raw))
		if p.values[p.known[tc.value]].Kind != tc.kind {
			t.Errorf("missed %s: %s", tc.label, out)
		}
	}
	for _, text := range []string{"CVV is required", "subject: CVC 2026", "CVV: 1234567", "Passport ID format"} {
		raw, _ := json.Marshal(map[string]string{"content": text})
		if !bytes.Equal(inspect(t, e.Match(1, "m"), string(raw)), raw) {
			t.Errorf("incorrect match %s", text)
		}
	}
	if _, err := e.Match(1, "m").Inspect(t.Context(), []byte(`{"cvv":123}`)); err != Opaque {
		t.Errorf("cannot safely mask numeric CVV: %v", err)
	}
}

func TestPrivacyUnlabeledCredentials(t *testing.T) {
	standard := engineFor(t, policy())
	cfg := policy()
	cfg.UnlabeledCredentials = true
	cfg.Retention = "sanitized"
	e := engineFor(t, cfg)
	for _, tc := range []struct{ value, kind string }{
		{"9eBc0F12DcA45b18cEbaf481BaD06AB7", "API_KEY"},
		{"6fA29c1EbD407CA13ed230dcFEb89A427bA0", "API_KEY"},
		{"pQ5M8vseJwYx41LhDao72XGZ_4bK3tnrVgFA6uNPHkscBy0iSRd9WmUq8E5zjC2f", "API_KEY"},
		{"vB1XaD-9t64Qy3EWj9gL3n5C8zB4X", "API_KEY"},
		{"Xe8vP!qmH5#Lb2Z", "SECRET"},
		{"41AzP^Kn0Yb$swX", "SECRET"},
		{"K9%3fGbW", "SECRET"},
		{"fE7vKabRZ_q", "SECRET"},
	} {
		raw, _ := json.Marshal(map[string]string{"content": "ref: " + tc.value + "; " + tc.value + "."})
		if got := inspect(t, standard.Match(1, "m"), string(raw)); !bytes.Equal(got, raw) {
			t.Errorf("not opt-in: %s", got)
		}
		p := e.Match(1, "m")
		out := inspect(t, p, string(raw))
		tag := p.known[tc.value]
		if p.values[tag].Kind != tc.kind || p.Masked != 2 || gjson.GetBytes(out, "content").Str != "ref: "+tag+"; "+tag+"." {
			t.Errorf("wrong match %s %v", out, p.Counts)
		}
		safe, err := p.Projection(t.Context(), raw)
		if err != nil || bytes.Contains(safe, []byte(tc.value)) {
			t.Errorf("log leak: %v", err)
		}
	}
	for _, text := range []string{
		"5eb63bbbe01eeed093cb22bb8f5acdc3", "5EB63BBBE01EEED093CB22BB8F5ACDC3",
		"aB71509F-2068-4adb-Ade0-fa77Db9E17D5", "AZ1234CD", "12Example_ID_2026",
		"Report_Annual_Review_2026.pdf", "Sales-Plan-Q4-2026-10-28", "2026-12-12T15:46:11Z",
		"Order#12345", "ClientID_123456", "AB12+CD34+France", "GET /Account%20Settings",
		strings.Repeat("Ab0+", 16), strings.Repeat("AAAbbb9", 10), "1BoatSLRHtKNngkdXEeobR76b53LETtpyT",
		"for(i=0;i<itemCount;i++)", "Version2ReleaseCandidate#4",
		"N1*Smithson~", "A1*ExampleName2~", "John-Smith^CA^1024^",
		"(City-Team)4", "InternationalAccountStatement_2026Q1.pdf",
		"Build#42", "v2%20API", "Idx7F8#G", "AAA%23name", "/K9%3fGbW", "K9%3fGbW@example",
		"0123456789012345678901234567890123456789012345678901234567890123456789012345678901234567890123456789012345678901234567890123456789K9%3fGbW",
	} {
		raw, _ := json.Marshal(map[string]string{"content": text})
		if got := inspect(t, e.Match(1, "m"), string(raw)); !bytes.Equal(got, raw) {
			t.Errorf("false positive %q: %s", text, got)
		}
	}
}

func TestPrivacyUnlabeledBoundaries(t *testing.T) {
	cfg := policy()
	cfg.UnlabeledCredentials = true
	e := engineFor(t, cfg)
	const secret = "Xe8vP!qmH5#Lb2Z"
	for _, c := range []struct{ prefix, suffix string }{
		{"password (", ")"}, {"(Wachtwoord: ", ")"}, {"MOA+1++", "'"},
		{"field=", "\\\nnext"}, {"", "; next"},
		{":52:/", "\\\r\nnext"},
	} {
		p := e.Match(1, "m")
		raw, _ := json.Marshal(map[string]string{"content": c.prefix + secret + c.suffix})
		out := inspect(t, p, string(raw))
		tag := p.known[secret]
		if tag == "" || gjson.GetBytes(out, "content").Str != c.prefix+tag+c.suffix || p.Counts["SECRET"] != 1 {
			t.Errorf("bad credential span %s %v", out, p.Counts)
		}
	}
}

func TestPrivacyUnlabeledPolicyScope(t *testing.T) {
	const key = "9eBc0F12DcA45b18cEbaf481BaD06AB7"
	cfg := policy()
	cfg.Secrets = false
	cfg.UnlabeledCredentials = true
	cfg.Bind.Keys = []uint{42}
	cfg.Actions = map[string]Action{"API_KEY": {Action: "block"}}
	base := policy()
	base.Name = "baseline"
	e := engineFor(t, base, cfg)
	raw := []byte(`{"content":"` + key + `"}`)
	if out, err := e.Match(1, "m").Inspect(t.Context(), raw); err != nil || !bytes.Equal(raw, out) {
		t.Fatal("unexpected cross-key enforcement")
	}
	if _, err := e.Match(42, "m").Inspect(t.Context(), raw); err != Blocked {
		t.Fatalf("block: %v", err)
	}
	cfg.Mode = "observe"
	p := engineFor(t, cfg).Match(42, "m")
	if got := inspect(t, p, string(raw)); !bytes.Equal(got, raw) || p.Counts["API_KEY"] != 1 {
		t.Fatal("observe changed input or missed event")
	}
	if safe, err := p.Projection(t.Context(), raw); err != nil || bytes.Contains(safe, []byte(key)) {
		t.Fatal("observe leaked")
	}
}

func TestPrivacyUnlabeledRecheck(t *testing.T) {
	cfg := policy()
	cfg.UnlabeledCredentials = true
	p := engineFor(t, cfg).Match(1, "m")
	const secret = "Xe8vP!qmH5#Lb2Z"
	out := inspect(t, p, `{"content":"`+secret+`"}`)
	tag := p.known[secret]
	if tag == "" {
		t.Fatal("missing client tag")
	}
	const injected = "41AzP^Kn0Yb$swX"
	body, _ := json.Marshal(map[string]string{"content": gjson.GetBytes(out, "content").Str + " " + injected})
	rechecked, err := p.Recheck(t.Context(), body, "", 1, "m")
	if err != nil || bytes.Contains(rechecked, []byte(injected)) || !bytes.Contains(rechecked, []byte(tag)) || len(p.values) != 1 {
		t.Fatalf("new secret exposed or given restoration rights: %s %v", rechecked, err)
	}
}

func BenchmarkUnlabeledCredentials(b *testing.B) {
	// Force the mixed-case/digit prefilter to pass on a field with 16
	// existing hits. Identical output is required from both configurations.
	raw := bytes.Replace(samplePayload(16), []byte("the quick"), []byte("Ref 2 abc"), 1)
	for _, mode := range []string{"off", "on"} {
		cfg := policy()
		cfg.UnlabeledCredentials = mode == "on"
		e := engineFor(b, cfg)
		b.Run(mode, func(b *testing.B) {
			b.SetBytes(int64(len(raw)))
			b.ReportAllocs()
			for b.Loop() {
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
					b.Fatal("unexpected masking")
				}
			}
		})
	}
}

// Exercise the actual unlabeled path, including simultaneous PII rules.
func BenchmarkDenseCredentials(b *testing.B) {
	cfg := policy()
	cfg.UnlabeledCredentials = true
	e := engineFor(b, cfg)
	var data strings.Builder
	data.WriteString(`{"model":"test","messages":[{"role":"user","content":"`)
	for i := range 16 {
		data.WriteString(strings.Repeat("the quick brown fox jumps over the lazy dog. ", 89))
		fmt.Fprintf(&data, " Xe8vP!qmH5#Lb2%c ", 'A'+i%8)
	}
	data.WriteString(strings.Repeat(" ", (64<<10)-data.Len()-4))
	data.WriteString(`"}]}`)
	raw := []byte(data.String())
	samples := make([]int64, 0, 16384)
	b.SetBytes(int64(len(raw)))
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
		if p.Masked != 16 || len(p.active) != 8 || p.Counts["SECRET"] != 16 {
			b.Fatal("bad masks", p.Counts, p.Masked, len(p.active))
		}
		if len(samples) < cap(samples) {
			samples = append(samples, time.Since(start).Nanoseconds())
		}
	}
	slices.Sort(samples)
	b.ReportMetric(float64(samples[len(samples)*99/100])/1000, "µs-p99")
}

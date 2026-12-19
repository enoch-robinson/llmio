package privacy

import (
	"bytes"
	"net/http"
	"strings"
	"testing"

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
		checkCredentialDisplay(t, e.Match(1, "m"), tc.label+tc.value+" ", tc.value, tc.kind)
	}
	for _, text := range []string{"CVV is required", "subject: CVC 2026", "CVV: 1234567", "Passport ID format"} {
		checkCredentialDisplay(t, e.Match(1, "m"), text, "", "")
		raw := contextPayload(t, text)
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
		text := "ref: " + tc.value + "; " + tc.value + "."
		raw := contextPayload(t, text)
		checkCredentialDisplay(t, standard.Match(1, "m"), text, "", "")
		if got := inspect(t, standard.Match(1, "m"), string(raw)); !bytes.Equal(got, raw) {
			t.Errorf("not opt-in: %s", got)
		}
		p := e.Match(1, "m")
		checkCredentialRequestUnchanged(t, p, raw)
		hits := merged(credentialDisplayHits(t, p, text, "content"))
		out := credentialProjection(t, p, raw)
		if len(hits) != 2 || hits[0].kind != tc.kind || hits[1].kind != tc.kind || gjson.GetBytes(out, "content").Str != "ref: [REDACTED]; [REDACTED]." {
			t.Errorf("wrong match %s %v", out, hits)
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
		checkCredentialDisplay(t, e.Match(1, "m"), text, "", "")
		raw := contextPayload(t, text)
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
		checkCredentialDisplay(t, p, c.prefix+secret+c.suffix, secret, "SECRET")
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
	if !bytes.Equal(credentialProjection(t, e.Match(1, "m"), raw), raw) {
		t.Error("cross-key projection")
	}
	scoped := e.Match(42, "m")
	checkCredentialDisplay(t, scoped, key, key, "API_KEY")
	checkCredentialRequestUnchanged(t, scoped, raw)
	cfg.Mode = "observe"
	p := engineFor(t, cfg).Match(42, "m")
	checkCredentialRequestUnchanged(t, p, raw)
	if safe, err := p.Projection(t.Context(), raw); err != nil || bytes.Contains(safe, []byte(key)) {
		t.Fatal("observe leaked")
	}
}

func TestPrivacyUnlabeledRecheck(t *testing.T) {
	cfg := policy()
	cfg.UnlabeledCredentials = true
	p := engineFor(t, cfg).Match(1, "m")
	const secret = "Xe8vP!qmH5#Lb2Z"
	checkCredentialRequestUnchanged(t, p, contextPayload(t, secret))
	inspect(t, p, `{"password":"`+secret+`"}`)
	tag := p.known[secret]
	if tag == "" {
		t.Fatal("missing client tag")
	}
	const injected = "41AzP^Kn0Yb$swX"
	body := []byte(`{"content":"` + tag + ` ` + injected + `"}`)
	unchanged, err := p.Recheck(t.Context(), body, "", 1, "m")
	if err != nil || !bytes.Equal(unchanged, body) || len(p.values) != 1 {
		t.Fatalf("unlabeled recheck: %s %v", unchanged, err)
	}
	if got := gjson.GetBytes(credentialProjection(t, p, body), "content").Str; got != "[REDACTED] [REDACTED]" {
		t.Fatal(got)
	}
	body = []byte(`{"content":"` + tag + `","password":"` + injected + `"}`)
	rechecked, err := p.Recheck(t.Context(), body, "", 1, "m")
	if err != nil || bytes.Contains(rechecked, []byte(injected)) || !bytes.Contains(rechecked, []byte(tag)) || len(p.values) != 1 {
		t.Fatalf("new secret exposed or given restoration rights: %s %v", rechecked, err)
	}
}

func BenchmarkUnlabeledCredentials(b *testing.B) {
	// Request-side PII handling must not depend on display-only settings.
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
	benchmarkAssignments(b, cfg, " Xe8vP!qmH5#Lb2%c ", "SECRET")
}

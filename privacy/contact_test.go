package privacy

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/tidwall/gjson"
)

func TestDevelopmentOutputPrivacy(t *testing.T) {
	for _, mode := range []string{"personal", "infrastructure", "both"} {
		cfg := policy()
		cfg.Personal = mode != "infrastructure"
		cfg.Infrastructure = mode != "personal"
		e := engineFor(t, cfg)
		for _, text := range []string{
			"only in CI via taiki-e `cargo-deny@0.20.2`); license/advisory",
			"with:\n  tool: cargo-nextest@0.9.140\n  fallback: non",
			"pkg@1.2.3 pkg@1.2.3 @scope/lib@2.4.0-rc.1",
			"go install example.org/module@v1.12.3",
			"date-fns-jalali@4.1.0-0",
			"npm install react@18.2.0-canary.123 pkg@1.2.x",
			"uses: actions/checkout@v4",
			"uses: taiki-e/install-action@stable",
			"github.com/modern-go/concurrent v0.0.0-20180228061459-e0a39a4cb421/go.mod",
			"go/pkg/mod/golang.org/x/tools@v0.20.1-0.20240517120000-abcdef123456",
			"sha256:aa:bb:cc:dd:ee:ff:00:11",
			"timestamp_ms=1765800000009",
			"created_at: 1765800000000006",
			"UnixNano: 1765800000000000009",
			"file_size=13800138000",
			`{"request_id":"1923000000000000002"}`,
			`build_id=20261215000005`,
			"http_requests_total 1 1765800000007",
			"cpu_seconds_count{job=\"worker\"} 1 1765800000007\n",
			"queue_size_bytes 1.25\t1765800000009",
			"0.7 279848 154988 ? R 07:31 0:32 worker",
			"root  841336 94.1  0.7 279848 154988 ?    R 07:31 0:12 worker",
			"dev  178  1.0  0.7 279848 154988 pts/2 Sl 09:33 0:03 build",
		} {
			p := e.Match(1, "m")
			raw, _ := json.Marshal(map[string]string{"role": "tool", "content": text})
			personalRequestUnchanged(t, p, raw)
			if out := personalProjection(t, p, string(raw)); len(p.Counts) != 0 || !bytes.Equal(raw, out) {
				t.Errorf("%s %q: %v", mode, text, p.Counts)
			}
		}
	}
}

func TestNumericContextAndIndependentEvidence(t *testing.T) {
	cfg := policy()
	cfg.Infrastructure = true
	e := engineFor(t, cfg)
	for _, raw := range []string{
		`{"file_size":13800138000,"size":13800138000,"timestamp_ms":1765800000009}`,
		`{"size":"13800138000","timestamp_ns":"1765800000000000009"}`,
		`{"requestId":1923000000000000002,"buildId":20261215000005}`,
	} {
		if got := personalProjection(t, e.Match(1, "m"), raw); string(got) != raw {
			t.Errorf("unexpected mask: %s", got)
		}
	}
	for _, raw := range []string{
		`{"content":"timestamp_ms=1765800000009","card_number":"1765800000009"}`,
		`{"size":"13800138000","phone":"13800138000"}`,
		`{"content":"timestamp_ms=4111111111111111"}`,
		`{"content":"request_id=4111111111111111110"}`,
		`{"content":"order_id=1923000000000000002"}`,
		`{"content":"build_id=20260230000008"}`,
		`{"content":"build_id=20261215250006"}`,
		`{"content":"http_requests_total 1 1765800000007 extra"}`,
		`{"content":"card 1 1765800000007"}`,
		`{"content":"ssh admin@v1.2"}`,
		`{"content":"ssh admin@10.0.0.1"}`,
		`{"content":"email: user@v1.2"}`,
		`{"content":"mac: aa:bb:cc:dd:ee:ff"}`,
		`{"content":"mac:aa:bb:cc:dd:ee:ff"}`,
	} {
		p := e.Match(1, "m")
		got := personalProjection(t, p, raw)
		if !bytes.Contains(got, []byte("[REDACTED]")) || bytes.Contains(got, []byte("1765800000009")) || bytes.Contains(got, []byte("13800138000")) {
			t.Errorf("missing mask: %s", got)
		}
	}
}

func TestPrivacyContactBoundaries(t *testing.T) {
	e := engineFor(t, policy())
	for _, tc := range []struct{ kind, before, value, after string }{
		{"EMAIL", "tool: pkg@0.9.140 contact: ", "cargo-deny@0.20.example.org", ""},
		{"EMAIL", "", "user@v1.2.3.dev", ""},
		{"EMAIL", "", "user@192.0.2.1", ""},
		{"EMAIL", "", "dev@123.io", ""},
		{"CARD", "root 841336 94.1 0.7 279848 154988 ? R 07:31 0:12 card: ", "4111 1111 1111 1111", ""},
		{"CARD", "Card: ", "7 279848 154988", ""},
		{"CARD", "http_requests_total 1 ", "4111111111111111", ""},
		{"CARD", "数量 1 ", "4111111111111111", " 元"},
		{"EMAIL", "email: `", "user@example.org", "`"},
		{"EMAIL", "Email: ", `alex\_team@example.org`, "."},
		{"EMAIL", "Contact: ", "élise.test@example.org", "."},
		{"EMAIL", "邮箱：", "user@[Example Company].com", "。"},
		{"EMAIL", "PER+IV+", "team@example.org", "'"},
		{"PHONE", "phone_number: ", "22 333 444 55", "."},
		{"PHONE", `phone\_number: `, "22 333 444 55", "."},
		{"PHONE", "Téléphone : ", "+33 12-34 56 78", "."},
		{"PHONE", "Telefon: ", "+49 (0) 123 45678 90", "."},
		{"PHONE", "Teléfono: ", "+34 91 234 56 78", "."},
		{"PHONE", "Telefono: ", "[+39] 02-1234567", "."},
		{"PHONE", "Contactgegevens: ", "1234-5678", "."},
		{"PHONE", "Telefoon: ", "1234-5678 9876", "."},
		{"PHONE", "Phone: _", "202-555-0101", "_"},
		{"PASSPORT", "Passport number of the primary driver: ", "A12345678", "."},
		{"PASSPORT", "Numéro de passeport de l’expéditeur : ", "A12345678", "."},
		{"PASSPORT", "Número de pasaporte de la remitente: ", "123456789", "."},
		{"SSN", "Social Security Number: ", "***-**-1234", "."},
		{"SSN", "SSN del Prestatario: ", "123456789012345", "."},
	} {
		checkPersonalSpan(t, e.Match(1, "m"), tc.kind, tc.before, tc.value, tc.after)
	}
}

func TestPrivacyInterchangePhoneSeparators(t *testing.T) {
	cfg := policy()
	cfg.Actions = map[string]Action{"PHONE": {Action: "block"}}
	e := engineFor(t, cfg)
	for _, text := range []string{
		"UNB+UNOC:3+1234567890123:14+2234567890123:14+241119:1435+1234567890'",
		"Header\nUNB+UNOA:1+123456789+987654321+240101:1200+1'",
		"UNB+UNOC:3+1234567890123::9+ABC'", "BGM+380+1234567890+9'", "UNZ+3+1234567890'", "NAD+BY+1234567890123::9'", "LIN+1++1234567890123:IN'",
		"Invoice: 1234-5678", "Ref: 22 333 444 55", "Passport number of items: 123456789",
	} {
		raw, _ := json.Marshal(map[string]string{"content": text})
		if got := personalProjection(t, e.Match(1, "m"), string(raw)); !bytes.Equal(got, raw) {
			t.Errorf("incorrect mask %s", got)
		}
	}
	for _, text := range []string{
		"Call +12025550123", "UNB+UNOC:3+12025550123:TE'", "BGM+380+12025550123:TE'", "NAD+BY+12025550123:TE'", "LIN+1++12025550123:TE'", "UNZ+3+12025550123 ext",
		"UNB+UNOC:3+sender+receiver'\nCOM+12025550123:TE'",
		"UNB+UNOC:3+sender+receiver'\nPhone: +12025550123", "UNB+UNOC:3+Phone +12025550123",
		"UNB+UNOC:3++12025550123:TE'", "UNB+UNOC:3+123456789:14+receiver'\n+12025550123",
	} {
		p := e.Match(1, "m")
		personalRequestUnchanged(t, p, contextPayload(t, text))
		before, after, _ := strings.Cut(text, "+12025550123")
		checkPersonalSpan(t, p, "PHONE", before, "+12025550123", after)
	}
	if _, err := e.Match(1, "m").Inspect(t.Context(), []byte(`{"phone":"+12025550123"}`)); err != Blocked {
		t.Errorf("structured phone: %v", err)
	}
}

func TestPrivacyPIIColumns(t *testing.T) {
	cfg := policy()
	const raw = `{"content":"Name,passport_number,phone_number,password\nLee,A00000001,2125550101,ordinary","note":"A00000001"}`
	const structured = `{"phone_number":"2125550101","password":"ordinary"}`
	for _, personal := range []bool{true, false} {
		cfg.Secrets, cfg.Personal = !personal, personal
		e := engineFor(t, cfg)
		p := e.Match(1, "m")
		personalRequestUnchanged(t, p, []byte(raw))
		got := personalProjection(t, p, raw)
		h := personalDisplayHits(t, p, gjson.Get(raw, "content").Str, "content")
		if len(h) != 3 || h[0].kind != "PASSPORT" || h[1].kind != "PHONE" || h[2].kind != "SECRET" || gjson.GetBytes(got, "content").Str != "Name,passport_number,phone_number,password\nLee,[REDACTED],[REDACTED],[REDACTED]" || gjson.GetBytes(got, "note").Str != "[REDACTED]" {
			t.Errorf("PII projection: %s %+v", got, h)
		}
		p = e.Match(1, "m")
		got = inspect(t, p, structured)
		if p.Masked != 1 || (p.Counts["PHONE"] == 1) != personal || (p.Counts["SECRET"] == 1) == personal || bytes.Contains(got, []byte("2125550101")) == personal || bytes.Contains(got, []byte("ordinary")) != personal {
			t.Errorf("structured selection: %s %v", got, p.Counts)
		}
	}
}

func TestPrivacyColumnTruncation(t *testing.T) {
	e := engineFor(t, policy())
	for _, text := range []string{
		"Name,Phone\nLee,2026-10-15",
		"Name,City,Phone\nLee,\"unfinished",
	} {
		raw, _ := json.Marshal(map[string]string{"content": text})
		out := personalProjection(t, e.Match(1, "m"), string(raw))
		if !bytes.Equal(out, raw) {
			t.Errorf("unexpected masking: %s", out)
		}
	}
	p := e.Match(1, "m")
	checkPersonalSpan(t, p, "EMAIL", "first@[", "second@[hidden].org", "")
}

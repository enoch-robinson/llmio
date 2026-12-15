package privacy

import (
	"bytes"
	"encoding/json"
	"testing"

	"github.com/tidwall/gjson"
)

func TestPrivacyContactBoundaries(t *testing.T) {
	e := engineFor(t, policy())
	for _, tc := range []struct{ kind, before, value, after string }{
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
		p := e.Match(1, "m")
		raw, _ := json.Marshal(map[string]string{"content": tc.before + tc.value + tc.after})
		out := inspect(t, p, string(raw))
		tag := p.known[tc.value]
		if tag == "" || p.values[tag].Kind != tc.kind || gjson.GetBytes(out, "content").Str != tc.before+tag+tc.after {
			t.Errorf("%s %s: %s %v", tc.kind, tc.before, out, p.Counts)
		}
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
		if got := inspect(t, e.Match(1, "m"), string(raw)); !bytes.Equal(got, raw) {
			t.Errorf("incorrect mask %s", got)
		}
	}
	for _, text := range []string{
		"Call +12025550123", "UNB+UNOC:3+12025550123:TE'", "BGM+380+12025550123:TE'", "NAD+BY+12025550123:TE'", "LIN+1++12025550123:TE'", "UNZ+3+12025550123 ext",
		"UNB+UNOC:3+sender+receiver'\nCOM+12025550123:TE'",
		"UNB+UNOC:3+sender+receiver'\nPhone: +12025550123", "UNB+UNOC:3+Phone +12025550123",
		"UNB+UNOC:3++12025550123:TE'", "UNB+UNOC:3+123456789:14+receiver'\n+12025550123",
	} {
		raw, _ := json.Marshal(map[string]string{"content": text})
		if _, err := e.Match(1, "m").Inspect(t.Context(), raw); err != Blocked {
			t.Errorf("missed phone in %s: %v", text, err)
		}
	}
}

func TestPrivacyPIIColumns(t *testing.T) {
	cfg := policy()
	cfg.Secrets = false
	const raw = `{"content":"Name,passport_number,phone_number,password\nLee,A00000001,2125550101,ordinary","note":"A00000001"}`
	p := engineFor(t, cfg).Match(1, "m")
	got := inspect(t, p, raw)
	if p.Masked != 3 || p.Counts["PHONE"] != 1 || p.Counts["PASSPORT"] != 1 || !bytes.Contains(got, []byte("ordinary")) {
		t.Errorf("incorrect PII selection: %s %v", got, p.Counts)
	}
	cfg.Secrets, cfg.Personal = true, false
	p = engineFor(t, cfg).Match(1, "m")
	got = inspect(t, p, raw)
	if p.Masked != 1 || p.known["ordinary"] == "" || !bytes.Contains(got, []byte("2125550101")) {
		t.Errorf("incorrect credential selection: %s", got)
	}
}

func TestPrivacyColumnTruncation(t *testing.T) {
	e := engineFor(t, policy())
	for _, text := range []string{
		"Name,Phone\nLee,2026-10-15",
		"Name,City,Phone\nLee,\"unfinished",
	} {
		raw, _ := json.Marshal(map[string]string{"content": text})
		out := inspect(t, e.Match(1, "m"), string(raw))
		if !bytes.Equal(out, raw) {
			t.Errorf("unexpected masking: %s", out)
		}
	}
	p := e.Match(1, "m")
	inspect(t, p, `{"content":"first@[second@[hidden].org"}`)
	if p.known["second@[hidden].org"] == "" || p.Masked != 1 {
		t.Fatal("overlapping email candidates")
	}
}

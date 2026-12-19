package privacy

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
)

func TestPrivacyRegionalContext(t *testing.T) {
	e := engineFor(t, policy())
	for _, tc := range []struct{ kind, prefix, value, suffix string }{
		{"PHONE", "Teléfono: ", "(55) 1234-5678", "."},
		{"PHONE", "Contact number: ", "0123456789", " ext."},
		{"PHONE", "Telefon: ", "03012345678", " EUR"},
		{"PHONE", "Numero verde ", "800 123 456", ","},
		{"PHONE", "<esp:phoneNumber>", "01234567890", "</esp:phoneNumber>"},
		{"PHONE", "Tél: ", "06 12 34 56 78", "."},
		{"PHONE", "Teléfono: ", "+52 55 1234 5678", ";"},
		{"PHONE", "Phone: ", "202-555-0142x351", "!"},
		{"CARD", "Número de tarjeta: ", "4111 1111 1111 1112", "."},
		{"CARD", "Carta di credito: ", "4111-1111-1111-1112", "."},
		{"CARD", "Card Number:** ", "4111-1111-1111-1112", "."},
		{"SSN", "National Insurance Number: ", "QQ 12 34 56 C", "."},
		{"SSN", "SSN: ", "QQ 123456 C", "."},
		{"SSN", "SSN: ", "000000-0000", "."},
		{"SSN", "Social Security Number: ", "000000000", "."},
		{"SSN", "Codice fiscale: ", "RSSMRA80A01H501U", "."},
		{"IBAN", "IBAN: ", "DE00 3704 0044 0532 0130 00", " EUR"},
		{"IBAN", "iban: ", "nl91 abna 0417 1643 00", "."},
		{"IBAN", "IBAN: ", "nl91 abna 0417 1643 01", "."},
		{"SECRET", "Passwort \"", "a #synthetic1!", "\""},
		{"SECRET", "Contraseña de acceso:** ", "xD3mo!token", " "},
		{"SECRET", "password is \"", "a #synthetic1!", "\""},
		{"API_KEY", "API-Schlüssel ", "synthetic00123456789", "."},
	} {
		t.Run(tc.kind+"/"+tc.prefix, func(t *testing.T) {
			checkPersonalSpan(t, e.Match(1, "m"), tc.kind, tc.prefix, tc.value, tc.suffix)
		})
	}
	for _, text := range []string{
		"Invoice 0123456789", "Ref 000000-0000", "Room QQ 123456 C", "Account 4111-1111-1111-1112",
		"Order NL91 ABNA 0417 1643 01", "IBAN: ABCD 12345", "SSN required", "Your password is required",
		"API-Schlüssel beantragen", "Phone: 2026-12-12", "Phone: 12345678901234567890",
	} {
		raw, _ := json.Marshal(map[string]string{"content": text})
		if got := personalProjection(t, e.Match(1, "m"), string(raw)); !bytes.Equal(got, raw) {
			t.Errorf("false positive: %s", got)
		}
	}
}

func TestPrivacyKnownValueAfterDecoys(t *testing.T) {
	const v = "not-an-email@internal"
	// Earlier unlabelled occurrences must use the same mapping even after
	// many near matches. Only the display scan recognizes a prose assignment.
	e := engineFor(t, policy())
	for _, n := range []int{0, 1, 16, 128} {
		prefix := strings.Repeat("not-an-email@internaZ ", n) + strings.Repeat("u", 2000)
		prose := contextPayload(t, prefix+v+v+" password="+v)
		p := e.Match(1, "m")
		personalRequestUnchanged(t, p, prose)
		display := personalProjection(t, p, string(prose))
		if bytes.Contains(display, []byte(v)) || !bytes.Contains(display, []byte(prefix+"[REDACTED][REDACTED] password=[REDACTED]")) {
			t.Errorf("decoys=%d: display propagation lost", n)
		}
		raw, _ := json.Marshal(map[string]string{"model": "m", "content": prefix + v + v, "password": v})
		p = e.Match(1, "m")
		out := inspect(t, p, string(raw))
		if p.Masked != 3 || len(p.active) != 1 || bytes.Contains(out, []byte(v)) || !bytes.Contains(out, []byte(prefix)) {
			t.Errorf("decoys=%d: masked=%d active=%d", n, p.Masked, len(p.active))
		}
	}
}

func TestPrivacyAdjacentBankAccounts(t *testing.T) {
	const first = "NL91 ABNA 0417 1643 00"
	const second = "GB82 WEST 1234 5698 7654 32"
	for _, text := range []string{first + " " + second, "Ref AB12 " + first + " " + second + " EUR"} {
		p := engineFor(t, policy()).Match(1, "m")
		raw, _ := json.Marshal(map[string]string{"content": text})
		out := personalProjection(t, p, string(raw))
		h := personalDisplayHits(t, p, text, "content")
		if len(h) != 2 || h[0].kind != "IBAN" || h[1].kind != "IBAN" || text[h[0].start:h[0].end] != first || text[h[1].start:h[1].end] != second || bytes.Count(out, []byte("[REDACTED]")) != 2 {
			t.Errorf("wrong IBAN boundaries: %s %v", out, h)
		}
	}
}

func TestPrivacyRegionalFields(t *testing.T) {
	e := engineFor(t, policy())
	for key, value := range map[string]string{
		"phone_number":       "0123456789",
		"ssn":                "000000-0000",
		"iban":               "NL91 ABNA 0417 1643 01",
		"credit_card_number": "4111 1111 1111 1112",
	} {
		for _, field := range []string{value, " \t" + value + "\n"} {
			raw, _ := json.Marshal(map[string]string{key: field, "note": value})
			p := e.Match(1, "m")
			personalRequestUnchanged(t, p, raw)
			out := personalProjection(t, p, string(raw))
			if bytes.Contains(out, []byte(value)) || bytes.Count(out, []byte("[REDACTED]")) != 2 {
				t.Errorf("%s: unprotected field or duplicate %s", key, out)
			}
		}
	}
	for key, value := range map[string]string{"phone_number": "2025550142", "credit_card_number": "4111 1111 1111 1111"} {
		raw, _ := json.Marshal(map[string]string{key: value, "note": value})
		p := e.Match(1, "m")
		out := inspect(t, p, string(raw))
		if bytes.Contains(out, []byte(value)) || p.Masked != 2 || len(p.active) != 1 {
			t.Errorf("%s: unprotected parsed field or duplicate %s", key, out)
		}
	}
	if _, err := e.Match(1, "m").Inspect(t.Context(), []byte(`{"phone":2025550142}`)); err != Opaque {
		t.Errorf("cannot tag a number as a string: %v", err)
	}
}

func TestPrivacyShortReferencesBeforeIBAN(t *testing.T) {
	const account = "NL91 ABNA 0417 1643 00"
	refs := strings.Repeat("AB12, ", 4100)
	raw, _ := json.Marshal(map[string]string{"content": refs + account})
	p := engineFor(t, policy()).Match(1, "m")
	out := personalProjection(t, p, string(raw))
	if !bytes.Contains(out, []byte(refs+"[REDACTED]")) || bytes.Contains(out, []byte(account)) || bytes.Count(out, []byte("[REDACTED]")) != 1 {
		t.Fatal("short references must not consume the IBAN match budget")
	}
}

func TestPrivacyLabelBoundaries(t *testing.T) {
	e := engineFor(t, policy())
	for _, tc := range []struct{ kind, prefix, value, suffix string }{
		{"PHONE", "Telefonnummer: ", "0301234567", "."},
		{"PHONE", "call us on ", "0207 123 4567", ","},
		{"PHONE", "call ", "020 1234 5678", " today"},
		{"PHONE", "phone at ", "0800-555-0123", " today"},
		{"PHONE", "Emergency contact: ", "0800 1234 567", "."},
		{"IBAN", "IBAN : ", "FR00 1234 5678 9012 0123 4567 890", "."},
		{"PHONE", "Telefoonnummer: ", "0800-123 45", "."},
		{"PHONE", "Teléfono: ", "91-123 45 67", "."},
		{"PHONE", "llamándonos al ", "55-1234-5678", "."},
		{"PHONE", "Téléphone: ", "+33-1-23456789", "."},
		{"PHONE", "Téléphone: ", "(123) 4567890", "."},
		{"PHONE", "Tél: ", "[+33] 1 23 45 67 89", "."},
		{"PHONE", "Tel: ", "+34 91 2345678", "."},
		{"PHONE", "<contact details=\"", "0123456789", "\"/>"},
		{"PASSPORT", "**Passport Number:** ", "A00000000", "."},
		{"PASSPORT", "passport number, ", "A00000000", ", was checked"},
		{"PASSPORT", "Reisdocumentnummer: ", "123456789", "."},
		{"PASSPORT", "passport_number|123=", "123456789", "|"},
		{"CARD", "Creditcardnummer: ", "1234 5678 9012 345", "."},
		{"CARD", "Kaartnummer: ", "1234 5678 9012 345", "."},
		{"CARD", "Carte de crédit : ", "1234 5678 9012 345", ","},
		{"CARD", "Account Number: ", "1234-5678-9012-3456", "."},
		{"CARD", "credit card numbers (e.g. ", "1234 5678 9012 345", ")"},
		{"CARD", "credit card number, ", "1234 5678 9012 345", ","},
		{"CARD", "Credit Card (", "1234 5678 9012 345", ")"},
		{"CARD", "N. Carta: ", "1234 5678 9012 3456", "."},
		{"SECRET", "<npo:Password>", "a!9X with spaces", "</npo:Password>"},
		{"SECRET", "Use password ", "A67+xxC@123", " here"},
		{"SECRET", "Your password is currently ", "D3mo+123abc", ". Reset"},
		{"SECRET", "password (", "Test1234@_!", ")"},
		{"SECRET", "password ", "D3mo!" + strings.Repeat("x", 150), " here"},
		{"API_KEY", "Your new API key is: ", "demoAaBbCc00112233", " "},
		{"API_KEY", "API key for integration: ", "demoAaBbCc00112233", " "},
		{"API_KEY", "(API Key: ", "demoAaBbCc00112233", ")"},
		{"API_KEY", "", "sk-adjusted", "."},
		{"API_KEY", "密钥为", "sk-abcdefgh", "。"},
		{"API_KEY", "prefix", "sk-abc12345", " "},
		{"API_KEY", "prefix", "sk-abcdefgh", " "},
		{"API_KEY", "prefix", "sk-abcDEfgh", " "},
		{"API_KEY", "prefix", "sk-abcdefghijklmnopqrst", " "},
		{"API_KEY", "API Key: ", "risk-adjusted", " "},
		{"EMAIL", "Email: **", "alice+info@example.org", "**"},
		{"EMAIL", "Contact '", "alice@example.org", "'"},
		{"EMAIL", "Registrant[1].email=", "bob@example.org", " "},
		{"EMAIL", "COM+EM+", "me@example.org", "'"},
		{"EMAIL", "8=FIX.4.4|123=", "user@example.org", "|9=other"},
		{"EMAIL", "contact ", "o'hara=team+box@example.org", "."},
	} {
		t.Run(tc.kind+"/"+tc.prefix, func(t *testing.T) {
			checkPersonalSpan(t, e.Match(1, "m"), tc.kind, tc.prefix, tc.value, tc.suffix)
		})
	}
	for _, text := range []string{
		"account number 1234567890123456", "Ref: 1234-5678-9012-3456",
		"Your password is required", "Password (optional)", "password expires2026",
		"Use password manager-v2", "Passport Number: required", "Telephone: 2026-12-12",
		"Call 2026-10-15 09:30", "IBAN: DE00 ABCD 1234 1234", "Invoice 55-1234-5678",
		"Risk-Adjusted Returns", "risk-management report", "disk-encryption status",
	} {
		raw, _ := json.Marshal(map[string]string{"content": text})
		if out := personalProjection(t, e.Match(1, "m"), string(raw)); !bytes.Equal(out, raw) {
			t.Errorf("false positive: %s", out)
		}
	}
}

func TestPrivacyPrefixAlignment(t *testing.T) {
	e := engineFor(t, policy())
	for _, tc := range []struct{ label, value string }{
		{"bEaReR ", "demo-token-1234"}, {"", "xprv" + strings.Repeat("a", 107)},
		{"pAsScOdE: ", "Ab1234!"}, {"AcCeSs CoDe ", "Xe3456"},
		{"Paſſport: ", "E00000001"}, {"pAsS.GB|002=", "123456789"},
		{"API Key ", "demo123456789abc"}, {"Passport: ", "E00000001"},
		{"pAsSwOrD ", "aB123x!)"}, {"mot de pAsSe ", "aB123x!)"},
		{"cLaVe de acceso: ", "sample"}, {"pAsCoDe: ", "sample"}, {"paſcode: ", "sample"},
		{"WaChTwOoRd ", "aB123x!)"}, {"ConTrAseña ", "aB123x!)"},
		{"paſſword ", "aB123x!)"}, {"cvv is ", "aB123x!)"},
		{"cVc è ", "aB123x!)"}, {"CVV2: ", "012"},
		{"rEiSdOcUmEnTnUmMeR: ", "E00000001"}, {"PaSaPoRtE: ", "E00000001"},
		{"pAsPoOrT: ", "E00000001"}, {"", "nsec1" + strings.Repeat("a", 60)},
		{"", "suiprivkey1" + strings.Repeat("a", 60)}, {"", "ed25519:" + strings.Repeat("a", 60)},
		{"5skip ", "5" + strings.Repeat("a", 50)}, {"Lskip ", "K" + strings.Repeat("b", 51)},
		{"", "L" + strings.Repeat("c", 50)},
		{"Card number: ", "4 1 1 1 1 1 1 1 1 1 1 1 1 1 1 1"},
		{"Card number: ", "4-1-1-1-1-1-1-1-1-1-1-1-1-1-1-1"},
		{"SSN: ", "AB 12 34 56 C"},
	} {
		for i := 0; i < 16; i++ {
			plain := strings.Repeat(" ", i) + tc.label + tc.value
			raw, _ := json.Marshal(map[string]string{"content": plain})
			p := e.Match(1, "m")
			out := personalProjection(t, p, string(raw))
			h := personalDisplayHits(t, p, plain, "content")
			if len(h) != 1 || plain[h[0].start:h[0].end] != tc.value || bytes.Contains(out, []byte(tc.value)) {
				t.Fatalf("prefix=%s offset=%d missed", tc.label, i)
			}
		}
	}
}

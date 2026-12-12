package privacy

import (
	"bytes"
	"encoding/json"
	"testing"

	"github.com/tidwall/gjson"
)

func TestPrivacyExplicitFinancialFields(t *testing.T) {
	e := engineFor(t, policy())
	for _, tc := range []struct{ kind, before, value, after string }{
		{"IBAN", "**IBAN:** ", "DE00 1234 5678 9012 3456 7890", " EUR"},
		{"IBAN", "iban: ", "NL00 TEST 1234 5678 9012 34", "."},
		{"IBAN", "IBAN : ", "FR00 1234 5678 9012 3456 7890 12", ";"},
		{"IBAN", "IBAN del Prestatore: ", "IT00A12345678901234", ","},
		{"IBAN", "IBAN Controparte: ", "IT00A1234567890123456789012", "."},
		{"IBAN", "IBAN: ", "DE00 1234 5678 9012 34567", " paid"},
		{"IBAN", "IBAN: ", "NL91 ABNA 0417 1643 00", " 2026"},
		{"CARD", "Naam,Kredietkaartnummer\nLee,", "1234-5678-9012-345", "\n"},
		{"CARD", "id;numéro de carte de crédit\n1;\"", "1234 5678 9012 345", "\""},
		{"CARD", "id,Kreditkartennummer\n1,", "123456789012", ","},
		{"CARD", "id,credit_card_number\n1,", "4111111111111111", ","},
		{"SSN", "nombre,nss\nTest,", "123456789012345", "\n"},
		{"SSN", "SSN (Numéro d'assurance sociale): ", "ABCDEF12A34B567C", "."},
		{"SSN", "\"Numero di previdenza sociale\" indica ", "123456-7890", ";"},
		{"SSN", "NIF/CIF número ", "ABCDEF12A34B567C", ","},
		{"PASSPORT", "Passport number associated with the order is ", "A12345678", "."},
		{"PASSPORT", "Paſſport: ", "A12345678", "."},
		{"PASSPORT", "001=PASS.GB|002=", "123456789", "|003=X"},
		{"SECRET", "passcode: ", "Abc123!rest", " "},
		{"SECRET", "access code is '", "a long pass + X", "'"},
		{"SECRET", "Passcode: ", "T3stXYZ", "."},
		{"CARD", "id,card_number\n1,  ", "1234-5678-9012-345", "  "},
		{"PASSPORT", "id,passport\n1,\" ", "A1BCDE", " \""},
		{"SECRET", "Your exclusive access code is: ", "A12345678", "."},
		{"SECRET", "use of the passcode \"", "123456789", "\"."},
	} {
		p := e.Match(1, "m")
		raw, _ := json.Marshal(map[string]string{"content": tc.before + tc.value + tc.after})
		got := inspect(t, p, string(raw))
		tag := p.known[tc.value]
		if tag == "" || p.values[tag].Kind != tc.kind || p.Counts[tc.kind] != 1 || gjson.GetBytes(got, "content").Str != tc.before+tag+tc.after {
			t.Errorf("%s %q: %s %v", tc.kind, tc.before, got, p.Counts)
		}
	}
	for _, text := range []string{
		"order DE00 1234 5678 9012 3456 7890", "IBAN: XX00 1234 5678 9012 3456 7890",
		"IBAN: DE00 123", "IBAN: NL00 TEST 123", "IBAN: DE00 ABCD 1234 1234",
		"id,card_number\n1,2026-12-12", "name,account_number\nLee,123456789012",
		"name,nss\nLee,2026-12-12", "Policy number: A12345678", "Passcode is required", "your access code is invalid",
		"PASS.GB|ref=123456789", "PASS.GB|002=required",
	} {
		raw, _ := json.Marshal(map[string]string{"content": text})
		if got := inspect(t, e.Match(1, "m"), string(raw)); !bytes.Equal(got, raw) {
			t.Errorf("spurious match: %s", got)
		}
	}
}

func TestPrivacyStructuredPassport(t *testing.T) {
	cfg := policy()
	cfg.Actions = map[string]Action{"PASSPORT": {Action: "block"}}
	e := engineFor(t, cfg)
	for _, raw := range []string{`{"passport_number":" A1BCDE "}`, `{"passportNumber":"E00000000"}`, `{"passport":"123456789"}`} {
		if _, err := e.Match(1, "m").Inspect(t.Context(), []byte(raw)); err != Blocked {
			t.Errorf("passport not blocked: %v", err)
		}
	}
}

func TestPrivacyRecordBoundaries(t *testing.T) {
	e := engineFor(t, policy())
	for _, tc := range []struct{ kind, before, value, after string }{
		{"PASSPORT", "<xbrli:name>Passport Number</xbrli:name>\n <xbrli:value>", "123456789", "</xbrli:value>"},
		{"PASSPORT", "<name>Passport</name><value>", "A12345678", "</value>"},
		{"PASSPORT", "Paspoortnummer: vul het formulier in. Voorbeeld: ", "A12345678", "."},
		{"ID", "Persoonlijke identificatienummer: ", "123456789", "\n"},
		{"SSN", "Persönliche Identifikationsnummer der übertragenden Partei: ", "AB 123456 C", "\n"},
		{"SSN", "Social Security Number: ", "** * * * - ** - ** 1234", " (partial)"},
		{"SSN", "SSN: ", "*** - ** - 1234", "."},
		{"API_KEY", "<n:name>API Key</n:name><n:value>", "AB12CD34", "</n:value>"},
		{"SECRET", "<name>password</name>\n<value>", "ab 123 !", "</value>"},
		{"API_KEY", "{12:API_KEY}", "AB12CD34", "{13:STATUS}ok"},
		{"CARD", "Numero di carta di credito utilizzato per l’acquisto: ", "1234 5678 9012 345", "\n"},
		{"CARD", "El número de su tarjeta de crédito utilizada para la compra es ", "1234 5678 9012 345", "."},
		{"CARD", "CreditCardNumber=", "1234-5678-9012-", ";Qty=2"},
		{"CARD", "Account Type: Credit Card\nAccount Number: ", "123456789", "\n"},
		{"CARD", "Name,Street,City,Card Number\nLee,Main,", "1234-5678-9012-345", "\n"},
		{"PHONE", "{12:PHONE}", "012-345-6789", "\n"},
		{"PHONE", ":86:/TELEPHONENUMBER", "0123456789", "\n"},
		{"PHONE", "Sie können uns unter ", "01234567890", " kontaktieren."},
		{"PHONE", "Il numero del nostro servizio clienti è ", "123456789012345", "."},
		{"PHONE", "Per informazioni, contattare ", "+39123 456 789", "."},
		{"PHONE", "Address\n", "(01234) 56789", "\n"},
		{"PHONE", "|", "(0123) 4567890", "|"},
		{"PHONE", "Address\n", "012-34 56 78", "\n"},
		{"PHONE", "Address\n", "01-234 56 78", "\n"},
		{"IBAN", "Ihre IBAN für die Zahlung von Prämien lautet: ", "IT00A12345678901234567890123456", "\n"},
		{"IBAN", ":86:/IBAN", "IT00A1234567890123456789012", "\n"},
		{"IBAN", ":71A:IBAN", "12345678901234567890", ",foo"},
		{"IBAN", "\n:25:1234567890 ", "NL00TEST1234567890", "\n"},
		{"EMAIL", "Email: ", "alex@intranet", "."},
	} {
		raw, _ := json.Marshal(map[string]string{"content": tc.before + tc.value + tc.after})
		p := e.Match(1, "m")
		got := inspect(t, p, string(raw))
		tag := p.known[tc.value]
		if tag == "" || p.values[tag].Kind != tc.kind || p.Counts[tc.kind] != 1 || gjson.GetBytes(got, "content").Str != tc.before+tag+tc.after {
			t.Errorf("bad %s boundary %q: %s %v", tc.kind, tc.before, got, p.Counts)
		}
	}
	for _, text := range []string{
		"<name>Passport Number</name><note>missing</note><value>A12345678</value>",
		"<name>API Key status</name><value>AB12CD34</value>",
		"<name>order</name><value>123456789</value>", "{12:ORDER}AB12CD34",
		"RAPIDS/AB12CD34", ":59A:AB12CD34", "Transaction reference: AB12CD34",
		"Persoonlijke bestelling: 123456789", "SSN: ** items ** 1234",
		"Reference: 1234-5678-9012-;Qty=2", "Account Type: Debit\nAccount Number: 123456789",
		"Name,City,Card Number\nLee,123456789012345", "name,ref\nLee,1234-5678-9012-345",
		"Order (01234) 56789 now", "Task 01-234 56 78", "{12:REFERENCE}012-345-6789",
		"Order: IT00A12345678901234567890123456", "IBAN: DE00 0", "build alex@intranet.",
		"Paspoortnummer: onbekend.\nVoorbeeld: A12345678",
	} {
		raw, _ := json.Marshal(map[string]string{"content": text})
		if got := inspect(t, e.Match(1, "m"), string(raw)); !bytes.Equal(got, raw) {
			t.Errorf("unexpected mask %s", got)
		}
	}
}

func TestPrivacyRecordIsolation(t *testing.T) {
	cfg := policy()
	cfg.Actions = map[string]Action{"API_KEY": {Action: "block"}}
	e := engineFor(t, cfg)
	for _, text := range []string{"<name>API_KEY</name><value>AB12CD34</value>", "{01:API_KEY}AB12CD34"} {
		raw, _ := json.Marshal(map[string]string{"content": text})
		if _, err := e.Match(1, "m").Inspect(t.Context(), raw); err != Blocked {
			t.Errorf("key not blocked: %v", err)
		}
	}
	p := e.Match(1, "m")
	got := inspect(t, p, `{"content":"(01234) 56789\n(01234) 98765\n012-34 56 78|01-234 56 78"}`)
	if p.Counts["PHONE"] != 4 || gjson.GetBytes(got, "content").Str != p.known["(01234) 56789"]+"\n"+p.known["(01234) 98765"]+"\n"+p.known["012-34 56 78"]+"|"+p.known["01-234 56 78"] {
		t.Errorf("missed adjacent phone: %s", got)
	}
	p = e.Match(1, "m")
	got = inspect(t, p, `{"content":"Paspoortnummer: A12345678. Voorbeeld: B12345678"}`)
	if p.Counts["PASSPORT"] != 2 {
		t.Errorf("example swallowed original: %s", got)
	}
}

func TestPrivacyValidatedFinancialIdentifiers(t *testing.T) {
	e := engineFor(t, policy())
	for _, tc := range []struct{ kind, before, value, after string }{
		{"IBAN", ":25:1234567890", "NL91ABNA0417164300", "\n:62F:EUR"},
		{"IBAN", "MT123\r\n:23B:", "GB82WEST12345698765432", "DEUTDEFFXXX\r\n"},
		{"IBAN", ":25:", "NL91ABNA0417164300", "\n"},
		{"SSN", "Customer: ", "RSSMRA80A01H501U", "."},
		{"SSN", "Codice fiscale: ", "RSSMRA80A01H501U", "."},
		{"SSN", "id,codice fiscale\n1,", "RSSMRA80A01H501U", "\n"},
		{"SSN", "id,codice fiscale\n1,", "RSSMRA80A01H501Z", "\n"},
		{"SSN", "<partyIdentification>", "abcdef00b69x111y", "</partyIdentification>"},
	} {
		p := e.Match(1, "m")
		raw, _ := json.Marshal(map[string]string{"content": tc.before + tc.value + tc.after})
		out := inspect(t, p, string(raw))
		tag := p.known[tc.value]
		if tag == "" || p.values[tag].Kind != tc.kind || p.Counts[tc.kind] != 1 || gjson.GetBytes(out, "content").Str != tc.before+tag+tc.after {
			t.Errorf("wrong %s match %q: %s %v", tc.kind, tc.before, out, p.Counts)
		}
	}
	for _, text := range []string{
		":25:1234567890NL91ABNA0417164301", ":23B:GB82WEST12345698765433DEUTDEFFXXX",
		"reference1234567890NL91ABNA0417164300", "id=GB82WEST12345698765432OTHER",
		"RSSMRA80A01H501Z", "xRSSMRA80A01H501U", "RSSMRA80A01H501Ux",
		"ABCDEF01B69X111Z", "ABCDEF00B71X111E", "ABCDEF80A40X111V", "ABCDEF80Z15X111A",
	} {
		raw, _ := json.Marshal(map[string]string{"content": text})
		if got := inspect(t, e.Match(1, "m"), string(raw)); !bytes.Equal(got, raw) {
			t.Errorf("invalid match %s", got)
		}
	}
}

func TestPrivacyAdjacentEmptyColumn(t *testing.T) {
	raw := `{"content":"Name,Reference,Card Number\nLee,1234-5678-9012-345,"}`
	if got := inspect(t, engineFor(t, policy()).Match(1, "m"), raw); string(got) != raw {
		t.Errorf("empty card column: %s", got)
	}
}

func TestPrivacyBareIBANRegion(t *testing.T) {
	e := engineFor(t, policy())
	for _, tc := range []struct {
		prefix, value string
		match         bool
	}{
		{"digest=", "ff10d18a6ffffc5f8c857fb1fe0a6219", false},
		{"ref=", "FF961100110011001100", false},
		{"IBAN: ", "FF961100110011001100", true},
		{"iban", "FF961100110011001100", true},
		{"ref=", "xk161100110011001100", true},
		{"ref=", "nl91abna0417164300", true},
	} {
		p := e.Match(1, "m")
		inspect(t, p, string(contextPayload(t, tc.prefix+tc.value)))
		if (p.Counts["IBAN"] == 1) != tc.match {
			t.Errorf("%q %q: %v", tc.prefix, tc.value, p.Counts)
		}
	}
}

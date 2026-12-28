package privacy

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
)

func TestPrivacyKnownValueAfterDecoys(t *testing.T) {
	const v = "not-an-email@internal"
	// Earlier unlabelled occurrences must use the same mapping even after
	// many near matches.
	e := engineFor(t, policy())
	for _, n := range []int{0, 1, 16, 128} {
		prefix := strings.Repeat("not-an-email@internaZ ", n) + strings.Repeat("u", 2000)
		prose := contextPayload(t, prefix+v+v+" password="+v)
		p := e.Match(1, "m")
		checkCredentialRequestUnchanged(t, p, prose)
		raw, _ := json.Marshal(map[string]string{"model": "m", "content": prefix + v + v, "password": v})
		p = e.Match(1, "m")
		out := inspect(t, p, string(raw))
		if p.Masked != 3 || len(p.active) != 1 || bytes.Contains(out, []byte(v)) || !bytes.Contains(out, []byte(prefix)) {
			t.Errorf("decoys=%d: masked=%d active=%d", n, p.Masked, len(p.active))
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
			checkCredentialRequestUnchanged(t, p, raw)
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
	for _, raw := range []string{`{"phone":2025550142}`, `{"cvv":123}`} {
		if _, err := e.Match(1, "m").Inspect(t.Context(), []byte(raw)); err != Opaque {
			t.Errorf("numeric field %s: %v", raw, err)
		}
	}
}

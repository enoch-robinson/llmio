package privacy

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"
	"testing"

	"github.com/tidwall/gjson"
)

func TestHexCredentialFields(t *testing.T) {
	const v = "C9B06187a03d7E52713de830A5cc1Bb4"
	cfg := policy()
	cfg.HexCredentialFields = []string{"ticket", "Client-id"}
	e := engineFor(t, cfg)
	cfg.HexCredentialFields[0] = "checksum"
	for _, tc := range []struct {
		prefix, suffix string
		sensitive      bool
	}{
		{"ticket=", "&next=ok", true},
		{"GET /path?TICKET=", "#section", true},
		{`trace|client-ID="`, `" state=ok`, true},
		{`event {"ticket" : "`, `", "size":2}`, true},
		{"[app ticket='", "']", true},
		{"cache.ticket=", "", false},
		{"not-ticket=", "", false},
		{"other_ticket=", "", false},
		{"?other=ticket=", "", false},
		{`"not ticket":"`, `"`, false},
		{"checksum=", "", false},
		{"ticket=", "a", false},
		{"ticket=", "/extra", false},
		{"ticket=", ".txt", false},
		{"ticket=", "-backup", false},
	} {
		for _, pad := range []int{0, 4097} {
			prefix := strings.Repeat(" ", pad) + tc.prefix
			p := e.Match(1, "m")
			raw := contextPayload(t, prefix+v+tc.suffix)
			out := inspect(t, p, string(raw))
			if !tc.sensitive {
				if !bytes.Equal(out, raw) {
					t.Errorf("false positive %q…%q", tc.prefix, tc.suffix)
				}
				continue
			}
			if tag := p.known[v]; tag == "" || p.Counts["SECRET"] != 1 || gjson.GetBytes(out, "content").Str != prefix+tag+tc.suffix {
				t.Errorf("wrong span %q…%q pad=%d: %v", tc.prefix, tc.suffix, pad, p.Counts)
			}
		}
	}
	for _, short := range []string{strings.Repeat("ab01", 8), strings.Repeat("0123456789", 3) + "12", v[:31], v[:31] + "z"} {
		raw := `{"ticket":"` + short + `"}`
		if string(inspect(t, e.Match(1, "m"), raw)) != raw {
			t.Error("masked a counter, sentinel or invalid hex")
		}
	}
	raw := `{"nested":{"TiCkEt":"` + v + `"}}`
	p := e.Match(1, "m")
	if out := inspect(t, p, raw); p.known[v] == "" || gjson.GetBytes(out, "nested.TiCkEt").Str != p.known[v] {
		t.Error("missed JSON field")
	}
	if string(inspect(t, engineFor(t, policy()).Match(1, "m"), raw)) != raw {
		t.Error("rule not opt-in")
	}
}

func TestHexCredentialScope(t *testing.T) {
	cfg := policy()
	cfg.Name = "scoped"
	cfg.Secrets = false
	cfg.HexCredentialFields = []string{"ticket"}
	cfg.Bind = Binding{Keys: []uint{2}, Models: []string{"support"}}
	cfg.Actions = map[string]Action{"SECRET": {Action: "block"}}
	other := policy()
	other.HexCredentialFields = []string{"ticket"}
	other.Allow = map[string][]string{"SECRET": {logHex}}
	e := engineFor(t, other, cfg)
	raw := contextPayload(t, "ticket="+logHex)
	for _, tc := range []struct {
		key   uint
		model string
		block bool
	}{{1, "support", false}, {2, "sales", false}, {2, "support", true}} {
		p := e.Match(tc.key, tc.model)
		if tc.block {
			if _, err := p.Prepare(t.Context(), raw); err != Blocked {
				t.Errorf("other policy bypassed block: %v", err)
			}
		} else if !bytes.Equal(raw, inspect(t, p, string(raw))) {
			t.Error("unrelated user or model affected")
		}
	}
}

func TestHexCredentialConfig(t *testing.T) {
	many := make([]string, 33)
	for i := range many {
		many[i] = fmt.Sprintf("f%d", i)
	}
	for _, fields := range [][]string{many, {""}, {"*"}, {"foo.bar"}, {"x", "X"}, {strings.Repeat("a", 49)}, {"a b"}, {"ſig"}} {
		cfg := policy()
		cfg.HexCredentialFields = fields
		if _, err := Compile(Config{Policies: []Policy{cfg}, RetentionDays: 1}, 1); err == nil {
			t.Errorf("accepted invalid field list: %q", fields)
		}
	}
}

// Test independently generated credentials against digests of exactly the
// same shape. The last group is a negative control for a mis-scoped policy:
// non-secret digests placed in the credential field are indistinguishable.
func TestHexCredentialControls(t *testing.T) {
	cfg := policy()
	cfg.HexCredentialFields = []string{"handoff"}
	e := engineFor(t, cfg)
	const count = 256
	var tp, fp, ambiguous int
	for i := range count {
		for group := range 3 {
			sum := sha256.Sum256(fmt.Appendf(nil, "context-check/%d/%d", group, i))
			value := hex.EncodeToString(sum[:16])
			name := "handoff"
			if group == 1 {
				name = "digest"
			}
			text := []string{
				"event|" + name + "=" + value + " state=ok",
				"GET /relay?" + name + "=" + value + "&page=3 HTTP/1.1",
				`log {"` + name + `":"` + value + `"}`,
				"[relay " + name + `="` + value + `"]`,
			}[i%4]
			p := e.Match(1, "m")
			out := inspect(t, p, string(contextPayload(t, text)))
			if bytes.Contains(out, []byte(value)) {
				continue
			}
			if p.known[value] == "" || group == 0 && p.Counts["SECRET"] != 1 {
				t.Fatal("inexact masking", i, group)
			}
			switch group {
			case 0:
				tp++
			case 1:
				fp++
			case 2:
				ambiguous++
			}
		}
	}
	t.Logf("separate fields: TP=%d FP=%d FN=%d TN=%d; mixed-use field: FP=%d/%d", tp, fp, count-tp, count-fp, ambiguous, count)
	if tp != count || fp != 0 {
		t.Fail()
	}
}

func TestHexCredentialNumericOverlap(t *testing.T) {
	cfg := policy()
	cfg.HexCredentialFields = []string{"ticket"}
	filler := strings.Repeat("transfer event ", 320)
	e := engineFor(t, cfg)
	for _, tc := range []struct{ kind, before, value, after string }{
		{"PHONE", "ticket=", "13800138000", "aabbccddeeffabcdaffac"},
		{"SSN", "SSN: ", "AB123456C", ""},
		{"CARD", "card=", "4111111111111111", ""},
		{"IBAN", "ref=", "GB82WEST12345698765432", ""},
		{"IBAN", "IBAN=", "ff10d18a6ffffc5f8c857fb1fe0a6219", ""},
		{"BIRTHDAY", "birthday=", "1999-02-20", ""},
	} {
		text := filler + "ticket=47ae82e609cadb03511f9caa62cdf541 " + tc.before + tc.value + tc.after
		p := e.Match(1, "m")
		out := inspect(t, p, string(contextPayload(t, text)))
		if p.Counts[tc.kind] == 0 || bytes.Contains(out, []byte(tc.value)) {
			t.Errorf("missed %s: %v", tc.kind, p.Counts)
		}
	}
}

package privacy

import (
	"strings"
	"testing"
)

func BenchmarkParsedPersonalProse(b *testing.B) {
	text := strings.Repeat("The team reviewed the report and shared a short summary. Next steps: prepare the release notes and update the documentation. ", 512)
	b.SetBytes(int64(len(text)))
	b.ReportAllocs()
	for b.Loop() {
		parsePersonal(text, "", true, true, func(kind, rule string, a, end int) {
			b.Fatalf("unexpected %s/%s [%d:%d]", kind, rule, a, end)
		})
	}
}

func TestParsedPersonalSparseBoundaries(t *testing.T) {
	prefix := strings.Repeat("ordinary prose ", 4096)
	text := prefix + "bad=abc@example.org\u2003a@example.org，::\u00a011010519491231002x、https://example.org/?q=a%40example.org"
	want := []string{"a@example.org", "::", "11010519491231002x", "a%40example.org"}
	last := len(prefix)
	parsePersonal(text, "", true, true, func(kind, rule string, a, b int) {
		if len(want) == 0 || a < last || text[a:b] != want[0] {
			t.Fatalf("unexpected %s/%s [%d:%d]", kind, rule, a, b)
		}
		last = b
		want = want[1:]
	})
	if len(want) > 0 {
		t.Fatalf("missing %v", want)
	}
}

func TestParsedPersonalSpans(t *testing.T) {
	for _, tc := range []struct{ key, text, value, kind, rule string }{
		{"", "请联系：alice+tag@example.org，谢谢", "alice+tag@example.org", "EMAIL", "mailbox"},
		{"", "Send to user.name@example.org.", "user.name@example.org", "EMAIL", "mailbox"},
		{"", "查看 https://example.org/路径?x=0&to=alice%2Bops%40example.org#end", "alice%2Bops%40example.org", "EMAIL", "mailbox"},
		{"", "https://example.org/?" + strings.Repeat("a", 260) + "=alice@example.org", "alice@example.org", "EMAIL", "mailbox"},
		{"", "测试 192.0.2.1,", "192.0.2.1", "INFRA", "ip_address"},
		{"", "host 2001:db8::1", "2001:db8::1", "INFRA", "ip_address"},
		{"", "::ffff:192.0.2.2", "::ffff:192.0.2.2", "INFRA", "ip_address"},
		{"card_number", "4111 1111 1111 1111", "4111 1111 1111 1111", "CARD", "card_field"},
		{"creditCardNumber", "378282246310005", "378282246310005", "CARD", "card_field"},
		{"phone", "+12025550142", "+12025550142", "PHONE", "phone_field"},
		{"手机号", "13800138000", "13800138000", "PHONE", "phone_field"},
		{"id_card", "11010519491231002X", "11010519491231002X", "ID", "identity_field"},
		{"content", "身份证号：11010519491231002X", "11010519491231002X", "ID", "identity_field"},
		{"", "a 110105194912310038.", "110105194912310038", "ID", "identity_field"},
	} {
		for _, enabled := range []bool{true, false} {
			n := 0
			infra := enabled == (tc.kind == "INFRA")
			parsePersonal(tc.text, tc.key, !infra, infra, func(kind, rule string, a, b int) {
				n++
				if kind != tc.kind || rule != tc.rule || a != strings.Index(tc.text, tc.value) || b != a+len(tc.value) {
					t.Errorf("%q: %s/%s [%d:%d]", tc.text, kind, rule, a, b)
				}
			})
			if enabled && n != 1 || !enabled && n != 0 {
				t.Errorf("%q enabled=%v: %d hits", tc.text, enabled, n)
			}
		}
	}
}

func TestParsedPersonalRejects(t *testing.T) {
	for _, tc := range []struct{ key, text string }{
		{"", "https://user@example.org /tmp/u@example.org email=b@example.org"},
		{"", `f("x@example.org") x@y.invalid/path x@v1.2.3 user@localhost`},
		{"", "https://192.0.2.1/ 192.0.2.300 x192.0.2.1 192.0.2.1:80"},
		{"", "card_number: 4111111111111111"},
		{"", `{"card_number":"4111111111111111"}`},
		{"pid", "4111111111111111"}, {"old_card_number", "4111111111111111"},
		{"card", "0000000000000"}, {"card", "4111111111111112"},
		{"card", "4111-1111 1111-1111"}, {"card", "4111111111111111x"},
		{"", "13800138000 4111111111111111 1700000000000"},
		{"phone", "1700000000000"}, {"phone", "12345678901"},
		{"", "a11010519491231002X 11010519491231002Xb"}, {"id_card", "110105194912310021"},
		{"id_card", "110105-19491231-002X"},
		// Valid checksums, invalid province, sequence or date.
		{"", "990105194912310023 110105194912310003 110105194902310026"},
		{"", "/search?to=a@example.org https:///path?to=a@example.org"},
		{"", "https://example.org/a@example.org?x=prefix%20a@example.org#to=b@example.org"},
		{"", "https://example.org/?x=%zz&to=a@example.org"},
	} {
		parsePersonal(tc.text, tc.key, true, true, func(kind, rule string, a, b int) {
			t.Errorf("%q %q: unexpected %s/%s [%d:%d]", tc.key, tc.text, kind, rule, a, b)
		})
	}
}

func TestParsedPersonalURLRepeatedValues(t *testing.T) {
	const text = "前 https://example.org/a@example.org?a=0&a=a@example.org&%61=a@example.org#b@example.org 后"
	start := strings.Index(text, "?a=0&a=") + len("?a=0&a=")
	want := []int{start, start + len("a@example.org&%61=")}
	parsePersonal(text, "", true, false, func(kind, rule string, a, b int) {
		if len(want) == 0 || a != want[0] || text[a:b] != "a@example.org" || kind != "EMAIL" || rule != "mailbox" {
			t.Fatalf("unexpected %s/%s [%d:%d]", kind, rule, a, b)
		}
		want = want[1:]
	})
	if len(want) != 0 {
		t.Fatalf("missing offsets %v", want)
	}
}

func TestParsedPersonalToolIdentity(t *testing.T) {
	p := engineFor(t, policy()).Match(1, "m")
	out := inspect(t, p, `{"messages":[{"role":"tool","tool_call_id":"read_record","content":"身份证号：11010519491231002X"}]}`)
	if strings.Contains(string(out), "11010519491231002X") || p.Counts["ID"] != 1 || p.Masked != 1 {
		t.Fatalf("tool identity not masked exactly once: %s, counts %v", out, p.Counts)
	}
}

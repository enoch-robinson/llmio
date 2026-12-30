package privacy

import (
	"strings"
	"testing"
)

func BenchmarkMailboxProse(b *testing.B) {
	text := strings.Repeat("The team reviewed the report and shared a short summary. Next steps: prepare the release notes and update the documentation. ", 512)
	b.SetBytes(int64(len(text)))
	b.ReportAllocs()
	for b.Loop() {
		parseMailboxes(text, func(kind, rule string, a, end int) {
			b.Fatalf("unexpected %s/%s [%d:%d]", kind, rule, a, end)
		})
	}
}

func TestMailboxSparseBoundaries(t *testing.T) {
	prefix := strings.Repeat("ordinary prose ", 4096)
	text := prefix + "bad=abc@example.org\u2003a@example.org，::\u00a011010519491231002x、https://example.org/?q=a%40example.org"
	want := []string{"a@example.org", "a%40example.org"}
	last := len(prefix)
	parseMailboxes(text, func(kind, rule string, a, b int) {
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

func TestMailboxSpans(t *testing.T) {
	for _, tc := range []struct{ text, value string }{
		{"请联系：alice+tag@example.org，谢谢", "alice+tag@example.org"},
		{"Send to user.name@example.org.", "user.name@example.org"},
		{"查看 https://example.org/路径?x=0&to=alice%2Bops%40example.org#end", "alice%2Bops%40example.org"},
		{"https://example.org/?" + strings.Repeat("a", 260) + "=alice@example.org", "alice@example.org"},
	} {
		n := 0
		parseMailboxes(tc.text, func(kind, rule string, a, b int) {
			n++
			if kind != "EMAIL" || rule != "mailbox" || a != strings.Index(tc.text, tc.value) || b != a+len(tc.value) {
				t.Errorf("%q: %s/%s [%d:%d]", tc.text, kind, rule, a, b)
			}
		})
		if n != 1 {
			t.Errorf("%q: %d hits", tc.text, n)
		}
	}
}

func TestMailboxRejects(t *testing.T) {
	for _, text := range []string{
		"https://user@example.org /tmp/u@example.org email=b@example.org",
		`f("x@example.org") x@y.invalid/path x@v1.2.3 user@localhost`,
		"/search?to=a@example.org https:///path?to=a@example.org",
		"https://example.org/a@example.org?x=prefix%20a@example.org#to=b@example.org",
		"https://example.org/?x=%zz&to=a@example.org",
	} {
		parseMailboxes(text, func(kind, rule string, a, b int) { t.Errorf("%q: unexpected %s/%s [%d:%d]", text, kind, rule, a, b) })
	}
}
func TestMailboxURLRepeatedValues(t *testing.T) {
	const text = "前 https://example.org/a@example.org?a=0&a=a@example.org&%61=a@example.org#b@example.org 后"
	start := strings.Index(text, "?a=0&a=") + len("?a=0&a=")
	want := []int{start, start + len("a@example.org&%61=")}
	parseMailboxes(text, func(kind, rule string, a, b int) {
		if len(want) == 0 || a != want[0] || text[a:b] != "a@example.org" || kind != "EMAIL" || rule != "mailbox" {
			t.Fatalf("unexpected %s/%s [%d:%d]", kind, rule, a, b)
		}
		want = want[1:]
	})
	if len(want) != 0 {
		t.Fatalf("missing offsets %v", want)
	}
}

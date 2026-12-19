package privacy

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestPreviewDecisions(t *testing.T) {
	sample := "姓名：张三。地址：示例路12号。邮箱：alice@example.org。项目 AlphaX RX123"
	std := Default().Policies[0]
	std.Personal = true
	std.Mode = "enforce"
	ext := policy()
	ext.Name = "extended"
	ext.Rules = []Rule{{Kind: "PROJECT", Word: "AlphaX"}, {Kind: "REFERENCE", Pattern: `RX\d+`}}
	obs := ext
	obs.Name = "monitor"
	obs.Mode = "observe"
	for _, tc := range []struct {
		policies []Policy
		masked   int
		email    string
		custom   string
	}{
		{[]Policy{std}, 1, "mask", ""},
		{[]Policy{ext}, 1, "mask", "display_only"},
		{[]Policy{obs}, 0, "observe", "display_only"},
		{[]Policy{std, obs}, 1, "mask", "display_only"},
	} {
		for _, jsonMode := range []bool{false, true} {
			p := engineFor(t, tc.policies...).Match(1, "m")
			var err error
			if jsonMode {
				_, err = p.PreviewDocument(t.Context(), contextPayload(t, sample))
			} else {
				_, err = p.Preview(t.Context(), sample)
			}
			if err != nil || p.Masked != tc.masked {
				t.Fatal(err, p.Masked)
			}
			rows := p.PreviewDecisions()
			got := map[string]string{}
			for _, row := range rows {
				got[row.Kind] = row.Action
			}
			if got["PERSON"] != "display_only" || got["ADDRESS"] != "display_only" || got["EMAIL"] != tc.email || got["PROJECT"] != tc.custom || got["REFERENCE"] != tc.custom {
				t.Fatal(rows)
			}
			b, _ := json.Marshal(rows)
			if strings.Contains(string(b), "alice") || strings.Contains(string(b), "张三") || strings.Contains(string(b), "AlphaX") || strings.Contains(string(b), "RX123") {
				t.Fatal("exposed raw value")
			}
		}
	}
}

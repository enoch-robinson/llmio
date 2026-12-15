package privacy

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestPreviewDecisions(t *testing.T) {
	sample := "姓名：张三。地址：示例路12号。邮箱：alice@example.org"
	std := Default().Policies[0]
	std.Mode = "enforce"
	ext := policy()
	ext.Name = "extended"
	obs := ext
	obs.Name = "monitor"
	obs.Mode = "observe"
	for _, tc := range []struct {
		policies      []Policy
		masked        int
		person, email string
	}{
		{[]Policy{std}, 1, "display_only", "mask"},
		{[]Policy{ext}, 3, "mask", "mask"},
		{[]Policy{obs}, 0, "observe", "observe"},
		{[]Policy{std, obs}, 1, "observe", "mask"},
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
			if got["PERSON"] != tc.person || got["ADDRESS"] != tc.person || got["EMAIL"] != tc.email {
				t.Fatal(rows)
			}
			b, _ := json.Marshal(rows)
			if strings.Contains(string(b), "alice") || strings.Contains(string(b), "张三") {
				t.Fatal("exposed raw value")
			}
		}
	}
}

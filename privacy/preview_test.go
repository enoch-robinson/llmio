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
	obs := std
	obs.Name = "monitor"
	obs.Mode = "observe"
	for _, tc := range []struct {
		policies []Policy
		masked   int
		email    string
	}{
		{[]Policy{std}, 1, "mask"},
		{[]Policy{obs}, 0, "observe"},
		{[]Policy{std, obs}, 1, "mask"},
	} {
		for _, jsonMode := range []bool{false, true} {
			p := engineFor(t, tc.policies...).Match(1, "m")
			var err error
			if jsonMode {
				err = p.PreviewDocument(t.Context(), contextPayload(t, sample))
			} else {
				err = p.Preview(t.Context(), sample)
			}
			if err != nil || p.Masked != tc.masked {
				t.Fatal(err, p.Masked)
			}
			rows := p.PreviewDecisions()
			if len(rows) != 1 || rows[0].Kind != "EMAIL" || rows[0].Action != tc.email {
				t.Fatal(rows)
			}
			b, _ := json.Marshal(rows)
			if strings.Contains(string(b), "alice") || strings.Contains(string(b), "张三") || strings.Contains(string(b), "AlphaX") || strings.Contains(string(b), "RX123") {
				t.Fatal("exposed raw value")
			}
		}
	}
}

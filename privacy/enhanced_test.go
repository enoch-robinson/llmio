package privacy

import (
	"bytes"
	"strings"
	"testing"
)

func TestAuditMultibyteOffsetsAndPolicy(t *testing.T) {
	const mail = "ａｌｉｃｅ＠ｅｘａｍｐｌｅ．ｏｒｇ"
	cfg := Default()
	cfg.Policies[0].Personal = true
	cfg.Policies[0].Mode = "enforce"
	cfg.Audit = AuditSettings{Level: "original", Days: 1}
	e := mustCompile(t, cfg, 1)
	for _, size := range []int{0, 1, 62, 63, 64, 65, 127, 128, 2048} {
		prefix := strings.Repeat("ｘ", size) + " 甲："
		raw := contextPayload(t, prefix+"alice@example.org bob@example.org")
		for range 2 {
			p := e.Match(1, "m")
			inspect(t, p, string(raw))
			if p.Counts["EMAIL"] != 2 || p.trail == nil || len(p.trail.hits) != 2 {
				t.Fatal(size, p.Counts)
			}
			originals, _ := p.TakeOriginals()
			found := false
			for i, orig := range originals {
				if orig.Match == "alice@example.org" && p.trail.hits[i].Offset == len(prefix) {
					found = true
				}
			}
			if !found {
				t.Fatal("incorrect original or offset", size)
			}
		}
	}
	rule := policy()
	const parsedMail = "alice@example.org"
	rule.FieldAllow = []FieldException{{"public", "EMAIL", "/content", parsedMail}}
	p := engineFor(t, rule).Match(1, "m")
	raw := contextPayload(t, parsedMail)
	if !bytes.Equal(inspect(t, p, string(raw)), raw) {
		t.Fatal("raw exception lost")
	}
	if out, err := p.Recheck(t.Context(), []byte(`{"system":"`+parsedMail+`"}`), "", 1, "m"); err != nil || bytes.Contains(out, []byte(parsedMail)) {
		t.Fatal("scope leaked", err)
	}
	rule = policy()
	rule.Infrastructure = true
	rule.Actions = map[string]Action{"INFRA": {Action: "block"}}
	e = engineFor(t, rule)
	for _, value := range []string{mail, "[2001:db8::8]"} {
		p := e.Match(1, "m")
		checkCredentialRequestUnchanged(t, p, contextPayload(t, value))
	}
	p = e.Match(1, "m")
	inspect(t, p, string(contextPayload(t, parsedMail)))
	if p.Counts["EMAIL"] != 1 || p.Counts["INFRA"] != 0 {
		t.Fatal(p.Counts)
	}
	if _, err := e.Match(1, "m").Inspect(t.Context(), contextPayload(t, "2001:db8::8")); err != Blocked {
		t.Fatal(err)
	}
}

package privacy

import (
	"bytes"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/tidwall/gjson"
)

func TestRegionalEvidence(t *testing.T) {
	cfg := policy()
	e := engineFor(t, cfg)
	for _, tc := range []struct{ key, label, value, kind string }{
		{"姓名", "姓名：", "张三", "PERSON"},
		{"收件人", "收件人: ", "欧阳明", "PERSON"},
		{"真實姓名", "真實姓名：", "陳小明", "PERSON"},
		{"uscc", "统一社会信用代码：", "91310115MA1ABC123Q", "USCC"},
		{"unified_social_credit_code", "USCC: ", "91110108MA0123456G", "USCC"},
		{"车牌号", "车牌号：", "粤B12345", "PLATE"},
		{"license_plate", "車牌號：", "沪AD12345", "PLATE"},
		{"plate_number", "车牌: ", "京A12345F", "PLATE"},
	} {
		for _, pad := range []string{"", strings.Repeat("普通文本 ", 300)} {
			raw := contextPayload(t, pad+tc.label+tc.value+"。")
			p := e.Match(1, "m")
			out := inspect(t, p, string(raw))
			tag := p.known[tc.value]
			if tag == "" || p.Counts[tc.kind] != 1 || gjson.GetBytes(out, "content").Str != pad+tc.label+tag+"。" {
				t.Errorf("%s: %v", tc.label, p.Counts)
				continue
			}
			if checked, err := p.Recheck(t.Context(), out, "", 1, "m"); err != nil || !bytes.Equal(checked, out) {
				t.Error(tc.label, err)
			}
		}
		p := e.Match(1, "m")
		out := inspect(t, p, `{"`+tc.key+`":"`+tc.value+`"}`)
		if p.Counts[tc.kind] != 1 || bytes.Contains(out, []byte(tc.value)) {
			t.Error(tc.key, p.Counts)
		}
	}
	for _, sample := range []string{"姓名：请输入姓名", "真实姓名: 未填写", "姓名：测试", "张三", "收件人: 项目组", "车牌: 京I12345", "车牌：粤B123456", "USCC: 91310115MA1ABC123A", "统一社会信用代码：91310115MA1ABC123QX", "姓名：这是一段说明", "USCC: 91310115MA1ABC123I"} {
		p := e.Match(1, "m")
		inspect(t, p, string(contextPayload(t, sample)))
		if len(p.Counts) != 0 {
			t.Error(sample, p.Counts)
		}
	}
}

func TestEntropyFallback(t *testing.T) {
	const token = "Xt7aQ9pMcVb3Lz0Yk2Rw8NgFj6Hs4DeZ"
	raw := contextPayload(t, "value: "+token)
	if !bytes.Equal(inspect(t, engineFor(t, policy()).Match(1, "m"), string(raw)), raw) {
		t.Fatal("opt-in")
	}
	cfg := policy()
	cfg.UnlabeledCredentials = true
	e := engineFor(t, cfg)
	p := e.Match(1, "m")
	inspect(t, p, string(raw))
	if p.Counts["API_KEY"] != 1 || p.known[token] == "" {
		t.Fatal(p.Counts)
	}
	for _, field := range []string{"request_id", "traceId", "customer-id", "sha256"} {
		raw := `{"` + field + `":"` + token + `"}`
		if string(inspect(t, e.Match(1, "m"), raw)) != raw {
			t.Error(field)
		}
	}
	for _, sample := range []string{"0123456789abcdef0123456789abcdef", "BuildConfiguration2026Version123", "ABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789abc", "1BoatSLRHtKNngkdXEeobR76b53LETtpyT", "order_id=" + token, "trace_id: " + token, "https://example.org/" + token, strings.Repeat("Ab13", 8)} {
		p = e.Match(1, "m")
		inspect(t, p, string(contextPayload(t, sample)))
		if len(p.Counts) != 0 {
			t.Error(sample, p.Counts)
		}
	}
}

func TestScoredAuditReplay(t *testing.T) {
	cfg := Default()
	cfg.Audit = AuditSettings{Level: "details", Days: 1}
	cfg.Policies[0].Mode = "enforce"
	cfg.Policies[0].UnlabeledCredentials = true
	e, err := Compile(cfg, 1)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		label, value, rule string
		score              int
		signals            []string
	}{
		{"统一社会信用代码：", "91110108MA0123456G", "cn_uscc", 6, []string{"format", "label", "checksum"}},
		{"姓名：", "张三", "cn_name", 4, []string{"format", "label"}},
		{"送到", "西湖区示例路12号", "address_context", 4, []string{"format", "delivery", "unit"}},
		{"ref: ", "Xt7aQ9pMcVb3Lz0Yk2Rw8NgFj6Hs4DeZ", "random_token", 4, []string{"format", "entropy", "variation"}},
	} {
		text := strings.Repeat("ordinary text\n", 180) + tc.label + tc.value
		raw := contextPayload(t, text)
		for i := range 2 {
			p := e.Match(1, "m")
			out := inspect(t, p, string(raw))
			audit, _ := p.AuditDetails(time.Now())
			if p.Profile.Reused != i || p.trail == nil || len(p.trail.hits) != 1 || bytes.Contains(audit, []byte(tc.value)) || bytes.Contains(out, []byte(tc.value)) {
				t.Fatal(tc.rule, p.Profile, p.Counts)
			}
			h := p.trail.hits[0]
			if h.Rule != tc.rule || h.Score != tc.score || !slices.Equal(h.Evidence, tc.signals) || h.Offset != len(text)-len(tc.value) {
				t.Errorf("wrong evidence for %s: %+v", tc.rule, h)
			}
		}
	}
}

func TestEvidencePolicyScopes(t *testing.T) {
	cfg := policy()
	cfg.Actions = map[string]Action{"PERSON": {Action: "block"}, "PLATE": {Action: "block"}, "USCC": {Action: "block"}}
	e := engineFor(t, cfg)
	for _, raw := range []string{`{"姓名":"张三"}`, `{"content":"车牌号：粤Ｂ１２３４５"}`, `{"content":"USCC=91110108MA0123456G"}`} {
		if _, err := e.Match(1, "m").Inspect(t.Context(), []byte(raw)); err != Blocked {
			t.Errorf("missing block: %v", err)
		}
	}
	cfg.Personal = false
	raw := `{"姓名":"张三","车牌":"粤B12345","uscc":"91110108MA0123456G"}`
	if string(inspect(t, engineFor(t, cfg).Match(1, "m"), raw)) != raw {
		t.Error("personal disabled")
	}
}

func TestRegionalPhoneSpans(t *testing.T) {
	e := engineFor(t, policy())
	for _, number := range []string{"+81 (0)90-1234-5678", "+82 (0)10 1234 5678", "+61 (0)412 345 678", "+886 (0)912-345-678", "+852 5123 4567", "+65 8123 4567"} {
		for _, label := range []string{"Tel: ", strings.Repeat("text ", 500) + "联系："} {
			p := e.Match(1, "m")
			out := inspect(t, p, string(contextPayload(t, label+number+"。")))
			if p.known[number] == "" || p.Counts["PHONE"] != 1 || gjson.GetBytes(out, "content").Str != label+p.known[number]+"。" {
				t.Error(number, p.Counts)
			}
		}
	}
}

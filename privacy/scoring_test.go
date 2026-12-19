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
		{"姓名", "联系人 姓名：", "李明", "PERSON"},
		{"姓名", "姓名：", "张三", "PERSON"},
		{"联系人", "联系人：", "王小明", "PERSON"},
		{"收件人", "收件人: ", "欧阳明", "PERSON"},
		{"真實姓名", "真實姓名：", "陳小明", "PERSON"},
		{"uscc", "统一社会信用代码 ", "91110108MA0123456G", "USCC"},
		{"uscc", "统一社会信用代码：", "91310115MA1ABC123Q", "USCC"},
		{"unified_social_credit_code", "USCC: ", "91110108MA0123456G", "USCC"},
		{"车牌号", "车牌号：", "粤B12345", "PLATE"},
		{"license_plate", "車牌號：", "沪AD12345", "PLATE"},
		{"plate_number", "车牌: ", "京A12345F", "PLATE"},
	} {
		for _, pad := range []string{"", strings.Repeat("普通文本 ", 300)} {
			p := e.Match(1, "m")
			checkPersonalSpan(t, p, tc.kind, pad+tc.label, tc.value, "。")
			raw := contextPayload(t, pad+tc.label+tc.value+"。")
			personalRequestUnchanged(t, p, raw)
			if checked, err := p.Recheck(t.Context(), raw, "", 1, "m"); err != nil || !bytes.Equal(checked, raw) {
				t.Error(tc.label, err)
			}
		}
		p := e.Match(1, "m")
		out := personalProjection(t, p, `{"`+tc.key+`":"`+tc.value+`"}`)
		if h := personalDisplayHits(t, p, tc.value, tc.key); len(h) != 1 || h[0].kind != tc.kind || gjson.GetBytes(out, tc.key).Str != "[REDACTED]" {
			t.Error(tc.key, h)
		}
	}
	for _, sample := range []string{"姓名：必填", "姓名：字符串", "姓名：待确认", "姓名：请填写", "收件人：客服中心", "收件人：技术支持", "姓名：请输入姓名", "真实姓名: 未填写", "姓名：测试", "张三", "收件人: 项目组", "车牌: 京I12345", "车牌：粤B123456", "USCC: 91310115MA1ABC123A", "统一社会信用代码：91310115MA1ABC123QX", "姓名：这是一段说明", "USCC: 91310115MA1ABC123I"} {
		p := e.Match(1, "m")
		if h := personalDisplayHits(t, p, sample, "content"); len(h) != 0 {
			t.Error(sample, h)
		}
	}
}

func checkPersonalKeyEvidence(t *testing.T, p *Plan, before, value, after string, exact credentialSet) {
	t.Helper()
	text := before + value + after
	s := p.displayScanner(t.Context())
	if err := s.displayRules(text, "content"); err != nil {
		t.Fatal(err)
	}
	h := merged(s.hits)
	out := personalProjection(t, p, string(contextPayload(t, text)))
	if len(h) != 1 || h[0].exact != exact || h[0].start != len(before) || h[0].end != len(before)+len(value) || gjson.GetBytes(out, "content").Str != before+"[REDACTED]"+after {
		t.Errorf("%s: wrong credential boundaries or classes: %+v", before, h)
	}
}

func TestServiceKeyContext(t *testing.T) {
	const value = "tN3vgW0cSaxv4HKet25Gz8Mm"
	cfg := policy()
	cfg.UnlabeledCredentials = true
	e := engineFor(t, cfg)
	// A base62 suffix of a longer quoted secret must not turn the exact
	// assignment into a partial, overlapping credential hit.
	p := e.Match(1, "m")
	checkPersonalKeyEvidence(t, p, `{"service_api_key": "`, "=zrpk2gtmbxvqhf90nryoetwlpm73n5hjxtcrnvu", `"}`, credentialClass("API_KEY")|credentialClass("SECRET"))
	for _, input := range []string{
		`{"content":"export WIDGET_KEY=` + value + `"}`,
		`{"content":"{\"widget_key\": \"` + value + `\"}"}`,
		`{"widget_key":"` + value + `"}`,
		`{"content":"widget_key=g7bhtkjr8dxq5n0stwek7xzv"}`,
	} {
		p := e.Match(1, "m")
		personalRequestUnchanged(t, p, []byte(input))
		out := personalProjection(t, p, input)
		key := "content"
		if !gjson.Get(input, key).Exists() {
			key = "widget_key"
		}
		text := gjson.Get(input, key).Str
		h := personalDisplayHits(t, p, text, key)
		if len(h) != 1 || h[0].kind != "API_KEY" || h[0].end-h[0].start != len(value) || bytes.Count(out, []byte("[REDACTED]")) != 1 {
			t.Errorf("missing service key: %s %+v", out, h)
		}
	}
	for _, field := range []string{"trace_id", "cache_key", "public_key", "public-key", "partition_key", "primary_key", "sort_key", "object_key", "key_id"} {
		raw := `{"content":"` + field + `=` + value + `"}`
		if string(personalProjection(t, e.Match(1, "m"), raw)) != raw {
			t.Error(field)
		}
	}
}

func TestEntropyFallback(t *testing.T) {
	const token = "Xt7aQ9pMcVb3Lz0Yk2Rw8NgFj6Hs4DeZ"
	raw := contextPayload(t, "signing_key: "+token)
	if !bytes.Equal(personalProjection(t, engineFor(t, policy()).Match(1, "m"), string(raw)), raw) {
		t.Fatal("opt-in")
	}
	cfg := policy()
	cfg.UnlabeledCredentials = true
	e := engineFor(t, cfg)
	p := e.Match(1, "m")
	checkPersonalSpan(t, p, "API_KEY", "signing_key: ", token, "")
	personalRequestUnchanged(t, p, raw)
	for label, exact := range map[string]credentialSet{
		"my service token is ": credentialClass("API_KEY") | credentialClass("TOKEN"),
		"new key pair: ":       credentialClass("API_KEY"),
	} {
		p = e.Match(1, "m")
		checkPersonalKeyEvidence(t, p, label, token, "", exact)
		personalRequestUnchanged(t, p, contextPayload(t, label+token))
	}
	for _, field := range []string{"request_id", "traceId", "customer-id", "sha256"} {
		raw := `{"` + field + `":"` + token + `"}`
		if string(personalProjection(t, e.Match(1, "m"), raw)) != raw {
			t.Error(field)
		}
	}
	for _, sample := range []string{"0123456789abcdef0123456789abcdef", "BuildConfiguration2026Version123", "ABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789abc", "1BoatSLRHtKNngkdXEeobR76b53LETtpyT", "order_id=" + token, "trace_id: " + token, "https://example.org/" + token, strings.Repeat("Ab13", 8)} {
		p = e.Match(1, "m")
		if h := personalDisplayHits(t, p, sample, "content"); len(h) != 0 {
			t.Error(sample, h)
		}
	}
}

func TestScoredAuditReplay(t *testing.T) {
	cfg := Default()
	cfg.Policies[0].Personal = true
	cfg.Policies[0].CredentialScope = "expanded"
	cfg.Audit = AuditSettings{Level: "details", Days: 1}
	cfg.Policies[0].Mode = "enforce"
	cfg.Policies[0].UnlabeledCredentials = true
	cfg.Policies[0].OmitNames = false
	cfg.Policies[0].OmitAddresses = false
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
		{"signing_key: ", "Xt7aQ9pMcVb3Lz0Yk2Rw8NgFj6Hs4DeZ", "random_token", 6, []string{"format", "label", "entropy", "variation"}},
	} {
		text := strings.Repeat("ordinary text\n", 180) + tc.label + tc.value
		raw := contextPayload(t, text)
		for i := range 2 {
			p := e.Match(1, "m")
			personalRequestUnchanged(t, p, raw)
			out := personalProjection(t, p, string(raw))
			audit, _ := p.AuditDetails(time.Now())
			if p.Profile.Reused != i || p.trail != nil || len(audit) != 0 || bytes.Contains(out, []byte(tc.value)) {
				t.Fatal(tc.rule, p.Profile, p.Counts)
			}
			// Observe the detector's evidence with the built-in match recorder.
			// The entry stays local: display hits never enter the request cache.
			s := p.displayScanner(t.Context())
			var entry historyEntry
			s.history.pending = &entry
			if err := s.displayRules(text, "content"); err != nil || len(entry.matches) != 1 {
				t.Fatalf("%s: %v %+v", tc.rule, err, entry.matches)
			}
			h := entry.matches[0]
			if h.rule != tc.rule || h.why.score() != tc.score || !slices.Equal(h.why.reasons(), tc.signals) || h.start != len(text)-len(tc.value) || h.end != len(text) {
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
		p := e.Match(1, "m")
		personalRequestUnchanged(t, p, []byte(raw))
		if out := personalProjection(t, p, raw); bytes.Count(out, []byte("[REDACTED]")) != 1 {
			t.Errorf("missing display protection: %s", out)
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
			checkPersonalSpan(t, p, "PHONE", label, number, "。")
		}
	}
}

func TestOptionalPersonalScope(t *testing.T) {
	const raw = `{"姓名":"张三","address":"123 Example Street","content":"姓名：李明。地址：示例路12号。alice@example.org"}`
	for _, tc := range []struct{ names, addresses bool }{
		{false, false}, {true, false}, {false, true}, {true, true},
	} {
		cfg := policy()
		cfg.OmitNames, cfg.OmitAddresses = !tc.names, !tc.addresses
		p := engineFor(t, cfg).Match(1, "m")
		out := inspect(t, p, raw)
		if len(p.Counts) != 1 || p.Counts["EMAIL"] != 1 || bytes.Contains(out, []byte("alice@example.org")) {
			t.Error(tc, p.Counts)
		}
		safe := personalProjection(t, p, raw)
		for _, v := range []string{"张三", "李明", "123 Example Street", "示例路12号"} {
			if !bytes.Contains(out, []byte(v)) || bytes.Contains(safe, []byte(v)) {
				t.Error(tc, v)
			}
		}
	}
	cfg := Default().Policies[0]
	cfg.Personal = true
	cfg.Mode = "enforce"
	if !cfg.OmitNames || !cfg.OmitAddresses {
		t.Fatal("new standard")
	}
	cfg.Actions = map[string]Action{"PERSON": {Action: "block"}}
	p := engineFor(t, cfg).Match(1, "m")
	personalRequestUnchanged(t, p, []byte(`{"姓名":"张三"}`))
	cfg.Actions = nil
	cfg.Rules = []Rule{{Kind: "PERSON", Word: "张三"}}
	p = engineFor(t, cfg).Match(1, "m")
	personalRequestUnchanged(t, p, contextPayload(t, "张三"))
	checkPersonalSpan(t, p, "PERSON", "", "张三", "")
}

func TestIdentifierEvidence(t *testing.T) {
	cfg := policy()
	cfg.UnlabeledCredentials = true
	e := engineFor(t, cfg)
	const token = "Xt7aQ9pMcVb3Lz0Yk2Rw8NgFj6Hs4DeZB3XF0p1R7jQ9mkZt"
	for _, raw := range []string{`{"trace_id":"` + token + `"}`, `{"content":"request_id: \"` + token + `\""}`, `{"content":"ssh-ed25519 ` + token + `"}`, `{"content":"trace_id: ` + token + `"}`, `{"content":"request-id=` + token + `"}`, `{"content":"value: ` + token[:32] + `"}`} {
		if out := personalProjection(t, e.Match(1, "m"), raw); string(out) != raw {
			t.Errorf("identifier masked: %s", out)
		}
	}
	for _, raw := range []string{`{"content":"trace_id: ` + token + ` token = \"` + token + `\""}`, `{"content":"token = \"` + token + `\""}`} {
		if out := personalProjection(t, e.Match(1, "m"), raw); bytes.Contains(out, []byte(token)) {
			t.Error("credential or duplicate leaked")
		}
	}
}

func TestPublicEncodingContext(t *testing.T) {
	cfg := policy()
	cfg.UnlabeledCredentials = true
	e := engineFor(t, cfg)
	const v = "Xt7aQ9pMcVb3Lz0Yk2Rw8NgFj6Hs4DeZB3XF0p1R7jQ9mkZt"
	for _, text := range []string{
		"-----BEGIN CERTIFICATE-----\n" + v + "\n" + v + "\n-----END CERTIFICATE-----",
		"-----BEGIN PUBLIC KEY-----\n" + v + v + "\n-----END PUBLIC KEY-----",
		"ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAA/" + v + " example",
	} {
		p := e.Match(1, "m")
		checkPersonalSpan(t, p, "SECRET", text+"\npassword = \"", "fallback-2468", "\"")
	}
	for _, text := range []string{"-----BEGIN PUBLIC KEY-----\n" + v + "\n-----END CERTIFICATE-----", "-----BEGIN PRIVATE KEY-----\n" + v + "\n-----END PRIVATE KEY-----", "-----BEGIN CERTIFICATE-----\npassword = \"" + v + "\"\n-----END CERTIFICATE-----"} {
		p := e.Match(1, "m")
		if bytes.Contains(personalProjection(t, p, string(contextPayload(t, text))), []byte(v)) {
			t.Error("lost detection")
		}
	}
}

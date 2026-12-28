package privacy

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
)

func TestCacheBreakpointRecheckScope(t *testing.T) {
	for _, tc := range []struct {
		name, blocks   string
		want, wantChat error
	}{
		{"plain text", `{"type":"input_text","text":"{\"data\":\"hello\"}"}`, nil, nil},
		{"marked text", `{"type":"input_text","text":"{\"data\":\"hello\"}","prompt_cache_breakpoint":{"mode":"explicit"}}`, nil, Opaque},
		{"mixed", `{"type":"input_text","text":"a"},{"type":"input_text","text":"b"},"{\"file_id\":\"fixture\"}"`, Opaque, Opaque},
		{"mixed with breakpoint", `{"type":"input_text","text":"a","prompt_cache_breakpoint":{"mode":"explicit"}},{"type":"input_text","text":"b"},"{\"file_id\":\"fixture\"}"`, Opaque, Opaque},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := engineFor(t, policy()).Match(1, "m")
			raw := []byte(`{"input":[{"type":"function_call_output","output":[` + tc.blocks + `]}]}`)
			got, err := p.Recheck(t.Context(), raw, "", 1, "m")
			if err != tc.want || err == nil && !bytes.Equal(got, raw) {
				t.Fatalf("recheck: %v, want %v", err, tc.want)
			}
			// Only marked text-only results of the Chat conversion used to
			// pass through the flattened JSON string checks.
			p = engineFor(t, policy()).Match(1, "m")
			got, err = p.RecheckConvertedChat(t.Context(), raw, "", 1, "m")
			if err != tc.wantChat || err == nil && !bytes.Equal(got, raw) {
				t.Fatalf("converted Chat: %v, want %v", err, tc.wantChat)
			}
		})
	}
}

func TestParsedRecheckCompleteGrammar(t *testing.T) {
	p := engineFor(t, policy()).Match(1, "m")
	inspect(t, p, `{"password":"first-919"}`)
	tag := p.copies["first-919"].tag
	if tag == "" {
		t.Fatal("missing initial marker")
	}
	raw := `{"password":"` + tag + `","content":"password = \"` + tag + `\"; token = \"different-777\";","copy":"different-777"}`
	want := strings.ReplaceAll(raw, "different-777", "[REDACTED]")
	for i := range 2 {
		out, err := p.Recheck(t.Context(), []byte(raw), "", 1, "m")
		if err != nil || string(out) != want || len(p.values) != 1 || p.copies["first-919"].tag != tag {
			t.Fatalf("pass %d: %v %q", i, err, out)
		}
		forward := p.copies["different-777"]
		if len(p.copies) != 2 || forward.tag != "" || forward.alias != "TOKEN" ||
			p.copies[tag] != (copyRule{}) || p.copies["[REDACTED]"] != (copyRule{}) {
			t.Fatalf("pass %d: unexpected copy rules: %+v", i, p.copies)
		}
		raw = string(out)
	}
	bad := strings.Replace(raw, tag, Prefix+"unknown]]", 1)
	if _, err := p.Recheck(t.Context(), []byte(bad), "", 1, "m"); err != Opaque {
		t.Fatal("unknown marker accepted", err)
	}
	urlWithMarker := `{"content":"https://user:` + tag + `@example.org/?password=other+secret","note":"other secret"}`
	out, err := p.Recheck(t.Context(), []byte(urlWithMarker), "", 1, "m")
	if err != nil || !bytes.Contains(out, []byte(tag)) || bytes.Count(out, []byte("[REDACTED]")) != 2 {
		t.Fatal("masked userinfo obscured a new query password", err, string(out))
	}
}

func TestParsedOCRCopies(t *testing.T) {
	serveDetector(t, "ocr", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/ocr" {
			t.Error(r.URL.Path)
		}
		io.WriteString(w, `{"complete":true,"boxes":[{"text":"Authorization: Bearer ocrPrivate823","x":1,"y":1,"w":4,"h":4}]}`)
	})
	raw := `{"note":"ocrPrivate823","image_url":"` + pngURI(t, 8, 8, nil) + `"}`
	for _, action := range []string{"mask", "warn", "observe"} {
		cfg := policy()
		cfg.OCR = true
		if action == "observe" {
			cfg.Mode = action
		} else {
			cfg.Actions = map[string]Action{"TOKEN": {Action: action}}
		}
		p := engineFor(t, cfg).Match(1, "m")
		out := inspect(t, p, raw)
		if action == "mask" {
			if bytes.Contains(out, []byte("ocrPrivate823")) || p.values[p.copies["ocrPrivate823"].tag].Kind != "MIXED" {
				t.Fatal("OCR copy exposed or tool-authorized")
			}
		} else if !bytes.Contains(out, []byte("ocrPrivate823")) || len(p.copies) != 0 {
			t.Fatal("non-mask OCR propagated", action)
		}
	}
}

func TestParsedURLCopies(t *testing.T) {
	e := engineFor(t, policy())
	urls := "https://usr:one+two%2Fthree@example.org/?password=red+blue%2Bgreen&token=encoded%2Ftoken"
	text := strings.Repeat("plain\n", 400) + urls
	raw := mustJSON(t, map[string]string{"content": text, "note": "one+two/three red blue+green encoded/token", "other": "one two/three red+blue+green"})
	for i := range 2 {
		p := e.Match(1, "m")
		out := inspect(t, p, string(raw))
		if p.Profile.Reused != i || !bytes.Contains(out, []byte("one two/three red+blue+green")) {
			t.Fatal("wrong URL component or cache reuse", p.Profile)
		}
		for _, v := range []string{"one+two/three", "red blue+green", "encoded/token"} {
			if bytes.Contains(out, []byte(v)) || p.values[p.copies[v].tag].Kind != "MIXED" {
				t.Fatal("decoded URL copy exposed or tool-authorized", v)
			}
		}
	}
	p := e.Match(1, "m")
	out, err := p.Recheck(t.Context(), raw, "", 1, "m")
	if err != nil || bytes.Count(out, []byte("[REDACTED]")) != 6 || len(p.values) != 0 {
		t.Fatal("forwarded alias", err)
	}
	for _, mode := range []string{"warn", "observe"} {
		cfg := policy()
		if mode == "warn" {
			cfg.Actions = map[string]Action{"PASSWORD": {Action: "warn"}, "TOKEN": {Action: "warn"}}
		} else {
			cfg.Mode = mode
		}
		next := engineFor(t, cfg).Match(1, "m")
		if got := inspect(t, next, string(raw)); !bytes.Equal(got, raw) || len(next.copies) != 0 {
			t.Fatal("non-mask alias propagated", mode)
		}
	}
	bad := `{"content":"https://example.org/?password=&token=%zz","note":"%zz"}`
	next := e.Match(1, "m")
	if got := inspect(t, next, bad); string(got) != bad || len(next.copies) != 0 {
		t.Fatal("invalid URL value propagated")
	}
}

func TestParsedRequestRejectsLegacyTriggers(t *testing.T) {
	// Synthetic tool output: build paths, comments, process IDs, signal
	// masks, and browser labels whose digits happen to satisfy Luhn.
	turns := []string{
		"// retries 1..=3; synthetic Bearer tokens never logged), used in tests",
		"Fixture {\n    credential: Credential::dev_fixture(),\n}",
		"let api_key = api_key.ok_or_else(|| {\n    anyhow::anyhow!(\"missing\")\n})?;",
		"-rw-r--r-- 1 user staff 42 Jun 12 09:10 xtask-clippy-7.log",
		"/build/xtask-compile-8.log",
		"// Test fixtures (synthetic bearer identities\n// only) are local.",
		"for pid in 235741 235766 235780; do ps -p $pid; done",
		"cat /proc/235741/status\nSigIgn:\t0000000000012849",
		`button "e2e-search-1782943210783 details"`,
		`button "Approval E2E stale-1782943210783-xzq"`,
		`button "Approval E2E expire-1782943210783-qa8tzx"`,
		`button "e2e-refresh-1782943210783-8azx9"`,
	}
	turns = append(turns, "token = getToken()", "Bearer demoSecret123", "sk-aB12cd34", "id,password\n1,custom-word", "张三 13800138000", "card: 4111111111111111", "custom-word RX9988",
		`let credential = Credential::dev_fixture();`, `let api_key = api_key.ok_or_else(|| anyhow::anyhow!("missing"))?;`)
	for _, mode := range []string{"enforce", "observe"} {
		cfg := policy()
		cfg.Mode = mode
		cfg.Actions = make(map[string]Action)
		for _, kind := range []string{"CUSTOM", "API_KEY", "TOKEN", "SECRET", "PHONE", "CARD", "PERSON"} {
			cfg.Actions[kind] = Action{Action: "block"}
		}
		if mode == "enforce" {
			cfg.RouteTo = "other"
		}
		e := engineFor(t, cfg)
		for _, text := range turns {
			raw := mustJSON(t, map[string]string{"role": "tool", "content": text, "digest": "3bc1c594fc5b7db650011245a5cc809d"})
			p := e.MatchRequest(1, "source")
			out, err := p.Inspect(t.Context(), raw)
			if err != nil || !bytes.Equal(out, raw) {
				t.Fatalf("%s %q: inspect %v %v", mode, text, err, p.Counts)
			}
			out, err = p.Recheck(t.Context(), raw, "", 1, "source")
			if err != nil || !bytes.Equal(out, raw) || p.Route != "" || p.Partial || p.Masked+p.Warned != 0 || len(p.Counts) != 0 {
				t.Fatalf("%s %q: recheck %v %+v", mode, text, err, p.Counts)
			}
		}
	}
}

func TestParsedRerouteAndPreview(t *testing.T) {
	source := policy()
	source.Bind.Models, source.RouteTo = []string{"source"}, "target"
	target := Policy{Name: "destination", Mode: "enforce", Bind: Binding{Models: []string{"target"}},
		Actions: map[string]Action{"CUSTOM": {Action: "block"}}}
	e := engineFor(t, source, target)
	raw := []byte(`{"model":"source","content":"legacy alice@example.org"}`)
	p := e.MatchRequest(1, "source")
	out, err := p.Inspect(t.Context(), raw)
	if err != nil || p.Route != "target" {
		t.Fatal(err, p.Route)
	}
	if err := p.Include(t.Context(), p.Route, raw, &out); err != nil || !bytes.Contains(out, []byte("legacy")) || bytes.Contains(out, []byte("alice@")) || len(p.Counts) != 1 {
		t.Fatal(err, p.Counts)
	}
	p = e.MatchRequest(1, "source")
	err = p.PreviewDocument(t.Context(), raw)
	if err != nil || p.Route != "target" || p.Masked != 1 || len(p.Counts) != 1 {
		t.Fatal(err, p.Route, p.Counts)
	}
}

func TestParsedHistoryPolicyAndRecheck(t *testing.T) {
	cfg := policy()
	cfg.Actions = map[string]Action{"CUSTOM": {Action: "block"}}
	other := Policy{Name: "only-network", Mode: "enforce", Infrastructure: true, Actions: map[string]Action{"EMAIL": {Action: "block"}}}
	e := mustCompile(t, Config{Policies: []Policy{cfg, other}, RetentionDays: 1, Audit: AuditSettings{Level: "details"}}, 1)
	text := strings.Repeat("legacy sk-aB12cd34 ", 160) + "alice@example.org 192.0.2.1"
	for i, role := range []string{"assistant", "user"} {
		raw := `{"messages":[{"role":"` + role + `","content":"` + text + `"}]}`
		p := e.Match(1, "m")
		out := inspect(t, p, raw)
		if p.Profile.Reused != i || p.Masked != 2 || len(p.Counts) != 2 || p.Counts["EMAIL"] != 1 || p.Counts["INFRA"] != 1 || p.trail == nil || len(p.trail.hits) != 2 {
			t.Fatal(p.Profile, p.Counts)
		}
		for j, h := range p.trail.hits {
			if h.Role != role || h.Rule != []string{"mailbox", "ip_address"}[j] || h.MatchBasis != h.Rule {
				t.Fatal(h)
			}
		}
		checked, err := p.Recheck(t.Context(), out, "", 1, "m")
		if err != nil || !bytes.Equal(checked, out) {
			t.Fatal(err, "changed previously scanned history")
		}
		checked, err = p.Recheck(t.Context(), []byte(`{"copy":"forwardOnly","password":"forwardOnly"}`), "", 1, "m")
		if err != nil || bytes.Contains(checked, []byte("forwardOnly")) || p.copies["forwardOnly"].tag != "" {
			t.Fatal("forwarding-only copy or restoration grant", err)
		}
	}
}

func TestParsedAuthorizationOverlap(t *testing.T) {
	const value = "syntheticPayload42"
	const header = "Bearer " + value
	const raw = `{"before":"` + value + `","authorization":"` + header + `","after":"copy ` + value + `"}`
	checkAuthorizationCopies(t, raw, header, value, "TOKEN", "text")
	tool := `{"messages":[{"role":"tool","authorization":"` + header + `","content":"` + value + ` ` + value + `"}]}`
	checkAuthorizationCopies(t, tool, header, value, "TOKEN", "text")
	for _, fields := range []string{
		`"authorization":"` + header + `","content":"Authorization: ` + header + `"`,
		`"content":"Authorization: ` + header + `","authorization":"` + header + `"`,
	} {
		cfg := policy()
		cfg.Tools = []Permission{{"send", "/value", "SECRET"}, {"send", "/value", "TOKEN"}}
		cfg.Actions = map[string]Action{"SECRET": {Action: "mask"}, "TOKEN": {Action: "mask"}}
		next := engineFor(t, cfg).Match(1, "m")
		inspect(t, next, `{`+fields+`}`)
		if v := next.values[next.copies[value].tag]; v.Kind != "MIXED" || v.exact != 0 {
			t.Fatal("independent payload restored a single-category grant")
		}
	}
}

func checkAuthorizationCopies(t *testing.T, raw, header, value, kind, copyField string) {
	t.Helper()
	grants := []Permission{{"send", "/value", "SECRET"}, {"send", "/value", kind}}
	for _, tc := range []struct {
		name, action string
		tools        []Permission
	}{
		{"default", "mask", nil},
		{"mask_granted", "mask", grants},
		{"warn", "warn", nil},
		{"warn_granted", "warn", grants},
		{"observe", "observe", nil},
		{"observe_granted", "observe", grants},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := policy()
			cfg.Tools = tc.tools
			if tc.action == "observe" {
				cfg.Mode = tc.action
			} else if len(tc.tools) > 0 {
				cfg.Actions = map[string]Action{"SECRET": {Action: tc.action}, kind: {Action: tc.action}}
			} else if tc.action == "warn" {
				cfg.Actions = map[string]Action{"SECRET": {Action: "warn"}, "TOKEN": {Action: "warn"}, "API_KEY": {Action: "warn"}}
			}
			p := engineFor(t, cfg).Match(1, "m")
			out := inspect(t, p, raw)
			if len(p.Counts) != 2 || p.Counts["SECRET"] != 1 || p.Counts[kind] != 1 {
				t.Fatalf("header and payload counts: %v", p.Counts)
			}
			if tc.action != "mask" {
				if string(out) != raw || len(p.values)+len(p.copies) != 0 || p.Masked != 0 || p.Warned != 2 {
					t.Fatal("non-mask action propagated or lost warnings")
				}
				return
			}
			if bytes.Contains(out, []byte(value)) || p.Masked != 3 {
				t.Fatal("unmasked payload", p.Masked)
			}
			if checked, err := p.Recheck(t.Context(), out, "", 1, "m"); err != nil || !bytes.Equal(checked, out) {
				t.Fatalf("recheck changed payload: %v", err)
			}
			copyDoc := mustJSON(t, map[string]string{copyField: value})
			checked, err := p.Recheck(t.Context(), copyDoc, "", 1, "m")
			if err != nil || !bytes.Equal(checked, bytes.ReplaceAll(copyDoc, []byte(value), []byte("[REDACTED]"))) {
				t.Fatal("payload escaped recheck", err)
			}
			for _, v := range []string{header, value} {
				tag := p.copies[v].tag
				if tag == "" || p.values[tag].Kind != "MIXED" || p.values[tag].exact != 0 || p.active[tag] != p.values[tag] {
					t.Fatal("missing active tag or overlap acquired credential class")
				}
				tool := []byte(`{"content":[{"type":"tool_use","name":"send","input":{"value":"` + tag + `"}}]}`)
				if restored, err := p.Restore(tool); err != nil || !bytes.Equal(restored, tool) {
					t.Fatal("tool grant from overlap", err)
				}
			}
		})
	}
}

func TestParsedAuthorizationMixedActions(t *testing.T) {
	const payload = "tokenPayload83"
	const header = "Bearer " + payload
	const raw = `{"authorization":"` + header + `","copy":"` + payload + `"}`
	for _, action := range []string{"warn", "allow"} {
		cfg := policy()
		if action == "warn" {
			cfg.Actions = map[string]Action{"TOKEN": {Action: "warn"}}
		} else {
			cfg.Allow = map[string][]string{"TOKEN": {payload}}
		}
		p := engineFor(t, cfg).Match(1, "m")
		out := inspect(t, p, raw)
		if bytes.Contains(out, []byte(payload)) || p.copies[header].tag == "" || p.values[p.copies[payload].tag].Kind != "MIXED" {
			t.Errorf("masked header lost payload with TOKEN %s", action)
		}
	}
	cfg := policy()
	cfg.Actions = map[string]Action{"SECRET": {Action: "warn"}}
	p := engineFor(t, cfg).Match(1, "m")
	out := inspect(t, p, raw)
	if bytes.Contains(out, []byte(payload)) || p.copies[header].tag != "" || p.values[p.copies[payload].tag].Kind != "TOKEN" {
		t.Fatal("payload-only mask treated like a whole header")
	}
}

func TestRepeatedFieldsRemainIndependent(t *testing.T) {
	text := strings.Repeat("let credential = seeded_state(); ", 24)
	raw, _ := json.Marshal(map[string]any{"messages": []map[string]string{{"content": text}, {"content": text}, {"secret": text}}})
	p := engineFor(t, policy()).Match(1, "m")
	out := inspect(t, p, string(raw))
	if p.Counts["SECRET"] != 1 || bytes.Contains(out, []byte(text)) || p.Masked != 3 {
		t.Fatal("field key or propagation lost", p.Counts, p.Masked)
	}
	cfg := policy()
	email := strings.Repeat("ordinary ", 100) + "a@example.org"
	cfg.Mode = "observe"
	p = engineFor(t, cfg).Match(1, "m")
	raw, _ = json.Marshal(map[string]any{"messages": []map[string]string{{"content": email}, {"content": email}}})
	if !bytes.Equal(inspect(t, p, string(raw)), raw) || p.Counts["EMAIL"] != 2 {
		t.Fatal("repeated observations lost", p.Counts)
	}
}

func TestPrivacyUnlabeledRecheck(t *testing.T) {
	cfg := policy()
	p := engineFor(t, cfg).Match(1, "m")
	const secret = "Xe8vP!qmH5#Lb2Z"
	checkCredentialRequestUnchanged(t, p, contextPayload(t, secret))
	inspect(t, p, `{"password":"`+secret+`"}`)
	tag := p.copies[secret].tag
	if tag == "" {
		t.Fatal("missing client tag")
	}
	const injected = "41AzP^Kn0Yb$swX"
	body := []byte(`{"content":"` + tag + ` ` + injected + `"}`)
	unchanged, err := p.Recheck(t.Context(), body, "", 1, "m")
	if err != nil || !bytes.Equal(unchanged, body) || len(p.values) != 1 {
		t.Fatalf("unlabeled recheck: %s %v", unchanged, err)
	}
	body = []byte(`{"content":"` + tag + `","password":"` + injected + `"}`)
	rechecked, err := p.Recheck(t.Context(), body, "", 1, "m")
	if err != nil || bytes.Contains(rechecked, []byte(injected)) || !bytes.Contains(rechecked, []byte(tag)) || len(p.values) != 1 {
		t.Fatalf("new secret exposed or given restoration rights: %s %v", rechecked, err)
	}
}

func TestPrivacyPIIColumns(t *testing.T) {
	cfg := policy()
	const raw = `{"content":"Name,passport_number,phone_number,password\nLee,A00000001,2125550101,ordinary","note":"A00000001"}`
	const structured = `{"phone_number":"2125550101","password":"ordinary"}`
	for _, personal := range []bool{true, false} {
		cfg.Secrets, cfg.Personal = !personal, personal
		e := engineFor(t, cfg)
		p := e.Match(1, "m")
		checkCredentialRequestUnchanged(t, p, []byte(raw))
		p = e.Match(1, "m")
		got := inspect(t, p, structured)
		if p.Masked != 1 || (p.Counts["PHONE"] == 1) != personal || (p.Counts["SECRET"] == 1) == personal || bytes.Contains(got, []byte("2125550101")) == personal || bytes.Contains(got, []byte("ordinary")) != personal {
			t.Errorf("structured selection: %s %v", got, p.Counts)
		}
	}
}

func TestPrivacyLongTextPolicyIntersection(t *testing.T) {
	filler := strings.Repeat("simple prose. ", 360)
	v := "AKIA" + strings.Repeat("DEMO", 4)
	cfg := policy()
	cfg.Allow = map[string][]string{"API_KEY": {v}}
	strict := policy()
	strict.Name = "strict"
	strict.Actions = map[string]Action{"API_KEY": {Action: "block"}}
	e := engineFor(t, cfg, strict)
	for _, text := range []string{filler + v, filler + "API Key: short123", filler + "api_key=short123", filler + strings.Repeat("API Key: short123 ", 65)} {
		raw := contextPayload(t, text)
		p := e.Match(1, "m")
		checkCredentialRequestUnchanged(t, p, raw)
		raw = contextPayload(t, text+"\nhttps://example.test/?api_key="+v)
		if _, err := e.Match(1, "m").Inspect(t.Context(), raw); err != Blocked {
			t.Fatalf("missed block: %v", err)
		}
	}
	// Repeated bare prefixes must not consume the hit budget.
	raw := contextPayload(t, filler+strings.Repeat("sk-12345678!", 4097))
	p := engineFor(t, policy()).Match(1, "m")
	checkCredentialRequestUnchanged(t, p, raw)
}

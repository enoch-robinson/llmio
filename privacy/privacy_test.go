package privacy

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/tidwall/gjson"
)

func policy() Policy { return Policy{Name: "test", Mode: "enforce", Secrets: true, Personal: true} }
func engineFor(t testing.TB, ps ...Policy) *Engine {
	t.Helper()
	return mustCompile(t, Config{Policies: ps, RetentionDays: 30}, 1)
}

func requireNoError(t testing.TB, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func mustJSON(t testing.TB, v any) []byte {
	t.Helper()
	raw, err := json.Marshal(v)
	requireNoError(t, err)
	return raw
}

func mustCompile(t testing.TB, cfg Config, version uint) *Engine {
	t.Helper()
	e, err := Compile(cfg, version)
	requireNoError(t, err)
	return e
}
func inspect(t testing.TB, plan *Plan, raw string) []byte {
	t.Helper()
	out, err := plan.Inspect(context.Background(), []byte(raw))
	if err != nil {
		t.Fatalf("inspect: %v", err)
	}
	if !json.Valid(out) {
		t.Fatalf("invalid JSON %q", out)
	}
	plan.Activate(out)
	return out
}
func TestMaskedClasses(t *testing.T) {
	for _, tc := range []struct{ field, secret string }{
		{"content", "user@company.cn"}, {"phone", "13800138000"}, {"api_key", "sk-test-1234567890"},
		{"card", "4111 1111 1111 1111"}, {"note", "11010519491231002X"}, {"api_key", "abcd1234"},
		{"token", "ghp_abcdef123456789"}, {"password", `'"<\>&你好`}, {"secret", "GB82 WEST 1234 5698 7654 32"},
	} {
		p := engineFor(t, policy()).Match(10, "m")
		v, _ := json.Marshal(tc.secret)
		b := inspect(t, p, `{"`+tc.field+`":`+string(v)+`}`)
		tag := gjson.GetBytes(b, tc.field).Str
		if !strings.HasPrefix(tag, Prefix) || len(p.active) != 1 {
			t.Errorf("not masked %s", b)
			continue
		}
		r, err := p.Restore([]byte(`{"id":"` + tag + `","choices":[{"message":{"content":"` + tag + `"}}]}`))
		if err != nil || gjson.GetBytes(r, "choices.0.message.content").Str != tc.secret || gjson.GetBytes(r, "id").Str != tag {
			t.Errorf("restore %v %s", err, r)
		}
	}
}
func TestPrivacyScopes(t *testing.T) {
	tier := policy()
	tier.Name = "key"
	tier.Bind.Keys = []uint{2}
	tier.Actions = map[string]Action{"EMAIL": {Action: "trusted_only", Domains: []string{"internal"}}}
	base := policy()
	base.Actions = map[string]Action{"EMAIL": {Action: "warn"}}
	e := engineFor(t, base, tier)
	a, b := e.Match(1, "m"), e.Match(2, "m")
	for _, p := range []*Plan{a, b} {
		inspect(t, p, `{"content":"alice@company.cn"}`)
	}
	if !a.Permits("", 1) || b.Permits("", 1) || !b.Permits("internal", 1) {
		t.Fatal("domain escaped")
	}
}
func TestPrivacyAmbiguity(t *testing.T) {
	for _, raw := range []string{`{"key":true,"\u006bey":"x"}`, `{"id":"demo@a.com"}`, `{"previous_response_id":"opaque"}`, `{"text":"ok"} []`, `{"content":[{"type":"image_url","image_url":{"url":"https://foo.bar"}}]}`} {
		if _, err := engineFor(t, policy()).Match(1, "").Inspect(context.Background(), []byte(raw)); err == nil {
			t.Errorf("sent %s", raw)
		}
	}
	p := policy()
	p.Actions = map[string]Action{"EMAIL": {Action: "block"}}
	if _, err := engineFor(t, p).Match(1, "").Inspect(context.Background(), []byte(`{"text":"name\u0040company.cn"}`)); !errors.Is(err, Blocked) {
		t.Fatal(err)
	}
}
func TestPrivacyNested(t *testing.T) {
	p := engineFor(t, policy()).Match(2, "m")
	b := inspect(t, p, `{"choices":[{"arguments":"{\"password\":\"privateValue\"}"}],"text":"privateValue","content":[{"text":"hello foo@"},{"text":"company.cn"}]}`)
	if bytes.Contains(b, []byte("privateValue")) || bytes.Contains(b, []byte("foo@")) {
		t.Fatal(string(b))
	}
}
func TestRestoreIsolationAndTools(t *testing.T) {
	cfg := policy()
	cfg.Tools = []Permission{{"send", "/address", "EMAIL"}}
	e := engineFor(t, cfg)
	a, b := e.Match(1, "m"), e.Match(1, "m")
	tag := gjson.GetBytes(inspect(t, a, `{"text":"demo@site.com"}`), "text").Str
	inspect(t, b, `{"text":"demo@site.com"}`)
	raw := []byte(`{"choices":[{"message":{"content":"` + tag + `","tool_calls":[{"function":{"name":"send","arguments":"{\"address\":\"` + tag + `\",\"url\":\"` + tag + `\"}"}}]}}]}`)
	if r, err := b.Restore(raw); err != nil || !bytes.Equal(r, raw) {
		t.Errorf("other request %s: %v", r, err)
	}
	r, err := a.Restore(raw)
	if err != nil || bytes.Count(r, []byte("demo@site.com")) != 2 || bytes.Count(r, []byte(tag)) != 1 {
		t.Errorf("wrong scope: %v %s", err, r)
	}
}
func TestSSESplits(t *testing.T) {
	p := engineFor(t, policy()).Match(1, "m")
	tag := gjson.GetBytes(inspect(t, p, `{"text":"demo@site.com"}`), "text").Str
	event := func(i int, txt string) string {
		return fmt.Sprintf("data: {\"choices\":[{\"index\":%d,\"delta\":{\"content\":%q}}]}\r\n\r\n", i, txt)
	}
	for i := 0; i <= len(tag); i++ {
		raw := event(0, "hello "+tag[:i]) + event(1, "world") + event(0, tag[i:]+"!") + "data: [DONE]\n\n"
		var out bytes.Buffer
		s := p.Stream(&out)
		for j := 0; j < len(raw); j++ {
			if _, err := s.Write([]byte{raw[j]}); err != nil {
				t.Fatalf("split %d: %v", i, err)
			}
		}
		if err := s.Finish(); err != nil || strings.Count(out.String(), "demo@site.com") != 1 || strings.Contains(out.String(), Prefix) {
			t.Fatalf("%d %v %s", i, err, out.String())
		}
	}
}
func BenchmarkInspect(b *testing.B) {
	e := engineFor(b, policy())
	for _, n := range []int{0, 16} {
		raw := []byte(`{"model":"test","messages":[{"role":"user","content":"` + strings.Repeat("the quick brown fox jumps over the lazy dog. ", 1456) + strings.Repeat(" user@company.cn ", n) + `"}]}`)
		b.Run(fmt.Sprintf("64K/%d", n), func(b *testing.B) {
			b.SetBytes(int64(len(raw)))
			b.ReportAllocs()
			for b.Loop() {
				p := e.Match(1, "test")
				if _, err := p.Inspect(context.Background(), raw); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

func TestPrivacyCancelledScan(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	e := engineFor(t, policy())
	for _, raw := range []string{`{"content":"alice@example.org"}`, `{"text":"alice@example.org"}`} {
		p := e.Match(1, "m")
		if out, err := p.Inspect(ctx, []byte(raw)); err != Unavailable || out != nil {
			t.Fatalf("cancelled inspection: %v", err)
		}
		if out, err := p.Recheck(ctx, []byte(raw), "", 1, "m"); err != Unavailable || out != nil {
			t.Fatalf("cancelled recheck: %v", err)
		}
		if out, err := p.PreviewDocument(ctx, []byte(raw)); err != Unavailable || out != nil {
			t.Fatalf("cancelled preview: %v", err)
		}
		if p.Masked != 0 || len(p.Counts)+len(p.values)+len(p.displayValues) != 0 || p.HasMapping() {
			t.Fatal("cancelled scan retained findings")
		}
	}
}

func TestPrivacyBoundaries(t *testing.T) {
	for _, raw := range []string{
		`{"conversation":{"id":"prior"}}`,
		`{"fileData":{"fileUri":"remote"}}`,
		`{"type":"image_url","image_url":{"url":"//example.org/image"}}`,
		`{"type":"redacted_thinking","data":"abc"}`,
		`{"type":"input_audio","data":"abcd"}`,
		`{"content":[{"text":"a@site."},{"text":"cn"},{"type":"tool_use","id":"x"}]}`,
	} {
		b, err := engineFor(t, policy()).Match(1, "m").Inspect(t.Context(), []byte(raw))
		if err == nil && !bytes.Contains(b, []byte(Prefix)) {
			t.Errorf("unchecked %s", b)
		}
	}
}
func TestPrivacyReplay(t *testing.T) {
	p := engineFor(t, policy()).Match(1, "m")
	raw := []byte(`{"messages":[{"content":"alice@example.org and bob@test.dev"}],"model":"alias"}`)
	b, err := p.Prepare(t.Context(), raw)
	if err != nil || !b.Segmented() {
		t.Fatal(err)
	}
	req := new(http.Request)
	if err = b.Replay(req, `model/"test"`); err != nil {
		t.Fatal(err)
	}
	orig, err := io.ReadAll(req.Body)
	requireNoError(t, err)
	replay, err := req.GetBody()
	requireNoError(t, err)
	var out bytes.Buffer
	if _, err = io.CopyBuffer(struct{ io.Writer }{&out}, replay, make([]byte, 1)); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(out.Bytes(), orig) || int64(out.Len()) != req.ContentLength || bytes.Contains(orig, []byte("@")) || gjson.GetBytes(orig, "model").Str != `model/"test"` {
		t.Fatalf("replay: %s vs %s", orig, out.String())
	}
}
func TestPrivacySanitizedProjection(t *testing.T) {
	cfg := policy()
	cfg.Mode = "observe"
	p := engineFor(t, cfg).Match(42, "m")
	raw := `{"password":"verySensitive","messages":[{"content":"verySensitive"}]}`
	if b := inspect(t, p, raw); string(b) != raw {
		t.Fatal("observe modified body")
	}
	b, err := p.Projection(t.Context(), []byte(raw))
	if err == nil && bytes.Contains(b, []byte("verySensitive")) {
		t.Errorf("leaking duplicate %s", b)
	}
}
func checkRejectedFrame(t *testing.T, p *Plan, raw string) {
	t.Helper()
	var out bytes.Buffer
	if _, err := p.Stream(&out).Write([]byte(raw)); err == nil || out.Len() != 0 {
		t.Errorf("forwarded SSE failure %q", out.String())
	}
}

func TestPrivacyStreamError(t *testing.T) {
	p := engineFor(t, policy()).Match(42, "m")
	inspect(t, p, `{"text":"test@example.org"}`)
	for _, raw := range []string{`{"error":{"message":"sensitive"}}`, `{"type":"response.failed","response":{"error":{"message":"sensitive"}}}`} {
		checkRejectedFrame(t, p, "data: "+raw+"\n\n")
	}
}

func BenchmarkPrepared(b *testing.B) {
	e := engineFor(b, policy())
	for _, n := range []int{0, 16} {
		raw := samplePayload(n)
		b.Run(fmt.Sprintf("64K/%d", n), func(b *testing.B) {
			b.SetBytes(int64(len(raw)))
			b.ReportAllocs()
			for b.Loop() {
				p := e.Match(1, "test")
				body, err := p.Prepare(context.Background(), raw)
				if err != nil {
					b.Fatal(err)
				}
				if n > 0 {
					req := new(http.Request)
					if err := body.Replay(req, "provider-model"); err != nil {
						b.Fatal(err)
					}
					p.ActivatePrepared()
					if len(p.active) != 8 || p.Masked != n {
						b.Fatal("incorrect mask")
					}
				}
			}
		})
	}
}
func BenchmarkRestoreSSE(b *testing.B) {
	p := engineFor(b, policy()).Match(1, "test")
	tag := gjson.GetBytes(inspect(b, p, `{"text":"test@company.cn"}`), "text").Str
	var data bytes.Buffer
	for i := range 2000 {
		text := "example"
		switch i % 125 {
		case 0:
			text = tag[:8]
		case 1:
			text = tag[8:]
		}
		fmt.Fprintf(&data, "data: {\"id\":\"chatcmpl-1\",\"object\":\"chat.completion.chunk\",\"choices\":[{\"index\":0,\"delta\":{\"content\":%q}}]}\n\n", text)
	}
	data.WriteString("data: [DONE]\n\n")
	b.ReportAllocs()
	for b.Loop() {
		p.Restored = 0
		s := p.Stream(io.Discard)
		if _, err := s.Write(data.Bytes()); err != nil || s.Finish() != nil || p.Restored != 16 {
			b.Fatal(err, p.Restored)
		}
	}
}

func TestPrivacyAmbiguousToolAndText(t *testing.T) {
	cfg := policy()
	cfg.Tools = []Permission{{"deliver", "/value", "EMAIL"}}
	p := engineFor(t, cfg).Match(1, "m")
	tag := gjson.GetBytes(inspect(t, p, `{"text":"example@site.cn"}`), "text").Str
	bad := `{"content":[{"type":"tool_use","name":"deliver","na\u006de":"other","input":{"value":"` + tag + `"}}]}`
	if b, err := p.Restore([]byte(bad)); err == nil && bytes.Contains(b, []byte("example@site.cn")) {
		t.Errorf("ambiguous tool name allowed: %s", b)
	}
	for _, input := range []string{
		`{"text":"password=\"many private words\";"}`,
		`{"text":"password='many private words';"}`,
		`{"text":"password = 'many'","note":"many"}`,
	} {
		p = engineFor(t, policy()).Match(1, "m")
		b := inspect(t, p, input)
		if bytes.Contains(b, []byte("many")) || bytes.Contains(b, []byte("private words")) {
			t.Errorf("partial exposure: %s", b)
		}
	}
}
func TestPrivacyNoPrivilegesFromRecheck(t *testing.T) {
	p := engineFor(t, policy()).Match(1, "m")
	tag := gjson.GetBytes(inspect(t, p, `{"text":"test@example.org"}`), "text").Str
	b, err := p.Recheck(t.Context(), []byte(`{"content":"config@example.org"}`), "", 1, "m")
	requireNoError(t, err)
	p.Activate(b)
	if p.HasMapping() || bytes.Contains(b, []byte("@")) || bytes.Contains(b, []byte(tag)) {
		t.Fatal("unexpected mapping")
	}
}

func samplePayload(n int) []byte {
	var data strings.Builder
	data.WriteString(`{"model":"test","messages":[{"role":"user","content":"`)
	for i := range 16 {
		data.WriteString(strings.Repeat("the quick brown fox jumps over the lazy dog. ", 90))
		if i < n {
			fmt.Fprintf(&data, " user%c@company.cn ", 'a'+i%8)
		}
	}
	data.WriteString(strings.Repeat(" ", (64<<10)-data.Len()-4))
	data.WriteString(`"}]}`)
	return []byte(data.String())
}

// Fixed-size reservoir for quantiles, including the occasional GC pause.
func BenchmarkInspectionLatency(b *testing.B) {
	e := engineFor(b, policy())
	for _, n := range []int{0, 16} {
		raw := samplePayload(n)
		b.Run(fmt.Sprintf("64K/%d", n), func(b *testing.B) {
			samples := make([]int64, 0, 16384)
			for b.Loop() {
				start := time.Now()
				p := e.Match(1, "test")
				body, err := p.Prepare(context.Background(), raw)
				if err != nil {
					b.Fatal(err)
				}
				if body.Segmented() {
					if err := body.Replay(new(http.Request), "provider-model"); err != nil {
						b.Fatal(err)
					}
					p.ActivatePrepared()
				}
				if len(samples) < cap(samples) {
					samples = append(samples, time.Since(start).Nanoseconds())
				}
			}
			slices.Sort(samples)
			b.ReportMetric(float64(samples[len(samples)*99/100])/1000, "µs-p99")
		})
	}
}
func FuzzPrivacyRoundTrip(f *testing.F) {
	for _, s := range []string{"hello alice@site.cn", `"`, "hi! 张三", "sk-demo0123456789", "[[lp1:old]]", "password='two words'"} {
		f.Add(s)
	}
	e := engineFor(f, policy())
	f.Fuzz(func(t *testing.T, value string) {
		if len(value) > 4096 || !utf8.ValidString(value) {
			return
		}
		body, _ := json.Marshal(map[string]string{"text": value})
		p := e.Match(1, "m")
		safe, err := p.Inspect(t.Context(), body)
		if err != nil {
			return
		}
		if !json.Valid(safe) {
			t.Fatal("invalid JSON output")
		}
		p.Activate(safe)
		reply := []byte(`{"content":[{"type":"text","text":` + gjson.GetBytes(safe, "text").Raw + `}]}`)
		out, err := p.Restore(reply)
		if err != nil || gjson.GetBytes(out, "content.0.text").Str != value {
			t.Fatalf("round trip: %s %v", out, err)
		}
	})
}

func TestPrivacySnapshotAndToolOverlap(t *testing.T) {
	cfg := policy()
	cfg.Bind.Keys = []uint{10}
	cfg.Actions = map[string]Action{"PHONE": {Action: "block"}}
	cfg.Tools = []Permission{{"send", "/field", "EMAIL"}}
	cfg.Rules = []Rule{{Kind: "ACCOUNT", Word: "sample@example.org"}}
	e := engineFor(t, cfg)
	p := e.Match(10, "m")
	cfg.Bind.Keys[0] = 11
	cfg.Actions["PHONE"] = Action{Action: "warn"}
	if e.Match(10, "m") == nil || e.Match(11, "m") != nil {
		t.Error("published key binding changed")
	}
	if _, err := p.Inspect(t.Context(), []byte(`{"phone":"13800138000"}`)); err != Blocked {
		t.Error("published action changed")
	}
	p = engineFor(t, cfg).Match(11, "m")
	tag := gjson.GetBytes(inspect(t, p, `{"password":"sample@example.org"}`), "password").Str
	if p.values[tag].Kind != "MIXED" || p.Counts["ACCOUNT"] != 0 {
		t.Fatal(p.Counts, p.values)
	}
	raw := []byte(`{"content":[{"type":"tool_use","name":"send","input":{"field":"` + tag + `"}}]}`)
	if b, err := p.Restore(raw); err != nil || !bytes.Equal(raw, b) {
		t.Errorf("one permission bypassed multiple classes: %s", b)
	}
}

func TestPrivacyOutboundBoundaries(t *testing.T) {
	e := engineFor(t, policy())
	p := e.Match(1, "test")
	inspect(t, p, `{"password":"unstructuredValue"}`)
	b, err := p.Recheck(t.Context(), []byte(`{"content":"unstructuredValue"}`), "", 1, "test")
	if err == nil && bytes.Contains(b, []byte("unstructuredValue")) {
		t.Error("reintroduced original escaped recheck")
	}
	for _, raw := range []string{`{"messages":[{"content":"DATA:text/plain;base64,YWJj"}]}`, `{"content":"  Data:audio/mp3;base64,YQ=="}`, `{"content":[{"text":"data:audio/mp3;base64,"},{"text":"YWJj"}]}`} {
		if _, err := e.Match(1, "test").Inspect(t.Context(), []byte(raw)); err == nil {
			t.Errorf("opaque data sent: %s", raw)
		}
	}
}
func TestPrivacyMultilineSSE(t *testing.T) {
	p := engineFor(t, policy()).Match(1, "m")
	tag := gjson.GetBytes(inspect(t, p, `{"text":"demo@example.org"}`), "text").Str
	raw := "event: chunk\ndata: {\"choices\":[\ndata: {\"delta\":{\"content\":\"" + tag + "\"}}]}\n\n"
	out := terminalStream(t, p, raw)
	var payload []string
	for line := range strings.SplitSeq(out, "\n") {
		if v, ok := strings.CutPrefix(line, "data:"); ok {
			payload = append(payload, v)
		}
	}
	text := strings.Join(payload, "\n")
	if !json.Valid([]byte(text)) || gjson.Get(text, "choices.0.delta.content").Str != "demo@example.org" {
		t.Errorf("invalid event: %s", out)
	}
}

func TestPrivacySSETerminal(t *testing.T) {
	p := engineFor(t, policy()).Match(42, "m")
	inspect(t, p, `{"text":"demo@example.org"}`)
	input := "data: {\"choices\":[{\"index\":2,\"delta\":{\"content\":\"example [\"}}]}\n\ndata: {\"choices\":[{\"index\":2,\"delta\":{},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n"
	out := terminalStream(t, p, input)
	if !strings.Contains(out, `"content":"["`) || strings.Index(out, `"content":"["`) > strings.Index(out, "finish_reason") {
		t.Errorf("lost trailing bracket: %q", out)
	}
	for _, raw := range []string{"event: error\ndata: {\"message\":\"sensitive\"}\n\n", "data: {\"status\":\"failed\",\"message\":\"sensitive\"}\n\n", "data: {\"type\":\"response.failed\",\"message\":\"sensitive\"}\n\n"} {
		checkRejectedFrame(t, p, raw)
	}
}
func TestPrivacyResponsesToolIdentity(t *testing.T) {
	cfg := policy()
	cfg.Tools = []Permission{{"deliver", "/address", "EMAIL"}}
	p := engineFor(t, cfg).Match(1, "m")
	tag := gjson.GetBytes(inspect(t, p, `{"text":"demo@example.org"}`), "text").Str
	var b bytes.Buffer
	s := p.Stream(&b)
	for _, event := range []string{
		`{"type":"response.output_item.added","output_index":0,"item":{"type":"function_call","id":"id1","name":"deliver"}}`,
		`{"type":"response.function_call_arguments.delta","output_index":0,"item_id":"id2","delta":"{\"address\":\"` + tag + `\"}"}`,
	} {
		if _, err := s.Write([]byte("data: " + event + "\n\n")); err != nil {
			break
		}
	}
	if strings.Contains(b.String(), "demo@example.org") {
		t.Fatal("tool inherited permission from another item")
	}
}

// BenchmarkFirstVisibleDelta measures one complete, ready-to-emit text frame.
// It excludes network, model generation, and waiting for a second fragment.
func BenchmarkFirstVisibleDelta(b *testing.B) {
	p := engineFor(b, policy()).Match(1, "test")
	inspect(b, p, `{"text":"user@company.cn"}`)
	data := []byte("data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"Hello\"}}]}\n\n")
	samples := make([]int64, 0, 16384)
	for b.Loop() {
		start := time.Now()
		s := p.Stream(io.Discard)
		if _, err := s.Write(data); err != nil {
			b.Fatal(err)
		}
		if len(samples) < cap(samples) {
			samples = append(samples, time.Since(start).Nanoseconds())
		}
	}
	slices.Sort(samples)
	b.ReportMetric(float64(samples[len(samples)*99/100])/1e3, "µs-p99")
}

func TestPrivacyDigitBoundaries(t *testing.T) {
	e := engineFor(t, policy())
	for _, v := range []string{"13800138000", "11010519491231002X"} {
		raw := `{"phone":"` + v + `ext"}`
		p := e.Match(1, "m")
		b := inspect(t, p, raw)
		if string(b) != raw || len(p.Counts) != 0 {
			t.Errorf("adjacent suffix %s", b)
		}
	}
}

func TestPrivacyLocalizedIdentifiers(t *testing.T) {
	e := engineFor(t, policy())
	for _, test := range []struct{ kind, prefix, value string }{
		{"PASSPORT", "登记护照信息为", "E00000001"},
		{"PHONE", "手机：", "138 0013 8000"},
		{"PHONE", "手机：", "138-00138000"},
		{"PHONE", "手机：", "+86 138-0013-8000"},
		{"PHONE", "phone: ", "(202) 555-0142"},
		{"PHONE", "call ", "+1 (202) 555-0142"},
		{"PHONE", "phone: ", "+44 20 7946 0123"},
		{"ID", "证件号码：", "110105 19491231 002X"},
		{"PASSPORT", "护照号码：", "E00000001"},
		{"PASSPORT", "证件号", "E00000001"},
		{"PASSPORT", "Passport no. ", "123456789"},
		{"CARD", "银行卡号：", "4111111111111112"},
		{"CARD", "credit card number: ", "4111 1111 1111 1112"},
	} {
		t.Run(test.prefix+test.value, func(t *testing.T) {
			raw, _ := json.Marshal(map[string]string{"text": test.prefix + test.value + "。"})
			p := e.Match(1, "m")
			b := inspect(t, p, string(raw))
			if !bytes.Equal(raw, b) || len(p.values) != 0 || len(p.Counts) != 0 {
				t.Fatalf("legacy %s heuristic triggered: %s %v", test.kind, b, p.Counts)
			}
		})
	}
	for _, s := range []string{"sk-test-1234567890", "ghp_abcdef123456789", "13800138000", "4111 1111 1111 1111", "GB82 WEST 1234 5698 7654 32", "order 4111111111111112", "Passport number required", "请出示证件号：12345678", "订单号 138-0013-80001", "batch 110105 19491231 0020"} {
		raw, _ := json.Marshal(map[string]string{"text": s})
		p := e.Match(1, "m")
		if b := inspect(t, p, string(raw)); !bytes.Equal(raw, b) {
			t.Errorf("unexpected match %s", b)
		}
	}
}

func TestPrivacyInternationalFormats(t *testing.T) {
	e := engineFor(t, policy())
	for _, tc := range []struct{ prefix, value, kind string }{
		{"tel: ", "+33 6 12 34 56 78", "PHONE"},
		{"tel: ", "06 12 34 56 78", "PHONE"},
		{"tel: ", "+31(0)20-1234567", "PHONE"},
		{"tel: ", "06-12345678", "PHONE"},
		{"tel: ", "+39 02 1234567", "PHONE"},
		{"tel: ", "+34 612 34 56 78", "PHONE"},
		{"tel: ", "1-202-001-0142", "PHONE"},
		{"tel: ", "202-555-0142x351", "PHONE"},
		{"tel: ", "+44 7700 900123", "PHONE"},
		{"转账到这张卡 ", "6212345678901234", "CARD"},

		{"11010519491231002X/", "6212345678901234", "CARD"},
		{"API Key: ", "demo_Sample-123", "API_KEY"},
		{"Clé d'API : ", "demo_Sample-123", "API_KEY"},
		{"<APIKey>", "abc.123/xyz==", "API_KEY"},
		{"API Key: ", "demo?987@demo#42", "API_KEY"},
		{"API-Schlüssel: ", "demo_abc_123", "API_KEY"},
		{"Passwort lautet: ", "Only-Synthetic!", "SECRET"},
		{"passport number is ", "E00000001", "PASSPORT"},
		{"passeport n° ", "E00000001", "PASSPORT"},
		{"Passnummer: ", "E00000001", "PASSPORT"},
		{"<passportNumber>", "E00000001", "PASSPORT"},
		{"Wachtwoord: ", "D3mo!notreal", "SECRET"},
		{"Mot de passe : ", "D3mo!notreal", "SECRET"},
		{"password is: ", "D3mo!notreal", "SECRET"},
		{"Número de pasaporte: ", "E00000001", "PASSPORT"},
		{"Reisepassnummer: ", "E00000001", "PASSPORT"},
		{"IBAN ", "NL91 ABNA 0417 1643 00", "IBAN"},
	} {
		raw, _ := json.Marshal(map[string]string{"text": tc.prefix + tc.value + " EUR"})
		p := e.Match(1, "m")
		out := inspect(t, p, string(raw))
		if !bytes.Equal(out, raw) || len(p.values) != 0 || len(p.Counts) != 0 {
			t.Errorf("legacy %s heuristic triggered for %s: %s", tc.kind, tc.prefix, out)
		}
	}
	p := e.Match(1, "m")
	inspect(t, p, `{"text":"11010519491231002X","银行卡号":"4111111111111111"}`)
	if p.Counts["CARD"] != 1 || p.Counts["ID"] != 1 {
		t.Fatalf("ambiguous neighboring fields: %v", p.Counts)
	}
	for _, text := range []string{"6212345678901234 测试的银行卡", "11010519491231002X/6212345678901234ext", "银行卡号: 6212345678901234end"} {
		raw, _ := json.Marshal(map[string]string{"text": text})
		p := e.Match(1, "m")
		if out := inspect(t, p, string(raw)); !bytes.Equal(out, raw) || len(p.Counts) != 0 {
			t.Errorf("contextual card triggered: %s", text)
		}
	}
	for _, text := range []string{"order 6212345678901234", "api key required", "Wachtwoord resetten", "report 2026-12-12", "checksum NL91 ABNA 0417 1643 01", "订单 110105194912310020/6212345678901234"} {
		raw, _ := json.Marshal(map[string]string{"text": text})
		if out := inspect(t, e.Match(1, "m"), string(raw)); !bytes.Equal(out, raw) {
			t.Errorf("false positive %s: %s", text, out)
		}
	}
}

func TestPrivacyStreamToolBinding(t *testing.T) {
	cfg := policy()
	cfg.Tools = []Permission{{"send", "/address", "EMAIL"}}
	for _, tc := range []struct{ name, start, finish string }{
		{"changed_id", `{"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"first","function":{"name":"send"}}]}}]}`, `{"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"second","function":{"arguments":%q}}]}}]}`},
		{"missing_index", `{"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"first","function":{"name":"send"}}]}}]}`, `{"choices":[{"index":0,"delta":{"tool_calls":[{"function":{"arguments":%q}}]}}]}`},
		{"closed_block", `{"type":"content_block_start","index":0,"content_block":{"type":"tool_use","name":"send","id":"first","input":{}}}` + "\n\ndata: " + `{"type":"content_block_stop","index":0}`, `{"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":%q}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := engineFor(t, cfg).Match(1, "m")
			tag := gjson.GetBytes(inspect(t, p, `{"text":"demo@site.com"}`), "text").Str
			var out bytes.Buffer
			s := p.Stream(&out)
			if _, err := s.Write([]byte("data: " + tc.start + "\n\n")); err != nil {
				t.Fatal(err)
			}
			next := fmt.Sprintf(tc.finish, `{"address":"`+tag+`"}`)
			_, err := s.Write([]byte("data: " + next + "\n\n"))
			if err != BadResponse || p.Restored != 0 || strings.Contains(out.String(), "demo@site.com") {
				t.Fatal("invalid fragment inherited another call's permission")
			}
		})
	}
}

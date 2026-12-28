package privacy

import (
	"bytes"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/tidwall/gjson"
)

func restoreContent(t *testing.T, p *Plan, content string) string {
	t.Helper()
	raw := mustJSON(t, map[string]any{
		"choices": []any{map[string]any{"message": map[string]string{"content": content}}},
	})
	out, err := p.Restore(raw)
	if err != nil {
		t.Fatalf("restore %q: %v", content, err)
	}
	return gjson.GetBytes(out, "choices.0.message.content").Str
}

func activePair(t *testing.T) (*Plan, string, string) {
	t.Helper()
	p := engineFor(t, policy()).Match(1, "m")
	inspect(t, p, `{"a":"alice@example.org","b":"bob@example.org"}`)
	ta, tb := p.copies["alice@example.org"].tag, p.copies["bob@example.org"].tag
	if !strings.HasPrefix(ta, Prefix) || !strings.HasPrefix(tb, Prefix) || ta == tb {
		t.Fatal("missing or identical tags")
	}
	return p, ta, tb
}

func TestRestoreEquivalenceCountsAndBounds(t *testing.T) {
	p, ta, tb := activePair(t)
	va, vb := "alice@example.org", "bob@example.org"
	for _, tc := range []struct{ name, text, want string }{
		{"adjacent", ta + tb, va + vb},
		{"brackets", "[[[[" + ta + "]] [" + tb + "]", "[[[[" + va + "]] [" + vb + "]"},
		{"unknown", "[[lp1:NOPE:xxx]] " + ta, "[[lp1:NOPE:xxx]] " + va},
		{"incomplete lookalike", "[[lp1:oops " + ta + "!", "[[lp1:oops " + va + "!"},
		{"nested prefixes", "[[lp1:x [[lp1:y " + ta + tb, "[[lp1:x [[lp1:y " + va + vb},
		{"unicode prose", "前🙂 [[lp1:⁇ " + ta + " 中 " + tb + " 后", "前🙂 [[lp1:⁇ " + va + " 中 " + vb + " 后"},
	} {
		if got := restoreContent(t, p, tc.text); got != tc.want {
			t.Errorf("%s: got %q, want %q", tc.name, got, tc.want)
		}
	}
	for _, pad := range []int{0, 1, 83, 84, 120} {
		text := "[[lp1:" + strings.Repeat("x", pad) + ta
		want := "[[lp1:" + strings.Repeat("x", pad) + va
		if got := restoreContent(t, p, text); got != want {
			t.Errorf("incomplete prefix pad=%d: got %q, want %q", pad, got, want)
		}
	}
	p.Restored, p.Missing = 0, 0
	if got := restoreContent(t, p, ta+" [[lp1:NOPE]] "+tb); got != va+" [[lp1:NOPE]] "+vb || p.Restored != 2 || p.Missing != 1 {
		t.Fatalf("counts: %q restored=%d missing=%d", got, p.Restored, p.Missing)
	}
	p.Restored, p.Missing = 0, 0
	if got := restoreContent(t, p, "[[lp1:oops "+ta); got != "[[lp1:oops "+va || p.Restored != 1 || p.Missing != 0 {
		t.Fatalf("nested counts: %q restored=%d missing=%d", got, p.Restored, p.Missing)
	}
	p.Activate([]byte(`{"x":"` + ta + `"}`))
	if got := restoreContent(t, p, "active="+ta+" inactive="+tb); got != "active="+va+" inactive="+tb {
		t.Fatalf("active-only restore: %q", got)
	}
}

func escapedFixture(t *testing.T, value string) (*Plan, string, string) {
	t.Helper()
	raw := mustJSON(t, map[string]string{"password": value})
	p := engineFor(t, policy()).Match(1, "m")
	sent := inspect(t, p, string(raw))
	tag := gjson.GetBytes(sent, "password").Str
	if !strings.HasPrefix(tag, Prefix) || p.values[tag].Value != value {
		t.Fatalf("unicode secret not masked: %s", sent)
	}
	var escaped strings.Builder
	for i := 0; i < len(tag); i++ {
		fmt.Fprintf(&escaped, `\u%04x`, tag[i])
	}
	return p, tag, escaped.String()
}

func TestRestoreEscapesAndUnicodeValue(t *testing.T) {
	const value = "秘密\"<\\>&😀\t"
	p, tag, escaped := escapedFixture(t, value)
	content := "前😀 [" + tag + "] 后"
	rawReply := mustJSON(t, map[string]any{
		"choices": []any{map[string]any{"message": map[string]string{"content": content}}},
	})
	rawReply = bytes.Replace(rawReply, []byte(tag), []byte(escaped), 1)
	out, err := p.Restore(rawReply)
	requireNoError(t, err)
	if got, want := gjson.GetBytes(out, "choices.0.message.content").Str, "前😀 ["+value+"] 后"; got != want {
		t.Fatalf("escaped restore: got %q, want %q", got, want)
	}
}

func TestRestoreLimits(t *testing.T) {
	const tag = Prefix + "EMAIL:limittag]]"
	big := strings.Repeat("x", MaxBodyBytes+1)
	p := &Plan{RestoreText: true, active: map[string]secret{tag: {Value: big}}}
	if _, err := p.expand("pre " + tag); err != Limit || p.Restored != 0 {
		t.Fatalf("expected Limit without count, got %v restored=%d", err, p.Restored)
	}
	const tag2 = Prefix + "EMAIL:limittag2]]"
	p = &Plan{RestoreText: true, active: map[string]secret{tag2: {Value: big[:MaxBodyBytes]}}}
	if _, err := p.expand(tag2 + "tail"); err != Limit {
		t.Fatalf("expected trailing Limit, got %v", err)
	}
	body := make([]byte, MaxBodyBytes+1)
	body[0] = '{'
	if _, err := p.Restore(body); err != BadResponse {
		t.Fatalf("oversized body: expected BadResponse, got %v", err)
	}
}

func splitRunes(s string, n int) []string {
	var parts []string
	for chunk := range slices.Chunk([]rune(s), n) {
		parts = append(parts, string(chunk))
	}
	return parts
}

func ssePayload(index int, field, text string) string {
	payload, _ := json.Marshal(map[string]any{
		"choices": []any{map[string]any{"index": index, "delta": map[string]string{field: text}}},
	})
	return string(payload)
}

func sseChoice(index int, field, text, nl string) string {
	return "data: " + ssePayload(index, field, text) + nl + nl
}

// Decode the wire output independently of the production SSE framer.
// Multiple data lines in one event form a single JSON document.
func sseFrames(t *testing.T, raw string) []gjson.Result {
	t.Helper()
	raw = strings.ReplaceAll(strings.ReplaceAll(raw, "\r\n", "\n"), "\r", "\n")
	var frames []gjson.Result
	for frame := range strings.SplitSeq(raw, "\n\n") {
		var data []string
		for line := range strings.SplitSeq(frame, "\n") {
			if v, ok := strings.CutPrefix(line, "data:"); ok {
				data = append(data, strings.TrimPrefix(v, " "))
			}
		}
		payload := strings.Join(data, "\n")
		if payload == "" || payload == "[DONE]" {
			continue
		}
		if !gjson.Valid(payload) {
			t.Fatalf("invalid SSE payload: %q", payload)
		}
		frames = append(frames, gjson.Parse(payload))
	}
	return frames
}

func chatLanes(frames []gjson.Result) map[string]string {
	out := make(map[string]string)
	for _, frame := range frames {
		frame.Get("choices").ForEach(func(_, ch gjson.Result) bool {
			idx := ch.Get("index").Int()
			d := ch.Get("delta")
			if c := d.Get("content"); c.Type == gjson.String {
				out[fmt.Sprintf("c%d", idx)] += c.Str
			}
			if r := d.Get("refusal"); r.Type == gjson.String {
				out[fmt.Sprintf("c%dr", idx)] += r.Str
			}
			return true
		})
	}
	return out
}

type countWriter struct {
	bytes.Buffer
	writes int
}

func (w *countWriter) Write(p []byte) (int, error) {
	w.writes++
	return w.Buffer.Write(p)
}

func runSSE(p *Plan, chunks ...string) (string, int, error) {
	var out countWriter
	s := p.Stream(&out)
	for _, chunk := range chunks {
		if _, err := s.Write([]byte(chunk)); err != nil {
			return out.String(), out.writes, err
		}
	}
	err := s.Finish()
	return out.String(), out.writes, err
}

func checkSSE(t *testing.T, p *Plan, name string, writes int, want map[string]string, chunks ...string) {
	t.Helper()
	out, n, err := runSSE(p, chunks...)
	if err != nil || writes >= 0 && n != writes {
		t.Fatalf("%s: writes=%d err=%v", name, n, err)
	}
	got := chatLanes(sseFrames(t, out))
	for lane, exp := range want {
		if got[lane] != exp {
			t.Fatalf("%s lane %s: got %q, want %q", name, lane, got[lane], exp)
		}
	}
}

func cutSSE(raw string, k int) []string {
	if k == len(raw) {
		return []string{raw}
	}
	return []string{raw[:k], raw[k:]}
}

func checkSSESplits(t *testing.T, p *Plan, raw string, writes int, want map[string]string, sizes ...int) {
	t.Helper()
	for k := 0; k <= len(raw); k++ {
		checkSSE(t, p, fmt.Sprintf("cut-%d", k), writes, want, cutSSE(raw, k)...)
	}
	for _, size := range sizes {
		var chunks []string
		for i := 0; i < len(raw); i += size {
			chunks = append(chunks, raw[i:min(len(raw), i+size)])
		}
		checkSSE(t, p, fmt.Sprintf("chunk-%d", size), writes, want, chunks...)
	}
}

func TestRestoreSSEMultiLaneSplits(t *testing.T) {
	p, ta, tb := activePair(t)
	va, vb := "alice@example.org", "bob@example.org"
	want := map[string]string{
		"c0":  "前 [[lp1:bad " + va + " 中 " + vb + " 后",
		"c0r": "拒绝 " + vb + "!",
		"c1":  "😀 " + va + vb + " [[[[" + va + "]] [[lp1:" + strings.Repeat("x", 40) + va,
	}
	type lane struct {
		index int
		field string
		parts []string
	}
	ls := []lane{
		{0, "content", splitRunes("前 [[lp1:bad "+ta+" 中 "+tb+" 后", 60)},
		{0, "refusal", splitRunes("拒绝 "+tb+"!", 20)},
		{1, "content", splitRunes("😀 "+ta+tb+" [[[["+ta+"]] [[lp1:"+strings.Repeat("x", 40)+ta, 20)},
	}
	var raw strings.Builder
	for i := 0; ; i++ {
		before := raw.Len()
		for _, l := range ls {
			if i < len(l.parts) {
				raw.WriteString(sseChoice(l.index, l.field, l.parts[i], "\n"))
			}
		}
		if raw.Len() == before {
			break
		}
	}
	raw.WriteString("data: [DONE]\n\n")
	checkSSESplits(t, p, raw.String(), -1, want, 1, 5, 17)
}

func TestRestoreSSEDeltaSplitsAndTails(t *testing.T) {
	p, ta, tb := activePair(t)
	va, vb := "alice@example.org", "bob@example.org"
	// Interleave another choice at every tag split, one wire byte per write.
	for i := 0; i <= len(ta); i++ {
		raw := sseChoice(0, "content", "hello "+ta[:i], "\r\n") + sseChoice(1, "content", "world", "\r\n") +
			sseChoice(0, "content", ta[i:]+"!", "\r\n") + "data: [DONE]\n\n"
		out, _, err := runSSE(p, strings.Split(raw, "")...)
		if err != nil || strings.Count(out, va) != 1 || strings.Contains(out, Prefix) || chatLanes(sseFrames(t, out))["c1"] != "world" {
			t.Fatalf("split %d: %v %s", i, err, out)
		}
	}
	text := "引言🙂 [[lp1:x " + ta + tb + " [" + ta + "] 尾巴"
	want := "引言🙂 [[lp1:x " + va + vb + " [" + va + "] 尾巴"
	runes := []rune(text)
	for i := 0; i <= len(runes); i++ {
		raw := sseChoice(0, "content", string(runes[:i]), "\n") +
			sseChoice(0, "content", string(runes[i:]), "\n") + "data: [DONE]\n\n"
		checkSSE(t, p, fmt.Sprintf("delta-%d", i), -1, map[string]string{"c0": want}, raw)
	}
	var pieces strings.Builder
	for _, piece := range []string{"前缀 [[lp1:", ta[:5], ta[5:], tb[:1], tb[1:], "[[lp1:oops ", ta, " 末尾"} {
		pieces.WriteString(sseChoice(0, "content", piece, "\n"))
	}
	pieces.WriteString("data: [DONE]\n\n")
	checkSSE(t, p, "pieces", -1, map[string]string{"c0": "前缀 [[lp1:" + va + vb + "[[lp1:oops " + va + " 末尾"}, pieces.String())
	for _, tail := range []string{"[", "[[lp1:NOPE"} {
		raw := sseChoice(0, "content", "keep "+tail, "\n")
		checkSSE(t, p, "tail-"+tail, -1, map[string]string{"c0": "keep " + tail}, raw)
	}
	raw := sseChoice(0, "content", "[[lp1:bad "+ta, "\n")
	checkSSE(t, p, "finish-lookalike", -1, map[string]string{"c0": "[[lp1:bad " + va}, raw)
}

func TestRestoreSSELineEndings(t *testing.T) {
	const value = "秘密\"<\\>&😀"
	p, tag, escaped := escapedFixture(t, value)
	payload := mustJSON(t, map[string]any{
		"choices": []any{map[string]any{"index": 0, "delta": map[string]string{"content": "前 " + tag + " 后"}}},
	})
	payload = bytes.Replace(payload, []byte(tag), []byte(escaped), 1)
	want := map[string]string{"c0": "前 " + value + " 后"}
	for _, nl := range []string{"\n", "\r\n", "\r"} {
		stream := "data: " + string(payload) + nl + nl + "data: [DONE]" + nl + nl
		checkSSESplits(t, p, stream, 2, want, 1, 2, 3, 7)
		multiline := "event: chunk" + nl + strings.Replace(stream, `"choices":`, `"choices":`+nl+"data: ", 1)
		checkSSE(t, p, "multiline", 2, want, multiline)
		rawErr := "event: error" + nl + `data: {"x":"secret"}` + nl + nl
		out, _, err := runSSE(p, rawErr)
		if err != BadResponse || out != "" {
			t.Fatalf("%q error event forwarded: %v %q", nl, err, out)
		}
	}
}

func TestRestoreSSEPassthroughBytes(t *testing.T) {
	p := engineFor(t, policy()).Match(1, "m")
	for _, input := range []string{
		"data: {\"x\":1}\n\n",
		"data: {\"x\":1}\r\n\r\n",
		"data: {\"x\":1}\r\r",
	} {
		for k := 0; k <= len(input); k++ {
			out, _, err := runSSE(p, cutSSE(input, k)...)
			if err != nil || out != input {
				t.Fatalf("%q split %d: got %q, err=%v", input, k, out, err)
			}
		}
	}
}

func TestRestoreSSELimitAndEOF(t *testing.T) {
	p := engineFor(t, policy()).Match(1, "m")
	const limit = 1 << 20
	prefix, suffix := `data: {"x":"`, `"}`
	for _, nl := range []string{"\n", "\r\n", "\r"} {
		n := limit - 2*len(nl) - len(prefix) - len(suffix)
		exact := prefix + strings.Repeat("a", n) + suffix + nl + nl
		over := prefix + strings.Repeat("a", n+1) + suffix + nl + nl
		for _, split := range []int{0, 1} {
			out, _, err := runSSE(p, cutSSE(exact, len(exact)-split)...)
			if err != nil || out == "" {
				t.Fatalf("%q exact limit split=%d: %v len=%d", nl, split, err, len(out))
			}
			var dst bytes.Buffer
			s := p.Stream(&dst)
			last := over
			if split != 0 {
				_, err = s.Write([]byte(over[:len(over)-split]))
				requireNoError(t, err)
				last = over[len(over)-split:]
			}
			if _, err := s.Write([]byte(last)); err != Limit {
				t.Fatalf("%q over limit split=%d: %v", nl, split, err)
			}
		}
	}
	p, ta := terminalPlan(t)
	for _, nl := range []string{"\n", "\r\n", "\r"} {
		var out bytes.Buffer
		s := p.Stream(&out)
		if _, err := s.Write([]byte("data: " + ssePayload(0, "content", ta) + nl)); err != nil {
			t.Fatalf("%q eof write: %v", nl, err)
		}
		if err := s.Finish(); err != BadResponse || out.Len() != 0 {
			t.Fatalf("%q eof without blank line: %v %q", nl, err, out.String())
		}
	}
}

func TestRestoreStreamMissingCounts(t *testing.T) {
	const (
		value   = "alice@example.org"
		unknown = Prefix + "NOPE:complete]]"
		partial = Prefix + "NOPE:partial"
	)
	shapes := []struct{ lane, prefix string }{{"c0", "A " + value + " "}, {"c0r", "R "}, {"c1", "B " + value + " "}}
	want := map[string]string{}
	for _, s := range shapes {
		want[s.lane] = s.prefix + unknown + " " + partial
	}
	build := func(ta string) (map[string]string, string, string) {
		masked, prefix := map[string]string{}, map[string]string{}
		for _, s := range shapes {
			prefix[s.lane] = strings.Replace(s.prefix, value, ta, 1)
			masked[s.lane] = prefix[s.lane] + unknown + " " + partial
		}
		payload := fmt.Sprintf(`{"choices":[{"index":0,"message":{"content":%q,"refusal":%q}},{"index":1,"message":{"content":%q}}]}`, masked["c0"], masked["c0r"], masked["c1"])
		half := len(unknown) / 2
		stream := fmt.Sprintf(`data: {"choices":[{"index":0,"delta":{"content":%q,"refusal":%q}},{"index":1,"delta":{"content":%q}}]}`+"\n\n"+
			`data: {"choices":[{"index":0,"delta":{"content":%q,"refusal":%q},"finish_reason":"stop"},{"index":1,"delta":{"content":%q},"finish_reason":"stop"}]}`+"\n\n"+`data: [DONE]`+"\n\n",
			prefix["c0"]+unknown[:half], prefix["c0r"]+unknown[:half], prefix["c1"]+unknown[:half],
			unknown[half:]+" "+partial, unknown[half:]+" "+partial, unknown[half:]+" "+partial)
		return masked, payload, stream
	}
	for _, tc := range []struct {
		name              string
		restore           bool
		restored, missing int
	}{
		{"stream equals ordinary", true, 2, 3},
		{"no restore", false, 0, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, ta := terminalPlan(t)
			masked, payload, stream := build(ta)
			expected := want
			if !tc.restore {
				p.RestoreText = false
				expected = masked
			}
			p.Restored, p.Missing = 0, 0
			out, err := p.Restore([]byte(payload))
			if err != nil || p.Restored != tc.restored || p.Missing != tc.missing {
				t.Fatalf("ordinary err=%v restored=%d missing=%d", err, p.Restored, p.Missing)
			}
			p.Restored, p.Missing = 0, 0
			lanes := chatLanes(sseFrames(t, terminalStream(t, p, stream)))
			for lane, path := range map[string]string{"c0": "0.message.content", "c0r": "0.message.refusal", "c1": "1.message.content"} {
				ordinary := gjson.GetBytes(out, "choices."+path).Str
				if ordinary != expected[lane] || lanes[lane] != expected[lane] {
					t.Fatalf("lane %s: ordinary=%q stream=%q want=%q", lane, ordinary, lanes[lane], expected[lane])
				}
			}
			if p.Restored != tc.restored || p.Missing != tc.missing {
				t.Fatalf("stream restored=%d missing=%d", p.Restored, p.Missing)
			}
		})
	}
	t.Run("incomplete tail at end", func(t *testing.T) {
		p, _ := terminalPlan(t)
		out := terminalStream(t, p, sseChoice(0, "content", "keep "+partial, "\n")+"data: [DONE]\n\n")
		if got := chatLanes(sseFrames(t, out))["c0"]; got != "keep "+partial || p.Missing != 0 {
			t.Fatalf("c0=%q missing=%d", got, p.Missing)
		}
	})
}

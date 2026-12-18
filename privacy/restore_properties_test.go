package privacy

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/tidwall/gjson"
)

func restoreFixture(t *testing.T, doc map[string]string) (*Plan, map[string]string) {
	t.Helper()
	raw, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	p := engineFor(t, policy()).Match(1, "m")
	out := inspect(t, p, string(raw))
	tags := make(map[string]string, len(doc))
	for key := range doc {
		tag := gjson.GetBytes(out, key).Str
		if !strings.HasPrefix(tag, Prefix) {
			t.Fatalf("%s not masked: %s", key, out)
		}
		tags[key] = tag
	}
	return p, tags
}

func restoreContent(t *testing.T, p *Plan, content string) string {
	t.Helper()
	raw, err := json.Marshal(map[string]any{
		"choices": []any{map[string]any{"message": map[string]string{"content": content}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	out, err := p.Restore(raw)
	if err != nil {
		t.Fatalf("restore %q: %v", content, err)
	}
	return gjson.GetBytes(out, "choices.0.message.content").Str
}

func TestRestoreEquivalenceCountsAndBounds(t *testing.T) {
	p, tags := restoreFixture(t, map[string]string{"a": "alice@example.org", "b": "bob@example.org"})
	ta, tb := tags["a"], tags["b"]
	va, vb := "alice@example.org", "bob@example.org"
	p.Activate([]byte(`{"x":"` + ta + `","y":"` + tb + `"}`))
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

func TestRestoreEscapesAndUnicodeValue(t *testing.T) {
	const value = "秘密\"<\\>&😀\t"
	raw, err := json.Marshal(map[string]string{"password": value})
	if err != nil {
		t.Fatal(err)
	}
	p := engineFor(t, policy()).Match(1, "m")
	sent := inspect(t, p, string(raw))
	tag := gjson.GetBytes(sent, "password").Str
	if !strings.HasPrefix(tag, Prefix) || p.values[tag].Value != value {
		t.Fatalf("unicode secret not masked: %s", sent)
	}
	p.Activate(sent)
	var escaped strings.Builder
	for i := 0; i < len(tag); i++ {
		fmt.Fprintf(&escaped, `\u%04x`, tag[i])
	}
	content := "前😀 [" + tag + "] 后"
	rawReply, err := json.Marshal(map[string]any{
		"choices": []any{map[string]any{"message": map[string]string{"content": content}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	rawReply = bytes.Replace(rawReply, []byte(tag), []byte(escaped.String()), 1)
	out, err := p.Restore(rawReply)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := gjson.GetBytes(out, "choices.0.message.content").Str, "前😀 ["+value+"] 后"; got != want {
		t.Fatalf("escaped restore: got %q, want %q", got, want)
	}
}

func TestRestoreLimits(t *testing.T) {
	const tag = Prefix + "EMAIL:limittag]]"
	big := strings.Repeat("x", maxBody+1)
	p := &Plan{RestoreText: true, active: map[string]secret{tag: {Value: big}}}
	if _, err := p.expand("pre " + tag); err != Limit || p.Restored != 0 {
		t.Fatalf("expected Limit without count, got %v restored=%d", err, p.Restored)
	}
	const tag2 = Prefix + "EMAIL:limittag2]]"
	p = &Plan{RestoreText: true, active: map[string]secret{tag2: {Value: big[:maxBody]}}}
	if _, err := p.expand(tag2 + "tail"); err != Limit {
		t.Fatalf("expected trailing Limit, got %v", err)
	}
	body := make([]byte, maxBody+1)
	body[0] = '{'
	if _, err := p.Restore(body); err != BadResponse {
		t.Fatalf("oversized body: expected BadResponse, got %v", err)
	}
}

func splitRunes(s string, n int) []string {
	var parts []string
	var cur strings.Builder
	count := 0
	for _, r := range s {
		cur.WriteRune(r)
		if count++; count >= n {
			parts = append(parts, cur.String())
			cur.Reset()
			count = 0
		}
	}
	if cur.Len() > 0 {
		parts = append(parts, cur.String())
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

func parseSSELanes(raw string) map[string]string {
	raw = strings.ReplaceAll(strings.ReplaceAll(raw, "\r\n", "\n"), "\r", "\n")
	out := make(map[string]string)
	for _, frame := range strings.Split(raw, "\n\n") {
		var data []string
		for _, line := range strings.Split(frame, "\n") {
			if v, ok := strings.CutPrefix(line, "data:"); ok {
				data = append(data, strings.TrimPrefix(v, " "))
			}
		}
		payload := strings.Join(data, "\n")
		if payload == "" || payload == "[DONE]" {
			continue
		}
		gjson.Parse(payload).Get("choices").ForEach(func(_, ch gjson.Result) bool {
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

func runSSE(p *Plan, write func(*Stream) error) (string, int, error) {
	var out countWriter
	s := p.Stream(&out)
	if err := write(s); err != nil {
		return out.String(), out.writes, err
	}
	err := s.Finish()
	return out.String(), out.writes, err
}

func checkSSE(t *testing.T, p *Plan, name string, writes int, want map[string]string, write func(*Stream) error) {
	t.Helper()
	out, n, err := runSSE(p, write)
	if err != nil || writes >= 0 && n != writes {
		t.Fatalf("%s: writes=%d err=%v", name, n, err)
	}
	got := parseSSELanes(out)
	for lane, exp := range want {
		if got[lane] != exp {
			t.Fatalf("%s lane %s: got %q, want %q", name, lane, got[lane], exp)
		}
	}
}

func TestRestoreSSEMultiLaneSplits(t *testing.T) {
	p, tags := restoreFixture(t, map[string]string{"a": "alice@example.org", "b": "bob@example.org"})
	ta, tb := tags["a"], tags["b"]
	va, vb := "alice@example.org", "bob@example.org"
	p.Activate([]byte(`{"x":"` + ta + `","y":"` + tb + `"}`))
	want := map[string]string{
		"c0":  "前 [[lp1:bad " + va + " 中 " + vb + " 后",
		"c0r": "拒绝 " + vb + "!",
		"c1":  "😀 " + va + vb + " [[[[" + va + "]] [[lp1:" + strings.Repeat("x", 40) + va,
	}
	type lane struct {
		index           int
		field, id, text string
		size            int
	}
	ls := []lane{
		{0, "content", "c0", "前 [[lp1:bad " + ta + " 中 " + tb + " 后", 60},
		{0, "refusal", "c0r", "拒绝 " + tb + "!", 20},
		{1, "content", "c1", "😀 " + ta + tb + " [[[[" + ta + "]] [[lp1:" + strings.Repeat("x", 40) + ta, 20},
	}
	parts := make([][]string, len(ls))
	for i, l := range ls {
		parts[i] = splitRunes(l.text, l.size)
	}
	var raw strings.Builder
	for more := true; more; {
		more = false
		for i, l := range ls {
			if len(parts[i]) > 0 {
				raw.WriteString(sseChoice(l.index, l.field, parts[i][0], "\n"))
				parts[i] = parts[i][1:]
				more = true
			}
		}
	}
	raw.WriteString("data: [DONE]\n\n")
	stream := raw.String()
	for k := 0; k <= len(stream); k++ {
		k := k
		checkSSE(t, p, fmt.Sprintf("cut-%d", k), -1, want, func(s *Stream) error {
			if _, err := s.Write([]byte(stream[:k])); err != nil {
				return err
			}
			if k < len(stream) {
				_, err := s.Write([]byte(stream[k:]))
				return err
			}
			return nil
		})
	}
	for _, chunk := range []int{1, 5, 17} {
		chunk := chunk
		checkSSE(t, p, fmt.Sprintf("chunk-%d", chunk), -1, want, func(s *Stream) error {
			for i := 0; i < len(stream); i += chunk {
				if _, err := s.Write([]byte(stream[i:min(len(stream), i+chunk)])); err != nil {
					return err
				}
			}
			return nil
		})
	}
}

func TestRestoreSSEDeltaSplitsAndTails(t *testing.T) {
	p, tags := restoreFixture(t, map[string]string{"a": "alice@example.org", "b": "bob@example.org"})
	ta, tb := tags["a"], tags["b"]
	va, vb := "alice@example.org", "bob@example.org"
	p.Activate([]byte(`{"x":"` + ta + `","y":"` + tb + `"}`))
	text := "引言🙂 [[lp1:x " + ta + tb + " [" + ta + "] 尾巴"
	want := "引言🙂 [[lp1:x " + va + vb + " [" + va + "] 尾巴"
	runes := []rune(text)
	for i := 0; i <= len(runes); i++ {
		raw := sseChoice(0, "content", string(runes[:i]), "\n") +
			sseChoice(0, "content", string(runes[i:]), "\n") + "data: [DONE]\n\n"
		checkSSE(t, p, fmt.Sprintf("delta-%d", i), -1, map[string]string{"c0": want},
			func(s *Stream) error { _, err := s.Write([]byte(raw)); return err })
	}
	var pieces strings.Builder
	for _, piece := range []string{"前缀 [[lp1:", ta[:5], ta[5:], tb[:1], tb[1:], "[[lp1:oops ", ta, " 末尾"} {
		pieces.WriteString(sseChoice(0, "content", piece, "\n"))
	}
	pieces.WriteString("data: [DONE]\n\n")
	checkSSE(t, p, "pieces", -1, map[string]string{"c0": "前缀 [[lp1:" + va + vb + "[[lp1:oops " + va + " 末尾"},
		func(s *Stream) error { _, err := s.Write([]byte(pieces.String())); return err })
	for _, tail := range []string{"[", "[[lp1:NOPE"} {
		raw := sseChoice(0, "content", "keep "+tail, "\n")
		checkSSE(t, p, "tail-"+tail, -1, map[string]string{"c0": "keep " + tail},
			func(s *Stream) error { _, err := s.Write([]byte(raw)); return err })
	}
	raw := sseChoice(0, "content", "[[lp1:bad "+ta, "\n")
	checkSSE(t, p, "finish-lookalike", -1, map[string]string{"c0": "[[lp1:bad " + va},
		func(s *Stream) error { _, err := s.Write([]byte(raw)); return err })
}

func TestRestoreSSELineEndings(t *testing.T) {
	const value = "秘密\"<\\>&😀"
	raw, err := json.Marshal(map[string]string{"password": value})
	if err != nil {
		t.Fatal(err)
	}
	p := engineFor(t, policy()).Match(1, "m")
	sent := inspect(t, p, string(raw))
	tag := gjson.GetBytes(sent, "password").Str
	p.Activate(sent)
	var escaped strings.Builder
	for i := 0; i < len(tag); i++ {
		fmt.Fprintf(&escaped, `\u%04x`, tag[i])
	}
	payload, err := json.Marshal(map[string]any{
		"choices": []any{map[string]any{"index": 0, "delta": map[string]string{"content": "前 " + tag + " 后"}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	payload = bytes.Replace(payload, []byte(tag), []byte(escaped.String()), 1)
	want := map[string]string{"c0": "前 " + value + " 后"}
	for _, nl := range []string{"\n", "\r\n", "\r"} {
		stream := "data: " + string(payload) + nl + nl + "data: [DONE]" + nl + nl
		check := func(name string, write func(*Stream) error) {
			checkSSE(t, p, nl+" "+name, 2, want, write)
		}
		for k := 0; k <= len(stream); k++ {
			k := k
			check(fmt.Sprintf("cut-%d", k), func(s *Stream) error {
				if _, err := s.Write([]byte(stream[:k])); err != nil {
					return err
				}
				if k < len(stream) {
					_, err := s.Write([]byte(stream[k:]))
					return err
				}
				return nil
			})
		}
		for _, chunk := range []int{1, 2, 3, 7} {
			chunk := chunk
			check(fmt.Sprintf("chunk-%d", chunk), func(s *Stream) error {
				for i := 0; i < len(stream); i += chunk {
					if _, err := s.Write([]byte(stream[i:min(len(stream), i+chunk)])); err != nil {
						return err
					}
				}
				return nil
			})
		}
		var out bytes.Buffer
		s := p.Stream(&out)
		rawErr := "event: error" + nl + `data: {"x":"secret"}` + nl + nl
		_, werr := s.Write([]byte(rawErr))
		if werr == nil {
			werr = s.Finish()
		}
		if werr != BadResponse || out.Len() != 0 {
			t.Fatalf("%q error event forwarded: %v %q", nl, werr, out.String())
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
			var out bytes.Buffer
			s := p.Stream(&out)
			if _, err := s.Write([]byte(input[:k])); err != nil {
				t.Fatalf("%q split %d write 1: %v", input, k, err)
			}
			if k < len(input) {
				if _, err := s.Write([]byte(input[k:])); err != nil {
					t.Fatalf("%q split %d write 2: %v", input, k, err)
				}
			}
			if err := s.Finish(); err != nil {
				t.Fatalf("%q split %d finish: %v", input, k, err)
			}
			if out.String() != input {
				t.Fatalf("%q split %d: got %q", input, k, out.String())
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
		var out bytes.Buffer
		s := p.Stream(&out)
		if _, err := s.Write([]byte(exact)); err != nil {
			t.Fatalf("%q exact limit: %v", nl, err)
		}
		if err := s.Finish(); err != nil || out.Len() == 0 {
			t.Fatalf("%q exact limit finish: %v len=%d", nl, err, out.Len())
		}
		out.Reset()
		s = p.Stream(&out)
		if _, err := s.Write([]byte(over)); err != Limit {
			t.Fatalf("%q over limit: %v", nl, err)
		}
		out.Reset()
		s = p.Stream(&out)
		if _, err := s.Write([]byte(exact[:len(exact)-1])); err != nil {
			t.Fatalf("%q exact split write 1: %v", nl, err)
		}
		if _, err := s.Write([]byte(exact[len(exact)-1:])); err != nil {
			t.Fatalf("%q exact split write 2: %v", nl, err)
		}
		if err := s.Finish(); err != nil {
			t.Fatalf("%q exact split finish: %v", nl, err)
		}
		out.Reset()
		s = p.Stream(&out)
		if _, err := s.Write([]byte(over[:len(over)-1])); err != nil {
			t.Fatalf("%q over split write 1: %v", nl, err)
		}
		if _, err := s.Write([]byte(over[len(over)-1:])); err != Limit {
			t.Fatalf("%q over split write 2: %v", nl, err)
		}
	}
	p, tags := restoreFixture(t, map[string]string{"a": "alice@example.org"})
	ta := tags["a"]
	p.Activate([]byte(`{"x":"` + ta + `"}`))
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
	t.Run("stream equals ordinary", func(t *testing.T) {
		p, ta := terminalPlan(t)
		_, payload, stream := build(ta)
		p.Restored, p.Missing = 0, 0
		restored, err := p.Restore([]byte(payload))
		if err != nil || gjson.GetBytes(restored, "choices.0.message.content").Str != want["c0"] || p.Restored != 2 || p.Missing != 3 {
			t.Fatalf("ordinary err=%v restored=%d missing=%d out=%s", err, p.Restored, p.Missing, restored)
		}
		p.Restored, p.Missing = 0, 0
		lanes := parseSSELanes(terminalStream(t, p, stream))
		for lane, text := range want {
			if lanes[lane] != text {
				t.Fatalf("lane %s = %q, want %q", lane, lanes[lane], text)
			}
		}
		if p.Restored != 2 || p.Missing != 3 {
			t.Fatalf("stream restored=%d missing=%d, want 2/3", p.Restored, p.Missing)
		}
	})
	t.Run("no restore", func(t *testing.T) {
		p, ta := terminalPlan(t)
		masked, payload, stream := build(ta)
		p.RestoreText = false
		p.Restored, p.Missing = 0, 0
		if _, err := p.Restore([]byte(payload)); err != nil || p.Restored != 0 || p.Missing != 0 {
			t.Fatalf("ordinary no_restore err=%v restored=%d missing=%d", err, p.Restored, p.Missing)
		}
		lanes := parseSSELanes(terminalStream(t, p, stream))
		for lane, text := range masked {
			if lanes[lane] != text {
				t.Fatalf("no_restore lane %s = %q, want %q", lane, lanes[lane], text)
			}
		}
		if p.Restored != 0 || p.Missing != 0 {
			t.Fatalf("stream no_restore restored=%d missing=%d", p.Restored, p.Missing)
		}
	})
	t.Run("incomplete tail at end", func(t *testing.T) {
		p, _ := terminalPlan(t)
		out := terminalStream(t, p, sseChoice(0, "content", "keep "+partial, "\n")+"data: [DONE]\n\n")
		if got := parseSSELanes(out)["c0"]; got != "keep "+partial || p.Missing != 0 {
			t.Fatalf("c0=%q missing=%d", got, p.Missing)
		}
	})
}

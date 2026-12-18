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

func parseResponsesSSE(t *testing.T, raw string) []gjson.Result {
	t.Helper()
	var out []gjson.Result
	for _, frame := range strings.Split(raw, "\n\n") {
		payload := ""
		for _, line := range strings.Split(frame, "\n") {
			if v, ok := strings.CutPrefix(strings.TrimSuffix(line, "\r"), "data:"); ok {
				payload = strings.TrimSpace(v)
			}
		}
		if payload == "" || payload == "[DONE]" {
			continue
		}
		if !gjson.Valid(payload) {
			t.Fatalf("invalid SSE payload: %q", payload)
		}
		out = append(out, gjson.Parse(payload))
	}
	return out
}

func TestRestoreResponsesStreamEquivalence(t *testing.T) {
	const (
		email  = "responses.case@example.org"
		tool   = "send"
		callID = "call_resp_1"
		msgID  = "msg_resp_1"
	)
	cfg := policy()
	cfg.Tools = []Permission{{Tool: tool, Path: "/address", Kind: "EMAIL"}}
	plan := engineFor(t, cfg).Match(1, "m")
	masked := inspect(t, plan, fmt.Sprintf(`{"text":%q}`, email))
	tag := gjson.GetBytes(masked, "text").Str
	if !strings.HasPrefix(tag, Prefix) {
		t.Fatalf("email not masked: %s", masked)
	}
	argsMasked := fmt.Sprintf(`{"address":%q}`, tag)
	argsWant := fmt.Sprintf(`{"address":%q}`, email)
	textMasked, textWant := "Contact "+tag+" now", "Contact "+email+" now"
	cut := len(tag) / 2

	events := []struct{ kind, data string }{
		{"response.output_item.added", fmt.Sprintf(`{"type":"response.output_item.added","output_index":0,"item":{"type":"function_call","id":%q,"call_id":%q,"name":%q,"arguments":""}}`, callID, callID, tool)},
		{"response.function_call_arguments.delta", fmt.Sprintf(`{"type":"response.function_call_arguments.delta","output_index":0,"item_id":%q,"delta":%q}`, callID, `{"address":"`+tag[:cut])},
		{"response.function_call_arguments.delta", fmt.Sprintf(`{"type":"response.function_call_arguments.delta","output_index":0,"item_id":%q,"delta":%q}`, callID, tag[cut:]+`"}`)},
		{"response.function_call_arguments.done", fmt.Sprintf(`{"type":"response.function_call_arguments.done","output_index":0,"item_id":%q,"name":%q,"arguments":%q}`, callID, tool, argsMasked)},
		{"response.output_item.done", fmt.Sprintf(`{"type":"response.output_item.done","output_index":0,"item":{"type":"function_call","id":%q,"call_id":%q,"name":%q,"arguments":%q}}`, callID, callID, tool, argsMasked)},
		{"response.output_item.added", fmt.Sprintf(`{"type":"response.output_item.added","output_index":1,"item":{"type":"message","id":%q,"role":"assistant","content":[]}}`, msgID)},
		{"response.output_text.delta", fmt.Sprintf(`{"type":"response.output_text.delta","output_index":1,"content_index":0,"item_id":%q,"delta":%q}`, msgID, "Contact "+tag[:cut])},
		{"response.output_text.delta", fmt.Sprintf(`{"type":"response.output_text.delta","output_index":1,"content_index":0,"item_id":%q,"delta":%q}`, msgID, tag[cut:]+" now")},
		{"response.output_text.done", fmt.Sprintf(`{"type":"response.output_text.done","output_index":1,"content_index":0,"item_id":%q,"text":%q}`, msgID, textMasked)},
		{"response.completed", fmt.Sprintf(`{"type":"response.completed","response":{"id":"resp_1","status":"completed","output":[{"type":"function_call","id":%q,"call_id":%q,"name":%q,"arguments":%q},{"type":"message","id":%q,"role":"assistant","content":[{"type":"output_text","text":%q}]}]}}`, callID, callID, tool, argsMasked, msgID, textMasked)},
	}
	var input strings.Builder
	wantKinds := make([]string, len(events))
	for i, event := range events {
		wantKinds[i] = event.kind
		fmt.Fprintf(&input, "event: %s\ndata: %s\n\n", event.kind, event.data)
	}
	var out bytes.Buffer
	stream := plan.Stream(&out)
	if _, err := stream.Write([]byte(input.String())); err != nil {
		t.Fatalf("stream write: %v", err)
	}
	if err := stream.Finish(); err != nil {
		t.Fatalf("stream finish: %v", err)
	}
	if strings.Contains(out.String(), Prefix) {
		t.Fatalf("restored stream still has mask tag: %s", out.String())
	}
	got := parseResponsesSSE(t, out.String())
	kinds := make([]string, len(got))
	for i, root := range got {
		kinds[i] = root.Get("type").Str
	}
	if len(got) != len(events) || !slices.Equal(kinds, wantKinds) {
		t.Fatalf("sequence = %v (%d), want %v (%d)", kinds, len(got), wantKinds, len(events))
	}
	var toolDelta, textDelta strings.Builder
	for i, root := range got {
		switch root.Get("type").Str {
		case "response.output_item.added":
			if i == 0 {
				if root.Get("output_index").Int() != 0 || root.Get("item.id").Str != callID || root.Get("item.name").Str != tool {
					t.Fatalf("call binding changed: %s", root.Raw)
				}
			} else if root.Get("output_index").Int() != 1 || root.Get("item.id").Str != msgID {
				t.Fatalf("message binding changed: %s", root.Raw)
			}
		case "response.function_call_arguments.delta":
			if root.Get("output_index").Int() != 0 || root.Get("item_id").Str != callID {
				t.Fatalf("tool delta binding changed: %s", root.Raw)
			}
			toolDelta.WriteString(root.Get("delta").Str)
		case "response.function_call_arguments.done":
			if root.Get("output_index").Int() != 0 || root.Get("item_id").Str != callID || root.Get("name").Str != tool || root.Get("arguments").Str != argsWant {
				t.Fatalf("tool done not restored: %s", root.Raw)
			}
		case "response.output_item.done":
			if root.Get("output_index").Int() != 0 || root.Get("item.id").Str != callID || root.Get("item.name").Str != tool || root.Get("item.arguments").Str != argsWant {
				t.Fatalf("tool item done not restored: %s", root.Raw)
			}
		case "response.output_text.delta":
			if root.Get("output_index").Int() != 1 || root.Get("content_index").Int() != 0 || root.Get("item_id").Str != msgID {
				t.Fatalf("text delta binding changed: %s", root.Raw)
			}
			textDelta.WriteString(root.Get("delta").Str)
		case "response.output_text.done":
			if root.Get("output_index").Int() != 1 || root.Get("content_index").Int() != 0 || root.Get("item_id").Str != msgID || root.Get("text").Str != textWant {
				t.Fatalf("text done not restored: %s", root.Raw)
			}
		case "response.completed":
			if root.Get("response.output.1.id").Str != msgID || root.Get("response.output.1.content.0.text").Str != textWant ||
				root.Get("response.output.0.id").Str != callID || root.Get("response.output.0.name").Str != tool || root.Get("response.output.0.arguments").Str != argsWant {
				t.Fatalf("completed copy not restored: %s", root.Raw)
			}
		}
	}
	if toolDelta.String() != argsWant {
		t.Fatalf("tool delta concatenation = %q, want %q", toolDelta.String(), argsWant)
	}
	if textDelta.String() != textWant {
		t.Fatalf("text delta concatenation = %q, want %q", textDelta.String(), textWant)
	}
}

func TestRestoreResponsesArgumentsTrailingWhitespace(t *testing.T) {
	const email, tool, callID = "responses.space@example.org", "send", "call_space_1"
	quote := func(s string) string { b, _ := json.Marshal(s); return string(b) }
	setup := func(t *testing.T) (*Plan, string) {
		cfg := policy()
		cfg.Tools = []Permission{{Tool: tool, Path: "/address", Kind: "EMAIL"}}
		plan := engineFor(t, cfg).Match(1, "m")
		return plan, gjson.GetBytes(inspect(t, plan, fmt.Sprintf(`{"text":%q}`, email)), "text").Str
	}
	added := fmt.Sprintf(`{"type":"response.output_item.added","output_index":0,"item":{"type":"function_call","id":%q,"call_id":%q,"name":%q,"arguments":""}}`, callID, callID, tool)
	delta := func(text string) string {
		return fmt.Sprintf(`{"type":"response.function_call_arguments.delta","output_index":0,"item_id":%q,"delta":%s}`, callID, quote(text))
	}
	done := func(args string) string {
		return fmt.Sprintf(`{"type":"response.function_call_arguments.done","output_index":0,"item_id":%q,"name":%q,"arguments":%s}`, callID, tool, quote(args))
	}
	run := func(plan *Plan, events ...string) (string, error) {
		out, _, err := runSSE(plan, func(s *Stream) error {
			_, err := s.Write([]byte("data: " + strings.Join(events, "\n\ndata: ") + "\n\n"))
			return err
		})
		return out, err
	}
	argsOf := func(tag string) string { return fmt.Sprintf(`{"address":%q}`, tag) }
	replace := func(s, old, new string) string { return strings.Replace(s, old, new, 1) }
	missing := fmt.Sprintf(`{"type":"response.function_call_arguments.done","output_index":0,"item_id":%q,"name":%q}`, callID, tool)
	t.Run("trailing JSON whitespace", func(t *testing.T) {
		plan, tag := setup(t)
		args := argsOf(tag)
		out, err := run(plan, added, delta(args), delta(" \n\t"), done(args))
		if err != nil {
			t.Fatal(err)
		}
		frames := parseResponsesSSE(t, out)
		want := argsOf(email)
		got := frames[1].Get("delta").Str + frames[2].Get("delta").Str
		if len(frames) != 4 || got != want+" \n\t" || frames[3].Get("arguments").Str != want || !gjson.Valid(got) || gjson.Get(got, "address").Str != email {
			t.Fatalf("frames=%d delta=%q out=%s", len(frames), got, out)
		}
	})
	for _, tc := range []struct {
		name   string
		events func(string) []string
	}{
		{"missing arguments", func(string) []string { return []string{added, missing} }},
		{"whitespace only", func(args string) []string { return []string{added, delta(" \n\t"), done(args)} }},
		{"whitespace done", func(string) []string { return []string{added, done(" \n\t")} }},
		{"non-JSON whitespace", func(args string) []string { return []string{added, delta(args), delta("\v")} }},
		{"invalid JSON", func(args string) []string { return []string{added, delta(`{"address":`), done(args)} }},
		{"identity conflict", func(args string) []string { return []string{added, replace(delta(args), callID, "call_other")} }},
		{"name conflict", func(args string) []string {
			return []string{added, delta(args), replace(done(args), `"name":"`+tool+`"`, `"name":"other"`)}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			plan, tag := setup(t)
			if _, err := run(plan, tc.events(argsOf(tag))...); err != BadResponse {
				t.Fatalf("err=%v, want BadResponse", err)
			}
		})
	}
	t.Run("whitespace byte limit", func(t *testing.T) {
		plan, tag := setup(t)
		chunk := strings.Repeat(" ", 800<<10)
		if _, err := run(plan, added, delta(argsOf(tag)), delta(chunk), delta(chunk), delta(chunk)); err != Limit {
			t.Fatalf("err=%v, want Limit", err)
		}
	})
	t.Run("tools disabled passthrough", func(t *testing.T) {
		plan, _ := terminalPlan(t)
		tail := `{"type":"response.output_text.delta","output_index":1,"content_index":0,"item_id":"msg_pass","delta":"end["}`
		if _, err := run(plan, tail, missing); err != nil {
			t.Fatalf("tools disabled rejected passthrough: %v", err)
		}
	})
}

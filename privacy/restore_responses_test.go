package privacy

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/tidwall/gjson"
)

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

	events := []string{
		fmt.Sprintf(`{"type":"response.output_item.added","output_index":0,"item":{"type":"function_call","id":%q,"call_id":%q,"name":%q,"arguments":""}}`, callID, callID, tool),
		fmt.Sprintf(`{"type":"response.function_call_arguments.delta","output_index":0,"item_id":%q,"delta":%q}`, callID, `{"address":"`+tag[:cut]),
		fmt.Sprintf(`{"type":"response.function_call_arguments.delta","output_index":0,"item_id":%q,"delta":%q}`, callID, tag[cut:]+`"}`),
		fmt.Sprintf(`{"type":"response.function_call_arguments.done","output_index":0,"item_id":%q,"name":%q,"arguments":%q}`, callID, tool, argsMasked),
		fmt.Sprintf(`{"type":"response.output_item.done","output_index":0,"item":{"type":"function_call","id":%q,"call_id":%q,"name":%q,"arguments":%q}}`, callID, callID, tool, argsMasked),
		fmt.Sprintf(`{"type":"response.output_item.added","output_index":1,"item":{"type":"message","id":%q,"role":"assistant","content":[]}}`, msgID),
		fmt.Sprintf(`{"type":"response.output_text.delta","output_index":1,"content_index":0,"item_id":%q,"delta":%q}`, msgID, "Contact "+tag[:cut]),
		fmt.Sprintf(`{"type":"response.output_text.delta","output_index":1,"content_index":0,"item_id":%q,"delta":%q}`, msgID, tag[cut:]+" now"),
		fmt.Sprintf(`{"type":"response.output_text.done","output_index":1,"content_index":0,"item_id":%q,"text":%q}`, msgID, textMasked),
		fmt.Sprintf(`{"type":"response.completed","response":{"id":"resp_1","status":"completed","output":[{"type":"function_call","id":%q,"call_id":%q,"name":%q,"arguments":%q},{"type":"message","id":%q,"role":"assistant","content":[{"type":"output_text","text":%q}]}]}}`, callID, callID, tool, argsMasked, msgID, textMasked),
	}
	var input strings.Builder
	for _, data := range events {
		fmt.Fprintf(&input, "event: %s\ndata: %s\n\n", gjson.Get(data, "type").Str, data)
	}
	out := terminalStream(t, plan, input.String())
	frames := sseFrames(t, out)
	if strings.Contains(out, Prefix) || len(frames) != len(events) {
		t.Fatalf("incomplete restoration: %s", out)
	}
	// Restore every complete value in place. Deltas may move bytes between
	// frames, but their concatenation and all binding metadata must agree.
	deltas := map[string]string{}
	for i, frame := range frames {
		var want, got map[string]any
		requireNoError(t, json.Unmarshal([]byte(strings.ReplaceAll(events[i], tag, email)), &want))
		requireNoError(t, json.Unmarshal([]byte(frame.Raw), &got))
		if _, split := want["delta"]; split {
			deltas[frame.Get("type").Str] += frame.Get("delta").Str
			delete(want, "delta")
			delete(got, "delta")
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("event %d: got %v, want %v", i, got, want)
		}
	}
	if deltas["response.function_call_arguments.delta"] != argsWant || deltas["response.output_text.delta"] != textWant {
		t.Fatalf("wrong restored deltas: %v", deltas)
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
		out, _, err := runSSE(plan, "data: "+strings.Join(events, "\n\ndata: ")+"\n\n")
		return out, err
	}
	argsOf := func(tag string) string { return fmt.Sprintf(`{"address":%q}`, tag) }
	replace := func(s, old, new string) string { return strings.Replace(s, old, new, 1) }
	missing := fmt.Sprintf(`{"type":"response.function_call_arguments.done","output_index":0,"item_id":%q,"name":%q}`, callID, tool)
	t.Run("trailing JSON whitespace", func(t *testing.T) {
		plan, tag := setup(t)
		args := argsOf(tag)
		out, err := run(plan, added, delta(args), delta(" \n\t"), done(args))
		requireNoError(t, err)
		frames := sseFrames(t, out)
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
	t.Run("identity conflict", func(t *testing.T) {
		plan, tag := setup(t)
		out, err := run(plan, added, replace(delta(argsOf(tag)), callID, "call_other"))
		if err != BadResponse || strings.Contains(out, email) {
			t.Fatalf("tool inherited permission from another item: %v", err)
		}
	})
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

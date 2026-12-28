package privacy

import (
	"fmt"
	"testing"

	"github.com/tidwall/gjson"
)

func terminalStream(t *testing.T, p *Plan, raw string) string {
	t.Helper()
	out, _, err := runSSE(p, raw)
	requireNoError(t, err)
	return out
}

func terminalPlan(t *testing.T) (*Plan, string) {
	t.Helper()
	p := engineFor(t, policy()).Match(1, "m")
	tag := gjson.GetBytes(inspect(t, p, `{"a":"alice@example.org"}`), "a").Str
	if !p.HasMapping() || tag != p.copies["alice@example.org"].tag {
		t.Fatal("missing active email tag")
	}
	return p, tag
}

func geminiLanes(frames []gjson.Result) map[string]string {
	out := map[string]string{}
	for _, root := range frames {
		root.Get("candidates").ForEach(func(_, c gjson.Result) bool {
			n := c.Get("index").Int()
			c.Get("content.parts").ForEach(func(j, part gjson.Result) bool {
				if text := part.Get("text"); text.Type == gjson.String {
					out[fmt.Sprintf("g%d:%d", n, j.Int())] += text.Str
				}
				return true
			})
			return true
		})
	}
	return out
}

func chatStop(field, text string) string {
	return fmt.Sprintf(`data: {"choices":[{"index":0,"delta":{%q:%q},"finish_reason":"stop"}]}`+"\n\n", field, text)
}

func TestRestoreTerminalFixtures(t *testing.T) {
	const want = "end["
	event := func(kind, data string) string { return "event: " + kind + "\ndata: " + data + "\n\n" }
	cases := []struct {
		name, raw string
		lanes     map[string]string
		gemini    bool
		frames    int
		check     func([]gjson.Result) bool
	}{
		{"chat content", chatStop("content", want), map[string]string{"c0": want}, false, 1,
			func(f []gjson.Result) bool {
				return f[0].Get("choices.0.delta.content").Str == want && f[0].Get("choices.0.finish_reason").Str == "stop"
			}},
		{"chat refusal", chatStop("refusal", want), map[string]string{"c0r": want}, false, 1, nil},
		{"chat cross-delta", sseChoice(0, "content", "pre", "\n") + chatStop("content", want), map[string]string{"c0": "preend["}, false, 2, nil},
		{"chat prior-tail", sseChoice(0, "content", "pre[", "\n") + chatStop("content", "end"), map[string]string{"c0": "pre[end"}, false, 2, nil},
		{"chat multi-channel",
			`data: {"choices":[{"index":0,"delta":{"content":"A["}},{"index":1,"delta":{"content":"B["}}]}` + "\n\n" +
				`data: {"choices":[{"index":0,"delta":{"content":"end["},"finish_reason":"stop"},{"index":1,"delta":{"content":"tail"}}]}` + "\n\n" + "data: [DONE]\n\n",
			map[string]string{"c0": "A[end[", "c1": "B[tail"}, false, 2,
			func(f []gjson.Result) bool {
				return f[1].Get("choices.0.delta.content").Str == "[end[" && f[1].Get("choices.1.delta.content").Str == "[tail"
			}},
		{"chat content and refusal",
			`data: {"choices":[{"index":0,"delta":{"content":"c[","refusal":"r["},"finish_reason":"stop"}]}` + "\n\n",
			map[string]string{"c0": "c[", "c0r": "r["}, false, 1,
			func(f []gjson.Result) bool {
				return f[0].Get("choices.0.delta.content").Str == "c[" && f[0].Get("choices.0.delta.refusal").Str == "r["
			}},
		{"chat usage",
			`data: {"choices":[{"index":0,"delta":{"content":"end["},"finish_reason":"stop"}],"usage":{"total_tokens":9}}` + "\n\n",
			map[string]string{"c0": want}, false, 1,
			func(f []gjson.Result) bool { return f[0].Get("usage.total_tokens").Int() == 9 }},
		{"chat empty terminal flush",
			sseChoice(2, "content", "end[", "\n") + `data: {"choices":[{"index":2,"delta":{},"finish_reason":"stop"}],"usage":{"total_tokens":7}}` + "\n\n" + "data: [DONE]\n\n",
			map[string]string{"c2": want}, false, 3,
			func(f []gjson.Result) bool {
				return f[1].Get("choices.0.index").Int() == 2 && f[1].Get("choices.0.delta.content").Str == "[" &&
					f[2].Get("choices.0.finish_reason").Str == "stop" && f[2].Get("usage.total_tokens").Int() == 7
			}},
		{"gemini same-frame",
			`data: {"candidates":[{"index":0,"content":{"parts":[{"text":"end["}]},"finishReason":"STOP"}]}` + "\n\n",
			map[string]string{"g0:0": want}, true, 1,
			func(f []gjson.Result) bool {
				return f[0].Get("candidates.0.finishReason").Str == "STOP" && f[0].Get("candidates.0.content.parts.0.text").Str == want
			}},
		{"gemini cross-delta",
			`data: {"candidates":[{"index":0,"content":{"parts":[{"text":"pre"}]}}]}` + "\n\n" +
				`data: {"candidates":[{"index":0,"content":{"parts":[{"text":"end["}]},"finishReason":"STOP"}]}` + "\n\n",
			map[string]string{"g0:0": "preend["}, true, 2,
			func(f []gjson.Result) bool {
				return f[1].Get("candidates.0.finishReason").Str == "STOP" && f[1].Get("candidates.0.content.parts.0.text").Str == want
			}},
		{"gemini multi-candidate",
			`data: {"candidates":[{"index":0,"content":{"parts":[{"text":"a["}]},"finishReason":"STOP"},{"index":1,"content":{"parts":[{"text":"b["}]}}]}` + "\n\n",
			map[string]string{"g0:0": "a[", "g1:0": "b["}, true, 2,
			func(f []gjson.Result) bool {
				return f[0].Get("candidates.0.content.parts.0.text").Str == "a[" && f[1].Get("candidates.0.content.parts.0.text").Str == "["
			}},
		{"gemini tail-part-attributes",
			`data: {"candidates":[{"index":2,"content":{"parts":[{"text":"p0["},{"text":"p1["}]}}]}` + "\n\n" +
				`data: {"candidates":[{"index":2,"finishReason":"STOP"}]}` + "\n\n",
			map[string]string{"g2:0": "p0[", "g2:1": "p1["}, true, 4,
			func(f []gjson.Result) bool {
				return f[1].Get("candidates.0.index").Int() == 2 && f[1].Get("candidates.0.content.parts.#").Int() == 1 && f[1].Get("candidates.0.content.parts.0.text").Str == "[" &&
					f[2].Get("candidates.0.index").Int() == 2 && f[2].Get("candidates.0.content.parts.#").Int() == 2 &&
					f[2].Get("candidates.0.content.parts.0.text").Str == "" && f[2].Get("candidates.0.content.parts.1.text").Str == "[" &&
					f[3].Get("candidates.0.finishReason").Str == "STOP"
			}},
		{"anthropic content-block-stop",
			event("content_block_start", `{"type":"content_block_start","index":1,"content_block":{"type":"text","text":""}}`) +
				event("content_block_delta", `{"type":"content_block_delta","index":1,"delta":{"type":"text_delta","text":"end["}}`) +
				event("content_block_stop", `{"type":"content_block_stop","index":1}`) +
				event("message_delta", `{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":7}}`) +
				event("message_stop", `{"type":"message_stop"}`),
			nil, false, 6,
			func(f []gjson.Result) bool {
				return f[1].Get("delta.text").Str == "end" && f[2].Get("type").Str == "content_block_delta" && f[2].Get("index").Int() == 1 &&
					f[2].Get("delta.type").Str == "text_delta" && f[2].Get("delta.text").Str == "[" &&
					f[3].Get("type").Str == "content_block_stop" && f[4].Get("usage.output_tokens").Int() == 7
			}},
		{"anthropic message-stop",
			event("content_block_start", `{"type":"content_block_start","index":4,"content_block":{"type":"text","text":""}}`) +
				event("content_block_delta", `{"type":"content_block_delta","index":4,"delta":{"type":"text_delta","text":"tail["}}`) +
				event("message_stop", `{"type":"message_stop"}`),
			nil, false, 4,
			func(f []gjson.Result) bool {
				return f[1].Get("delta.text").Str == "tail" && f[2].Get("index").Int() == 4 && f[2].Get("delta.text").Str == "[" && f[3].Get("type").Str == "message_stop"
			}},
		{"responses done-events",
			event("response.output_item.added", `{"type":"response.output_item.added","output_index":1,"item":{"type":"message","id":"msg_tail","role":"assistant","content":[]}}`) +
				event("response.output_text.delta", `{"type":"response.output_text.delta","output_index":1,"content_index":2,"item_id":"msg_tail","delta":"end["}`) +
				event("response.output_text.done", `{"type":"response.output_text.done","output_index":1,"content_index":2,"item_id":"msg_tail","text":"end["}`) +
				event("response.output_item.added", `{"type":"response.output_item.added","output_index":2,"item":{"type":"message","id":"msg_ref","role":"assistant","content":[]}}`) +
				event("response.refusal.delta", `{"type":"response.refusal.delta","output_index":2,"content_index":3,"item_id":"msg_ref","delta":"no["}`) +
				event("response.refusal.done", `{"type":"response.refusal.done","output_index":2,"content_index":3,"item_id":"msg_ref","refusal":"no["}`) +
				event("response.completed", `{"type":"response.completed","response":{"id":"resp_tail","status":"completed","output":[]}}`),
			nil, false, 9,
			func(f []gjson.Result) bool {
				return f[2].Get("type").Str == "response.output_text.delta" && f[2].Get("output_index").Int() == 1 && f[2].Get("content_index").Int() == 2 &&
					f[2].Get("item_id").Str == "msg_tail" && f[2].Get("delta").Str == "[" && f[1].Get("delta").Str+f[2].Get("delta").Str == "end[" &&
					f[3].Get("type").Str == "response.output_text.done" && f[3].Get("text").Str == "end[" &&
					f[6].Get("type").Str == "response.refusal.delta" && f[6].Get("output_index").Int() == 2 && f[6].Get("content_index").Int() == 3 &&
					f[6].Get("item_id").Str == "msg_ref" && f[6].Get("delta").Str == "[" && f[5].Get("delta").Str+f[6].Get("delta").Str == "no[" &&
					f[7].Get("type").Str == "response.refusal.done" && f[7].Get("refusal").Str == "no[" && f[8].Get("type").Str == "response.completed"
			}},
		{"responses completed",
			event("response.output_item.added", `{"type":"response.output_item.added","output_index":3,"item":{"type":"message","id":"msg_done","role":"assistant","content":[]}}`) +
				event("response.output_text.delta", `{"type":"response.output_text.delta","output_index":3,"content_index":4,"item_id":"msg_done","delta":"tail["}`) +
				event("response.completed", `{"type":"response.completed","response":{"id":"resp_done","status":"completed","output":[]}}`),
			nil, false, 4,
			func(f []gjson.Result) bool {
				return f[2].Get("type").Str == "response.output_text.delta" && f[2].Get("output_index").Int() == 3 && f[2].Get("content_index").Int() == 4 &&
					f[2].Get("item_id").Str == "msg_done" && f[2].Get("delta").Str == "[" && f[3].Get("type").Str == "response.completed"
			}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p, _ := terminalPlan(t)
			out := terminalStream(t, p, tc.raw)
			frames := sseFrames(t, out)
			lanes := chatLanes(frames)
			if tc.gemini {
				lanes = geminiLanes(frames)
			}
			if len(frames) != tc.frames {
				t.Fatalf("frames=%d, want %d; out=%s", len(frames), tc.frames, out)
			}
			for lane, text := range tc.lanes {
				if lanes[lane] != text {
					t.Fatalf("lane %s = %q, want %q; out=%s", lane, lanes[lane], text, out)
				}
			}
			if tc.check != nil && !tc.check(frames) {
				t.Fatalf("frame assertions failed; out=%s", out)
			}
		})
	}
}

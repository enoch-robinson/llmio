package bridge

import (
	"testing"

	"github.com/tidwall/gjson"
)

func choice(t *testing.T, out map[string]any) map[string]any {
	t.Helper()
	choices, ok := out["choices"].([]any)
	if !ok || len(choices) == 0 {
		t.Fatalf("结果里没有 choices: %v", out)
	}
	return choices[0].(map[string]any)
}

func response(t *testing.T, convert func([]byte) ([]byte, []Note, error), body string, notes ...Note) map[string]any {
	t.Helper()
	raw, got, err := convert([]byte(body))
	if err != nil {
		t.Fatalf("%s: %v", body, err)
	}
	requireExactNotes(t, got, notes...)
	return decode(t, raw)
}

func TestOpenAIResponseToAnthropic(t *testing.T) {
	const text = `{"type":"text","text":"答案"}`
	for _, tc := range []struct {
		name, fields, content, finish, stop string
		notes                               []Note
	}{
		{"文本", `"content":"答案"`, text, "stop", "end_turn", nil},
		{"块数组", `"content":[{"type":"text","text":"看"},` + webURL + `]`,
			`{"type":"text","text":"看"}`, "stop", "end_turn", []Note{NoteDroppedUnknownBlock}},
		{"未知正文", `"content":42`, `{"type":"text","text":"42"}`, "stop", "end_turn", []Note{NoteUnparsableContent}},
		{"reasoning_content", `"content":"答案","reasoning_content":"心里盘算了一下"`, text, "stop", "end_turn", []Note{NoteDroppedReasoning}},
		{"reasoning", `"content":"答案","reasoning":"心里盘算了一下"`, text, "stop", "end_turn", []Note{NoteDroppedReasoning}},
		{"拒绝", `"content":null,"refusal":"我不能帮这个忙"`, "", "stop", "end_turn", []Note{NoteDroppedRefusal}},
		{"空文本", `"content":""`, "", "stop", "end_turn", nil},
		{"工具", `"content":null,"tool_calls":[
			{"id":"call_1","type":"function","function":{"name":"get_weather","arguments":"{\"city\":\"bj\"}"}},
			{"function":{"name":"noop","arguments":"{}"}}]`,
			`{"type":"tool_use","id":"call_1","name":"get_weather","input":{"city":"bj"}},
			{"type":"tool_use","id":"toolu_bridge_1","name":"noop","input":{}}`, "tool_calls", "tool_use", nil},
		{"截断参数", `"content":"接着","tool_calls":[{"id":"call_1","function":{"name":"f","arguments":"{\"city\":"}}]`,
			`{"type":"text","text":"接着"},{"type":"tool_use","id":"call_1","name":"f","input":{}}`,
			"length", "max_tokens", []Note{NoteUnparsableToolArguments}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out := response(t, OpenAIResponseToAnthropic, `{"id":"x","model":"m","choices":[
				{"index":0,"message":{"role":"assistant",`+tc.fields+`},"finish_reason":"`+tc.finish+`"}]}`, tc.notes...)
			requireJSON(t, out, `{"type":"message","role":"assistant","model":"m","id":"msg_x",
				"content":[`+tc.content+`],"stop_reason":"`+tc.stop+`","stop_sequence":null}`)
		})
	}
	out := response(t, OpenAIResponseToAnthropic, `{"id":"x","model":"m","choices":[
		{"index":2,"message":{"role":"assistant","content":"第三份"},"finish_reason":"stop"},
		{"index":0,"message":{"role":"assistant","content":"第一份"},"finish_reason":"stop"}]}`, NoteDroppedExtraChoices)
	requireJSON(t, out["content"], `[{"type":"text","text":"第一份"}]`)
}

func TestAnthropicResponseToOpenAI(t *testing.T) {
	for _, tc := range []struct {
		name, content, fields, stop, finish string
		notes                               []Note
	}{
		{"空内容", "", "", "end_turn", "stop", nil},
		{"文本无用量", `{"type":"text","text":"hi"}`, `,"content":"hi"`, "end_turn", "stop", nil},
		{"工具", `{"type":"text","text":"我查一下"},
			{"type":"tool_use","id":"toolu_1","name":"get_weather","input":{"city": "bj"}},
			{"type":"tool_use","name":"noop"}`,
			`,"content":"我查一下","tool_calls":[
			{"id":"toolu_1","type":"function","function":{"name":"get_weather","arguments":"{\"city\": \"bj\"}"}},
			{"id":"call_bridge_2","type":"function","function":{"name":"noop","arguments":"{}"}}]`,
			"tool_use", "tool_calls", []Note{NoteUnparsableToolArguments}},
		{"思考与未知块", `{"type":"thinking","thinking":"心里话","signature":"sig"},
			{"type":"text","text":"答案"},{"type":"redacted_thinking","data":"xxx"},{"type":"server_tool_use","id":"srv_1"}`,
			`,"content":"答案"`, "end_turn", "stop", []Note{NoteDroppedThinking, NoteDroppedUnknownBlock}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out := response(t, AnthropicResponseToOpenAI, `{"id":"msg_1","type":"message","role":"assistant",
				"model":"m","content":[`+tc.content+`],"stop_reason":"`+tc.stop+`"}`, tc.notes...)
			if created, ok := out["created"].(float64); !ok || created <= 0 {
				t.Fatalf("created 必须为正数: %v", out)
			}
			delete(out, "created")
			requireJSON(t, out, `{"id":"chatcmpl-1","model":"m","object":"chat.completion","choices":[
				{"index":0,"message":{"role":"assistant"`+tc.fields+`},"finish_reason":"`+tc.finish+`"}]}`)
		})
	}
}

func TestResponseUsage(t *testing.T) {
	const openAIUsage = `{"prompt_tokens":10,"completion_tokens":3,"total_tokens":13,"prompt_tokens_details":{"cached_tokens":4}}`
	const anthropicUsage = `{"input_tokens":6,"output_tokens":3,"cache_read_input_tokens":4}`
	const openAI = `"object":"chat.completion","choices":[{"index":0,"message":{"role":"assistant","content":"你好"},"finish_reason":"stop"}],"usage":` + openAIUsage
	const anthropic = `"type":"message","role":"assistant","content":[{"type":"text","text":"你好"}],"stop_reason":"end_turn","usage":` + anthropicUsage
	out := response(t, OpenAIResponseToAnthropic, `{"id":"chatcmpl-abc","model":"gpt-4o",`+openAI+`}`)
	requireJSON(t, out, `{"id":"msg_abc","model":"gpt-4o","stop_sequence":null,`+anthropic+`}`)
	out = response(t, AnthropicResponseToOpenAI, `{"id":"msg_01XY","model":"claude-sonnet-5",`+anthropic+`}`)
	if out["created"].(float64) <= 0 {
		t.Fatalf("created 必须有值: %v", out)
	}
	delete(out, "created")
	requireJSON(t, out, `{"id":"chatcmpl-01XY","model":"claude-sonnet-5",`+openAI+`}`)
}

func TestResponseIDs(t *testing.T) {
	for _, tc := range []struct{ in, anthropic, openAI string }{
		{"chatcmpl-abc", "msg_abc", "chatcmpl-abc"},
		{"msg_xyz", "msg_xyz", "chatcmpl-xyz"},
		{"msg_01XY", "msg_01XY", "chatcmpl-01XY"},
		{"plain", "msg_plain", "chatcmpl-plain"},
		{"", "msg_bridge", "chatcmpl-bridge"},
	} {
		if anthropicMessageID(tc.in) != tc.anthropic || openAIChatID(tc.in) != tc.openAI {
			t.Errorf("%q: %s / %s", tc.in, anthropicMessageID(tc.in), openAIChatID(tc.in))
		}
	}
}

func TestResponseAndStreamStopReasons(t *testing.T) {
	for _, tc := range []struct {
		source   Protocol
		in, want string
		note     Note
	}{
		{ProtocolOpenAI, "", "end_turn", ""},
		{ProtocolOpenAI, "stop", "end_turn", ""},
		{ProtocolOpenAI, "length", "max_tokens", ""},
		{ProtocolOpenAI, "tool_calls", "tool_use", ""},
		{ProtocolOpenAI, "function_call", "tool_use", ""},
		{ProtocolOpenAI, "content_filter", "refusal", NoteContentFiltered},
		{ProtocolOpenAI, "brand_new_reason", "end_turn", NoteUnknownFinishReason},
		{ProtocolAnthropic, "", "stop", ""},
		{ProtocolAnthropic, "end_turn", "stop", ""},
		{ProtocolAnthropic, "stop_sequence", "stop", ""},
		{ProtocolAnthropic, "max_tokens", "length", ""},
		{ProtocolAnthropic, "tool_use", "tool_calls", ""},
		{ProtocolAnthropic, "refusal", "content_filter", NoteContentFiltered},
		{ProtocolAnthropic, "pause_turn", "stop", NotePausedTurn},
		{ProtocolAnthropic, "brand_new_reason", "stop", NoteUnknownFinishReason},
		{ProtocolAnthropic, "brand_new", "stop", NoteUnknownFinishReason},
	} {
		t.Run(string(tc.source)+"/"+tc.in, func(t *testing.T) {
			var notes []Note
			if tc.note != "" {
				notes = []Note{tc.note}
			}
			var normal, streamed any
			if tc.source == ProtocolOpenAI {
				out := response(t, OpenAIResponseToAnthropic, `{"id":"x","model":"m","choices":[
					{"index":0,"message":{"role":"assistant","content":"hi"},"finish_reason":"`+tc.in+`"}]}`, notes...)
				normal = out["stop_reason"]
				s := NewOpenAIToAnthropicStream()
				chunks := payloads(t, feed(t, s, openAITextChunk("hi", `"`+tc.in+`"`), openAIChunk("[DONE]")))
				streamed = chunks[len(chunks)-2]["delta"].(map[string]any)["stop_reason"]
				requireExactNotes(t, s.Notes(), notes...)
			} else {
				out := response(t, AnthropicResponseToOpenAI, `{"id":"m","type":"message","role":"assistant","model":"x",
					"content":[{"type":"text","text":"hi"}],"stop_reason":"`+tc.in+`"}`, notes...)
				normal = choice(t, out)["finish_reason"]
				s := NewAnthropicToOpenAIStream()
				chunks := payloads(t, feed(t, s, anthropicStart(), anthropicEvent("message_delta",
					`{"type":"message_delta","delta":{"stop_reason":"`+tc.in+`"},"usage":{"output_tokens":1,"input_tokens":7}}`)))
				last := chunks[len(chunks)-1]
				streamed = choice(t, last)["finish_reason"]
				requireJSON(t, last["usage"], `{"prompt_tokens":7,"completion_tokens":1,"total_tokens":8,"prompt_tokens_details":{"cached_tokens":0}}`)
				requireExactNotes(t, s.Notes(), notes...)
			}
			if normal != tc.want || streamed != tc.want {
				t.Fatalf("期望 %s，普通响应 %v，流 %v", tc.want, normal, streamed)
			}
		})
	}
}

func TestResponseErrors(t *testing.T) {
	for _, tc := range []struct {
		convert    func([]byte) ([]byte, []Note, error)
		body, want string
	}{
		{OpenAIResponseToAnthropic, `{"error":{"type":"rate_limit_error","message":"慢一点"}}`,
			`{"type":"error","error":{"type":"rate_limit_error","message":"慢一点"}}`},
		{OpenAIResponseToAnthropic, `{"error":"上游炸了"}`, `{"type":"error","error":{"type":"api_error","message":"\"上游炸了\""}}`},
		{AnthropicResponseToOpenAI, `{"type":"error","error":{"type":"overloaded_error","message":"忙"}}`,
			`{"error":{"message":"忙","code":"overloaded_error","type":"api_error"}}`},
		{AnthropicResponseToOpenAI, `{"type":"error"}`, `{"error":{"type":"api_error","code":"","message":"{\"type\":\"error\"}"}}`},
		{OpenAIResponseToAnthropic, `{"id":"x","choices":[]}`, ""},
		{OpenAIResponseToAnthropic, `{`, ""},
		{AnthropicResponseToOpenAI, `{`, ""},
	} {
		t.Run(tc.body, func(t *testing.T) {
			if tc.want == "" {
				if _, _, err := tc.convert([]byte(tc.body)); err == nil {
					t.Fatal("应当报错")
				}
				return
			}
			requireJSON(t, response(t, tc.convert, tc.body), tc.want)
		})
	}
}

func TestStrictResponse(t *testing.T) {
	tr, _ := NewTranslator(ProtocolOpenAI, ProtocolAnthropic)
	tr.StrictResponses = true
	for _, body := range []string{`{`, `[]`, `{"type":"error"}`, `{"status":"failed"}`, `{"error":{},"error":null}`, "{\"id\":\"\xff\"}"} {
		if out, notes, err := tr.Response([]byte(body)); err != ErrInvalidResponse || out != nil || notes != nil {
			t.Errorf("未拒绝 %q: %s %v %v", body, out, notes, err)
		}
	}
	tr.CheckResponse = func(root gjson.Result, name string) bool { return name == "" && root.Get("id").Str == "ok" }
	if _, _, err := tr.Response([]byte(`{"id":"bad"}`)); err != ErrInvalidResponse {
		t.Fatal(err)
	}
	if _, _, err := tr.Response([]byte(`{"id":"ok","error":null}`)); err != nil {
		t.Fatal(err)
	}
}

func TestAnthropicUsageClamp(t *testing.T) {
	got := anthropicUsage(&OpenAIUsage{
		PromptTokens:     2,
		CompletionTokens: 1,
		PromptTokensDetails: &struct {
			CachedTokens int64 `json:"cached_tokens"`
		}{CachedTokens: 5},
	})
	if got.InputTokens != 0 || got.CacheReadInputTokens != 5 || got.OutputTokens != 1 {
		t.Fatalf("负数应当夹到 0: %+v", got)
	}
}

func TestTextOfParts(t *testing.T) {
	got := textOfParts([]OpenAIContentPart{
		{Type: "text", Text: "前"},
		{Type: "image_url", ImageURL: &OpenAIImageURL{URL: "https://a/b.png"}},
		{Type: "input_text", Text: "后"},
	})
	if got != "前后" {
		t.Fatalf("拼接结果不对: %q", got)
	}
}

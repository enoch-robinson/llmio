package planbridge

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

func decodeJSON[T any](t *testing.T, raw []byte) T {
	t.Helper()
	var out T
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("decode %T: %v\n%s", out, err, raw)
	}
	return out
}

func requireEqual(t *testing.T, got, want any) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %#v, want %#v", got, want)
	}
}

func decodePrepared(t *testing.T, raw []byte) map[string]any {
	t.Helper()
	return decodeJSON[map[string]any](t, raw)
}

func mustPrepareBody(t *testing.T, raw []byte, model string, chat bool) map[string]any {
	t.Helper()
	out, err := Prepare(raw, model, chat)
	if err != nil {
		t.Fatalf("Prepare(chat=%t): %v", chat, err)
	}
	return decodePrepared(t, out)
}

func requireOmitted(t *testing.T, obj map[string]any, keys ...string) {
	t.Helper()
	for _, key := range keys {
		if v, ok := obj[key]; ok {
			t.Errorf("unexpected %q: %v", key, v)
		}
	}
}

func requireJSON(t *testing.T, got any, want string) {
	t.Helper()
	requireEqual(t, got, decodeJSON[any](t, []byte(want)))
}

func mustMap(t *testing.T, v any) map[string]any {
	t.Helper()
	m, ok := v.(map[string]any)
	if !ok {
		t.Fatalf("expected object, got %T (%v)", v, v)
	}
	return m
}

func mustSlice(t *testing.T, v any) []any {
	t.Helper()
	s, ok := v.([]any)
	if !ok {
		t.Fatalf("expected array, got %T (%v)", v, v)
	}
	return s
}

func TestPrepareResponsesStringInputAndMandatoryFields(t *testing.T) {
	raw := []byte(`{
		"model":"client-model",
		"input":"hello",
		"instructions":"be concise",
		"temperature":0.7,
		"top_p":0.9,
		"top_k":40,
		"seed":7,
		"user":"alice",
		"metadata":{"a":"b"},
		"store":true,
		"stream":false,
		"reasoning":{"effort":"medium","summary":"auto"},
		"include":["reasoning.encrypted_content"]
	}`)
	body := mustPrepareBody(t, raw, "gpt-5-codex", false)
	requireOmitted(t, body, "temperature", "top_p", "top_k", "seed", "user", "metadata")
	requireEqual(t, body["model"], "gpt-5-codex")
	requireEqual(t, body["store"], false)
	requireEqual(t, body["stream"], true)
	requireEqual(t, body["instructions"], "be concise")
	requireJSON(t, body["reasoning"], `{"effort":"medium","summary":"auto"}`)
	requireJSON(t, body["include"], `["reasoning.encrypted_content"]`)
	requireJSON(t, body["input"], `[{"type":"message","role":"user","content":[{"type":"input_text","text":"hello"}]}]`)
}

func TestPrepareSharedOptionsAndModeSpecificFields(t *testing.T) {
	for chat, key := range map[bool]string{true: "messages", false: "input"} {
		t.Run(key, func(t *testing.T) {
			raw := `{"` + key + `":[{"role":"assistant","content":[{"type":"text","text":"ok","annotations":[]}]}],
				"extension":true,"reasoning":{"summary":"auto","effort":"low"},"reasoning_effort":"high",
				"text":{"other":true,"verbosity":"low"},"verbosity":"medium","response_format":{"type":"json_object"},
				"tools":[{"type":"function","namespace":"ns","function":{"name":"f"}}],
				"functions":false,"tool_choice":"auto","function_call":false}`
			body := mustPrepareBody(t, []byte(raw), "m", chat)
			requireJSON(t, body["reasoning"], `{"summary":"auto","effort":"high"}`)
			requireJSON(t, body["text"], `{"other":true,"verbosity":"medium","format":{"type":"json_object"}}`)
			requireEqual(t, body["tool_choice"], "auto")
			input := mustSlice(t, body["input"])
			if chat {
				if len(input) != 2 || mustMap(t, input[0])["type"] != "additional_tools" {
					t.Fatalf("chat input = %v", input)
				}
			} else if len(input) != 1 {
				t.Fatalf("responses input = %v", input)
			}
			parts := mustSlice(t, mustMap(t, input[len(input)-1])["content"])
			_, annotations := mustMap(t, parts[0])["annotations"]
			_, extension := body["extension"]
			_, tools := body["tools"]
			wantPreserved := !chat
			if annotations != wantPreserved || extension != wantPreserved || tools != wantPreserved {
				t.Fatalf("mode-specific fields = %v", body)
			}
		})
	}
}

func TestPrepareResponsesSystemRoleAndToolsPreserved(t *testing.T) {
	raw := []byte(`{
		"model":"m",
		"input":[
			{"role":"system","content":"system prompt"},
			{"type":"message","role":"user","content":[{"type":"text","text":"hi"}]},
			{"type":"function_call","id":"fc_1","call_id":"call_1","name":"ns.tool","arguments":"{\"x\":1}","namespace":"ns"},
			{"type":"function_call_output","id":"fco_1","call_id":"call_1","output":"ok"},
			{"type":"custom_tool_call","id":"ctc_1","call_id":"call_custom","name":"ns.custom","input":"raw input"},
			{"type":"custom_tool_call_output","id":"ctco_1","call_id":"call_custom","output":"done"},
			{"type":"reasoning","id":"rs_1","summary":[{"type":"summary_text","text":"thinking"}],"encrypted_content":"enc"},
			{"type":"additional_tools","tools":[{"type":"function","name":"extra.tool","parameters":{"type":"object"}}]}
		],
		"tools":[
			{"type":"function","name":"ns.tool","parameters":{"type":"object"},"namespace":"ns"},
			{"type":"custom","name":"ns.custom","description":"custom tool"},
			{"type":"namespace","name":"ns","tools":[{"type":"function","name":"ns.tool"},{"type":"custom","name":"ns.custom"}]},
			{"type":"web_search"}
		],
		"tool_choice":{"type":"function","name":"ns.tool"}
	}`)
	body := mustPrepareBody(t, raw, "", false)
	original := decodePrepared(t, raw)
	requireEqual(t, body["model"], "m")
	requireEqual(t, body["store"], false)
	requireEqual(t, body["stream"], true)
	input := mustSlice(t, body["input"])
	requireEqual(t, len(input), 9)
	tools := mustSlice(t, original["tools"])
	requireEqual(t, input[0], map[string]any{
		"type":  "additional_tools",
		"role":  "developer",
		"tools": tools[1:2],
	})
	requireJSON(t, input[1], `{"type":"message","role":"developer","content":[{"type":"input_text","text":"system prompt"}]}`)
	requireJSON(t, input[2], `{"type":"message","role":"user","content":[{"type":"input_text","text":"hi"}]}`)
	requireEqual(t, input[3:], mustSlice(t, original["input"])[2:])
	requireEqual(t, body["tools"], []any{tools[0], tools[2], tools[3]})
	requireEqual(t, body["tool_choice"], original["tool_choice"])
}

type rejectedRequest struct {
	name  string
	body  string
	field string
}

func checkRejectedRequests(t *testing.T, chat bool, cases []rejectedRequest) {
	t.Helper()
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Prepare([]byte(tc.body), "", chat)
			if err == nil {
				t.Fatalf("expected error")
			}
			if !strings.Contains(err.Error(), tc.field) {
				t.Fatalf("error %q does not mention %q", err, tc.field)
			}
		})
	}
}

func TestPrepareResponsesRejectsUnsupported(t *testing.T) {
	cases := []rejectedRequest{
		{"previous_response_id", `{"model":"m","input":"hi","previous_response_id":"resp_1"}`, "previous_response_id"},
		{"conversation", `{"model":"m","input":"hi","conversation":"conv_1"}`, "conversation"},
		{"prompt", `{"model":"m","input":"hi","prompt":{"id":"p"}}`, "prompt"},
		{"max_tool_calls", `{"model":"m","input":"hi","max_tool_calls":1}`, "max_tool_calls"},
		{"moderation", `{"model":"m","input":"hi","moderation":{}}`, "moderation"},
		{"multi_agent", `{"model":"m","input":"hi","multi_agent":true}`, "multi_agent"},
		{"background", `{"model":"m","input":"hi","background":true}`, "background"},
		{"n", `{"model":"m","input":"hi","n":2}`, "n"},
		{"stop", `{"model":"m","input":"hi","stop":"END"}`, "stop"},
		{"mcp", `{"model":"m","input":"hi","tools":[{"type":"mcp","server_label":"x"}]}`, "tools[0]"},
		{"image_generation", `{"model":"m","input":"hi","tools":[{"type":"image_generation"}]}`, "tools[0]"},
		{"file_search", `{"model":"m","input":"hi","tools":[{"type":"file_search"}]}`, "tools[0]"},
		{"code_interpreter", `{"model":"m","input":"hi","tools":[{"type":"code_interpreter"}]}`, "tools[0]"},
		{"namespace_mcp", `{"model":"m","input":"hi","tools":[{"type":"namespace","name":"ns","tools":[{"type":"mcp"}]}]}`, "tools[0].tools[0]"},
		{"additional_tools_mcp", `{"model":"m","input":[{"type":"additional_tools","tools":[{"type":"mcp"}]}]}`, "input[0].tools[0]"},
		{"item_reference", `{"model":"m","input":[{"type":"item_reference","id":"msg_1"}]}`, "input[0]"},
		{"programmatic_tool_calling", `{"model":"m","input":"hi","programmatic_tool_calling":true}`, "programmatic_tool_calling"},
		{"tool_search", `{"model":"m","input":"hi","tool_search":{}}`, "tool_search"},
		{"top_level_tool_search_type", `{"model":"m","input":"hi","tools":[{"type":"tool_search"}]}`, "tools[0]"},
	}
	checkRejectedRequests(t, false, cases)
}

func TestOmitUnsupportedCacheAndTruncation(t *testing.T) {
	for _, chat := range []bool{false, true} {
		input := `"input":"hello"`
		if chat {
			input = `"messages":[{"role":"user","content":"hello"}]`
		}
		got := mustPrepareBody(t, []byte(`{`+input+`,"truncation":"auto","prompt_cache_retention":"24h","multi_agent":false}`), "m", chat)
		requireOmitted(t, got, "truncation", "prompt_cache_retention", "multi_agent")
	}
}

func TestPrepareResponsesAllowsNonCriticalCompatibility(t *testing.T) {
	raw := []byte(`{"model":"m","input":"hi","background":false,"n":1,"store":true,"stream":false,"temperature":1}`)
	body := mustPrepareBody(t, raw, "", false)
	requireEqual(t, body["store"], false)
	requireEqual(t, body["stream"], true)
	requireOmitted(t, body, "background", "n", "temperature")
}

func TestPrepareChatToResponsesMultiTurnTools(t *testing.T) {
	raw := []byte(`{
		"model":"client-chat",
		"messages":[
			{"role":"system","content":"sys"},
			{"role":"user","content":[
				{"type":"text","text":"hello"},
				{"type":"image_url","image_url":{"url":"https://example.invalid/a.png","detail":"high"}}
			]},
			{"role":"assistant","content":"calling","tool_calls":[
				{"id":"call_abc","type":"function","function":{"name":"ns.tool","arguments":"{\"x\":1}"}}
			]},
			{"role":"tool","tool_call_id":"call_abc","content":"42"},
			{"role":"assistant","content":null,"tool_calls":[
				{"id":"call_def","type":"function","function":{"name":"second.tool","arguments":"{}"}}
			]}
		],
		"tools":[
			{"type":"function","function":{"name":"ns.tool","description":"desc","parameters":{"type":"object","properties":{}},"strict":true}},
			{"type":"function","function":{"name":"second.tool","parameters":{"type":"object"}}}
		],
		"tool_choice":{"type":"function","function":{"name":"ns.tool"}},
		"response_format":{"type":"json_schema","json_schema":{"name":"out","schema":{"type":"object"},"strict":true}},
		"reasoning_effort":"high",
		"temperature":0.5,
		"top_p":0.8,
		"stream":false
	}`)
	body := mustPrepareBody(t, raw, "gpt-sub", true)
	requireOmitted(t, body, "temperature", "top_p", "response_format", "reasoning_effort", "tools")
	requireEqual(t, body["model"], "gpt-sub")
	requireEqual(t, body["store"], false)
	requireEqual(t, body["stream"], true)
	requireJSON(t, body["input"], `[
  {"type":"additional_tools","role":"developer","tools":[
   {"type":"function","name":"ns.tool","description":"desc","parameters":{"type":"object","properties":{}},"strict":true},
   {"type":"function","name":"second.tool","parameters":{"type":"object"}}
  ]},
  {"type":"message","role":"developer","content":[{"type":"input_text","text":"sys"}]},
  {"type":"message","role":"user","content":[
   {"type":"input_text","text":"hello"},
   {"type":"input_image","image_url":"https://example.invalid/a.png","detail":"high"}
  ]},
  {"type":"message","role":"assistant","content":[{"type":"output_text","text":"calling"}]},
  {"type":"function_call","call_id":"call_abc","name":"ns.tool","arguments":"{\"x\":1}"},
  {"type":"function_call_output","call_id":"call_abc","output":"42"},
  {"type":"function_call","call_id":"call_def","name":"second.tool","arguments":"{}"}
 ]`)
	requireJSON(t, body["tool_choice"], `{"type":"function","name":"ns.tool"}`)
	requireJSON(t, body["reasoning"], `{"effort":"high"}`)
	requireJSON(t, body["text"], `{"format":{"type":"json_schema","name":"out","schema":{"type":"object"},"strict":true}}`)
}

func TestPrepareChatRejectsUnsupported(t *testing.T) {
	cases := []rejectedRequest{
		{"n", `{"model":"m","messages":[{"role":"user","content":"hi"}],"n":2}`, "n"},
		{"stop", `{"model":"m","messages":[{"role":"user","content":"hi"}],"stop":["x"]}`, "stop"},
		{"background", `{"model":"m","messages":[{"role":"user","content":"hi"}],"background":true}`, "background"},
		{"previous_response_id", `{"model":"m","messages":[{"role":"user","content":"hi"}],"previous_response_id":"r"}`, "previous_response_id"},
		{"mcp", `{"model":"m","messages":[{"role":"user","content":"hi"}],"tools":[{"type":"mcp","server_label":"x"}]}`, "tools[0]"},
		{"image_generation", `{"model":"m","messages":[{"role":"user","content":"hi"}],"tools":[{"type":"image_generation"}]}`, "tools[0]"},
		{"file_search", `{"model":"m","messages":[{"role":"user","content":"hi"}],"tools":[{"type":"file_search"}]}`, "tools[0]"},
		{"code_interpreter", `{"model":"m","messages":[{"role":"user","content":"hi"}],"tools":[{"type":"code_interpreter"}]}`, "tools[0]"},
		{"audio", `{"model":"m","messages":[{"role":"user","content":"hi"}],"modalities":["text","audio"]}`, "modalities"},
	}
	checkRejectedRequests(t, true, cases)
}

func TestPrepareDropsSubscriptionOutputLimits(t *testing.T) {
	for _, input := range []string{`"input":"hi"`, `"messages":[{"role":"user","content":"hi"}]`} {
		chat := strings.HasPrefix(input, `"messages"`)
		for _, limits := range []string{
			`"max_output_tokens":120243`, `"max_tokens":5`, `"max_completion_tokens":10`,
			`"max_output_tokens":null,"max_tokens":0,"max_completion_tokens":42`,
		} {
			raw := []byte(`{"model":"m",` + input + `,` + limits + `,"tools":[{"type":"function","function":{"name":"check","parameters":{"type":"object","properties":{"max_tokens":{"type":"number"}}}}}]}`)
			out, err := Prepare(raw, "upstream", chat)
			if err != nil {
				t.Fatalf("chat=%t limits=%s: %v", chat, limits, err)
			}
			requireOmitted(t, decodePrepared(t, out), "max_output_tokens", "max_tokens", "max_completion_tokens")
			if !strings.Contains(string(out), `"max_tokens":{"type":"number"}`) {
				t.Fatalf("lost nested tool parameter: %s", out)
			}
		}
	}
}

func TestPrepareErrorsDoNotLeakContent(t *testing.T) {
	const secret = "TOP_SECRET_MARKER_123"
	inputs := [][]byte{
		[]byte(`{"model":"m","input":"` + secret + `"`),
		[]byte(`{"model":"m","input":"` + secret + `","max_output_tokens":10,"previous_response_id":"` + secret + `"}`),
		[]byte(`{"model":"m","input":"` + secret + `","tools":[{"type":"mcp"}]}`),
		[]byte(`{"model":"m","messages":[{"role":"user","content":"` + secret + `"}],"max_tokens":10,"n":2}`),
		[]byte(`{"model":"m","input":123,"secret":"` + secret + `"}`),
	}
	for i, in := range inputs {
		_, err := Prepare(in, "", i == 3)
		if err == nil {
			t.Fatalf("case %d: expected error", i)
		}
		if strings.Contains(err.Error(), secret) {
			t.Fatalf("case %d: error leaked content: %v", i, err)
		}
	}
}

func TestPrepareResponsesUngroupedToolsBecomeAdditionalTools(t *testing.T) {
	raw := []byte(`{
		"model":"m",
		"input":"hi",
		"tools":[
			{"type":"function","name":"plain.fn","description":"fn desc","parameters":{"type":"object"},"strict":false},
			{"type":"custom","name":"plain.custom","description":"custom desc"},
			{"type":"namespace","name":"ns","tools":[
				{"type":"function","name":"ns.fn"},
				{"type":"custom","name":"ns.custom"}
			]},
			{"type":"web_search"}
		]
	}`)
	body := mustPrepareBody(t, raw, "", false)
	tools := mustSlice(t, decodePrepared(t, raw)["tools"])
	input := mustSlice(t, body["input"])
	requireEqual(t, len(input), 2)
	requireEqual(t, input[0], map[string]any{
		"type":  "additional_tools",
		"role":  "developer",
		"tools": tools[:2],
	})
	requireEqual(t, mustMap(t, input[1])["role"], "user")
	requireEqual(t, body["tools"], tools[2:])
}

func TestPrepareRawNumbersAndFallbacks(t *testing.T) {
	const numbers = `[9007199254740993,1.2300e-42,1e400]`
	for chat, input := range map[bool]string{
		false: `"input":[]`,
		true:  `"messages":[{"role":"assistant","content":null}]`,
	} {
		raw := `{` + input + `,"tools":null,"functions":[{"name":"f","parameters":{"enum":[0],"enum":` + numbers + `},"strict":false}],
			"tool_choice":null,"function_call":{"name":"f"},"reasoning":null,"reasoning_effort":"high",
			"text":{"extension":` + numbers + `},"verbosity":"low","response_format":{"type":"json_schema",
			"json_schema":{"name":"out","schema":{"enum":` + numbers + `},"description":null}}}`
		got, err := Prepare([]byte(raw), "m", chat)
		if err != nil {
			t.Fatal(err)
		}
		body := decodeJSON[map[string]json.RawMessage](t, got)
		requireEqual(t, string(body["input"]), `[{"role":"developer","tools":[{"name":"f","parameters":{"enum":`+numbers+`},"strict":false,"type":"function"}],"type":"additional_tools"}]`)
		requireEqual(t, string(body["tool_choice"]), `{"name":"f","type":"function"}`)
		requireEqual(t, string(body["reasoning"]), `{"effort":"high"}`)
		requireEqual(t, string(body["text"]), `{"extension":`+numbers+`,"format":{"name":"out","schema":{"enum":`+numbers+`},"type":"json_schema"},"verbosity":"low"}`)
	}
}

func TestPrepareClientTierAndDrops(t *testing.T) {
	for _, tc := range []struct {
		options string
		dropped bool
	}{
		{`null`, false},
		{`{"include_usage":false}`, false},
		{`{"include_usage":null}`, true},
		{`{"include_usage":true,"other":false}`, true},
	} {
		raw := `{"messages":[{"role":"user","content":"hi"}],"service_tier":"fast","stream":true,
			"min_p":0,"seed":null,"stream_options":` + tc.options + `,"multi_agent":false,"max_tokens":0}`
		body, drops, tier, err := PrepareWithClientTier([]byte(raw), []byte(`{}`), "m", true, "standard")
		if err != nil {
			t.Fatal(err)
		}
		want := []string{"max_tokens", "multi_agent"}
		if tc.dropped {
			want = append(want, "stream_options")
		}
		requireEqual(t, drops, append(want, "min_p"))
		requireEqual(t, tier, "default")
		requireEqual(t, decodePrepared(t, body)["service_tier"], "default")
	}
}

func TestPrepareValidationOrder(t *testing.T) {
	for _, tc := range []struct {
		fields, want string
		conflict     bool
	}{
		{`"background":1,"service_tier":"fast"`, `invalid field "background": expected boolean`, false},
		{`"service_tier":"fast","input":null`, `unsupported field "service_tier": only standard speed is allowed`, true},
		{`"input":null,"tools":1`, `missing field "input"`, false},
		{`"input":[],"tools":[{"function":{"name":"f","description":1,"strict":1}}],"tool_choice":1`, `invalid field "tools[0].function.description": expected string`, false},
		{`"input":[],"tool_choice":{"type":""},"reasoning_effort":1`, `missing field "tool_choice.type"`, false},
		{`"input":[],"reasoning":1,"reasoning_effort":1`, `invalid field "reasoning_effort": expected string`, false},
		{`"input":[],"text":1,"response_format":{},"verbosity":1`, `unsupported field "response_format": unsupported response format type`, false},
		{`"input":[],"text":1,"response_format":{"type":"text"},"verbosity":1`, `invalid field "text": expected object`, false},
	} {
		body, drops, tier, err := PrepareWithTier([]byte(`{"temperature":0,`+tc.fields+`}`), "m", false, "standard")
		if err == nil || err.Error() != "planbridge: "+tc.want || TierConflict(err) != tc.conflict || body != nil || drops != nil || tier != "" {
			t.Errorf("%s: got %s, %v, %q, %v; want only %s", tc.fields, body, drops, tier, err, tc.want)
		}
	}
}

func TestPrepareFunctionsBecomeAdditionalTools(t *testing.T) {
	for _, tc := range []struct {
		name string
		chat bool
		body string
	}{
		{"only.fn", false, `{"model":"m","input":"hi","tools":[{"type":"function","name":"only.fn","parameters":{"type":"object"}}]}`},
		{"legacy.fn", false, `{"model":"m","input":"hi","functions":[{"name":"legacy.fn","description":"d","parameters":{"type":"object"}}]}`},
		{"legacy.chat", true, `{"model":"m","messages":[{"role":"user","content":"hi"}],"functions":[{"name":"legacy.chat","parameters":{"type":"object"}}]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := mustPrepareBody(t, []byte(tc.body), "", tc.chat)
			requireOmitted(t, body, "tools", "functions")
			group := mustMap(t, mustSlice(t, body["input"])[0])
			requireEqual(t, group["type"], "additional_tools")
			requireEqual(t, group["role"], "developer")
			tools := mustSlice(t, group["tools"])
			requireEqual(t, len(tools), 1)
			requireEqual(t, mustMap(t, tools[0])["name"], tc.name)
		})
	}
}

package planbridge

import (
	"encoding/json"
	"strings"
	"testing"
)

func decodePrepared(t *testing.T, raw []byte) map[string]any {
	t.Helper()
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("prepared body is not a JSON object: %v", err)
	}
	return out
}

func mustPrepareBody(t *testing.T, raw []byte, model string, chat bool) map[string]any {
	t.Helper()
	out, err := Prepare(raw, model, chat)
	if err != nil {
		t.Fatalf("Prepare(chat=%t): %v", chat, err)
	}
	return decodePrepared(t, out)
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
	if body["model"] != "gpt-5-codex" {
		t.Fatalf("model = %v", body["model"])
	}
	if body["store"] != false || body["stream"] != true {
		t.Fatalf("store/stream = %v/%v", body["store"], body["stream"])
	}
	for _, k := range []string{"temperature", "top_p", "top_k", "seed", "user", "metadata"} {
		if _, ok := body[k]; ok {
			t.Fatalf("field %q should be dropped", k)
		}
	}
	if body["instructions"] != "be concise" {
		t.Fatalf("instructions = %v", body["instructions"])
	}
	if body["reasoning"] == nil || body["include"] == nil {
		t.Fatalf("reasoning/include should be preserved: %v", body)
	}
	input := mustSlice(t, body["input"])
	if len(input) != 1 {
		t.Fatalf("input length = %d", len(input))
	}
	msg := mustMap(t, input[0])
	if msg["type"] != "message" || msg["role"] != "user" {
		t.Fatalf("input message = %v", msg)
	}
	parts := mustSlice(t, msg["content"])
	if len(parts) != 1 {
		t.Fatalf("content parts = %v", parts)
	}
	part := mustMap(t, parts[0])
	if part["type"] != "input_text" || part["text"] != "hello" {
		t.Fatalf("content part = %v", part)
	}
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
			reasoning := mustMap(t, body["reasoning"])
			if reasoning["summary"] != "auto" || reasoning["effort"] != "high" {
				t.Fatalf("reasoning = %v", reasoning)
			}
			text := mustMap(t, body["text"])
			if text["other"] != true || text["verbosity"] != "medium" || mustMap(t, text["format"])["type"] != "json_object" {
				t.Fatalf("text = %v", text)
			}
			if body["tool_choice"] != "auto" {
				t.Fatalf("tool_choice = %v", body["tool_choice"])
			}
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
	if body["model"] != "m" {
		t.Fatalf("model = %v", body["model"])
	}
	if body["store"] != false || body["stream"] != true {
		t.Fatalf("store/stream = %v/%v", body["store"], body["stream"])
	}

	input := mustSlice(t, body["input"])
	if len(input) != 9 {
		t.Fatalf("input length = %d", len(input))
	}
	prepended := mustMap(t, input[0])
	if prepended["type"] != "additional_tools" || prepended["role"] != "developer" {
		t.Fatalf("prepended additional_tools item = %v", prepended)
	}
	prependedTools := mustSlice(t, prepended["tools"])
	if len(prependedTools) != 1 {
		t.Fatalf("prepended additional_tools length = %d", len(prependedTools))
	}
	if mustMap(t, prependedTools[0])["type"] != "custom" || mustMap(t, prependedTools[0])["name"] != "ns.custom" {
		t.Fatalf("prepended additional tool = %v", prependedTools[0])
	}
	sys := mustMap(t, input[1])
	if sys["role"] != "developer" {
		t.Fatalf("system role not converted: %v", sys)
	}
	user := mustMap(t, input[2])
	userParts := mustSlice(t, user["content"])
	if mustMap(t, userParts[0])["type"] != "input_text" {
		t.Fatalf("user text part not normalized: %v", userParts)
	}
	fc := mustMap(t, input[3])
	if fc["call_id"] != "call_1" || fc["id"] != "fc_1" || fc["name"] != "ns.tool" || fc["namespace"] != "ns" {
		t.Fatalf("function_call fields were rewritten: %v", fc)
	}
	fco := mustMap(t, input[4])
	if fco["call_id"] != "call_1" || fco["id"] != "fco_1" || fco["output"] != "ok" {
		t.Fatalf("function_call_output fields were rewritten: %v", fco)
	}
	ctc := mustMap(t, input[5])
	if ctc["call_id"] != "call_custom" || ctc["name"] != "ns.custom" || ctc["input"] != "raw input" {
		t.Fatalf("custom_tool_call was rewritten: %v", ctc)
	}
	ctco := mustMap(t, input[6])
	if ctco["call_id"] != "call_custom" || ctco["output"] != "done" {
		t.Fatalf("custom_tool_call_output was rewritten: %v", ctco)
	}
	reasoning := mustMap(t, input[7])
	if reasoning["encrypted_content"] != "enc" || reasoning["id"] != "rs_1" {
		t.Fatalf("reasoning item was rewritten: %v", reasoning)
	}
	additional := mustMap(t, input[8])
	if additional["type"] != "additional_tools" {
		t.Fatalf("additional_tools item = %v", additional)
	}
	additionalTools := mustSlice(t, additional["tools"])
	if mustMap(t, additionalTools[0])["name"] != "extra.tool" {
		t.Fatalf("additional_tools was rewritten: %v", additionalTools)
	}

	tools := mustSlice(t, body["tools"])
	if len(tools) != 3 {
		t.Fatalf("tools length = %d: %v", len(tools), tools)
	}
	if mustMap(t, tools[0])["name"] != "ns.tool" || mustMap(t, tools[0])["namespace"] != "ns" {
		t.Fatalf("namespaced function tool was rewritten: %v", tools[0])
	}
	ns := mustMap(t, tools[1])
	if ns["type"] != "namespace" || ns["name"] != "ns" {
		t.Fatalf("namespace tool was rewritten: %v", ns)
	}
	nsTools := mustSlice(t, ns["tools"])
	if mustMap(t, nsTools[0])["name"] != "ns.tool" || mustMap(t, nsTools[1])["name"] != "ns.custom" {
		t.Fatalf("namespace tools were rewritten: %v", nsTools)
	}
	if mustMap(t, tools[2])["type"] != "web_search" {
		t.Fatalf("web_search tool = %v", tools[2])
	}
	tc := mustMap(t, body["tool_choice"])
	if tc["type"] != "function" || tc["name"] != "ns.tool" {
		t.Fatalf("tool_choice = %v", tc)
	}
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
		for _, field := range []string{"truncation", "prompt_cache_retention", "multi_agent"} {
			if _, ok := got[field]; ok {
				t.Errorf("chat=%t: sent %s", chat, field)
			}
		}
	}
}

func TestPrepareResponsesAllowsNonCriticalCompatibility(t *testing.T) {
	raw := []byte(`{"model":"m","input":"hi","background":false,"n":1,"store":true,"stream":false,"temperature":1}`)
	body := mustPrepareBody(t, raw, "", false)
	if body["store"] != false || body["stream"] != true {
		t.Fatalf("store/stream = %v/%v", body["store"], body["stream"])
	}
	for _, k := range []string{"background", "n", "temperature"} {
		if _, ok := body[k]; ok {
			t.Fatalf("field %q should be dropped", k)
		}
	}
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
	if body["model"] != "gpt-sub" || body["store"] != false || body["stream"] != true {
		t.Fatalf("mandatory fields wrong: %v", body)
	}
	for _, k := range []string{"temperature", "top_p", "response_format", "reasoning_effort"} {
		if _, ok := body[k]; ok {
			t.Fatalf("chat-only field %q should be dropped/translated", k)
		}
	}
	input := mustSlice(t, body["input"])
	if len(input) != 7 {
		t.Fatalf("input length = %d: %v", len(input), input)
	}
	if _, ok := body["tools"]; ok {
		t.Fatalf("chat tools should be moved into additional_tools: %v", body["tools"])
	}
	prepended := mustMap(t, input[0])
	if prepended["type"] != "additional_tools" || prepended["role"] != "developer" {
		t.Fatalf("prepended additional_tools item = %v", prepended)
	}
	tools := mustSlice(t, prepended["tools"])
	if len(tools) != 2 {
		t.Fatalf("tools length = %d", len(tools))
	}
	tool0 := mustMap(t, tools[0])
	if tool0["type"] != "function" || tool0["name"] != "ns.tool" || tool0["description"] != "desc" || tool0["strict"] != true {
		t.Fatalf("tool0 = %v", tool0)
	}
	if mustMap(t, tools[1])["name"] != "second.tool" {
		t.Fatalf("tool1 = %v", tools[1])
	}
	if mustMap(t, input[1])["role"] != "developer" {
		t.Fatalf("system not developer: %v", input[1])
	}
	user := mustMap(t, input[2])
	userParts := mustSlice(t, user["content"])
	if mustMap(t, userParts[0])["type"] != "input_text" || mustMap(t, userParts[0])["text"] != "hello" {
		t.Fatalf("user text part = %v", userParts[0])
	}
	img := mustMap(t, userParts[1])
	if img["type"] != "input_image" || img["image_url"] != "https://example.invalid/a.png" || img["detail"] != "high" {
		t.Fatalf("image part = %v", img)
	}
	assistant := mustMap(t, input[3])
	if assistant["role"] != "assistant" || mustMap(t, mustSlice(t, assistant["content"])[0])["type"] != "output_text" {
		t.Fatalf("assistant message = %v", assistant)
	}
	fc := mustMap(t, input[4])
	if fc["type"] != "function_call" || fc["call_id"] != "call_abc" || fc["name"] != "ns.tool" || fc["arguments"] != `{"x":1}` {
		t.Fatalf("function_call = %v", fc)
	}
	fco := mustMap(t, input[5])
	if fco["type"] != "function_call_output" || fco["call_id"] != "call_abc" || fco["output"] != "42" {
		t.Fatalf("function_call_output = %v", fco)
	}
	fc2 := mustMap(t, input[6])
	if fc2["call_id"] != "call_def" || fc2["name"] != "second.tool" {
		t.Fatalf("second function_call = %v", fc2)
	}
	tc := mustMap(t, body["tool_choice"])
	if tc["type"] != "function" || tc["name"] != "ns.tool" {
		t.Fatalf("tool_choice = %v", tc)
	}
	reasoning := mustMap(t, body["reasoning"])
	if reasoning["effort"] != "high" {
		t.Fatalf("reasoning = %v", reasoning)
	}
	text := mustMap(t, body["text"])
	format := mustMap(t, text["format"])
	if format["type"] != "json_schema" || format["name"] != "out" || format["strict"] != true {
		t.Fatalf("text.format = %v", format)
	}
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
			var body map[string]json.RawMessage
			if err := json.Unmarshal(out, &body); err != nil {
				t.Fatal(err)
			}
			for _, field := range []string{"max_output_tokens", "max_tokens", "max_completion_tokens"} {
				if _, ok := body[field]; ok {
					t.Errorf("forwarded %s", field)
				}
			}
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
	input := mustSlice(t, body["input"])
	if len(input) != 2 {
		t.Fatalf("input length = %d: %v", len(input), input)
	}
	prepended := mustMap(t, input[0])
	if prepended["type"] != "additional_tools" || prepended["role"] != "developer" {
		t.Fatalf("prepended item = %v", prepended)
	}
	additional := mustSlice(t, prepended["tools"])
	if len(additional) != 2 {
		t.Fatalf("additional tools = %v", additional)
	}
	fn := mustMap(t, additional[0])
	if fn["type"] != "function" || fn["name"] != "plain.fn" || fn["description"] != "fn desc" || fn["strict"] != false {
		t.Fatalf("function tool was rewritten: %v", fn)
	}
	custom := mustMap(t, additional[1])
	if custom["type"] != "custom" || custom["name"] != "plain.custom" || custom["description"] != "custom desc" {
		t.Fatalf("custom tool was rewritten: %v", custom)
	}
	if mustMap(t, input[1])["role"] != "user" {
		t.Fatalf("user message was not preserved after prepend: %v", input[1])
	}

	tools := mustSlice(t, body["tools"])
	if len(tools) != 2 {
		t.Fatalf("remaining tools length = %d: %v", len(tools), tools)
	}
	ns := mustMap(t, tools[0])
	if ns["type"] != "namespace" || ns["name"] != "ns" {
		t.Fatalf("namespace grouping was rewritten: %v", ns)
	}
	nsTools := mustSlice(t, ns["tools"])
	if mustMap(t, nsTools[0])["name"] != "ns.fn" || mustMap(t, nsTools[1])["name"] != "ns.custom" {
		t.Fatalf("namespace tool names were rewritten: %v", nsTools)
	}
	if mustMap(t, tools[1])["type"] != "web_search" {
		t.Fatalf("web_search tool = %v", tools[1])
	}
}

func TestPrepareResponsesOnlyFunctionToolsOmitsTopLevelTools(t *testing.T) {
	raw := []byte(`{"model":"m","input":"hi","tools":[{"type":"function","name":"only.fn","parameters":{"type":"object"}}]}`)
	body := mustPrepareBody(t, raw, "", false)
	if _, ok := body["tools"]; ok {
		t.Fatalf("top-level tools should be omitted when all moved to additional_tools: %v", body["tools"])
	}
	input := mustSlice(t, body["input"])
	prepended := mustMap(t, input[0])
	if prepended["type"] != "additional_tools" {
		t.Fatalf("prepended item = %v", prepended)
	}
	if mustMap(t, mustSlice(t, prepended["tools"])[0])["name"] != "only.fn" {
		t.Fatalf("tool name changed: %v", prepended["tools"])
	}
}

func TestPrepareLegacyFunctionsBecomeAdditionalTools(t *testing.T) {
	responses := []byte(`{"model":"m","input":"hi","functions":[{"name":"legacy.fn","description":"d","parameters":{"type":"object"}}]}`)
	body := mustPrepareBody(t, responses, "", false)
	input := mustSlice(t, body["input"])
	prepended := mustMap(t, input[0])
	if prepended["type"] != "additional_tools" || prepended["role"] != "developer" {
		t.Fatalf("legacy functions item = %v", prepended)
	}
	if mustMap(t, mustSlice(t, prepended["tools"])[0])["name"] != "legacy.fn" {
		t.Fatalf("legacy function tool = %v", prepended["tools"])
	}
	if _, ok := body["functions"]; ok {
		t.Fatalf("legacy functions field should be removed")
	}

	chat := []byte(`{"model":"m","messages":[{"role":"user","content":"hi"}],"functions":[{"name":"legacy.chat","parameters":{"type":"object"}}]}`)
	body = mustPrepareBody(t, chat, "", true)
	input = mustSlice(t, body["input"])
	prepended = mustMap(t, input[0])
	if prepended["type"] != "additional_tools" || prepended["role"] != "developer" {
		t.Fatalf("chat legacy functions item = %v", prepended)
	}
	if mustMap(t, mustSlice(t, prepended["tools"])[0])["name"] != "legacy.chat" {
		t.Fatalf("chat legacy function tool = %v", prepended["tools"])
	}
}

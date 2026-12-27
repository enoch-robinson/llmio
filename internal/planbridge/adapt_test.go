package planbridge

import (
	"errors"
	"io"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

func sse(name, data string) string {
	if name == "" {
		return "data: " + data + "\n\n"
	}
	return "event: " + name + "\ndata: " + data + "\n\n"
}

func realisticSSE() string {
	const created = `{"type":"response.created","response":{"id":"resp_test","object":"response","created_at":1700000000,"status":"in_progress","model":"gpt-5-codex","output":[]}}`
	const reasoningItem = `{"id":"rs_1","type":"reasoning","summary":[{"type":"summary_text","text":"Think hard"}]}`
	const functionItem = `{"id":"fc_1","type":"function_call","status":"completed","call_id":"call_abc","name":"get_weather","arguments":"{\"city\":\"Paris\"}"}`
	const messageItem = `{"id":"msg_1","type":"message","status":"completed","role":"assistant","content":[{"type":"output_text","text":"It is sunny"}]}`
	const completed = `{"type":"response.completed","response":{"id":"resp_test","object":"response","created_at":1700000000,"status":"completed","model":"gpt-5-codex","output":[` + reasoningItem + `,` + functionItem + `,` + messageItem + `],"usage":{"input_tokens":100,"output_tokens":20,"total_tokens":120,"input_tokens_details":{"cached_tokens":5},"output_tokens_details":{"reasoning_tokens":7}}}}`

	return sse("response.created", created) +
		sse("response.in_progress", `{"type":"response.in_progress","response":{"id":"resp_test","status":"in_progress"}}`) +
		outputItemAdded(`{"id":"rs_1","type":"reasoning","summary":[]}`) +
		sse("response.reasoning_summary_part.added", `{"type":"response.reasoning_summary_part.added","item_id":"rs_1","output_index":0,"summary_index":0,"part":{"type":"summary_text","text":""}}`) +
		sse("response.reasoning_summary_text.delta", `{"type":"response.reasoning_summary_text.delta","item_id":"rs_1","output_index":0,"summary_index":0,"delta":"Think "}`) +
		sse("response.reasoning_summary_text.delta", `{"type":"response.reasoning_summary_text.delta","item_id":"rs_1","output_index":0,"summary_index":0,"delta":"hard"}`) +
		sse("response.reasoning_summary_text.done", `{"type":"response.reasoning_summary_text.done","item_id":"rs_1","output_index":0,"summary_index":0,"text":"Think hard"}`) +
		sse("response.output_item.done", `{"type":"response.output_item.done","output_index":0,"item":`+reasoningItem+`}`) +
		sse("response.output_item.added", `{"type":"response.output_item.added","output_index":1,"item":{"id":"fc_1","type":"function_call","status":"in_progress","call_id":"call_abc","name":"get_weather","arguments":""}}`) +
		sse("response.function_call_arguments.delta", `{"type":"response.function_call_arguments.delta","item_id":"fc_1","output_index":1,"delta":"{\"city\":"}`) +
		sse("response.function_call_arguments.delta", `{"type":"response.function_call_arguments.delta","item_id":"fc_1","output_index":1,"delta":"\"Paris\"}"}`) +
		sse("response.function_call_arguments.done", `{"type":"response.function_call_arguments.done","item_id":"fc_1","output_index":1,"name":"get_weather","arguments":"{\"city\":\"Paris\"}"}`) +
		sse("response.output_item.done", `{"type":"response.output_item.done","output_index":1,"item":`+functionItem+`}`) +
		sse("response.output_item.added", `{"type":"response.output_item.added","output_index":2,"item":{"id":"msg_1","type":"message","status":"in_progress","role":"assistant","content":[]}}`) +
		sse("response.content_part.added", `{"type":"response.content_part.added","item_id":"msg_1","output_index":2,"content_index":0,"part":{"type":"output_text","text":"","annotations":[]}}`) +
		sse("response.output_text.delta", `{"type":"response.output_text.delta","item_id":"msg_1","output_index":2,"content_index":0,"delta":"It is"}`) +
		sse("response.output_text.delta", `{"type":"response.output_text.delta","item_id":"msg_1","output_index":2,"content_index":0,"delta":" sunny"}`) +
		sse("response.output_text.done", `{"type":"response.output_text.done","item_id":"msg_1","output_index":2,"content_index":0,"text":"It is sunny"}`) +
		sse("response.content_part.done", `{"type":"response.content_part.done","item_id":"msg_1","output_index":2,"content_index":0,"part":{"type":"output_text","text":"It is sunny"}}`) +
		sse("response.output_item.done", `{"type":"response.output_item.done","output_index":2,"item":`+messageItem+`}`) +
		sse("response.completed", completed)
}

type trackingReadCloser struct {
	r      io.Reader
	closed bool
}

func (t *trackingReadCloser) Read(p []byte) (int, error) { return t.r.Read(p) }
func (t *trackingReadCloser) Close() error {
	t.closed = true
	if c, ok := t.r.(io.Closer); ok {
		return c.Close()
	}
	return nil
}

type chunkReader struct {
	r    io.Reader
	size int
}

func (c *chunkReader) Read(p []byte) (int, error) {
	if c.size > 0 && len(p) > c.size {
		p = p[:c.size]
	}
	return c.r.Read(p)
}

func source(raw string, size int) io.ReadCloser {
	return io.NopCloser(&chunkReader{r: strings.NewReader(raw), size: size})
}

func readBody(t *testing.T, body io.ReadCloser) []byte {
	t.Helper()
	got, err := io.ReadAll(body)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func mustReadAdapted(t *testing.T, raw string, chat, stream bool) []byte {
	t.Helper()
	return readBody(t, Adapt(source(raw, 0), chat, stream))
}

func readChunkedPassthrough(t *testing.T, raw string, size int) []byte {
	t.Helper()
	return readBody(t, Adapt(source(raw, size), false, true))
}

func checkClosed(t *testing.T, out io.ReadCloser, body *trackingReadCloser) {
	t.Helper()
	if err := out.Close(); err != nil || !body.closed {
		t.Fatalf("Close: %v, upstream closed: %t", err, body.closed)
	}
}

func TestAdaptResponsesStreamPassthroughAndClose(t *testing.T) {
	fixture := realisticSSE()
	body := &trackingReadCloser{r: strings.NewReader(fixture)}
	out := Adapt(body, false, true)
	requireEqual(t, string(readBody(t, out)), fixture)
	checkClosed(t, out, body)
}

func TestAdaptResponsesNonStreamAggregation(t *testing.T) {
	got := mustReadAdapted(t, realisticSSE(), false, false)
	resp := decodeJSON[responseObject](t, got)
	requireEqual(t, resp.ID, "resp_test")
	requireEqual(t, resp.Status, "completed")
	requireEqual(t, resp.Model, "gpt-5-codex")
	requireEqual(t, len(resp.Output), 3)
	requireEqual(t, resp.Output[0].Type, "reasoning")
	requireEqual(t, resp.Output[0].Summary[0].Text, "Think hard")
	requireEqual(t, resp.Output[1], responseItem{
		ID: "fc_1", Type: "function_call", Status: "completed",
		CallID: "call_abc", Name: "get_weather", Arguments: `{"city":"Paris"}`,
	})
	requireEqual(t, resp.Output[2].Type, "message")
	requireEqual(t, resp.Output[2].Content[0].Text, "It is sunny")
	checkResponseUsage(t, resp.Usage)
}

func checkResponseUsage(t *testing.T, u *responseUsage) {
	t.Helper()
	if u == nil || u.InputTokens != 100 || u.OutputTokens != 20 || u.TotalTokens != 120 {
		t.Fatalf("usage = %+v", u)
	}
}

type parsedChatStream struct {
	chunks       []chatChunk
	done         bool
	reasoning    string
	content      string
	tools        map[int]chatToolCall
	toolChunks   []chatToolCallDelta
	finishReason string
	usage        *chatUsage
}

func parseChatStream(t *testing.T, raw []byte) parsedChatStream {
	t.Helper()
	res := parsedChatStream{tools: make(map[int]chatToolCall)}
	for _, block := range strings.Split(string(raw), "\n\n") {
		var lines []string
		for _, line := range strings.Split(strings.TrimSpace(block), "\n") {
			if value, ok := strings.CutPrefix(line, "data: "); ok {
				lines = append(lines, value)
			}
		}
		data := strings.Join(lines, "\n")
		if data == "" {
			continue
		}
		if data == "[DONE]" {
			res.done = true
			continue
		}
		chunk := decodeJSON[chatChunk](t, []byte(data))
		res.chunks = append(res.chunks, chunk)
		if chunk.Usage != nil {
			res.usage = chunk.Usage
		}
		for _, ch := range chunk.Choices {
			res.content += ch.Delta.Content
			res.reasoning += ch.Delta.ReasoningContent
			if ch.FinishReason != nil {
				res.finishReason = *ch.FinishReason
			}
			for _, tc := range ch.Delta.ToolCalls {
				res.toolChunks = append(res.toolChunks, tc)
				call := res.tools[tc.Index]
				if tc.ID != "" {
					call.ID = tc.ID
				}
				if tc.Type != "" {
					call.Type = tc.Type
				}
				if tc.Function.Name != "" {
					call.Function.Name = tc.Function.Name
				}
				call.Function.Arguments += tc.Function.Arguments
				res.tools[tc.Index] = call
			}
		}
	}
	return res
}

func readChatStream(t *testing.T, raw string) parsedChatStream {
	t.Helper()
	return parseChatStream(t, mustReadAdapted(t, raw, true, true))
}

func wantTool(id, name, args string) chatToolCall {
	return chatToolCall{ID: id, Type: "function", Function: chatFunction{Name: name, Arguments: args}}
}

func checkChatUsage(t *testing.T, u *chatUsage) {
	t.Helper()
	if u == nil || u.PromptTokens != 100 || u.CompletionTokens != 20 || u.TotalTokens != 120 {
		t.Fatalf("usage = %+v", u)
	}
	if u.PromptTokensDetails == nil || u.PromptTokensDetails.CachedTokens != 5 {
		t.Fatalf("cached tokens = %+v", u.PromptTokensDetails)
	}
	if u.CompletionTokensDetails == nil || u.CompletionTokensDetails.ReasoningTokens != 7 {
		t.Fatalf("reasoning tokens = %+v", u.CompletionTokensDetails)
	}
}

func TestAdaptChatStreamConversion(t *testing.T) {
	parsed := readChatStream(t, realisticSSE())
	requireEqual(t, parsed.done, true)
	requireEqual(t, parsed.content, "It is sunny")
	requireEqual(t, parsed.reasoning, "Think hard")
	requireEqual(t, parsed.tools[0], wantTool("call_abc", "get_weather", `{"city":"Paris"}`))
	requireEqual(t, parsed.finishReason, "tool_calls")
	checkChatUsage(t, parsed.usage)
	first := parsed.chunks[0]
	if len(first.Choices) == 0 || first.Choices[0].Delta.Role != "assistant" {
		t.Fatalf("first chunk missing assistant role: %+v", first)
	}
	for _, chunk := range parsed.chunks {
		if chunk.ID != "resp_test" || chunk.Model != "gpt-5-codex" || chunk.Object != "chat.completion.chunk" {
			t.Fatalf("chunk header = %+v", chunk)
		}
	}
}

func readCompletion(t *testing.T, raw string) chatCompletion {
	t.Helper()
	comp := decodeJSON[chatCompletion](t, mustReadAdapted(t, raw, true, false))
	requireEqual(t, len(comp.Choices), 1)
	return comp
}

func TestAdaptChatNonStreamConversion(t *testing.T) {
	comp := readCompletion(t, realisticSSE())
	requireEqual(t, comp.ID, "resp_test")
	requireEqual(t, comp.Model, "gpt-5-codex")
	requireEqual(t, comp.Object, "chat.completion")
	requireEqual(t, comp.Choices[0].FinishReason, "tool_calls")
	requireEqual(t, comp.Choices[0].Message, chatMessage{
		Role:             "assistant",
		Content:          new("It is sunny"),
		ReasoningContent: "Think hard",
		ToolCalls:        []chatToolCall{wantTool("call_abc", "get_weather", `{"city":"Paris"}`)},
	})
	checkChatUsage(t, comp.Usage)
}

func TestAdaptChatStreamInterleavedParallelToolCalls(t *testing.T) {
	raw := sse("response.created", `{"type":"response.created","response":{"id":"resp_p","created_at":1700000001,"status":"in_progress","model":"m","output":[]}}`) +
		outputItemAdded(`{"id":"fc_a","type":"function_call","call_id":"call_a","name":"tool_a","arguments":""}`) +
		sse("response.output_item.added", `{"type":"response.output_item.added","output_index":1,"item":{"id":"fc_b","type":"function_call","call_id":"call_b","name":"tool_b","arguments":""}}`) +
		toolDelta("fc_a", `{"a":`) +
		sse("response.function_call_arguments.delta", `{"type":"response.function_call_arguments.delta","item_id":"fc_b","output_index":1,"delta":"{\"b\":"}`) +
		toolDelta("fc_a", `1}`) +
		sse("response.function_call_arguments.delta", `{"type":"response.function_call_arguments.delta","item_id":"fc_b","output_index":1,"delta":"2}"}`) +
		sse("response.completed", `{"type":"response.completed","response":{"id":"resp_p","created_at":1700000001,"status":"completed","model":"m","output":[{"id":"fc_a","type":"function_call","call_id":"call_a","name":"tool_a","arguments":"{\"a\":1}"},{"id":"fc_b","type":"function_call","call_id":"call_b","name":"tool_b","arguments":"{\"b\":2}"}],"usage":{"input_tokens":1,"output_tokens":2,"total_tokens":3}}}`)
	parsed := readChatStream(t, raw)
	requireEqual(t, parsed.tools[0], wantTool("call_a", "tool_a", `{"a":1}`))
	requireEqual(t, parsed.tools[1], wantTool("call_b", "tool_b", `{"b":2}`))
	requireEqual(t, parsed.finishReason, "tool_calls")
}

func TestAdaptChatStreamMessageFallback(t *testing.T) {
	const first = `{"id":"a","type":"message","content":[{"type":"output_text","text":"A"}]}`
	const second = `{"id":"b","type":"message","content":[{"type":"output_text","text":"B"}]}`
	done := func(fields, item string) string {
		return sse("response.output_item.done", `{`+fields+`"item":`+item+`}`)
	}
	noID := strings.NewReplacer(`"item_id":"a",`, "", `"id":"a",`, "", `"id":"b",`, "").Replace
	delta := sse("response.output_text.delta", `{"item_id":"a","output_index":0,"delta":"A"}`)
	a, b := done(`"output_index":0,`, first), done(`"output_index":1,`, second)
	for _, tc := range []struct{ name, prefix, output, want string }{
		{"mixed", delta + a + b, first + "," + second, "AB"},
		{"done_only", a + b + b, "", "AB"},
		{"terminal_only_second", delta, first + "," + second, "AB"},
		{"id_only", done("", first) + done("", second), first + "," + second, "AB"},
		{"index_only", noID(delta + a + b), noID(first + "," + second), "AB"},
		{"id_arrives_late", noID(delta) + a + b, first + "," + second, "AB"},
		{"anonymous_delta", sse("response.output_text.delta", `{"delta":"A"}`) + a + b, first + "," + second, "AB"},
		{"anonymous_then_other", sse("response.output_text.delta", `{"delta":"A"}`) + b, first + "," + second, "AB"},
		{"missing_content_index", sse("response.output_text.delta", `{"output_index":0,"content_index":0,"delta":"A"}`) + sse("response.output_text.done", `{"output_index":0,"text":"A"}`) + b, first + "," + second, "AB"},
		{"anonymous_items", noID(done("", first) + done("", second)), noID(first + "," + second), "AB"},
		{"anonymous_replay", noID(done("", first) + done("", first)), first + "," + second, "AB"},
		{"id_only_then_index", sse("response.output_text.delta", `{"item_id":"a","delta":"A"}`) + noID(b), first + "," + second, "AB"},
		{"anonymous_after_reasoning", sse("response.output_text.delta", `{"delta":"A"}`), `{"type":"reasoning"},` + first + "," + second, "AB"},
		{"anonymous_done_after_id", delta + noID(done("", first)), first + "," + second, "AB"},
		{"anonymous_done_after_index", sse("response.output_text.delta", `{"output_index":1,"delta":"A"}`) + noID(done("", first)), `{"type":"reasoning"},` + noID(first), "A"},
		{"identical_text", a, first + "," + strings.Replace(second, `"B"`, `"A"`, 1), "AA"},
		{"partial_delta", delta + done(`"output_index":0,`, strings.Replace(first, `"A"`, `"AB"`, 1)), "", "AB"},
		{"different_snapshot", delta + done(`"output_index":0,`, strings.Replace(first, `"A"`, `"draft"`, 1)), "", "A"},
		{"part_done", delta + sse("response.output_text.done", `{"output_index":1,"text":"B"}`), "", "AB"},
		{"multiple_parts", delta, `{"id":"a","type":"message","content":[{"type":"output_text","text":"A"},{"type":"output_text","text":"B"}]}`, "AB"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw := tc.prefix + sse("response.completed", `{"response":{"status":"completed","output":[`+tc.output+`]}}`)
			got := readBody(t, AdaptWithObserver(source(raw, 3), true, true, false, ResponseObserver{}))
			parsed := parseChatStream(t, got)
			requireEqual(t, parsed.content, tc.want)
			requireEqual(t, parsed.finishReason, "stop")
			requireEqual(t, strings.Count(string(got), "[DONE]"), 1)
		})
	}
}

func TestAdaptChatStreamMixedParts(t *testing.T) {
	const item = `{"id":"a","type":"message","content":[{"type":"output_text","text":"hello"},{"type":"refusal","refusal":"no"}]}`
	raw := outputItemAdded(`{"id":"a","type":"message"}`) +
		sse("response.output_text.delta", `{"item_id":"a","delta":"he"}`) +
		sse("response.output_text.delta", `{"output_index":0,"delta":"ll"}`) +
		sse("response.output_text.done", `{"item_id":"a","text":"hello"}`) +
		sse("response.refusal.delta", `{"output_index":0,"delta":"no"}`) +
		sse("response.output_item.done", `{"item":`+item+`}`) +
		sse("response.completed", `{"response":{"output":[`+item+`,{"type":"message","content":[{"type":"refusal","refusal":"again"}]}]}}`)
	got := string(mustReadAdapted(t, raw, true, true))
	requireEqual(t, parseChatStream(t, []byte(got)).content, "hello")
	requireEqual(t, strings.Count(got, `"refusal":"no"`), 1)
	requireEqual(t, strings.Count(got, `"refusal":"again"`), 1)
}

func TestAdaptChatStreamPartLimit(t *testing.T) {
	old := maxStreamParts
	maxStreamParts = 1
	defer func() { maxStreamParts = old }()
	first := sse("response.output_text.delta", `{"item_id":"a","content_index":0,"delta":"A"}`)
	for _, next := range []string{`{"item_id":"b","delta":"B"}`, `{"item_id":"a","content_index":1,"delta":"B"}`} {
		raw := first + first + sse("response.output_text.delta", next) + sse("response.completed", `{"response":{"status":"completed"}}`)
		got := readBody(t, AdaptWithObserver(source(raw, 0), true, true, false, ResponseObserver{}))
		parsed := parseChatStream(t, got)
		requireEqual(t, parsed.content, "AA")
		requireEqual(t, parsed.done, false)
		requireEqual(t, strings.Count(string(got), errMsgTooLarge), 1)
	}
}

func TestAdaptChatStreamIncompleteLength(t *testing.T) {
	raw := sse("response.created", `{"type":"response.created","response":{"id":"resp_i","created_at":1700000002,"status":"in_progress","model":"m","output":[]}}`) +
		sse("response.output_text.delta", `{"type":"response.output_text.delta","item_id":"msg_1","output_index":0,"delta":"partial"}`) +
		sse("response.incomplete", `{"type":"response.incomplete","response":{"id":"resp_i","created_at":1700000002,"status":"incomplete","model":"m","incomplete_details":{"reason":"max_output_tokens"},"output":[{"id":"msg_1","type":"message","role":"assistant","content":[{"type":"output_text","text":"partial"}]}],"usage":{"input_tokens":3,"output_tokens":4,"total_tokens":7}}}`)
	parsed := readChatStream(t, raw)
	requireEqual(t, parsed.finishReason, "length")
	requireEqual(t, parsed.content, "partial")
	requireEqual(t, parsed.usage, &chatUsage{PromptTokens: 3, CompletionTokens: 4, TotalTokens: 7})
}

func TestAdaptChatStreamDataOnlyEventsAndChunkBoundaries(t *testing.T) {
	raw := sse("", `{"type":"response.created","response":{"id":"resp_d","created_at":1700000003,"status":"in_progress","model":"m","output":[]}}`) +
		sse("", `{"type":"response.output_text.delta","item_id":"msg_1","output_index":0,"delta":"hi"}`) +
		sse("", `{"type":"response.completed","response":{"id":"resp_d","created_at":1700000003,"status":"completed","model":"m","output":[{"id":"msg_1","type":"message","role":"assistant","content":[{"type":"output_text","text":"hi"}]}],"usage":{"input_tokens":2,"output_tokens":1,"total_tokens":3}}}`)
	for _, size := range []int{1, 3, 17} {
		got := readBody(t, Adapt(source(raw, size), true, true))
		parsed := parseChatStream(t, got)
		if parsed.content != "hi" || parsed.finishReason != "stop" || !parsed.done {
			t.Fatalf("size %d: parsed = %+v", size, parsed)
		}
	}
}

func TestSubscriptionDoneIsNotAResponsesTerminal(t *testing.T) {
	for _, mode := range responseModes {
		got, err := io.ReadAll(Adapt(source("data: [DONE]\n\n", 0), mode.chat, mode.stream))
		if mode.stream && !strings.Contains(string(got), `"error"`) || !mode.stream && err == nil {
			t.Errorf("%s: missing failure", mode.name)
		}
	}
}

func TestAdaptResponsesStreamAbnormalEOF(t *testing.T) {
	raw := sse("response.created", `{"type":"response.created","response":{"id":"resp_e","status":"in_progress","output":[]}}`) +
		sse("response.output_text.delta", `{"type":"response.output_text.delta","delta":"partial"}`)
	got := mustReadAdapted(t, raw, false, true)
	if !strings.HasPrefix(string(got), raw) {
		t.Fatalf("passthrough prefix changed")
	}
	if !strings.Contains(string(got), "event: error\n") || !strings.Contains(string(got), errMsgEOF) {
		t.Fatalf("missing abnormal EOF error event:\n%s", got)
	}
}

func TestAdaptErrorsDoNotLeakContent(t *testing.T) {
	const secret = "TOP_SECRET_MARKER_456"
	created := sse("response.created", `{"type":"response.created","response":{"id":"resp_s","status":"in_progress","output":[]}}`)
	// Truncated event: pending data is discarded, not echoed in the error.
	truncated := created +
		"event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"delta\":\"" + secret + "\""
	malformed := created +
		sse("response.output_text.delta", `{"type":"response.output_text.delta","delta":"`+secret+`"`)
	upstreamErr := sse("error", `{"type":"error","code":"rate_limit","message":"`+secret+`"}`)
	noCompletion := created +
		sse("response.output_text.delta", `{"type":"response.output_text.delta","delta":"`+secret+`"}`)

	for _, tc := range []struct {
		name, body string
	}{
		{"truncated", truncated},
		{"malformed", malformed},
		{"upstream_error", upstreamErr},
		{"eof", noCompletion},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := mustReadAdapted(t, tc.body, true, true)
			found := false
			for _, block := range strings.Split(string(got), "\n\n") {
				if strings.Contains(block, `"error"`) {
					found = true
					if strings.Contains(block, secret) {
						t.Fatalf("error chunk leaked content: %s", block)
					}
				}
			}
			if !found {
				t.Fatalf("missing error chunk: %s", got)
			}
		})
	}
	checkAggregateError(t, noCompletion, true, errMsgEOF, secret)
	checkAggregateError(t, noCompletion, false, errMsgEOF, secret)
	checkAggregateError(t, malformed, false, errMsgMalformed, secret)
}

func checkAggregateError(t *testing.T, raw string, chat bool, message, secret string) {
	t.Helper()
	got, err := io.ReadAll(Adapt(source(raw, 0), chat, false))
	var agg *AggregateError
	if !errors.As(err, &agg) || agg.Message != message {
		t.Fatalf("got %T (%v), want AggregateError(%q)", err, err, message)
	}
	if strings.Contains(string(got), secret) || strings.Contains(err.Error(), secret) {
		t.Fatalf("leaked content in body %q or error %v", got, err)
	}
}

func TestAdaptBoundedReads(t *testing.T) {
	oldLine, oldEvent := maxSSELineBytes, maxSSEEventBytes
	defer func() {
		maxSSELineBytes, maxSSEEventBytes = oldLine, oldEvent
	}()
	maxSSELineBytes = 64
	maxSSEEventBytes = 256
	const secret = "TOP_SECRET_MARKER_789"
	line := sse("response.output_text.delta", `{"type":"response.output_text.delta","delta":"`+strings.Repeat("x", 200)+secret+`"}`)
	got := mustReadAdapted(t, line, true, true)
	if strings.Contains(string(got), secret) || !strings.Contains(string(got), errMsgTooLarge) {
		t.Fatalf("bounded read output = %s", got)
	}

	// Event size limit (line is short but data exceeds max event bytes).
	maxSSELineBytes = 1 << 20
	maxSSEEventBytes = 16
	line = sse("response.output_text.delta", `{"type":"response.output_text.delta","delta":"`+secret+`"}`)
	checkAggregateError(t, line, false, errMsgTooLarge, secret)
}

func TestAdaptCloseCancelsBlockedRead(t *testing.T) {
	for _, mode := range responseModes {
		t.Run(mode.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				pr, pw := io.Pipe()
				defer pw.Close()
				body := &trackingReadCloser{r: pr}
				out := Adapt(body, mode.chat, mode.stream)
				done := make(chan error, 1)
				go func() {
					_, err := out.Read(make([]byte, 64))
					done <- err
				}()
				synctest.Wait()
				if len(done) != 0 {
					t.Fatal("Read returned before Close")
				}
				checkClosed(t, out, body)
				select {
				case err := <-done:
					if err != nil && err != io.EOF {
						t.Fatalf("Read after Close: %v", err)
					}
				case <-time.After(time.Second):
					t.Fatal("Read did not unblock after Close")
				}
			})
		})
	}
}

func TestAdaptPassthroughErrorEventBoundary(t *testing.T) {
	const head = `event: response.created` + "\n" + `data: {"type":"response.created","response":{"id":"resp_t","status":"in_progress","output":[]}}` + "\n\n"
	const partial = `event: response.output_text.delta` + "\n" + `data: {"type":"response.output_text.delta","delta":"hello"`

	for _, chunkSize := range []int{0, 7, 64} {
		got := readChunkedPassthrough(t, head+partial, chunkSize)
		if !strings.HasPrefix(string(got), head+partial) {
			t.Fatalf("chunk %d: passthrough prefix changed:\n%s", chunkSize, got)
		}
		if strings.Contains(string(got), `hello"event: error`) {
			t.Fatalf("chunk %d: error event was concatenated to partial line:\n%s", chunkSize, got)
		}
		checkEOFEvent(t, got)
	}
}

func checkEOFEvent(t *testing.T, got []byte) {
	t.Helper()
	idx := strings.LastIndex(string(got), "\n\nevent: error\n")
	if idx < 0 {
		t.Fatalf("missing separated error event: %s", got)
	}
	block := strings.TrimSpace(string(got)[idx+2:])
	_, data, ok := strings.Cut(block, "\ndata: ")
	if !ok {
		t.Fatalf("missing error payload: %s", block)
	}
	ev := decodeJSON[responsesErrorEvent](t, []byte(data))
	requireEqual(t, ev.Type, "error")
	requireEqual(t, ev.Message, errMsgEOF)
}

func TestAdaptLargeLegalEventsOverOneMiB(t *testing.T) {
	big := strings.Repeat("x", (1<<20)+1024)
	const created = `{"type":"response.created","response":{"id":"resp_big","status":"in_progress","model":"m","output":[]}}`
	deltaData := `{"type":"response.function_call_arguments.delta","item_id":"fc_big","output_index":0,"delta":"` + big + `"}`
	completed := `{"type":"response.completed","response":{"id":"resp_big","status":"completed","model":"m","output":[{"id":"fc_big","type":"function_call","call_id":"call_big","name":"big_tool","arguments":"` + big + `"}],"usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}}`

	prefix := sse("response.created", created)
	suffix := sse("response.function_call_arguments.delta", deltaData) + sse("response.completed", completed)
	raw := prefix + suffix
	got := mustReadAdapted(t, raw, false, true)
	if string(got) != raw {
		t.Fatalf("large event passthrough changed: want %d bytes, got %d", len(raw), len(got))
	}
	added := outputItemAdded(`{"id":"fc_big","type":"function_call","status":"in_progress","call_id":"call_big","name":"big_tool","arguments":""}`)
	parsed := readChatStream(t, prefix+added+suffix)
	if parsed.tools[0] != wantTool("call_big", "big_tool", big) {
		t.Fatalf("tool metadata or arguments changed, got %d bytes", len(parsed.tools[0].Function.Arguments))
	}
}

func outputItemAdded(item string) string {
	return sse("response.output_item.added", `{"type":"response.output_item.added","output_index":0,"item":`+item+`}`)
}

func toolDelta(id, delta string) string {
	return sse("response.function_call_arguments.delta", `{"type":"response.function_call_arguments.delta","item_id":"`+id+`","output_index":0,"delta":`+string(marshalRaw(delta))+`}`)
}

func TestAdaptChatStreamBuffersToolUntilRealIDAndName(t *testing.T) {
	for _, tc := range []struct {
		name, itemID string
		want         chatToolCall
		raw          string
	}{
		{"delta_before_added", "fc_1", wantTool("call_real", "real_tool", `{"a":1}`),
			sse("response.created", `{"type":"response.created","response":{"id":"resp_buf1","created_at":1700000100,"status":"in_progress","model":"m","output":[]}}`) +
				toolDelta("fc_1", `{"a":`) +
				toolDelta("fc_1", `1}`) +
				outputItemAdded(`{"id":"fc_1","type":"function_call","status":"in_progress","call_id":"call_real","name":"real_tool","arguments":""}`) +
				sse("response.output_item.done", `{"type":"response.output_item.done","output_index":0,"item":{"id":"fc_1","type":"function_call","status":"completed","call_id":"call_real","name":"real_tool","arguments":"{\"a\":1}"}}`) +
				sse("response.completed", `{"type":"response.completed","response":{"id":"resp_buf1","created_at":1700000100,"status":"completed","model":"m","output":[{"id":"fc_1","type":"function_call","call_id":"call_real","name":"real_tool","arguments":"{\"a\":1}"}],"usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}}`)},
		{"added_missing_call_id_resolved_by_done", "fc_2", wantTool("call_late", "late_tool", `{"b":2}`),
			sse("response.created", `{"type":"response.created","response":{"id":"resp_buf2","created_at":1700000101,"status":"in_progress","model":"m","output":[]}}`) +
				outputItemAdded(`{"id":"fc_2","type":"function_call","status":"in_progress","name":"late_tool","arguments":""}`) +
				toolDelta("fc_2", `{"b":2}`) +
				sse("response.output_item.done", `{"type":"response.output_item.done","output_index":0,"item":{"id":"fc_2","type":"function_call","status":"completed","call_id":"call_late","name":"late_tool","arguments":"{\"b\":2}"}}`) +
				sse("response.completed", `{"type":"response.completed","response":{"id":"resp_buf2","created_at":1700000101,"status":"completed","model":"m","output":[{"id":"fc_2","type":"function_call","call_id":"call_late","name":"late_tool","arguments":"{\"b\":2}"}],"usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}}`)},
		{"added_missing_call_id_resolved_by_completed_output", "fc_3", wantTool("call_out", "out_tool", `{"c":3}`),
			sse("response.created", `{"type":"response.created","response":{"id":"resp_buf3","created_at":1700000102,"status":"in_progress","model":"m","output":[]}}`) +
				outputItemAdded(`{"id":"fc_3","type":"function_call","status":"in_progress","name":"out_tool","arguments":""}`) +
				toolDelta("fc_3", `{"c":3}`) +
				sse("response.completed", `{"type":"response.completed","response":{"id":"resp_buf3","created_at":1700000102,"status":"completed","model":"m","output":[{"id":"fc_3","type":"function_call","call_id":"call_out","name":"out_tool","arguments":"{\"c\":3}"}],"usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}}`)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			parsed := readChatStream(t, tc.raw)
			requireEqual(t, parsed.tools[0], tc.want)
			requireEqual(t, parsed.finishReason, "tool_calls")
			requireEqual(t, parsed.toolChunks[0].ID, tc.want.ID)
			requireEqual(t, parsed.toolChunks[0].Function.Name, tc.want.Function.Name)
			for _, chunk := range parsed.toolChunks {
				if chunk.ID == tc.itemID || chunk.ID == "call_0" {
					t.Fatalf("wrong tool id: %+v", chunk)
				}
			}
		})
	}
}

func TestAdaptChatStreamRejectsMissingToolFieldsAtTerminal(t *testing.T) {
	for _, tc := range []struct{ name, id, field string }{
		{"missing_call_id", "fc_bad", `"name":"bad_tool"`},
		{"missing_name", "fc_noname", `"call_id":"call_noname"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			item := `{"id":"` + tc.id + `","type":"function_call",` + tc.field
			raw := sse("response.created", `{"type":"response.created","response":{"id":"resp_bad","created_at":1700000110,"status":"in_progress","model":"m","output":[]}}`) +
				outputItemAdded(item+`,"status":"in_progress","arguments":""}`) +
				toolDelta(tc.id, "{}") +
				sse("response.completed", `{"type":"response.completed","response":{"id":"resp_bad","created_at":1700000110,"status":"completed","model":"m","output":[`+item+`,"arguments":"{}"}],"usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}}`)
			got := string(mustReadAdapted(t, raw, true, true))
			if !strings.Contains(got, errMsgToolIncomplete) || strings.Contains(got, "fc_bad") || strings.Contains(got, "call_bad") || strings.Contains(got, "fc_noname") {
				t.Fatalf("missing tool error or leaked tool ID: %s", got)
			}
		})
	}
}

func TestAdaptNonStreamToolIDAndMissingFields(t *testing.T) {
	for _, tc := range []struct {
		name, id, tool, delta, terminal string
		wantCallID                      string
		chat                            bool
	}{
		{"chat_missing_call_id_is_error", "ns", "ns_tool", "{}",
			sse("response.completed", `{"type":"response.completed","response":{"id":"resp_ns","status":"completed","model":"m","output":[{"id":"fc_ns","type":"function_call","name":"ns_tool","arguments":"{}"}],"usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}}`), "", true},
		{"chat_late_call_id_from_item_done", "late", "late_tool", `{"x":1}`,
			sse("response.output_item.done", `{"type":"response.output_item.done","output_index":0,"item":{"id":"fc_late","type":"function_call","status":"completed","call_id":"call_late","name":"late_tool","arguments":"{\"x\":1}"}}`) +
				sse("response.completed", `{"type":"response.completed","response":{"id":"resp_late","status":"completed","model":"m","output":[],"usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}}`), "call_late", true},
		{"responses_fallback_missing_call_id_is_error", "rf", "rf_tool", "{}", sse("response.completed", `{"type":"response.completed"}`), "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			id := "fc_" + tc.id
			raw := sse("response.created", `{"type":"response.created","response":{"id":"resp_`+tc.id+`","status":"in_progress","model":"m","output":[]}}`) +
				outputItemAdded(`{"id":"`+id+`","type":"function_call","status":"in_progress","name":"`+tc.tool+`","arguments":""}`) +
				toolDelta(id, tc.delta) + tc.terminal
			if tc.wantCallID == "" {
				checkAggregateError(t, raw, tc.chat, errMsgToolIncomplete, `"`+id+`"`)
				return
			}
			comp := readCompletion(t, raw)
			requireEqual(t, comp.Choices[0].Message.ToolCalls, []chatToolCall{wantTool(tc.wantCallID, "late_tool", `{"x":1}`)})
		})
	}
}

func TestAdaptChatPartialOutputFallback(t *testing.T) {
	raw := sse("response.created", `{"response":{"id":"r","model":"m","created_at":123}}`) +
		sse("response.output_text.delta", `{"delta":"draft"}`) +
		sse("response.reasoning_text.delta", `{"delta":"reason"}`) +
		sse("response.function_call_arguments.delta", `{"output_index":1,"delta":"{}"}`) +
		sse("response.output_item.done", `{"output_index":1,"item":{"type":"function_call","id":"item","call_id":"call","name":"f","arguments":"ignored"}}`) +
		sse("response.completed", `{"response":{"status":"completed","output":[{"type":"message","content":[{"type":"output_text","text":"final"}]}]}}`)
	comp := readCompletion(t, raw)
	requireEqual(t, comp.ID, "r")
	requireEqual(t, comp.Model, "m")
	requireEqual(t, comp.Created, int64(123))
	msg := comp.Choices[0].Message
	requireEqual(t, msg.Content, new("final"))
	requireEqual(t, msg.ReasoningContent, "reason")
	requireEqual(t, msg.ToolCalls, []chatToolCall{wantTool("call", "f", "{}")})
	requireEqual(t, comp.Choices[0].FinishReason, "tool_calls")
}

func TestAdaptChatStreamBufferedToolArgsAreBounded(t *testing.T) {
	old := maxBufferedToolArgs
	defer func() { maxBufferedToolArgs = old }()
	maxBufferedToolArgs = 16

	raw := sse("response.created", `{"type":"response.created","response":{"id":"resp_cap","created_at":1700000120,"status":"in_progress","model":"m","output":[]}}`) +
		toolDelta("fc_cap", `0123456789abcdef`) +
		toolDelta("fc_cap", `more`)
	got := mustReadAdapted(t, raw, true, true)
	if !strings.Contains(string(got), errMsgTooLarge) {
		t.Fatalf("expected bounded-buffer error, got:\n%s", got)
	}
	if strings.Contains(string(got), `"fc_cap"`) {
		t.Fatalf("buffered item id leaked into tool call chunks:\n%s", got)
	}
}

func TestCheckAggregatePassThroughAndClose(t *testing.T) {
	body := &trackingReadCloser{r: strings.NewReader(realisticSSE())}
	out, err := CheckAggregate(Adapt(body, false, false))
	if err != nil {
		t.Fatalf("CheckAggregate: %v", err)
	}
	resp := decodeJSON[responseObject](t, readBody(t, out))
	checkResponseUsage(t, resp.Usage)
	checkClosed(t, out, body)
}

func failureEvents() map[string]string {
	const failure = `"response":{"id":"resp_f","status":"failed","model":"m","error":{"code":"server_error","message":"TOP_SECRET_MARKER_FAILED"},"usage":{"input_tokens":11,"output_tokens":4,"total_tokens":15,"input_tokens_details":{"cached_tokens":3},"output_tokens_details":{"reasoning_tokens":2}}}}`
	created := sse("response.created", `{"type":"response.created","response":{"id":"resp_f","status":"in_progress","model":"m","output":[]}}`)
	failed := `{"type":"response.failed",` + failure
	return map[string]string{
		"failed_event":            created + sse("response.failed", failed),
		"failed_data_only":        created + sse("", failed),
		"completed_status_failed": created + sse("response.completed", `{"type":"response.completed",`+failure),
	}
}

func TestCheckAggregateFailedCarriesUsageExplicitError(t *testing.T) {
	for name, raw := range failureEvents() {
		for prefix, chat := range map[string]bool{"responses_": false, "chat_": true} {
			t.Run(prefix+name, func(t *testing.T) {
				out, err := CheckAggregate(Adapt(source(raw, 0), chat, false))
				var agg *AggregateError
				if out != nil || !errors.As(err, &agg) || strings.Contains(err.Error(), "TOP_SECRET_MARKER_FAILED") {
					t.Fatalf("unexpected body %v, error %T: %v", out, err, err)
				}
				requireEqual(t, agg.Message, "upstream response failed")
				requireEqual(t, agg.Code, "server_error")
				requireEqual(t, agg.Usage, &AggregateUsage{
					InputTokens: 11, OutputTokens: 4, TotalTokens: 15,
					CachedTokens: 3, ReasoningTokens: 2,
				})
			})
		}
	}
}

func TestAdaptChatStreamFailureNoFinishMarkerAndKeepsUsage(t *testing.T) {
	for name, failure := range failureEvents() {
		t.Run(name, func(t *testing.T) {
			raw := sse("response.created", `{"type":"response.created","response":{"id":"resp_fs","status":"in_progress","model":"m","output":[]}}`) +
				sse("response.output_text.delta", `{"type":"response.output_text.delta","item_id":"msg_1","output_index":0,"delta":"hi"}`) + failure
			got := mustReadAdapted(t, raw, true, true)
			if strings.Contains(string(got), "data: [DONE]") {
				t.Fatalf("failed chat stream must not emit [DONE]:\n%s", got)
			}
			parsed := parseChatStream(t, got)
			if parsed.done {
				t.Fatalf("failed chat stream marked done:\n%s", got)
			}
			if parsed.finishReason != "" {
				t.Fatalf("failed chat stream emitted finish_reason %q:\n%s", parsed.finishReason, got)
			}
			if !strings.Contains(string(got), `"error"`) {
				t.Fatalf("missing error chunk:\n%s", got)
			}
			if parsed.usage == nil || parsed.usage.PromptTokens != 11 || parsed.usage.CompletionTokens != 4 || parsed.usage.TotalTokens != 15 {
				t.Fatalf("failed chat stream usage = %+v", parsed.usage)
			}
		})
	}
}

func TestAdaptChatStreamErrorEventNoDone(t *testing.T) {
	raw := sse("response.created", `{"type":"response.created","response":{"id":"resp_e","status":"in_progress","model":"m","output":[]}}`) +
		sse("error", `{"type":"error","code":"TOP_SECRET_MARKER_ERR","message":"TOP_SECRET_MARKER_ERR","usage":{"input_tokens":6,"output_tokens":3}}`)
	_, failure := CheckAggregate(Adapt(io.NopCloser(strings.NewReader(raw)), false, false))
	var agg *AggregateError
	if !errors.As(failure, &agg) || agg.Usage == nil || agg.Usage.TotalTokens != 9 || strings.Contains(agg.Code, "TOP_SECRET") {
		t.Error("missing usage or unsafe aggregate error")
	}
	got := mustReadAdapted(t, raw, true, true)
	if strings.Contains(string(got), "data: [DONE]") {
		t.Fatalf("error chat stream must not emit [DONE]:\n%s", got)
	}
	if !strings.Contains(string(got), `"total_tokens":9`) {
		t.Error("missing error event usage")
	}
	if strings.Contains(string(got), "TOP_SECRET_MARKER_ERR") {
		t.Fatalf("error stream leaked upstream message:\n%s", got)
	}
}

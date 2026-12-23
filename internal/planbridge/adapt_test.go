package planbridge

import (
	"encoding/json"
	"errors"
	"io"
	"strings"
	"testing"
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

	var b strings.Builder
	b.WriteString(sse("response.created", created))
	b.WriteString(sse("response.in_progress", `{"type":"response.in_progress","response":{"id":"resp_test","status":"in_progress"}}`))
	b.WriteString(sse("response.output_item.added", `{"type":"response.output_item.added","output_index":0,"item":{"id":"rs_1","type":"reasoning","summary":[]}}`))
	b.WriteString(sse("response.reasoning_summary_part.added", `{"type":"response.reasoning_summary_part.added","item_id":"rs_1","output_index":0,"summary_index":0,"part":{"type":"summary_text","text":""}}`))
	b.WriteString(sse("response.reasoning_summary_text.delta", `{"type":"response.reasoning_summary_text.delta","item_id":"rs_1","output_index":0,"summary_index":0,"delta":"Think "}`))
	b.WriteString(sse("response.reasoning_summary_text.delta", `{"type":"response.reasoning_summary_text.delta","item_id":"rs_1","output_index":0,"summary_index":0,"delta":"hard"}`))
	b.WriteString(sse("response.reasoning_summary_text.done", `{"type":"response.reasoning_summary_text.done","item_id":"rs_1","output_index":0,"summary_index":0,"text":"Think hard"}`))
	b.WriteString(sse("response.output_item.done", `{"type":"response.output_item.done","output_index":0,"item":`+reasoningItem+`}`))
	b.WriteString(sse("response.output_item.added", `{"type":"response.output_item.added","output_index":1,"item":{"id":"fc_1","type":"function_call","status":"in_progress","call_id":"call_abc","name":"get_weather","arguments":""}}`))
	b.WriteString(sse("response.function_call_arguments.delta", `{"type":"response.function_call_arguments.delta","item_id":"fc_1","output_index":1,"delta":"{\"city\":"}`))
	b.WriteString(sse("response.function_call_arguments.delta", `{"type":"response.function_call_arguments.delta","item_id":"fc_1","output_index":1,"delta":"\"Paris\"}"}`))
	b.WriteString(sse("response.function_call_arguments.done", `{"type":"response.function_call_arguments.done","item_id":"fc_1","output_index":1,"name":"get_weather","arguments":"{\"city\":\"Paris\"}"}`))
	b.WriteString(sse("response.output_item.done", `{"type":"response.output_item.done","output_index":1,"item":`+functionItem+`}`))
	b.WriteString(sse("response.output_item.added", `{"type":"response.output_item.added","output_index":2,"item":{"id":"msg_1","type":"message","status":"in_progress","role":"assistant","content":[]}}`))
	b.WriteString(sse("response.content_part.added", `{"type":"response.content_part.added","item_id":"msg_1","output_index":2,"content_index":0,"part":{"type":"output_text","text":"","annotations":[]}}`))
	b.WriteString(sse("response.output_text.delta", `{"type":"response.output_text.delta","item_id":"msg_1","output_index":2,"content_index":0,"delta":"It is"}`))
	b.WriteString(sse("response.output_text.delta", `{"type":"response.output_text.delta","item_id":"msg_1","output_index":2,"content_index":0,"delta":" sunny"}`))
	b.WriteString(sse("response.output_text.done", `{"type":"response.output_text.done","item_id":"msg_1","output_index":2,"content_index":0,"text":"It is sunny"}`))
	b.WriteString(sse("response.content_part.done", `{"type":"response.content_part.done","item_id":"msg_1","output_index":2,"content_index":0,"part":{"type":"output_text","text":"It is sunny"}}`))
	b.WriteString(sse("response.output_item.done", `{"type":"response.output_item.done","output_index":2,"item":`+messageItem+`}`))
	b.WriteString(sse("response.completed", completed))
	return b.String()
}

type trackingReadCloser struct {
	r      io.Reader
	closed bool
}

func (t *trackingReadCloser) Read(p []byte) (int, error) { return t.r.Read(p) }
func (t *trackingReadCloser) Close() error {
	t.closed = true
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

func TestAdaptResponsesStreamPassthroughAndClose(t *testing.T) {
	fixture := realisticSSE()
	body := &trackingReadCloser{r: strings.NewReader(fixture)}
	out := Adapt(body, false, true)
	got, err := io.ReadAll(out)
	if err != nil {
		t.Fatalf("ReadAll: %v", err)
	}
	if string(got) != fixture {
		t.Fatalf("passthrough changed bytes\nwant %q\ngot  %q", fixture, got)
	}
	if err := out.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if !body.closed {
		t.Fatalf("Close did not close upstream body")
	}
}

func TestAdaptResponsesNonStreamAggregation(t *testing.T) {
	body := io.NopCloser(strings.NewReader(realisticSSE()))
	out := Adapt(body, false, false)
	got, err := io.ReadAll(out)
	if err != nil {
		t.Fatalf("ReadAll: %v", err)
	}
	var resp responseObject
	if err := json.Unmarshal(got, &resp); err != nil {
		t.Fatalf("aggregate is not valid JSON: %v\n%s", err, got)
	}
	if resp.ID != "resp_test" || resp.Status != "completed" || resp.Model != "gpt-5-codex" {
		t.Fatalf("response meta = %+v", resp)
	}
	if len(resp.Output) != 3 {
		t.Fatalf("output length = %d", len(resp.Output))
	}
	if resp.Output[0].Type != "reasoning" || resp.Output[0].Summary[0].Text != "Think hard" {
		t.Fatalf("reasoning output = %+v", resp.Output[0])
	}
	if resp.Output[1].Type != "function_call" || resp.Output[1].CallID != "call_abc" || resp.Output[1].Name != "get_weather" || resp.Output[1].Arguments != `{"city":"Paris"}` {
		t.Fatalf("function call output = %+v", resp.Output[1])
	}
	if resp.Output[2].Type != "message" || resp.Output[2].Content[0].Text != "It is sunny" {
		t.Fatalf("message output = %+v", resp.Output[2])
	}
	if resp.Usage == nil || resp.Usage.InputTokens != 100 || resp.Usage.OutputTokens != 20 || resp.Usage.TotalTokens != 120 {
		t.Fatalf("usage = %+v", resp.Usage)
	}
}

type parsedChatStream struct {
	chunks       []chatChunk
	done         bool
	reasoning    string
	content      string
	toolArgs     map[int]string
	toolIDs      map[int]string
	toolNames    map[int]string
	finishReason string
	usage        *chatUsage
}

func parseChatStream(t *testing.T, raw []byte) parsedChatStream {
	t.Helper()
	res := parsedChatStream{
		toolArgs:  map[int]string{},
		toolIDs:   map[int]string{},
		toolNames: map[int]string{},
	}
	for _, block := range strings.Split(string(raw), "\n\n") {
		block = strings.TrimSpace(block)
		if block == "" {
			continue
		}
		var data string
		for _, line := range strings.Split(block, "\n") {
			if strings.HasPrefix(line, "data: ") {
				if data != "" {
					data += "\n"
				}
				data += strings.TrimPrefix(line, "data: ")
			}
		}
		if data == "" {
			continue
		}
		if data == "[DONE]" {
			res.done = true
			continue
		}
		var chunk chatChunk
		if err := json.Unmarshal([]byte(data), &chunk); err != nil {
			t.Fatalf("invalid chat chunk %q: %v", data, err)
		}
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
				if tc.ID != "" {
					res.toolIDs[tc.Index] = tc.ID
				}
				if tc.Function.Name != "" {
					res.toolNames[tc.Index] = tc.Function.Name
				}
				res.toolArgs[tc.Index] += tc.Function.Arguments
			}
		}
	}
	return res
}

func TestAdaptChatStreamConversion(t *testing.T) {
	body := io.NopCloser(strings.NewReader(realisticSSE()))
	out := Adapt(body, true, true)
	got, err := io.ReadAll(out)
	if err != nil {
		t.Fatalf("ReadAll: %v", err)
	}
	parsed := parseChatStream(t, got)
	if !parsed.done {
		t.Fatalf("missing [DONE]")
	}
	if parsed.content != "It is sunny" {
		t.Fatalf("content = %q", parsed.content)
	}
	if parsed.reasoning != "Think hard" {
		t.Fatalf("reasoning = %q", parsed.reasoning)
	}
	if parsed.toolIDs[0] != "call_abc" || parsed.toolNames[0] != "get_weather" || parsed.toolArgs[0] != `{"city":"Paris"}` {
		t.Fatalf("tool call = id %q name %q args %q", parsed.toolIDs[0], parsed.toolNames[0], parsed.toolArgs[0])
	}
	if parsed.finishReason != "tool_calls" {
		t.Fatalf("finish_reason = %q", parsed.finishReason)
	}
	if parsed.usage == nil || parsed.usage.PromptTokens != 100 || parsed.usage.CompletionTokens != 20 || parsed.usage.TotalTokens != 120 {
		t.Fatalf("usage = %+v", parsed.usage)
	}
	if parsed.usage.PromptTokensDetails == nil || parsed.usage.PromptTokensDetails.CachedTokens != 5 {
		t.Fatalf("cached tokens = %+v", parsed.usage.PromptTokensDetails)
	}
	if parsed.usage.CompletionTokensDetails == nil || parsed.usage.CompletionTokensDetails.ReasoningTokens != 7 {
		t.Fatalf("reasoning tokens = %+v", parsed.usage.CompletionTokensDetails)
	}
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

func TestAdaptChatNonStreamConversion(t *testing.T) {
	body := io.NopCloser(strings.NewReader(realisticSSE()))
	out := Adapt(body, true, false)
	got, err := io.ReadAll(out)
	if err != nil {
		t.Fatalf("ReadAll: %v", err)
	}
	var comp chatCompletion
	if err := json.Unmarshal(got, &comp); err != nil {
		t.Fatalf("invalid chat completion: %v\n%s", err, got)
	}
	if comp.ID != "resp_test" || comp.Object != "chat.completion" || comp.Model != "gpt-5-codex" {
		t.Fatalf("completion header = %+v", comp)
	}
	if len(comp.Choices) != 1 {
		t.Fatalf("choices = %+v", comp.Choices)
	}
	choice := comp.Choices[0]
	if choice.FinishReason != "tool_calls" {
		t.Fatalf("finish_reason = %q", choice.FinishReason)
	}
	if choice.Message.Content == nil || *choice.Message.Content != "It is sunny" {
		t.Fatalf("content = %v", choice.Message.Content)
	}
	if choice.Message.ReasoningContent != "Think hard" {
		t.Fatalf("reasoning_content = %q", choice.Message.ReasoningContent)
	}
	if len(choice.Message.ToolCalls) != 1 {
		t.Fatalf("tool_calls = %+v", choice.Message.ToolCalls)
	}
	tc := choice.Message.ToolCalls[0]
	if tc.ID != "call_abc" || tc.Type != "function" || tc.Function.Name != "get_weather" || tc.Function.Arguments != `{"city":"Paris"}` {
		t.Fatalf("tool call = %+v", tc)
	}
	if comp.Usage == nil || comp.Usage.PromptTokens != 100 || comp.Usage.CompletionTokens != 20 || comp.Usage.TotalTokens != 120 {
		t.Fatalf("usage = %+v", comp.Usage)
	}
	if comp.Usage.PromptTokensDetails == nil || comp.Usage.PromptTokensDetails.CachedTokens != 5 ||
		comp.Usage.CompletionTokensDetails == nil || comp.Usage.CompletionTokensDetails.ReasoningTokens != 7 {
		t.Fatalf("usage details = %+v", comp.Usage)
	}
}

func TestAdaptChatStreamInterleavedParallelToolCalls(t *testing.T) {
	var b strings.Builder
	b.WriteString(sse("response.created", `{"type":"response.created","response":{"id":"resp_p","created_at":1700000001,"status":"in_progress","model":"m","output":[]}}`))
	b.WriteString(sse("response.output_item.added", `{"type":"response.output_item.added","output_index":0,"item":{"id":"fc_a","type":"function_call","call_id":"call_a","name":"tool_a","arguments":""}}`))
	b.WriteString(sse("response.output_item.added", `{"type":"response.output_item.added","output_index":1,"item":{"id":"fc_b","type":"function_call","call_id":"call_b","name":"tool_b","arguments":""}}`))
	b.WriteString(sse("response.function_call_arguments.delta", `{"type":"response.function_call_arguments.delta","item_id":"fc_a","output_index":0,"delta":"{\"a\":"}`))
	b.WriteString(sse("response.function_call_arguments.delta", `{"type":"response.function_call_arguments.delta","item_id":"fc_b","output_index":1,"delta":"{\"b\":"}`))
	b.WriteString(sse("response.function_call_arguments.delta", `{"type":"response.function_call_arguments.delta","item_id":"fc_a","output_index":0,"delta":"1}"}`))
	b.WriteString(sse("response.function_call_arguments.delta", `{"type":"response.function_call_arguments.delta","item_id":"fc_b","output_index":1,"delta":"2}"}`))
	b.WriteString(sse("response.completed", `{"type":"response.completed","response":{"id":"resp_p","created_at":1700000001,"status":"completed","model":"m","output":[{"id":"fc_a","type":"function_call","call_id":"call_a","name":"tool_a","arguments":"{\"a\":1}"},{"id":"fc_b","type":"function_call","call_id":"call_b","name":"tool_b","arguments":"{\"b\":2}"}],"usage":{"input_tokens":1,"output_tokens":2,"total_tokens":3}}}`))

	out := Adapt(io.NopCloser(strings.NewReader(b.String())), true, true)
	got, err := io.ReadAll(out)
	if err != nil {
		t.Fatalf("ReadAll: %v", err)
	}
	parsed := parseChatStream(t, got)
	if parsed.toolIDs[0] != "call_a" || parsed.toolNames[0] != "tool_a" || parsed.toolArgs[0] != `{"a":1}` {
		t.Fatalf("tool 0 = id %q name %q args %q", parsed.toolIDs[0], parsed.toolNames[0], parsed.toolArgs[0])
	}
	if parsed.toolIDs[1] != "call_b" || parsed.toolNames[1] != "tool_b" || parsed.toolArgs[1] != `{"b":2}` {
		t.Fatalf("tool 1 = id %q name %q args %q", parsed.toolIDs[1], parsed.toolNames[1], parsed.toolArgs[1])
	}
	if parsed.finishReason != "tool_calls" {
		t.Fatalf("finish_reason = %q", parsed.finishReason)
	}
}

func TestAdaptChatStreamIncompleteLength(t *testing.T) {
	var b strings.Builder
	b.WriteString(sse("response.created", `{"type":"response.created","response":{"id":"resp_i","created_at":1700000002,"status":"in_progress","model":"m","output":[]}}`))
	b.WriteString(sse("response.output_text.delta", `{"type":"response.output_text.delta","item_id":"msg_1","output_index":0,"delta":"partial"}`))
	b.WriteString(sse("response.incomplete", `{"type":"response.incomplete","response":{"id":"resp_i","created_at":1700000002,"status":"incomplete","model":"m","incomplete_details":{"reason":"max_output_tokens"},"output":[{"id":"msg_1","type":"message","role":"assistant","content":[{"type":"output_text","text":"partial"}]}],"usage":{"input_tokens":3,"output_tokens":4,"total_tokens":7}}}`))
	out := Adapt(io.NopCloser(strings.NewReader(b.String())), true, true)
	got, err := io.ReadAll(out)
	if err != nil {
		t.Fatalf("ReadAll: %v", err)
	}
	parsed := parseChatStream(t, got)
	if parsed.finishReason != "length" || parsed.content != "partial" {
		t.Fatalf("finish=%q content=%q", parsed.finishReason, parsed.content)
	}
	if parsed.usage == nil || parsed.usage.PromptTokens != 3 || parsed.usage.CompletionTokens != 4 || parsed.usage.TotalTokens != 7 {
		t.Fatalf("incomplete usage = %+v", parsed.usage)
	}
}

func TestAdaptChatStreamDataOnlyEventsAndChunkBoundaries(t *testing.T) {
	var b strings.Builder
	b.WriteString(sse("", `{"type":"response.created","response":{"id":"resp_d","created_at":1700000003,"status":"in_progress","model":"m","output":[]}}`))
	b.WriteString(sse("", `{"type":"response.output_text.delta","item_id":"msg_1","output_index":0,"delta":"hi"}`))
	b.WriteString(sse("", `{"type":"response.completed","response":{"id":"resp_d","created_at":1700000003,"status":"completed","model":"m","output":[{"id":"msg_1","type":"message","role":"assistant","content":[{"type":"output_text","text":"hi"}]}],"usage":{"input_tokens":2,"output_tokens":1,"total_tokens":3}}}`))
	raw := b.String()
	for _, size := range []int{1, 3, 17} {
		body := &trackingReadCloser{r: &chunkReader{r: strings.NewReader(raw), size: size}}
		out := Adapt(body, true, true)
		got, err := io.ReadAll(out)
		if err != nil {
			t.Fatalf("size %d: ReadAll: %v", size, err)
		}
		parsed := parseChatStream(t, got)
		if parsed.content != "hi" || parsed.finishReason != "stop" || !parsed.done {
			t.Fatalf("size %d: parsed = %+v", size, parsed)
		}
	}
}

func TestSubscriptionDoneIsNotAResponsesTerminal(t *testing.T) {
	for _, chat := range []bool{true, false} {
		for _, stream := range []bool{true, false} {
			src := io.NopCloser(strings.NewReader("data: [DONE]\n\n"))
			got, err := io.ReadAll(Adapt(src, chat, stream))
			if stream && !strings.Contains(string(got), `"error"`) || !stream && err == nil {
				t.Errorf("chat=%t stream=%t: missing failure", chat, stream)
			}
		}
	}
}

func TestAdaptResponsesStreamAbnormalEOF(t *testing.T) {
	raw := sse("response.created", `{"type":"response.created","response":{"id":"resp_e","status":"in_progress","output":[]}}`) +
		sse("response.output_text.delta", `{"type":"response.output_text.delta","delta":"partial"}`)
	out := Adapt(io.NopCloser(strings.NewReader(raw)), false, true)
	got, err := io.ReadAll(out)
	if err != nil {
		t.Fatalf("ReadAll: %v", err)
	}
	if !strings.HasPrefix(string(got), raw) {
		t.Fatalf("passthrough prefix changed")
	}
	if !strings.Contains(string(got), "event: error\n") || !strings.Contains(string(got), errMsgEOF) {
		t.Fatalf("missing abnormal EOF error event:\n%s", got)
	}
}

func TestAdaptErrorsDoNotLeakContent(t *testing.T) {
	const secret = "TOP_SECRET_MARKER_456"
	// Truncated event: pending data is discarded, not echoed in the error.
	truncated := sse("response.created", `{"type":"response.created","response":{"id":"resp_s","status":"in_progress","output":[]}}`) +
		"event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"delta\":\"" + secret + "\""
	// Malformed JSON event.
	malformed := sse("response.created", `{"type":"response.created","response":{"id":"resp_s","status":"in_progress","output":[]}}`) +
		sse("response.output_text.delta", `{"type":"response.output_text.delta","delta":"`+secret+`"`)
	// Explicit upstream error with content in the message.
	upstreamErr := sse("error", `{"type":"error","code":"rate_limit","message":"`+secret+`"}`)
	// Truncated mid-delta without completion.
	noCompletion := sse("response.created", `{"type":"response.created","response":{"id":"resp_s","status":"in_progress","output":[]}}`) +
		sse("response.output_text.delta", `{"type":"response.output_text.delta","delta":"`+secret+`"}`)

	for _, tc := range []struct {
		name   string
		body   string
		chat   bool
		stream bool
	}{
		{"chat_stream_truncated", truncated, true, true},
		{"chat_stream_malformed", malformed, true, true},
		{"chat_stream_upstream_error", upstreamErr, true, true},
		{"chat_stream_eof", noCompletion, true, true},
		{"chat_nonstream_eof", noCompletion, true, false},
		{"responses_nonstream_eof", noCompletion, false, false},
		{"responses_nonstream_malformed", malformed, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out := Adapt(io.NopCloser(strings.NewReader(tc.body)), tc.chat, tc.stream)
			got, err := io.ReadAll(out)
			if !tc.stream {
				if err == nil {
					t.Fatalf("expected explicit aggregate error, got body %q", got)
				}
				var aggErr *AggregateError
				if !errors.As(err, &aggErr) {
					t.Fatalf("error = %T (%v), want *AggregateError", err, err)
				}
				if strings.Contains(string(got), secret) || strings.Contains(err.Error(), secret) {
					t.Fatalf("aggregate error leaked upstream content: body=%q err=%v", got, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("ReadAll: %v", err)
			}
			if !strings.Contains(string(got), "error") {
				t.Fatalf("output missing error payload:\n%s", got)
			}
			if tc.chat {
				// Earlier content deltas are legitimate upstream output. Only
				// the error chunk itself must not echo content.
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
					t.Fatalf("missing error chunk:\n%s", got)
				}
			} else if strings.Contains(string(got), secret) {
				t.Fatalf("error output leaked upstream content:\n%s", got)
			}
		})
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
	out := Adapt(io.NopCloser(strings.NewReader(line)), true, true)
	got, err := io.ReadAll(out)
	if err != nil {
		t.Fatalf("ReadAll: %v", err)
	}
	if strings.Contains(string(got), secret) || !strings.Contains(string(got), errMsgTooLarge) {
		t.Fatalf("bounded read output = %s", got)
	}

	// Event size limit (line is short but data exceeds max event bytes).
	maxSSELineBytes = 1 << 20
	maxSSEEventBytes = 16
	line = sse("response.output_text.delta", `{"type":"response.output_text.delta","delta":"`+secret+`"}`)
	out = Adapt(io.NopCloser(strings.NewReader(line)), false, false)
	got, err = io.ReadAll(out)
	if err == nil {
		t.Fatalf("expected explicit bounded aggregate error, got body %q", got)
	}
	var aggErr *AggregateError
	if !errors.As(err, &aggErr) || aggErr.Message != errMsgTooLarge {
		t.Fatalf("bounded event error = %T (%v), want *AggregateError(%q)", err, err, errMsgTooLarge)
	}
	if strings.Contains(string(got), secret) || strings.Contains(err.Error(), secret) {
		t.Fatalf("bounded event output leaked content: body=%q err=%v", got, err)
	}
}

type pipeBody struct {
	r       io.Reader
	closeFn func() error
	closed  chan struct{}
}

func (p *pipeBody) Read(b []byte) (int, error) { return p.r.Read(b) }
func (p *pipeBody) Close() error {
	select {
	case <-p.closed:
	default:
		close(p.closed)
	}
	return p.closeFn()
}

func TestAdaptCloseCancelsBlockedRead(t *testing.T) {
	pr, pw := io.Pipe()
	body := &pipeBody{r: pr, closeFn: func() error { return pw.Close() }, closed: make(chan struct{})}
	out := Adapt(body, true, true)
	done := make(chan error, 1)
	go func() {
		_, err := out.Read(make([]byte, 64))
		done <- err
	}()
	time.Sleep(20 * time.Millisecond)
	if err := out.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	select {
	case <-body.closed:
	case <-time.After(time.Second):
		t.Fatalf("upstream body was not closed")
	}
	select {
	case err := <-done:
		if err != nil && err != io.EOF {
			t.Fatalf("Read after Close: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatalf("Read did not unblock after Close")
	}
}

func TestAdaptPassthroughErrorEventBoundary(t *testing.T) {
	const head = `event: response.created` + "\n" + `data: {"type":"response.created","response":{"id":"resp_t","status":"in_progress","output":[]}}` + "\n\n"
	const partial = `event: response.output_text.delta` + "\n" + `data: {"type":"response.output_text.delta","delta":"hello"`

	for _, chunkSize := range []int{0, 7, 64} {
		body := io.NopCloser(strings.NewReader(head + partial))
		if chunkSize > 0 {
			body = &trackingReadCloser{r: &chunkReader{r: strings.NewReader(head + partial), size: chunkSize}}
		}
		out := Adapt(body, false, true)
		got, err := io.ReadAll(out)
		if err != nil {
			t.Fatalf("chunk %d: ReadAll: %v", chunkSize, err)
		}
		if !strings.HasPrefix(string(got), head+partial) {
			t.Fatalf("chunk %d: passthrough prefix changed:\n%s", chunkSize, got)
		}
		if strings.Contains(string(got), `hello"event: error`) {
			t.Fatalf("chunk %d: error event was concatenated to partial line:\n%s", chunkSize, got)
		}
		idx := strings.LastIndex(string(got), "\n\nevent: error\n")
		if idx < 0 {
			t.Fatalf("chunk %d: missing separated error event:\n%s", chunkSize, got)
		}
		block := strings.TrimSpace(string(got)[idx+2:])
		var data string
		for _, line := range strings.Split(block, "\n") {
			if strings.HasPrefix(line, "data: ") {
				data = strings.TrimPrefix(line, "data: ")
			}
		}
		var ev responsesErrorEvent
		if err := json.Unmarshal([]byte(data), &ev); err != nil {
			t.Fatalf("chunk %d: error event data invalid: %v\n%s", chunkSize, err, block)
		}
		if ev.Type != "error" || ev.Message != errMsgEOF {
			t.Fatalf("chunk %d: error event = %+v", chunkSize, ev)
		}
	}
}

func TestAdaptLargeLegalEventsOverOneMiB(t *testing.T) {
	big := strings.Repeat("x", (1<<20)+1024)
	const created = `{"type":"response.created","response":{"id":"resp_big","status":"in_progress","model":"m","output":[]}}`
	deltaData := `{"type":"response.function_call_arguments.delta","item_id":"fc_big","output_index":0,"delta":"` + big + `"}`
	completed := `{"type":"response.completed","response":{"id":"resp_big","status":"completed","model":"m","output":[{"id":"fc_big","type":"function_call","call_id":"call_big","name":"big_tool","arguments":"` + big + `"}],"usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}}`

	t.Run("passthrough", func(t *testing.T) {
		var b strings.Builder
		b.WriteString(sse("response.created", created))
		b.WriteString(sse("response.function_call_arguments.delta", deltaData))
		b.WriteString(sse("response.completed", completed))
		raw := b.String()
		out := Adapt(io.NopCloser(strings.NewReader(raw)), false, true)
		got, err := io.ReadAll(out)
		if err != nil {
			t.Fatalf("ReadAll: %v", err)
		}
		if string(got) != raw {
			t.Fatalf("large event passthrough was truncated (want %d bytes, got %d)", len(raw), len(got))
		}
	})

	t.Run("chat_stream", func(t *testing.T) {
		var b strings.Builder
		b.WriteString(sse("response.created", created))
		b.WriteString(sse("response.output_item.added", `{"type":"response.output_item.added","output_index":0,"item":{"id":"fc_big","type":"function_call","status":"in_progress","call_id":"call_big","name":"big_tool","arguments":""}}`))
		b.WriteString(sse("response.function_call_arguments.delta", deltaData))
		b.WriteString(sse("response.completed", completed))
		out := Adapt(io.NopCloser(strings.NewReader(b.String())), true, true)
		got, err := io.ReadAll(out)
		if err != nil {
			t.Fatalf("ReadAll: %v", err)
		}
		parsed := parseChatStream(t, got)
		if parsed.toolIDs[0] != "call_big" || parsed.toolNames[0] != "big_tool" {
			t.Fatalf("tool metadata = id %q name %q", parsed.toolIDs[0], parsed.toolNames[0])
		}
		if parsed.toolArgs[0] != big {
			t.Fatalf("tool args length = %d, want %d", len(parsed.toolArgs[0]), len(big))
		}
	})
}

func assertNoWrongToolIDs(t *testing.T, chunks []chatChunk, forbidden ...string) {
	t.Helper()
	for _, chunk := range chunks {
		for _, ch := range chunk.Choices {
			for _, tc := range ch.Delta.ToolCalls {
				for _, bad := range forbidden {
					if tc.ID == bad {
						t.Fatalf("emitted wrong tool id %q: %+v", bad, tc)
					}
				}
			}
		}
	}
}

func firstToolChunk(t *testing.T, chunks []chatChunk) chatToolCallDelta {
	t.Helper()
	for _, chunk := range chunks {
		for _, ch := range chunk.Choices {
			for _, tc := range ch.Delta.ToolCalls {
				return tc
			}
		}
	}
	t.Fatalf("no tool call chunks emitted")
	return chatToolCallDelta{}
}

func TestAdaptChatStreamBuffersToolUntilRealIDAndName(t *testing.T) {
	t.Run("delta_before_added", func(t *testing.T) {
		var b strings.Builder
		b.WriteString(sse("response.created", `{"type":"response.created","response":{"id":"resp_buf1","created_at":1700000100,"status":"in_progress","model":"m","output":[]}}`))
		b.WriteString(sse("response.function_call_arguments.delta", `{"type":"response.function_call_arguments.delta","item_id":"fc_1","output_index":0,"delta":"{\"a\":"}`))
		b.WriteString(sse("response.function_call_arguments.delta", `{"type":"response.function_call_arguments.delta","item_id":"fc_1","output_index":0,"delta":"1}"}`))
		b.WriteString(sse("response.output_item.added", `{"type":"response.output_item.added","output_index":0,"item":{"id":"fc_1","type":"function_call","status":"in_progress","call_id":"call_real","name":"real_tool","arguments":""}}`))
		b.WriteString(sse("response.output_item.done", `{"type":"response.output_item.done","output_index":0,"item":{"id":"fc_1","type":"function_call","status":"completed","call_id":"call_real","name":"real_tool","arguments":"{\"a\":1}"}}`))
		b.WriteString(sse("response.completed", `{"type":"response.completed","response":{"id":"resp_buf1","created_at":1700000100,"status":"completed","model":"m","output":[{"id":"fc_1","type":"function_call","call_id":"call_real","name":"real_tool","arguments":"{\"a\":1}"}],"usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}}`))

		out := Adapt(io.NopCloser(strings.NewReader(b.String())), true, true)
		got, err := io.ReadAll(out)
		if err != nil {
			t.Fatalf("ReadAll: %v", err)
		}
		parsed := parseChatStream(t, got)
		assertNoWrongToolIDs(t, parsed.chunks, "fc_1", "call_0")
		first := firstToolChunk(t, parsed.chunks)
		if first.ID != "call_real" || first.Function.Name != "real_tool" {
			t.Fatalf("first tool chunk = %+v", first)
		}
		if parsed.toolIDs[0] != "call_real" || parsed.toolNames[0] != "real_tool" || parsed.toolArgs[0] != `{"a":1}` {
			t.Fatalf("tool = id %q name %q args %q", parsed.toolIDs[0], parsed.toolNames[0], parsed.toolArgs[0])
		}
		if parsed.finishReason != "tool_calls" {
			t.Fatalf("finish_reason = %q", parsed.finishReason)
		}
	})

	t.Run("added_missing_call_id_resolved_by_done", func(t *testing.T) {
		var b strings.Builder
		b.WriteString(sse("response.created", `{"type":"response.created","response":{"id":"resp_buf2","created_at":1700000101,"status":"in_progress","model":"m","output":[]}}`))
		b.WriteString(sse("response.output_item.added", `{"type":"response.output_item.added","output_index":0,"item":{"id":"fc_2","type":"function_call","status":"in_progress","name":"late_tool","arguments":""}}`))
		b.WriteString(sse("response.function_call_arguments.delta", `{"type":"response.function_call_arguments.delta","item_id":"fc_2","output_index":0,"delta":"{\"b\":2}"}`))
		b.WriteString(sse("response.output_item.done", `{"type":"response.output_item.done","output_index":0,"item":{"id":"fc_2","type":"function_call","status":"completed","call_id":"call_late","name":"late_tool","arguments":"{\"b\":2}"}}`))
		b.WriteString(sse("response.completed", `{"type":"response.completed","response":{"id":"resp_buf2","created_at":1700000101,"status":"completed","model":"m","output":[{"id":"fc_2","type":"function_call","call_id":"call_late","name":"late_tool","arguments":"{\"b\":2}"}],"usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}}`))

		out := Adapt(io.NopCloser(strings.NewReader(b.String())), true, true)
		got, err := io.ReadAll(out)
		if err != nil {
			t.Fatalf("ReadAll: %v", err)
		}
		parsed := parseChatStream(t, got)
		assertNoWrongToolIDs(t, parsed.chunks, "fc_2", "call_0")
		first := firstToolChunk(t, parsed.chunks)
		if first.ID != "call_late" || first.Function.Name != "late_tool" {
			t.Fatalf("first tool chunk = %+v", first)
		}
		if parsed.toolIDs[0] != "call_late" || parsed.toolNames[0] != "late_tool" || parsed.toolArgs[0] != `{"b":2}` {
			t.Fatalf("tool = id %q name %q args %q", parsed.toolIDs[0], parsed.toolNames[0], parsed.toolArgs[0])
		}
	})

	t.Run("added_missing_call_id_resolved_by_completed_output", func(t *testing.T) {
		var b strings.Builder
		b.WriteString(sse("response.created", `{"type":"response.created","response":{"id":"resp_buf3","created_at":1700000102,"status":"in_progress","model":"m","output":[]}}`))
		b.WriteString(sse("response.output_item.added", `{"type":"response.output_item.added","output_index":0,"item":{"id":"fc_3","type":"function_call","status":"in_progress","name":"out_tool","arguments":""}}`))
		b.WriteString(sse("response.function_call_arguments.delta", `{"type":"response.function_call_arguments.delta","item_id":"fc_3","output_index":0,"delta":"{\"c\":3}"}`))
		b.WriteString(sse("response.completed", `{"type":"response.completed","response":{"id":"resp_buf3","created_at":1700000102,"status":"completed","model":"m","output":[{"id":"fc_3","type":"function_call","call_id":"call_out","name":"out_tool","arguments":"{\"c\":3}"}],"usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}}`))

		out := Adapt(io.NopCloser(strings.NewReader(b.String())), true, true)
		got, err := io.ReadAll(out)
		if err != nil {
			t.Fatalf("ReadAll: %v", err)
		}
		parsed := parseChatStream(t, got)
		assertNoWrongToolIDs(t, parsed.chunks, "fc_3", "call_0")
		if parsed.toolIDs[0] != "call_out" || parsed.toolNames[0] != "out_tool" || parsed.toolArgs[0] != `{"c":3}` {
			t.Fatalf("tool = id %q name %q args %q", parsed.toolIDs[0], parsed.toolNames[0], parsed.toolArgs[0])
		}
	})
}

func TestAdaptChatStreamRejectsMissingToolFieldsAtTerminal(t *testing.T) {
	cases := []struct {
		name      string
		itemAdded string
		completed string
	}{
		{
			name:      "missing_call_id",
			itemAdded: `{"id":"fc_bad","type":"function_call","status":"in_progress","name":"bad_tool","arguments":""}`,
			completed: `{"id":"fc_bad","type":"function_call","name":"bad_tool","arguments":"{}"}`,
		},
		{
			name:      "missing_name",
			itemAdded: `{"id":"fc_noname","type":"function_call","status":"in_progress","call_id":"call_noname","arguments":""}`,
			completed: `{"id":"fc_noname","type":"function_call","call_id":"call_noname","arguments":"{}"}`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var b strings.Builder
			b.WriteString(sse("response.created", `{"type":"response.created","response":{"id":"resp_bad","created_at":1700000110,"status":"in_progress","model":"m","output":[]}}`))
			b.WriteString(sse("response.output_item.added", `{"type":"response.output_item.added","output_index":0,"item":`+tc.itemAdded+`}`))
			b.WriteString(sse("response.function_call_arguments.delta", `{"type":"response.function_call_arguments.delta","item_id":"`+mustItemID(t, tc.itemAdded)+`","output_index":0,"delta":"{}"}`))
			b.WriteString(sse("response.completed", `{"type":"response.completed","response":{"id":"resp_bad","created_at":1700000110,"status":"completed","model":"m","output":[`+tc.completed+`],"usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}}`))

			out := Adapt(io.NopCloser(strings.NewReader(b.String())), true, true)
			got, err := io.ReadAll(out)
			if err != nil {
				t.Fatalf("ReadAll: %v", err)
			}
			if !strings.Contains(string(got), errMsgToolIncomplete) {
				t.Fatalf("expected explicit tool error %q, got:\n%s", errMsgToolIncomplete, got)
			}
			if strings.Contains(string(got), "fc_bad") || strings.Contains(string(got), "call_bad") || strings.Contains(string(got), "fc_noname") {
				t.Fatalf("error stream echoed/used item id as call id:\n%s", got)
			}
		})
	}
}

func mustItemID(t *testing.T, item string) string {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal([]byte(item), &m); err != nil {
		t.Fatalf("bad item fixture: %v", err)
	}
	id, _ := m["id"].(string)
	return id
}

func TestAdaptNonStreamToolIDAndMissingFields(t *testing.T) {
	t.Run("chat_missing_call_id_is_error", func(t *testing.T) {
		var b strings.Builder
		b.WriteString(sse("response.created", `{"type":"response.created","response":{"id":"resp_ns","status":"in_progress","model":"m","output":[]}}`))
		b.WriteString(sse("response.output_item.added", `{"type":"response.output_item.added","output_index":0,"item":{"id":"fc_ns","type":"function_call","status":"in_progress","name":"ns_tool","arguments":""}}`))
		b.WriteString(sse("response.function_call_arguments.delta", `{"type":"response.function_call_arguments.delta","item_id":"fc_ns","output_index":0,"delta":"{}"}`))
		b.WriteString(sse("response.completed", `{"type":"response.completed","response":{"id":"resp_ns","status":"completed","model":"m","output":[{"id":"fc_ns","type":"function_call","name":"ns_tool","arguments":"{}"}],"usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}}`))
		out := Adapt(io.NopCloser(strings.NewReader(b.String())), true, false)
		got, err := io.ReadAll(out)
		if err == nil {
			t.Fatalf("expected explicit tool error, got body:\n%s", got)
		}
		var aggErr *AggregateError
		if !errors.As(err, &aggErr) || aggErr.Message != errMsgToolIncomplete {
			t.Fatalf("error = %T (%v), want *AggregateError(%q)", err, err, errMsgToolIncomplete)
		}
		if strings.Contains(string(got), `"fc_ns"`) || strings.Contains(err.Error(), `"fc_ns"`) {
			t.Fatalf("item id was used as tool call id: body=%q err=%v", got, err)
		}
	})

	t.Run("chat_late_call_id_from_item_done", func(t *testing.T) {
		var b strings.Builder
		b.WriteString(sse("response.created", `{"type":"response.created","response":{"id":"resp_late","status":"in_progress","model":"m","output":[]}}`))
		b.WriteString(sse("response.output_item.added", `{"type":"response.output_item.added","output_index":0,"item":{"id":"fc_late","type":"function_call","status":"in_progress","name":"late_tool","arguments":""}}`))
		b.WriteString(sse("response.function_call_arguments.delta", `{"type":"response.function_call_arguments.delta","item_id":"fc_late","output_index":0,"delta":"{\"x\":1}"}`))
		b.WriteString(sse("response.output_item.done", `{"type":"response.output_item.done","output_index":0,"item":{"id":"fc_late","type":"function_call","status":"completed","call_id":"call_late","name":"late_tool","arguments":"{\"x\":1}"}}`))
		b.WriteString(sse("response.completed", `{"type":"response.completed","response":{"id":"resp_late","status":"completed","model":"m","output":[],"usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}}`))
		out := Adapt(io.NopCloser(strings.NewReader(b.String())), true, false)
		got, err := io.ReadAll(out)
		if err != nil {
			t.Fatalf("ReadAll: %v", err)
		}
		var comp chatCompletion
		if err := json.Unmarshal(got, &comp); err != nil {
			t.Fatalf("invalid completion: %v\n%s", err, got)
		}
		if len(comp.Choices) != 1 || len(comp.Choices[0].Message.ToolCalls) != 1 {
			t.Fatalf("completion = %+v", comp)
		}
		tc := comp.Choices[0].Message.ToolCalls[0]
		if tc.ID != "call_late" || tc.Function.Name != "late_tool" || tc.Function.Arguments != `{"x":1}` {
			t.Fatalf("tool call = %+v", tc)
		}
	})

	t.Run("responses_fallback_missing_call_id_is_error", func(t *testing.T) {
		var b strings.Builder
		b.WriteString(sse("response.created", `{"type":"response.created","response":{"id":"resp_rf","status":"in_progress","model":"m","output":[]}}`))
		b.WriteString(sse("response.output_item.added", `{"type":"response.output_item.added","output_index":0,"item":{"id":"fc_rf","type":"function_call","status":"in_progress","name":"rf_tool","arguments":""}}`))
		b.WriteString(sse("response.function_call_arguments.delta", `{"type":"response.function_call_arguments.delta","item_id":"fc_rf","output_index":0,"delta":"{}"}`))
		b.WriteString(sse("response.completed", `{"type":"response.completed"}`))
		out := Adapt(io.NopCloser(strings.NewReader(b.String())), false, false)
		got, err := io.ReadAll(out)
		if err == nil {
			t.Fatalf("expected explicit tool error, got body:\n%s", got)
		}
		var aggErr *AggregateError
		if !errors.As(err, &aggErr) || aggErr.Message != errMsgToolIncomplete {
			t.Fatalf("error = %T (%v), want *AggregateError(%q)", err, err, errMsgToolIncomplete)
		}
		if strings.Contains(string(got), `"fc_rf"`) || strings.Contains(err.Error(), `"fc_rf"`) {
			t.Fatalf("item id was used as tool call id: body=%q err=%v", got, err)
		}
	})
}

func TestAdaptChatStreamBufferedToolArgsAreBounded(t *testing.T) {
	old := maxBufferedToolArgs
	defer func() { maxBufferedToolArgs = old }()
	maxBufferedToolArgs = 16

	var b strings.Builder
	b.WriteString(sse("response.created", `{"type":"response.created","response":{"id":"resp_cap","created_at":1700000120,"status":"in_progress","model":"m","output":[]}}`))
	b.WriteString(sse("response.function_call_arguments.delta", `{"type":"response.function_call_arguments.delta","item_id":"fc_cap","output_index":0,"delta":"0123456789abcdef"}`))
	b.WriteString(sse("response.function_call_arguments.delta", `{"type":"response.function_call_arguments.delta","item_id":"fc_cap","output_index":0,"delta":"more"}`))
	out := Adapt(io.NopCloser(strings.NewReader(b.String())), true, true)
	got, err := io.ReadAll(out)
	if err != nil {
		t.Fatalf("ReadAll: %v", err)
	}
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
	got, err := io.ReadAll(out)
	if err != nil {
		t.Fatalf("ReadAll: %v", err)
	}
	var resp responseObject
	if err := json.Unmarshal(got, &resp); err != nil {
		t.Fatalf("aggregate is not valid JSON: %v\n%s", err, got)
	}
	if resp.Usage == nil || resp.Usage.InputTokens != 100 || resp.Usage.OutputTokens != 20 || resp.Usage.TotalTokens != 120 {
		t.Fatalf("usage = %+v", resp.Usage)
	}
	if err := out.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if !body.closed {
		t.Fatalf("Close did not close the original body")
	}
}

func aggregateFailureFixture(responseStatus, dataOnly bool) string {
	const failedResp = `{"type":"response.failed","response":{"id":"resp_f","status":"failed","model":"m","error":{"code":"server_error","message":"TOP_SECRET_MARKER_FAILED"},"usage":{"input_tokens":11,"output_tokens":4,"total_tokens":15,"input_tokens_details":{"cached_tokens":3},"output_tokens_details":{"reasoning_tokens":2}}}}`
	const completedFailedResp = `{"type":"response.completed","response":{"id":"resp_f","status":"failed","model":"m","error":{"code":"server_error","message":"TOP_SECRET_MARKER_FAILED"},"usage":{"input_tokens":11,"output_tokens":4,"total_tokens":15,"input_tokens_details":{"cached_tokens":3},"output_tokens_details":{"reasoning_tokens":2}}}}`
	var b strings.Builder
	b.WriteString(sse("response.created", `{"type":"response.created","response":{"id":"resp_f","status":"in_progress","model":"m","output":[]}}`))
	data := failedResp
	event := "response.failed"
	if responseStatus {
		data = completedFailedResp
		event = "response.completed"
	}
	if dataOnly {
		b.WriteString(sse("", data))
	} else {
		b.WriteString(sse(event, data))
	}
	return b.String()
}

func TestCheckAggregateFailedCarriesUsageExplicitError(t *testing.T) {
	for _, tc := range []struct {
		name     string
		chat     bool
		response bool
		dataOnly bool
	}{
		{"responses_failed_event", false, false, false},
		{"responses_failed_data_only", false, false, true},
		{"responses_completed_status_failed", false, true, false},
		{"chat_failed_event", true, false, false},
		{"chat_failed_data_only", true, false, true},
		{"chat_completed_status_failed", true, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := &trackingReadCloser{r: strings.NewReader(aggregateFailureFixture(tc.response, tc.dataOnly))}
			out, err := CheckAggregate(Adapt(body, tc.chat, false))
			if err == nil {
				if out != nil {
					out.Close()
				}
				t.Fatalf("expected explicit aggregate failure error")
			}
			if out != nil {
				t.Fatalf("CheckAggregate returned body on error")
			}
			var aggErr *AggregateError
			if !errors.As(err, &aggErr) {
				t.Fatalf("error = %T (%v), want *AggregateError", err, err)
			}
			if aggErr.Message != "upstream response failed" || aggErr.Code != "server_error" {
				t.Fatalf("aggregate error = %+v", aggErr)
			}
			if aggErr.Usage == nil {
				t.Fatalf("aggregate error lost usage")
			}
			if aggErr.Usage.InputTokens != 11 || aggErr.Usage.OutputTokens != 4 ||
				aggErr.Usage.TotalTokens != 15 || aggErr.Usage.CachedTokens != 3 || aggErr.Usage.ReasoningTokens != 2 {
				t.Fatalf("aggregate usage = %+v", aggErr.Usage)
			}
			if strings.Contains(err.Error(), "TOP_SECRET_MARKER_FAILED") {
				t.Fatalf("aggregate error leaked upstream message: %v", err)
			}
		})
	}
}

func TestAdaptChatStreamFailureNoFinishMarkerAndKeepsUsage(t *testing.T) {
	for _, tc := range []struct {
		name     string
		response bool
		dataOnly bool
	}{
		{"failed_event", false, false},
		{"failed_data_only", false, true},
		{"completed_status_failed", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw := sse("response.created", `{"type":"response.created","response":{"id":"resp_fs","status":"in_progress","model":"m","output":[]}}`) +
				sse("response.output_text.delta", `{"type":"response.output_text.delta","item_id":"msg_1","output_index":0,"delta":"hi"}`) +
				aggregateFailureFixture(tc.response, tc.dataOnly)
			out := Adapt(io.NopCloser(strings.NewReader(raw)), true, true)
			got, err := io.ReadAll(out)
			if err != nil {
				t.Fatalf("ReadAll: %v", err)
			}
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
	out := Adapt(io.NopCloser(strings.NewReader(raw)), true, true)
	got, err := io.ReadAll(out)
	if err != nil {
		t.Fatalf("ReadAll: %v", err)
	}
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

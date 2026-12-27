package planbridge

import (
	"io"
	"strings"
	"testing"
)

type failureCall struct{ code, param string }

func (m responseMode) observe(raw string, size int, includeUsage bool) ([]byte, []any, error) {
	var calls []any
	record := func(value any) { calls = append(calls, value) }
	body := AdaptWithObserver(source(raw, size), m.chat, m.stream, includeUsage, ResponseObserver{
		OnCompleted:  func() { record("completed") },
		OnIncomplete: func(reason string) { record("incomplete:" + reason) },
		OnFailure:    func(code, param string) { record(failureCall{code, param}) },
		OnTier:       func(tier string) { record("tier:" + tier) },
		OnUsage:      func(u AggregateUsage) { record(u) },
	})
	defer body.Close()
	out, err := io.ReadAll(body)
	return out, calls, err
}

func (m responseMode) checkServerFailure(t *testing.T, got []byte, err error, usage *AggregateUsage) {
	t.Helper()
	if m.stream {
		requireEqual(t, err, nil)
		requireContains(t, string(got), `"code":"server_error"`)
	} else {
		requireEqual(t, err, &AggregateError{Message: "upstream response failed", Code: "server_error", Usage: usage})
	}
}

func (m responseMode) checkTieredCalls(t *testing.T, calls []any, terminal any, usage AggregateUsage) {
	t.Helper()
	if m.chat && m.stream {
		requireEqual(t, calls, []any{terminal, "tier:fast", usage})
	} else {
		requireEqual(t, calls, []any{usage, terminal, "tier:fast"})
	}
}

func TestAdaptTerminalTransitions(t *testing.T) {
	const response = `{ "status":"completed", "extra":1.00, "service_tier":"priority", "usage":{"input_tokens":7} }`
	usage := AggregateUsage{InputTokens: 7, TotalTokens: 7, CacheUnreported: true}
	testResponseModes(t, func(t *testing.T, mode responseMode) {
		for _, tc := range []struct {
			data string
			call any
		}{
			{`{"type":"response.completed","usage":{"input_tokens":1},"response":` + response + `}`, "completed"},
			{`{"type":"response.incomplete","incomplete_details":{"reason":"limit"},"response":` + response + `}`, "incomplete:limit"},
			{`{"type":"response.failed","delta":{},"error":{"code":"server_error"},"response":` + response + `}`, failureCall{"server_error", ""}},
		} {
			raw := sse("message", tc.data)
			got, calls, err := mode.observe(raw+raw, 0, false)
			mode.checkTieredCalls(t, calls, tc.call, usage)
			if _, failed := tc.call.(failureCall); failed {
				mode.checkServerFailure(t, got, err, &usage)
				continue
			}
			requireEqual(t, err, nil)
			if !mode.chat {
				mode.checkResponsesOutput(t, got, raw, response)
			}
		}
	})
}

func (m responseMode) checkResponsesOutput(t *testing.T, got []byte, raw, response string) {
	t.Helper()
	if m.stream {
		requireEqual(t, string(got), raw)
	} else {
		requireEqual(t, string(got), response)
	}
}

func TestAdaptValidationBeforeSuccess(t *testing.T) {
	usage := AggregateUsage{CacheUnreported: true}
	for _, bad := range []string{`"output":[{"type":"message","content":1}]`, `"id":false`} {
		raw := sse("", `{"type":"response.completed","response":{"status":"completed","usage":{"input_tokens":0},"service_tier":"fast",`+bad+`}}`)
		checkMalformedProjection(t, raw, 1, raw, []any{usage, "completed", "tier:fast"}, []any{usage})
	}
}

func TestAdaptFailureWithInvalidOutputSuppressesTier(t *testing.T) {
	raw := sse("", `{"type":"response.failed","response":{"status":"failed","service_tier":"priority","output":false,"error":{"code":"server_error"}}}`)
	testResponseModes(t, func(t *testing.T, mode responseMode) {
		got, calls, err := mode.observe(raw, 1, false)
		requireEqual(t, calls, []any{failureCall{"server_error", ""}})
		mode.checkServerFailure(t, got, err, nil)
	})
}

func TestAdaptTerminalProjectionKeepsLastResponse(t *testing.T) {
	const last = `{"usage":{"input_tokens":6,"input_tokens":null,"output_tokens":2}}`
	raw := sse("", `{"type":"response.completed","response":{"status":"completed","id":"earlier","service_tier":"priority"},"response":`+last+`}`)
	usage := AggregateUsage{InputTokens: 6, OutputTokens: 2, TotalTokens: 8, CacheUnreported: true}
	testResponseModes(t, func(t *testing.T, mode responseMode) {
		got, calls, err := mode.observe(raw, 1, false)
		requireEqual(t, err, nil)
		mode.checkTieredCalls(t, calls, "completed", usage)
		if mode.chat {
			requireAbsent(t, string(got), "earlier")
			requireContains(t, string(got), `"id":"chatcmpl-planbridge"`)
		} else {
			mode.checkResponsesOutput(t, got, raw, last)
		}
	})
}

func TestAdaptToolIdentityByMode(t *testing.T) {
	raw := outputItemAdded(`{"type":"function_call","id":"item","call_id":"first","name":"run"}`) +
		sse("response.function_call_arguments.delta", `{"item_id":"item","call_id":"other","delta":"a"}`) +
		sse("response.output_item.done", `{"item":{"type":"function_call","id":"item","call_id":"last","name":"other","arguments":"snapshot"}}`) +
		sse("response.completed", `{"response":{"output":[]}}`)
	requireEqual(t, readChatStream(t, raw).tools, map[int]chatToolCall{0: wantTool("first", "run", "a")})
	requireEqual(t, readCompletion(t, raw).Choices[0].Message.ToolCalls, []chatToolCall{wantTool("last", "run", "a")})
}

func TestAdaptDroppedFrameConsumesObserverOnce(t *testing.T) {
	failed := sse("response.failed", `{"response":{"error":{"code":"server_error","param":"input"},"usage":{"input_tokens":4}}}`)
	redacted := sse("response.failed", `{"response":{"error":{"message":"upstream response failed","type":"upstream_error","code":"server_error"},"status":"failed","usage":{"input_tokens":4,"output_tokens":0,"total_tokens":0,"input_tokens_details":null,"output_tokens_details":null}},"type":"response.failed"}`)
	completed := sse("response.completed", `{ "response":{"status":"completed","service_tier":"priority","usage":{"input_tokens":7}} }`)
	incomplete := sse("response.incomplete", `{"response":{"status":"incomplete","incomplete_details":{"reason":"limit"}}}`)
	for _, tc := range []struct {
		name, first, next, want string
		calls                   []any
	}{
		{"failure", failed, completed, redacted + completed, []any{AggregateUsage{InputTokens: 4, TotalTokens: 4, CacheUnreported: true}, failureCall{"server_error", "input"}}},
		{"incomplete", incomplete, failed, redacted, []any{"incomplete:limit"}},
		{"completed", completed, incomplete, incomplete, []any{AggregateUsage{InputTokens: 7, TotalTokens: 7, CacheUnreported: true}, "completed", "tier:fast"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, size := range []int{0, 1} {
				got, calls, err := (responseMode{stream: true}).observe("event: codex.rate_limits\n"+tc.first+tc.next, size, true)
				requireEqual(t, err, nil)
				requireEqual(t, string(got), tc.want)
				requireEqual(t, calls, tc.calls)
			}
		})
	}
}

func checkMalformedProjection(t *testing.T, raw string, size int, passthrough string, streamCalls, aggregateCalls []any) {
	t.Helper()
	testResponseModes(t, func(t *testing.T, mode responseMode) {
		got, calls, err := mode.observe(raw, size, true)
		switch {
		case !mode.stream:
			requireEqual(t, calls, aggregateCalls)
			requireEqual(t, len(got), 0)
			requireEqual(t, err, &AggregateError{Message: errMsgMalformed})
		case mode.chat:
			requireEqual(t, len(calls), 0)
			requireEqual(t, err, nil)
			requireContains(t, string(got), errMsgMalformed)
			requireEqual(t, string(got), sse("", `{"error":{"message":"upstream stream contained invalid data","type":"upstream_error"}}`))
		default:
			requireEqual(t, calls, streamCalls)
			requireEqual(t, err, nil)
			requireEqual(t, string(got), passthrough)
		}
	})
}

func TestAdaptLabeledDoneBeforeCompletion(t *testing.T) {
	final := sse("response.completed", `{"response":{"status":"completed"}}`)
	for _, label := range []string{"response.completed", "response.failed", "response.incomplete", "error"} {
		checkMalformedProjection(t, sse(label, "[DONE]")+final, 1, final, []any{"completed"}, nil)
	}
}

func checkRepeatedUsage(t *testing.T, raw, response string, size int, want *chatUsage, streamUsage AggregateUsage) {
	t.Helper()
	testResponseModes(t, func(t *testing.T, mode responseMode) {
		got, calls, err := mode.observe(raw, size, true)
		requireEqual(t, err, nil)
		if mode.chat && mode.stream {
			requireEqual(t, calls, []any{"completed", streamUsage})
			requireEqual(t, parseChatStream(t, got).usage, want)
			return
		}
		requireEqual(t, calls, []any{AggregateUsage{OutputTokens: 2, TotalTokens: 2, CacheUnreported: true}, "completed"})
		if mode.chat {
			requireEqual(t, decodeJSON[chatCompletion](t, got).Usage, want)
		} else {
			mode.checkResponsesOutput(t, got, raw, response)
		}
	})
}

func TestAdaptRepeatedUsage(t *testing.T) {
	const response = `{"status":"completed","usage":{"input_tokens":9,"input_tokens_details":{"cached_tokens":3}},"usage":{"output_tokens":2}}`
	raw := sse("response.completed", `{"response":`+response+`}`)
	want := &chatUsage{PromptTokens: 9, CompletionTokens: 2, TotalTokens: 11, PromptTokensDetails: &chatPromptTokensDetails{CachedTokens: 3}}
	checkRepeatedUsage(t, raw, response, 1, want, AggregateUsage{InputTokens: 9, OutputTokens: 2, TotalTokens: 11, CachedTokens: 3})
	requireEqual(t, readChatStream(t, raw).usage, want)
	requireEqual(t, readCompletion(t, raw).Usage, want)
}

func TestAdaptRepeatedTopUsageKeepsLastValue(t *testing.T) {
	const response = `{"status":"completed"}`
	raw := sse("response.completed", `{"usage":{"input_tokens":9},"USAGE":{"output_tokens":2},"response":`+response+`}`)
	want := &chatUsage{CompletionTokens: 2, TotalTokens: 2}
	checkRepeatedUsage(t, raw, response, 0, want, AggregateUsage{OutputTokens: 2, TotalTokens: 2, CacheUnreported: true})
}

func TestAdaptRepeatedInvalidUsage(t *testing.T) {
	usage := AggregateUsage{OutputTokens: 2, TotalTokens: 2, CacheUnreported: true}
	for _, prefix := range []string{
		`"usage":{"input_tokens":"bad"}`,
		`"usage":{"output_tokens_details":false}`,
		`"usage":1`,
		`"usage":{"input_tokens":"bad"},"usage":null`,
	} {
		raw := sse("response.completed", `{"response":{"status":"completed",`+prefix+`,"usage":{"output_tokens":2}}}`)
		checkMalformedProjection(t, raw, 0, raw, []any{usage, "completed"}, []any{usage})
	}
}

func TestAdaptRepeatedLegacyError(t *testing.T) {
	for _, tc := range []struct{ data, code string }{
		{`{"response":{"error":{"code":"server_error"},"ERROR":{"param":"input"}}}`, "server_error"},
		{`{"response":{"error":{"code":1},"error":{"code":"server_error"}},"code":"rate_limit"}`, "rate_limit"},
		{`{"error":{"code":"server_error"},"error":{"param":"input"},"code":"rate_limit"}`, "rate_limit"},
	} {
		raw := sse("response.failed", tc.data)
		_, err := io.ReadAll(Adapt(source(raw, 1), true, false))
		requireEqual(t, err, &AggregateError{Message: "upstream response failed", Code: tc.code})
	}
}

func TestAdaptRepeatedTerminalMetadata(t *testing.T) {
	for _, tc := range []struct {
		name, label, data string
		call              any
	}{
		{"nested_error", "response.failed", `{"response":{"error":{"code":"server_error"},"error":{"param":"input"}}}`, failureCall{"server_error", "input"}},
		{"top_error", "error", `{"error":{"code":"server_error"},"error":{"param":"input"}}`, failureCall{"server_error", "input"}},
		{"param_null", "error", `{"code":"server_error","param":"input","param":null}`, failureCall{"server_error", "input"}},
		{"top_details", "response.incomplete", `{"response":{"status":"incomplete"},"incomplete_details":{"reason":"limit"},"incomplete_details":{}}`, "incomplete:limit"},
		{"nested_details", "response.incomplete", `{"response":{"status":"incomplete","incomplete_details":{"reason":"max_output_tokens"},"incomplete_details":null}}`, "incomplete:max_output_tokens"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw := sse(tc.label, tc.data)
			testResponseModes(t, func(t *testing.T, mode responseMode) {
				got, calls, err := mode.observe(raw, 0, true)
				requireEqual(t, calls, []any{tc.call})
				if _, failed := tc.call.(failureCall); failed {
					mode.checkServerFailure(t, got, err, nil)
					return
				}
				requireEqual(t, err, nil)
				if mode.chat && mode.stream {
					requireEqual(t, parseChatStream(t, got).finishReason, "stop")
				} else if mode.chat {
					requireEqual(t, decodeJSON[chatCompletion](t, got).Choices[0].FinishReason, "stop")
				}
			})
		})
	}
}

func BenchmarkAdaptObserver(b *testing.B) {
	for name, raw := range map[string]string{
		"mixed":    realisticSSE(),
		"terminal": sse("", `{"type":"response.completed","response":{"status":"completed","output":[{"type":"message","content":[{"type":"output_text","text":"`+strings.Repeat("x", 64<<10)+`"}]}],"usage":{"input_tokens":10}}}`),
	} {
		for _, mode := range responseModes {
			b.Run(name+"/"+mode.name, func(b *testing.B) {
				observer := ResponseObserver{OnUsage: func(AggregateUsage) {}}
				b.ReportAllocs()
				for b.Loop() {
					body := AdaptWithObserver(source(raw, 0), mode.chat, mode.stream, true, observer)
					_, err := io.Copy(io.Discard, body)
					body.Close()
					if err != nil {
						b.Fatal(err)
					}
				}
			})
		}
	}
}

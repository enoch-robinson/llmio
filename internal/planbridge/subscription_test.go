package planbridge

import (
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"testing"
)

type responseMode struct {
	name         string
	chat, stream bool
}

var responseModes = []responseMode{
	{"responses_stream", false, true},
	{"responses_nonstream", false, false},
	{"chat_stream", true, true},
	{"chat_nonstream", true, false},
}

func testResponseModes(t *testing.T, check func(*testing.T, responseMode)) {
	t.Helper()
	for _, mode := range responseModes {
		t.Run(mode.name, func(t *testing.T) {
			check(t, mode)
		})
	}
}

func TestSubscriptionPrematureMarker(t *testing.T) {
	for _, marker := range []string{"data: [DONE]\n\n", "data: [DONE]", "event: message\ndata: [DONE]\r\n\r\n", "event: response.completed\ndata: [DONE]\n\n", "data: [DONE]\nevent: end\n\n"} {
		got := string(mustReadAdapted(t, marker, false, true))
		requireAbsent(t, got, "[DONE]")
		requireContains(t, got, `"error"`)
	}
}

func (m responseMode) readFailure(t *testing.T, raw string, size int, include bool, wantCode string) (string, error) {
	t.Helper()
	var codes []string
	body := AdaptWithObserver(source(raw, size), m.chat, m.stream, include, ResponseObserver{
		OnFailure: func(code, _ string) { codes = append(codes, code) },
	})
	defer body.Close()
	data, err := io.ReadAll(body)
	out := string(data)
	if !slices.Equal(codes, []string{wantCode}) || (err == nil) != m.stream || strings.Contains(strings.ToLower(out), "private") {
		t.Fatalf("%s codes=%v out=%s err=%v", m.name, codes, out, err)
	}
	return out, err
}

func TestSubscriptionValidatedTerminal(t *testing.T) {
	failed := sse("response.failed", `{"type":"response.failed","response":{"status":"failed","error":{"code":"server_error","message":"private"},"usage":{"input_tokens":5}}}`)
	for _, prefix := range []string{"event: response.completed\n\n", sse("response.completed", "{bad}"), sse("response.completed", "{}")} {
		src := prefix + sse("", "[DONE]") + failed
		for _, size := range []int{1, 1024} {
			out, _ := (responseMode{stream: true}).readFailure(t, src, size, false, "server_error")
			requireAbsent(t, out, "[DONE]", "response.completed")
			requireContains(t, out, `"input_tokens":5`)
		}
	}
}

func TestSubscriptionInvalidCompletionBeforeLimit(t *testing.T) {
	for _, prefix := range []string{
		`data: {"type":"response.completed"}` + "\n\n",
		sse("response.completed", `{"response":{}}`),
		sse("response.completed", `{"response":{"usage":{}}}`),
		sse("response.completed", `{"response":{"usage":{"input_tokens":-1}}}`),
		sse("response.completed", `{"response":{"usage":{"input_tokens":-1}},"usage":{"input_tokens":1}}`),
	} {
		for _, kind := range []string{"", "message", "response.failed"} {
			src := prefix + crlfSSE(kind, `{"type":"response.failed","response":{"status":"failed","error":{"code":"subscription_sharing_usage_limit_exceeded","message":"PRIVATE"},"usage":{"input_tokens":"5"}}}`)
			for _, mode := range responseModes {
				out, _ := mode.readFailure(t, src, 1, false, "subscription_sharing_usage_limit_exceeded")
				requireAbsent(t, out, "response.completed")
			}
		}
	}
}

func TestSubscriptionFailureOverridesCompletion(t *testing.T) {
	for _, label := range []string{"response.completed", "response.output_item.added", "response.failed"} {
		src := sse(label, `{"type":"response.failed","delta":1,"service_tier":[],"response":{"service_tier":{"PRIVATE":1},"error":{"code":"server_error","message":"PRIVATE"},"usage":{"input_tokens":5,"output_tokens":2}}}`)
		for _, mode := range responseModes {
			out, err := mode.readFailure(t, src, 0, true, "server_error")
			requireAbsent(t, out, "[DONE]")
			if mode.stream {
				requireContains(t, out, `"error"`, `"usage":{`, `_tokens":5`)
			} else if agg, ok := errors.AsType[*AggregateError](err); !ok || agg.Usage == nil || agg.Usage.TotalTokens != 7 {
				t.Fatalf("missing aggregate failure usage: %v", err)
			}
		}
	}
}

func TestSubscriptionSSEFirstLine(t *testing.T) {
	for _, newline := range []string{"\n", "\r\n", "\r"} {
		src := "\ufeff" + `data: {"type":"response.failed","response":{"error":{"code":"server_error","message":"PRIVATE"}}}` + newline + newline
		for _, mode := range responseModes {
			mode.readFailure(t, src, 1, false, "server_error")
		}
	}
}

func TestSubscriptionAdditionalBoundaries(t *testing.T) {
	choice := `{"input":"hi","tool_choice":{"type":"allowed_tools","mode":"auto","tools":[{"type":"function","name":"run"}]}}`
	checkPreparedFields(t, choice, false, `"type":"allowed_tools"`)
	for _, raw := range []string{`{"input":"hi","tools":[{"type":"unknown_hosted"}]}`, `{"input":[{"type":"additional_tools","tools":[{"type":"unknown_hosted"}]}]}`} {
		if _, err := Prepare([]byte(raw), "m", false); err == nil {
			t.Errorf("accepted %s", raw)
		}
	}
	for _, part := range []string{`{"file_id":"foreign"}`, `{"file_url":"https://example.org"}`, `{"file_data":1,"filename":"x"}`} {
		raw := `{"messages":[{"role":"user","content":[{"type":"file","file":` + part + `}]}]}`
		if _, err := Prepare([]byte(raw), "m", true); err == nil || strings.Contains(err.Error(), "foreign") {
			t.Errorf("bad file handling: %v", err)
		}
	}
	raw := sse("response.refusal.done", `{"refusal":"declined"}`) + sse("response.completed", `{"response":{"status":"completed","output":[{"type":"reasoning"}]}}`)
	for _, stream := range []bool{false, true} {
		checkRefusal(t, raw, stream)
	}
}

func TestSubscriptionTerminalObserver(t *testing.T) {
	for _, tc := range []struct {
		data string
		want any
	}{
		{`{"type":"response.completed","response":{"status":"completed"}}`, "completed"},
		{`{"type":"response.failed","response":{"error":{"code":"bad","param":"tools","message":"private"}}}`, failureCall{"bad", "tools"}},
		{`{"type":"error","code":"bad","param":"model","message":"private"}`, failureCall{"bad", "model"}},
		{`{"type":"response.completed","response":{"status":"failed","error":{"code":"bad","param":"input"}}}`, failureCall{"bad", "input"}},
		{`{"type":"response.incomplete","response":{"incomplete_details":{"reason":"content_filter"}}}`, "incomplete:content_filter"},
		{`{"type":"response.incomplete","response":{"output":[],"incomplete_details":{"reason":"max_output_tokens"}}}`, "incomplete:max_output_tokens"},
		{`{"type":"response.incomplete","response":{"status":"incomplete"},"incomplete_details":{"reason":"max_output_tokens"}}`, "incomplete:max_output_tokens"},
		{`{"type":"response.completed","response":{"status":"incomplete","incomplete_details":{"reason":"max_output_tokens"}}}`, "incomplete:max_output_tokens"},
	} {
		raw := sse("", tc.data)
		_, failed := tc.want.(failureCall)
		testResponseModes(t, func(t *testing.T, mode responseMode) {
			out, calls, err := mode.observe(raw+raw, 0, false)
			requireEqual(t, calls, []any{tc.want})
			requireEqual(t, err != nil, failed && !mode.stream)
			if mode.chat {
				switch tc.want {
				case "incomplete:content_filter":
					requireContains(t, string(out), `"finish_reason":"content_filter"`)
				case "incomplete:max_output_tokens":
					requireContains(t, string(out), `"finish_reason":"length"`)
				}
			}
		})
	}
}

func TestSubscriptionCacheWriteUsage(t *testing.T) {
	for _, tc := range []struct {
		input   string
		cached  int64
		missing bool
		write   *int64
		details *CacheWriteTokensDetails
	}{
		{`false`, 0, true, nil, nil},
		{`{"cached_tokens":-1,"cache_write_tokens":0}`, 0, true, new(int64(0)), nil},
		{`{"cached_tokens":"bad","cache_write_tokens":3,"cache_write_tokens_details":false}`, 0, true, new(int64(3)), nil},
		{`{"cached_tokens":2,"cache_write_tokens":null,"cache_write_tokens_details":{"ttl_30m_tokens":null,"ttl_12h_tokens":-1}}`, 2, false, nil, nil},
		{`{"cached_tokens":0,"cache_write_tokens":-2,"cache_write_tokens_details":{"ttl_30m_tokens":0,"ttl_12h_tokens":1.5}}`, 0, false, nil, &CacheWriteTokensDetails{TTL30mTokens: new(int64(0))}},
		{`{"cached_tokens":1,"cache_write_tokens":{},"cache_write_tokens_details":{"ttl_30m_tokens":9223372036854775808,"ttl_12h_tokens":2}}`, 1, false, nil, &CacheWriteTokensDetails{TTL12hTokens: new(int64(2))}},
	} {
		raw := sse("response.completed", `{"response":{"status":"completed","output":[],"usage":{"input_tokens":4,"output_tokens":2,"input_tokens_details":`+tc.input+`}}}`)
		for _, stream := range []bool{false, true} {
			var calls []AggregateUsage
			body := AdaptWithObserver(source(raw, 0), true, stream, true, ResponseObserver{
				OnUsage: func(u AggregateUsage) { calls = append(calls, u) },
			})
			got := string(readBody(t, body))
			requireEqual(t, strings.Contains(got, `"cache_write_tokens`), false)
			requireEqual(t, calls, []AggregateUsage{{InputTokens: 4, OutputTokens: 2, TotalTokens: 6,
				CachedTokens: tc.cached, CacheUnreported: tc.missing, CacheWriteTokens: tc.write, CacheWriteTokensDetails: tc.details}})
		}
	}
}

func TestSubscriptionChatStreamZeroCacheUsage(t *testing.T) {
	for _, tc := range []struct {
		name    string
		details string
		want    []AggregateUsage
	}{
		{"read", `{"cached_tokens":0}`, []AggregateUsage{{}}},
		{"write", `{"cache_write_tokens":0}`, []AggregateUsage{{CacheUnreported: true, CacheWriteTokens: new(int64(0))}}},
		{"ttl", `{"cache_write_tokens_details":{"ttl_12h_tokens":0}}`, []AggregateUsage{{CacheUnreported: true, CacheWriteTokensDetails: &CacheWriteTokensDetails{TTL12hTokens: new(int64(0))}}}},
		{"absent", `{}`, nil},
		{"invalid", `{"cached_tokens":-1,"cache_write_tokens":"bad"}`, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, event := range []string{"response.completed", "response.failed"} {
				for _, include := range []bool{false, true} {
					raw := sse(event, `{"response":{"usage":{"input_tokens":0,"output_tokens":0,"total_tokens":0,"input_tokens_details":`+tc.details+`}}}`)
					var calls []AggregateUsage
					body := AdaptWithObserver(source(raw, 0), true, true, include, ResponseObserver{
						OnUsage: func(u AggregateUsage) { calls = append(calls, u) },
					})
					got := string(readBody(t, body))
					requireEqual(t, calls, tc.want)
					requireEqual(t, strings.Contains(got, `"choices":[],"usage":`), include)
					requireEqual(t, strings.Contains(got, `"cached_tokens":0`), include && tc.name == "read")
					requireEqual(t, strings.Contains(got, `"cache_write_tokens`), false)
				}
			}
		})
	}
}

func TestSubscriptionUsageObserver(t *testing.T) {
	for _, event := range []string{"response.completed", "response.failed"} {
		for _, include := range []bool{true, false} {
			for _, tc := range []struct {
				details string
				want    AggregateUsage
			}{
				{"", AggregateUsage{InputTokens: 4, OutputTokens: 2, TotalTokens: 6, CacheUnreported: true}},
				{`,"input_tokens_details":{"cached_tokens":0}`, AggregateUsage{InputTokens: 4, OutputTokens: 2, TotalTokens: 6}},
				{`,"input_tokens_details":{"cached_tokens":3}`, AggregateUsage{InputTokens: 4, OutputTokens: 2, TotalTokens: 6, CachedTokens: 3}},
			} {
				raw := sse(event, `{"response":{"usage":{"input_tokens":4,"output_tokens":2`+tc.details+`}}}`)
				var calls []AggregateUsage
				body := AdaptWithObserver(source(raw, 0), true, true, include, ResponseObserver{
					OnUsage: func(u AggregateUsage) { calls = append(calls, u) },
				})
				got := string(readBody(t, body))
				requireEqual(t, calls, []AggregateUsage{tc.want})
				requireEqual(t, strings.Contains(got, `"usage":`), include)
				requireEqual(t, strings.Contains(got, `"choices":[],"usage":`), include)
				requireEqual(t, strings.Contains(got, `"cached_tokens":`), include && !tc.want.CacheUnreported)
			}
		}
	}
}

func checkRefusal(t *testing.T, raw string, stream bool) {
	t.Helper()
	got := mustReadAdapted(t, raw, true, stream)
	requireEqual(t, strings.Count(string(got), `"refusal":"declined"`), 1)
}

func TestSubscriptionRefusal(t *testing.T) {
	item := `{"type":"message","content":[{"type":"refusal","refusal":"declined"}]}`
	for _, prefix := range []string{"", sse("response.output_item.done", `{"item":`+item+`}`), sse("response.refusal.delta", `{"delta":"declined"}`)} {
		raw := sse("response.output_text.delta", `{"delta":"before"}`) + prefix + sse("response.completed", `{"response":{"output":[`+item+`]}}`)
		checkRefusal(t, raw, true)
	}
}

func checkPreparedFields(t *testing.T, raw string, chat bool, fields ...string) {
	t.Helper()
	got, err := Prepare([]byte(raw), "m", chat)
	requireEqual(t, err, nil)
	requireContains(t, string(got), fields...)
}

func TestSubscriptionHistory(t *testing.T) {
	raw := `{"messages":[{"role":"assistant","content":null,"refusal":"declined"},{"role":"user","content":[{"type":"file","file":{"filename":"a.pdf","file_data":"data:application/pdf;base64,YQ=="}}]}]}`
	checkPreparedFields(t, raw, true, `"refusal":"declined"`, `"type":"input_file"`, `"file_data":"data:application/pdf;base64,YQ=="`)
	raw = `{"input":[{"type":"web_search_call","id":"ws","status":"completed"},{"role":"assistant","content":[{"type":"output_text","text":"answer","annotations":[{"type":"url_citation","url":"https://example.org"}]}]},{"role":"user","content":"more"}]}`
	checkPreparedFields(t, raw, false, `"type":"web_search_call"`, "https://example.org", `"text":"answer"`)
	for _, bad := range []string{`{"input":[{"type":"file_search_call"}]}`, `{"input":[{"type":"unknown_call"}]}`, `{"input":[{"role":"user","content":[{"type":"input_file","file_id":"foreign"}]}]}`} {
		if _, err := Prepare([]byte(bad), "m", false); err == nil {
			t.Errorf("accepted %s", bad)
		}
	}
}

func TestSubscriptionOpenCode(t *testing.T) {
	for _, chat := range []bool{false, true} {
		key, limit := "input", "max_output_tokens"
		if chat {
			key, limit = "messages", "max_completion_tokens"
		}
		tools := make([]any, 11)
		for i := range tools {
			fn := map[string]any{"name": fmt.Sprintf("tool_%d", i), "parameters": map[string]any{"type": "object"}}
			if chat {
				tools[i] = map[string]any{"type": "function", "function": fn}
			} else {
				fn["type"] = "function"
				tools[i] = fn
			}
		}
		raw := marshalRaw(map[string]any{key: []any{map[string]string{"role": "user", "content": "go"}}, "tools": tools, limit: 4096, "stream": true, "stream_options": map[string]bool{"include_usage": true}, "temperature": 0, "seed": nil, "reasoning_effort": "high"})
		got, drops, err := PrepareWithDrops(raw, "m", chat)
		want := []string{limit, "temperature"}
		if !chat {
			want = append(want, "stream_options")
		}
		if err != nil || !slices.Equal(drops, want) || strings.Count(string(got), `"name":"tool_`) != 11 || !strings.Contains(string(got), `"effort":"high"`) || strings.Contains(string(got), limit) {
			t.Errorf("chat=%t drops=%v body=%s err=%v", chat, drops, got, err)
		}
	}
}

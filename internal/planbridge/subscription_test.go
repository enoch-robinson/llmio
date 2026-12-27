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

func TestSubscriptionPrematureMarker(t *testing.T) {
	for _, marker := range []string{"data: [DONE]\n\n", "data: [DONE]", "event: message\ndata: [DONE]\r\n\r\n", "event: response.completed\ndata: [DONE]\n\n", "data: [DONE]\nevent: end\n\n"} {
		got, err := io.ReadAll(Adapt(io.NopCloser(strings.NewReader(marker)), false, true))
		if err != nil || strings.Contains(string(got), "[DONE]") || !strings.Contains(string(got), `"error"`) {
			t.Errorf("unexpected marker output %q: %v", got, err)
		}
	}
}

func (m responseMode) readFailure(t *testing.T, raw string, size int, include bool, wantCode string) (string, error) {
	t.Helper()
	var codes []string
	body := AdaptWithOptions(source(raw, size), m.chat, m.stream, include, func(code, _ string) {
		codes = append(codes, code)
	}, nil, nil)
	defer body.Close()
	data, err := io.ReadAll(body)
	out := string(data)
	if !slices.Equal(codes, []string{wantCode}) || (err == nil) != m.stream || strings.Contains(strings.ToLower(out), "private") {
		t.Fatalf("%s codes=%v out=%s err=%v", m.name, codes, out, err)
	}
	return out, err
}

func TestSubscriptionValidatedTerminal(t *testing.T) {
	for _, prefix := range []string{"event: response.completed\n\n", "event: response.completed\ndata: {bad}\n\n", "event: response.completed\ndata: {}\n\n"} {
		for _, size := range []int{1, 1024} {
			src := prefix + "data: [DONE]\n\n" + sse("response.failed", `{"type":"response.failed","response":{"status":"failed","error":{"code":"server_error","message":"private"},"usage":{"input_tokens":5}}}`)
			out, _ := (responseMode{stream: true}).readFailure(t, src, size, false, "server_error")
			if strings.Contains(out, "[DONE]") || strings.Contains(out, "response.completed") || !strings.Contains(out, `"input_tokens":5`) {
				t.Errorf("unexpected failure output: %s", out)
			}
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
				if strings.Contains(out, "response.completed") {
					t.Errorf("%s: forwarded invalid completion: %s", mode.name, out)
				}
			}
		}
	}
}

func TestSubscriptionFailureOverridesCompletion(t *testing.T) {
	for _, label := range []string{"response.completed", "response.output_item.added", "response.failed"} {
		src := sse(label, `{"type":"response.failed","delta":1,"service_tier":[],"response":{"service_tier":{"PRIVATE":1},"error":{"code":"server_error","message":"PRIVATE"},"usage":{"input_tokens":5,"output_tokens":2}}}`)
		for _, mode := range responseModes {
			out, err := mode.readFailure(t, src, 0, true, "server_error")
			if strings.Contains(out, "[DONE]") {
				t.Fatalf("%s %s: unexpected DONE: %s", mode.name, label, out)
			}
			if mode.stream {
				if !strings.Contains(out, `"error"`) || !strings.Contains(out, `"usage":{`) || !strings.Contains(out, `_tokens":5`) {
					t.Fatalf("missing streamed failure or usage: %s", out)
				}
			} else {
				var agg *AggregateError
				if !errors.As(err, &agg) || agg.Usage == nil || agg.Usage.TotalTokens != 7 {
					t.Fatalf("missing aggregate failure usage: %v", err)
				}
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
	if got, err := Prepare([]byte(choice), "m", false); err != nil || !strings.Contains(string(got), `"type":"allowed_tools"`) {
		t.Errorf("lost allowed_tools choice: %s, %v", got, err)
	}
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
	for _, stream := range []bool{false, true} {
		raw := sse("response.refusal.done", `{"refusal":"declined"}`) + sse("response.completed", `{"response":{"status":"completed","output":[{"type":"reasoning"}]}}`)
		got, err := io.ReadAll(Adapt(io.NopCloser(strings.NewReader(raw)), true, stream))
		if err != nil || strings.Count(string(got), `"refusal":"declined"`) != 1 {
			t.Errorf("stream=%t: %s, %v", stream, got, err)
		}
	}
}

func TestSubscriptionTerminalObserver(t *testing.T) {
	for _, tc := range []struct{ data, want string }{
		{`{"type":"response.completed","response":{"status":"completed"}}`, "completed"},
		{`{"type":"response.failed","response":{"error":{"code":"bad","param":"tools","message":"private"}}}`, "bad:tools"},
		{`{"type":"error","code":"bad","param":"model","message":"private"}`, "bad:model"},
		{`{"type":"response.completed","response":{"status":"failed","error":{"code":"bad","param":"input"}}}`, "bad:input"},
		{`{"type":"response.incomplete","response":{"incomplete_details":{"reason":"content_filter"}}}`, "content_filter"},
		{`{"type":"response.completed","response":{"status":"incomplete","incomplete_details":{"reason":"max_output_tokens"}}}`, "max_output_tokens"},
	} {
		for _, mode := range responseModes {
			var calls []string
			src := source(strings.Repeat(sse("", tc.data), 2), 0)
			body := AdaptWithObserver(src, mode.chat, mode.stream, false, ResponseObserver{
				OnFailure:    func(code, param string) { calls = append(calls, code+":"+param) },
				OnIncomplete: func(reason string) { calls = append(calls, reason) },
				OnCompleted:  func() { calls = append(calls, "completed") },
			})
			_, err := io.ReadAll(body)
			if (err != nil) != (!mode.stream && strings.Contains(tc.want, ":")) || !slices.Equal(calls, []string{tc.want}) {
				t.Errorf("%s want=%s calls=%v err=%v", mode.name, tc.want, calls, err)
			}
		}
	}
}

func TestSubscriptionUsageObserver(t *testing.T) {
	for _, event := range []string{"response.completed", "response.failed"} {
		for _, include := range []bool{true, false} {
			for _, cached := range []string{"", "0", "3"} {
				details := ""
				if cached != "" {
					details = `,"input_tokens_details":{"cached_tokens":` + cached + `}`
				}
				raw := sse(event, `{"response":{"usage":{"input_tokens":4,"output_tokens":2`+details+`}}}`)
				var calls []AggregateUsage
				body := AdaptWithOptions(source(raw, 0), true, true, include, nil, nil, func(u AggregateUsage) { calls = append(calls, u) })
				got := string(readBody(t, body))
				want := AggregateUsage{InputTokens: 4, OutputTokens: 2, TotalTokens: 6, CacheUnreported: cached == ""}
				if cached == "3" {
					want.CachedTokens = 3
				}
				requireEqual(t, calls, []AggregateUsage{want})
				requireEqual(t, strings.Contains(got, `"usage":`), include)
				requireEqual(t, strings.Contains(got, `"choices":[],"usage":`), include)
				requireEqual(t, strings.Contains(got, `"cached_tokens":`), include && cached != "")
			}
		}
	}
}

func TestSubscriptionRefusal(t *testing.T) {
	item := `{"type":"message","content":[{"type":"refusal","refusal":"declined"}]}`
	for _, prefix := range []string{"", sse("response.output_item.done", `{"item":`+item+`}`), sse("response.refusal.delta", `{"delta":"declined"}`)} {
		raw := sse("response.output_text.delta", `{"delta":"before"}`) + prefix + sse("response.completed", `{"response":{"output":[`+item+`]}}`)
		got, err := io.ReadAll(Adapt(io.NopCloser(strings.NewReader(raw)), true, true))
		if err != nil || strings.Count(string(got), `"refusal":"declined"`) != 1 {
			t.Errorf("refusal output %s: %v", got, err)
		}
	}
}

func TestSubscriptionHistory(t *testing.T) {
	raw := `{"messages":[{"role":"assistant","content":null,"refusal":"declined"},{"role":"user","content":[{"type":"file","file":{"filename":"a.pdf","file_data":"data:application/pdf;base64,YQ=="}}]}]}`
	got, err := Prepare([]byte(raw), "m", true)
	if err != nil || !strings.Contains(string(got), `"refusal":"declined"`) || !strings.Contains(string(got), `"type":"input_file"`) || !strings.Contains(string(got), `"file_data":"data:application/pdf;base64,YQ=="`) {
		t.Errorf("chat history %s: %v", got, err)
	}
	raw = `{"input":[{"type":"web_search_call","id":"ws","status":"completed"},{"role":"assistant","content":[{"type":"output_text","text":"answer","annotations":[{"type":"url_citation","url":"https://example.org"}]}]},{"role":"user","content":"more"}]}`
	got, err = Prepare([]byte(raw), "m", false)
	if err != nil || !strings.Contains(string(got), `"type":"web_search_call"`) || !strings.Contains(string(got), "https://example.org") || !strings.Contains(string(got), `"text":"answer"`) {
		t.Errorf("search history %s: %v", got, err)
	}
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

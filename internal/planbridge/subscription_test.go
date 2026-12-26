package planbridge

import (
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"testing"
)

func TestSubscriptionPrematureMarker(t *testing.T) {
	for _, marker := range []string{"data: [DONE]\n\n", "data: [DONE]", "event: message\ndata: [DONE]\r\n\r\n", "event: response.completed\ndata: [DONE]\n\n", "data: [DONE]\nevent: end\n\n"} {
		got, err := io.ReadAll(Adapt(io.NopCloser(strings.NewReader(marker)), false, true))
		if err != nil || strings.Contains(string(got), "[DONE]") || !strings.Contains(string(got), `"error"`) {
			t.Errorf("unexpected marker output %q: %v", got, err)
		}
	}
}

func TestSubscriptionValidatedTerminal(t *testing.T) {
	for _, prefix := range []string{"event: response.completed\n\n", "event: response.completed\ndata: {bad}\n\n", "event: response.completed\ndata: {}\n\n"} {
		for _, size := range []int{1, 1024} {
			src := prefix + "data: [DONE]\n\n" + sse("response.failed", `{"type":"response.failed","response":{"status":"failed","error":{"code":"server_error","message":"private"},"usage":{"input_tokens":5}}}`)
			var code string
			body := AdaptWithOptions(io.NopCloser(&chunkReader{r: strings.NewReader(src), size: size}), false, true, false, func(c, _ string) { code = c }, nil, nil)
			out, err := io.ReadAll(body)
			body.Close()
			if err != nil || code != "server_error" || strings.Contains(string(out), "private") || strings.Contains(string(out), "[DONE]") || strings.Contains(string(out), "response.completed") || !strings.Contains(string(out), `"input_tokens":5`) {
				t.Errorf("code=%q output=%s err=%v", code, out, err)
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
			for _, chat := range []bool{true, false} {
				for _, stream := range []bool{true, false} {
					src := prefix + crlfSSE(kind, `{"type":"response.failed","response":{"status":"failed","error":{"code":"subscription_sharing_usage_limit_exceeded","message":"PRIVATE"},"usage":{"input_tokens":"5"}}}`)
					var code string
					body := AdaptWithOptions(io.NopCloser(&chunkReader{r: strings.NewReader(src), size: 1}), chat, stream, false, func(c, _ string) { code = c }, nil, nil)
					out, err := io.ReadAll(body)
					body.Close()
					if code != "subscription_sharing_usage_limit_exceeded" || strings.Contains(string(out), "PRIVATE") || strings.Contains(string(out), "response.completed") || (err == nil) != stream {
						t.Fatalf("chat=%t stream=%t kind=%s code=%q out=%s err=%v", chat, stream, kind, code, out, err)
					}
				}
			}
		}
	}
}

func TestSubscriptionFailureOverridesCompletion(t *testing.T) {
	for _, label := range []string{"response.completed", "response.output_item.added", "response.failed"} {
		for _, chat := range []bool{true, false} {
			for _, stream := range []bool{true, false} {
				src := sse(label, `{"type":"response.failed","delta":1,"service_tier":[],"response":{"service_tier":{"PRIVATE":1},"error":{"code":"server_error","message":"PRIVATE"},"usage":{"input_tokens":5,"output_tokens":2}}}`)
				var code string
				body := AdaptWithOptions(io.NopCloser(strings.NewReader(src)), chat, stream, true, func(c, _ string) { code = c }, nil, nil)
				out, err := io.ReadAll(body)
				body.Close()
				if code != "server_error" || strings.Contains(string(out), "PRIVATE") || strings.Contains(string(out), "[DONE]") || (err == nil) != stream || stream && !strings.Contains(string(out), `"error"`) {
					t.Errorf("%s chat=%t stream=%t code=%q out=%s err=%v", label, chat, stream, code, out, err)
				}
				if stream {
					if !strings.Contains(string(out), `"usage":{`) || !strings.Contains(string(out), `_tokens":5`) {
						t.Errorf("missing streamed failure usage: %s", out)
					}
				} else {
					var agg *AggregateError
					if !errors.As(err, &agg) || agg.Usage == nil || agg.Usage.TotalTokens != 7 {
						t.Errorf("missing aggregate failure usage: %v", err)
					}
				}
			}
		}
	}
}

func TestSubscriptionSSEFirstLine(t *testing.T) {
	for _, newline := range []string{"\n", "\r\n", "\r"} {
		for _, chat := range []bool{true, false} {
			for _, stream := range []bool{true, false} {
				src := "\ufeff" + `data: {"type":"response.failed","response":{"error":{"code":"server_error","message":"PRIVATE"}}}` + newline + newline
				var calls int
				body := AdaptWithOptions(io.NopCloser(&chunkReader{r: strings.NewReader(src), size: 1}), chat, stream, false, func(_, _ string) { calls++ }, nil, nil)
				out, err := io.ReadAll(body)
				body.Close()
				if calls != 1 || strings.Contains(string(out), "PRIVATE") || (err == nil) != stream {
					t.Errorf("newline=%q chat=%t stream=%t calls=%d out=%s err=%v", newline, chat, stream, calls, out, err)
				}
			}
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
		{`{"type":"response.failed","response":{"error":{"code":"bad","param":"tools","message":"private"}}}`, "bad:tools"},
		{`{"type":"error","code":"bad","param":"model","message":"private"}`, "bad:model"},
		{`{"type":"response.completed","response":{"status":"failed","error":{"code":"bad","param":"input"}}}`, "bad:input"},
		{`{"type":"response.incomplete","response":{"incomplete_details":{"reason":"content_filter"}}}`, "content_filter"},
		{`{"type":"response.completed","response":{"status":"incomplete","incomplete_details":{"reason":"max_output_tokens"}}}`, "max_output_tokens"},
	} {
		for _, chat := range []bool{false, true} {
			for _, stream := range []bool{false, true} {
				var calls []string
				src := io.NopCloser(strings.NewReader(strings.Repeat("data: "+tc.data+"\n\n", 2)))
				body := AdaptWithOptions(src, chat, stream, false, func(code, param string) { calls = append(calls, code+":"+param) }, func(reason string) { calls = append(calls, reason) }, nil)
				_, err := io.ReadAll(body)
				if (err != nil) != (!stream && strings.Contains(tc.want, ":")) || !slices.Equal(calls, []string{tc.want}) {
					t.Errorf("chat=%t stream=%t want=%s calls=%v err=%v", chat, stream, tc.want, calls, err)
				}
			}
		}
	}
}

func TestSubscriptionUsageObserver(t *testing.T) {
	for _, event := range []string{"response.completed", "response.failed"} {
		for _, include := range []bool{true, false} {
			raw := sse(event, `{"response":{"usage":{"input_tokens":4,"output_tokens":2,"input_tokens_details":{"cached_tokens":3}}}}`)
			var calls [][4]int64
			body := AdaptWithOptions(io.NopCloser(strings.NewReader(raw)), true, true, include, nil, nil, func(u AggregateUsage) {
				calls = append(calls, [4]int64{u.InputTokens, u.OutputTokens, u.TotalTokens, u.CachedTokens})
			})
			got, err := io.ReadAll(body)
			if err != nil || !slices.Equal(calls, [][4]int64{{4, 2, 6, 3}}) || strings.Contains(string(got), `"usage":`) != include || strings.Contains(string(got), `"choices":[],"usage":`) != include {
				t.Errorf("include=%t calls=%v output=%s err=%v", include, calls, got, err)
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

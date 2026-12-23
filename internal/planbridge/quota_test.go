package planbridge

import (
	"encoding/json"
	"io"
	"strings"
	"testing"
	"time"
)

func TestRateLimitsEventFilteredInAllModesWithoutLeaking(t *testing.T) {
	const secret = "RATE_LIMITS_SECRET_MARKER"
	const quotaData = `{"type":"codex.rate_limits","secret":"` + secret + `","rate_limits":{"primary":{"used_percent":0,"window_minutes":300,"reset_at":4102444800},"secondary":{"used_percent":36.2,"window_minutes":10080}}}`
	created := sse("response.created", `{"type":"response.created","response":{"id":"resp_q","created_at":1700000000,"status":"in_progress","model":"m","output":[]}}`)
	completed := sse("response.completed", `{"type":"response.completed","response":{"id":"resp_q","created_at":1700000000,"status":"completed","model":"m","output":[],"usage":{"input_tokens":1,"output_tokens":2,"total_tokens":3}}}`)
	base := created + completed
	withQuota := created + sse("codex.rate_limits", quotaData) + completed

	for _, tc := range []struct {
		name   string
		chat   bool
		stream bool
	}{
		{"responses_stream", false, true},
		{"responses_nonstream", false, false},
		{"chat_stream", true, true},
		{"chat_nonstream", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw, err := io.ReadAll(Adapt(io.NopCloser(strings.NewReader(withQuota)), tc.chat, tc.stream))
			if err != nil {
				t.Fatalf("ReadAll: %v", err)
			}
			if strings.Contains(string(raw), secret) || strings.Contains(string(raw), "codex.rate_limits") || strings.Contains(string(raw), "used_percent") {
				t.Fatalf("rate limits leaked to device: %s", raw)
			}
			ref, err := io.ReadAll(Adapt(io.NopCloser(strings.NewReader(base)), tc.chat, tc.stream))
			if err != nil {
				t.Fatalf("reference ReadAll: %v", err)
			}
			if string(raw) != string(ref) {
				t.Fatalf("rate limit event changed normal output\nwant %q\ngot  %q", ref, raw)
			}
			if !strings.Contains(string(raw), `"usage"`) || !strings.Contains(string(raw), `1`) || !strings.Contains(string(raw), `2`) {
				t.Fatalf("token usage missing from output: %s", raw)
			}
		})
	}
}

func TestRateLimitsDataOnlyNamedScopesAndMalformed(t *testing.T) {
	cases := []struct {
		name      string
		eventName string
		payload   string
		wantQuota bool
	}{
		{"data_only", "", `{"type":"codex.rate_limits","rate_limits":{"primary":{"used_percent":0,"window_minutes":300}}}`, true},
		{"reset_rfc3339", "codex.rate_limits", `{"type":"codex.rate_limits","rate_limits":{"primary":{"used_percent":12.5,"window_minutes":300,"reset_at":"2100-01-01T00:00:00Z"}}}`, true},
		{"primary_invalid_secondary_valid", "codex.rate_limits", `{"type":"codex.rate_limits","rate_limits":{"primary":{"used_percent":-1,"window_minutes":300},"secondary":{"used_percent":5,"window_minutes":10080}}}`, true},
		{"limit_name_skipped", "codex.rate_limits", `{"type":"codex.rate_limits","limit_name":"model-x","rate_limits":{"primary":{"used_percent":5,"window_minutes":300}}}`, true},
		{"metered_limit_name_skipped", "codex.rate_limits", `{"type":"codex.rate_limits","rate_limits":{"metered_limit_name":"model-y","primary":{"used_percent":5,"window_minutes":300}}}`, true},
		{"missing_used_percent", "codex.rate_limits", `{"type":"codex.rate_limits","rate_limits":{"primary":{"window_minutes":300}}}`, true},
		{"string_used_percent", "codex.rate_limits", `{"type":"codex.rate_limits","rate_limits":{"primary":{"used_percent":"5","window_minutes":300}}}`, true},
		{"over_100", "codex.rate_limits", `{"type":"codex.rate_limits","rate_limits":{"primary":{"used_percent":101,"window_minutes":300}}}`, true},
		{"zero_minutes", "codex.rate_limits", `{"type":"codex.rate_limits","rate_limits":{"primary":{"used_percent":5,"window_minutes":0}}}`, true},
		{"fractional_minutes", "codex.rate_limits", `{"type":"codex.rate_limits","rate_limits":{"primary":{"used_percent":5,"window_minutes":300.5}}}`, true},
		{"invalid_reset", "codex.rate_limits", `{"type":"codex.rate_limits","rate_limits":{"primary":{"used_percent":5,"window_minutes":300,"reset_at":"soon"}}}`, true},
		{"zero_reset", "codex.rate_limits", `{"type":"codex.rate_limits","rate_limits":{"primary":{"used_percent":5,"window_minutes":300,"reset_at":0}}}`, true},
		{"other_limit_ignored", "rate_limit", `{"type":"codex.rate_limits","rate_limits":{"primary":{"used_percent":5,"window_minutes":300}}}`, false},
		{"message_named", "message", `{"type":"codex.rate_limits","secret":"x"}`, true},
		{"malformed_named", "codex.rate_limits", `{"type":"codex.rate_limits",`, true},
		{"malformed_data_after_type", "", `{"type":"codex.rate_limits","secret":`, true},
		{"malformed_data_before_type", "", `{"secret":,"type":"codex.rate_limits"}`, true},
		{"wrong_type_field", "", `{"type":123,"limit_name":"codex.rate_limits"}`, false},
		{"other_type", "", `{"type":"response.created"}`, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ev := &sseEvent{name: tc.eventName, data: []byte(tc.payload)}
			if got := isCodexRateLimitsEvent(ev); got != tc.wantQuota {
				t.Fatalf("isCodexRateLimitsEvent = %t, want %t", got, tc.wantQuota)
			}
		})
	}

	// Named independent limits stay suppressed in passthrough.
	for _, payload := range []string{
		`{"type":"codex.rate_limits","limit_name":"model-x","rate_limits":{"primary":{"used_percent":5,"window_minutes":300}}}`,
		`{"type":"codex.rate_limits","limit_name":123}`,
		`{"type":"other","limit_name":"model-x"}`,
	} {
		raw := sse("codex.rate_limits", payload) +
			sse("response.completed", `{"type":"response.completed","response":{"id":"r","status":"completed","output":[]}}`)
		got, err := io.ReadAll(Adapt(io.NopCloser(strings.NewReader(raw)), false, true))
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(got), "codex.rate_limits") || strings.Contains(string(got), "used_percent") || strings.Contains(string(got), "model-x") {
			t.Fatalf("named rate limit leaked: %s", got)
		}
	}
}

func TestPassthroughDropsUnclassifiableRateLimitPayload(t *testing.T) {
	for _, name := range []string{"", "message"} {
		completed := crlfSSE("response.completed", `{"type":"response.completed","response":{"status":"completed"}}`)
		raw := crlfSSE(name, `{"secret":,"type":"codex.rate_limits"}`) + completed
		got, err := io.ReadAll(Adapt(io.NopCloser(strings.NewReader(raw)), false, true))
		if err != nil || string(got) != completed {
			t.Fatalf("name=%q: unexpected passthrough %q, %v", name, got, err)
		}
	}
}

func crlfSSE(name, data string) string {
	if name == "" {
		return "data: " + data + "\r\n\r\n"
	}
	return "event: " + name + "\r\ndata: " + data + "\r\n\r\n"
}

func TestPassthroughRateLimitsFilteringCRLFAndChunks(t *testing.T) {
	created := crlfSSE("response.created", `{"type":"response.created","response":{"id":"r","status":"in_progress","output":[]}}`)
	quota := crlfSSE("codex.rate_limits", `{"type":"codex.rate_limits","rate_limits":{"primary":{"used_percent":7,"window_minutes":300,"reset_at":4102444800}}}`)
	completed := crlfSSE("response.completed", `{"type":"response.completed","response":{"id":"r","status":"completed","output":[]}}`)
	dataOnlyQuota := crlfSSE("", `{"type":"codex.rate_limits","rate_limits":{"secondary":{"used_percent":8,"window_minutes":10080}}}`)
	raw := created + quota + dataOnlyQuota + completed
	want := created + completed

	for _, size := range []int{0, 1, 2, 7, 64} {
		body := io.NopCloser(strings.NewReader(raw))
		if size > 0 {
			body = &trackingReadCloser{r: &chunkReader{r: strings.NewReader(raw), size: size}}
		}
		out := Adapt(body, false, true)
		data, err := io.ReadAll(out)
		if err != nil {
			t.Fatalf("size %d ReadAll: %v", size, err)
		}
		if string(data) != want {
			t.Fatalf("size %d changed passthrough\nwant %q\ngot  %q", size, want, data)
		}
	}
}

func TestPassthroughTruncatedAndOversizedQuotaNotLeaked(t *testing.T) {
	const secret = "TRUNCATED_QUOTA_SECRET"
	t.Run("eof_named", func(t *testing.T) {
		raw := "event: codex.rate_limits\r\ndata: {\"type\":\"codex.rate_limits\",\"secret\":\"" + secret + "\",\"rate_limits\":{\"primary\":{\"used_percent\":12,\"window_minutes\":300,\"reset_at\":4102444800}}}"
		for _, size := range []int{0, 3} {
			body := io.NopCloser(strings.NewReader(raw))
			if size > 0 {
				body = &trackingReadCloser{r: &chunkReader{r: strings.NewReader(raw), size: size}}
			}
			got, err := io.ReadAll(Adapt(body, false, true))
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(got), secret) || strings.Contains(string(got), "codex.rate_limits") || strings.Contains(string(got), "used_percent") {
				t.Fatalf("size %d leaked truncated quota: %s", size, got)
			}
			if !strings.Contains(string(got), "event: error\n") {
				t.Fatalf("size %d missing EOF error event: %s", size, got)
			}
		}
	})
	t.Run("eof_data_only", func(t *testing.T) {
		raw := "data: {\"type\":\"codex.rate_limits\",\"secret\":\"" + secret + "\",\"rate_limits\":{\"primary\":{\"used_percent\":12,\"window_minutes\":300}}}"
		for _, size := range []int{0, 1, 5} {
			body := io.NopCloser(strings.NewReader(raw))
			if size > 0 {
				body = &trackingReadCloser{r: &chunkReader{r: strings.NewReader(raw), size: size}}
			}
			got, err := io.ReadAll(Adapt(body, false, true))
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(got), secret) || strings.Contains(string(got), "codex.rate_limits") || strings.Contains(string(got), "used_percent") {
				t.Fatalf("size %d leaked truncated data-only quota: %s", size, got)
			}
		}
	})
	t.Run("oversized", func(t *testing.T) {
		oldEvent, oldLine := maxSSEEventBytes, maxSSELineBytes
		defer func() { maxSSEEventBytes, maxSSELineBytes = oldEvent, oldLine }()
		maxSSEEventBytes = 64
		maxSSELineBytes = 2048
		payload := `{"type":"codex.rate_limits","secret":"` + secret + `","pad":"` + strings.Repeat("x", 600) + `","rate_limits":{"primary":{"used_percent":12,"window_minutes":300}}}`
		for _, prefix := range []string{"event: codex.rate_limits\r\ndata: ", "data: "} {
			body := &trackingReadCloser{r: &chunkReader{r: strings.NewReader(prefix + payload + "\r\n\r\n"), size: 11}}
			got, err := io.ReadAll(Adapt(body, false, true))
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(got), secret) || strings.Contains(string(got), "codex.rate_limits") || strings.Contains(string(got), "used_percent") {
				t.Fatalf("oversized quota leaked: %s", got)
			}
			if !strings.Contains(string(got), errMsgTooLarge) {
				t.Fatalf("missing oversize error: %s", got)
			}
		}
	})
	t.Run("normal_truncated_still_forwarded", func(t *testing.T) {
		raw := "event: response.output_text.delta\r\ndata: {\"type\":\"response.output_text.delta\",\"delta\":\"hello\""
		got, err := io.ReadAll(Adapt(io.NopCloser(strings.NewReader(raw)), false, true))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.HasPrefix(string(got), raw) {
			t.Fatalf("normal truncated prefix changed: %q", got)
		}
		var ev responsesErrorEvent
		idx := strings.LastIndex(string(got), "\n\nevent: error\n")
		if idx < 0 {
			t.Fatalf("missing error event: %q", got)
		}
		for _, line := range strings.Split(string(got)[idx+2:], "\n") {
			if strings.HasPrefix(line, "data: ") {
				if err := json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &ev); err != nil {
					t.Fatal(err)
				}
			}
		}
		if ev.Message != errMsgEOF {
			t.Fatalf("error event = %+v", ev)
		}
	})
}

func TestQuotaMultilineNestedType(t *testing.T) {
	for _, tc := range []struct{ top, nested string }{
		{"codex.rate_limits", "info"},
		{"response.created", "codex.rate_limits"},
	} {
		raw := "data: {\"meta\":\r\ndata: {\"type\":\"" + tc.nested + "\"},\r\ndata: \"type\":\"" + tc.top + "\"}\r\n\r\n"
		got, err := io.ReadAll(Adapt(io.NopCloser(strings.NewReader(raw)), false, true))
		if err != nil || strings.HasPrefix(string(got), raw) != (tc.top == "response.created") {
			t.Fatalf("top %q: %q, %v", tc.top, got, err)
		}
	}
}

func TestQuotaStreamingDoesNotWaitForEventEnd(t *testing.T) {
	pr, pw := io.Pipe()
	out := Adapt(pr, false, true)
	line := "event: response.output_text.delta\r\n"
	go func() { _, _ = io.WriteString(pw, line) }()
	buf := make([]byte, len(line))
	done := make(chan error, 1)
	go func() { _, err := io.ReadFull(out, buf); done <- err }()
	select {
	case err := <-done:
		if err != nil || string(buf) != line {
			t.Fatalf("read = %q, %v", buf, err)
		}
	case <-time.After(time.Second):
		t.Fatal("named non-quota event line was buffered")
	}
	_ = pw.Close()
	_ = out.Close()
}

func TestAdaptMalformedCRLFStillReportsError(t *testing.T) {
	// A bounded oversize line through the common parser must not become empty.
	old := maxSSELineBytes
	defer func() { maxSSELineBytes = old }()
	maxSSELineBytes = 32
	raw := "event: response.output_text.delta\r\ndata: " + strings.Repeat("x", 100) + "\r\n\r\n"
	got, err := io.ReadAll(Adapt(io.NopCloser(strings.NewReader(raw)), false, true))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(got), errMsgTooLarge) {
		t.Fatalf("missing error: %s", got)
	}
}

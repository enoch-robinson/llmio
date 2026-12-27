package planbridge

import (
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

	testResponseModes(t, func(t *testing.T, mode responseMode) {
		got := mustReadAdapted(t, withQuota, mode.chat, mode.stream)
		checkQuotaRedaction(t, got, secret, `"usage"`, "1", "2")
		requireEqual(t, string(got), string(mustReadAdapted(t, base, mode.chat, mode.stream)))
	})
}

func TestRateLimitsDataOnlyNamedScopesAndMalformed(t *testing.T) {
	primary := func(fields string) string {
		return `{"type":"codex.rate_limits","rate_limits":{"primary":{` + fields + `}}}`
	}
	const named = `{"type":"codex.rate_limits","limit_name":"model-x","rate_limits":{"primary":{"used_percent":5,"window_minutes":300}}}`
	for _, tc := range []struct {
		name, eventName, payload string
		wantQuota                bool
	}{
		{"data_only", "", primary(`"used_percent":0,"window_minutes":300`), true},
		{"reset_rfc3339", "codex.rate_limits", primary(`"used_percent":12.5,"window_minutes":300,"reset_at":"2100-01-01T00:00:00Z"`), true},
		{"primary_invalid_secondary_valid", "codex.rate_limits", `{"type":"codex.rate_limits","rate_limits":{"primary":{"used_percent":-1,"window_minutes":300},"secondary":{"used_percent":5,"window_minutes":10080}}}`, true},
		{"limit_name_skipped", "codex.rate_limits", named, true},
		{"metered_limit_name_skipped", "codex.rate_limits", `{"type":"codex.rate_limits","rate_limits":{"metered_limit_name":"model-y","primary":{"used_percent":5,"window_minutes":300}}}`, true},
		{"missing_used_percent", "codex.rate_limits", primary(`"window_minutes":300`), true},
		{"string_used_percent", "codex.rate_limits", primary(`"used_percent":"5","window_minutes":300`), true},
		{"over_100", "codex.rate_limits", primary(`"used_percent":101,"window_minutes":300`), true},
		{"zero_minutes", "codex.rate_limits", primary(`"used_percent":5,"window_minutes":0`), true},
		{"fractional_minutes", "codex.rate_limits", primary(`"used_percent":5,"window_minutes":300.5`), true},
		{"invalid_reset", "codex.rate_limits", primary(`"used_percent":5,"window_minutes":300,"reset_at":"soon"`), true},
		{"zero_reset", "codex.rate_limits", primary(`"used_percent":5,"window_minutes":300,"reset_at":0`), true},
		{"other_limit_ignored", "rate_limit", primary(`"used_percent":5,"window_minutes":300`), false},
		{"message_named", "message", `{"type":"codex.rate_limits","secret":"x"}`, true},
		{"malformed_named", "codex.rate_limits", `{"type":"codex.rate_limits",`, true},
		{"malformed_data_after_type", "", `{"type":"codex.rate_limits","secret":`, true},
		{"malformed_data_before_type", "", `{"secret":,"type":"codex.rate_limits"}`, true},
		{"wrong_type_field", "", `{"type":123,"limit_name":"codex.rate_limits"}`, false},
		{"other_type", "", `{"type":"response.created"}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ev := &sseEvent{name: tc.eventName, data: []byte(tc.payload)}
			requireEqual(t, ev.suppressed(ev.decodeHeader()), tc.wantQuota)
		})
	}

	// Named independent limits stay suppressed in passthrough.
	for _, payload := range []string{
		named,
		`{"type":"codex.rate_limits","limit_name":123}`,
		`{"type":"other","limit_name":"model-x"}`,
	} {
		raw := sse("codex.rate_limits", payload) +
			sse("response.completed", `{"type":"response.completed","response":{"id":"r","status":"completed","output":[]}}`)
		checkQuotaRedaction(t, mustReadAdapted(t, raw, false, true), "model-x")
	}
}

func TestPassthroughDropsUnclassifiableRateLimitPayload(t *testing.T) {
	completed := crlfSSE("response.completed", `{"type":"response.completed","response":{"status":"completed"}}`)
	for _, name := range []string{"", "message"} {
		raw := crlfSSE(name, `{"secret":,"type":"codex.rate_limits"}`) + completed
		requireEqual(t, string(readChunkedPassthrough(t, raw, 0)), completed)
	}
}

func crlfSSE(name, data string) string {
	return strings.ReplaceAll(sse(name, data), "\n", "\r\n")
}

func TestPassthroughRateLimitsFilteringCRLFAndChunks(t *testing.T) {
	created := crlfSSE("response.created", `{"type":"response.created","response":{"id":"r","status":"in_progress","output":[]}}`)
	quota := crlfSSE("codex.rate_limits", `{"type":"codex.rate_limits","rate_limits":{"primary":{"used_percent":7,"window_minutes":300,"reset_at":4102444800}}}`)
	completed := crlfSSE("response.completed", `{"type":"response.completed","response":{"id":"r","status":"completed","output":[]}}`)
	dataOnlyQuota := crlfSSE("", `{"type":"codex.rate_limits","rate_limits":{"secondary":{"used_percent":8,"window_minutes":10080}}}`)
	raw := created + quota + dataOnlyQuota + completed
	want := created + completed

	for _, size := range []int{0, 1, 2, 7, 64} {
		data := readChunkedPassthrough(t, raw, size)
		if string(data) != want {
			t.Fatalf("size %d changed passthrough\nwant %q\ngot  %q", size, want, data)
		}
	}
}

func TestPassthroughTruncatedAndOversizedQuotaNotLeaked(t *testing.T) {
	const secret = "TRUNCATED_QUOTA_SECRET"
	for _, tc := range []struct {
		name, prefix string
		sizes        []int
	}{
		{"eof_named", "event: codex.rate_limits\r\n", []int{0, 3}},
		{"eof_data_only", "", []int{0, 1, 5}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw := tc.prefix + `data: {"type":"codex.rate_limits","secret":"` + secret + `","rate_limits":{"primary":{"used_percent":12,"window_minutes":300,"reset_at":4102444800}}}`
			for _, size := range tc.sizes {
				got := readChunkedPassthrough(t, raw, size)
				checkQuotaRedaction(t, got, secret, "event: error\n")
			}
		})
	}
	t.Run("oversized", func(t *testing.T) {
		setLimit(t, &maxSSEEventBytes, 64)
		setLimit(t, &maxSSELineBytes, 2048)
		payload := `{"type":"codex.rate_limits","secret":"` + secret + `","pad":"` + strings.Repeat("x", 600) + `","rate_limits":{"primary":{"used_percent":12,"window_minutes":300}}}`
		for _, prefix := range []string{"event: codex.rate_limits\r\ndata: ", "data: "} {
			got := readChunkedPassthrough(t, prefix+payload+"\r\n\r\n", 11)
			checkQuotaRedaction(t, got, secret, errMsgTooLarge)
		}
	})
	t.Run("normal_truncated_still_forwarded", func(t *testing.T) {
		raw := "event: response.output_text.delta\r\ndata: {\"type\":\"response.output_text.delta\",\"delta\":\"hello\""
		checkPassthroughEOF(t, raw, 0)
	})
}

func checkQuotaRedaction(t *testing.T, got []byte, secret string, want ...string) {
	t.Helper()
	requireAbsent(t, string(got), secret, "codex.rate_limits", "used_percent")
	requireContains(t, string(got), want...)
}

func TestQuotaMultilineNestedType(t *testing.T) {
	for _, tc := range []struct{ top, nested string }{
		{"codex.rate_limits", "info"},
		{"response.created", "codex.rate_limits"},
	} {
		raw := "data: {\"meta\":\r\ndata: {\"type\":\"" + tc.nested + "\"},\r\ndata: \"type\":\"" + tc.top + "\"}\r\n\r\n"
		got := readChunkedPassthrough(t, raw, 0)
		requireEqual(t, strings.HasPrefix(string(got), raw), tc.top == "response.created")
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
	setLimit(t, &maxSSELineBytes, 32)
	raw := "event: response.output_text.delta\r\ndata: " + strings.Repeat("x", 100) + "\r\n\r\n"
	got := readChunkedPassthrough(t, raw, 0)
	requireContains(t, string(got), errMsgTooLarge)
}

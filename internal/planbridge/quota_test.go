package planbridge

import (
	"encoding/json"
	"io"
	"strings"
	"testing"
	"time"
)

func TestQuotaEventObservedInAllModesAndNotLeaked(t *testing.T) {
	const secret = "QUOTA_SECRET_MARKER"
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
			var events, quotas int
			var got []QuotaWindow
			obs := &Observer{
				OnEvent: func() { events++ },
				OnQuota: func(w []QuotaWindow) { quotas++; got = append([]QuotaWindow(nil), w...) },
			}
			out := AdaptWithObserver(io.NopCloser(strings.NewReader(withQuota)), tc.chat, tc.stream, obs)
			raw, err := io.ReadAll(out)
			if err != nil {
				t.Fatalf("ReadAll: %v", err)
			}
			if strings.Contains(string(raw), secret) || strings.Contains(string(raw), "codex.rate_limits") || strings.Contains(string(raw), "used_percent") {
				t.Fatalf("quota leaked to device: %s", raw)
			}
			if events != 3 || quotas != 1 || len(got) != 2 {
				t.Fatalf("events=%d quotas=%d windows=%+v", events, quotas, got)
			}
			if got[0].Minutes != 300 || got[0].UsedPercent != 0 {
				t.Fatalf("primary = %+v", got[0])
			}
			if got[1].Minutes != 10080 || got[1].UsedPercent != 36.2 || got[1].ResetAt != nil {
				t.Fatalf("secondary = %+v", got[1])
			}
			if got[0].ResetAt == nil || got[0].ResetAt.Unix() != 4102444800 {
				t.Fatalf("primary reset = %v", got[0].ResetAt)
			}

			ref := Adapt(io.NopCloser(strings.NewReader(base)), tc.chat, tc.stream)
			want, err := io.ReadAll(ref)
			if err != nil {
				t.Fatalf("reference ReadAll: %v", err)
			}
			if string(raw) != string(want) {
				t.Fatalf("quota event changed normal output\nwant %q\ngot  %q", want, raw)
			}
		})
	}
}

func TestQuotaDataOnlyAndNamedScopes(t *testing.T) {
	cases := []struct {
		name       string
		eventName  string
		payload    string
		wantWindow int
		wantUsed   float64
	}{
		{"data_only", "", `{"type":"codex.rate_limits","rate_limits":{"primary":{"used_percent":0,"window_minutes":300}}}`, 1, 0},
		{"reset_rfc3339", "codex.rate_limits", `{"type":"codex.rate_limits","rate_limits":{"primary":{"used_percent":12.5,"window_minutes":300,"reset_at":"2100-01-01T00:00:00Z"}}}`, 1, 12.5},
		{"primary_invalid_secondary_valid", "codex.rate_limits", `{"type":"codex.rate_limits","rate_limits":{"primary":{"used_percent":-1,"window_minutes":300},"secondary":{"used_percent":5,"window_minutes":10080}}}`, 1, 5},
		{"limit_name_skipped", "codex.rate_limits", `{"type":"codex.rate_limits","limit_name":"model-x","rate_limits":{"primary":{"used_percent":5,"window_minutes":300}}}`, 0, 0},
		{"metered_limit_name_skipped", "codex.rate_limits", `{"type":"codex.rate_limits","rate_limits":{"metered_limit_name":"model-y","primary":{"used_percent":5,"window_minutes":300}}}`, 0, 0},
		{"missing_used_percent", "codex.rate_limits", `{"type":"codex.rate_limits","rate_limits":{"primary":{"window_minutes":300}}}`, 0, 0},
		{"string_used_percent", "codex.rate_limits", `{"type":"codex.rate_limits","rate_limits":{"primary":{"used_percent":"5","window_minutes":300}}}`, 0, 0},
		{"over_100", "codex.rate_limits", `{"type":"codex.rate_limits","rate_limits":{"primary":{"used_percent":101,"window_minutes":300}}}`, 0, 0},
		{"zero_minutes", "codex.rate_limits", `{"type":"codex.rate_limits","rate_limits":{"primary":{"used_percent":5,"window_minutes":0}}}`, 0, 0},
		{"fractional_minutes", "codex.rate_limits", `{"type":"codex.rate_limits","rate_limits":{"primary":{"used_percent":5,"window_minutes":300.5}}}`, 0, 0},
		{"invalid_reset", "codex.rate_limits", `{"type":"codex.rate_limits","rate_limits":{"primary":{"used_percent":5,"window_minutes":300,"reset_at":"soon"}}}`, 0, 0},
		{"zero_reset", "codex.rate_limits", `{"type":"codex.rate_limits","rate_limits":{"primary":{"used_percent":5,"window_minutes":300,"reset_at":0}}}`, 0, 0},
		{"other_limit_ignored", "rate_limit", `{"type":"codex.rate_limits","rate_limits":{"primary":{"used_percent":5,"window_minutes":300}}}`, 0, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ev := &sseEvent{name: tc.eventName, data: []byte(tc.payload)}
			isQuota, parsed := parseCodexRateLimitsEvent(ev)
			if tc.wantWindow > 0 && (!isQuota || len(parsed) != tc.wantWindow || parsed[0].UsedPercent != tc.wantUsed) {
				t.Fatalf("parsed = (%t, %+v)", isQuota, parsed)
			}
			if tc.wantWindow == 0 && len(parsed) != 0 {
				t.Fatalf("unexpected windows = %+v", parsed)
			}
		})
	}

	// Named independent limits stay suppressed in passthrough but do not hit.
	raw := sse("codex.rate_limits", `{"type":"codex.rate_limits","limit_name":"model-x","rate_limits":{"primary":{"used_percent":5,"window_minutes":300}}}`) +
		sse("response.completed", `{"type":"response.completed","response":{"id":"r","status":"completed","output":[]}}`)
	obs := &Observer{OnQuota: func([]QuotaWindow) { t.Fatal("named scope produced quota hit") }}
	out := AdaptWithObserver(io.NopCloser(strings.NewReader(raw)), false, true, obs)
	got, err := io.ReadAll(out)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(got), "codex.rate_limits") || strings.Contains(string(got), "used_percent") {
		t.Fatalf("named quota leaked: %s", got)
	}
}

func crlfSSE(name, data string) string {
	if name == "" {
		return "data: " + data + "\r\n\r\n"
	}
	return "event: " + name + "\r\ndata: " + data + "\r\n\r\n"
}

func TestPassthroughQuotaFilteringCRLFAndChunks(t *testing.T) {
	created := crlfSSE("response.created", `{"type":"response.created","response":{"id":"r","status":"in_progress","output":[]}}`)
	quota := crlfSSE("codex.rate_limits", `{"type":"codex.rate_limits","rate_limits":{"primary":{"used_percent":7,"window_minutes":300,"reset_at":4102444800}}}`)
	completed := crlfSSE("response.completed", `{"type":"response.completed","response":{"id":"r","status":"completed","output":[]}}`)
	dataOnlyQuota := crlfSSE("", `{"type":"codex.rate_limits","rate_limits":{"secondary":{"used_percent":8,"window_minutes":10080}}}`)
	raw := created + quota + dataOnlyQuota + completed
	want := created + completed

	for _, size := range []int{0, 1, 2, 7, 64} {
		var got []QuotaWindow
		obs := &Observer{OnQuota: func(w []QuotaWindow) { got = append(got, w...) }}
		body := io.NopCloser(strings.NewReader(raw))
		if size > 0 {
			body = &trackingReadCloser{r: &chunkReader{r: strings.NewReader(raw), size: size}}
		}
		out := AdaptWithObserver(body, false, true, obs)
		data, err := io.ReadAll(out)
		if err != nil {
			t.Fatalf("size %d ReadAll: %v", size, err)
		}
		if string(data) != want {
			t.Fatalf("size %d changed passthrough\nwant %q\ngot  %q", size, want, data)
		}
		if len(got) != 2 || got[0].Minutes != 300 || got[0].UsedPercent != 7 || got[1].Minutes != 10080 || got[1].UsedPercent != 8 {
			t.Fatalf("size %d windows = %+v", size, got)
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

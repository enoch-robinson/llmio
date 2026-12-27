package chatgpt

import (
	"io"
	"net/http"
	"strings"
	"testing"
)

func quotaSSE(name, data string) string {
	if name == "" {
		return "data: " + data + "\n\n"
	}
	return "event: " + name + "\ndata: " + data + "\n\n"
}

func quotaTestResponse(body string, header http.Header) func(*http.Request) (*http.Response, error) {
	return func(r *http.Request) (*http.Response, error) {
		if header == nil {
			header = make(http.Header)
		}
		return &http.Response{Request: r, StatusCode: 200, Header: header, Body: io.NopCloser(strings.NewReader(body))}, nil
	}
}

func filteredResponse(t *testing.T, chat, stream bool, body string, headers http.Header, forbidden ...string) string {
	t.Helper()
	m := connectedManager(t)
	http.DefaultTransport = mockHTTP(quotaTestResponse(body, headers))
	tr, err := m.Bind(m.Status().ProviderID, 1, "visible", chat, stream)
	checkErr(t, err)
	res, err := tr.RoundTrip(responseRequest(t.Context(), `{"model":"visible"}`))
	checkErr(t, err)
	raw, err := io.ReadAll(res.Body)
	res.Body.Close()
	checkErr(t, err)
	text := string(raw)
	for _, field := range append(forbidden, "codex.rate_limits") {
		if strings.Contains(text, field) {
			t.Fatalf("quota field %q leaked to device", field)
		}
	}
	for name := range res.Header {
		lower := strings.ToLower(name)
		if strings.Contains(lower, "codex") || strings.Contains(lower, "secret") {
			t.Fatalf("upstream response header leaked: %s", name)
		}
	}
	return text
}

func TestCodexRateLimitsAndHeadersNotForwardedInAllModes(t *testing.T) {
	const secret = "SSE_QUOTA_SECRET"
	const quotaData = `{"type":"codex.rate_limits","secret":"` + secret + `","rate_limits":{"primary":{"used_percent":0,"window_minutes":300,"reset_at":4102444800},"secondary":{"used_percent":25,"window_minutes":10080}}}`
	created := quotaSSE("response.created", `{"type":"response.created","response":{"id":"resp_q","created_at":1700000000,"status":"in_progress","model":"m","output":[]}}`)
	completed := quotaSSE("response.completed", `{"type":"response.completed","response":{"id":"resp_q","created_at":1700000000,"status":"completed","model":"m","output":[],"usage":{"input_tokens":1,"output_tokens":2,"total_tokens":3}}}`)
	body := created + quotaSSE("codex.rate_limits", quotaData) + quotaSSE("", `{"type":"codex.rate_limits","secret":"`+secret+`","rate_limits":{"primary":{"used_percent":1,"window_minutes":60}}}`) + completed
	header := http.Header{
		"X-Codex-Primary-Used-Percent":   {"10"},
		"X-Codex-Primary-Window-Minutes": {"300"},
		"X-Codex-Secondary-Reset-At":     {"4102444800"},
		"X-Secret":                       {secret},
	}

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
			text := filteredResponse(t, tc.chat, tc.stream, body, header, secret, "used_percent", `"secret"`)
			// Token usage must still be passed through in every protocol mode.
			if !strings.Contains(text, `"total_tokens":3`) ||
				(!strings.Contains(text, `"input_tokens":1`) && !strings.Contains(text, `"prompt_tokens":1`)) ||
				(!strings.Contains(text, `"output_tokens":2`) && !strings.Contains(text, `"completion_tokens":2`)) {
				t.Fatalf("token usage missing after filtering: %s", text)
			}
		})
	}
}

func TestCodexRateLimitsMalformedNotForwarded(t *testing.T) {
	const secret = "MALFORMED_RATE_LIMIT_SECRET"
	created := quotaSSE("response.created", `{"type":"response.created","response":{"id":"r","created_at":1,"status":"in_progress","model":"m","output":[]}}`)
	completed := quotaSSE("response.completed", `{"type":"response.completed","response":{"id":"r","created_at":1,"status":"completed","model":"m","output":[],"usage":{"input_tokens":4,"output_tokens":5,"total_tokens":9}}}`)
	for _, tc := range []struct {
		name string
		data string
	}{
		{"named_truncated", "event: codex.rate_limits\ndata: {\"type\":\"codex.rate_limits\",\"secret\":\"" + secret + "\"\n\n"},
		{"data_only_malformed_tail", "data: {\"type\":\"codex.rate_limits\",\"secret\":\"" + secret + "\"\n\n"},
		{"data_only_secret_before_type", "data: {\"secret\":\"" + secret + "\",\"type\":\"codex.rate_limits\"}\n\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			text := filteredResponse(t, false, true, created+tc.data+completed, nil, secret)
			if !strings.Contains(text, "response.completed") || !strings.Contains(text, `"total_tokens":9`) {
				t.Fatalf("normal stream or usage broken: %s", text)
			}
		})
	}
}

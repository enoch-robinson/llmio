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
			m := testManager(t)
			connect(t, m)
			old := http.DefaultTransport
			t.Cleanup(func() { http.DefaultTransport = old })
			http.DefaultTransport = mockHTTP(quotaTestResponse(body, header))
			s := m.Status()
			tr, err := m.Bind(s.ProviderID, 1, "visible", tc.chat, tc.stream)
			if err != nil {
				t.Fatal(err)
			}
			req, _ := http.NewRequestWithContext(t.Context(), "POST", Base+"/responses", strings.NewReader(`{"model":"visible"}`))
			res, err := tr.RoundTrip(req)
			if err != nil {
				t.Fatal(err)
			}
			out, err := io.ReadAll(res.Body)
			res.Body.Close()
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(out), secret) || strings.Contains(string(out), "codex.rate_limits") || strings.Contains(string(out), "used_percent") {
				t.Fatalf("quota leaked to device: %s", out)
			}
			if strings.Contains(string(out), `"secret"`) {
				t.Fatalf("upstream metadata leaked to device: %s", out)
			}
			for name := range res.Header {
				if strings.Contains(strings.ToLower(name), "codex") || strings.Contains(strings.ToLower(name), "secret") {
					t.Fatalf("upstream response header leaked: %s", name)
				}
			}
			// Token usage must still be passed through in every protocol mode.
			text := string(out)
			if !strings.Contains(text, `"total_tokens":3`) ||
				(!strings.Contains(text, `"input_tokens":1`) && !strings.Contains(text, `"prompt_tokens":1`)) ||
				(!strings.Contains(text, `"output_tokens":2`) && !strings.Contains(text, `"completion_tokens":2`)) {
				t.Fatalf("token usage missing after filtering: %s", out)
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
			m := testManager(t)
			connect(t, m)
			old := http.DefaultTransport
			t.Cleanup(func() { http.DefaultTransport = old })
			http.DefaultTransport = mockHTTP(quotaTestResponse(created+tc.data+completed, nil))
			s := m.Status()
			tr, err := m.Bind(s.ProviderID, 1, "visible", false, true)
			if err != nil {
				t.Fatal(err)
			}
			req, _ := http.NewRequestWithContext(t.Context(), "POST", Base+"/responses", strings.NewReader(`{"model":"visible"}`))
			res, err := tr.RoundTrip(req)
			if err != nil {
				t.Fatal(err)
			}
			out, err := io.ReadAll(res.Body)
			res.Body.Close()
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(out), secret) || strings.Contains(string(out), "codex.rate_limits") {
				t.Fatalf("malformed rate limits leaked: %s", out)
			}
			if !strings.Contains(string(out), "response.completed") || !strings.Contains(string(out), `"total_tokens":9`) {
				t.Fatalf("normal stream or usage broken: %s", out)
			}
		})
	}
}

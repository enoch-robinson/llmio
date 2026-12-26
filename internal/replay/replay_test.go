package replay

import "testing"

func TestRejection(t *testing.T) {
	for _, tc := range []struct {
		body            string
		allowed, strict bool
	}{
		{``, false, false},
		{`{"error":{"code":"server_error"}}`, true, true},
		{`{"error":"not available"}`, true, false},
		{`{"error":{"code":null,"message":["bad parameter"]}}`, true, false},
		{`{"type":"error","error":{"message":"overloaded"}}`, true, false},
		{`{"error":{"message":[{"output":"partial"}]}}`, false, false},
		{`{"error":{"code":null,"code":"server_error"}}`, false, false},
		{`{"error":{"message":"failed"},"usage":{}}`, false, false},
		{`{"error":{},"error":{}}`, false, false},
		{`{"error":{}} {"output":[]}`, false, false},
		{`{"error":{}`, false, false},
	} {
		_, strict := StrictError([]byte(tc.body))
		if Rejection(503, "application/json", []byte(tc.body)) != tc.allowed || strict != tc.strict {
			t.Errorf("unexpected error classification for %q", tc.body)
		}
		if Rejection(429, "Text/Event-Stream; charset=utf-8", []byte(tc.body)) {
			t.Errorf("stream considered safe to replay: %q", tc.body)
		}
	}
}

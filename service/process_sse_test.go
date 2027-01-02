package service

import (
	"strings"
	"testing"
	"time"

	"github.com/atopos31/llmio/models"
)

func TestProcesserAnthropicErrorEvent(t *testing.T) {
	const secret = "TOP_SECRET_MARKER_ANTHROPIC"
	const started = "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"usage\":{\"input_tokens\":11,\"cache_read_input_tokens\":2}}}\n\n"
	const delta = "event: message_delta\ndata: {\"type\":\"message_delta\",\"usage\":{\"output_tokens\":4}}\n\n"
	cases := []struct {
		name, body string
		want       models.Usage
	}{
		{"event_error_with_usage", started + delta + "event: error\ndata: {\"type\":\"error\",\"error\":{\"type\":\"overloaded_error\",\"message\":\"" + secret + "\"}}\n\n", wantUsage(13, 4, 2)},
		{"event_error_bare", started + delta + "event: error\ndata: {\"error\":{\"message\":\"" + secret + "\"}}\n\n", wantUsage(13, 4, 2)},
		{"event_error_without_space", started + "event:error\ndata:{\"type\":\"error\",\"message\":\"" + secret + "\"}\n\n", wantUsage(13, 0, 2)},
		{"type_error_without_name", started + delta + "data: {\"type\":\"error\",\"error\":{\"message\":\"" + secret + "\"}}\n\n", wantUsage(13, 4, 2)},
		{"event_error_then_success", started + delta + "event: error\ndata: {\"error\":{\"message\":\"" + secret + "\"}}\n\nevent: message_stop\ndata: {\"type\":\"message_stop\"}\n\n", wantUsage(13, 4, 2)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			log, output, err := ProcesserAnthropic(t.Context(), strings.NewReader(tc.body), true, time.Now(), true)
			if err == nil || log == nil || log.Usage != tc.want {
				t.Fatalf("log=%+v err=%v; want usage %+v", log, err, tc.want)
			}
			if output == nil || len(output.OfStringArray) == 0 || strings.Contains(strings.Join(output.OfStringArray, ""), secret) {
				t.Fatalf("failed stream must keep payloads without leaking: %+v", output)
			}
			if strings.Contains(err.Error(), secret) {
				t.Fatalf("error leaks upstream payload: %v", err)
			}
		})
	}
	for _, tc := range []struct {
		name, body string
		want       models.Usage
	}{
		{"type_message_delta", started + "data: {\"type\":\"message_delta\",\"usage\":{\"output_tokens\":4}}\n\n", wantUsage(13, 4, 2)},
		{"type_message_start", "data: {\"type\":\"message_start\",\"message\":{\"usage\":{\"input_tokens\":5}}}\n\n", wantUsage(5, 0, 0)},
		{"type_message_stop", started + delta + "data: {\"type\":\"message_stop\"}\n\n", wantUsage(13, 4, 2)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			checkUsage(t, ProcesserAnthropic, tc.body, true, tc.want)
		})
	}
}

func TestProcesserAnthropicErrorBeforeUsage(t *testing.T) {
	for _, prefix := range []string{"event: error\ndata: ", "event: error\ndata:", "event:error\ndata:", "data: "} {
		body := prefix + `{"type":"error","error":{"message":"TOP_SECRET_MARKER"}}` + "\n\nevent: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"
		log, output, err := ProcesserAnthropic(t.Context(), strings.NewReader(body), true, time.Now(), true)
		if err == nil || log != nil || output != nil || strings.Contains(err.Error(), "TOP_SECRET_MARKER") {
			t.Errorf("prefix %q: log=%+v output=%+v err=%v", prefix, log, output, err)
		}
	}
}

func TestProcesserCompactSSE(t *testing.T) {
	startAnthropic := "event: message_start\ndata:{\"type\":\"message_start\",\"message\":{\"usage\":{\"input_tokens\":11,\"cache_read_input_tokens\":2}}}\n\n"
	deltaAnthropic := "event: message_delta\ndata:{\"type\":\"message_delta\",\"usage\":{\"output_tokens\":4}}\n\n"
	stop := "event: message_stop\ndata:{\"type\":\"message_stop\"}\n\n"
	checkUsage(t, ProcesserAnthropic, startAnthropic+deltaAnthropic+stop, true, wantUsage(13, 4, 2))
	gemini := "data:{\"candidates\":[],\"usageMetadata\":{\"promptTokenCount\":5,\"candidatesTokenCount\":2,\"totalTokenCount\":7}}\n\n"
	checkUsage(t, ProcesserGemini, gemini, true, wantUsage(5, 2, 0))
	checkUsage(t, ProcesserGemini, gemini+"data: [DONE]\n\n", true, wantUsage(5, 2, 0))
}

func TestProcesserNullErrorIsNotFailure(t *testing.T) {
	const chatDone = "data: {\"choices\":[],\"error\":null,\"usage\":{\"prompt_tokens\":11,\"completion_tokens\":8}}\n\ndata: [DONE]\n\n"
	checkUsage(t, ProcesserOpenAI, chatDone, true, wantUsage(11, 8, 0))
	const chatNonStream = `{"choices":[],"error":null,"usage":{"prompt_tokens":11,"completion_tokens":8,"total_tokens":19}}`
	checkUsage(t, ProcesserOpenAI, chatNonStream, false, wantUsage(11, 8, 0))
	const geminiStream = "data: {\"error\":null,\"candidates\":[],\"usageMetadata\":{\"promptTokenCount\":5,\"candidatesTokenCount\":2,\"totalTokenCount\":7}}\n\n"
	checkUsage(t, ProcesserGemini, geminiStream, true, wantUsage(5, 2, 0))
	const geminiNonStream = `{"error":null,"candidates":[],"usageMetadata":{"promptTokenCount":5,"candidatesTokenCount":2,"totalTokenCount":7}}`
	checkUsage(t, ProcesserGemini, geminiNonStream, false, wantUsage(5, 2, 0))
}

func TestProcesserGeminiPartialFailureKeepsUsage(t *testing.T) {
	body := "data: {\"usageMetadata\":{\"promptTokenCount\":5,\"candidatesTokenCount\":2,\"totalTokenCount\":7}}\n\ndata: {\"error\":{\"message\":\"private\"}}\n\n"
	log, _, err := ProcesserGemini(t.Context(), strings.NewReader(body), true, time.Now(), false)
	if err == nil || strings.Contains(err.Error(), "private") || log == nil || log.Usage != wantUsage(5, 2, 0) {
		t.Fatalf("log=%+v err=%v", log, err)
	}
}

package service

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/atopos31/llmio/models"
)

func TestProcesserOpenAiResStreamDataOnlyUsageAndFailures(t *testing.T) {
	for _, prefix := range []string{"data:", "event:response.completed\ndata: "} {
		body := prefix + `{"type":"response.completed","response":{"status":"failed","error":{"code":"sensitive"},"usage":{"input_tokens":4}}}` + "\n\n"
		log, _, err := ProcesserOpenAiRes(t.Context(), strings.NewReader(body), true, time.Now(), false)
		if err == nil || strings.Contains(err.Error(), "sensitive") || log == nil || log.Usage.TotalTokens != 4 {
			t.Errorf("missed or unsafe terminal failure for %q", prefix)
		}
	}
	t.Run("data_only_completed_usage", func(t *testing.T) {
		body := "data: {\"type\":\"response.completed\",\"response\":{\"id\":\"r\",\"status\":\"completed\",\"usage\":{\"input_tokens\":9,\"output_tokens\":3,\"total_tokens\":12}}}\n\n"
		log, _, err := ProcesserOpenAiRes(context.Background(), strings.NewReader(body), true, time.Now(), true)
		if err != nil {
			t.Fatal(err)
		}
		if want := (models.Usage{PromptTokens: 9, CompletionTokens: 3, TotalTokens: 12}); log.Usage != want {
			t.Fatalf("usage = %+v; want %+v", log.Usage, want)
		}
	})

	t.Run("data_only_completed_total_fallback", func(t *testing.T) {
		body := "data: {\"type\":\"response.completed\",\"response\":{\"id\":\"r\",\"status\":\"completed\",\"usage\":{\"input_tokens\":11,\"output_tokens\":8}}}\n\n"
		log, _, err := ProcesserOpenAiRes(context.Background(), strings.NewReader(body), true, time.Now(), true)
		if err != nil {
			t.Fatal(err)
		}
		if want := (models.Usage{PromptTokens: 11, CompletionTokens: 8, TotalTokens: 19}); log.Usage != want {
			t.Fatalf("usage = %+v; want %+v", log.Usage, want)
		}
	})

	for _, tc := range []struct {
		name     string
		event    string
		dataOnly bool
	}{
		{"event_incomplete_usage", "event: response.incomplete\ndata: ", false},
		{"data_only_incomplete_usage", "data: ", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			payload := `{"type":"response.incomplete","response":{"id":"r","status":"incomplete","usage":{"input_tokens":4,"output_tokens":2,"total_tokens":6}}}`
			body := tc.event + payload + "\n\n"
			log, _, err := ProcesserOpenAiRes(context.Background(), strings.NewReader(body), true, time.Now(), true)
			if err != nil {
				t.Fatal(err)
			}
			if want := (models.Usage{PromptTokens: 4, CompletionTokens: 2, TotalTokens: 6}); log.Usage != want {
				t.Fatalf("usage = %+v; want %+v", log.Usage, want)
			}
		})
	}

	for _, tc := range []struct {
		name     string
		event    string
		dataOnly bool
	}{
		{"event_failed_with_usage", "event: response.failed\ndata: ", false},
		{"data_only_failed_with_usage", "data: ", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			payload := `{"type":"response.failed","response":{"id":"r","status":"failed","error":{"code":"server_error","message":"boom"},"usage":{"input_tokens":5,"output_tokens":2,"total_tokens":7}}}`
			body := tc.event + payload + "\n\n"
			log, output, err := ProcesserOpenAiRes(context.Background(), strings.NewReader(body), true, time.Now(), true)
			if err == nil {
				t.Fatal("expected stream failure error")
			}
			if log == nil {
				t.Fatal("failed stream with usage must return non-nil log")
			}
			if want := (models.Usage{PromptTokens: 5, CompletionTokens: 2, TotalTokens: 7}); log.Usage != want {
				t.Fatalf("usage = %+v; want %+v", log.Usage, want)
			}
			if output == nil {
				t.Fatal("output should not be nil")
			}
		})
	}

	t.Run("normal_stream_not_misjudged", func(t *testing.T) {
		body := "event: response.created\ndata: {\"type\":\"response.created\",\"response\":{\"id\":\"r\",\"status\":\"in_progress\"}}\n\n" +
			"event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"delta\":\"an error message\"}\n\n" +
			"event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"r\",\"status\":\"completed\",\"usage\":{\"input_tokens\":9,\"output_tokens\":3,\"total_tokens\":12}}}\n\n"
		log, _, err := ProcesserOpenAiRes(context.Background(), strings.NewReader(body), true, time.Now(), true)
		if err != nil {
			t.Fatalf("normal stream reported error: %v", err)
		}
		if want := (models.Usage{PromptTokens: 9, CompletionTokens: 3, TotalTokens: 12}); log.Usage != want {
			t.Fatalf("usage = %+v; want %+v", log.Usage, want)
		}
	})
}

func TestProcesserOpenAIStreamSemantics(t *testing.T) {
	t.Run("usage_total_fallback", func(t *testing.T) {
		body := "data: {\"choices\":[],\"usage\":{\"prompt_tokens\":11,\"completion_tokens\":8}}\n\ndata: [DONE]\n\n"
		log, _, err := ProcesserOpenAI(context.Background(), strings.NewReader(body), true, time.Now(), true)
		if err != nil {
			t.Fatal(err)
		}
		if want := (models.Usage{PromptTokens: 11, CompletionTokens: 8, TotalTokens: 19}); log.Usage != want {
			t.Fatalf("usage = %+v; want %+v", log.Usage, want)
		}
	})

	t.Run("event_lines_not_emitted_and_event_error_detected", func(t *testing.T) {
		body := "event: message\ndata: {\"choices\":[{\"delta\":{\"content\":\"hi\"}}]}\n\n" +
			"event: error\ndata: {\"error\":{\"message\":\"boom\"}}\n\n"
		log, output, err := ProcesserOpenAI(context.Background(), strings.NewReader(body), true, time.Now(), true)
		if err == nil {
			t.Fatal("expected stream failure error")
		}
		if log != nil {
			t.Fatalf("log should be nil when failure has no usage, got %+v", log)
		}
		if output != nil {
			for _, s := range output.OfStringArray {
				if strings.HasPrefix(s, "event:") {
					t.Fatalf("event line leaked into output: %q", output.OfStringArray)
				}
			}
		}
	})

	t.Run("data_type_error_detected", func(t *testing.T) {
		body := "data: {\"type\":\"error\",\"message\":\"boom\"}\n\n"
		_, _, err := ProcesserOpenAI(context.Background(), strings.NewReader(body), true, time.Now(), true)
		if err == nil {
			t.Fatal("expected data.type error to be detected")
		}
	})

	t.Run("failure_after_usage_returns_log_and_error", func(t *testing.T) {
		body := "data: {\"choices\":[],\"usage\":{\"prompt_tokens\":7,\"completion_tokens\":3,\"total_tokens\":10}}\n\n" +
			"data: {\"error\":{\"message\":\"boom\"}}\n\n"
		log, _, err := ProcesserOpenAI(context.Background(), strings.NewReader(body), true, time.Now(), true)
		if err == nil {
			t.Fatal("expected stream failure error")
		}
		if log == nil {
			t.Fatal("failed stream with usage must return non-nil log")
		}
		if want := (models.Usage{PromptTokens: 7, CompletionTokens: 3, TotalTokens: 10}); log.Usage != want {
			t.Fatalf("usage = %+v; want %+v", log.Usage, want)
		}
	})

	t.Run("normal_content_mentioning_error_not_misjudged", func(t *testing.T) {
		body := "data: {\"choices\":[{\"delta\":{\"content\":\"the word \\\"error\\\" is normal\"}}]}\n\ndata: [DONE]\n\n"
		log, _, err := ProcesserOpenAI(context.Background(), strings.NewReader(body), true, time.Now(), true)
		if err != nil {
			t.Fatalf("normal chunk reported error: %v", err)
		}
		if log == nil {
			t.Fatal("missing log")
		}
	})
}

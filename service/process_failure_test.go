package service

import (
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/atopos31/llmio/consts"
	"github.com/atopos31/llmio/models"
)

func TestProcesserOpenAiResStreamDataOnlyUsageAndFailures(t *testing.T) {
	for _, prefix := range []string{"data:", "event:response.completed\ndata: ", "data: [DONE]\n\ndata:"} {
		body := prefix + `{"type":"response.completed","response":{"status":"failed","error":{"code":"sensitive"},"usage":{"input_tokens":4}}}` + "\n\n"
		log, _, err := ProcesserOpenAiRes(t.Context(), strings.NewReader(body), true, time.Now(), false)
		if err == nil || strings.Contains(err.Error(), "sensitive") || log == nil || log.Usage != withStreamTerminal(wantResponsesUsage(4, 0), "failed") {
			t.Errorf("missed or unsafe terminal failure for %q", prefix)
		}
	}
	const completed = `{"type":"response.completed","response":{"id":"r","status":"completed","usage":{"input_tokens":9,"output_tokens":3,"total_tokens":12}}}`
	const incomplete = `{"type":"response.incomplete","response":{"id":"r","status":"incomplete","usage":{"input_tokens":4,"output_tokens":2,"total_tokens":6}}}`
	const failed = `{"type":"response.failed","response":{"id":"r","status":"failed","error":{"code":"server_error","message":"boom"},"usage":{"input_tokens":5,"output_tokens":2,"total_tokens":7}}}`
	const normal = "event: response.created\ndata: " + `{"type":"response.created","response":{"id":"r","status":"in_progress"}}` + "\n\n" +
		"event: response.output_text.delta\ndata: " + `{"type":"response.output_text.delta","delta":"an error message"}` + "\n\n" +
		"event: response.completed\n"
	for _, tc := range []struct {
		name, prefix, payload, terminal string
		want                            models.Usage
	}{
		{"data_only_completed_usage", "", completed, "completed", wantResponsesUsage(9, 3)},
		{"data_only_completed_total_fallback", "", `{"type":"response.completed","response":{"id":"r","status":"completed","usage":{"input_tokens":11,"output_tokens":8}}}`, "completed", wantResponsesUsage(11, 8)},
		{"event_incomplete_usage", "event: response.incomplete\n", incomplete, "incomplete", wantResponsesUsage(4, 2)},
		{"data_only_incomplete_usage", "", incomplete, "incomplete", wantResponsesUsage(4, 2)},
		{"normal_stream_not_misjudged", normal, completed, "completed", wantResponsesUsage(9, 3)},
		{"event_only_incomplete", "event: response.incomplete\n", `{}`, "incomplete", wantResponsesUsage(0, 0)},
		{"status_only", "", `{"response":{"status":"completed","error":null}}`, "completed", wantResponsesUsage(0, 0)},
		{"legacy_usage", "", `{"usage":{"input_tokens":3}}`, "unconfirmed", wantResponsesUsage(3, 0)},
		{"done_without_terminal", "", `[DONE]`, "unconfirmed", wantResponsesUsage(0, 0)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			checkUsage(t, ProcesserOpenAiRes, tc.prefix+"data: "+tc.payload+"\n\n", true, withStreamTerminal(tc.want, tc.terminal))
		})
	}
	for _, prefix := range []string{"event: response.failed\n", ""} {
		checkFailedStream(t, ProcesserOpenAiRes, prefix+"data: "+failed+"\n\n", withStreamTerminal(wantResponsesUsage(5, 2), "failed"), failed)
	}
}

func TestProcesserOpenAiResExplicitFailure(t *testing.T) {
	const failure = `{"status":"failed","error":{"message":"sensitive"},"usage":{"input_tokens":5}}`
	for _, tc := range []struct {
		name, body string
		stream     bool
		want       models.Usage
	}{
		{"status only", `data: {"response":` + failure + `}`, true, withStreamTerminal(wantResponsesUsage(5, 0), "failed")},
		{"late failure", `data: {"type":"response.completed","usage":{"input_tokens":5}}` + "\n\ndata: " + `{"response":{"status":"failed"}}`, true, withStreamTerminal(wantResponsesUsage(5, 0), "failed")},
		{"error without usage", `data: {"type":"error","message":"sensitive"}`, true, withStreamTerminal(wantResponsesUsage(0, 0), "failed")},
		{"nonstream status", failure, false, wantResponsesUsage(5, 0)},
		{"nonstream status without error", `{"status":"failed","usage":{"input_tokens":5}}`, false, wantResponsesUsage(5, 0)},
		{"nonstream error", `{"error":{"message":"sensitive"},"usage":{"input_tokens":5}}`, false, wantResponsesUsage(5, 0)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			log, _, err := ProcesserOpenAiRes(t.Context(), strings.NewReader(tc.body), tc.stream, time.Now(), false)
			if err == nil || strings.Contains(err.Error(), "sensitive") || log == nil || log.Usage != tc.want {
				t.Fatalf("expected safe failure with usage %+v, got log=%+v err=%v", tc.want, log, err)
			}
		})
	}
	checkUsage(t, ProcesserOpenAiRes, `{"status":"completed","error":null,"usage":{"input_tokens":5}}`, false, wantResponsesUsage(5, 0))
}

func TestProcesserOpenAiResReadFailure(t *testing.T) {
	const usage = `data: {"usage":{"input_tokens":5,"input_tokens_details":{"cached_tokens":2}}}` + "\n\n"
	for _, tc := range []struct{ tail, terminal string }{
		{"", "unconfirmed"},
		{`data: {"type":"response.completed","usage":{"input_tokens":0},"output":[`, "unconfirmed"},
		{`data: {"type":"response.completed"}` + "\n\n", "completed"},
	} {
		pipe := NewLogPipe()
		_, err := io.WriteString(pipe, usage+tc.tail)
		requireNoError(t, err)
		cause := errors.New("sensitive read failure")
		pipe.CloseWithError(cause)
		log, _, err := ProcesserOpenAiRes(t.Context(), pipe, true, time.Now(), false)
		if !errors.Is(err, cause) || strings.Contains(err.Error(), "sensitive") || log == nil || log.Usage != withStreamTerminal(wantUsage(5, 0, 2), tc.terminal) {
			t.Errorf("terminal=%s: log=%+v err=%v", tc.terminal, log, err)
		}
	}
}

func checkFailedStream(t *testing.T, process Processer, body string, want models.Usage, payload string) {
	t.Helper()
	log, output, err := process(t.Context(), strings.NewReader(body), true, time.Now(), true)
	if err == nil || log == nil || log.Usage != want {
		t.Fatalf("expected failed stream with usage %+v; log=%+v err=%v", want, log, err)
	}
	if output == nil || len(output.OfStringArray) != 1 || output.OfStringArray[0] != payload {
		t.Fatalf("wrong payloads for failed stream: %+v", output)
	}
}

func TestNonStreamUsageOnReadFailure(t *testing.T) {
	for _, tc := range []struct {
		body string
		want int64
	}{
		{`{"usage":{"total_tokens":17}}`, 17},
		{`{"usage":{"total_tokens":17},"choices":[`, 0},
		{`{"usage":{"total_tokens":"invalid"}}`, 0},
		{`{"choices":[]}`, 0},
	} {
		pipe := NewLogPipe()
		_, err := io.WriteString(pipe, tc.body)
		requireNoError(t, err)
		pipe.CloseWithError(io.ErrUnexpectedEOF)
		log, _, err := ProcesserOpenAI(t.Context(), pipe, false, time.Now(), true)
		if err != io.ErrUnexpectedEOF || (tc.want == 0 && log != nil) || (tc.want != 0 && (log == nil || log.TotalTokens != tc.want)) {
			t.Errorf("body=%s log=%+v err=%v", tc.body, log, err)
		}
	}
}

func TestChatStreamTransportFailureKeepsUsage(t *testing.T) {
	db := setupRecorderDB(t)
	for _, tail := range []string{"", "data: [DONE]\n\n"} {
		pipe := NewLogPipe()
		_, err := io.WriteString(pipe, "data:{\"usage\":{\"total_tokens\":17}}\n\n"+tail)
		requireNoError(t, err)
		pipe.CloseWithError(io.ErrUnexpectedEOF)
		id := beginTestLog(t, models.ChatLog{Style: consts.StyleOpenAI})
		RecordLog(t.Context(), time.Now(), pipe, ProcesserOpenAI, id, Before{Stream: true}, false, nil)
		requireNoError(t, WaitForLogIdle(t.Context()))
		var log models.ChatLog
		requireNoError(t, db.First(&log, id).Error)
		if log.Status != consts.StatusError || !strings.Contains(log.Error, io.ErrUnexpectedEOF.Error()) || log.TotalTokens != 17 {
			t.Errorf("tail=%q: status=%s tokens=%d error=%q", tail, log.Status, log.TotalTokens, log.Error)
		}
	}
}

func TestProcesserOpenAIStreamSemantics(t *testing.T) {
	body := "data: " + `{"choices":[],"usage":{"prompt_tokens":11,"completion_tokens":8}}` + "\n\ndata: [DONE]\n\n"
	checkUsage(t, ProcesserOpenAI, body, true, wantUsage(11, 8, 0))
	for _, body := range []string{
		"event: message\ndata: {\"choices\":[{\"delta\":{\"content\":\"hi\"}}]}\n\nevent: error\ndata: {\"error\":{\"message\":\"boom\"}}\n\n",
		"data: {\"type\":\"error\",\"message\":\"boom\"}\n\n",
	} {
		log, output, err := ProcesserOpenAI(t.Context(), strings.NewReader(body), true, time.Now(), true)
		if err == nil || log != nil || output != nil {
			t.Fatalf("failure without usage returned log=%+v output=%+v err=%v", log, output, err)
		}
	}
	const snapshot = `{"choices":[],"usage":{"prompt_tokens":7,"completion_tokens":3,"total_tokens":10}}`
	checkFailedStream(t, ProcesserOpenAI, "data: "+snapshot+"\n\ndata: {\"error\":{\"message\":\"boom\"}}\n\n", wantUsage(7, 3, 0), snapshot)
	body = "data: " + `{"choices":[{"delta":{"content":"the word \"error\" is normal"}}]}` + "\n\ndata: [DONE]\n\n"
	checkUsage(t, ProcesserOpenAI, body, true, models.Usage{})
}

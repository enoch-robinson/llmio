package handler

import (
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/atopos31/llmio/consts"
	"github.com/atopos31/llmio/models"
	"github.com/atopos31/llmio/privacy"
	"github.com/tidwall/gjson"
)

func TestPrivacyUsageProtectedSSE(t *testing.T) {
	for _, tc := range []struct {
		name, eol, template string
		prompt, completion  int64
	}{
		{"multiline LF", "\n", "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":%q}}],\ndata: \"usage\":{\"prompt_tokens\":4,\"completion_tokens\":3,\"total_tokens\":7}}\n\ndata: [DONE]\n\n", 4, 3},
		{"no-space LF", "\n", "data:{\"choices\":[{\"index\":0,\"delta\":{\"content\":%q}}],\"usage\":{\"prompt_tokens\":5,\"completion_tokens\":2,\"total_tokens\":7}}\n\ndata:[DONE]\n\n", 5, 2},
		{"multiline CRLF", "\r\n", "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":%q}}],\ndata: \"usage\":{\"prompt_tokens\":4,\"completion_tokens\":3,\"total_tokens\":7}}\n\ndata: [DONE]\n\n", 4, 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			up := relayServer(t, func(w http.ResponseWriter, r *http.Request) {
				raw, _ := io.ReadAll(r.Body)
				tag := gjson.GetBytes(raw, "messages.0.content").Str
				if !strings.HasPrefix(tag, privacy.Prefix) || strings.Contains(string(raw), sampleAddress) {
					t.Errorf("unsafe outbound: %s", raw)
				}
				w.Header().Set("Content-Type", "text/event-stream")
				body := strings.ReplaceAll(fmt.Sprintf(tc.template, tag), "\n", tc.eol)
				io.WriteString(w, body)
				if f, ok := w.(http.Flusher); ok {
					f.Flush()
				}
			})
			cfg := setupPrivacy(t, up.URL)
			publish(t, cfg)
			w := gatewayRequest(ChatCompletionsHandler, strings.Replace(sampleChat, `"model"`, `"stream":true,"model"`, 1))
			if w.Code != 200 || !strings.Contains(w.Body.String(), sampleAddress) || strings.Contains(w.Body.String(), privacy.Prefix) {
				t.Fatalf("SSE %d %s", w.Code, w.Body.String())
			}
			waitFor(t, "protected usage", func() bool {
				var l models.ChatLog
				return models.DB.Limit(1).Find(&l).Error == nil && l.Status == consts.StatusSuccess && l.TotalTokens == 7
			})
			var logs []models.ChatLog
			if err := models.DB.Find(&logs).Error; err != nil || len(logs) != 1 {
				t.Fatalf("logs %v %v", logs, err)
			}
			if l := logs[0]; l.PromptTokens != tc.prompt || l.CompletionTokens != tc.completion || l.TotalTokens != 7 || l.ChatIO {
				t.Fatalf("log %+v", l)
			}
		})
	}
}

func TestProtectedSSEReadAfterTruncation(t *testing.T) {
	const partial = "data: {"
	tail := strings.NewReader(partial)
	stream := newProtectedSSEStream(io.MultiReader(
		strings.NewReader("data: {}\r\n\r"),
		strings.NewReader("\n"),
		tail,
	))
	buf := make([]byte, 32)
	n, err := stream.Read(buf)
	if string(buf[:n]) != "data: {}\n" || err != nil || tail.Len() != len(partial) {
		t.Fatalf("first event: %q, %v; unread tail: %d bytes", buf[:n], err, tail.Len())
	}
	for i := range 2 {
		if n, err := stream.Read(buf); n != 0 || err != privacy.BadResponse {
			t.Fatalf("read %d after complete event: got %d bytes, %v", i+1, n, err)
		}
	}
}

func TestProtectedSSEPartialFrameLimit(t *testing.T) {
	const prefix = ":\ndata:"
	exact := prefix + strings.Repeat("x", maxProtectedSSEFrame-len(prefix))
	withFault := func(input string) io.Reader {
		return io.MultiReader(strings.NewReader(input), iotest.ErrReader(io.ErrUnexpectedEOF))
	}
	for _, tc := range []struct {
		name string
		in   io.Reader
		want error
	}{
		{"truncated at limit", strings.NewReader(exact), privacy.BadResponse},
		{"over limit without newline", strings.NewReader(exact + "x"), privacy.Limit},
		{"read fault at limit", withFault(exact), io.ErrUnexpectedEOF},
		{"over limit before next read", withFault(exact + "x"), privacy.Limit},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := io.ReadAll(newProtectedSSEStream(tc.in))
			if err != tc.want || len(got) != 0 {
				t.Fatalf("got %d bytes, %v; want no output and %v", len(got), err, tc.want)
			}
		})
	}
}

func TestProtectedSSEStreamAdapter(t *testing.T) {
	// Frame boundaries, field order and optional spaces must not depend on
	// whether a CRLF is delivered in one read or two.
	const frames = ": ping\r\n\r\ndata:{\"a\":1,\r\nevent:message_delta\r\ndata:\"b\":2}\r\n\r\ndata:[DONE]\r\r"
	stream := newProtectedSSEStream(iotest.OneByteReader(strings.NewReader(frames)))
	got, err := io.ReadAll(stream)
	if err != nil || string(got) != "event: message_delta\ndata: {\"a\":1, \"b\":2}\ndata: [DONE]\n" {
		t.Fatalf("normalized frames: %q, %v", got, err)
	}
	line := `data: {"a":1}`
	exact := "data:" + strings.Repeat(" ", maxProtectedSSEFrame-9) + "{}\r\r"
	for _, tc := range []struct {
		name, in string
		size     int
		err      bool
	}{
		{"LF", line + "\n\n", len(line), false},
		{"CRLF", line + "\r\n\r\n", len(line), false},
		{"CR multiline", "data: {\"a\":1,\rdata: \"b\":2}\r\r", len(`data: {"a":1,`) + len(`data: "b":2}`), false},
		{"comment", ": ping\n" + line + "\n\n", len(line), false},
		{"exact limit", exact, len(exact) - 2, false},
		{"multiline over limit", ":\n" + exact, 0, true},
		{"truncated", line + "\n", 0, true},
		{"limit", "data: " + strings.Repeat("x", 1<<20) + "\n\n", 0, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newProtectedSSEStream(strings.NewReader(tc.in))
			_, err := io.ReadAll(s)
			if tc.err {
				if err == nil {
					t.Fatal("expected frame limit error")
				}
				return
			}
			if err != nil || s.size != tc.size {
				t.Fatalf("err=%v size=%d want=%d", err, s.size, tc.size)
			}
		})
	}
}

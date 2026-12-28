package handler

import (
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/atopos31/llmio/models"
	"github.com/atopos31/llmio/privacy"
)

func TestPrivacyUsageProtectedSSE(t *testing.T) {
	const multiline = "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":%q}}],\ndata: \"usage\":{\"prompt_tokens\":4,\"completion_tokens\":3,\"total_tokens\":7}}\n\ndata: [DONE]\n\n"
	cases := []struct {
		name, template            string
		prompt, completion, total int64
	}{
		{"multiline LF", multiline, 4, 3, 7},
		{"multiline CRLF", strings.ReplaceAll(multiline, "\n", "\r\n"), 4, 3, 7},
		{"no-space LF", "data:{\"choices\":[{\"index\":0,\"delta\":{\"content\":%q}}],\"usage\":{\"prompt_tokens\":5,\"completion_tokens\":2,\"total_tokens\":7}}\n\ndata:[DONE]\n\n", 5, 2, 7},
		{"split tag and separate usage", "", 0, 0, 11},
	}
	up := privacyUpstream(t, func(w http.ResponseWriter, r privacyRequest) {
		tag := r.text(chatProtocol.inputPath)
		checkAbsent(t, "upstream", fmt.Sprint(r.Header, r.body), sampleAddress, "caller-secret")
		if !strings.HasPrefix(tag, privacy.Prefix) || len(tag) < 12 || int(r.attempt) > len(cases) {
			t.Error("missing email marker or unexpected retry")
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		if template := cases[r.attempt-1].template; template != "" {
			writeFrame(w, fmt.Sprintf(template, tag))
			return
		}
		for _, part := range []string{tag[:1], tag[1:11], tag[11:]} {
			writeFrame(w, fmt.Sprintf("data: "+chatProtocol.delta+"\n\n", part))
		}
		writeFrame(w, "data: {\"choices\":[],\"usage\":{\"total_tokens\":11}}\n\ndata: [DONE]\n\n")
	})
	publish(t, setupPrivacy(t, up.URL))
	for i, tc := range cases {
		w := gatewayRequest(ChatCompletionsHandler, chatProtocol.payload(sampleAddress, true))
		checkCalls(t, tc.name, int32(i+1), up)
		checkGateway(t, tc.name, w, 200, sampleAddress, privacy.Prefix)
		waitRelayLogs(t)
		log := checkPrivacyChatLog(t, w.Header().Get("X-LLMIO-Trace"))
		if log.PromptTokens != tc.prompt || log.CompletionTokens != tc.completion || log.TotalTokens != tc.total || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("%s: prompt=%d completion=%d total=%d cache=%q", tc.name, log.PromptTokens, log.CompletionTokens, log.TotalTokens, w.Header().Get("Cache-Control"))
		}
	}
	privacyRows[models.ChatLog](t, models.DB, len(cases))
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

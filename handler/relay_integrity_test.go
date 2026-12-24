package handler

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/atopos31/llmio/service"
)

const relayStreamRequest = `{"model":"m-test","stream":true,"messages":[{"role":"user","content":"hi"}]}`

func TestRelayStatus(t *testing.T) {
	for _, status := range []int{201, 202, 400, 422, 429} {
		t.Run(strconv.Itoa(status), func(t *testing.T) {
			up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				if status == 429 {
					w.Header().Set("Retry-After", "10")
				}
				w.WriteHeader(status)
				if status < 300 {
					io.WriteString(w, largeCompletionBody(5))
				} else {
					io.WriteString(w, `{"error":{"message":"invalid request"}}`)
				}
			}))
			defer up.Close()
			setupErrorBodyDB(t, up.URL, "")
			w := doChatRequest(t)
			if w.Code != status || (status == 429 && w.Header().Get("Retry-After") != "10") {
				t.Errorf("status=%d retry=%q", w.Code, w.Header().Get("Retry-After"))
			}
			if status < 300 && w.Body.String() != largeCompletionBody(5) {
				t.Errorf("success body=%q", w.Body.String())
			}
			waitFor(t, "relay logs", func() bool { return len(service.RunningLogs()) == 0 })
		})
	}
}

func TestRelayInterruptedBody(t *testing.T) {
	for _, stream := range []bool{true, false} {
		t.Run("stream="+strconv.FormatBool(stream), func(t *testing.T) {
			up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if stream {
					w.Header().Set("Content-Type", "text/event-stream")
					io.WriteString(w, sseFrame(0))
				} else {
					io.WriteString(w, `{"choices":[`)
				}
				w.(http.Flusher).Flush()
				panic(http.ErrAbortHandler)
			}))
			defer up.Close()
			setupErrorBodyDB(t, up.URL, "")
			body := strings.Replace(relayStreamRequest, "true", strconv.FormatBool(stream), 1)
			res, _ := streamRequest(t, serveLLMIO(t).URL, "/v1/chat/completions", body)
			if b, err := io.ReadAll(res.Body); err == nil {
				t.Errorf("unexpected clean EOF after upstream abort: %q", b)
			}
			waitFor(t, "relay logs", func() bool { return len(service.RunningLogs()) == 0 })
		})
	}
}

func TestRelayIntegrity(t *testing.T) {
	const end = "data: [DONE]\n\n"
	frame := sseFrame(0)
	for _, tc := range []struct {
		name, first, last string
		length, sample    bool
	}{
		{"sample", frame, end, false, true},
		{"inside data", frame[:18], frame[18:] + end, false, false},
		{"between lines", "event: message\r\n", frame + end, false, false},
		{"declared length", frame, end, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			withHeartbeat(t, 50*time.Millisecond)
			up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				if tc.sample {
					w.Header().Set("Content-Type", "application/json")
				}
				if tc.length {
					w.Header().Set("Content-Length", strconv.Itoa(len(tc.first)+len(tc.last)))
				}
				io.WriteString(w, tc.first)
				w.(http.Flusher).Flush()
				if !tc.sample {
					time.Sleep(140 * time.Millisecond)
				}
				io.WriteString(w, tc.last)
			}))
			defer up.Close()
			setupErrorBodyDB(t, up.URL, "not-a-match")
			res, _ := streamRequest(t, serveLLMIO(t).URL, "/v1/chat/completions", relayStreamRequest)
			b, err := io.ReadAll(res.Body)
			got := string(b)
			if tc.length {
				if res.ContentLength != -1 || !strings.Contains(got, ": keep-alive\n\n") {
					t.Errorf("length=%d body=%q", res.ContentLength, got)
				}
				got = strings.ReplaceAll(got, ": keep-alive\n\n", "")
			}
			if err != nil || got != tc.first+tc.last {
				t.Errorf("response damaged: %q, err=%v", b, err)
			}
			waitFor(t, "relay logs", func() bool { return len(service.RunningLogs()) == 0 })
		})
	}
}

package service

import (
	"bufio"
	"fmt"
	"io"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

func manyChunkStream(n int) string {
	var s strings.Builder
	s.Grow(n * 96)
	for i := range n {
		fmt.Fprintf(&s, "data: {\"choices\":[{\"delta\":{\"content\":\"chunk-%d\"}}]}\n\n", i)
	}
	s.WriteString("data: [DONE]\n\n")
	return s.String()
}

func TestProcesserOpenAIKeepsPerChunkOutput(t *testing.T) {
	const n = 2000
	body := manyChunkStream(n)
	_, output, err := ProcesserOpenAI(t.Context(), strings.NewReader(body), true, time.Now(), true)
	requireNoError(t, err)
	logEqual(t, "输出块数", len(output.OfStringArray), n)
	for i, got := range output.OfStringArray {
		want := fmt.Sprintf(`{"choices":[{"delta":{"content":"chunk-%d"}}]}`, i)
		if got != want {
			t.Fatalf("第 %d 块 = %q, want %q", i, got, want)
		}
	}

	allocs := testing.AllocsPerRun(3, func() {
		if _, _, err := ProcesserOpenAI(t.Context(), strings.NewReader(body), true, time.Now(), true); err != nil {
			t.Fatal(err)
		}
	})
	if allocs > 64 {
		t.Fatalf("2000 块累积分配了 %.0f 次，应远小于块数（旧实现约 2031 次）", allocs)
	}
}

func TestScannerTokenSkipsCommentLines(t *testing.T) {
	sc := bufio.NewScanner(strings.NewReader("data: a\n\n: OPENROUTER PROCESSING\nevent: ping\ndata: b\n:\n"))
	var got []string
	for line := range ScannerToken(sc) {
		got = append(got, string(line))
	}
	want := []string{"data: a", "event: ping", "data: b"}
	if !slices.Equal(got, want) {
		t.Fatalf("行 = %q, want %q", got, want)
	}
}

func TestProcesserSkipsCommentLines(t *testing.T) {
	const token = `{"choices":[{"delta":{"content":"hi"}}]}`
	const delta = `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"hi"}}`
	const stop = `{"type":"message_stop"}`
	for _, tc := range []struct {
		name      string
		process   Processer
		heartbeat string
		gap       time.Duration
		tail      string
		want      []string
		size      int
	}{
		{"OpenAI", ProcesserOpenAI, ": OPENROUTER PROCESSING", 150 * time.Millisecond,
			"data: " + token + "\n\n: keep-alive\ndata: [DONE]\n\n", []string{token},
			len("data: "+token) + len("data: [DONE]")},
		{"Anthropic", ProcesserAnthropic, ": ping", 120 * time.Millisecond,
			"event: content_block_delta\ndata: " + delta + "\n\nevent: message_stop\ndata: " + stop + "\n\n", []string{delta, stop},
			len("event: content_block_delta") + len("data: "+delta) + len("event: message_stop") + len("data: "+stop)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r, w := io.Pipe()
				go func() {
					defer w.Close()
					io.WriteString(w, tc.heartbeat+"\n\n")
					time.Sleep(tc.gap)
					io.WriteString(w, tc.tail)
				}()
				log, output, err := tc.process(t.Context(), r, true, time.Now(), true)
				requireNoError(t, err)
				logEqual(t, "首字时延", log.FirstChunkTime, tc.gap)
				if !slices.Equal(output.OfStringArray, tc.want) {
					t.Fatalf("输出 = %q, want %q", output.OfStringArray, tc.want)
				}
				logEqual(t, "Size", log.Size, tc.size)
			})
		})
	}
}

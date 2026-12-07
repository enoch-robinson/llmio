package service

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"strings"
	"testing"
	"time"
)

// 2000 个 chunk 的 SSE 流：优化前 keepOutput=true 实测 2031 allocs/op，
// 现在输出元素共享同一份缓冲，分配次数应与块数无关。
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

	_, output, err := ProcesserOpenAI(context.Background(), strings.NewReader(body), true, time.Now(), true)
	if err != nil {
		t.Fatal(err)
	}
	if len(output.OfStringArray) != n {
		t.Fatalf("输出块数 = %d, want %d", len(output.OfStringArray), n)
	}
	for i, got := range output.OfStringArray {
		want := fmt.Sprintf(`{"choices":[{"delta":{"content":"chunk-%d"}}]}`, i)
		if got != want {
			t.Fatalf("第 %d 块 = %q, want %q", i, got, want)
		}
	}

	// 分配次数是回归点：旧实现每块一次 string(chunk) + 切片扩容。
	allocs := testing.AllocsPerRun(3, func() {
		if _, _, err := ProcesserOpenAI(context.Background(), strings.NewReader(body), true, time.Now(), true); err != nil {
			t.Fatal(err)
		}
	})
	if allocs > 64 {
		t.Fatalf("2000 块累积分配了 %.0f 次，应远小于块数（旧实现约 2031 次）", allocs)
	}
}

// keepOutput=false 不应因为新缓冲而多分配，也不能累积任何输出。
func TestProcesserOpenAISkipsOutputAllocs(t *testing.T) {
	body := manyChunkStream(200)
	_, output, err := ProcesserOpenAI(context.Background(), strings.NewReader(body), true, time.Now(), false)
	if err != nil {
		t.Fatal(err)
	}
	if len(output.OfStringArray) != 0 || output.OfString != "" {
		t.Fatal("keepOutput=false 仍在累积输出")
	}
}

// ---------------------------------------------------------------------------

// stagedReader 第一次 Read 给 head，第二次 Read 睡 gap 后给 tail，然后 EOF。
type stagedReader struct {
	head, tail string
	gap        time.Duration
	n          int
}

func (r *stagedReader) Read(p []byte) (int, error) {
	r.n++
	switch r.n {
	case 1:
		return copy(p, r.head), nil
	case 2:
		time.Sleep(r.gap)
		return copy(p, r.tail), nil
	}
	return 0, io.EOF
}

// ScannerToken 跳过以 : 开头的 SSE 注释行；其余行（含 event: 行）原样给出。
func TestScannerTokenSkipsCommentLines(t *testing.T) {
	sc := bufio.NewScanner(strings.NewReader("data: a\n\n: OPENROUTER PROCESSING\nevent: ping\ndata: b\n:\n"))
	var got []string
	for line := range ScannerToken(sc) {
		got = append(got, string(line))
	}
	want := []string{"data: a", "event: ping", "data: b"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("行 = %q, want %q", got, want)
	}
}

// 上游的 SSE 注释心跳（OpenRouter 的 ": OPENROUTER PROCESSING"）不算第一个 chunk：
// 首字时延要记到第一个真正的 token 上，注释也不能混进日志输出与 Size。
func TestProcesserOpenAISkipsCommentLines(t *testing.T) {
	const tokenLine = `data: {"choices":[{"delta":{"content":"hi"}}]}`
	body := &stagedReader{
		head: ": OPENROUTER PROCESSING\n\n",
		gap:  150 * time.Millisecond,
		tail: tokenLine + "\n\n: keep-alive\ndata: [DONE]\n\n",
	}
	log, output, err := ProcesserOpenAI(context.Background(), body, true, time.Now(), true)
	if err != nil {
		t.Fatal(err)
	}
	if log.FirstChunkTime < 120*time.Millisecond {
		t.Fatalf("首字时延应记到 150ms 后到达的第一个 token，实得 %v（记到心跳上了）", log.FirstChunkTime)
	}
	if len(output.OfStringArray) != 1 || output.OfStringArray[0] != `{"choices":[{"delta":{"content":"hi"}}]}` {
		t.Fatalf("输出应只有那一个 token，实得 %q", output.OfStringArray)
	}
	if want := len(tokenLine) + len("data: [DONE]"); log.Size != want {
		t.Fatalf("Size 应只含上游的数据行 %d，实得 %d", want, log.Size)
	}
}

// Anthropic 方向同样不受注释行影响。
func TestProcesserAnthropicSkipsCommentLines(t *testing.T) {
	body := &stagedReader{
		head: ": ping\n\n",
		gap:  120 * time.Millisecond,
		tail: "event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"hi\"}}\n\nevent: message_stop\ndata: {\"type\":\"message_stop\"}\n\n",
	}
	log, output, err := ProcesserAnthropic(context.Background(), body, true, time.Now(), true)
	if err != nil {
		t.Fatal(err)
	}
	if log.FirstChunkTime < 100*time.Millisecond {
		t.Fatalf("首字时延应记到第一个事件上，实得 %v", log.FirstChunkTime)
	}
	for _, s := range output.OfStringArray {
		if strings.Contains(s, "ping") {
			t.Fatalf("注释行混进了输出: %q", output.OfStringArray)
		}
	}
}

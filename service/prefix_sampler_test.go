package service

import (
	"bytes"
	"errors"
	"io"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// slowBody 是一个按固定间隔逐段吐字节的 ReadCloser，Close 后 Read 立即返回错误。
// 遵守 io.Reader 契约：一次没吐完的段留在 rem 里下次接着给。
type slowBody struct {
	chunks [][]byte
	gap    time.Duration
	rem    []byte
	closed atomic.Bool
}

func (b *slowBody) Read(p []byte) (int, error) {
	if b.closed.Load() {
		return 0, errors.New("closed")
	}
	if len(b.rem) > 0 {
		n := copy(p, b.rem)
		b.rem = b.rem[n:]
		return n, nil
	}
	if len(b.chunks) == 0 {
		return 0, io.EOF
	}
	time.Sleep(b.gap)
	n := copy(p, b.chunks[0])
	b.rem = b.chunks[0][n:]
	b.chunks = b.chunks[1:]
	return n, nil
}

func (b *slowBody) Close() error {
	b.closed.Store(true)
	return nil
}

func readAll(r io.Reader) ([]byte, error) {
	var buf bytes.Buffer
	_, err := io.Copy(&buf, r)
	return buf.Bytes(), err
}

// 小而快的 body：预算内读到 EOF，样本就是整包，之后 Read 立即 EOF。
func TestPrefixSamplerSmallBodyCompletesWithinBudget(t *testing.T) {
	body := &slowBody{chunks: [][]byte{[]byte(`{"error":{"message":"quota exceeded"}}`)}, gap: 10 * time.Millisecond}
	s := newPrefixSampler(body, 64<<10)
	head := s.Sample(time.Second, 50*time.Millisecond)
	if string(head) != `{"error":{"message":"quota exceeded"}}` {
		t.Fatalf("样本应为整包，实得 %q", head)
	}
	rest, err := readAll(s)
	if err != nil || len(rest) != 0 {
		t.Fatalf("剩余应为空且 EOF，实得 %q err=%v", rest, err)
	}
	_ = s.Close()
}

// 慢流：样本只拿到预算内到达的那几段，其余字节经 Read 无损续上，总量与上游一致。
func TestPrefixSamplerSlowStreamLossless(t *testing.T) {
	const n = 30
	chunks := make([][]byte, n)
	for i := range chunks {
		chunks[i] = []byte(strings.Repeat("x", 100))
	}
	body := &slowBody{chunks: chunks, gap: 20 * time.Millisecond}
	s := newPrefixSampler(body, 64<<10)

	t0 := time.Now()
	head := s.Sample(100*time.Millisecond, 50*time.Millisecond)
	waited := time.Since(t0)
	// 100ms 预算、每段 20ms：样本约 5 段，远小于整流（600ms）
	if len(head) == 0 || len(head) >= n*100 {
		t.Fatalf("样本应是前缀而非整包：%d 字节", len(head))
	}
	if waited > 300*time.Millisecond {
		t.Fatalf("采样应被预算截断，实等 %v", waited)
	}
	rest, err := readAll(s)
	if err != nil {
		t.Fatalf("续读失败: %v", err)
	}
	if got := len(head) + len(rest); got != n*100 {
		t.Fatalf("转发总字节应与上游一致：want %d got %d", n*100, got)
	}
	_ = s.Close()
}

// 快速大流：goroutine 读满额度即退出，之后的字节直接从原 body 续读，仍无损。
func TestPrefixSamplerFastLargeStreamHandsOverToBody(t *testing.T) {
	var full bytes.Buffer
	for i := 0; i < 2000; i++ {
		full.WriteString("data: {\"choices\":[{\"delta\":{\"content\":\"the quick brown fox\"}}]}\n\n")
	}
	chunks := make([][]byte, 0, 8)
	all := full.Bytes()
	for len(all) > 0 {
		n := 4096
		if n > len(all) {
			n = len(all)
		}
		chunks = append(chunks, all[:n])
		all = all[n:]
	}
	body := &slowBody{chunks: chunks}
	s := newPrefixSampler(body, 64<<10)
	head := s.Sample(time.Second, 50*time.Millisecond)
	if len(head) != 64<<10 {
		t.Fatalf("样本应为整 64KB，实得 %d", len(head))
	}
	select {
	case <-s.done:
	default:
		t.Fatalf("读满额度后 goroutine 应已退出")
	}
	rest, err := readAll(s)
	if err != nil {
		t.Fatalf("续读失败: %v", err)
	}
	if !bytes.Equal(append(append([]byte{}, head...), rest...), full.Bytes()) {
		t.Fatalf("拼回后应与上游逐字节一致")
	}
	_ = s.Close()
}

// 上游在预算内一个字节都不给（TTFT 长）：样本为空，流照常续上。
func TestPrefixSamplerSilentWithinBudget(t *testing.T) {
	body := &slowBody{chunks: [][]byte{[]byte("late"), []byte("-tok")}, gap: 300 * time.Millisecond}
	s := newPrefixSampler(body, 64<<10)
	t0 := time.Now()
	head := s.Sample(50*time.Millisecond, 50*time.Millisecond)
	if len(head) != 0 {
		t.Fatalf("预算内无数据，样本应为空，实得 %q", head)
	}
	if time.Since(t0) > 200*time.Millisecond {
		t.Fatalf("应按预算返回，实等 %v", time.Since(t0))
	}
	rest, err := readAll(s)
	if err != nil || string(rest) != "late-tok" {
		t.Fatalf("续读应无损，实得 %q err=%v", rest, err)
	}
	_ = s.Close()
}

// Close 后 Read 立即返回、后台 goroutine 退出、原 body 被 Close。
func TestPrefixSamplerCloseStopsGoroutine(t *testing.T) {
	before := runtime.NumGoroutine()
	body := &slowBody{chunks: [][]byte{[]byte("a"), []byte("b")}, gap: 50 * time.Millisecond}
	s := newPrefixSampler(body, 64<<10)
	_ = s.Sample(10*time.Millisecond, 10*time.Millisecond)
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Read(make([]byte, 8)); !errors.Is(err, io.ErrClosedPipe) {
		t.Fatalf("Close 后 Read 应返回 ErrClosedPipe，实得 %v", err)
	}
	if !body.closed.Load() {
		t.Fatalf("原 body 应被 Close")
	}
	deadline := time.Now().Add(2 * time.Second)
	for runtime.NumGoroutine() > before && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if g := runtime.NumGoroutine(); g > before {
		t.Fatalf("后台 goroutine 泄漏：before=%d after=%d", before, g)
	}
}

// 上游中途读错：错误经 Read 原样透出（转发侧据此落 response_stream 错误）。
func TestPrefixSamplerPropagatesReadError(t *testing.T) {
	boom := errors.New("upstream reset")
	s := newPrefixSampler(io.NopCloser(io.MultiReader(strings.NewReader("partial"), errReader{boom})), 64<<10)
	head := s.Sample(time.Second, 50*time.Millisecond)
	if string(head) != "partial" {
		t.Fatalf("样本 %q", head)
	}
	rest, err := readAll(s)
	if string(rest) != "" || !errors.Is(err, boom) {
		t.Fatalf("应透出上游错误，实得 rest=%q err=%v", rest, err)
	}
	_ = s.Close()
}

// TestErrorMatcherStreamBudgetIsShort 断言 errorMatcherStreamBudget 的取值：
// 正常流式上游（Content-Type 未设 text/event-stream）的等待上限为 300ms+settle。
func TestErrorMatcherStreamBudgetIsShort(t *testing.T) {
	const want = 300 * time.Millisecond
	if errorMatcherStreamBudget != want {
		t.Fatalf("errorMatcherStreamBudget 应为 %v，实为 %v", want, errorMatcherStreamBudget)
	}
}

// TestErrorMatcherBudgetLimitsWaitOnNormalStream 端到端验证：正常流式上游（无错误体）
// 经 prefixSampler 采样后，客户端等待时间不超过 budget+settle。
func TestErrorMatcherBudgetLimitsWaitOnNormalStream(t *testing.T) {
	chunks := make([][]byte, 5)
	for i := range chunks {
		chunks[i] = []byte("data: {\"choices\":[{\"delta\":{\"content\":\"x\"}}]}\n\n")
	}
	body := &slowBody{chunks: chunks, gap: 150 * time.Millisecond}
	s := newPrefixSampler(body, 64<<10)

	t0 := time.Now()
	head := s.Sample(errorMatcherStreamBudget, errorMatcherStreamSettle)
	elapsed := time.Since(t0)

	const maxWait = 700 * time.Millisecond
	if elapsed > maxWait {
		t.Fatalf("正常流等待时间过长：%v（上限 %v）", elapsed, maxWait)
	}
	// 流仍无损：剩余字节经 Read 全部拿到
	rest, err := io.Copy(io.Discard, s)
	if err != nil {
		t.Fatalf("续读失败: %v", err)
	}
	_ = head
	_ = rest
	_ = s.Close()
}

type errReader struct{ err error }

func (r errReader) Read([]byte) (int, error) { return 0, r.err }

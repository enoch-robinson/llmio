package service

import (
	"io"
	"sync"
	"time"
)

// errorMatcherStreamBudget 流式响应上采样 ErrorMatcher 的等待上限。
//
// "200 但 body 是错误"的报文都是小而快的——上游已经把响应头发出来了，错误体
// 紧跟其后，通常几十毫秒内到齐。再长只会让"上游正常流式、但 Content-Type 没写
// text/event-stream"的那条流白等。
const errorMatcherStreamBudget = 300 * time.Millisecond

// prefixSampler 在有限时间内从响应体读一段前缀作为 ErrorMatcher 的样本。
// 到点后不再等：已读到的字节作为样本，其余字节连同原 body 无损交给转发。
//
// 为什么限时不限量：流式上游不一定带 text/event-stream（中转站常见），按 64KB
// 采样会把一条正常的流憋到攒够为止——客户端连响应头都拿不到。
//
// 为什么要有 goroutine：io.Reader 的 Read 不可超时，不关 body 就打断不了，而关了
// body 流就没了。所以读放在 goroutine 里，采样侧等到点为止，之后由 Read 接着
// 交出 goroutine 攒下的字节；goroutine 读满额度退出后，Read 直接续读原 body。
type prefixSampler struct {
	body io.ReadCloser

	mu       sync.Mutex
	buf      []byte // 已读、尚未交出的字节
	readErr  error  // goroutine 读到的终态：io.EOF 表示 body 到头，nil 表示读满了额度
	finished bool   // goroutine 已退出
	closed   bool

	more    chan struct{} // 有新字节（容量 1，非阻塞信号）
	done    chan struct{} // goroutine 退出
	closedC chan struct{} // Close 调用过
}

// newPrefixSampler 起一个后台读 goroutine，至多预读 limit 字节。
func newPrefixSampler(body io.ReadCloser, limit int64) *prefixSampler {
	s := &prefixSampler{
		body:    body,
		more:    make(chan struct{}, 1),
		done:    make(chan struct{}),
		closedC: make(chan struct{}),
	}
	go s.run(limit)
	return s
}

func (s *prefixSampler) run(limit int64) {
	defer close(s.done)
	// 读满 limit 或 body 到头即停；CopyN 在短于 limit 时返回 io.EOF。
	_, err := io.CopyN(writerFunc(s.append), s.body, limit)
	s.mu.Lock()
	s.readErr = err
	s.finished = true
	s.mu.Unlock()
}

func (s *prefixSampler) append(p []byte) (int, error) {
	s.mu.Lock()
	s.buf = append(s.buf, p...)
	s.mu.Unlock()
	s.signalMore()
	return len(p), nil
}

func (s *prefixSampler) signalMore() {
	select {
	case s.more <- struct{}{}:
	default:
	}
}

// errorMatcherStreamSettle 拿到第一段字节后再给的收尾窗口。
//
// 错误体的各段几乎同时到达，但一次 Read 未必把它读齐（分块写出、跨 TCP 段）；
// 等这一小会儿能把样本收齐。正常流只多等这一小会儿，之后照常转发。
const errorMatcherStreamSettle = 200 * time.Millisecond

// Sample 收集样本：body 到头或读满额度即返回；否则最多等 budget。
// 拿到第一段字节后再给 settle 的收尾窗口（见 errorMatcherStreamSettle）。
// 之后调 Read 续收其余字节；Close 必须在转发结束后调用。
func (s *prefixSampler) Sample(budget, settle time.Duration) []byte {
	deadline := time.NewTimer(budget)
	defer deadline.Stop()
	var settleC <-chan time.Time
	var settleT *time.Timer
	take := func() []byte {
		s.mu.Lock()
		b := s.buf
		s.buf = nil
		s.mu.Unlock()
		return b
	}
	for {
		s.mu.Lock()
		if s.finished || s.closed {
			b := s.buf
			s.buf = nil
			s.mu.Unlock()
			return b
		}
		hasData := len(s.buf) > 0
		s.mu.Unlock()

		if hasData && settleT == nil {
			settleT = time.NewTimer(settle)
			defer settleT.Stop()
			settleC = settleT.C
		}
		select {
		case <-s.more:
		case <-s.done:
		case <-s.closedC:
		case <-settleC:
			return take()
		case <-deadline.C:
			return take()
		}
	}
}

// sampledEOF is checked before the first Read. No bytes may have arrived
// between Sample returning its prefix and the background reader reaching EOF.
func (s *prefixSampler) sampledEOF() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.finished && s.readErr == io.EOF && len(s.buf) == 0
}

// Read 把 goroutine 攒下的字节交给转发侧；goroutine 退出后直接续读原 body。
func (s *prefixSampler) Read(p []byte) (int, error) {
	s.mu.Lock()
	for len(s.buf) == 0 && !s.finished && !s.closed {
		s.mu.Unlock()
		select {
		case <-s.more:
		case <-s.done:
		case <-s.closedC:
		}
		s.mu.Lock()
	}
	if s.closed {
		s.mu.Unlock()
		return 0, io.ErrClosedPipe
	}
	if len(s.buf) > 0 {
		n := copy(p, s.buf)
		s.buf = s.buf[n:]
		s.mu.Unlock()
		return n, nil
	}
	err := s.readErr
	s.mu.Unlock()
	if err == io.EOF {
		return 0, io.EOF
	}
	if err != nil {
		return 0, err
	}
	// 读满了额度、body 还有余量：goroutine 已退出，这里不会再与它并发。
	// 不持锁调 body.Read——否则上游静默时 Close 会被锁挡住。
	return s.body.Read(p)
}

// Close 关闭原 body 并让后续 Read 立即返回。后台 goroutine 若还阻塞在 Read 上，
// body.Close 会让它退出。
func (s *prefixSampler) Close() error {
	s.mu.Lock()
	if !s.closed {
		s.closed = true
		close(s.closedC)
	}
	s.mu.Unlock()
	return s.body.Close()
}

// writerFunc 把函数适配成 io.Writer。
type writerFunc func(p []byte) (int, error)

func (f writerFunc) Write(p []byte) (int, error) { return f(p) }

var _ io.ReadCloser = (*prefixSampler)(nil)

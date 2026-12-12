package service

import (
	"bytes"
	"io"
	"sync"
)

// LogPipeBuffer 日志管道的缓冲段数：日志协程落后这么多段之前，转发侧不必等它。
// processer 每 chunk 只做微秒级的解析，这个余量足够吃掉 GC 停顿与调度抖动；
// 真持续落后时写满阻塞（背压），不丢日志。
const LogPipeBuffer = 256

// LogPipe 把转发侧的字节异步交给 RecordLog，两边只隔一个有界通道。
//
// 旧实现是 io.Pipe：写端必须等读端把这一块读走才能返回，而写端排在客户端 Write
// 之前——日志协程每慢一拍（GC、被抢占、ioLog 的逐块累积），客户端就晚一拍收到
// 那一块，1:1 传导。有界通道给了缓冲余量：日志侧的短暂卡顿不再传导到客户端。
//
// 与 io.Pipe 一样的契约：写端 CloseWithError(err) 之后读端读完已入队字节读到 err
// （nil 视为 EOF）；读端 Close 之后写端立即失败、不再阻塞。
type LogPipe struct {
	ch        chan []byte
	done      chan struct{} // 读端 Close 过
	remain    []byte        // 一段还没交完的尾巴
	closeErr  error         // 写端收尾带来的错误，在 close(ch) 之前写入
	closeOnce sync.Once
	doneOnce  sync.Once
}

func NewLogPipe() *LogPipe { return newLogPipe(LogPipeBuffer) }

// NewProtectedLogPipe limits asynchronous backlog to eight 32 KiB chunks.
func NewProtectedLogPipe() *LogPipe { return newLogPipe(8) }
func newLogPipe(capacity int) *LogPipe {
	return &LogPipe{
		ch:   make(chan []byte, capacity),
		done: make(chan struct{}),
	}
}

// closed 读端是否已关闭。
func (p *LogPipe) closed() bool {
	select {
	case <-p.done:
		return true
	default:
		return false
	}
}

// Write 复制一份入队——调用方的缓冲（池化的 32KB）随后会被复用，不能持有原切片。
// 读端已关闭时返回 io.ErrClosedPipe，不再阻塞。
func (p *LogPipe) Write(b []byte) (int, error) {
	if len(b) == 0 {
		return 0, nil
	}
	if p.closed() {
		return 0, io.ErrClosedPipe
	}
	select {
	case p.ch <- bytes.Clone(b):
		return len(b), nil
	case <-p.done:
		return 0, io.ErrClosedPipe
	}
}

// CloseWithError 关闭写端。
func (p *LogPipe) CloseWithError(err error) {
	p.closeOnce.Do(func() {
		p.closeErr = err // happens-before 下面的 close：读端观察到关闭后才读它
		close(p.ch)
	})
}

// Read 交出入队的字节。实现 io.Reader，供 processer 消费。
// 读端自己关了之后 Read 一律 ErrClosedPipe（即便还有没交出的字节）。
func (p *LogPipe) Read(b []byte) (int, error) {
	for {
		if p.closed() {
			return 0, io.ErrClosedPipe
		}
		if len(p.remain) > 0 {
			n := copy(b, p.remain)
			p.remain = p.remain[n:]
			return n, nil
		}
		select {
		case c, ok := <-p.ch:
			if !ok {
				if p.closeErr != nil {
					return 0, p.closeErr
				}
				return 0, io.EOF
			}
			p.remain = c
		case <-p.done:
			return 0, io.ErrClosedPipe
		}
	}
}

// Close 关闭读端。此后 Read 返回 io.ErrClosedPipe，Write 立即失败。
func (p *LogPipe) Close() error {
	p.doneOnce.Do(func() { close(p.done) })
	return nil
}

var _ io.ReadWriteCloser = (*LogPipe)(nil)

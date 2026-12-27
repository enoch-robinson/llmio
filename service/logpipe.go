package service

import (
	"bytes"
	"cmp"
	"io"
	"sync"
)

// LogPipeBuffer 日志管道的缓冲段数：日志协程落后这么多段之前，转发侧不必等它。
// processer 每 chunk 只做微秒级的解析，这个余量足够吃掉 GC 停顿与调度抖动；
// 真持续落后时写满阻塞（背压），不丢日志。
const LogPipeBuffer = 256

// LogPipe 把转发侧的字节异步交给 RecordLog，两边只隔一个有界通道。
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
		p.closeErr = cmp.Or(err, io.EOF)
		close(p.ch)
	})
}

// Read 交出入队的字节。实现 io.Reader，供 processer 消费。
// 读端自己关了之后 Read 一律 ErrClosedPipe（即便还有没交出的字节）。
func (p *LogPipe) Read(b []byte) (int, error) {
	if p.closed() {
		return 0, io.ErrClosedPipe
	}
	if len(p.remain) == 0 {
		select {
		case chunk, ok := <-p.ch:
			if !ok {
				return 0, p.closeErr
			}
			if p.closed() {
				return 0, io.ErrClosedPipe
			}
			p.remain = chunk
		case <-p.done:
			return 0, io.ErrClosedPipe
		}
	}
	n := copy(b, p.remain)
	p.remain = p.remain[n:]
	return n, nil
}

// Close 关闭读端。此后 Read 返回 io.ErrClosedPipe，Write 立即失败。
func (p *LogPipe) Close() error {
	p.doneOnce.Do(func() { close(p.done) })
	return nil
}

var _ io.ReadWriteCloser = (*LogPipe)(nil)

package service

import (
	"bytes"
	"errors"
	"io"
	"strings"
	"testing"
	"time"
)

// 字节按写入顺序到达读端，写端关闭后读端读到 EOF。
func TestLogPipeDeliversInOrderThenEOF(t *testing.T) {
	p := NewLogPipe()
	go func() {
		_, _ = p.Write([]byte("data: 1\n"))
		_, _ = p.Write([]byte("data: 2\n"))
		p.CloseWithError(nil)
	}()
	got, err := io.ReadAll(p)
	if err != nil {
		t.Fatalf("CloseWithError(nil) 之后应读到 EOF，实得 %v", err)
	}
	if string(got) != "data: 1\ndata: 2\n" {
		t.Fatalf("顺序或内容不对: %q", got)
	}
}

// CloseWithError(err)：已入队的字节先读完，再读到那个 err。转发侧靠它把
// 「客户端断开」的阶段归因交给日志协程。
func TestLogPipeCloseWithErrorHandsErrorToReader(t *testing.T) {
	p := NewLogPipe()
	_, _ = p.Write([]byte("partial"))
	boom := errors.New("client gone")
	p.CloseWithError(boom)
	got, err := io.ReadAll(p)
	if string(got) != "partial" {
		t.Fatalf("关闭前入队的字节不能丢: %q", got)
	}
	if !errors.Is(err, boom) {
		t.Fatalf("应读到写端交来的错误，实得 %v", err)
	}
}

// 读端 Close：阻塞中的 Write 立即失败，之后的 Read / Write 也立即失败。
func TestLogPipeReaderCloseUnblocksWriter(t *testing.T) {
	p := NewLogPipe()
	for range LogPipeBuffer {
		_, _ = p.Write([]byte("x"))
	}
	done := make(chan error, 1)
	go func() {
		_, err := p.Write([]byte("y")) // 缓冲已满，会阻塞
		done <- err
	}()
	time.Sleep(20 * time.Millisecond) // 让 Write 先卡住
	if err := p.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if !errors.Is(err, io.ErrClosedPipe) {
			t.Fatalf("读端关闭后 Write 应返回 ErrClosedPipe，实得 %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("读端关闭后 Write 仍阻塞")
	}
	if _, err := p.Read(make([]byte, 1)); !errors.Is(err, io.ErrClosedPipe) {
		t.Fatalf("读端关闭后 Read 应返回 ErrClosedPipe，实得 %v", err)
	}
	if _, err := p.Write([]byte("z")); !errors.Is(err, io.ErrClosedPipe) {
		t.Fatalf("读端关闭后 Write 应返回 ErrClosedPipe，实得 %v", err)
	}
}

// 读端 Close 时正阻塞着的 Read 也要立即返回。
func TestLogPipeReaderCloseUnblocksReader(t *testing.T) {
	p := NewLogPipe()
	done := make(chan error, 1)
	go func() {
		_, err := p.Read(make([]byte, 8))
		done <- err
	}()
	time.Sleep(20 * time.Millisecond)
	_ = p.Close()
	select {
	case err := <-done:
		if !errors.Is(err, io.ErrClosedPipe) {
			t.Fatalf("实得 %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("读端关闭后 Read 仍阻塞")
	}
}

// Write 复制一份入队：调用方的缓冲（池化的 32KB）随后会被复用，不能持有原切片。
func TestLogPipeWriteDoesNotRetainCallerBuffer(t *testing.T) {
	p := NewLogPipe()
	buf := []byte("hello")
	_, _ = p.Write(buf)
	copy(buf, "XXXXX")
	p.CloseWithError(nil)
	got, err := io.ReadAll(p)
	if err != nil || string(got) != "hello" {
		t.Fatalf("应保留写入时的字节 hello，实得 %q err=%v", got, err)
	}
}

// 一段很长、读端缓冲很短：Read 按读端缓冲切片交出，不丢不重。
func TestLogPipeSplitsLongChunksAcrossReads(t *testing.T) {
	p := NewLogPipe()
	long := strings.Repeat("0123456789", 1000)
	_, _ = p.Write([]byte(long))
	p.CloseWithError(nil)
	var out bytes.Buffer
	tmp := make([]byte, 7)
	for {
		n, err := p.Read(tmp)
		out.Write(tmp[:n])
		if err != nil {
			break
		}
	}
	if out.String() != long {
		t.Fatalf("长段切片读出后应一致: got %d bytes", out.Len())
	}
}

// 空 Write 不占通道位置。
func TestLogPipeEmptyWriteIsNoop(t *testing.T) {
	p := NewLogPipe()
	n, err := p.Write(nil)
	if n != 0 || err != nil || len(p.ch) != 0 {
		t.Fatalf("空写入应为 no-op: n=%d err=%v queued=%d", n, err, len(p.ch))
	}
	p.CloseWithError(nil)
	if _, err := io.ReadAll(p); err != nil {
		t.Fatal(err)
	}
}

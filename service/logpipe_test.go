package service

import (
	"errors"
	"io"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

func TestLogPipeDelivery(t *testing.T) {
	for _, tc := range []struct {
		name   string
		chunks []string
		err    error
	}{
		{"ordered EOF", []string{"data: 1\n", "data: 2\n"}, nil},
		{"partial before failure", []string{"partial"}, errors.New("client gone")},
		{"caller buffer reuse", []string{"hello"}, nil},
		{"split reads", []string{strings.Repeat("0123456789", 1000)}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := NewLogPipe()
			write := func() {
				for _, chunk := range tc.chunks {
					buf := []byte(chunk)
					if n, err := p.Write(buf); err != nil || n != len(buf) {
						t.Errorf("write: %d bytes, %v", n, err)
					}
					clear(buf)
				}
				p.CloseWithError(tc.err)
			}
			if len(tc.chunks) > 1 {
				go write()
			} else {
				write()
			}
			var out strings.Builder
			_, err := io.CopyBuffer(&out, p, make([]byte, 7))
			if !errors.Is(err, tc.err) || out.String() != strings.Join(tc.chunks, "") {
				t.Fatalf("received %d bytes, err=%v; want err=%v", out.Len(), err, tc.err)
			}
		})
	}
}

func TestLogPipeReaderCloseUnblocks(t *testing.T) {
	for _, op := range []string{"Read", "Write"} {
		t.Run(op, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				p := NewLogPipe()
				blocked := p.Read
				if op == "Write" {
					for range LogPipeBuffer {
						_, _ = p.Write([]byte("x"))
					}
					blocked = p.Write
				}
				done := make(chan error, 1)
				go func() {
					_, err := blocked([]byte("y"))
					done <- err
				}()
				synctest.Wait()
				if len(done) != 0 {
					t.Fatal("operation returned before reader close")
				}
				requireNoError(t, p.Close())
				select {
				case err := <-done:
					if !errors.Is(err, io.ErrClosedPipe) {
						t.Fatalf("blocked %s: %v", op, err)
					}
				case <-time.After(2 * time.Second):
					t.Fatalf("%s still blocked after close", op)
				}
				if _, err := p.Read(make([]byte, 1)); !errors.Is(err, io.ErrClosedPipe) {
					t.Fatalf("Read after close: %v", err)
				}
				if _, err := p.Write([]byte("z")); !errors.Is(err, io.ErrClosedPipe) {
					t.Fatalf("Write after close: %v", err)
				}
			})
		})
	}
}

func TestLogPipeEmptyWriteIsNoop(t *testing.T) {
	p := NewLogPipe()
	n, err := p.Write(nil)
	if n != 0 || err != nil || len(p.ch) != 0 {
		t.Fatalf("空写入应为 no-op: n=%d err=%v queued=%d", n, err, len(p.ch))
	}
	p.CloseWithError(nil)
	_, err = io.ReadAll(p)
	requireNoError(t, err)
}

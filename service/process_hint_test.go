package service

import (
	"bytes"
	"io"
	"strings"
	"testing"
)

type closeRecorder struct {
	io.Reader
	closed bool
}

func (c *closeRecorder) Close() error { c.closed = true; return nil }

func TestReadAllWithHint(t *testing.T) {
	data := []byte(strings.Repeat("x", 10<<10))
	for _, hint := range []int64{0, 1, 1024, int64(len(data)), int64(len(data)) + 4096} {
		got, err := readAllWithHint(bytes.NewReader(data), hint)
		if err != nil {
			t.Fatalf("hint=%d: %v", hint, err)
		}
		if !bytes.Equal(got, data) {
			t.Fatalf("hint=%d: 读出的内容不一致", hint)
		}
	}

	// body 比 hint 短：不能截断，也不能报错。
	got, err := readAllWithHint(strings.NewReader("abc"), 1<<20)
	if err != nil || string(got) != "abc" {
		t.Fatalf("短 body: got=%q err=%v", got, err)
	}

	// body 比 hint 长：正常增长。
	long := bytes.Repeat([]byte("y"), 8192)
	got, err = readAllWithHint(bytes.NewReader(long), 128)
	if err != nil || !bytes.Equal(got, long) {
		t.Fatalf("长 body: len=%d err=%v", len(got), err)
	}
}

func TestWithSizeHint(t *testing.T) {
	r := &closeRecorder{Reader: strings.NewReader("body")}
	if got := WithSizeHint(r, 0); got != r {
		t.Fatal("hint<=0 时不应包装")
	}
	wrapped := WithSizeHint(r, 4)
	h, ok := wrapped.(interface{ SizeHint() int64 })
	if !ok || h.SizeHint() != 4 {
		t.Fatalf("SizeHint 丢失: %T", wrapped)
	}
	if err := wrapped.Close(); err != nil {
		t.Fatal(err)
	}
	if !r.closed {
		t.Fatal("Close 没有转发给底层 reader")
	}
}

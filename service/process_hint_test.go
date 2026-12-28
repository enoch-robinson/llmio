package service

import (
	"bytes"
	"errors"
	"io"
	"strings"
	"testing"
	"testing/iotest"
)

func TestReadAllWithHint(t *testing.T) {
	data := strings.Repeat("x", 10<<10)
	boom := errors.New("read failed")
	for _, tc := range []struct {
		body string
		hint int64
		err  error
	}{
		{data, 0, nil},
		{data, 1, nil},
		{data, 1024, nil},
		{data, int64(len(data)), nil},
		{data, int64(len(data)) + 4096, nil},
		{"abc", 1 << 20, nil},
		{strings.Repeat("y", 8192), 128, nil},
		{data, 128, boom},
	} {
		var r io.Reader = strings.NewReader(tc.body)
		if tc.err != nil {
			r = io.MultiReader(r, iotest.ErrReader(tc.err))
		}
		got, err := readAllWithHint(r, tc.hint, MaxScannerBufferSize)
		if !errors.Is(err, tc.err) || !bytes.Equal(got, []byte(tc.body)) {
			t.Fatalf("hint=%d: got %d bytes, %v; want %d bytes, %v", tc.hint, len(got), err, len(tc.body), tc.err)
		}
	}
}

func TestReadAllWithHintTruncatesOnlyLog(t *testing.T) {
	const limit = 4096
	body := strings.Repeat("x", limit)
	for _, hint := range []int64{0, 1, limit, limit + 1} {
		r := strings.NewReader(body + "tail")
		got, err := readAllWithHint(r, hint, limit)
		requireNoError(t, err)
		logEqual(t, "logged prefix", string(got), body)
		tail, err := io.ReadAll(r)
		requireNoError(t, err)
		logEqual(t, "remaining bytes", string(tail), "tail")
	}
}

func TestWithSizeHint(t *testing.T) {
	r := NewLogPipe()
	if got := WithSizeHint(r, 0); got != r {
		t.Fatal("hint<=0 时不应包装")
	}
	wrapped := WithSizeHint(r, 4)
	h, ok := wrapped.(interface{ SizeHint() int64 })
	if !ok || h.SizeHint() != 4 {
		t.Fatalf("SizeHint 丢失: %T", wrapped)
	}
	requireNoError(t, wrapped.Close())
	if _, err := r.Write([]byte("x")); !errors.Is(err, io.ErrClosedPipe) {
		t.Fatal("Close 没有转发给底层 reader")
	}
}

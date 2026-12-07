package service

import (
	"bytes"
	"fmt"
	"io"
	"testing"
)

// hintedReader 模拟 WithSizeHint 包装后的响应流。
type hintedReader struct {
	r    io.Reader
	hint int64
}

func (h hintedReader) Read(p []byte) (int, error) { return h.r.Read(p) }
func (h hintedReader) SizeHint() int64            { return h.hint }

func BenchmarkReadNonStreamBodyHint(b *testing.B) {
	for _, size := range []int{64 << 10, 1 << 20, 8 << 20} {
		data := bytes.Repeat([]byte("x"), size)
		b.Run(fmt.Sprintf("%dKB/hint", size>>10), func(b *testing.B) {
			b.SetBytes(int64(size))
			b.ReportAllocs()
			for b.Loop() {
				r := hintedReader{r: io.LimitReader(bytes.NewReader(data), MaxScannerBufferSize), hint: int64(size)}
				if _, err := readNonStreamBody(r); err != nil {
					b.Fatal(err)
				}
			}
		})
		b.Run(fmt.Sprintf("%dKB/no-hint", size>>10), func(b *testing.B) {
			b.SetBytes(int64(size))
			b.ReportAllocs()
			for b.Loop() {
				r := io.LimitReader(bytes.NewReader(data), MaxScannerBufferSize)
				if _, err := readNonStreamBody(r); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

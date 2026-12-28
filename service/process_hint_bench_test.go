package service

import (
	"bytes"
	"fmt"
	"io"
	"testing"
)

func BenchmarkReadNonStreamBodyHint(b *testing.B) {
	for _, size := range []int{64 << 10, 1 << 20, 8 << 20} {
		data := bytes.Repeat([]byte("x"), size)
		for _, tc := range []struct {
			name string
			hint int64
		}{{"hint", int64(size)}, {"no-hint", 0}} {
			b.Run(fmt.Sprintf("%dKB/%s", size>>10, tc.name), func(b *testing.B) {
				b.SetBytes(int64(size))
				b.ReportAllocs()
				for b.Loop() {
					r := io.LimitReader(bytes.NewReader(data), MaxScannerBufferSize)
					if _, err := readNonStreamBody(WithSizeHint(io.NopCloser(r), tc.hint)); err != nil {
						b.Fatal(err)
					}
				}
			})
		}
	}
}

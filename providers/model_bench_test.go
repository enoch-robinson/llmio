package providers

import (
	"fmt"
	"strings"
	"testing"
)

func benchModelBody(size int, model string) []byte {
	var b strings.Builder
	b.Grow(size + 256)
	b.WriteString(`{"model":"` + model + `","stream":true,"messages":[{"role":"user","content":"`)
	for b.Len() < size {
		b.WriteString("the quick brown fox jumps over the lazy dog. ")
	}
	b.WriteString(`"}]}`)
	return []byte(b.String())
}

// 钉住"公开模型名 ≠ 上游模型名"时不再整包复制：分配应保持在常量级。
func BenchmarkModelBody(b *testing.B) {
	for _, size := range []int{1 << 10, 64 << 10, 1 << 20, 8 << 20} {
		same := benchModelBody(size, "upstream")
		diff := benchModelBody(size, "client-model")
		b.Run(fmt.Sprintf("%dKB/same", size>>10), func(b *testing.B) {
			b.SetBytes(int64(len(same)))
			b.ReportAllocs()
			for b.Loop() {
				r, n, _, err := modelBody(same, "upstream")
				if err != nil || n != int64(len(same)) || r == nil {
					b.Fatal(err)
				}
			}
		})
		b.Run(fmt.Sprintf("%dKB/diff", size>>10), func(b *testing.B) {
			b.SetBytes(int64(len(diff)))
			b.ReportAllocs()
			for b.Loop() {
				r, n, _, err := modelBody(diff, "upstream")
				if err != nil || n <= 0 || r == nil {
					b.Fatal(err)
				}
			}
		})
	}
}

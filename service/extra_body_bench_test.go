package service

import (
	"fmt"
	"testing"
)

func BenchmarkApplyExtraBodyNewTopLevelKeys(b *testing.B) {
	extra := map[string]any{"temperature": 0.5, "top_p": 0.9, "stream": false}
	for _, size := range []int{1 << 10, 64 << 10, 1 << 20, 8 << 20} {
		body := benchOpenAIBody(size)
		b.Run(fmt.Sprintf("%dKB/3new", size>>10), func(b *testing.B) {
			b.SetBytes(int64(len(body)))
			b.ReportAllocs()
			for b.Loop() {
				if _, err := applyExtraBody(body, extra); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

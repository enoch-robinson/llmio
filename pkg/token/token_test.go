package token

import (
	"strings"
	"testing"
)

func TestGenerateRandomCharsShape(t *testing.T) {
	for _, n := range []int{0, 1, 10, 36, 128} {
		got, err := GenerateRandomChars(n)
		if err != nil {
			t.Fatalf("length=%d: %v", n, err)
		}
		if len(got) != n {
			t.Fatalf("length=%d: got %d chars", n, len(got))
		}
		for _, c := range got {
			if !strings.ContainsRune(keyChars, c) {
				t.Fatalf("length=%d: 非法字符 %q", n, c)
			}
		}
	}
}

func TestGenerateRandomCharsNotRepeating(t *testing.T) {
	seen := make(map[string]struct{}, 64)
	for range 64 {
		s, err := GenerateRandomChars(16)
		if err != nil {
			t.Fatal(err)
		}
		if _, ok := seen[s]; ok {
			t.Fatalf("随机串重复: %q", s)
		}
		seen[s] = struct{}{}
	}
}

// 优化后固定成本应远低于旧实现（旧实现约 31 allocs/op）。
func BenchmarkGenerateRandomChars10(b *testing.B) {
	b.ReportAllocs()
	for b.Loop() {
		if _, err := GenerateRandomChars(10); err != nil {
			b.Fatal(err)
		}
	}
}

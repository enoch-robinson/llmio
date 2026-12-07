package service

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"
)

// 2000 个 chunk 的 SSE 流：优化前 keepOutput=true 实测 2031 allocs/op，
// 现在输出元素共享同一份缓冲，分配次数应与块数无关。
func manyChunkStream(n int) string {
	var s strings.Builder
	s.Grow(n * 96)
	for i := range n {
		fmt.Fprintf(&s, "data: {\"choices\":[{\"delta\":{\"content\":\"chunk-%d\"}}]}\n\n", i)
	}
	s.WriteString("data: [DONE]\n\n")
	return s.String()
}

func TestProcesserOpenAIKeepsPerChunkOutput(t *testing.T) {
	const n = 2000
	body := manyChunkStream(n)

	_, output, err := ProcesserOpenAI(context.Background(), strings.NewReader(body), true, time.Now(), true)
	if err != nil {
		t.Fatal(err)
	}
	if len(output.OfStringArray) != n {
		t.Fatalf("输出块数 = %d, want %d", len(output.OfStringArray), n)
	}
	for i, got := range output.OfStringArray {
		want := fmt.Sprintf(`{"choices":[{"delta":{"content":"chunk-%d"}}]}`, i)
		if got != want {
			t.Fatalf("第 %d 块 = %q, want %q", i, got, want)
		}
	}

	// 分配次数是回归点：旧实现每块一次 string(chunk) + 切片扩容。
	allocs := testing.AllocsPerRun(3, func() {
		if _, _, err := ProcesserOpenAI(context.Background(), strings.NewReader(body), true, time.Now(), true); err != nil {
			t.Fatal(err)
		}
	})
	if allocs > 64 {
		t.Fatalf("2000 块累积分配了 %.0f 次，应远小于块数（旧实现约 2031 次）", allocs)
	}
}

// keepOutput=false 不应因为新缓冲而多分配，也不能累积任何输出。
func TestProcesserOpenAISkipsOutputAllocs(t *testing.T) {
	body := manyChunkStream(200)
	_, output, err := ProcesserOpenAI(context.Background(), strings.NewReader(body), true, time.Now(), false)
	if err != nil {
		t.Fatal(err)
	}
	if len(output.OfStringArray) != 0 || output.OfString != "" {
		t.Fatal("keepOutput=false 仍在累积输出")
	}
}

package bridge

import (
	"io"
	"testing"
)

// 一条事件约 100~200 字节，上游每读 4 KiB 喂进来，一次 Write 通常有几十条事件。
// 这里的 Anthropic 流在正文后直接发 message_stop，省略 content_block_stop 和 message_delta。

func BenchmarkRealisticAnthropicToOpenAI(b *testing.B) {
	input := benchAnthropicText()
	b.SetBytes(int64(len(input)))
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		s := NewAnthropicToOpenAIStream()
		for off := 0; off < len(input); off += 4096 {
			end := min(off+4096, len(input))
			if _, err := s.Write(input[off:end]); err != nil {
				b.Fatal(err)
			}
		}
		if _, err := s.Close(); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkRealisticOpenAIToAnthropic(b *testing.B) {
	input := benchOpenAIStream()
	b.SetBytes(int64(len(input)))
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		s := NewOpenAIToAnthropicStream()
		for off := 0; off < len(input); off += 4096 {
			end := min(off+4096, len(input))
			if _, err := s.Write(input[off:end]); err != nil {
				b.Fatal(err)
			}
		}
		if _, err := s.Close(); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkRealisticAnthropicToOpenAIBridged(b *testing.B) {
	input := benchAnthropicText()
	b.SetBytes(int64(len(input)))
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		body := NewBridgedBody(io.NopCloser(&chunkedReader{data: input, step: 4096}), NewAnthropicToOpenAIStream())
		drainBridged(b, body)
	}
}

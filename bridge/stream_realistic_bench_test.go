package bridge

import (
	"io"
	"testing"
)

// 真实 token 流的形态：一条事件约 100~200 字节，上游每读 4KB 喂进来，
// 因此一次 Write 里通常有几十条事件。上面的 Benchmark*Bridged 用的是
// "一条 150 字节事件按 4KB 分片"的人工形态，夸大了单事件成本。

func realisticAnthropicStream(n int) []byte {
	delta := encodeSSE("content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"the quick brown fox "}}`)
	buf := make([]byte, 0, (len(delta)+64)*(n+6))
	buf = append(buf, encodeSSE("message_start", `{"type":"message_start","message":{"id":"msg_bench","type":"message","role":"assistant","model":"bench-model","content":[],"stop_reason":null,"stop_sequence":null,"usage":{"input_tokens":10,"output_tokens":1}}}`)...)
	buf = append(buf, encodeSSE("content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`)...)
	for range n {
		buf = append(buf, delta...)
	}
	buf = append(buf, encodeSSE("message_stop", `{"type":"message_stop"}`)...)
	return buf
}

func realisticOpenAIStream(n int) []byte {
	line := `data: {"id":"chatcmpl-bench","object":"chat.completion.chunk","created":1700000000,"model":"bench-model","choices":[{"index":0,"delta":{"content":"the quick brown fox "},"finish_reason":null}]}` + "\n\n"
	buf := make([]byte, 0, len(line)*(n+1))
	for range n {
		buf = append(buf, line...)
	}
	buf = append(buf, "data: [DONE]\n\n"...)
	return buf
}

func BenchmarkRealisticAnthropicToOpenAI(b *testing.B) {
	input := realisticAnthropicStream(4000)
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
	input := realisticOpenAIStream(4000)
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
	input := realisticAnthropicStream(4000)
	b.SetBytes(int64(len(input)))
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		body := NewBridgedBody(io.NopCloser(&chunkedReader{data: input, step: 4096}), NewAnthropicToOpenAIStream())
		drainBridged(b, body)
	}
}

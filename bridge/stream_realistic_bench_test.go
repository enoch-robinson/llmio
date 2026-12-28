package bridge

import "testing"

// 一条事件约 100~200 字节，上游每读 4 KiB 喂进来，一次 Write 通常有几十条事件。
// 这里的 Anthropic 流在正文后直接发 message_stop，省略 content_block_stop 和 message_delta。

func BenchmarkRealisticAnthropicToOpenAI(b *testing.B) {
	benchmarkTranslate(b, func() Streamer { return NewAnthropicToOpenAIStream() }, benchAnthropicText())
}

func BenchmarkRealisticOpenAIToAnthropic(b *testing.B) {
	benchmarkTranslate(b, func() Streamer { return NewOpenAIToAnthropicStream() }, benchOpenAIStream())
}

func BenchmarkRealisticAnthropicToOpenAIBridged(b *testing.B) {
	benchmarkBridged(b, func() Streamer { return NewAnthropicToOpenAIStream() }, benchAnthropicText())
}

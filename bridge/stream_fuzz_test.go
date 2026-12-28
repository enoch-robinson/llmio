package bridge

import (
	"encoding/json"
	"regexp"
	"testing"
)

// 两条流式翻译器的不变量：
//  1. 任意输入都不能 panic；
//  2. 输出必须仍是格式正确的 SSE，且每个 data（除 [DONE]）都是合法 JSON——
//     翻译层不能把上游的垃圾字节原样漏给客户端；
//  3. 同一段输入无论怎么切块喂进来，拼起来的输出必须一致。SSE 解析器的跨块
//     状态如果写错，线上表现是"偶发半条事件"，只在网络分片碰巧时出现。
//
// 普通 `go test` 会跑下面的种子语料；`go test -fuzz=FuzzOpenAIStream` 才会展开
// 随机输入。种子同时覆盖正常帧、坏 JSON、心跳注释与断在半条事件上的尾巴。

func FuzzOpenAIStreamChunkingInvariant(f *testing.F) {
	f.Add([]byte("data: {\"id\":\"c1\",\"model\":\"m\",\"choices\":[{\"delta\":{\"content\":\"hi\"},\"finish_reason\":null}]}\n\ndata: [DONE]\n\n"))
	f.Add([]byte("data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"t1\",\"function\":{\"name\":\"f\",\"arguments\":\"{\\\"a\\\":\"}}]},\"finish_reason\":null}]}\n\ndata: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"function\":{\"arguments\":\"1}\"}}]},\"finish_reason\":\"tool_calls\"}]}\n\ndata: [DONE]\n\n"))
	f.Add([]byte(": keepalive\n\ndata: not-json\n\ndata: {\"error\":{\"message\":\"boom\"}}\n\n"))
	f.Add([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"半条"))

	checkChunking(f, func() Streamer { return NewOpenAIToAnthropicStream() }, ProtocolAnthropic)
}

func FuzzAnthropicStreamChunkingInvariant(f *testing.F) {
	f.Add([]byte("event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"m1\",\"model\":\"m\",\"usage\":{\"input_tokens\":3}}}\n\nevent: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"hi\"}}\n\nevent: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"))
	f.Add([]byte("event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"tool_use\",\"id\":\"t1\",\"name\":\"f\"}}\n\nevent: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"input_json_delta\",\"partial_json\":\"{\\\"a\\\":1}\"}}\n\nevent: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"tool_use\"},\"usage\":{\"output_tokens\":2}}\n\nevent: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"))
	f.Add([]byte("event: ping\ndata: {}\n\nevent: content_block_delta\ndata: not-json\n\nevent: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"))
	f.Add([]byte("event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"m1"))

	checkChunking(f, func() Streamer { return NewAnthropicToOpenAIStream() }, ProtocolOpenAI)
}

func checkChunking(f *testing.F, newStream func() Streamer, target Protocol) {
	f.Helper()
	f.Fuzz(func(t *testing.T, input []byte) {
		run := func(chunks ...[]byte) string {
			t.Helper()
			out := feed(t, newStream(), chunks...)
			for _, ev := range events(t, out) {
				if target == ProtocolAnthropic && ev.name == "" {
					t.Fatalf("Anthropic 输出事件缺少 event: 名：%q", out)
				}
				if ev.data == "" {
					t.Fatalf("%s 输出事件缺少 data：%q", target, out)
				}
				if target == ProtocolOpenAI && ev.data == "[DONE]" {
					continue
				}
				assertJSONPayload(t, ev.data)
			}
			return out
		}
		whole := run(input)

		// 每个字节位置都劈一次太贵；取中点已足够触发"跨块事件"的主路径，
		// 随机展开会覆盖更多切点。
		if len(input) > 0 {
			mid := len(input) / 2
			split := run(input[:mid], input[mid:])
			if !sameSSE(whole, split) {
				t.Fatalf("切块改变了输出：\nwhole=%q\nsplit=%q", whole, split)
			}
		}
	})
}

// created 是每条 OpenAI 流自己的墙钟时间，同一段输入的两次运行本来就可能跨秒。
// 比较结构时把它归一化，其它字节必须一致。
var createdRE = regexp.MustCompile(`"created":\d+`)

func sameSSE(a, b string) bool {
	const normalized = `"created":0`
	return createdRE.ReplaceAllString(a, normalized) == createdRE.ReplaceAllString(b, normalized)
}

func assertJSONPayload(t *testing.T, data string) {
	t.Helper()
	var v any
	if err := json.Unmarshal([]byte(data), &v); err != nil {
		t.Fatalf("输出 data 不是合法 JSON: %v\n%s", err, data)
	}
}

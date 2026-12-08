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

	f.Fuzz(func(t *testing.T, input []byte) {
		whole := runOpenAIStream(t, input, nil)

		// 每个字节位置都劈一次太贵；取中点已足够触发"跨块事件"的主路径，
		// 随机展开会覆盖更多切点。
		if len(input) > 0 {
			mid := len(input) / 2
			split := runOpenAIStream(t, input, []int{mid})
			if !sameSSE(whole, split) {
				t.Fatalf("切块改变了输出：\nwhole=%q\nsplit=%q", whole, split)
			}
		}
	})
}

func FuzzAnthropicStreamChunkingInvariant(f *testing.F) {
	f.Add([]byte("event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"m1\",\"model\":\"m\",\"usage\":{\"input_tokens\":3}}}\n\nevent: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"hi\"}}\n\nevent: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"))
	f.Add([]byte("event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"tool_use\",\"id\":\"t1\",\"name\":\"f\"}}\n\nevent: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"input_json_delta\",\"partial_json\":\"{\\\"a\\\":1}\"}}\n\nevent: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"tool_use\"},\"usage\":{\"output_tokens\":2}}\n\nevent: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"))
	f.Add([]byte("event: ping\ndata: {}\n\nevent: content_block_delta\ndata: not-json\n\nevent: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"))
	f.Add([]byte("event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"m1"))

	f.Fuzz(func(t *testing.T, input []byte) {
		whole := runAnthropicStream(t, input, nil)
		if len(input) > 0 {
			mid := len(input) / 2
			split := runAnthropicStream(t, input, []int{mid})
			if !sameSSE(whole, split) {
				t.Fatalf("切块改变了输出：\nwhole=%q\nsplit=%q", whole, split)
			}
		}
	})
}

// runOpenAIStream 把 input 按 cuts 切成若干次 Write，最后 Close，返回累计输出。
// cuts 为 nil 表示一次喂完。返回值是拷贝——Write/Close 复用内部缓冲。
func runOpenAIStream(t *testing.T, input []byte, cuts []int) []byte {
	t.Helper()
	s := NewOpenAIToAnthropicStream()
	var out []byte
	prev := 0
	for _, c := range cuts {
		chunk, err := s.Write(input[prev:c])
		if err != nil {
			t.Fatalf("Write: %v", err)
		}
		out = append(out, chunk...)
		prev = c
	}
	chunk, err := s.Write(input[prev:])
	if err != nil {
		t.Fatalf("Write: %v", err)
	}
	out = append(out, chunk...)
	tail, err := s.Close()
	if err != nil {
		t.Fatalf("Close: %v", err)
	}
	out = append(out, tail...)
	assertAnthropicSSE(t, out)
	return out
}

func runAnthropicStream(t *testing.T, input []byte, cuts []int) []byte {
	t.Helper()
	s := NewAnthropicToOpenAIStream()
	var out []byte
	prev := 0
	for _, c := range cuts {
		chunk, err := s.Write(input[prev:c])
		if err != nil {
			t.Fatalf("Write: %v", err)
		}
		out = append(out, chunk...)
		prev = c
	}
	chunk, err := s.Write(input[prev:])
	if err != nil {
		t.Fatalf("Write: %v", err)
	}
	out = append(out, chunk...)
	tail, err := s.Close()
	if err != nil {
		t.Fatalf("Close: %v", err)
	}
	out = append(out, tail...)
	assertOpenAISSE(t, out)
	return out
}

func assertAnthropicSSE(t *testing.T, raw []byte) {
	t.Helper()
	var dec sseDecoder
	evs := dec.Decode(raw)
	evs = append(evs, dec.Flush()...)
	for _, ev := range evs {
		if ev.name == "" {
			t.Fatalf("Anthropic 输出事件缺少 event: 名：%q", raw)
		}
		if ev.data == "" {
			t.Fatalf("Anthropic 输出事件缺少 data：%q", raw)
		}
		assertJSONPayload(t, ev.data)
	}
}

func assertOpenAISSE(t *testing.T, raw []byte) {
	t.Helper()
	var dec sseDecoder
	evs := dec.Decode(raw)
	evs = append(evs, dec.Flush()...)
	for _, ev := range evs {
		if ev.data == "" {
			t.Fatalf("OpenAI 输出事件缺少 data：%q", raw)
		}
		if ev.data == "[DONE]" {
			continue
		}
		assertJSONPayload(t, ev.data)
	}
}

// created 是每条 OpenAI 流自己的墙钟时间，同一段输入的两次运行本来就可能跨秒。
// 比较结构时把它归一化，其它字节必须一致。
var createdRE = regexp.MustCompile(`"created":\d+`)

func sameSSE(a, b []byte) bool {
	return string(createdRE.ReplaceAll(a, []byte(`"created":0`))) ==
		string(createdRE.ReplaceAll(b, []byte(`"created":0`)))
}

func assertJSONPayload(t *testing.T, data string) {
	t.Helper()
	var v any
	if err := json.Unmarshal([]byte(data), &v); err != nil {
		t.Fatalf("输出 data 不是合法 JSON: %v\n%s", err, data)
	}
}

package bridge

import (
	"bytes"
	"errors"
	"io"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/tidwall/gjson"
)

// 流式互转的测试。
//
// 流式的偶发故障（客户端一直等下去、参数片段串了通道）都出在"事件之间的状态"上，
// 因此用例尽量按真实的时间顺序喂字节，并且**故意把一条事件劈成两半**再喂——上游的
// 字节边界与事件边界无关，这正是真机上最容易崩的地方。

// Write/Close 复用内部缓冲，每次返回的内容都要在下一次调用前拷走。
func feed[T string | []byte](t *testing.T, s Streamer, chunks ...T) string {
	t.Helper()
	var out strings.Builder
	for i, chunk := range chunks {
		got, err := s.Write([]byte(chunk))
		if err != nil {
			t.Fatalf("Write 第 %d/%d 片失败: %v", i+1, len(chunks), err)
		}
		out.Write(got)
	}
	tail, err := s.Close()
	if err != nil {
		t.Fatalf("Close (%d 片) 失败: %v", len(chunks), err)
	}
	out.Write(tail)
	return out.String()
}

func requireStreamContains(t *testing.T, out, reason string, fragments ...string) {
	t.Helper()
	for _, fragment := range fragments {
		if !strings.Contains(out, fragment) {
			t.Fatalf("%s，缺少 %q:\n%s", reason, fragment, out)
		}
	}
}

func requireStreamOmits(t *testing.T, out, reason string, fragments ...string) {
	t.Helper()
	for _, fragment := range fragments {
		if strings.Contains(out, fragment) {
			t.Fatalf("%s，出现了 %q:\n%s", reason, fragment, out)
		}
	}
}

func requireClosedStream(t *testing.T, s Streamer) {
	t.Helper()
	if again, err := s.Close(); err != nil || len(again) != 0 {
		t.Fatalf("重复 Close 应无输出且不报错，实际 %q: %v", again, err)
	}
}

// events 把输出切成 (event 名, data) 对。OpenAI 方向没有 event 名。
func events(t *testing.T, raw string) []sseEvent {
	t.Helper()
	var dec sseDecoder
	out := dec.Decode([]byte(raw))
	out = append(out, dec.Flush()...)
	return out
}

// payloads 取出输出里所有 data 的 JSON。
func payloads(t *testing.T, raw string) []map[string]any {
	t.Helper()
	var out []map[string]any
	for _, ev := range events(t, raw) {
		if ev.data == "[DONE]" {
			continue
		}
		out = append(out, decode(t, []byte(ev.data)))
	}
	return out
}

// eventNames 输出里的事件名序列。
func eventNames(t *testing.T, raw string) []string {
	t.Helper()
	var names []string
	for _, ev := range events(t, raw) {
		names = append(names, ev.name)
	}
	return names
}

func requireTwoBlockSequence(t *testing.T, raw string) {
	t.Helper()
	want := []string{
		"message_start",
		"content_block_start", "content_block_delta", "content_block_stop",
		"content_block_start", "content_block_delta", "content_block_stop",
		"message_delta", "message_stop",
	}
	if got := eventNames(t, raw); !slices.Equal(got, want) {
		t.Fatalf("事件序列应为 %v，实际 %v", want, got)
	}
}

func openAIChunk(body string) string {
	return "data: " + body + "\n\n"
}

func openAITextChunk(text, finish string) string {
	return openAIChunk(`{"id":"c1","model":"m","choices":[{"index":0,"delta":{"content":"` + text + `"},"finish_reason":` + finish + `}]}`)
}

func openAIToolDelta(call string) string {
	return openAIChunk(`{"choices":[{"index":0,"delta":{"tool_calls":[` + call + `]},"finish_reason":null}]}`)
}

func anthropicStart() string {
	return anthropicEvent("message_start", `{"type":"message_start","message":{"id":"msg_1","model":"claude"}}`)
}

func anthropicStop() string {
	return anthropicEvent("message_stop", `{"type":"message_stop"}`)
}

func anthropicTextDelta(index int, text string) string {
	return anthropicEvent("content_block_delta", `{"type":"content_block_delta","index":`+strconv.Itoa(index)+`,"delta":{"type":"text_delta","text":"`+text+`"}}`)
}

func anthropicEvent(name, body string) string {
	return "event: " + name + "\ndata: " + body + "\n\n"
}

func TestSSEDecoder(t *testing.T) {
	const jsonLine = `data: {"a":1}`
	data := []sseEvent{{"", `{"a":1}`}}
	for _, tc := range []struct {
		name, first, second string
		decoded, flushed    []sseEvent
	}{
		{"跨片", "event: message_start\ndata: {\"a\"", ":1}\n\n", []sseEvent{{"message_start", `{"a":1}`}}, nil},
		{"CRLF 多行", "", "data: 第一行\r\ndata: 第二行\r\n\r\n", []sseEvent{{"", "第一行\n第二行"}}, nil},
		{"心跳", "", ": keepalive\n\n", nil, nil},
		{"缺空行", "", jsonLine, nil, data},
		{"断在 CR", "", jsonLine + "\r\n\r", nil, data},
		{"未知半行", "", jsonLine + "\n\nnot a field: x", data, nil},
		{"只剥两格", "", "data:   x\n\n", []sseEvent{{"", " x"}}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var d sseDecoder
			if got := d.Decode([]byte(tc.first)); len(got) != 0 {
				t.Fatalf("过早输出: %v", got)
			}
			if got := d.Decode([]byte(tc.second)); !slices.Equal(got, tc.decoded) {
				t.Fatalf("Decode: %v，期望 %v", got, tc.decoded)
			}
			if got := d.Flush(); !slices.Equal(got, tc.flushed) || tc.flushed == nil && got != nil {
				t.Fatalf("Flush: %v，期望 %v", got, tc.flushed)
			}
			if got := d.Flush(); got != nil {
				t.Fatalf("重复 Flush: %v", got)
			}
		})
	}
}

func TestEncodeSSE(t *testing.T) {
	if got := encodeSSE("", `{"a":1}`); got != "data: {\"a\":1}\n\n" {
		t.Fatalf("OpenAI 形状不对: %q", got)
	}
	if got := encodeSSE("message_stop", `{"type":"message_stop"}`); got != "event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n" {
		t.Fatalf("Anthropic 形状不对: %q", got)
	}
}

// ---------------------------------------------------------------------------
// OpenAI → Anthropic
// ---------------------------------------------------------------------------

func checkStream(t *testing.T, s Streamer, tc streamCase) {
	t.Helper()
	out := feed(t, s, tc.chunks...)
	requireStreamContains(t, out, tc.name, tc.want...)
	requireStreamOmits(t, out, tc.name, tc.omit...)
	requireExactNotes(t, s.Notes(), tc.notes...)
	requireClosedStream(t, s)
}

type streamCase struct {
	name               string
	chunks, want, omit []string
	notes              []Note
}

func TestOpenAIToAnthropicStreamLifecycle(t *testing.T) {
	const stop = `"type":"message_stop"`
	const end = `"stop_reason":"end_turn"`
	for _, tc := range []streamCase{
		{"无 finish_reason", []string{openAITextChunk("只有文字", "null"), openAIChunk("[DONE]")}, []string{end, stop}, nil, nil},
		{"无 DONE", []string{openAITextChunk("半截", "null")}, []string{`"type":"content_block_stop"`, `"type":"message_delta"`, stop}, nil, nil},
		{"空流", nil, []string{`"type":"message_start"`, stop}, nil, nil},
		{"尾帧不完整", []string{"data: {半截的 json"}, []string{stop}, nil, nil},
		{"跳过坏帧", []string{openAIChunk("not json at all"), openAITextChunk("真正的正文", `"stop"`)},
			[]string{"真正的正文"}, nil, []Note{NoteSkippedChunk}},
		{"思维链", []string{
			openAIChunk(`{"id":"c1","model":"deepseek","choices":[{"index":0,"delta":{"reasoning_content":"想一下"},"finish_reason":null}]}`),
			openAIChunk(`{"choices":[{"index":0,"delta":{"reasoning":"再想"},"finish_reason":null}]}`),
			openAITextChunk("答案", `"stop"`)}, []string{"答案"}, []string{"想一下", "再想"}, []Note{NoteDroppedReasoning}},
		{"错误终态", []string{openAITextChunk("开始", "null"), openAIChunk(`{"error":{"type":"server_error","message":"上游炸了"}}`),
			openAITextChunk("迟到", "null"), openAIChunk("[DONE]")}, []string{"开始", "event: error", "上游炸了"}, []string{stop, "迟到"}, nil},
		{"尾部仅用量", []string{openAITextChunk("x", `"stop"`), openAIChunk(`{"id":"c1","model":"m","choices":[],"usage":{"prompt_tokens":5,"completion_tokens":1,"total_tokens":6}}`)},
			[]string{`"input_tokens":5`}, nil, nil},
		{"过滤与空参数", []string{openAIChunk(`{"id":"c1","model":"m","choices":[{"index":0,"delta":{"tool_calls":[` +
			`{"index":0,"id":"call_1","function":{"name":"f"}}]},"finish_reason":"content_filter"}]}`)},
			[]string{`"stop_reason":"refusal"`, `"partial_json":"{}"`}, nil, []Note{NoteContentFiltered}},
		{"工具缺 ID", []string{openAIChunk(`{"id":"c1","model":"m","choices":[{"index":0,"delta":{"tool_calls":[` +
			`{"function":{"name":"f","arguments":"{}"}}]},"finish_reason":"tool_calls"}]}`)},
			[]string{`"id":"toolu_bridge_0"`, `"stop_reason":"tool_use"`}, nil, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			checkStream(t, NewOpenAIToAnthropicStream(), tc)
		})
	}
	for _, tail := range []string{"data: [DONE]", openAIChunk("[DONE]") + openAITextChunk("迟到", "null")} {
		out := feed(t, NewOpenAIToAnthropicStream(), openAITextChunk("x", `"stop"`), tail)
		if strings.Count(out, stop) != 1 || strings.Contains(out, "迟到") {
			t.Fatalf("收尾不唯一或终态后仍输出: %s", out)
		}
	}
}

func TestAnthropicToOpenAIStreamLifecycle(t *testing.T) {
	for _, tc := range []streamCase{
		{"思考与签名", []string{anthropicStart(),
			anthropicEvent("content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"thinking"}}`),
			anthropicEvent("content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"心里话"}}`),
			anthropicEvent("content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"signature_delta","signature":"sig"}}`),
			anthropicEvent("content_block_start", `{"type":"content_block_start","index":1,"content_block":{"type":"text"}}`),
			anthropicTextDelta(1, "答案"), anthropicStop()}, []string{"答案"}, []string{"心里话", "sig"}, []Note{NoteDroppedThinking}},
		{"心跳与未知事件", []string{anthropicStart(), anthropicEvent("ping", `{"type":"ping"}`),
			anthropicEvent("something_new", `{"type":"something_new","data":"x"}`),
			anthropicEvent("content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"weird_delta"}}`), anthropicStop()},
			[]string{"[DONE]"}, []string{"something_new", "weird_delta"}, []Note{NoteDroppedUnknownEvent}},
		{"错误终态", []string{anthropicStart(), anthropicEvent("error", `{"type":"error","error":{"type":"overloaded_error","message":"忙"}}`),
			anthropicTextDelta(0, "迟到"), anthropicStop()}, []string{`{"error":`, "忙"}, []string{"[DONE]", "迟到"}, nil},
		{"错误缺载荷", []string{anthropicEvent("error", "{}")}, []string{`{"error":null}`}, []string{"[DONE]"}, nil},
		{"无 stop", []string{anthropicStart(), anthropicTextDelta(0, "半截")}, []string{"[DONE]", `"finish_reason":"stop"`}, nil, nil},
		{"尾帧无换行", []string{strings.TrimSuffix(anthropicTextDelta(0, "尾"), "\n\n")}, []string{`"content":"尾"`}, nil, nil},
		{"事件名兜底", []string{anthropicEvent("message_start", `{"message":{"id":"msg_1","model":"claude"}}`),
			anthropicEvent("content_block_delta", `{"index":0,"delta":{"type":"text_delta","text":"按名字认的"}}`)}, []string{"按名字认的"}, nil, nil},
		{"坏载荷", []string{anthropicEvent("message_start", "not json"), anthropicStart(), anthropicStop()}, []string{"[DONE]"}, nil, []Note{NoteSkippedChunk}},
		{"坏尾载荷", []string{"event: message_start\ndata: not json"}, []string{"[DONE]"}, nil, []Note{NoteSkippedChunk}},
		{"非整数索引", []string{anthropicEvent("content_block_start", `{"index":"x"}`)}, []string{"[DONE]"}, nil, []Note{NoteSkippedChunk}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			checkStream(t, NewAnthropicToOpenAIStream(), tc)
		})
	}
}

func TestOpenAIToAnthropicStreamText(t *testing.T) {
	s := NewOpenAIToAnthropicStream()
	out := feed(t, s,
		openAIChunk(`{"id":"chatcmpl-1","model":"gpt-4o","choices":[{"index":0,"delta":{"role":"assistant","content":""},"finish_reason":null}]}`),
		openAIChunk(`{"id":"chatcmpl-1","model":"gpt-4o","choices":[{"index":0,"delta":{"content":"你"},"finish_reason":null}]}`),
		openAIChunk(`{"choices":[{"index":0,"delta":{"content":"好"},"finish_reason":null}]}`),
		openAIChunk(`{"choices":[{"index":0,"delta":{},"finish_reason":"stop"}],"usage":{"prompt_tokens":10,"completion_tokens":2,"total_tokens":12,"prompt_tokens_details":{"cached_tokens":4}}}`),
		openAIChunk("[DONE]"),
	)

	names := eventNames(t, out)
	want := []string{"message_start", "content_block_start", "content_block_delta", "content_block_delta", "content_block_stop", "message_delta", "message_stop"}
	if !slices.Equal(names, want) {
		t.Fatalf("事件序列不对:\n%v", names)
	}

	payloadsOut := payloads(t, out)
	if payloadsOut[0]["message"].(map[string]any)["id"] != "msg_1" {
		t.Fatalf("message_start 的 id 不对: %v", payloadsOut[0])
	}
	if payloadsOut[1]["content_block"].(map[string]any)["type"] != "text" {
		t.Fatalf("应当开一个文本块: %v", payloadsOut[1])
	}
	if payloadsOut[2]["delta"].(map[string]any)["text"] != "你" {
		t.Fatalf("文本增量不对: %v", payloadsOut[2])
	}
	if payloadsOut[5]["delta"].(map[string]any)["stop_reason"] != "end_turn" {
		t.Fatalf("stop_reason 不对: %v", payloadsOut[5])
	}
	// 用量必须在 message_delta 里给全：llmio 记 Anthropic 用量时只认这一条
	usage := payloadsOut[5]["usage"].(map[string]any)
	if usage["input_tokens"] != float64(6) || usage["output_tokens"] != float64(2) || usage["cache_read_input_tokens"] != float64(4) {
		t.Fatalf("用量没补进收尾事件: %v", usage)
	}
	requireExactNotes(t, s.Notes())
}

func TestOpenAIToAnthropicStreamToolCalls(t *testing.T) {
	// 两路参数交错到达时，Anthropic 的块一旦关闭就不能重开。当前块未完成前，
	// 另一路的参数必须单独缓存，否则两路会搅成一段坏 JSON。
	s := NewOpenAIToAnthropicStream()
	out := feed(t, s,
		openAITextChunk("我查两个", `null`),
		openAIToolDelta(`{"index":0,"id":"call_1","type":"function","function":{"name":"get_weather","arguments":"{\"city\":"}}`),
		openAIToolDelta(`{"index":1,"id":"call_2","type":"function","function":{"name":"get_time","arguments":"{\"tz\":\"UTC\"}"}}`),
		openAIToolDelta(`{"index":0,"function":{"arguments":"\"bj\"}"}}`),
		openAIChunk("[DONE]"),
	)

	requireStreamContains(t, out, "工具调用没转成 tool_use 块", `"type":"tool_use"`, `"type":"input_json_delta"`)
	calls := toolUseBlocks(t, out)
	if len(calls) != 2 {
		t.Fatalf("应当有两路工具调用: %v", calls)
	}
	if calls[0]["id"] != "call_1" || calls[0]["name"] != "get_weather" {
		t.Fatalf("第一路不对: %v", calls[0])
	}
	// 交错的两片必须回到各自的通道里
	if got, _ := inputJSONDeltas(t, out); got != `{"city":"bj"}{"tz":"UTC"}` {
		t.Fatalf("参数片段串了通道: %q", got)
	}
	// [DONE] 前没有 finish_reason，见过工具调用就该按 tool_use 收尾
	requireStreamContains(t, out, "[DONE] 时应当按工具调用收尾", `"stop_reason":"tool_use"`)
}

func TestOpenAIToAnthropicStreamHalfChunkOnEOF(t *testing.T) {
	// 上游在事件中间断掉：decoder 手里那半条要在 Close 里被认出来，不能整段吞掉
	s := NewOpenAIToAnthropicStream()
	got, err := s.Write([]byte(`data: {"id":"c1","model":"m","choices":[{"index":0,"delta":{"content":"半"}}]}`))
	if err != nil {
		t.Fatalf("Write 失败: %v", err)
	}
	if len(got) > 0 {
		t.Fatalf("还没成事件就不该吐东西: %s", got)
	}
	tail, err := s.Close()
	if err != nil {
		t.Fatalf("Close 失败: %v", err)
	}
	requireStreamContains(t, string(tail), "Close 应当认出手里那半条", `"text":"半"`)
}

func TestOpenAIToAnthropicStreamUsageClamp(t *testing.T) {
	out := feed(t, NewOpenAIToAnthropicStream(),
		openAIChunk(`{"choices":[],"usage":{"prompt_tokens":2,"completion_tokens":1,"prompt_tokens_details":{"cached_tokens":5}}}`),
	)
	chunks := payloads(t, out)
	if len(chunks) < 2 || chunks[len(chunks)-2]["type"] != "message_delta" {
		t.Fatalf("缺少收尾的 message_delta: %s", out)
	}
	usage, _ := chunks[len(chunks)-2]["usage"].(map[string]any)
	if usage["input_tokens"] != float64(0) || usage["output_tokens"] != float64(1) || usage["cache_read_input_tokens"] != float64(5) {
		t.Fatalf("命中数超过输入时只应将未缓存输入归零: %v", usage)
	}
}

func TestOpenAIToAnthropicStreamTextThenToolCalls(t *testing.T) {
	// 文本块开着的时候来工具调用：得先把文本块关上，块下标才不会重叠
	s := NewOpenAIToAnthropicStream()
	out := feed(t, s,
		openAITextChunk("先说一句", `null`),
		openAIChunk(`{"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"call_1","function":{"name":"f","arguments":"{}"}}]},"finish_reason":"tool_calls"}]}`),
	)
	requireTwoBlockSequence(t, out)
	// 块下标必须递增：0 文本、1 工具
	payloadsOut := payloads(t, out)
	if payloadsOut[4]["index"] != float64(1) {
		t.Fatalf("工具块的下标应当是 1: %v", payloadsOut[4])
	}
}

// toolUseBlocks 取出输出里所有 content_block_start 的 tool_use 块。
func toolUseBlocks(t *testing.T, raw string) []map[string]any {
	t.Helper()
	var out []map[string]any
	for _, payload := range payloads(t, raw) {
		if payload["type"] != "content_block_start" {
			continue
		}
		block, ok := payload["content_block"].(map[string]any)
		if ok && block["type"] == "tool_use" {
			out = append(out, block)
		}
	}
	return out
}

// ---------------------------------------------------------------------------
// Anthropic → OpenAI
// ---------------------------------------------------------------------------

func TestAnthropicToOpenAIStreamText(t *testing.T) {
	s := NewAnthropicToOpenAIStream()
	// 故意把一条事件劈成两半喂进去
	start := anthropicEvent("message_start", `{"type":"message_start","message":{"id":"msg_1","model":"claude","usage":{"input_tokens":6,"output_tokens":1,"cache_read_input_tokens":4}}}`)
	out := feed(t, s, start[:90], start[90:],
		anthropicEvent("content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`),
		anthropicTextDelta(0, "你"),
		anthropicTextDelta(0, "好"),
		anthropicEvent("content_block_stop", `{"type":"content_block_stop","index":0}`),
		anthropicEvent("message_delta", `{"type":"message_delta","delta":{"stop_reason":"end_turn","stop_sequence":null},"usage":{"output_tokens":2}}`),
		anthropicStop(),
	)

	chunks := payloads(t, out)
	if chunks[0]["object"] != "chat.completion.chunk" {
		t.Fatalf("第一条 chunk 不对: %v", chunks[0])
	}
	if choice(t, chunks[0])["delta"].(map[string]any)["role"] != "assistant" {
		t.Fatalf("第一条 chunk 应当带 role: %v", chunks[0])
	}
	if choice(t, chunks[1])["delta"].(map[string]any)["content"] != "你" {
		t.Fatalf("文本增量不对: %v", chunks[1])
	}
	last := chunks[len(chunks)-1]
	lastChoice := choice(t, last)
	if lastChoice["finish_reason"] != "stop" {
		t.Fatalf("收尾 chunk 的 finish_reason 不对: %v", lastChoice)
	}
	// 用量进收尾 chunk：llmio 的 OpenAI 用量统计只从这一条里取
	usage := last["usage"].(map[string]any)
	if usage["prompt_tokens"] != float64(10) || usage["completion_tokens"] != float64(2) {
		t.Fatalf("用量没进收尾 chunk: %v", usage)
	}
	if !strings.HasSuffix(out, "data: [DONE]\n\n") {
		t.Fatalf("结尾必须是 [DONE]: %q", out)
	}
	requireExactNotes(t, s.Notes())
}

func TestAnthropicToOpenAIStreamToolUse(t *testing.T) {
	s := NewAnthropicToOpenAIStream()
	out := feed(t, s,
		anthropicEvent("message_start", `{"type":"message_start","message":{"id":"msg_1","model":"claude","usage":{"input_tokens":6,"output_tokens":1}}}`),
		anthropicEvent("content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"tool_use","id":"toolu_1","name":"get_weather"}}`),
		anthropicEvent("content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":"{\"city\":"}}`),
		anthropicEvent("content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":"\"bj\"}"}}`),
		anthropicEvent("content_block_stop", `{"type":"content_block_stop","index":0}`),
		anthropicEvent("message_delta", `{"type":"message_delta","delta":{"stop_reason":"tool_use"},"usage":{"output_tokens":2}}`),
	)

	chunks := payloads(t, out)
	for i, want := range []string{
		`{"tool_calls":[{"id":"toolu_1","type":"function","index":0,"function":{"name":"get_weather"}}]}`,
		`{"tool_calls":[{"index":0,"function":{"arguments":"{\"city\":"}}]}`,
		`{"tool_calls":[{"index":0,"function":{"arguments":"\"bj\"}"}}]}`,
	} {
		requireJSON(t, choice(t, chunks[i+1])["delta"], want)
	}
	if choice(t, chunks[len(chunks)-1])["finish_reason"] != "tool_calls" {
		t.Fatalf("工具收尾: %s", out)
	}
}

func TestAnthropicToOpenAIStreamTwoTools(t *testing.T) {
	// 两路工具、中间夹一个文本块：内容块下标是 0/1/2，而 OpenAI 的 tool_calls 下标必须
	// 从 0 起连续编号。直接把内容块下标当 tool_calls 下标用，客户端会把两路工具当成
	// 一路的第 0 与第 2 个，第二路的参数就落进空档里丢了
	s := NewAnthropicToOpenAIStream()
	out := feed(t, s,
		anthropicStart(),
		anthropicEvent("content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"tool_use","id":"toolu_a","name":"f"}}`),
		anthropicEvent("content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":"{\"a\":1}"}}`),
		anthropicEvent("content_block_stop", `{"type":"content_block_stop","index":0}`),
		anthropicEvent("content_block_start", `{"type":"content_block_start","index":1,"content_block":{"type":"text"}}`),
		anthropicTextDelta(1, "中间"),
		anthropicEvent("content_block_start", `{"type":"content_block_start","index":2,"content_block":{"type":"tool_use","id":"toolu_b","name":"g"}}`),
		anthropicEvent("content_block_delta", `{"type":"content_block_delta","index":2,"delta":{"type":"input_json_delta","partial_json":"{\"b\":2}"}}`),
		anthropicEvent("message_delta", `{"type":"message_delta","delta":{"stop_reason":"tool_use"},"usage":{"output_tokens":3}}`),
	)

	chunks := payloads(t, out)
	for i, want := range []string{
		`{"tool_calls":[{"index":0,"id":"toolu_a","type":"function","function":{"name":"f"}}]}`,
		`{"tool_calls":[{"index":0,"function":{"arguments":"{\"a\":1}"}}]}`,
		`{"content":"中间"}`,
		`{"tool_calls":[{"index":1,"id":"toolu_b","type":"function","function":{"name":"g"}}]}`,
		`{"tool_calls":[{"index":1,"function":{"arguments":"{\"b\":2}"}}]}`,
	} {
		requireJSON(t, choice(t, chunks[i+1])["delta"], want)
	}
	if len(chunks) != 7 {
		t.Fatalf("期望两组工具片段和一段正文: %s", out)
	}
}

var errStub = errors.New("stub stream failed")

type stubStream struct {
	writeErr error
	closeErr error
	notes    []Note
}

func (s *stubStream) Write([]byte) ([]byte, error) { return nil, s.writeErr }
func (s *stubStream) Close() ([]byte, error)       { return nil, s.closeErr }
func (s *stubStream) Notes() []Note                { return s.notes }

func TestAnthropicToOpenAIStreamWithoutMessageStart(t *testing.T) {
	// 没有 message_start 就直接来增量：也得先把带 role 的第一条 chunk 补上
	s := NewAnthropicToOpenAIStream()
	out := feed(t, s,
		anthropicTextDelta(0, "迟到"),
	)
	chunks := payloads(t, out)
	if choice(t, chunks[0])["delta"].(map[string]any)["role"] != "assistant" {
		t.Fatalf("应当补发带 role 的第一条: %v", chunks[0])
	}
	// 没有 id 时兜底
	if chunks[0]["id"] != "chatcmpl-bridge" {
		t.Fatalf("缺 id 的兜底不对: %v", chunks[0]["id"])
	}
}

type finalReader struct {
	data  []byte
	err   error
	sizes []int
}

func (r *finalReader) Read(p []byte) (int, error) {
	r.sizes = append(r.sizes, len(p))
	n := copy(p, r.data)
	r.data = r.data[n:]
	if len(r.data) == 0 {
		return n, r.err
	}
	return n, nil
}

// TestBridgedBodyUpstreamBufferAligned：BridgedBody 给上游的读缓冲必须与转发侧的
// 32 KiB 对齐，小于它时一个转发窗口需要多次 Read 轮转。
func TestBridgedBodyUpstreamBufferAligned(t *testing.T) {
	var upstream bytes.Buffer
	for i := 0; i < 200; i++ {
		upstream.WriteString(openAITextChunk("你好世界，这是一段用于填满读缓冲的较长正文", `null`))
	}
	upstream.WriteString(openAIChunk("[DONE]"))

	src := &finalReader{data: upstream.Bytes(), err: io.EOF}
	body := NewBridgedBody(io.NopCloser(src), NewOpenAIToAnthropicStream())
	if _, err := io.ReadAll(body); err != nil {
		t.Fatalf("读取失败: %v", err)
	}

	for _, size := range src.sizes {
		if size != bridgedBodyBufSize {
			t.Fatalf("上游 Read 缓冲应为 %d 字节，实得 %d（首次与后续分配: %v）", bridgedBodyBufSize, size, src.sizes)
		}
	}
}

func TestBridgedBody(t *testing.T) {
	const stop = `"type":"message_stop"`
	const start = `"type":"message_start"`
	data := []byte(openAITextChunk("你好", `"stop"`))
	for _, tc := range []struct {
		name   string
		src    io.Reader
		stream Streamer
		err    error
		want   []string
		stops  int
		notes  []Note
	}{
		{"跨片", &chunkedReader{data: []byte(string(data) + openAIChunk("[DONE]")), step: 7},
			NewOpenAIToAnthropicStream(), nil, []string{start, `"text":"你好"`}, 1, nil},
		{"EOF 补尾一次", &chunkedReader{data: []byte(openAITextChunk("x", `"stop"`)), step: 4096},
			NewOpenAIToAnthropicStream(), nil, []string{start, `"text":"x"`}, 1, nil},
		{"同读 EOF 不覆盖前缀", &finalReader{data: data, err: io.EOF}, NewOpenAIToAnthropicStream(), nil, []string{start, "你好"}, 1, nil},
		{"读取失败", &finalReader{err: io.ErrUnexpectedEOF}, NewOpenAIToAnthropicStream(), io.ErrUnexpectedEOF, nil, 0, nil},
		{"数据与读取错误同到", &finalReader{data: data, err: io.ErrUnexpectedEOF}, NewOpenAIToAnthropicStream(), io.ErrUnexpectedEOF, []string{"你好"}, 0, nil},
		{"翻译失败", strings.NewReader("data: x\n\n"), &stubStream{writeErr: errStub}, errStub, nil, 0, nil},
		{"翻译失败优先于读错", &finalReader{data: data, err: io.ErrUnexpectedEOF}, &stubStream{writeErr: errStub}, errStub, nil, 0, nil},
		{"收尾失败", strings.NewReader(""), &stubStream{closeErr: errStub}, errStub, nil, 0, nil},
		{"空流", strings.NewReader(""), &stubStream{}, nil, nil, 0, nil},
		{"Notes", strings.NewReader(""), &stubStream{notes: []Note{NoteSkippedChunk}}, nil, nil, 0, []Note{NoteSkippedChunk}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := NewBridgedBody(io.NopCloser(tc.src), tc.stream)
			raw, err := io.ReadAll(body)
			if err != tc.err || strings.Count(string(raw), stop) != tc.stops || tc.want == nil && len(raw) != 0 {
				t.Fatalf("输出 %q，错误 %v，期望 %d 个停止事件，错误 %v", raw, err, tc.stops, tc.err)
			}
			requireStreamContains(t, string(raw), tc.name, tc.want...)
			requireExactNotes(t, body.Notes(), tc.notes...)
			if err := body.Close(); err != nil {
				t.Fatal(err)
			}
		})
	}
}

// chunkedReader 每次只给 step 个字节，模拟上游的分片。
type chunkedReader struct {
	data []byte
	step int
}

func (r *chunkedReader) Read(p []byte) (int, error) {
	if len(r.data) == 0 {
		return 0, io.EOF
	}
	n := min(r.step, len(p), len(r.data))
	copy(p, r.data[:n])
	r.data = r.data[n:]
	return n, nil
}

func BenchmarkOpenAIToAnthropicStream(b *testing.B) {
	chunk := []byte("data: {\"id\":\"x\",\"model\":\"gpt-4o\",\"choices\":[{\"delta\":{\"content\":\"hello\"},\"finish_reason\":null}],\"usage\":null}\n\n")
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		s := NewOpenAIToAnthropicStream("model-id")
		for j := 0; j < 100; j++ {
			s.Write(chunk)
		}
		s.Close()
	}
}

// ---------------------------------------------------------------------------
// OpenAI → Anthropic：工具参数边收边发
// ---------------------------------------------------------------------------

func inputJSONDeltas(t *testing.T, raw string) (string, map[int]string) {
	t.Helper()
	var all strings.Builder
	perBlock := make(map[int]string)
	for _, p := range payloads(t, raw) {
		delta, _ := p["delta"].(map[string]any)
		if delta["type"] != "input_json_delta" {
			continue
		}
		index, hasIndex := p["index"].(float64)
		part, hasPart := delta["partial_json"].(string)
		if p["type"] != "content_block_delta" || !hasIndex || index != float64(int(index)) || !hasPart {
			t.Fatalf("工具参数增量形状不对: %v", p)
		}
		all.WriteString(part)
		perBlock[int(index)] += part
	}
	return all.String(), perBlock
}

// 顺序到达的参数片段必须在 [DONE] 之前就逐片发出：Claude Code 写大文件时参数流
// 能持续几十秒，攒到收尾再发客户端看到的就是一条卡住的流。
func TestOpenAIToAnthropicStreamToolArgsStreamedBeforeDone(t *testing.T) {
	s := NewOpenAIToAnthropicStream()
	var seen strings.Builder
	frag := func(chunk string) {
		t.Helper()
		got, err := s.Write([]byte(chunk))
		if err != nil {
			t.Fatal(err)
		}
		seen.Write(got)
	}
	frag(openAIToolDelta(`{"index":0,"id":"call_1","type":"function","function":{"name":"write_file","arguments":""}}`))
	for i := 0; i < 20; i++ {
		frag(openAIToolDelta(`{"index":0,"function":{"arguments":"\"line` + strconv.Itoa(i) + `\n"}}`))
	}
	// 还没收尾，20 片参数应当都已经到了客户端
	got, _ := inputJSONDeltas(t, seen.String())
	if got == "" {
		t.Fatalf("收尾前一片参数都没发: %s", seen.String())
	}
	if !strings.Contains(seen.String(), `"line19\n"`) {
		t.Fatalf("第 20 片参数应已发出（未收尾）: %q", got)
	}
	tailBytes, _ := s.Close()
	tail := string(tailBytes)
	requireStreamContains(t, tail, "收尾事件没发全", `"stop_reason":"tool_use"`, `"type":"message_stop"`)
}

// 交错到达：第一路参数没成完时第二路插进来，第二路攒着；第一路成完后第二路再开块。
// 两路参数各归各，块只开关一次。
func TestOpenAIToAnthropicStreamInterleavedToolArgsKeepChannels(t *testing.T) {
	s := NewOpenAIToAnthropicStream()
	out := feed(t, s,
		openAIToolDelta(`{"index":0,"id":"call_a","function":{"name":"a","arguments":"{\"x\":"}}`),
		openAIToolDelta(`{"index":1,"id":"call_b","function":{"name":"b","arguments":"{\"y\":1}"}}`),
		openAIToolDelta(`{"index":0,"function":{"arguments":"1}"}}`),
		openAIToolDelta(`{"index":1,"function":{"arguments":""}}`),
		openAIChunk("[DONE]"),
	)
	_, perBlock := inputJSONDeltas(t, out)
	if len(perBlock) != 2 || perBlock[0] != `{"x":1}` || perBlock[1] != `{"y":1}` {
		t.Fatalf("两路参数应各自完整: %v", perBlock)
	}
	calls := toolUseBlocks(t, out)
	if len(calls) != 2 || calls[0]["name"] != "a" || calls[1]["name"] != "b" {
		t.Fatalf("工具块顺序或名字不对: %v", calls)
	}
	names := eventNames(t, out)
	if strings.Count(strings.Join(names, ","), "content_block_stop") != 2 {
		t.Fatalf("每个工具块只应关一次: %v", names)
	}
}

// 工具参数没成完时来了正文：正文不能插队（块关了不能重开），攒到工具块关掉后
// 作为独立文本块发出，顺序不乱。
func TestOpenAIToAnthropicStreamTextDuringToolCallIsDeferred(t *testing.T) {
	for _, end := range []string{openAIChunk("[DONE]"), "", openAITextChunk("再来", "null"), openAIToolDelta(`{"index":1,"function":{"arguments":"{}"}}`)} {
		s := NewOpenAIToAnthropicStream()
		prefix, err := s.Write([]byte(openAIToolDelta(`{"index":0,"function":{"arguments":"{"}}`) + openAITextChunk("延后", "null")))
		if err != nil || strings.Contains(string(prefix), "延后") {
			t.Fatalf("工具参数未完成时不应发正文: %s %v", prefix, err)
		}
		out := string(prefix)
		out += feed(t, s, openAIToolDelta(`{"index":0,"function":{"arguments":"}"}}`), end)
		if strings.Contains(end, "再来") && strings.Index(out, "再来") <= strings.Index(out, "延后") {
			t.Fatalf("正文顺序错误: %s", out)
		}
		if !strings.Contains(out, "content_block_stop") {
			t.Fatalf("未关闭工具: %s", out)
		}
		if strings.Count(out, "延后") != 1 || strings.Index(out, "延后") < strings.Index(out, "content_block_stop") {
			t.Errorf("工具块关闭后应补发一次正文: %s", out)
		}
	}
	s := NewOpenAIToAnthropicStream()
	out := feed(t, s,
		openAIToolDelta(`{"index":0,"id":"call_a","function":{"name":"a","arguments":"{\"p\":1}"}}`),
		openAIChunk(`{"choices":[{"index":0,"delta":{"content":"结果如下"},"finish_reason":null}]}`),
		openAIChunk("[DONE]"),
	)
	var text strings.Builder
	for _, p := range payloads(t, out) {
		if p["type"] == "content_block_delta" {
			d, _ := p["delta"].(map[string]any)
			if d["type"] == "text_delta" {
				text.WriteString(d["text"].(string))
			}
		}
	}
	if text.String() != "结果如下" {
		t.Fatalf("正文丢了或重复: %q", text.String())
	}
	requireTwoBlockSequence(t, out)
}

// 头片不带参数的工具后面紧跟另一个工具：第一路算没成完，第二路攒着；收尾时第一路
// 补 {}、第二路整块发出。
func TestOpenAIToAnthropicStreamEmptyArgsThenAnotherTool(t *testing.T) {
	s := NewOpenAIToAnthropicStream()
	out := feed(t, s,
		openAIToolDelta(`{"index":0,"id":"call_a","function":{"name":"a","arguments":""}}`),
		openAIToolDelta(`{"index":1,"id":"call_b","function":{"name":"b","arguments":"{\"q\":2}"}}`),
		openAIChunk("[DONE]"),
	)
	requireStreamContains(t, out, "第一路空参数应补 {}", `"partial_json":"{}"`)
	requireStreamContains(t, out, "第二路攒下的参数应整块发出", `"partial_json":"{\"q\":2}"`)
	calls := toolUseBlocks(t, out)
	if len(calls) != 2 || calls[0]["name"] != "a" || calls[1]["name"] != "b" {
		t.Fatalf("两路工具都应发出: %v", calls)
	}
}

// One upstream read can contain good data followed by an error, including
// a partial last event at EOF. Preserve only the completed prefix; never
// synthesize a success trailer after rejection.
func TestStrictBridgeStreamBoundary(t *testing.T) {
	for _, tc := range []struct {
		client, upstream  Protocol
		delta, stop, done string
	}{
		{ProtocolOpenAI, ProtocolAnthropic, `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"accepted"}}`, `{"type":"message_stop"}`, "[DONE]"},
		{ProtocolAnthropic, ProtocolOpenAI, `{"choices":[{"index":0,"delta":{"content":"accepted"}}]}`, "[DONE]", "message_stop"},
	} {
		t.Run(string(tc.client), func(t *testing.T) {
			tr, _ := NewTranslator(tc.client, tc.upstream)
			tr.StrictResponses = true
			tr.CheckResponse = func(root gjson.Result, name string) bool {
				return !root.Get("reject").Exists()
			}
			s := tr.Stream()
			if _, err := s.Write([]byte("data: invalid\n\n")); !errors.Is(err, ErrInvalidResponse) {
				t.Fatal(err)
			}
			if tail, err := s.Close(); len(tail) != 0 || !errors.Is(err, ErrInvalidResponse) {
				t.Errorf("拒绝后不能补成功尾帧: %s %v", tail, err)
			}
			for _, end := range []struct {
				name, tail string
				success    bool
			}{
				{"normal", "data: " + tc.stop + "\n\n", true},
				{"callback", openAIChunk(`{"reject":"withheld"}`), false},
				{"invalid UTF-8", openAIChunk("{\"id\":\"withheld\xff\"}"), false},
				{"type error", openAIChunk(`{"type":"error","detail":"withheld"}`), false},
				{"duplicate key", openAIChunk(`{"status":"failed","status":"ok"}`), false},
				{"truncated", `data: {"error":{"message":"withheld`, false},
				{"error", "data: {\"error\":{\"message\":\"withheld\"}}\n\n", false},
				{"malformed", "data: {\"withheld\":\n\n", false},
				{"failed", "data: {\"status\":\"failed\",\"detail\":\"withheld\"}\n\n", false},
			} {
				body := NewBridgedBody(io.NopCloser(strings.NewReader("data: "+tc.delta+"\n\n"+end.tail)), tr.Stream())
				got, err := io.ReadAll(body)
				body.Close()
				if end.success && err != nil || !end.success && !errors.Is(err, ErrInvalidResponse) ||
					bytes.Count(got, []byte("accepted")) != 1 || bytes.Contains(got, []byte("withheld")) || bytes.Contains(got, []byte(tc.done)) != end.success {
					t.Errorf("%s: unexpected stream boundary, err=%v", end.name, err)
				}
			}
		})
	}
}

func TestStrictStreamEventName(t *testing.T) {
	for _, tc := range []struct {
		client, upstream Protocol
		name             string
	}{
		{ProtocolOpenAI, ProtocolAnthropic, "ping"},
		{ProtocolAnthropic, ProtocolOpenAI, ""},
	} {
		tr, _ := NewTranslator(tc.client, tc.upstream)
		tr.StrictResponses = true
		called := false
		tr.CheckResponse = func(root gjson.Result, name string) bool {
			called = true
			return name == tc.name && root.Get("extra").Str == "raw"
		}
		s := tr.Stream()
		if _, err := s.Write([]byte(anthropicEvent("ping", `{"extra":"raw"}`))); err != nil || !called {
			t.Fatalf("%s 原帧校验: %v", tc.upstream, err)
		}
	}
	tr, _ := NewTranslator(ProtocolOpenAI, ProtocolAnthropic)
	tr.StrictResponses = true
	for _, ev := range []string{anthropicEvent("error", "{}"), anthropicEvent("message_delta", `{"usage":{"output_tokens":"x"}}`)} {
		if out, err := tr.Stream().Write([]byte(ev)); err != ErrInvalidResponse || len(out) != 0 {
			t.Errorf("%q: %s %v", ev, out, err)
		}
	}
}

func TestAnthropicToOpenAIStreamUsagePatch(t *testing.T) {
	s := NewAnthropicToOpenAIStream()
	out := feed(t, s,
		anthropicEvent("message_start", `{"message":{"usage":{"input_tokens":9,"cache_read_input_tokens":3,"cache_creation_input_tokens":2}}}`),
		anthropicEvent("message_delta", `{"usage":{"input_tokens":0,"output_tokens":6}}`),
		anthropicEvent("message_delta", `{"delta":{"stop_reason":"end_turn"},"usage":{"cache_creation_input_tokens":4,"cache_read_input_tokens":null}}`),
		anthropicStop(), anthropicTextDelta(0, "迟到"))
	chunks := payloads(t, out)
	if len(chunks) != 2 || strings.Count(out, "[DONE]") != 1 {
		t.Fatalf("收尾后仍有输出: %s", out)
	}
	requireJSON(t, chunks[1]["usage"], `{"prompt_tokens":7,"completion_tokens":6,"total_tokens":13,"prompt_tokens_details":{"cached_tokens":3}}`)
}

package bridge

import (
	"encoding/json"
	"io"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/tidwall/gjson"
)

// 流式（SSE）互转。
//
// 两个方向都是有状态机：一条 SSE 事件流被逐块喂进来，吐出去的是**另一种协议的事件**。
// 与响应侧同理，这里也没有拒绝的余地——第一个字节发出去之后就没有回头路，只能把能翻的
// 翻过去、翻不动的记 Note。
//
// 两处最容易写错的地方，都在下面用注释标了：
//   - 收尾事件**必须发**：上游在 `[DONE]` 前不给 finish_reason 是常事（纯工具调用流），
//     少了 message_delta 客户端会一直等下去
//   - 工具调用的参数片段要边收边发，但只在当前块能让位时才换块：OpenAI 允许 tool_call
//     的片段交错（各自一条通道），而 Anthropic 的内容块一旦 stop 就不能重开，当前这路
//     参数还没成完就换块会把它的后半截扔掉。上游按顺序发（常态）时逐片转发
//
// ---------------------------------------------------------------------------
// 为什么这里不是"解析成 struct 再 json.Marshal"
//
// 流式互转是整个进程里**唯一与 token 数成正比的**路径：每个 delta 都要走一遍
// "解码上游 JSON → 编码客户端 JSON"。旧实现用 json.Unmarshal + json.Marshal，
// 单条 delta 实测 2.4µs + 13 次分配（解码反射 + 整棵 map/slice/string 物化）加
// 0.39µs + 3 次分配（编码），一条 4000 chunk 的流因此是 ~87k 次分配、11MB。
//
// 现在两端都换成"按需取值"：
//   - 解码用 gjson 只取要用的字段（choices.0.delta.content 之类），单条 ~0.3µs、
//     1 次小分配；sidecar 事件（Anthropic 的 message_start 等）才退回 struct，
//     因为它们一条流只出现一两次，不是热点。
//   - 编码直接把**上游给的 JSON 字面量**搬进输出（`"text":` 后面接 `"..."`），
//     不再解转义再重转义——上游保证那是合法 JSON 字符串。只有工具调用参数需要累加，
//     才用 appendJSONString 按 encoding/json 的规则重新编码。
//   - buf 在 Streamer 上复用，Write/Close 返回的是 buf 的别名；下游约定在下次
//     Write/Close 之前消费完（BridgedBody 会拷贝出去）。
//
// 输出与旧实现的字节**逐字节一致**，因此测试与下游都看不出区别。快照见
// bridge/zz_golden_test.go 删除前的 /tmp/llmio-bridge-golden。

// Streamer 把上游的 SSE 字节流翻译成客户端协议。
//
// Write 吃一段（可能是半截的）上游字节，返回此刻应当发给客户端的字节，允许返回空。
// Close 在上游流结束时调用，负责把收尾事件补上。
//
// **返回的字节只在下次 Write/Close 之前有效**：它是 Streamer 内部缓冲的别名，
// 不会被后续调用保留。调用方要在下一次写入前自己拷走（BridgedBody.Read 就是这么做的）。
type Streamer interface {
	Write(p []byte) ([]byte, error)
	Close() ([]byte, error)
	// Notes 返回迄今为止记录的有损改写。流跑完再看。
	Notes() []Note
}

// ---------------------------------------------------------------------------
// SSE 解码与编码
// ---------------------------------------------------------------------------

// sseEvent 一条 SSE 事件：event 名（OpenAI 的流里没有）与 data 内容。
//
// data 是解码器内部字符串缓冲的**子串视图**，只在下一次 Decode 之前有效，但那正是
// 调用方需要的窗口（BridgedBody 会在下一次 Write 前把输出拷走）。
type sseEvent struct {
	name string
	data string
}

// sseDecoder 把任意切分的字节流切成完整事件。
//
// 上游的字节边界与事件边界无关（一个 Read 可能是半个事件，也可能是三个半），所以必须
// 自己攒行。事件以空行结束，未结束的那条留在 carry 里等下一段。
//
// carry 是 strings.Builder 而不是 []byte，是为了让 data 能**零拷贝**地当字符串用：
// gjson.ParseBytes 的实现是 `Parse(string(json))`，对每个 chunk 都把整段字节复制一份
// 字符串（实测 192B/事件）。这里把字节直接攒进 builder，事件用 builder 的子串视图
// 切出来，整条链路不再有那次复制。
//
// 压缩时机也做了讲究：只在**下一次** Decode 开头把未消费的尾巴挪到缓冲头部，
// 绝不在本次 Decode 结尾挪——那会把刚交出去的字符串视图就地覆盖掉。
type sseDecoder struct {
	carry strings.Builder
	// pending 是上一次 Decode 没消费完的尾巴（carry 的子串）。下次 Decode 开头
	// 先把它拷回缓冲头部，再追加新字节。
	pending    string
	hasPending bool

	name string
	data []string
	out  []sseEvent
}

func (d *sseDecoder) Decode(p []byte) []sseEvent {
	d.compact()
	if len(p) > 0 {
		d.carry.Write(p)
	}
	s := d.carry.String()
	d.out = d.out[:0]

	pos := 0
	for {
		idx := strings.IndexByte(s[pos:], '\n')
		if idx < 0 {
			break
		}
		line := s[pos : pos+idx]
		pos += idx + 1
		if n := len(line); n > 0 && line[n-1] == '\r' {
			line = line[:n-1]
		}
		if ev, ok := d.feedLine(line); ok {
			d.out = append(d.out, ev)
		}
	}
	// 记录未消费的尾巴（下次 Decode 开头再挪），**不**现在动缓冲
	d.pending = s[pos:]
	d.hasPending = len(d.pending) > 0
	return d.out
}

// compact 把上次剩下的尾巴挪到缓冲头部，便于后续 append。只在 Decode 开头调用，
// 此刻上一批事件已经被调用方消费完，覆盖它们的字节是安全的。
func (d *sseDecoder) compact() {
	if !d.hasPending {
		if d.carry.Len() > 0 {
			d.carry.Reset()
		}
		return
	}
	pending := d.pending
	d.pending = ""
	d.hasPending = false
	d.carry.Reset()
	d.carry.WriteString(pending)
}

// feedLine 吃一行，返回它凑齐的那条事件（如果有）。
func (d *sseDecoder) feedLine(line string) (sseEvent, bool) {
	switch {
	case len(line) == 0:
		// 空行 = 事件结束。没有 data 的（比如只有注释行的心跳）不算事件
		if len(d.data) == 0 {
			return sseEvent{}, false
		}
		ev := sseEvent{name: d.name, data: joinData(d.data)}
		d.name = ""
		d.data = d.data[:0]
		return ev, true
	case strings.HasPrefix(line, "event:"):
		d.name = strings.TrimSpace(line[len("event:"):])
	case strings.HasPrefix(line, "data:"):
		d.data = append(d.data, dataValue(line))
	}
	return sseEvent{}, false
}

// joinData 把多行 data 拼成一条。单行（绝大多数情况）直接复用该字符串，不分配；
// 多行才拼。
func joinData(lines []string) string {
	if len(lines) == 1 {
		return lines[0]
	}
	n := 0
	for _, b := range lines {
		n += len(b) + 1
	}
	var sb strings.Builder
	sb.Grow(n - 1)
	for i, b := range lines {
		if i > 0 {
			sb.WriteByte('\n')
		}
		sb.WriteString(b)
	}
	return sb.String()
}

// dataValue 取出一行 data 的值。规范只允许去掉一个前导空格，这里多去一个是沿用
// 上游实现的宽松写法。
func dataValue(line string) string {
	s := line[len("data:"):]
	if len(s) > 0 && s[0] == ' ' {
		s = s[1:]
	}
	if len(s) > 0 && s[0] == ' ' {
		s = s[1:]
	}
	return s
}

// Flush 取出手里未结束的那条事件。上游没发结尾空行就断开时用得上。
func (d *sseDecoder) Flush() []sseEvent {
	// 上游断在行中间（carry 里只剩半行，没有换行）时，这半行也是最后一行：
	// 不认它，整条事件就丢了
	if d.hasPending && len(d.pending) > 0 {
		line := d.pending
		d.pending = ""
		d.hasPending = false
		if n := len(line); n > 0 && line[n-1] == '\r' {
			line = line[:n-1]
		}
		if ev, ok := d.feedLine(line); ok {
			return []sseEvent{ev}
		}
	}
	if len(d.data) == 0 {
		return nil
	}
	ev := sseEvent{name: d.name, data: joinData(d.data)}
	d.name = ""
	d.data = d.data[:0]
	return []sseEvent{ev}
}

// encodeSSE 拼一条 SSE 事件。event 名为空时只发 data 行（OpenAI 的形状）。
func encodeSSE(name, data string) string {
	if name == "" {
		return "data: " + data + "\n\n"
	}
	return "event: " + name + "\ndata: " + data + "\n\n"
}

// marshalSSE 编码成 JSON 后再拼成 SSE。所有输入都来自已解析的 JSON，编码不会失败。
func marshalSSE(name string, v any) string {
	body, _ := json.Marshal(v)
	return encodeSSE(name, string(body))
}

// ---------------------------------------------------------------------------
// 手写编码的公共片段
//
// 这些常量把"一条事件里跟输入无关的部分"提前拼好。热路径只做 append，不再走
// json.Marshal 的反射与结果拷贝。字段序与之前 struct 版逐字节一致，见各事件类型的
// 结构体注释（struct 声明序 = JSON key 字母序）。
// ---------------------------------------------------------------------------

const (
	// event: ... \ndata: 的固定前缀，按事件名分别预拼
	evtContentBlockDelta = "event: content_block_delta\ndata: "
	evtContentBlockStart = "event: content_block_start\ndata: "
	evtContentBlockStop  = "event: content_block_stop\ndata: "
	evtMessageStart      = "event: message_start\ndata: "
	evtMessageDelta      = "event: message_delta\ndata: "
	evtMessageStop       = "event: message_stop\ndata: "
	evtError             = "event: error\ndata: "
	sseDoubleNewline     = "\n\n"

	// OpenAI 方向没有 event 名，前缀只有 data:
	evtOpenAIData = "data: "
)

// ---------------------------------------------------------------------------
// OpenAI → Anthropic: 输出侧
// ---------------------------------------------------------------------------

var (
	jsonEmptyArray  = json.RawMessage("[]")
	jsonEmptyObject = json.RawMessage("{}")
)

// openAIStreamChunk 是 OpenAI 流里的一段。
type openAIStreamChunk struct {
	ID      string `json:"id"`
	Model   string `json:"model"`
	Choices []struct {
		Delta struct {
			Content          string           `json:"content"`
			ToolCalls        []OpenAIToolCall `json:"tool_calls"`
			ReasoningContent string           `json:"reasoning_content"`
			Reasoning        string           `json:"reasoning"`
		} `json:"delta"`
		FinishReason string `json:"finish_reason"`
	} `json:"choices"`
	Usage *OpenAIUsage    `json:"usage"`
	Error json.RawMessage `json:"error"`
}

// OpenAIToAnthropicStream 把 OpenAI 的流式响应翻成 Anthropic 的事件流。
type OpenAIToAnthropicStream struct {
	strict bool
	check  func(gjson.Result, string) bool
	dec    sseDecoder
	notes  []Note
	buf    []byte

	started bool
	// 当前打开的内容块。Anthropic 的块按下标顺序开闭、关了不能重开，所以同一时刻
	// 只有一个在开：blockKind 说它是文本块还是工具块，toolOpen 是工具块的通道号。
	blockKind  int
	blockIndex int // 最近一次开出的块下标，-1 起步
	toolOpen   int
	// pendingText 工具块参数还没成完时到达的正文：块关了才能轮到文本块，先攒着
	pendingText []string

	// tailDone 收尾事件（message_delta / message_stop）是否已经发过，只发一次。
	tailDone bool
	// errored 流中间报过错，此后不再补收尾：客户端已经把半截回答当失败处理了。
	errored bool
	// finishReason 上游给的 finish_reason。**不立刻收尾**，原因见 finish 的注释。
	finishReason string

	id    string
	model string

	// 上游的用量通常只在最后一段给（stream_options.include_usage）
	usage *AnthropicUsage

	tools map[int]*bufferedToolCall
	order []int
}

const (
	openBlockNone = iota
	openBlockText
	openBlockTool
)

// bufferedToolCall 一路工具调用的参数攒在这里。
//
// 参数片段**边收边发**（input_json_delta），攒只发生在交错到达时，见 switchTool。
// 攒而不发是旧实现：Claude Code 写大文件时参数流能持续几十秒，客户端看到的是
// 一条卡住的流，然后一次性蹦出全部参数。
type bufferedToolCall struct {
	id   string
	name string
	// args 累计参数；sent 是其中已经以 input_json_delta 发出的字节数
	args []byte
	sent int
	// block 开块时分配的内容块下标；opened / closed 记录块的状态
	block  int
	opened bool
	closed bool
}

// complete 判定这一路的参数是否已经成一个完整的 JSON 值。
//
// OpenAI 不给"这一路发完了"的标记，但工具参数恒为一个 JSON 对象：凑成合法 JSON
// 即视为发完。空参数也算没成完——交错到达时先到的那一路可能只有头片（id/name、
// arguments 为空），此时不能断定它没参数；它真的没参数时收尾会补 {}。
func (c *bufferedToolCall) complete() bool { return len(c.args) > 0 && json.Valid(c.args) }

// NewOpenAIToAnthropicStream 起一条 OpenAI → Anthropic 的流。
// 可选地传入一个初始 model 名（用于预填充，会被流中的 chunk.Model 覆盖）。
func NewOpenAIToAnthropicStream(model ...string) *OpenAIToAnthropicStream {
	s := &OpenAIToAnthropicStream{tools: map[int]*bufferedToolCall{}, blockIndex: -1, toolOpen: -1}
	if len(model) > 0 {
		s.model = model[0]
	}
	return s
}

func (s *OpenAIToAnthropicStream) Notes() []Note { return dedupeNotes(s.notes) }

func (s *OpenAIToAnthropicStream) Write(p []byte) ([]byte, error) {
	s.buf = s.buf[:0]
	for _, ev := range s.dec.Decode(p) {
		if isDoneFrame(ev.data) {
			s.finish()
			continue
		}
		if !s.handleChunk(ev.data) {
			if s.strict {
				return s.buf, ErrInvalidResponse
			}
			// 认不出的载荷直接跳过：SSE 流里常有厂商自己的心跳帧
			s.notes = append(s.notes, NoteSkippedChunk)
		}
	}
	return s.buf, nil
}

// handleChunk 解析并处理一段 OpenAI chunk。返回 false 表示载荷不是合法 JSON 对象。
//
// 与旧实现（json.Unmarshal 到 openAIStreamChunk）的差别：
//   - 不物化 choices 数组与整棵 struct 树，也不做多次全对象 Get：顶层键用一次
//     ForEach 扫完（gjson 的 Get 每次都要从头解析整段对象，5 个键就是 5 遍）。
//   - 先确认是 JSON 对象（gjson 对垃圾载荷会返回 Exists()==false），再照搬原语义。
func (s *OpenAIToAnthropicStream) handleChunk(data string) bool {
	root := gjson.Parse(data)
	if !validJSONObject(root) || s.strict && (!utf8.ValidString(data) || s.check != nil && !s.check(root, "")) {
		return false
	}

	var id, model string
	var usage *AnthropicUsage
	var choices gjson.Result
	var hasChoices bool
	var errRaw string
	var failed bool

	root.ForEach(func(key, value gjson.Result) bool {
		if s.strict && failedField(key, value) {
			failed = true
			return false
		}
		switch key.Str {
		case "error":
			if value.Exists() && value.Raw != "null" {
				errRaw = value.Raw
			}
		case "id":
			id = value.Str
		case "model":
			model = value.Str
		case "usage":
			if value.IsObject() {
				usage = anthropicUsageFromGJSON(value)
			}
		case "choices":
			choices, hasChoices = value, true
		}
		return true
	})

	if failed {
		return false
	}
	if errRaw != "" {
		// 上游在流中间报错：转成 Anthropic 的 error 事件，客户端才不会把半截回答当成完整的
		s.errored = true
		s.writeError([]byte(errRaw))
		return true
	}

	if id != "" {
		s.id = id
	}
	if model != "" {
		s.model = model
	}
	if usage != nil {
		s.usage = usage
	}
	s.start()

	if !hasChoices || choices.Raw == "[]" {
		return true
	}
	choice := choices.Get("0")
	delta := choice.Get("delta")
	hasDelta := delta.IsObject()

	if hasDelta {
		var reasoning, text bool
		var textRaw string
		var toolCalls gjson.Result
		var hasToolCalls bool
		delta.ForEach(func(key, value gjson.Result) bool {
			switch key.Str {
			case "reasoning_content", "reasoning":
				reasoning = true
			case "content":
				if value.Type == gjson.String && value.Str != "" {
					textRaw = value.Str
					text = true
				}
			case "tool_calls":
				toolCalls, hasToolCalls = value, value.IsArray()
			}
			return true
		})
		if reasoning {
			// Anthropic 的 thinking 块必须带签名，这里给不出来，只能丢
			s.notes = append(s.notes, NoteDroppedReasoning)
		}
		if text {
			s.writeTextDelta(textRaw)
		}
		if hasToolCalls {
			toolCalls.ForEach(func(_, call gjson.Result) bool {
				s.feedToolCall(call)
				return true
			})
		}
	}
	if fr := choice.Get("finish_reason"); fr.Type == gjson.String {
		s.finishReason = fr.Str
	}
	return true
}

// writeTextDelta 发 content_block_delta。
//
// 用 appendJSONString 按 encoding/json 的规则重新编码，而不是直接搬运上游的 raw
// 字面量：上游给的 `"<&>"` 在旧实现里会被 json.Marshal 再转义成
// `"\u003c\u0026\u003e"`，直接搬运虽然仍是合法 JSON，但字节变了。这里逐字节
// 对齐旧输出（见 zz_golden 快照），代价只是 23ns 对 11ns，相对 gjson 解析的
// ~300ns 可以忽略。
func (s *OpenAIToAnthropicStream) writeTextDelta(text string) {
	if s.blockKind != openBlockText {
		if s.blockKind == openBlockTool && !s.tools[s.toolOpen].complete() {
			// 工具参数还没成完，文本块不能插队（Anthropic 的块关了不能重开，
			// 插队等于扔掉这路工具后面的参数）；等它关了再一起发
			s.pendingText = append(s.pendingText, text)
			return
		}
		s.closeOpenBlock()
		s.openTextBlock()
	}
	s.emitTextDelta(text)
}

// start 发 message_start。第一条被认出的载荷到达时才发，且只发一次。
func (s *OpenAIToAnthropicStream) start() {
	if s.started {
		return
	}
	s.started = true
	id := anthropicMessageID(s.id)
	s.buf = append(s.buf, evtMessageStart...)
	s.buf = append(s.buf, `{"message":{"content":[],"id":`...)
	s.buf = appendJSONString(s.buf, id)
	s.buf = append(s.buf, `,"model":`...)
	s.buf = appendJSONString(s.buf, s.model)
	s.buf = append(s.buf, `,"role":"assistant","stop_reason":null,"stop_sequence":null,"type":"message","usage":{"input_tokens":0,"output_tokens":0}},"type":"message_start"}`...)
	s.buf = append(s.buf, sseDoubleNewline...)
}

// allocBlock 为下一个内容块分配下标（从 0 起递增）。
func (s *OpenAIToAnthropicStream) allocBlock() int {
	s.blockIndex++
	return s.blockIndex
}

// openTextBlock 开一个文本块，并把攒着的正文一并发出。
func (s *OpenAIToAnthropicStream) openTextBlock() {
	idx := s.allocBlock()
	s.buf = append(s.buf, evtContentBlockStart...)
	s.buf = append(s.buf, `{"content_block":{"text":"","type":"text"},"index":`...)
	s.buf = strconv.AppendInt(s.buf, int64(idx), 10)
	s.buf = append(s.buf, `,"type":"content_block_start"}`...)
	s.buf = append(s.buf, sseDoubleNewline...)
	s.blockKind = openBlockText
	for _, t := range s.pendingText {
		s.emitTextDelta(t)
	}
	s.pendingText = nil
}

func (s *OpenAIToAnthropicStream) emitTextDelta(text string) {
	s.buf = append(s.buf, evtContentBlockDelta...)
	s.buf = append(s.buf, `{"delta":{"text":`...)
	s.buf = appendJSONString(s.buf, text)
	s.buf = append(s.buf, `,"type":"text_delta"},"index":`...)
	s.buf = strconv.AppendInt(s.buf, int64(s.blockIndex), 10)
	s.buf = append(s.buf, `,"type":"content_block_delta"}`...)
	s.buf = append(s.buf, sseDoubleNewline...)
}

// closeOpenBlock 关掉当前打开的内容块。文本块随时可关；工具块关之前若一个参数
// 片段都没发过，补一个 {}——空参数是"无参数"的常见写法，落成空对象而不是空串
// （空串客户端解不出来），而块一关就没机会再发 delta 了。
func (s *OpenAIToAnthropicStream) closeOpenBlock() {
	switch s.blockKind {
	case openBlockText:
		s.buf = append(s.buf, evtContentBlockStop...)
		s.buf = append(s.buf, `{"index":`...)
		s.buf = strconv.AppendInt(s.buf, int64(s.blockIndex), 10)
		s.buf = append(s.buf, `,"type":"content_block_stop"}`...)
		s.buf = append(s.buf, sseDoubleNewline...)
	case openBlockTool:
		c := s.tools[s.toolOpen]
		if len(c.args) == 0 {
			s.buf = append(s.buf, evtContentBlockDelta...)
			s.buf = append(s.buf, `{"delta":{"partial_json":"{}","type":"input_json_delta"},"index":`...)
			s.buf = strconv.AppendInt(s.buf, int64(c.block), 10)
			s.buf = append(s.buf, `,"type":"content_block_delta"}`...)
			s.buf = append(s.buf, sseDoubleNewline...)
		}
		s.buf = append(s.buf, evtContentBlockStop...)
		s.buf = append(s.buf, `{"index":`...)
		s.buf = strconv.AppendInt(s.buf, int64(c.block), 10)
		s.buf = append(s.buf, `,"type":"content_block_stop"}`...)
		s.buf = append(s.buf, sseDoubleNewline...)
		c.closed = true
	}
	s.blockKind = openBlockNone
}

// writeError 把上游的 error 对象原样包成 Anthropic 的 error 事件。
func (s *OpenAIToAnthropicStream) writeError(raw []byte) {
	s.buf = append(s.buf, evtError...)
	s.buf = append(s.buf, `{"error":`...)
	s.buf = append(s.buf, raw...)
	s.buf = append(s.buf, `,"type":"error"}`...)
	s.buf = append(s.buf, sseDoubleNewline...)
}

// feedToolCall 收下一段工具调用。id 与 name 只在第一片里给，后面靠通道号认。
// 参数片段立刻以 input_json_delta 发出；只有当前工具块的参数还没成完时才攒着。
func (s *OpenAIToAnthropicStream) feedToolCall(call gjson.Result) {
	idx := 0
	if i := call.Get("index"); i.Exists() {
		idx = int(i.Int())
	}
	channel, ok := s.tools[idx]
	if !ok {
		channel = &bufferedToolCall{}
		s.tools[idx] = channel
		s.order = append(s.order, idx)
	}
	if v := call.Get("id"); v.Type == gjson.String {
		channel.id = v.String()
	}
	if v := call.Get("function.name"); v.Type == gjson.String {
		channel.name = v.String()
	}
	frag := ""
	if v := call.Get("function.arguments"); v.Type == gjson.String {
		frag = v.Str
	}

	if !s.switchTool(idx) {
		channel.args = append(channel.args, frag...)
		return
	}
	channel.args = append(channel.args, frag...)
	s.emitToolArgs(channel)
}

// switchTool 让 idx 的工具块成为当前块。返回 false 表示现在不能换：当前工具块的
// 参数还没成完，而 Anthropic 的块关了不能重开——换过去等于把这一路后面的片段
// 扔掉（OpenAI 允许多路工具调用的参数片段交错到达）。此时后来的那一路攒着，
// 等当前这路成完再开。上游按顺序发（OpenAI 官方如此）时这里总是能让位。
func (s *OpenAIToAnthropicStream) switchTool(idx int) bool {
	if s.blockKind == openBlockTool && s.toolOpen == idx {
		return true
	}
	if s.blockKind == openBlockTool && !s.tools[s.toolOpen].complete() {
		return false
	}
	s.closeOpenBlock()
	s.openToolBlock(idx)
	return true
}

// openToolBlock 开一个 tool_use 块，并把这一路攒着的参数片段发出。
func (s *OpenAIToAnthropicStream) openToolBlock(idx int) {
	c := s.tools[idx]
	c.block = s.allocBlock()
	c.opened = true
	id := c.id
	if id == "" {
		id = "toolu_bridge_" + strconv.Itoa(idx)
	}
	s.buf = append(s.buf, evtContentBlockStart...)
	s.buf = append(s.buf, `{"content_block":{"id":`...)
	s.buf = appendJSONString(s.buf, id)
	s.buf = append(s.buf, `,"input":{},"name":`...)
	s.buf = appendJSONString(s.buf, c.name)
	s.buf = append(s.buf, `,"type":"tool_use"},"index":`...)
	s.buf = strconv.AppendInt(s.buf, int64(c.block), 10)
	s.buf = append(s.buf, `,"type":"content_block_start"}`...)
	s.buf = append(s.buf, sseDoubleNewline...)
	s.blockKind = openBlockTool
	s.toolOpen = idx
	s.emitToolArgs(c)
}

// emitToolArgs 把还没发过的参数片段以 input_json_delta 发出。
func (s *OpenAIToAnthropicStream) emitToolArgs(c *bufferedToolCall) {
	if c.sent >= len(c.args) {
		return
	}
	s.buf = append(s.buf, evtContentBlockDelta...)
	s.buf = append(s.buf, `{"delta":{"partial_json":`...)
	s.buf = appendJSONString(s.buf, string(c.args[c.sent:]))
	s.buf = append(s.buf, `,"type":"input_json_delta"},"index":`...)
	s.buf = strconv.AppendInt(s.buf, int64(c.block), 10)
	s.buf = append(s.buf, `,"type":"content_block_delta"}`...)
	s.buf = append(s.buf, sseDoubleNewline...)
	c.sent = len(c.args)
}

// finish 收尾：关掉开着的块、补上没开过块的工具调用，再发 message_delta 与
// message_stop。重复调用只生效一次。
//
// 收尾**不在看见 finish_reason 的那一刻发生**，而是等到 [DONE] 或 Close。因为开了
// stream_options.include_usage 的上游会把收尾拆成两段发：先是带 finish_reason、usage
// 为空的那条，紧跟着才是 choices 为空、只带 usage 的那条。看见前一条就收尾的话，用量
// 永远落在收尾之后被丢掉——而 llmio 记 Anthropic 用量只认 message_delta 这一条。
func (s *OpenAIToAnthropicStream) finish() {
	if s.tailDone || s.errored {
		return
	}
	s.tailDone = true

	// 一条载荷都没认出来就收尾（上游直接断流）：也得把 message_start 补上，
	// 否则客户端收到的是半条流
	s.start()
	s.closeOpenBlock()
	s.flushToolCalls()

	stop := "end_turn"
	if s.finishReason != "" {
		stop = anthropicStopReason(s.finishReason, &s.notes)
	} else if len(s.tools) > 0 {
		// [DONE] 前不给 finish_reason 是工具调用流的常态（见 docs/protocol-bridge.md §6）。
		// 见没见过工具调用是唯一能拿来推断的依据，不发 message_delta 客户端会一直等
		stop = "tool_use"
	}

	s.buf = append(s.buf, evtMessageDelta...)
	s.buf = append(s.buf, `{"delta":{"stop_reason":`...)
	s.buf = appendJSONString(s.buf, stop)
	s.buf = append(s.buf, `,"stop_sequence":null},"type":"message_delta","usage":{`...)
	// OpenAI 的用量可能直到收尾才出现；把完整累计快照放进 message_delta，
	// 覆盖 message_start 中的占位值。cache_read_input_tokens 为零时省略，
	// 与旧 struct 上的 omitempty 一致（字段序：cache_read 在 input 之前）。
	if s.usage != nil {
		if s.usage.CacheReadInputTokens > 0 {
			s.buf = append(s.buf, `"cache_read_input_tokens":`...)
			s.buf = strconv.AppendInt(s.buf, s.usage.CacheReadInputTokens, 10)
			s.buf = append(s.buf, ',')
		}
		s.buf = append(s.buf, `"input_tokens":`...)
		s.buf = strconv.AppendInt(s.buf, s.usage.InputTokens, 10)
		s.buf = append(s.buf, `,"output_tokens":`...)
		s.buf = strconv.AppendInt(s.buf, s.usage.OutputTokens, 10)
	} else {
		s.buf = append(s.buf, `"input_tokens":0,"output_tokens":0`...)
	}
	s.buf = append(s.buf, `}}`...)
	s.buf = append(s.buf, sseDoubleNewline...)

	s.buf = append(s.buf, evtMessageStop...)
	s.buf = append(s.buf, `{"type":"message_stop"}`...)
	s.buf = append(s.buf, sseDoubleNewline...)
}

// flushToolCalls 把还没开过块的工具调用（交错到达时攒下的那些）整块发出。
// 已经流式发过的块在 closeOpenBlock 里关掉了。
func (s *OpenAIToAnthropicStream) flushToolCalls() {
	for _, idx := range s.order {
		c := s.tools[idx]
		if c.opened {
			continue
		}
		s.openToolBlock(idx)
		s.closeOpenBlock()
	}
}

// Close 补齐收尾事件。上游没发 [DONE] 就断开时，这一步是唯一的补救。
func (s *OpenAIToAnthropicStream) Close() ([]byte, error) {
	s.buf = s.buf[:0]
	for _, ev := range s.dec.Flush() {
		if isDoneFrame(ev.data) {
			s.finish()
			continue
		}
		if !s.handleChunk(ev.data) && s.strict {
			return s.buf, ErrInvalidResponse
		}
	}
	s.finish()
	return s.buf, nil
}

// ---------------------------------------------------------------------------
// Anthropic → OpenAI
// ---------------------------------------------------------------------------

// anthropicStreamEvent 是 Anthropic 流里的一段。
//
// 只有 message_start / message_delta 这类"一条流里一两次"的事件用这个 struct 解；
// 正文 delta 走 gjson，见 handleEvent。
type anthropicStreamEvent struct {
	Type    string `json:"type"`
	Message struct {
		ID    string          `json:"id"`
		Model string          `json:"model"`
		Usage *AnthropicUsage `json:"usage"`
	} `json:"message"`
	Index        int `json:"index"`
	ContentBlock struct {
		Type string `json:"type"`
		ID   string `json:"id"`
		Name string `json:"name"`
	} `json:"content_block"`
	Delta struct {
		Type        string `json:"type"`
		Text        string `json:"text"`
		PartialJSON string `json:"partial_json"`
		StopReason  string `json:"stop_reason"`
	} `json:"delta"`
	Usage *struct {
		InputTokens              *int64 `json:"input_tokens"`
		CacheCreationInputTokens *int64 `json:"cache_creation_input_tokens"`
		CacheReadInputTokens     *int64 `json:"cache_read_input_tokens"`
		OutputTokens             *int64 `json:"output_tokens"`
	} `json:"usage"`
	Error json.RawMessage `json:"error"`
}

// AnthropicToOpenAIStream 把 Anthropic 的事件流翻成 OpenAI 的流式响应。
type AnthropicToOpenAIStream struct {
	strict bool
	check  func(gjson.Result, string) bool
	dec    sseDecoder
	notes  []Note
	buf    []byte

	started  bool
	finished bool
	created  int64

	id    string
	model string

	// Anthropic 的内容块下标 → OpenAI 的 tool_calls 下标
	toolIndex map[int]int
	nextTool  int

	usage AnthropicUsage
}

// NewAnthropicToOpenAIStream 起一条 Anthropic → OpenAI 的流。
func NewAnthropicToOpenAIStream() *AnthropicToOpenAIStream {
	return &AnthropicToOpenAIStream{
		toolIndex: map[int]int{},
		created:   time.Now().Unix(),
	}
}

func (s *AnthropicToOpenAIStream) Notes() []Note { return dedupeNotes(s.notes) }

func (s *AnthropicToOpenAIStream) Write(p []byte) ([]byte, error) {
	s.buf = s.buf[:0]
	for _, ev := range s.dec.Decode(p) {
		if err := s.handleEvent(ev.name, ev.data); err != nil {
			return s.buf, err
		}
	}
	return s.buf, nil
}

// handleEvent 处理一条 Anthropic 事件。
//
// 正文 delta（text_delta / input_json_delta）是每个 token 一条：顶层与 delta 各用
// 一次 ForEach 扫完，只取要用的字段；其余事件一条流一两次，退回 struct 解码。
func (s *AnthropicToOpenAIStream) handleEvent(name string, data string) error {
	root := gjson.Parse(data)
	if !validJSONObject(root) || s.strict && (name == "error" || !utf8.ValidString(data) || s.check != nil && !s.check(root, name)) {
		if s.strict {
			return ErrInvalidResponse
		}
		s.notes = append(s.notes, NoteSkippedChunk)
		return nil
	}
	var kind string
	var delta gjson.Result
	var hasDelta bool
	var failed bool
	root.ForEach(func(key, value gjson.Result) bool {
		if s.strict && failedField(key, value) {
			failed = true
			return false
		}
		switch key.Str {
		case "type":
			kind = value.Str
		case "delta":
			delta, hasDelta = value, value.IsObject()
		}
		return true
	})
	if failed {
		return ErrInvalidResponse
	}
	if kind == "" {
		kind = name
	}

	switch kind {
	case "message_start", "content_block_start", "message_delta":
		var ev anthropicStreamEvent
		if err := json.Unmarshal([]byte(data), &ev); err != nil {
			if s.strict {
				return ErrInvalidResponse
			}
			s.notes = append(s.notes, NoteSkippedChunk)
			return nil
		}
		if kind == "message_start" {
			s.id = ev.Message.ID
			s.model = ev.Message.Model
			if ev.Message.Usage != nil {
				s.usage = *ev.Message.Usage
			}
			s.start()
			return nil
		}
		if kind == "content_block_start" {
			s.start()
			switch ev.ContentBlock.Type {
			case blockToolUse:
				idx := s.nextTool
				s.nextTool++
				s.toolIndex[ev.Index] = idx
				s.writeToolCallStart(idx, ev.ContentBlock.ID, ev.ContentBlock.Name)
			case blockThinking, blockRedacted:
				// 思考块没有对应物；它下面的 thinking_delta 也一并丢掉
				s.notes = append(s.notes, NoteDroppedThinking)
			}
			return nil
		}
		// message_delta
		if ev.Usage != nil {
			// Only supplied fields replace the cumulative snapshot; zero is a value.
			if ev.Usage.InputTokens != nil {
				s.usage.InputTokens = *ev.Usage.InputTokens
			}
			if ev.Usage.CacheCreationInputTokens != nil {
				s.usage.CacheCreationInputTokens = *ev.Usage.CacheCreationInputTokens
			}
			if ev.Usage.CacheReadInputTokens != nil {
				s.usage.CacheReadInputTokens = *ev.Usage.CacheReadInputTokens
			}
			if ev.Usage.OutputTokens != nil {
				s.usage.OutputTokens = *ev.Usage.OutputTokens
			}
		}
		if ev.Delta.StopReason != "" {
			s.finish(ev.Delta.StopReason)
		}
	case "content_block_delta":
		s.start()
		if !hasDelta {
			s.notes = append(s.notes, NoteDroppedUnknownEvent)
			return nil
		}
		var dt, text, partialJSON string
		var hasText, hasPartial bool
		var index int
		delta.ForEach(func(key, value gjson.Result) bool {
			switch key.Str {
			case "type":
				dt = value.Str
			case "text":
				if value.Type == gjson.String {
					text, hasText = value.Str, true
				}
			case "partial_json":
				if value.Type == gjson.String {
					partialJSON, hasPartial = value.Str, true
				}
			}
			return true
		})
		index = int(root.Get("index").Int())
		switch dt {
		case "text_delta":
			if hasText {
				s.writeContentDelta(text)
			}
		case "input_json_delta":
			if hasPartial {
				s.writeToolArgsDelta(index, partialJSON)
			}
		case "thinking_delta", "signature_delta":
			// OpenAI 的响应里没有思考块，丢了
			s.notes = append(s.notes, NoteDroppedThinking)
		default:
			s.notes = append(s.notes, NoteDroppedUnknownEvent)
		}
	case "message_stop":
		s.finish("")
	case "error":
		// 流中间的错误必须原样送给客户端，否则它会把半截回答当成完整的
		s.finished = true
		s.buf = append(s.buf, evtOpenAIData...)
		s.buf = append(s.buf, `{"error":`...)
		if e := root.Get("error"); e.Exists() {
			s.buf = append(s.buf, e.Raw...)
		} else {
			s.buf = append(s.buf, "null"...)
		}
		s.buf = append(s.buf, '}')
		s.buf = append(s.buf, sseDoubleNewline...)
	case "ping", "content_block_stop":
		// 这两个在 OpenAI 的流里没有对应物，也没有信息量
	default:
		s.notes = append(s.notes, NoteDroppedUnknownEvent)
	}
	return nil
}

// start 发第一条 chunk。OpenAI 的流以一条带 role 的 delta 开头。
func (s *AnthropicToOpenAIStream) start() {
	if s.started {
		return
	}
	s.started = true
	s.writeChunkHead()
	s.buf = append(s.buf, `"delta":{"role":"assistant"},"finish_reason":null}]}`...)
	s.buf = append(s.buf, sseDoubleNewline...)
}

// writeChunkHead 写 OpenAI chunk 的公共头，直到 choices[0].index。
//
// 字段序必须与 openAIStreamOut 的声明序一致（json.Marshal 按声明序、不是字母序）：
// id, object, created, model, choices:[{index, delta, finish_reason}], usage。
func (s *AnthropicToOpenAIStream) writeChunkHead() {
	s.buf = append(s.buf, evtOpenAIData...)
	s.buf = append(s.buf, `{"id":`...)
	s.buf = appendJSONString(s.buf, s.openAIID())
	s.buf = append(s.buf, `,"object":"chat.completion.chunk","created":`...)
	s.buf = strconv.AppendInt(s.buf, s.created, 10)
	s.buf = append(s.buf, `,"model":`...)
	s.buf = appendJSONString(s.buf, s.model)
	s.buf = append(s.buf, `,"choices":[{"index":0,`...)
}

// writeContentDelta 发一条 content delta。用 appendJSONString 重新编码以对齐
// encoding/json 的 HTML 转义（见 writeTextDelta 的注释）。
func (s *AnthropicToOpenAIStream) writeContentDelta(text string) {
	s.writeChunkHead()
	s.buf = append(s.buf, `"delta":{"content":`...)
	s.buf = appendJSONString(s.buf, text)
	s.buf = append(s.buf, `},"finish_reason":null}]}`...)
	s.buf = append(s.buf, sseDoubleNewline...)
}

// writeToolCallStart 发一条带 tool_calls 的 delta，只带 index/id/type/function.name。
// openAIToolCallDelta 的字段序：index, id, type, function{name, arguments}。
func (s *AnthropicToOpenAIStream) writeToolCallStart(idx int, id, name string) {
	s.writeChunkHead()
	s.buf = append(s.buf, `"delta":{"tool_calls":[{"index":`...)
	s.buf = strconv.AppendInt(s.buf, int64(idx), 10)
	s.buf = append(s.buf, `,"id":`...)
	s.buf = appendJSONString(s.buf, id)
	s.buf = append(s.buf, `,"type":"function","function":{"name":`...)
	s.buf = appendJSONString(s.buf, name)
	s.buf = append(s.buf, `}}]},"finish_reason":null}]}`...)
	s.buf = append(s.buf, sseDoubleNewline...)
}

// writeToolArgsDelta 发一条工具参数增量。
func (s *AnthropicToOpenAIStream) writeToolArgsDelta(blockIndex int, partialJSON string) {
	s.writeChunkHead()
	s.buf = append(s.buf, `"delta":{"tool_calls":[{"index":`...)
	s.buf = strconv.AppendInt(s.buf, int64(s.toolIndex[blockIndex]), 10)
	s.buf = append(s.buf, `,"function":{"arguments":`...)
	s.buf = appendJSONString(s.buf, partialJSON)
	s.buf = append(s.buf, `}}]},"finish_reason":null}]}`...)
	s.buf = append(s.buf, sseDoubleNewline...)
}

// finish 发收尾 chunk 与 [DONE]。重复调用只生效一次。
func (s *AnthropicToOpenAIStream) finish(stopReason string) {
	if s.finished {
		return
	}
	s.finished = true

	s.start()
	reason := openAIFinishReason(stopReason, &s.notes)
	// 用量放进收尾那一条：OpenAI 的流只在最后报 token，llmio 的用量统计也是从这条里取的
	s.writeChunkHead()
	s.buf = append(s.buf, `"delta":{},"finish_reason":`...)
	s.buf = appendJSONString(s.buf, reason)
	prompt := s.usage.InputTokens + s.usage.CacheCreationInputTokens + s.usage.CacheReadInputTokens
	// OpenAIUsage 的字段序：prompt_tokens, completion_tokens, total_tokens,
	// prompt_tokens_details{cached_tokens}
	s.buf = append(s.buf, `}],"usage":{"prompt_tokens":`...)
	s.buf = strconv.AppendInt(s.buf, prompt, 10)
	s.buf = append(s.buf, `,"completion_tokens":`...)
	s.buf = strconv.AppendInt(s.buf, s.usage.OutputTokens, 10)
	s.buf = append(s.buf, `,"total_tokens":`...)
	s.buf = strconv.AppendInt(s.buf, prompt+s.usage.OutputTokens, 10)
	s.buf = append(s.buf, `,"prompt_tokens_details":{"cached_tokens":`...)
	s.buf = strconv.AppendInt(s.buf, s.usage.CacheReadInputTokens, 10)
	s.buf = append(s.buf, `}}}`...)
	s.buf = append(s.buf, sseDoubleNewline...)
	s.buf = append(s.buf, evtOpenAIData...)
	s.buf = append(s.buf, "[DONE]"...)
	s.buf = append(s.buf, sseDoubleNewline...)
}

func (s *AnthropicToOpenAIStream) openAIID() string {
	if s.id == "" {
		return "chatcmpl-bridge"
	}
	return openAIChatID(s.id)
}

// Close 补齐收尾。上游没发 message_stop 就断开时，这一步是唯一的补救。
func (s *AnthropicToOpenAIStream) Close() ([]byte, error) {
	s.buf = s.buf[:0]
	for _, ev := range s.dec.Flush() {
		if err := s.handleEvent(ev.name, ev.data); err != nil {
			return s.buf, err
		}
	}
	s.finish("")
	return s.buf, nil
}

// ---------------------------------------------------------------------------
// 接到转发路径上
// ---------------------------------------------------------------------------

// bridgedBodyBufSize 是 BridgedBody 读上游时使用的缓冲大小，与 handler 层的
// copyBufPool（32 KiB）对齐，避免一个转发窗口需要多次 src.Read 轮转。
const bridgedBodyBufSize = 32 << 10 // 32 KiB

// BridgedBody 把上游响应体包成翻译后的响应体：读出来的是客户端协议，推送与记录都拿它。
type BridgedBody struct {
	src    io.ReadCloser
	stream Streamer
	out    []byte
	// buf 供 Read 循环逐轮复用的上游读取缓冲（首次读取时才分配）。
	// 跨轮复用是安全的：io.Reader 的调用是串行的，src 按 Read 的契约不允许
	// 在返回后再碰 p；buf[:n] 交给 stream.Write 后在下一轮迭代开始前就被
	// 同步消费完（本包的 Streamer 实现只会把字节复制进自己的状态，不保留
	// 调用方切片），没有任何跨轮引用。
	buf  []byte
	done bool
	err  error
}

// NewBridgedBody 包一层翻译。src 会在读到 EOF 或出错时关闭。
func NewBridgedBody(src io.ReadCloser, stream Streamer) *BridgedBody {
	return &BridgedBody{src: src, stream: stream}
}

// Notes 返回流跑到此刻记录的有损改写。
func (b *BridgedBody) Notes() []Note { return b.stream.Notes() }

func (b *BridgedBody) Read(p []byte) (int, error) {
	for len(b.out) == 0 {
		if b.done {
			if b.err != nil {
				return 0, b.err
			}
			return 0, io.EOF
		}
		if b.buf == nil {
			b.buf = make([]byte, bridgedBodyBufSize)
		}
		n, err := b.src.Read(b.buf)
		if n > 0 {
			chunk, cerr := b.stream.Write(b.buf[:n])
			if cerr != nil {
				// 同一次读取中的前几条事件仍有效，先交付再报告流中断。
				err = cerr
			}
			// chunk 是 Streamer 内部缓冲的别名，下一次 Write 会覆盖它——
			// 这里必须拷出来，不能 append 一个共享底层数组的切片。
			if b.out == nil {
				b.out = make([]byte, 0, len(chunk))
			}
			b.out = append(b.out[:0], chunk...)
		}
		if err == nil {
			continue
		}
		b.done = true
		if err != io.EOF {
			// 上游是读挂了，不是正常结束。这里**不能补收尾**：补出来的 message_delta
			// 与 message_stop 等于告诉客户端"模型一句话没说就干净地答完了"，而事实是
			// 这条流断了。已经翻好的那几个字节照发，之后再把这个错误原样透出去。
			b.err = err
			if len(b.out) == 0 {
				return 0, err
			}
			continue
		}
		tail, cerr := b.stream.Close()
		b.out = append(b.out, tail...)
		if cerr != nil {
			b.err = cerr
			continue
		}
		if len(b.out) == 0 {
			return 0, io.EOF
		}
	}
	n := copy(p, b.out)
	b.out = b.out[n:]
	return n, nil
}

func (b *BridgedBody) Close() error { return b.src.Close() }

// ---------------------------------------------------------------------------
// 小工具
// ---------------------------------------------------------------------------

// indexByte 是 bytes.IndexByte 的本地包装，避免与 sseDecoder 的方法名混淆。
func indexByte(b []byte, c byte) int {
	for i := 0; i < len(b); i++ {
		if b[i] == c {
			return i
		}
	}
	return -1
}

func hasPrefix(b, prefix []byte) bool {
	if len(b) < len(prefix) {
		return false
	}
	for i := range prefix {
		if b[i] != prefix[i] {
			return false
		}
	}
	return true
}

func trimSpace(b []byte) []byte {
	start, end := 0, len(b)
	for start < end && (b[start] == ' ' || b[start] == '\t') {
		start++
	}
	for end > start && (b[end-1] == ' ' || b[end-1] == '\t') {
		end--
	}
	return b[start:end]
}

// validJSONObject 判定 data 是不是一个 JSON 对象。
//
// 等价于旧实现的 `json.Unmarshal(data, &struct{...}) == nil` 的前提：**gjson 是宽松
// 解析器**，`{...` 截断、`{"a":1} trailing` 这类 json.Unmarshal 会拒绝的载荷它照样能
// 取到字段。因此先用 ValidBytes 做一次严格校验（单次扫描、零分配），再确认顶层是对象。
// 不合法时各调用方的回落行为与旧实现一致：跳过并记 Note。
func validJSONObject(root gjson.Result) bool {
	return root.IsObject() && gjson.Valid(root.Raw)
}

// isDoneFrame 判定 data 是否为 [DONE]。
func isDoneFrame(data string) bool {
	return data == "[DONE]"
}

// anthropicUsageFromGJSON 从 OpenAI 的 usage 对象算 Anthropic 口径的用量。
// 与 anthropicUsage(*OpenAIUsage) 同义，只是不物化 struct。
func anthropicUsageFromGJSON(u gjson.Result) *AnthropicUsage {
	cached := u.Get("prompt_tokens_details.cached_tokens").Int()
	input := u.Get("prompt_tokens").Int() - cached
	if input < 0 {
		input = 0
	}
	return &AnthropicUsage{
		InputTokens:          input,
		OutputTokens:         u.Get("completion_tokens").Int(),
		CacheReadInputTokens: cached,
	}
}

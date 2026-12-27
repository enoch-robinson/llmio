package bridge

import (
	"cmp"
	"encoding/json"
	"io"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/tidwall/gjson"
)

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
	Notes() []Note
}

type sseEvent struct {
	name string
	data string
}

type sseDecoder struct {
	pending string
	name    string
	data    []string
	out     []sseEvent
}

func (d *sseDecoder) Decode(p []byte) []sseEvent {
	d.out = d.out[:0]
	var input strings.Builder
	input.Grow(len(d.pending) + len(p))
	input.WriteString(d.pending)
	input.Write(p)
	rest := input.String()
	for {
		line, next, ok := strings.Cut(rest, "\n")
		if !ok {
			d.pending = rest
			return d.out
		}
		d.feedLine(line)
		rest = next
	}
}

func (d *sseDecoder) feedLine(line string) {
	line = strings.TrimSuffix(line, "\r")
	switch {
	case line == "" && len(d.data) != 0:
		d.out = append(d.out, sseEvent{d.name, strings.Join(d.data, "\n")})
		d.name = ""
		d.data = d.data[:0]
	case strings.HasPrefix(line, "event:"):
		d.name = strings.TrimSpace(line[len("event:"):])
	case strings.HasPrefix(line, "data:"):
		value := strings.TrimPrefix(line[len("data:"):], " ")
		d.data = append(d.data, strings.TrimPrefix(value, " "))
	}
}

func (d *sseDecoder) Flush() []sseEvent {
	d.out = nil
	d.feedLine(d.pending)
	d.pending = ""
	d.feedLine("")
	return d.out
}

func encodeSSE(name, data string) string {
	if name == "" {
		return "data: " + data + "\n\n"
	}
	return "event: " + name + "\ndata: " + data + "\n\n"
}

type streamPhase uint8

const (
	waiting streamPhase = iota
	streaming
	finished
	upstreamError
	rejectedResponse
)

func (phase streamPhase) terminal() bool {
	return phase == finished || phase == upstreamError || phase == rejectedResponse
}

type streamState struct {
	strict bool
	check  func(gjson.Result, string) bool
	dec    sseDecoder
	phase  streamPhase
	buf    []byte
	notes  []Note
	id     string
	model  string
	usage  AnthropicUsage
}

type streamTarget interface {
	handleEvent(string, gjson.Result) bool
	finish()
}

func (s *streamState) translate(target streamTarget, source Protocol, p []byte, closing bool) ([]byte, error) {
	s.buf = s.buf[:0]
	if s.phase == rejectedResponse {
		return nil, ErrInvalidResponse
	}
	var events []sseEvent
	if closing {
		events = s.dec.Flush()
	} else {
		events = s.dec.Decode(p)
	}
	for _, ev := range events {
		if source == ProtocolOpenAI {
			if ev.data == "[DONE]" {
				target.finish()
				continue
			}
			ev.name = ""
		}
		root := gjson.Parse(ev.data)
		valid := validJSONObject(root)
		if valid && s.strict {
			valid = ev.name != "error" && utf8.ValidString(ev.data) && validResponse(root, ev.name, s.check)
		}
		if valid && (s.phase.terminal() || target.handleEvent(ev.name, root)) {
			continue
		}
		if s.strict {
			s.phase = rejectedResponse
			return s.buf, ErrInvalidResponse
		}
		if !closing || source != ProtocolOpenAI {
			s.record(NoteSkippedChunk)
		}
	}
	if closing {
		target.finish()
	}
	return s.buf, nil
}

func (s *streamState) record(note Note) {
	if !slices.Contains(s.notes, note) {
		s.notes = append(s.notes, note)
	}
}

func (s *streamState) writeError(raw string, target Protocol) {
	s.phase = upstreamError
	if target == ProtocolAnthropic {
		s.buf = append(s.buf, "event: error\n"...)
	}
	s.buf = append(s.buf, `data: {"error":`...)
	s.buf = append(s.buf, cmp.Or(raw, "null")...)
	if target == ProtocolAnthropic {
		s.buf = append(s.buf, `,"type":"error"`...)
	}
	s.buf = append(s.buf, "}\n\n"...)
}

func (s *streamState) number(prefix string, n int64) {
	s.buf = append(s.buf, prefix...)
	s.buf = strconv.AppendInt(s.buf, n, 10)
}

func (s *streamState) quoted(prefix, value string) {
	s.buf = append(s.buf, prefix...)
	s.buf = appendJSONString(s.buf, value)
}

// OpenAIToAnthropicStream 把 OpenAI 的流式响应翻成 Anthropic 的事件流。
type OpenAIToAnthropicStream struct {
	streamState
	finishReason string
	blockIndex   int
	textOpen     bool
	active       *bufferedToolCall
	pendingText  []string
	tools        map[int]*bufferedToolCall
	order        []*bufferedToolCall
}

type bufferedToolCall struct {
	index  int
	id     string
	name   string
	args   []byte
	sent   int
	opened bool
}

func NewOpenAIToAnthropicStream(model ...string) *OpenAIToAnthropicStream {
	s := &OpenAIToAnthropicStream{tools: map[int]*bufferedToolCall{}, blockIndex: -1}
	if len(model) > 0 {
		s.model = model[0]
	}
	return s
}

func (s *OpenAIToAnthropicStream) Notes() []Note { return slices.Clone(s.notes) }

func (s *OpenAIToAnthropicStream) Write(p []byte) ([]byte, error) {
	return s.translate(s, ProtocolOpenAI, p, false)
}

func (s *OpenAIToAnthropicStream) Close() ([]byte, error) {
	return s.translate(s, ProtocolOpenAI, nil, true)
}

func (s *OpenAIToAnthropicStream) handleEvent(_ string, root gjson.Result) bool {
	var id, model, errRaw string
	var choices gjson.Result
	root.ForEach(func(key, value gjson.Result) bool {
		switch key.Str {
		case "error":
			if value.Type != gjson.Null {
				errRaw = value.Raw
			}
		case "id":
			id = value.Str
		case "model":
			model = value.Str
		case "usage":
			if value.IsObject() {
				cached := value.Get("prompt_tokens_details.cached_tokens").Int()
				s.usage = *splitOpenAIUsage(value.Get("prompt_tokens").Int(), value.Get("completion_tokens").Int(), cached)
			}
		case "choices":
			choices = value
		}
		return true
	})
	if errRaw != "" {
		s.writeError(errRaw, ProtocolAnthropic)
		return true
	}
	if id != "" {
		s.id = id
	}
	if model != "" {
		s.model = model
	}
	s.start()
	choice := choices.Get("0")
	if delta := choice.Get("delta"); delta.IsObject() {
		s.writeDelta(delta)
	}
	if fr := choice.Get("finish_reason"); fr.Type == gjson.String {
		s.finishReason = fr.Str
	}
	return true
}

func (s *OpenAIToAnthropicStream) writeDelta(delta gjson.Result) {
	var text string
	var calls gjson.Result
	delta.ForEach(func(key, value gjson.Result) bool {
		switch key.Str {
		case "reasoning_content", "reasoning":
			s.record(NoteDroppedReasoning)
		case "content":
			if value.Str != "" {
				text = value.Str
			}
		case "tool_calls":
			calls = value
		}
		return true
	})
	if text != "" {
		s.writeTextDelta(text)
	}
	if calls.IsArray() {
		calls.ForEach(func(_, call gjson.Result) bool {
			s.feedToolCall(call)
			return true
		})
	}
}

func (s *OpenAIToAnthropicStream) start() {
	if s.phase != waiting {
		return
	}
	s.phase = streaming
	s.buf = append(s.buf, "event: message_start\ndata: "...)
	s.quoted(`{"message":{"content":[],"id":`, anthropicMessageID(s.id))
	s.quoted(`,"model":`, s.model)
	s.buf = append(s.buf, `,"role":"assistant","stop_reason":null,"stop_sequence":null,"type":"message","usage":{"input_tokens":0,"output_tokens":0}},"type":"message_start"}`...)
	s.buf = append(s.buf, "\n\n"...)
}

func (s *OpenAIToAnthropicStream) toolIncomplete() bool {
	return s.active != nil && !json.Valid(s.active.args)
}

func (s *OpenAIToAnthropicStream) endBlockEvent(kind string) {
	s.buf = append(s.buf, `,"type":"content_block_`...)
	s.buf = append(s.buf, kind...)
	s.buf = append(s.buf, "\"}\n\n"...)
}

func (s *OpenAIToAnthropicStream) blockDelta(value string) {
	s.buf = append(s.buf, "event: content_block_delta\ndata: "...)
	if s.active != nil {
		s.quoted(`{"delta":{"partial_json":`, value)
		s.buf = append(s.buf, `,"type":"input_json_delta"`...)
	} else {
		s.quoted(`{"delta":{"text":`, value)
		s.buf = append(s.buf, `,"type":"text_delta"`...)
	}
	s.number(`},"index":`, int64(s.blockIndex))
	s.endBlockEvent("delta")
}

func (s *OpenAIToAnthropicStream) writeTextDelta(text string) {
	if s.toolIncomplete() {
		s.pendingText = append(s.pendingText, text)
		return
	}
	s.flushText()
	s.writeText(text)
}

func (s *OpenAIToAnthropicStream) writeText(text string) {
	if !s.textOpen {
		s.closeBlock()
		s.textOpen = true
		s.blockIndex++
		s.buf = append(s.buf, "event: content_block_start\ndata: "...)
		s.number(`{"content_block":{"text":"","type":"text"},"index":`, int64(s.blockIndex))
		s.endBlockEvent("start")
	}
	s.blockDelta(text)
}

func (s *OpenAIToAnthropicStream) closeBlock() {
	if !s.textOpen && s.active == nil {
		return
	}
	if s.active != nil && len(s.active.args) == 0 {
		s.blockDelta("{}")
	}
	s.buf = append(s.buf, "event: content_block_stop\ndata: "...)
	s.number(`{"index":`, int64(s.blockIndex))
	s.endBlockEvent("stop")
	s.textOpen = false
	s.active = nil
}

func (s *OpenAIToAnthropicStream) flushText() {
	for _, text := range s.pendingText {
		s.writeText(text)
	}
	s.pendingText = nil
}

func (s *OpenAIToAnthropicStream) feedToolCall(call gjson.Result) {
	idx := int(call.Get("index").Int())
	c := s.tools[idx]
	if c == nil {
		c = &bufferedToolCall{index: idx}
		s.tools[idx] = c
		s.order = append(s.order, c)
	}
	if v := call.Get("id"); v.Type == gjson.String {
		c.id = v.Str
	}
	if v := call.Get("function.name"); v.Type == gjson.String {
		c.name = v.Str
	}
	c.args = append(c.args, call.Get("function.arguments").Str...)
	if s.active == c || !s.toolIncomplete() {
		s.writeTool(c)
	}
}

func (s *OpenAIToAnthropicStream) writeTool(c *bufferedToolCall) {
	if s.active != c {
		s.flushText()
		s.closeBlock()
		s.active = c
		c.opened = true
		s.blockIndex++
		id := c.id
		if id == "" {
			id = "toolu_bridge_" + strconv.Itoa(c.index)
		}
		s.buf = append(s.buf, "event: content_block_start\ndata: "...)
		s.quoted(`{"content_block":{"id":`, id)
		s.quoted(`,"input":{},"name":`, c.name)
		s.number(`,"type":"tool_use"},"index":`, int64(s.blockIndex))
		s.endBlockEvent("start")
	}
	if c.sent < len(c.args) {
		s.blockDelta(string(c.args[c.sent:]))
		c.sent = len(c.args)
	}
}

// 收尾**不在看见 finish_reason 的那一刻发生**，而是等到 [DONE] 或 Close。因为开了
// stream_options.include_usage 的上游会把收尾拆成两段发：先是带 finish_reason、usage
// 为空的那条，紧跟着才是 choices 为空、只带 usage 的那条。看见前一条就收尾的话，用量
// 永远落在收尾之后被丢掉——而 llmio 记 Anthropic 用量只认 message_delta 这一条。
func (s *OpenAIToAnthropicStream) finish() {
	if s.phase.terminal() {
		return
	}
	s.start()
	s.flushText()
	for _, c := range s.order {
		if !c.opened {
			s.writeTool(c)
		}
	}
	s.closeBlock()
	s.phase = finished
	if s.finishReason == "" && len(s.tools) > 0 {
		s.finishReason = "tool_calls"
	}
	s.buf = append(s.buf, "event: message_delta\ndata: "...)
	s.quoted(`{"delta":{"stop_reason":`, anthropicStopReason(s.finishReason, &s.notes))
	s.buf = append(s.buf, `,"stop_sequence":null},"type":"message_delta","usage":{`...)
	if s.usage.CacheReadInputTokens > 0 {
		s.number(`"cache_read_input_tokens":`, s.usage.CacheReadInputTokens)
		s.buf = append(s.buf, ',')
	}
	s.number(`"input_tokens":`, s.usage.InputTokens)
	s.number(`,"output_tokens":`, s.usage.OutputTokens)
	s.buf = append(s.buf, "}}\n\n"...)
	s.buf = append(s.buf, encodeSSE("message_stop", `{"type":"message_stop"}`)...)
}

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
	Usage AnthropicUsage `json:"usage"`
}

// AnthropicToOpenAIStream 把 Anthropic 的事件流翻成 OpenAI 的流式响应。
type AnthropicToOpenAIStream struct {
	streamState
	created    int64
	toolIndex  map[int]int
	nextTool   int
	stopReason string
}

func NewAnthropicToOpenAIStream() *AnthropicToOpenAIStream {
	return &AnthropicToOpenAIStream{
		toolIndex: map[int]int{},
		created:   time.Now().Unix(),
	}
}

func (s *AnthropicToOpenAIStream) Notes() []Note { return slices.Clone(s.notes) }

func (s *AnthropicToOpenAIStream) Write(p []byte) ([]byte, error) {
	return s.translate(s, ProtocolAnthropic, p, false)
}

func (s *AnthropicToOpenAIStream) Close() ([]byte, error) {
	return s.translate(s, ProtocolAnthropic, nil, true)
}

func (s *AnthropicToOpenAIStream) handleEvent(name string, root gjson.Result) bool {
	var kind string
	var delta gjson.Result
	root.ForEach(func(key, value gjson.Result) bool {
		switch key.Str {
		case "type":
			kind = value.Str
		case "delta":
			delta = value
		}
		return true
	})
	kind = cmp.Or(kind, name)
	switch kind {
	case "message_start", "content_block_start", "message_delta":
		ev := anthropicStreamEvent{Usage: s.usage}
		if err := json.Unmarshal([]byte(root.Raw), &ev); err != nil {
			return false
		}
		switch kind {
		case "message_start":
			s.id, s.model = ev.Message.ID, ev.Message.Model
			if ev.Message.Usage != nil {
				s.usage = *ev.Message.Usage
			}
			s.start()
		case "content_block_start":
			s.start()
			switch ev.ContentBlock.Type {
			case blockToolUse:
				s.toolIndex[ev.Index] = s.nextTool
				s.writeToolHead(s.nextTool)
				s.nextTool++
				s.quoted(`,"id":`, ev.ContentBlock.ID)
				s.quoted(`,"type":"function","function":{"name":`, ev.ContentBlock.Name)
				s.endToolDelta()
			case blockThinking, blockRedacted:
				s.record(NoteDroppedThinking)
			}
		case "message_delta":
			s.usage = ev.Usage
			s.stopReason = ev.Delta.StopReason
			if s.stopReason != "" {
				s.finish()
			}
		}
	case "content_block_delta":
		s.start()
		s.writeDelta(root, delta)
	case "message_stop":
		s.finish()
	case "error":
		s.writeError(root.Get("error").Raw, ProtocolOpenAI)
	case "ping", "content_block_stop":
	default:
		s.record(NoteDroppedUnknownEvent)
	}
	return true
}

func (s *AnthropicToOpenAIStream) writeDelta(root, delta gjson.Result) {
	var kind string
	var text, partial gjson.Result
	if delta.IsObject() {
		delta.ForEach(func(key, value gjson.Result) bool {
			switch key.Str {
			case "type":
				kind = value.Str
			case "text":
				if value.Type == gjson.String {
					text = value
				}
			case "partial_json":
				if value.Type == gjson.String {
					partial = value
				}
			}
			return true
		})
	}
	switch kind {
	case "text_delta":
		if text.Exists() {
			s.writeChunkHead()
			s.quoted(`"content":`, text.Str)
			s.endDelta()
		}
	case "input_json_delta":
		if partial.Exists() {
			s.writeToolHead(s.toolIndex[int(root.Get("index").Int())])
			s.quoted(`,"function":{"arguments":`, partial.Str)
			s.endToolDelta()
		}
	case "thinking_delta", "signature_delta":
		s.record(NoteDroppedThinking)
	default:
		s.record(NoteDroppedUnknownEvent)
	}
}

func (s *AnthropicToOpenAIStream) start() {
	if s.phase != waiting {
		return
	}
	s.phase = streaming
	s.writeChunkHead()
	s.buf = append(s.buf, `"role":"assistant"`...)
	s.endDelta()
}

func (s *AnthropicToOpenAIStream) writeChunkHead() {
	s.quoted(`data: {"id":`, openAIChatID(s.id))
	s.number(`,"object":"chat.completion.chunk","created":`, s.created)
	s.quoted(`,"model":`, s.model)
	s.buf = append(s.buf, `,"choices":[{"index":0,"delta":{`...)
}

func (s *AnthropicToOpenAIStream) endDelta() {
	s.buf = append(s.buf, `},"finish_reason":null}]}`...)
	s.buf = append(s.buf, "\n\n"...)
}

func (s *AnthropicToOpenAIStream) writeToolHead(index int) {
	s.writeChunkHead()
	s.number(`"tool_calls":[{"index":`, int64(index))
}

func (s *AnthropicToOpenAIStream) endToolDelta() {
	s.buf = append(s.buf, `}}]`...)
	s.endDelta()
}

func (s *AnthropicToOpenAIStream) finish() {
	if s.phase.terminal() {
		return
	}
	s.start()
	s.phase = finished
	s.writeChunkHead()
	s.quoted(`},"finish_reason":`, openAIFinishReason(s.stopReason, &s.notes))
	usage := openAIUsage(&s.usage)
	s.number(`}],"usage":{"prompt_tokens":`, usage.PromptTokens)
	s.number(`,"completion_tokens":`, usage.CompletionTokens)
	s.number(`,"total_tokens":`, usage.TotalTokens)
	s.number(`,"prompt_tokens_details":{"cached_tokens":`, usage.PromptTokensDetails.CachedTokens)
	s.buf = append(s.buf, "}}}\n\n"...)
	s.buf = append(s.buf, encodeSSE("", "[DONE]")...)
}

const bridgedBodyBufSize = 32 << 10

// BridgedBody 把上游响应体包成翻译后的响应体：读出来的是客户端协议，推送与记录都拿它。
type BridgedBody struct {
	src    io.ReadCloser
	stream Streamer
	out    []byte
	buf    []byte
	err    error
}

func NewBridgedBody(src io.ReadCloser, stream Streamer) *BridgedBody {
	return &BridgedBody{src: src, stream: stream}
}

func (b *BridgedBody) Notes() []Note { return b.stream.Notes() }

func (b *BridgedBody) Read(p []byte) (int, error) {
	for len(b.out) == 0 {
		if b.err != nil {
			return 0, b.err
		}
		if b.buf == nil {
			b.buf = make([]byte, bridgedBodyBufSize)
		}
		n, err := b.src.Read(b.buf)
		if n > 0 {
			chunk, writeErr := b.stream.Write(b.buf[:n])
			b.out = chunk
			if writeErr != nil {
				err = writeErr
			}
		}
		b.err = err
		if err == io.EOF {
			prefix := append([]byte(nil), b.out...)
			tail, closeErr := b.stream.Close()
			b.out = append(prefix, tail...)
			if closeErr != nil {
				b.err = closeErr
			}
		}
	}
	n := copy(p, b.out)
	b.out = b.out[n:]
	return n, nil
}

func (b *BridgedBody) Close() error { return b.src.Close() }

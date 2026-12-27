package service

import (
	"bytes"
	"errors"
	"strings"

	"github.com/atopos31/llmio/consts"
	"github.com/atopos31/llmio/privacy"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

type Before struct {
	prepared         *privacy.Body
	original         []byte
	plan             *privacy.Plan
	protected        bool
	Model            string
	Stream           bool
	clientUsage      bool // 客户端原始偏好，区别于网关为内部计量补写的 include_usage
	toolCall         bool
	structuredOutput bool
	image            bool
	SessionID        string
	// 转发时 body 可能已被协议转换改写，必须在解析时记录顶层 session_id 是否存在。
	hasSessionID bool
	raw          []byte
}

type Beforer func(data []byte) (*Before, error)

// ClearRaw 提前解除对原始请求体的引用，免得大 body 被日志协程持有到响应流结束。
func (b *Before) ClearRaw() {
	b.raw = nil
}

func takeFirst(dst *gjson.Result, value gjson.Result) {
	if !dst.Exists() {
		*dst = value
	}
}

func toolsPresent(tools gjson.Result) bool {
	// 非数组（对象/字符串等）在原实现里 Array() 返回单元素切片，视为“有”。
	return tools.Exists() && (!tools.IsArray() || tools.Get("#").Int() != 0)
}

func userImage(body string, messages gjson.Result, kind string) bool {
	if !strings.Contains(body, `"`+kind+`"`) {
		return false
	}
	var found bool
	messages.ForEach(func(_, message gjson.Result) bool {
		if message.Get("role").String() == "user" {
			message.Get("content").ForEach(func(_, part gjson.Result) bool {
				found = part.Get("type").String() == kind
				return !found
			})
		}
		return !found
	})
	return found
}

// NewBeforerGemini 的模型来自 URL 路径，不在 body 中。
func NewBeforerGemini(model string, stream bool) Beforer {
	return func(data []byte) (*Before, error) {
		if model == "" {
			return nil, errors.New("model is empty")
		}
		body := bytesToString(data)
		b := &Before{Model: model, Stream: stream, raw: data}
		var session, tools, contents gjson.Result
		seenMIME := map[[2]string]bool{}
		gjson.Parse(body).ForEach(func(key, value gjson.Result) bool {
			switch key.Str {
			case "session_id":
				takeFirst(&session, value)
			case "tools":
				takeFirst(&tools, value)
			case "toolConfig", "tool_config":
				b.toolCall = true
			case "contents":
				takeFirst(&contents, value)
			case "generationConfig", "generation_config", "config":
				b.structuredOutput = b.structuredOutput || geminiStructured(key.Str, value, seenMIME)
			}
			return true
		})
		b.SessionID, b.hasSessionID = strings.Clone(session.String()), session.Exists()
		b.toolCall = b.toolCall || toolsPresent(tools) && strings.Contains(body, `"tools"`)
		checkImage := strings.Contains(body, `"inlineData"`) || strings.Contains(body, `"inline_data"`) ||
			strings.Contains(body, `"fileData"`) || strings.Contains(body, `"file_data"`)
		checkTools := strings.Contains(contents.Raw, `"function`) || strings.Contains(contents.Raw, `\`)
		needParts := func() bool {
			return checkTools && !b.toolCall || checkImage && !b.image
		}
		if needParts() {
			contents.ForEach(func(_, content gjson.Result) bool {
				content.Get("parts").ForEach(func(_, part gjson.Result) bool {
					if checkTools && !b.toolCall {
						b.toolCall = part.Get("functionCall").Exists() || part.Get("function_call").Exists() ||
							part.Get("functionResponse").Exists() || part.Get("function_response").Exists()
					}
					if checkImage && !b.image {
						b.image = geminiImage(part, "inlineData", "inline_data") || geminiImage(part, "fileData", "file_data")
					}
					return needParts()
				})
				return needParts()
			})
		}
		return b, nil
	}
}

func geminiImage(part gjson.Result, camel, snake string) bool {
	data := part.Get(camel)
	if !data.Exists() {
		data = part.Get(snake)
	}
	if !data.Exists() {
		return false
	}
	mime := data.Get("mimeType").String()
	if mime == "" {
		mime = data.Get("mime_type").String()
	}
	return strings.HasPrefix(mime, "image/")
}

func geminiStructured(config string, value gjson.Result, seenMIME map[[2]string]bool) bool {
	if value.Get("responseJsonSchema").Exists() || value.Get("response_json_schema").Exists() {
		return true
	}
	for _, key := range []string{"responseMimeType", "response_mime_type"} {
		path := [2]string{config, key}
		if mime := value.Get(key); mime.Exists() && !seenMIME[path] {
			seenMIME[path] = true
			if strings.EqualFold(mime.Str, "application/json") {
				return true
			}
		}
	}
	return false
}

func BeforerOpenAI(data []byte) (*Before, error) {
	return beforeMessages(data, consts.StyleOpenAI)
}

func BeforerOpenAIRes(data []byte) (*Before, error) {
	return beforeMessages(data, consts.StyleOpenAIRes)
}

func BeforerAnthropic(data []byte) (*Before, error) {
	return beforeMessages(data, consts.StyleAnthropic)
}

func beforeMessages(data []byte, style string) (*Before, error) {
	body := bytesToString(data)
	b := &Before{raw: data}
	var tools, messages, input, format, usage gjson.Result
	var hasStreamOptions bool
	gjson.Parse(body).ForEach(func(key, value gjson.Result) bool {
		switch key.Str {
		case "model":
			b.Model = value.Str
		case "stream":
			b.Stream = value.Bool()
		case "session_id":
			b.SessionID, b.hasSessionID = value.Str, value.Exists()
		case "tools":
			takeFirst(&tools, value)
		case "messages":
			takeFirst(&messages, value)
		case "input":
			takeFirst(&input, value)
		case "text":
			takeFirst(&format, value.Get("format.type"))
		case "stream_options":
			hasStreamOptions = true
			takeFirst(&usage, value.Get("include_usage"))
		case "response_format":
			b.structuredOutput = true
		}
		return true
	})
	if b.Model == "" {
		return nil, errors.New("model is empty")
	}
	// Model/SessionID 来自 gjson 的 body 子串。不复制出来会让整个请求体跟着日志或缓存存活。
	b.Model, b.SessionID = strings.Clone(b.Model), strings.Clone(b.SessionID)
	b.toolCall = toolsPresent(tools) && (style == consts.StyleOpenAI || strings.Contains(body, `"tools"`))
	switch style {
	case consts.StyleOpenAI:
		b.clientUsage = b.Stream && usage.Bool()
		if b.Stream && !b.clientUsage {
			// 隐私策略可能在预处理之后才启用。限制容量，保证原始 JSON 始终可校验。
			updated, err := setIncludeUsage(data[:len(data):len(data)], hasStreamOptions)
			if err != nil {
				return nil, err
			}
			b.raw = updated
		}
		b.image = userImage(body, messages, "image_url")
	case consts.StyleOpenAIRes:
		b.structuredOutput = format.Str == "json_schema"
		b.image = userImage(body, input, "input_image")
	case consts.StyleAnthropic:
		b.structuredOutput = b.toolCall
		b.image = userImage(body, messages, "image")
	}
	return b, nil
}

// 已有 stream_options 时合并子键，保留客户端设置的其他选项。
func setIncludeUsage(data []byte, hasStreamOptions bool) ([]byte, error) {
	if !hasStreamOptions {
		if out := appendStreamOptions(data); out != nil {
			return out, nil
		}
	}
	return sjson.SetBytes(data, "stream_options.include_usage", true)
}

// 容量足够时原地插入，调用方若需保留原始数据必须先限制切片容量。
func appendStreamOptions(data []byte) []byte {
	const space = " \t\r\n"
	trimmed := bytes.TrimRight(data, space)
	object := bytes.TrimLeft(trimmed, space)
	if len(object) < 3 || object[0] != '{' || object[len(object)-1] != '}' ||
		len(bytes.TrimLeft(object[1:len(object)-1], space)) == 0 {
		return nil
	}
	const key = `,"stream_options":{"include_usage":true}`
	pos := len(trimmed) - 1
	need := len(data) + len(key)
	var out []byte
	if cap(data) < need {
		out = make([]byte, need)
		copy(out, data[:pos])
	} else {
		out = data[:need]
	}
	copy(out[pos+len(key):], data[pos:])
	copy(out[pos:], key)
	return out
}

func BeforerOpenAIDecisions(data []byte) (*Before, error) {
	if !gjson.ValidBytes(data) {
		return nil, errors.New("invalid JSON")
	}
	root := gjson.Parse(bytesToString(data))
	model := root.Get("model")
	if model.Type != gjson.String || model.Str == "" {
		return nil, errors.New("model must be a non-empty string")
	}
	input := root.Get("input")
	if input.Type != gjson.String && !input.IsArray() {
		return nil, errors.New("input must be a string or an array")
	}
	questions := root.Get("questions")
	count := questions.Get("#").Int()
	if !questions.IsArray() || count < 1 || count > 400 {
		return nil, errors.New("questions must be an array of 1 to 400 questions")
	}
	if root.Get("stream").Exists() {
		return nil, errors.New("stream is not supported for decisions")
	}
	session := root.Get("session_id")
	before := &Before{Model: strings.Clone(model.Str), SessionID: strings.Clone(session.Str), hasSessionID: session.Exists(), raw: data}
	// Only image parts are routing signals; arbitrary input_json evidence can
	// itself contain keys like "type": "input_image".
	if bytes.Contains(data, []byte(`"input_image"`)) {
		input.ForEach(func(_, item gjson.Result) bool {
			before.image = item.Get(`content.#(type=="input_image")`).Exists() || item.Get(`output.#(type=="input_image")`).Exists()
			return !before.image
		})
		if !before.image {
			before.image = questions.Get(`#(instructions.#(type=="input_image"))`).Exists()
		}
	}
	return before, nil
}

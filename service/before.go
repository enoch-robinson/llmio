package service

import (
	"bytes"
	"errors"
	"strings"

	"github.com/atopos31/llmio/privacy"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

// 请求体里判定各能力标记所需的键名，以 `"key"` 形式预编码。
//
// 这些判定（tools / response_format / image_url / session_id）在**每个**聊天
// 请求上都要跑一遍，而请求体动辄几十 KB。gjson.GetBytes 每次都要从头扫一遍
// 整个对象，并且把命中路径的整段 raw 复制成字符串——`messages` 一次就是整包
// 拷贝。绝大多数请求既没有工具、没有结构化输出、也没有图片，于是绝大部分扫描
// 与拷贝都是白做的。
//
// 先用 bytes.Contains 做子串预筛，命中才交给 gjson 解析：键在 JSON 里必然以
// `"key"` 的形式出现，所以不会漏判；值里恰好出现这个词只会多一次无害的扫描。
// 与 process.go 里对 SSE chunk 做 error/usage 预筛是同一套思路。
var (
	jsonToolsKey          = []byte(`"tools"`)
	jsonResponseFormatKey = []byte(`"response_format"`)
	jsonSessionIDKey      = []byte(`"session_id"`)
	jsonImageURLKey       = []byte(`"image_url"`)
	jsonImageKey          = []byte(`"image"`)
	jsonInputImageKey     = []byte(`"input_image"`)
	jsonInlineDataKey     = []byte(`"inlineData"`)
	jsonInlineDataSnake   = []byte(`"inline_data"`)
	jsonFileDataKey       = []byte(`"fileData"`)
	jsonFileDataSnake     = []byte(`"file_data"`)
)

// hasKey 报告请求体里是否出现过 key（含引号的预编码形式）。
func hasKey(data, key []byte) bool { return bytes.Contains(data, key) }

// toolsPresent 判定 tools 字段是否是一个非空集合。
//
// 与 `len(tools.Array()) != 0` 等价，但 Array() 会把整个工具数组物化成一个
// []gjson.Result（每个工具一条），这里只数元素个数，不分配。
func toolsPresent(data []byte) bool {
	if !hasKey(data, jsonToolsKey) {
		return false
	}
	tools := gjson.GetBytes(data, "tools")
	if !tools.Exists() {
		return false
	}
	// 非数组（对象/字符串等）在原实现里 Array() 返回单元素切片，视为“有”。
	return !tools.IsArray() || tools.Get("#").Int() != 0
}

// sessionIDFrom 提取 session_id；键不存在时不做整包扫描。返回空串与原地相同。
func sessionIDFrom(data []byte) string {
	if !hasKey(data, jsonSessionIDKey) {
		return ""
	}
	return gjson.GetBytes(data, "session_id").String()
}

// openAIMessagesHaveImage 扫 OpenAI messages，判定是否存在 image_url 内容块。
func openAIMessagesHaveImage(data []byte) bool {
	image := false
	gjson.GetBytes(data, "messages").ForEach(func(_, value gjson.Result) bool {
		if image {
			return false
		}
		if value.Get("role").String() == "user" {
			value.Get("content").ForEach(func(_, content gjson.Result) bool {
				if content.Get("type").String() == "image_url" {
					image = true
					return false
				}
				return true
			})
		}
		return true
	})
	return image
}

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
	// hasSessionID 记录请求体顶层是否真的有 session_id 键（与
	// gjson.GetBytes(data,"session_id").Exists() 同义）。
	//
	// 它是给 buildUpstreamBody 用的：删除 session_id 之前的那次存在性检查
	// 会在 32 MB body 上扫 6 ms，而顶层解析本来就要遍历一遍 body，顺手记下来
	// 就省掉了每次转发/自愈重发的重复扫描。布尔值必须在解析时定下——转发时
	// 拿到的 body 可能已被协议转换改写，不能再回头判断。
	hasSessionID bool
	raw          []byte
}

type Beforer func(data []byte) (*Before, error)

// ClearRaw 提前解除对原始请求体的引用，免得大 body 被日志协程持有到响应流结束。
func (b *Before) ClearRaw() {
	b.raw = nil
}

// NewBeforerGemini 返回一个与现有 pre-processor 风格一致的 Gemini 解析器。
// 注意：Gemini 模型来自 URL 路径，不在 body 中。
func NewBeforerGemini(model string, stream bool) Beforer {
	return func(data []byte) (*Before, error) {
		if model == "" {
			return nil, errors.New("model is empty")
		}

		var toolCall bool
		if toolsPresent(data) {
			toolCall = true
		}
		if gjson.GetBytes(data, "toolConfig").Exists() || gjson.GetBytes(data, "tool_config").Exists() {
			toolCall = true
		}
		if !toolCall {
			gjson.GetBytes(data, "contents").ForEach(func(_, content gjson.Result) bool {
				if toolCall {
					return false
				}
				content.Get("parts").ForEach(func(_, part gjson.Result) bool {
					if part.Get("functionCall").Exists() || part.Get("function_call").Exists() ||
						part.Get("functionResponse").Exists() || part.Get("function_response").Exists() {
						toolCall = true
						return false
					}
					return true
				})
				return true
			})
		}

		var structuredOutput bool
		if gjson.GetBytes(data, "generationConfig.responseJsonSchema").Exists() ||
			gjson.GetBytes(data, "generationConfig.response_json_schema").Exists() ||
			gjson.GetBytes(data, "generation_config.responseJsonSchema").Exists() ||
			gjson.GetBytes(data, "generation_config.response_json_schema").Exists() ||
			gjson.GetBytes(data, "config.responseJsonSchema").Exists() ||
			gjson.GetBytes(data, "config.response_json_schema").Exists() {
			structuredOutput = true
		}
		if strings.EqualFold(gjson.GetBytes(data, "generationConfig.responseMimeType").String(), "application/json") ||
			strings.EqualFold(gjson.GetBytes(data, "generationConfig.response_mime_type").String(), "application/json") ||
			strings.EqualFold(gjson.GetBytes(data, "generation_config.responseMimeType").String(), "application/json") ||
			strings.EqualFold(gjson.GetBytes(data, "generation_config.response_mime_type").String(), "application/json") ||
			strings.EqualFold(gjson.GetBytes(data, "config.responseMimeType").String(), "application/json") ||
			strings.EqualFold(gjson.GetBytes(data, "config.response_mime_type").String(), "application/json") {
			structuredOutput = true
		}

		var image bool
		if bytes.Contains(data, jsonInlineDataKey) || bytes.Contains(data, jsonInlineDataSnake) ||
			bytes.Contains(data, jsonFileDataKey) || bytes.Contains(data, jsonFileDataSnake) {
			gjson.GetBytes(data, "contents").ForEach(func(_, content gjson.Result) bool {
				if image {
					return false
				}
				content.Get("parts").ForEach(func(_, part gjson.Result) bool {
					if image {
						return false
					}

					// 支持 camelCase 与 snake_case 两种字段命名
					inlineData := part.Get("inlineData")
					if !inlineData.Exists() {
						inlineData = part.Get("inline_data")
					}
					if inlineData.Exists() {
						mimeType := inlineData.Get("mimeType").String()
						if mimeType == "" {
							mimeType = inlineData.Get("mime_type").String()
						}
						if strings.HasPrefix(mimeType, "image/") {
							image = true
							return false
						}
					}

					fileData := part.Get("fileData")
					if !fileData.Exists() {
						fileData = part.Get("file_data")
					}
					if fileData.Exists() {
						mimeType := fileData.Get("mimeType").String()
						if mimeType == "" {
							mimeType = fileData.Get("mime_type").String()
						}
						if strings.HasPrefix(mimeType, "image/") {
							image = true
							return false
						}
					}
					return true
				})
				return true
			})
		}

		session := gjson.GetBytes(data, "session_id")
		return &Before{
			Model:            model,
			Stream:           stream,
			toolCall:         toolCall,
			structuredOutput: structuredOutput,
			image:            image,
			SessionID:        strings.Clone(session.String()),
			hasSessionID:     session.Exists(),
			raw:              data,
		}, nil
	}
}

func BeforerOpenAI(data []byte) (*Before, error) {
	// 一次顶层 ForEach 同时取 model / stream / session_id / response_format / tools。
	//
	// 旧实现在解析之外还散着 4~5 次 bytes.Contains 预筛 + 一次 stream_options 预筛，
	// 每个都要把整段 body 扫一遍——64KB 请求体上这些预筛占了解析阶段 80% 以上的时间，
	// 比真正的 gjson 解析还贵。顶层键已经在这一遍里拿到，预筛应声消失。
	//
	// 解析用 bytesToString 的零拷贝视图：gjson.ParseBytes 每次都会把整段 body 复制
	// 一份（见 zerocopy.go），而 64KB 上这一步比解析本身还贵。取到的字符串都是暂用值，
	// 不会越出 data 的生命周期。
	root := gjson.Parse(bytesToString(data))
	var model, sessionID string
	var stream, hasTools, hasStreamOptions, hasResponseFormat, hasSessionID bool
	root.ForEach(func(key, value gjson.Result) bool {
		switch key.Str {
		case "model":
			model = value.Str
		case "stream":
			stream = value.Bool()
		case "session_id":
			sessionID = value.Str
			hasSessionID = value.Exists()
		case "tools":
			hasTools = true
		case "stream_options":
			hasStreamOptions = true
		case "response_format":
			hasResponseFormat = true
		}
		return true
	})
	if model == "" {
		return nil, errors.New("model is empty")
	}
	clientUsage := stream && hasStreamOptions && gjson.GetBytes(data, "stream_options.include_usage").Bool()
	if stream {
		// 为 processTee 记录 usage 添加选项 PS:很多客户端只会开启 stream 而不会开启 include_usage
		//
		// 写子键而不是整个 stream_options：后者会把客户端同时设的其它选项
		// （如 include_obfuscation）整块冲掉。
		//
		// 客户端已经设成 true 时跳过这次整包拷贝；hasStreamOptions 来自上面那一遍，
		// 只有真有这个键时才去读它。
		if !clientUsage {
			// 隐私策略可能在预处理之后才启用。限制容量，保证原始 JSON 始终可校验。
			newData, err := setIncludeUsage(data[:len(data):len(data)], hasStreamOptions)
			if err != nil {
				return nil, err
			}
			data = newData
		}
	}
	// tools 只看"是不是非空集合"：值是数组时为空数组不算，其余形状照旧算有。
	var toolCall bool
	if hasTools {
		tools := gjson.GetBytes(data, "tools")
		toolCall = tools.Exists() && (!tools.IsArray() || tools.Get("#").Int() != 0)
	}
	var structuredOutput bool
	if hasResponseFormat && gjson.GetBytes(data, "response_format").Exists() {
		structuredOutput = true
	}
	var image bool
	// image 的预筛仍需要：它是一条贯穿 messages 的深层扫描，远超一次线性 Contains。
	if hasKey(data, jsonImageURLKey) {
		image = openAIMessagesHaveImage(data)
	}
	return &Before{
		// Model/SessionID 来自 gjson 的 body 子串。不复制出来的话，Go 字符串会
		// 让整个请求体（可达 32 MB）跟着 ChatLog/路由缓存一起存活，ClearRaw 也救不回来。
		Model:            strings.Clone(model),
		Stream:           stream,
		clientUsage:      clientUsage,
		toolCall:         toolCall,
		structuredOutput: structuredOutput,
		image:            image,
		SessionID:        strings.Clone(sessionID),
		hasSessionID:     hasSessionID,
		raw:              data,
	}, nil
}

// setIncludeUsage 把 stream_options.include_usage=true 写进请求体。
//
// 走两条路，取决于客户端是否已有 stream_options：
//   - 没有（绝大多数）：直接在末尾补一个键。省掉 sjson 的整包重编码（64KB 实测
//     约 24µs 与一次 74KB 分配），输出是合法 JSON，只是键序与原实现不同——请求体
//     的键序对上游没有语义。
//   - 已有：交给 sjson 合并进那个对象，以免出现重复键（重复键在不同上游行为不一）。
func setIncludeUsage(data []byte, hasStreamOptions bool) ([]byte, error) {
	if !hasStreamOptions {
		if out := appendStreamOptions(data); out != nil {
			return out, nil
		}
	}
	return sjson.SetBytes(data, "stream_options.include_usage", true)
}

// appendStreamOptions 在 JSON 对象末尾追加 `,"stream_options":{"include_usage":true}`。
//
// 只在 data 是非空对象（去掉尾部空白后以 '}' 结尾）、且 '{' 之后确有成员（不是 `{}`）
// 时调用；否则返回 nil 让调用方退回 sjson。请求体已经过 model 解析，正常情况下一定
// 是带成员的对象——空对象 `{}` 会被 model 检查挡在前面，这里只是防御。
func appendStreamOptions(data []byte) []byte {
	end := len(data)
	for end > 0 && (data[end-1] == ' ' || data[end-1] == '\t' || data[end-1] == '\n' || data[end-1] == '\r') {
		end--
	}
	if end == 0 || data[end-1] != '}' {
		return nil
	}
	// 找到开头（跳过前导空白）并确认 '}' 之前不是 '{'，否则补逗号会产生非法 JSON。
	head := 0
	for head < end && (data[head] == ' ' || data[head] == '\t' || data[head] == '\n' || data[head] == '\r') {
		head++
	}
	if head >= end-1 || data[head] != '{' {
		return nil
	}
	// 空对象（`{}`、`{  }`）同样不能补逗号：`{, ...}` 不是合法 JSON。
	// 扫描在第一个非空白字节处停下，正常请求体（`{"model":...`）只走一步。
	i := head + 1
	for i < end-1 && (data[i] == ' ' || data[i] == '\t' || data[i] == '\n' || data[i] == '\r') {
		i++
	}
	if i >= end-1 {
		return nil
	}
	const key = `,"stream_options":{"include_usage":true}`
	// 新文档 = 原 '}' 之前的内容 + key + '}' + 原 '}' 之后的尾部空白。
	// 长度与"新建切片再 append"完全一致，只是多了一条容量足够时原地插入的快路径。
	need := end - 1 + len(key) + 1 + len(data) - end

	// 容量不够（或调用方要求保留原始数据）：一次性分配精确容量。
	// 容量够且允许原地：把尾部空白右移、原地写入 key 与新的 '}'。
	//
	// 原地写的**所有权前提**：调用方在拿到返回值后不再使用传入的 data（尤其是
	// 不能再按原长度把它当成完整 JSON——原末尾的 '}' 已被逗号覆盖）。
	// BeforerOpenAI 不拥有原始请求，因此预先限制切片容量。
	//
	// 语义与"新建切片再 append"逐字节相同：原 '}' 之前的内容 + key + '}' + 尾部空白。
	if cap(data) < need {
		out := make([]byte, 0, need)
		out = append(out, data[:end-1]...)
		out = append(out, key...)
		out = append(out, '}')
		out = append(out, data[end:]...)
		return out
	}

	tail := len(data) - end
	data = data[:need]
	copy(data[end-1+len(key)+1:], data[end:end+tail])
	copy(data[end-1:], key)
	data[end-1+len(key)] = '}'
	return data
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
	if hasKey(data, jsonInputImageKey) {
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

func BeforerOpenAIRes(data []byte) (*Before, error) {
	root := gjson.Parse(bytesToString(data))
	var model, sessionID string
	var stream, hasSessionID bool
	root.ForEach(func(key, value gjson.Result) bool {
		switch key.Str {
		case "model":
			model = value.Str
		case "stream":
			stream = value.Bool()
		case "session_id":
			sessionID = value.Str
			hasSessionID = value.Exists()
		}
		return true
	})
	if model == "" {
		return nil, errors.New("model is empty")
	}
	var toolCall bool
	if toolsPresent(data) {
		toolCall = true
	}
	var structuredOutput bool
	if root.Get("text.format.type").Str == "json_schema" {
		structuredOutput = true
	}
	var image bool
	if hasKey(data, jsonInputImageKey) {
		root.Get("input").ForEach(func(_, value gjson.Result) bool {
			if image {
				return false
			}
			if value.Get("role").String() == "user" {
				value.Get("content").ForEach(func(_, value gjson.Result) bool {
					if value.Get("type").String() == "input_image" {
						image = true
						return false
					}
					return true
				})
			}
			return true
		})
	}
	return &Before{
		// Model/SessionID 来自 gjson 的 body 子串。不复制出来的话，Go 字符串会
		// 让整个请求体（可达 32 MB）跟着 ChatLog/路由缓存一起存活，ClearRaw 也救不回来。
		Model:            strings.Clone(model),
		Stream:           stream,
		toolCall:         toolCall,
		structuredOutput: structuredOutput,
		image:            image,
		SessionID:        strings.Clone(sessionID),
		hasSessionID:     hasSessionID,
		raw:              data,
	}, nil
}

func BeforerAnthropic(data []byte) (*Before, error) {
	root := gjson.Parse(bytesToString(data))
	var model, sessionID string
	var stream, hasSessionID bool
	root.ForEach(func(key, value gjson.Result) bool {
		switch key.Str {
		case "model":
			model = value.Str
		case "stream":
			stream = value.Bool()
		case "session_id":
			sessionID = value.Str
			hasSessionID = value.Exists()
		}
		return true
	})
	if model == "" {
		return nil, errors.New("model is empty")
	}
	var toolCall bool
	if toolsPresent(data) {
		toolCall = true
	}
	var image bool
	if hasKey(data, jsonImageKey) {
		root.Get("messages").ForEach(func(_, value gjson.Result) bool {
			if image {
				return false
			}
			if value.Get("role").String() == "user" {
				value.Get("content").ForEach(func(_, value gjson.Result) bool {
					if value.Get("type").String() == "image" {
						image = true
						return false
					}
					return true
				})
			}
			return true
		})
	}
	return &Before{
		Model:            strings.Clone(model),
		Stream:           stream,
		toolCall:         toolCall,
		structuredOutput: toolCall,
		image:            image,
		SessionID:        strings.Clone(sessionID),
		hasSessionID:     hasSessionID,
		raw:              data,
	}, nil
}

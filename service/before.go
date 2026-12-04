package service

import (
	"bytes"
	"errors"
	"strings"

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
	Model            string
	Stream           bool
	toolCall         bool
	structuredOutput bool
	image            bool
	SessionID        string
	raw              []byte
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

		return &Before{
			Model:            model,
			Stream:           stream,
			toolCall:         toolCall,
			structuredOutput: structuredOutput,
			image:            image,
			SessionID:        gjson.GetBytes(data, "session_id").String(),
			raw:              data,
		}, nil
	}
}

func BeforerOpenAI(data []byte) (*Before, error) {
	model := gjson.GetBytes(data, "model").String()
	if model == "" {
		return nil, errors.New("model is empty")
	}
	stream := gjson.GetBytes(data, "stream").Bool()
	if stream {
		// 为 processTee 记录 usage 添加选项 PS:很多客户端只会开启 stream 而不会开启 include_usage
		//
		// 写子键而不是整个 stream_options：后者会把客户端同时设的其它选项
		// （如 include_obfuscation）整块冲掉。
		//
		// 客户端已经设成 true 时跳过这次整包拷贝：只需一次子串预筛（键必以
		// "stream_options" 字样出现），命中再读这个键确认。sjson 无论改没改都要
		// 重编码整个 body，省掉的是那一次分配与拷贝——这是每个流式请求的必经之路。
		if !includeUsageAlreadySet(data) {
			newData, err := sjson.SetBytes(data, "stream_options.include_usage", true)
			if err != nil {
				return nil, err
			}
			data = newData
		}
	}
	var toolCall bool
	if toolsPresent(data) {
		toolCall = true
	}
	var structuredOutput bool
	if hasKey(data, jsonResponseFormatKey) && gjson.GetBytes(data, "response_format").Exists() {
		structuredOutput = true
	}
	var image bool
	if hasKey(data, jsonImageURLKey) {
		image = openAIMessagesHaveImage(data)
	}
	return &Before{
		Model:            model,
		Stream:           stream,
		toolCall:         toolCall,
		structuredOutput: structuredOutput,
		image:            image,
		SessionID:        sessionIDFrom(data),
		raw:              data,
	}, nil
}

// includeUsageAlreadySet 报告客户端是否已经显式开启 stream_options.include_usage。
//
// 只在 body 里出现 "stream_options" 时才解析：客户端完全没写这个字段是常态，
// 那种情况下直接返回 false，调用方省掉一次整包拷贝。
func includeUsageAlreadySet(data []byte) bool {
	if !bytes.Contains(data, []byte(`"stream_options"`)) {
		return false
	}
	return gjson.GetBytes(data, "stream_options.include_usage").Bool()
}

func BeforerOpenAIRes(data []byte) (*Before, error) {
	model := gjson.GetBytes(data, "model").String()
	if model == "" {
		return nil, errors.New("model is empty")
	}
	stream := gjson.GetBytes(data, "stream").Bool()
	var toolCall bool
	if toolsPresent(data) {
		toolCall = true
	}
	var structuredOutput bool
	if gjson.GetBytes(data, "text.format.type").String() == "json_schema" {
		structuredOutput = true
	}
	var image bool
	if hasKey(data, jsonInputImageKey) {
		gjson.GetBytes(data, "input").ForEach(func(_, value gjson.Result) bool {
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
		Model:            model,
		Stream:           stream,
		toolCall:         toolCall,
		structuredOutput: structuredOutput,
		image:            image,
		SessionID:        sessionIDFrom(data),
		raw:              data,
	}, nil
}

func BeforerAnthropic(data []byte) (*Before, error) {
	model := gjson.GetBytes(data, "model").String()
	if model == "" {
		return nil, errors.New("model is empty")
	}
	stream := gjson.GetBytes(data, "stream").Bool()
	var toolCall bool
	if toolsPresent(data) {
		toolCall = true
	}
	var image bool
	if hasKey(data, jsonImageKey) {
		gjson.GetBytes(data, "messages").ForEach(func(_, value gjson.Result) bool {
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
		Model:            model,
		Stream:           stream,
		toolCall:         toolCall,
		structuredOutput: toolCall,
		image:            image,
		SessionID:        sessionIDFrom(data),
		raw:              data,
	}, nil
}

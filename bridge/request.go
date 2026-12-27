package bridge

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
)

// OpenAIRequestToAnthropic 把一份 Chat Completions 请求体翻成 Messages 请求体的形状。
func OpenAIRequestToAnthropic(raw []byte, opt Options) ([]byte, []Note, error) {
	var req OpenAIRequest
	if err := json.Unmarshal(raw, &req); err != nil {
		return nil, nil, &Unsupported{Field: "body", Reason: "not a JSON chat completions request: " + err.Error()}
	}
	if err := rejectUnsupportedOpenAIFields(&req); err != nil {
		return nil, nil, err
	}

	var notes []Note
	out := AnthropicRequest{
		Model:         req.Model,
		Temperature:   req.Temperature,
		TopP:          req.TopP,
		TopK:          req.TopK,
		Stream:        req.Stream,
		MaxTokens:     anthropicMaxTokens(&req, opt, &notes),
		StopSequences: parseOpenAIStop(req.Stop),
	}

	var err error
	out.OutputConfig, err = openAIResponseFormatToOutputConfig(req.ResponseFormat)
	if err != nil {
		return nil, nil, err
	}
	if out.OutputConfig != nil {
		notes = append(notes, NoteTranslatedOutputFormat)
	}

	tools, err := anthropicTools(req.Tools, &notes)
	if err != nil {
		return nil, nil, err
	}
	choice, dropTools, err := anthropicToolChoice(req.ToolChoice)
	if err != nil {
		return nil, nil, err
	}
	if !dropTools {
		out.Tools, out.ToolChoice = tools, choice
	}
	if req.Seed != nil {
		notes = append(notes, NoteDroppedSeed)
	}
	if req.User != "" {
		notes = append(notes, NoteDroppedUser)
	}

	system, messages, err := openAIMessagesToAnthropic(req.Messages, &notes)
	if err != nil {
		return nil, nil, err
	}
	if system != "" {
		out.System = stringJSON(system)
	}
	out.Messages = messages

	return translatedJSON(out, notes)
}

// rejectUnsupportedOpenAIFields 挑出"改了就不是调用方要的东西"的字段。
//
// 判据是**调用方能否从响应里发现差别**（docs/protocol-bridge.md §2）：
// n=4 少给三份、要 JSON 保证却拿不到，都是看得见的；而值为 0 的惩罚项、
// false 的 logprobs 是默认值，等价于没写。
func rejectUnsupportedOpenAIFields(req *OpenAIRequest) error {
	switch {
	case req.N != nil && *req.N > 1:
		return &Unsupported{Field: "n", Reason: "the upstream returns a single choice"}
	case req.PresencePenalty != nil && *req.PresencePenalty != 0:
		return &Unsupported{Field: "presence_penalty", Reason: "the upstream has no penalty parameters"}
	case req.FrequencyPenalty != nil && *req.FrequencyPenalty != 0:
		return &Unsupported{Field: "frequency_penalty", Reason: "the upstream has no penalty parameters"}
	case req.Logprobs != nil && *req.Logprobs:
		return &Unsupported{Field: "logprobs", Reason: "the upstream does not return token log probabilities"}
	case req.TopLogprobs != nil && *req.TopLogprobs > 0:
		return &Unsupported{Field: "top_logprobs", Reason: "the upstream does not return token log probabilities"}
	}
	return nil
}

//	json_schema → {"format":{"type":"json_schema","schema": <schema 原样搬运>}}
//	json_object → {"format":{"type":"json_schema","schema":{"type":"object"}}}
//	              （合成"任意 JSON 对象"——官方文档只记档了 json_schema 一档，
//	               不依赖未核实的 json 档形状）
//
// json_schema.name 是 OpenAI 侧的标识、strict 由 Anthropic 侧默认严格，都不翻译。
func openAIResponseFormatToOutputConfig(rf *OpenAIResponseFormat) (json.RawMessage, error) {
	if rf == nil {
		return nil, nil
	}
	var schema json.RawMessage
	switch rf.Type {
	case "json_schema":
		if rf.JsonSchema == nil || len(rf.JsonSchema.Schema) == 0 {
			return nil, &Unsupported{Field: "response_format.json_schema", Reason: "json_schema without a schema"}
		}
		schema = rf.JsonSchema.Schema
	case "json_object":
		schema = json.RawMessage(`{"type":"object"}`)
	case "", "text":
		return nil, nil
	default:
		return nil, &Unsupported{Field: "response_format", Reason: fmt.Sprintf("unsupported response_format type %q", rf.Type)}
	}
	body, err := json.Marshal(map[string]any{
		"format": map[string]any{"type": "json_schema", "schema": schema},
	})
	if err != nil {
		return nil, &Unsupported{Field: "response_format", Reason: err.Error()}
	}
	return body, nil
}

func anthropicMaxTokens(req *OpenAIRequest, opt Options, notes *[]Note) int {
	// max_completion_tokens 是 max_tokens 的新名字，两者都在时新的优先
	for _, limit := range []*int{req.MaxCompletionTokens, req.MaxTokens} {
		if limit != nil && *limit > 0 {
			return *limit
		}
	}
	*notes = append(*notes, NoteDefaultedMaxTokens)
	return opt.maxTokens()
}

// parseOpenAIStop 解析 stop：协议允许字符串或字符串数组。
func parseOpenAIStop(raw json.RawMessage) []string {
	if len(raw) == 0 {
		return nil
	}
	var list []string
	if err := json.Unmarshal(raw, &list); err == nil {
		return list
	}
	var one string
	if err := json.Unmarshal(raw, &one); err == nil && one != "" {
		return []string{one}
	}
	return nil
}

func toolInputSchema(schema json.RawMessage, notes *[]Note) json.RawMessage {
	if len(schema) > 0 && string(schema) != "null" {
		return schema
	}
	// input_schema 是必填；不填上游直接 400，补一个空对象 Schema 更诚实
	*notes = append(*notes, NoteDefaultedInputSchema)
	return json.RawMessage(`{"type":"object","properties":{}}`)
}

// anthropicTools 搬运工具声明。parameters 是 JSON Schema，只搬运不解析。
func anthropicTools(tools []OpenAITool, notes *[]Note) ([]AnthropicTool, error) {
	out := make([]AnthropicTool, 0, len(tools))
	for i, t := range tools {
		if t.Type != "" && t.Type != "function" {
			// 服务端内置工具（web_search 之类）在两边是两套东西，名字一样用途不同
			return nil, &Unsupported{
				Field:  fmt.Sprintf("tools[%d].type", i),
				Reason: fmt.Sprintf("only function tools can be bridged, got %q", t.Type),
			}
		}
		item := AnthropicTool{
			Name:        t.Function.Name,
			Description: t.Function.Description,
			InputSchema: toolInputSchema(t.Function.Parameters, notes),
		}
		if t.Function.Strict != nil {
			*notes = append(*notes, NoteDroppedToolStrict)
		}
		out = append(out, item)
	}
	return out, nil
}

// anthropicToolChoice 转换工具选择。第二个返回值表示"应当整个丢掉 tools"。
func anthropicToolChoice(raw json.RawMessage) (*AnthropicToolChoice, bool, error) {
	if len(raw) == 0 {
		return nil, false, nil
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		switch s {
		case "auto":
			return &AnthropicToolChoice{Type: "auto"}, false, nil
		case "required":
			return &AnthropicToolChoice{Type: "any"}, false, nil
		case "none":
			return nil, true, nil
		default:
			// 猜错会改变工具行为，属于可观测差异，不猜
			return nil, false, &Unsupported{Field: "tool_choice", Reason: fmt.Sprintf("unknown value %q", s)}
		}
	}
	var obj struct {
		Type     string `json:"type"`
		Function struct {
			Name string `json:"name"`
		} `json:"function"`
	}
	if err := json.Unmarshal(raw, &obj); err != nil || obj.Type != "function" || obj.Function.Name == "" {
		return nil, false, &Unsupported{Field: "tool_choice", Reason: "unrecognized shape"}
	}
	return &AnthropicToolChoice{Type: "tool", Name: obj.Function.Name}, false, nil
}

func openAIMessagesToAnthropic(msgs []OpenAIMessage, notes *[]Note) (string, []AnthropicMessage, error) {
	var system []string
	turns := make([]AnthropicMessage, 0, len(msgs))
	var dropped, reordered bool
	for i, m := range msgs {
		if m.Name != "" {
			*notes = append(*notes, NoteDroppedMessageName)
		}
		role := m.Role
		var blocks []AnthropicBlock
		var err error
		switch role {
		case "system", "developer":
			text, err := openAITextContent(i, m.Content)
			if err != nil {
				return "", nil, err
			}
			if strings.TrimSpace(text) != "" {
				system = append(system, text)
			}
			continue
		case "user", "tool":
			role = "user"
			blocks, err = openAIUserBlocks(i, m, notes)
		case "assistant":
			blocks, err = openAIAssistantBlocks(i, m)
		default:
			err = &Unsupported{Field: fmt.Sprintf("messages[%d].role", i), Reason: fmt.Sprintf("unknown role %q", role)}
		}
		if err != nil {
			return "", nil, err
		}
		if len(blocks) == 0 {
			dropped = true
			continue
		}
		if n := len(turns); n > 0 && turns[n-1].Role == role {
			last := &turns[n-1]
			if m.Role == "tool" && last.Content[0].Type != blockToolResult {
				reordered = true
			}
			last.Content = append(last.Content, blocks...)
		} else {
			turns = append(turns, AnthropicMessage{Role: role, Content: blocks})
		}
	}
	if dropped {
		*notes = append(*notes, NoteDroppedEmptyMessage)
	}
	if reordered {
		*notes = append(*notes, NoteReorderedToolResult)
	}
	turns = pairToolResults(turns, notes)
	if len(turns) == 0 {
		return "", nil, &Unsupported{Field: "messages", Reason: "no messages left after conversion"}
	}
	if turns[0].Role != "user" {
		return "", nil, &Unsupported{Field: "messages[0].role", Reason: "the upstream requires the first message to be a user message"}
	}
	return strings.Join(system, "\n\n"), turns, nil
}

// pairToolResults 让每个 tool_use 都有 tool_result，并丢掉没有对应 tool_use 的孤儿结果。
//
// OpenAI 两种都允许（悬空调用、孤儿结果），Anthropic 两种都拒。补的那条结果带
// is_error:true 与一句说明——模型读到的是"这个工具没返回"，而不是一个编出来的成功结果。
func pairToolResults(turns []AnthropicMessage, notes *[]Note) []AnthropicMessage {
	out := turns[:0]
	var open []string
	for _, turn := range turns {
		if turn.Role == "assistant" {
			for _, block := range turn.Content {
				if block.Type == blockToolUse {
					open = append(open, block.ID)
				}
			}
			out = append(out, turn)
			continue
		}
		var results []AnthropicBlock
		rest := turn.Content[:0]
		for _, b := range turn.Content {
			if b.Type != blockToolResult {
				rest = append(rest, b)
				continue
			}
			if i := slices.Index(open, b.ToolUseID); i >= 0 {
				open = slices.Delete(open, i, i+1)
				results = append(results, b)
			} else {
				*notes = append(*notes, NoteDroppedOrphanToolResult)
			}
		}
		if len(open) > 0 {
			results = append(syntheticToolResults(open, notes), results...)
			open = nil
		}
		if len(results) > 0 {
			rest = append(results, rest...)
		}
		if len(rest) == 0 {
			*notes = append(*notes, NoteDroppedEmptyMessage)
			continue
		}
		out = append(out, AnthropicMessage{Role: "user", Content: rest})
	}
	if len(open) > 0 {
		out = append(out, AnthropicMessage{Role: "user", Content: syntheticToolResults(open, notes)})
	}
	return out
}

func syntheticToolResults(ids []string, notes *[]Note) []AnthropicBlock {
	*notes = append(*notes, NoteFilledMissingToolResult)
	blocks := make([]AnthropicBlock, 0, len(ids))
	for _, id := range ids {
		blocks = append(blocks, AnthropicBlock{
			Type:      blockToolResult,
			ToolUseID: id,
			Content:   stringJSON("The tool call was not answered; treat it as failed."),
			IsError:   new(true),
		})
	}
	return blocks
}

func openAIUserBlocks(index int, m OpenAIMessage, notes *[]Note) ([]AnthropicBlock, error) {
	text, parts, err := openAIContent(m.Content)
	if err != nil {
		return nil, &Unsupported{Field: fmt.Sprintf("messages[%d].content", index), Reason: err.Error()}
	}
	tool := m.Role == "tool"
	if parts == nil {
		parts = []OpenAIContentPart{openAITextPart(text)}
	}
	var blocks []AnthropicBlock
	var texts []string
	for _, part := range parts {
		switch part.Type {
		case "text", "input_text":
			if tool {
				texts = append(texts, part.Text)
			} else if strings.TrimSpace(part.Text) != "" {
				blocks = append(blocks, AnthropicBlock{Type: blockText, Text: part.Text})
			}
		case "image_url":
			if part.ImageURL == nil || !tool && part.ImageURL.URL == "" {
				return nil, &Unsupported{Field: fmt.Sprintf("messages[%d].content[].image_url", index), Reason: "image part without a url"}
			}
			image, err := anthropicImageBlock(part.ImageURL, notes)
			if err != nil {
				if tool {
					return nil, &Unsupported{Field: fmt.Sprintf("messages[%d].content[].image_url", index), Reason: err.Error()}
				}
				return nil, err
			}
			blocks = append(blocks, image)
			if tool {
				*notes = append(*notes, NoteCarriedToolResultImage)
			}
		default:
			reason := "unsupported content part %q"
			if tool {
				reason = "the anthropic protocol cannot carry a %q block inside a tool result"
			}
			return nil, &Unsupported{Field: fmt.Sprintf("messages[%d].content[].type", index), Reason: fmt.Sprintf(reason, part.Type)}
		}
	}
	if !tool {
		if len(blocks) > 0 && len(blocks) < len(parts) {
			*notes = append(*notes, NoteDroppedEmptyText)
		}
		return blocks, nil
	}
	content := textAndImagesJSON(texts, blocks, func(t string) AnthropicBlock {
		return AnthropicBlock{Type: blockText, Text: t}
	})
	return []AnthropicBlock{{Type: blockToolResult, ToolUseID: m.ToolCallID, Content: content}}, nil
}

// openAIAssistantBlocks 转一条 assistant 消息：文本 + tool_calls。
func openAIAssistantBlocks(index int, m OpenAIMessage) ([]AnthropicBlock, error) {
	// 助手消息用块数组是 OpenAI 的扩展写法，这里只认文本块
	text, err := openAITextContent(index, m.Content)
	if err != nil {
		return nil, err
	}
	var blocks []AnthropicBlock
	if strings.TrimSpace(text) != "" {
		blocks = append(blocks, AnthropicBlock{Type: blockText, Text: text})
	}

	for j, tc := range m.ToolCalls {
		if tc.ID == "" {
			// 没有 id 就没法与结果配对，Anthropic 侧会直接 400
			return nil, &Unsupported{
				Field:  fmt.Sprintf("messages[%d].tool_calls[%d].id", index, j),
				Reason: "tool call without an id cannot be paired with its result",
			}
		}
		input, err := toolInput(tc.Function.Arguments)
		if err != nil {
			return nil, &Unsupported{
				Field:  fmt.Sprintf("messages[%d].tool_calls[%d].function.arguments", index, j),
				Reason: err.Error(),
			}
		}
		blocks = append(blocks, AnthropicBlock{
			Type:  blockToolUse,
			ID:    tc.ID,
			Name:  tc.Function.Name,
			Input: input,
		})
	}
	return blocks, nil
}

// toolInput 把 OpenAI 的 arguments 字符串解成 Anthropic 的 input 对象。
//
// **解不出来就报错，不给空对象兜底**：litellm 上出过一次真事故——转换时参数被吃掉，
// tool_use.input 变成 {}，工具"跑了"但什么参数都没带，而调用方从响应里看不出来。
func toolInput(arguments string) (json.RawMessage, error) {
	s := strings.TrimSpace(arguments)
	if s == "" || s == "null" {
		return json.RawMessage(`{}`), nil
	}
	// 校验等价于原来的 Unmarshal 进 map[string]any（成功即有效），但不建整棵
	// map 树：s 的开头空白已被 TrimSpace 消掉，于是"成功"恰好等价于"合法 JSON
	// 且首个字节是'{'"——顶层 null 在上面已短路成 {}（现状如此，保持不变）；
	// 数组/字符串/数字/布尔的首字节都不是'{'；非法 JSON 过不了 json.Valid。
	// 唯一的行为差别是含超出 float64 范围数字的对象（如 {"a":1e999}）原来会被
	// 连带拒掉，现在放行——校验结果本来就没被使用，没有理由为它建树再拒绝。
	if !json.Valid([]byte(s)) || s[0] != '{' {
		return nil, fmt.Errorf("tool call arguments are not a JSON object")
	}
	return json.RawMessage(s), nil
}

// anthropicImageBlock 把 OpenAI 的图片转成 Anthropic 的 image 块。
func anthropicImageBlock(img *OpenAIImageURL, notes *[]Note) (AnthropicBlock, error) {
	if img.Detail != "" {
		*notes = append(*notes, NoteDroppedImageDetail)
	}
	if rest, ok := strings.CutPrefix(img.URL, "data:"); ok {
		meta, payload, found := strings.Cut(rest, ",")
		if !found {
			return AnthropicBlock{}, &Unsupported{Field: "image_url.url", Reason: "malformed data URL"}
		}
		mediaType, encoding, hasEncoding := strings.Cut(meta, ";")
		// media_type 猜错比报错更难查（上游会拒一张"格式对不上"的图）
		if !hasEncoding || encoding != "base64" || mediaType == "" || payload == "" {
			return AnthropicBlock{}, &Unsupported{Field: "image_url.url", Reason: "only base64 data URLs are supported"}
		}
		return AnthropicBlock{Type: blockImage, Source: &AnthropicImageSource{
			Type:      "base64",
			MediaType: mediaType,
			Data:      payload,
		}}, nil
	}
	if strings.HasPrefix(img.URL, "http://") || strings.HasPrefix(img.URL, "https://") {
		// Anthropic 的 URL 图片源需要较新的 API 版本，记一笔让排查有线索
		*notes = append(*notes, NoteImageByURL)
		return AnthropicBlock{Type: blockImage, Source: &AnthropicImageSource{Type: "url", URL: img.URL}}, nil
	}
	return AnthropicBlock{}, &Unsupported{Field: "image_url.url", Reason: "neither a base64 data URL nor an http(s) URL"}
}

// AnthropicRequestToOpenAI 把一份 Messages 请求体翻成 Chat Completions 的形状。
func AnthropicRequestToOpenAI(raw []byte, _ Options) ([]byte, []Note, error) {
	var req AnthropicRequest
	if err := json.Unmarshal(raw, &req); err != nil {
		return nil, nil, &Unsupported{Field: "body", Reason: "not a JSON messages request: " + err.Error()}
	}

	format, err := anthropicOutputToResponseFormat(req.OutputConfig, req.OutputFormat)
	if err != nil {
		return nil, nil, err
	}
	var notes []Note
	out := OpenAIRequest{
		Model:          req.Model,
		Temperature:    req.Temperature,
		TopP:           req.TopP,
		Stream:         req.Stream,
		ResponseFormat: format,
	}
	if len(req.StopSequences) > 0 {
		out.Stop, _ = json.Marshal(req.StopSequences)
	}
	if format != nil {
		notes = append(notes, NoteTranslatedOutputFormat)
	}
	if req.Stream {
		// Anthropic 的流一定在 message_delta 里带 usage，OpenAI 的流默认不带，得主动要
		// （stream_options.include_usage）。不注入这一条，这条链路上的 token 会全记成 0，
		// 成本统计静默失真——llmio 对 OpenAI 客户端也是这么做的，见 service.BeforerOpenAI。
		out.StreamOptions = json.RawMessage(`{"include_usage":true}`)
	}
	if req.MaxTokens > 0 {
		out.MaxTokens = new(req.MaxTokens)
	}
	if req.TopK != nil {
		notes = append(notes, NoteDroppedTopK)
	}
	if len(req.Thinking) > 0 {
		// 上游给不出思考块，调用方要的那档推理没有对应物
		notes = append(notes, NoteDroppedThinking)
	}
	if len(req.Metadata) > 0 {
		notes = append(notes, NoteDroppedMetadata)
	}

	out.Tools = openAITools(anthropicInlineTools(req.Tools, req.Messages, &notes), &notes)
	out.ToolChoice, err = openAIToolChoice(req.ToolChoice)
	if err != nil {
		return nil, nil, err
	}

	system, err := anthropicSystemText(req.System)
	if err != nil {
		return nil, nil, err
	}
	out.Messages, err = anthropicMessagesToOpenAI(req.Messages, system, &notes)
	if err != nil {
		return nil, nil, err
	}
	return translatedJSON(out, notes)
}

func anthropicOutputToResponseFormat(config, legacy json.RawMessage) (*OpenAIResponseFormat, error) {
	var raw json.RawMessage
	field := "output_config.format"
	if len(config) != 0 {
		var output struct {
			Format json.RawMessage `json:"format"`
		}
		if err := json.Unmarshal(config, &output); err != nil {
			return nil, &Unsupported{Field: "output_config", Reason: "expected an object"}
		}
		if string(output.Format) != "null" {
			raw = output.Format
		}
	}
	if len(legacy) != 0 && string(legacy) != "null" {
		if len(raw) != 0 {
			return nil, &Unsupported{Field: "output_format", Reason: "cannot combine output_format with output_config.format"}
		}
		raw, field = legacy, "output_format"
	}
	if len(raw) == 0 {
		return nil, nil
	}

	var format struct {
		Type   string          `json:"type"`
		Schema json.RawMessage `json:"schema"`
	}
	if err := json.Unmarshal(raw, &format); err != nil {
		return nil, &Unsupported{Field: field, Reason: "expected a JSON schema format object"}
	}
	if format.Type != "json_schema" {
		return nil, &Unsupported{Field: field + ".type", Reason: "only json_schema can be bridged"}
	}
	if len(format.Schema) == 0 || format.Schema[0] != '{' {
		return nil, &Unsupported{Field: field + ".schema", Reason: "expected a JSON schema object"}
	}
	return &OpenAIResponseFormat{
		Type: "json_schema",
		JsonSchema: &OpenAIJsonSchema{
			Name:   "response",
			Schema: format.Schema,
			Strict: new(true),
		},
	}, nil
}

// anthropicMessagesToOpenAI 转换消息数组。
//
// tool_result 要展开成独立的 role:"tool" 消息，且必须**排在同一个 user 轮里其余内容
// 之前**：OpenAI 的 tool 消息要紧接着带 tool_calls 的 assistant 消息，中间夹一条 user
// 文本消息会把配对打断。排过序就记 Note。
func anthropicMessagesToOpenAI(msgs []AnthropicMessage, system string, notes *[]Note) ([]OpenAIMessage, error) {
	out := make([]OpenAIMessage, 0, len(msgs)+1)
	if strings.TrimSpace(system) != "" {
		out = append(out, OpenAIMessage{Role: "system", Content: stringJSON(system)})
	}
	start := len(out)
	for i, m := range msgs {
		if m.Role != "user" && m.Role != "system" && m.Role != "assistant" {
			return nil, &Unsupported{Field: fmt.Sprintf("messages[%d].role", i), Reason: fmt.Sprintf("unknown role %q", m.Role)}
		}
		before := len(out)
		var texts []string
		var parts []OpenAIContentPart
		var calls []OpenAIToolCall
		reordered := false
		for _, b := range m.Content {
			switch {
			case b.Type == blockText:
				if strings.TrimSpace(b.Text) == "" {
					*notes = append(*notes, NoteDroppedEmptyText)
					continue
				}
				texts = append(texts, b.Text)
			case b.Type == blockThinking || b.Type == blockRedacted:
				*notes = append(*notes, NoteDroppedThinking)
			case b.Type == blockImage && m.Role != "assistant":
				part, err := openAIImagePart(b.Source)
				if err != nil {
					return nil, err
				}
				parts = append(parts, part)
			case m.Role == "system" && (b.Type == blockToolAddition || b.Type == blockToolRemoval):
				*notes = append(*notes, NoteDroppedToolChange)
			case m.Role == "assistant" && b.Type == blockToolUse:
				calls = append(calls, openAICall(b))
			case m.Role == "user" && b.Type == blockToolResult:
				reordered = len(texts) > 0 || len(parts) > 0
				content, err := anthropicToolResultContent(b, notes)
				if err != nil {
					return nil, err
				}
				out = append(out, OpenAIMessage{Role: "tool", ToolCallID: b.ToolUseID, Content: content})
			default:
				reason := "unsupported content block %q"
				switch m.Role {
				case "system":
					reason = "unsupported content block %q in a system message"
				case "assistant":
					reason = "unsupported assistant content block %q"
				}
				return nil, &Unsupported{Field: fmt.Sprintf("messages[%d].content[].type", i), Reason: fmt.Sprintf(reason, b.Type)}
			}
		}
		if reordered {
			*notes = append(*notes, NoteReorderedToolResult)
		}
		if len(texts) > 0 && len(calls) > 0 {
			*notes = append(*notes, NoteFlattenedContentOrder)
		}
		content := openAIContentJSON(texts, parts, notes)
		if content != nil || len(calls) > 0 {
			out = append(out, OpenAIMessage{Role: m.Role, Content: content, ToolCalls: calls})
		} else if len(out) == before {
			*notes = append(*notes, NoteDroppedEmptyMessage)
		}
	}
	if len(out) == start {
		return nil, &Unsupported{Field: "messages", Reason: "no messages left after conversion"}
	}
	return out, nil
}

func openAICall(b AnthropicBlock) OpenAIToolCall {
	args := string(b.Input)
	if args == "" || args == "null" {
		args = "{}"
	}
	return OpenAIToolCall{
		ID:       b.ID,
		Type:     "function",
		Function: OpenAIFunctionCall{Name: b.Name, Arguments: args},
	}
}

func textAndImagesJSON[T any](texts []string, images []T, textPart func(string) T) json.RawMessage {
	if len(images) == 0 {
		return stringJSON(strings.Join(texts, ""))
	}
	parts := make([]T, 0, len(texts)+len(images))
	for _, t := range texts {
		parts = append(parts, textPart(t))
	}
	body, _ := json.Marshal(append(parts, images...))
	return body
}

func anthropicToolResultContent(result AnthropicBlock, notes *[]Note) (json.RawMessage, error) {
	blocks, err := anthropicContentBlocks(result.Content, "tool_result.content")
	if err != nil {
		return nil, err
	}
	var texts []string
	var parts []OpenAIContentPart
	for _, b := range blocks {
		switch b.Type {
		case blockText:
			texts = append(texts, b.Text)
		case blockImage:
			part, err := openAIImagePart(b.Source)
			if err != nil {
				return nil, err
			}
			parts = append(parts, part)
			*notes = append(*notes, NoteCarriedToolResultImage)
		default:
			return nil, &Unsupported{
				Field:  "tool_result.content",
				Reason: fmt.Sprintf("the openai protocol cannot carry a %q block inside a tool result", b.Type),
			}
		}
	}
	if result.IsError != nil && *result.IsError {
		if len(texts) == 0 {
			texts = append(texts, "")
		}
		texts[0] = toolErrorPrefix + texts[0]
		*notes = append(*notes, NotePrefixedToolError)
	}
	return textAndImagesJSON(texts, parts, openAITextPart), nil
}

func openAITextPart(text string) OpenAIContentPart {
	return OpenAIContentPart{Type: "text", Text: text}
}

func anthropicSystemText(raw json.RawMessage) (string, error) {
	blocks, err := anthropicContentBlocks(raw, "system")
	if err != nil {
		return "", err
	}
	var sb strings.Builder
	for _, b := range blocks {
		if b.Type != blockText {
			return "", &Unsupported{Field: "system", Reason: fmt.Sprintf("unsupported system block %q", b.Type)}
		}
		sb.WriteString(b.Text)
	}
	return sb.String(), nil
}

// 与顶层同名的定义不提取也不记账（addition 的语义是"没有才加"，顶层声明优先；官方也
// 保证同一定义重发是幂等的），去重属于纯结构。
func anthropicInlineTools(top []AnthropicTool, msgs []AnthropicMessage, notes *[]Note) []AnthropicTool {
	seen := map[string]bool{}
	for _, t := range top {
		seen[t.Name] = true
	}
	out := top
	for _, m := range msgs {
		if m.Role != "system" {
			continue
		}
		for _, b := range m.Content {
			if b.Type != blockToolAddition || seen[b.Name] {
				continue
			}
			var tool struct {
				Type       string          `json:"type"`
				Definition json.RawMessage `json:"definition"`
			}
			if err := json.Unmarshal(b.Tool, &tool); err != nil || tool.Type != "tool_definition" {
				continue
			}
			var def AnthropicTool
			if err := json.Unmarshal(tool.Definition, &def); err != nil || def.Name == "" || seen[def.Name] {
				continue
			}
			seen[def.Name] = true
			out = append(out, def)
			*notes = append(*notes, NoteMergedToolDefinition)
		}
	}
	return out
}

// openAITools 搬运工具声明到 function 形状。
func openAITools(tools []AnthropicTool, notes *[]Note) []OpenAITool {
	out := make([]OpenAITool, 0, len(tools))
	for _, t := range tools {
		def := OpenAIFunctionDef{
			Name:        t.Name,
			Description: t.Description,
			Parameters:  toolInputSchema(t.InputSchema, notes),
		}
		out = append(out, OpenAITool{Type: "function", Function: def})
	}
	return out
}

// openAIToolChoice 转换工具选择。Anthropic 的 any 对应 OpenAI 的 required。
func openAIToolChoice(choice *AnthropicToolChoice) (json.RawMessage, error) {
	if choice == nil {
		return nil, nil
	}
	switch choice.Type {
	case "auto":
		return json.RawMessage(`"auto"`), nil
	case "any":
		return json.RawMessage(`"required"`), nil
	case "none":
		return json.RawMessage(`"none"`), nil
	case "tool":
		if choice.Name == "" {
			return nil, &Unsupported{Field: "tool_choice.name", Reason: "tool choice without a name"}
		}
		// map[string]any 里只有字符串，编不出来是不可能的
		body, _ := json.Marshal(map[string]any{
			"type":     "function",
			"function": map[string]string{"name": choice.Name},
		})
		return body, nil
	default:
		return nil, &Unsupported{Field: "tool_choice.type", Reason: fmt.Sprintf("unknown value %q", choice.Type)}
	}
}

// openAIImagePart 把 Anthropic 的图片块转成 OpenAI 的 image_url 块。
func openAIImagePart(src *AnthropicImageSource) (OpenAIContentPart, error) {
	if src == nil {
		return OpenAIContentPart{}, &Unsupported{Field: "image.source", Reason: "image block without a source"}
	}
	switch src.Type {
	case "base64":
		if src.MediaType == "" || src.Data == "" {
			return OpenAIContentPart{}, &Unsupported{Field: "image.source", Reason: "base64 image without media_type or data"}
		}
		return OpenAIContentPart{
			Type:     "image_url",
			ImageURL: &OpenAIImageURL{URL: "data:" + src.MediaType + ";base64," + src.Data},
		}, nil
	case "url":
		if src.URL == "" {
			return OpenAIContentPart{}, &Unsupported{Field: "image.source", Reason: "url image without a url"}
		}
		return OpenAIContentPart{Type: "image_url", ImageURL: &OpenAIImageURL{URL: src.URL}}, nil
	default:
		return OpenAIContentPart{}, &Unsupported{Field: "image.source.type", Reason: fmt.Sprintf("unknown source %q", src.Type)}
	}
}

// toolErrorPrefix 是 OpenAI 方向上表达"这个工具结果是失败的"的唯一通道。
const toolErrorPrefix = "[tool_error] "

// openAIContent 解析消息的 content 字段：字符串、块数组或 null。
// 返回 (文本, 块数组)；块数组为 nil 表示"不是数组形状"。
func openAIContent(raw json.RawMessage) (string, []OpenAIContentPart, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return "", nil, nil
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		return s, nil, nil
	}
	var parts []OpenAIContentPart
	if err := json.Unmarshal(raw, &parts); err != nil {
		return "", nil, fmt.Errorf("content is neither a string nor an array of parts")
	}
	return "", parts, nil
}

// openAITextContent 将字符串和文本块数组转成纯文本，缺失或 null 视为空串。
//
// 不静默跳过：块数组里塞进来的图片是调用方要模型看的内容，跳过它模型就读不到，而调用方
// 从响应里看不出差别——按 bridge.go 的判据，这种"内容丢了"必须拒绝，由路由器换下一家，
// 而不是发一份模型少看了一张图的请求出去。
func openAITextContent(index int, raw json.RawMessage) (string, error) {
	text, parts, err := openAIContent(raw)
	if err != nil {
		return "", &Unsupported{Field: fmt.Sprintf("messages[%d].content", index), Reason: err.Error()}
	}
	if parts == nil {
		return text, nil
	}
	var sb strings.Builder
	for _, p := range parts {
		if p.Type != "text" && p.Type != "input_text" {
			return "", &Unsupported{
				Field:  fmt.Sprintf("messages[%d].content[].type", index),
				Reason: fmt.Sprintf("unsupported content part %q", p.Type),
			}
		}
		sb.WriteString(p.Text)
	}
	return sb.String(), nil
}

// openAIContentJSON 组装 OpenAI 的 content：只有文本时给字符串（兼容性最好），
// 夹了图片才给块数组。
//
// 多段文本并成一段不记 Note：拼起来一个字不少，模型读到的东西没变，而 Claude Code
// 这类客户端每轮都发好几个文本块，记了只会把真正有损的那几条淹掉。
func openAIContentJSON(texts []string, parts []OpenAIContentPart, notes *[]Note) json.RawMessage {
	if len(texts) == 0 && len(parts) == 0 {
		return nil
	}
	if len(texts) > 0 && len(parts) > 0 {
		*notes = append(*notes, NoteFlattenedContentOrder)
		texts = []string{strings.Join(texts, "")}
	}
	return textAndImagesJSON(texts, parts, openAITextPart)
}

// stringJSON 把字符串编成 JSON 字符串字面量。
func stringJSON(s string) json.RawMessage {
	body, _ := json.Marshal(s)
	return body
}

// dedupeNotes 去掉重复的 Note 并保持出现次序——同一处改写可能发生几十次（历史里
// 十来个空文本块），逐条记下来只会把日志淹掉。
func dedupeNotes(notes []Note) []Note {
	var out []Note
	for _, n := range notes {
		if !slices.Contains(out, n) {
			out = append(out, n)
		}
	}
	return out
}

func translatedJSON(value any, notes []Note) ([]byte, []Note, error) {
	body, err := json.Marshal(value)
	if err != nil {
		return nil, nil, fmt.Errorf("marshal translated body: %w", err)
	}
	return body, dedupeNotes(notes), nil
}

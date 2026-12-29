package bridge

import (
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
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

	var notes noteList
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
	notes.recordIf(out.OutputConfig != nil, NoteTranslatedOutputFormat)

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
	if len(out.Tools) > 0 && req.ParallelToolCalls != nil && !*req.ParallelToolCalls {
		if out.ToolChoice == nil {
			out.ToolChoice = &AnthropicToolChoice{Type: "auto"}
		}
		out.ToolChoice.DisableParallelToolUse = true
	}
	notes.recordIf(req.Seed != nil, NoteDroppedSeed)
	notes.recordIf(req.User != "", NoteDroppedUser)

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

func anthropicMaxTokens(req *OpenAIRequest, opt Options, notes *noteList) int {
	// max_completion_tokens 是 max_tokens 的新名字，两者都在时新的优先
	for _, limit := range []*int{req.MaxCompletionTokens, req.MaxTokens} {
		if limit != nil && *limit > 0 {
			return *limit
		}
	}
	notes.record(NoteDefaultedMaxTokens)
	return opt.maxTokens()
}

// parseOpenAIStop 解析 stop：协议允许字符串或字符串数组。
func parseOpenAIStop(raw json.RawMessage) []string {
	one, list, err := stringOrArray[string](raw)
	if err != nil {
		return nil
	}
	if one != "" {
		return []string{one}
	}
	return list
}

func toolInputSchema(schema json.RawMessage, notes *noteList) json.RawMessage {
	if hasValue(schema) {
		return schema
	}
	// input_schema 是必填；不填上游直接 400，补一个空对象 Schema 更诚实
	notes.record(NoteDefaultedInputSchema)
	return json.RawMessage(`{"type":"object","properties":{}}`)
}

// anthropicTools 搬运工具声明。parameters 是 JSON Schema，只搬运不解析。
func anthropicTools(tools []OpenAITool, notes *noteList) ([]AnthropicTool, error) {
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
		notes.recordIf(t.Function.Strict != nil, NoteDroppedToolStrict)
		out = append(out, item)
	}
	return out, nil
}

type openAINamedToolChoice struct {
	Function struct {
		Name string `json:"name"`
	} `json:"function"`
	Type string `json:"type"`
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
	var obj openAINamedToolChoice
	if err := json.Unmarshal(raw, &obj); err != nil || obj.Type != "function" || obj.Function.Name == "" {
		return nil, false, &Unsupported{Field: "tool_choice", Reason: "unrecognized shape"}
	}
	return &AnthropicToolChoice{Type: "tool", Name: obj.Function.Name}, false, nil
}

func openAIMessagesToAnthropic(msgs []OpenAIMessage, notes *noteList) (string, []AnthropicMessage, error) {
	var system []string
	turns := make([]AnthropicMessage, 0, len(msgs))
	var dropped, reordered bool
	for i, m := range msgs {
		notes.recordIf(m.Name != "", NoteDroppedMessageName)
		role := m.Role
		var blocks []AnthropicBlock
		var err error
		switch role {
		case "system", "developer":
			text, err := openAITextContent(i, m.Content, notes)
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
			blocks, err = openAIAssistantBlocks(i, m, notes)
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
	notes.recordIf(dropped, NoteDroppedEmptyMessage)
	notes.recordIf(reordered, NoteReorderedToolResult)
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
func pairToolResults(turns []AnthropicMessage, notes *noteList) []AnthropicMessage {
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
				notes.record(NoteDroppedOrphanToolResult)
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
			notes.record(NoteDroppedEmptyMessage)
			continue
		}
		out = append(out, AnthropicMessage{Role: "user", Content: rest})
	}
	if len(open) > 0 {
		out = append(out, AnthropicMessage{Role: "user", Content: syntheticToolResults(open, notes)})
	}
	return out
}

func syntheticToolResults(ids []string, notes *noteList) []AnthropicBlock {
	notes.record(NoteFilledMissingToolResult)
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

func openAIUserBlocks(index int, m OpenAIMessage, notes *noteList) ([]AnthropicBlock, error) {
	text, parts, err := openAIContent(index, m.Content, notes)
	if err != nil {
		return nil, err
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
			notes.recordIf(tool, NoteCarriedToolResultImage)
		default:
			reason := "unsupported content part %q"
			if tool {
				reason = "the anthropic protocol cannot carry a %q block inside a tool result"
			}
			return nil, &Unsupported{Field: fmt.Sprintf("messages[%d].content[].type", index), Reason: fmt.Sprintf(reason, part.Type)}
		}
	}
	if !tool {
		notes.recordIf(len(blocks) > 0 && len(blocks) < len(parts), NoteDroppedEmptyText)
		return blocks, nil
	}
	content := textAndImagesJSON(texts, blocks, func(t string) AnthropicBlock {
		return AnthropicBlock{Type: blockText, Text: t}
	})
	return []AnthropicBlock{{Type: blockToolResult, ToolUseID: m.ToolCallID, Content: content}}, nil
}

const responseMessage = -1

func anthropicToolID(id string, index int) string {
	if id == "" {
		return "toolu_bridge_" + strconv.Itoa(index)
	}
	return id
}

func openAIAssistantBlocks(index int, m OpenAIMessage, notes *noteList) ([]AnthropicBlock, error) {
	text, err := openAITextContent(index, m.Content, notes)
	if err != nil {
		return nil, err
	}
	response := index == responseMessage
	if response {
		notes.recordIf(hasValue(m.Refusal) && string(m.Refusal) != `""`, NoteDroppedRefusal)
		notes.recordIf(m.hasReasoning(), NoteDroppedReasoning)
	} else if strings.TrimSpace(text) == "" {
		text = ""
	}
	capacity := len(m.ToolCalls)
	if text != "" {
		capacity++
	}
	blocks := make([]AnthropicBlock, 0, capacity)
	if text != "" {
		blocks = append(blocks, AnthropicBlock{Type: blockText, Text: text})
	}
	for j, tc := range m.ToolCalls {
		if !response && tc.ID == "" {
			return nil, &Unsupported{
				Field:  fmt.Sprintf("messages[%d].tool_calls[%d].id", index, j),
				Reason: "tool call without an id cannot be paired with its result",
			}
		}
		input := strings.TrimSpace(tc.Function.Arguments)
		// 只校验对象形状，不解进 map[string]any，避免拒绝超出 float64 范围的数。
		switch {
		case input == "" || input == "null":
			input = "{}"
		case input[0] != '{' || !json.Valid([]byte(input)):
			if !response {
				return nil, &Unsupported{
					Field:  fmt.Sprintf("messages[%d].tool_calls[%d].function.arguments", index, j),
					Reason: "tool call arguments are not a JSON object",
				}
			}
			input = "{}"
			notes.record(NoteUnparsableToolArguments)
		}
		blocks = append(blocks, AnthropicBlock{
			Type:  blockToolUse,
			ID:    anthropicToolID(tc.ID, j),
			Name:  tc.Function.Name,
			Input: json.RawMessage(input),
		})
	}
	return blocks, nil
}

// anthropicImageBlock 把 OpenAI 的图片转成 Anthropic 的 image 块。
func anthropicImageBlock(img *OpenAIImageURL, notes *noteList) (AnthropicBlock, error) {
	notes.recordIf(img.Detail != "", NoteDroppedImageDetail)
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
		notes.record(NoteImageByURL)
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
	var notes noteList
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
	notes.recordIf(format != nil, NoteTranslatedOutputFormat)
	if req.Stream {
		// Anthropic 的流一定在 message_delta 里带 usage，OpenAI 的流默认不带，得主动要
		// （stream_options.include_usage）。不注入这一条，这条链路上的 token 会全记成 0，
		// 成本统计静默失真——llmio 对 OpenAI 客户端也是这么做的，见 service.BeforerOpenAI。
		out.StreamOptions = json.RawMessage(`{"include_usage":true}`)
	}
	if req.MaxTokens > 0 {
		out.MaxTokens = new(req.MaxTokens)
	}
	notes.recordIf(req.TopK != nil, NoteDroppedTopK)
	notes.recordIf(len(req.Thinking) > 0, NoteDroppedThinking)
	notes.recordIf(len(req.Metadata) > 0, NoteDroppedMetadata)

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
		raw = output.Format
	}
	if hasValue(legacy) {
		if hasValue(raw) {
			return nil, &Unsupported{Field: "output_format", Reason: "cannot combine output_format with output_config.format"}
		}
		raw, field = legacy, "output_format"
	}
	if !hasValue(raw) {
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
func anthropicMessagesToOpenAI(msgs []AnthropicMessage, system string, notes *noteList) ([]OpenAIMessage, error) {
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
		msg, err := anthropicMessageToOpenAI(i, m, notes, &out)
		if err != nil {
			return nil, err
		}
		if msg.Content != nil || len(msg.ToolCalls) > 0 {
			out = append(out, msg)
		} else if len(out) == before {
			notes.record(NoteDroppedEmptyMessage)
		}
	}
	if len(out) == start {
		return nil, &Unsupported{Field: "messages", Reason: "no messages left after conversion"}
	}
	return out, nil
}

func anthropicMessageToOpenAI(index int, m AnthropicMessage, notes *noteList, toolResults *[]OpenAIMessage) (OpenAIMessage, error) {
	response := index == responseMessage
	msg := OpenAIMessage{Role: m.Role}
	var texts []string
	var images []OpenAIContentPart
	var reordered bool
	for i, b := range m.Content {
		switch {
		case b.Type == blockText:
			if !response && strings.TrimSpace(b.Text) == "" {
				notes.record(NoteDroppedEmptyText)
				continue
			}
			texts = append(texts, b.Text)
		case b.Type == blockThinking || b.Type == blockRedacted:
			notes.record(NoteDroppedThinking)
		case m.Role == "assistant" && b.Type == blockToolUse:
			msg.ToolCalls = append(msg.ToolCalls, openAICall(b, i, response, notes))
		case response:
			notes.record(NoteDroppedUnknownBlock)
		case b.Type == blockImage && m.Role != "assistant":
			image, err := openAIImagePart(b.Source)
			if err != nil {
				return OpenAIMessage{}, err
			}
			images = append(images, image)
		case m.Role == "system" && (b.Type == blockToolAddition || b.Type == blockToolRemoval):
			notes.record(NoteDroppedToolChange)
		case m.Role == "user" && b.Type == blockToolResult:
			reordered = len(texts) > 0 || len(images) > 0
			content, err := anthropicToolResultContent(b, notes)
			if err != nil {
				return OpenAIMessage{}, err
			}
			*toolResults = append(*toolResults, OpenAIMessage{Role: "tool", ToolCallID: b.ToolUseID, Content: content})
		default:
			reason := "unsupported content block %q"
			switch m.Role {
			case "system":
				reason = "unsupported content block %q in a system message"
			case "assistant":
				reason = "unsupported assistant content block %q"
			}
			return OpenAIMessage{}, &Unsupported{Field: fmt.Sprintf("messages[%d].content[].type", index), Reason: fmt.Sprintf(reason, b.Type)}
		}
	}
	notes.recordIf(reordered, NoteReorderedToolResult)
	if !response && len(texts) > 0 {
		notes.recordIf(len(images) > 0 || len(msg.ToolCalls) > 0, NoteFlattenedContentOrder)
		if len(images) > 0 && len(texts) > 1 {
			texts = []string{strings.Join(texts, "")}
		}
	}
	if len(texts) > 0 || len(images) > 0 {
		msg.Content = textAndImagesJSON(texts, images, openAITextPart)
	}
	return msg, nil
}

func openAICall(b AnthropicBlock, index int, response bool, notes *noteList) OpenAIToolCall {
	if response && b.ID == "" {
		b.ID = "call_bridge_" + strconv.Itoa(index)
	}
	args := "{}"
	if hasValue(b.Input) {
		args = string(b.Input)
	} else {
		notes.recordIf(response, NoteUnparsableToolArguments)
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

func anthropicToolResultContent(result AnthropicBlock, notes *noteList) (json.RawMessage, error) {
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
			notes.record(NoteCarriedToolResultImage)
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
		notes.record(NotePrefixedToolError)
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
func anthropicInlineTools(top []AnthropicTool, msgs []AnthropicMessage, notes *noteList) []AnthropicTool {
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
			notes.record(NoteMergedToolDefinition)
		}
	}
	return out
}

// openAITools 搬运工具声明到 function 形状。
func openAITools(tools []AnthropicTool, notes *noteList) []OpenAITool {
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
		obj := openAINamedToolChoice{Type: "function"}
		obj.Function.Name = choice.Name
		body, _ := json.Marshal(obj)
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

func hasValue(raw json.RawMessage) bool {
	return len(raw) > 0 && string(raw) != "null"
}

func stringOrArray[T any](raw json.RawMessage) (string, []T, error) {
	if !hasValue(raw) {
		return "", nil, nil
	}
	if raw[0] == '"' {
		var text string
		err := json.Unmarshal(raw, &text)
		return text, nil, err
	}
	var items []T
	err := json.Unmarshal(raw, &items)
	return "", items, err
}

func openAIContent(index int, raw json.RawMessage, notes *noteList) (string, []OpenAIContentPart, error) {
	text, parts, err := stringOrArray[OpenAIContentPart](raw)
	if err == nil {
		return text, parts, nil
	}
	if index == responseMessage {
		notes.record(NoteUnparsableContent)
		return string(raw), nil, nil
	}
	return "", nil, &Unsupported{
		Field:  fmt.Sprintf("messages[%d].content", index),
		Reason: "content is neither a string nor an array of parts",
	}
}

func openAITextContent(index int, raw json.RawMessage, notes *noteList) (string, error) {
	text, parts, err := openAIContent(index, raw, notes)
	if parts == nil {
		return text, err
	}
	var sb strings.Builder
	for _, p := range parts {
		if p.Type != "text" && p.Type != "input_text" {
			if index == responseMessage {
				notes.record(NoteDroppedUnknownBlock)
				continue
			}
			return "", &Unsupported{
				Field:  fmt.Sprintf("messages[%d].content[].type", index),
				Reason: fmt.Sprintf("unsupported content part %q", p.Type),
			}
		}
		sb.WriteString(p.Text)
	}
	return sb.String(), nil
}

// stringJSON 把字符串编成 JSON 字符串字面量。
func stringJSON(s string) json.RawMessage {
	body, _ := json.Marshal(s)
	return body
}

func translatedJSON(value any, notes noteList) ([]byte, []Note, error) {
	body, err := json.Marshal(value)
	if err != nil {
		return nil, nil, fmt.Errorf("marshal translated body: %w", err)
	}
	return body, notes, nil
}

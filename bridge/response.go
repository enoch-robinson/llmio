package bridge

import (
	"cmp"
	"encoding/json"
	"fmt"
	"slices"
	"time"
)

// 响应体的互转（非流式）。流式见 stream.go。
//
// 与请求侧最要紧的一处不同：**响应已经生成出来了，没有重试的机会**。请求侧遇到
// "表达不了"可以拒绝、让路由器换一家；响应侧只能"尽量把话说全"，做不到的部分记
// Note 并留下痕迹。因此这里没有 Unsupported，只有 Note——唯一的例外是响应体本身
// 就不是 JSON，那说明上游已经坏了，没什么可翻的。

// OpenAIResponse 是一份 /v1/chat/completions 响应体。
type OpenAIResponse struct {
	ID      string          `json:"id"`
	Object  string          `json:"object,omitempty"`
	Created int64           `json:"created,omitempty"`
	Model   string          `json:"model"`
	Choices []OpenAIChoice  `json:"choices"`
	Usage   *OpenAIUsage    `json:"usage,omitempty"`
	Error   json.RawMessage `json:"error,omitempty"`
}

// OpenAIChoice 一条候选。响应里通常只有一条。
type OpenAIChoice struct {
	Index        int           `json:"index"`
	Message      OpenAIMessage `json:"message"`
	FinishReason string        `json:"finish_reason"`
}

// OpenAIUsage token 用量。缓存命中数在 prompt_tokens_details 里，OpenAI 把它算进
// prompt_tokens，而 Anthropic 的 cache_read_input_tokens 是**单独的**一档。
type OpenAIUsage struct {
	PromptTokens        int64                `json:"prompt_tokens"`
	CompletionTokens    int64                `json:"completion_tokens"`
	TotalTokens         int64                `json:"total_tokens"`
	PromptTokensDetails *promptTokensDetails `json:"prompt_tokens_details,omitempty"`
}

type promptTokensDetails = struct {
	CachedTokens int64 `json:"cached_tokens"`
}

// AnthropicResponse 是一份 /v1/messages 响应体。
type AnthropicResponse struct {
	ID           string           `json:"id"`
	Type         string           `json:"type"`
	Role         string           `json:"role"`
	Model        string           `json:"model"`
	Content      []AnthropicBlock `json:"content"`
	StopReason   string           `json:"stop_reason"`
	StopSequence *string          `json:"stop_sequence"`
	Usage        *AnthropicUsage  `json:"usage,omitempty"`
}

// AnthropicUsage token 用量。input_tokens **不含**缓存命中的部分。
type AnthropicUsage struct {
	InputTokens              int64 `json:"input_tokens"`
	OutputTokens             int64 `json:"output_tokens"`
	CacheReadInputTokens     int64 `json:"cache_read_input_tokens,omitempty"`
	CacheCreationInputTokens int64 `json:"cache_creation_input_tokens,omitempty"`
}

// ---------------------------------------------------------------------------
// OpenAI → Anthropic
// ---------------------------------------------------------------------------

// OpenAIResponseToAnthropic 把一份 Chat Completions 响应翻成 Messages 响应。
func OpenAIResponseToAnthropic(raw []byte) ([]byte, []Note, error) {
	var res OpenAIResponse
	if err := json.Unmarshal(raw, &res); err != nil {
		return nil, nil, fmt.Errorf("not a JSON chat completions response: %w", err)
	}
	if hasValue(res.Error) {
		return translateError(res.Error, ProtocolAnthropic)
	}
	if len(res.Choices) == 0 {
		return nil, nil, fmt.Errorf("chat completions response has no choices")
	}

	var notes noteList
	notes.recordIf(len(res.Choices) > 1, NoteDroppedExtraChoices)
	choice := slices.MinFunc(res.Choices, func(a, b OpenAIChoice) int {
		return cmp.Compare(a.Index, b.Index)
	})
	content, err := openAIAssistantBlocks(responseMessage, choice.Message, &notes)
	if err != nil {
		return nil, nil, err
	}

	out := AnthropicResponse{
		ID:         anthropicMessageID(res.ID),
		Type:       "message",
		Role:       "assistant",
		Model:      res.Model,
		Content:    content,
		StopReason: anthropicStopReason(choice.FinishReason, &notes),
		Usage:      anthropicUsage(res.Usage),
	}
	return translatedJSON(out, notes)
}

// anthropicStopReason 把 finish_reason 映射成 stop_reason。
//
// 有损的档位就在这个函数里记账，而不是交给调用方：流式与非流式都从这儿走，谁少记
// 一笔，同一个请求就会给出两份不同的账（content_filter 就是这么漏过一次）。
func anthropicStopReason(finish string, notes *noteList) string {
	switch finish {
	case "", "stop":
		return "end_turn"
	case "length":
		return "max_tokens"
	case "tool_calls", "function_call":
		return "tool_use"
	case "content_filter":
		notes.record(NoteContentFiltered)
		return "refusal"
	default:
		// 认不出的档位落到 end_turn，但要留下痕迹：调用方靠 stop_reason 判断"是不是
		// 被截断了"，猜错会误导它
		notes.record(NoteUnknownFinishReason)
		return "end_turn"
	}
}

// anthropicUsage 转换用量。Anthropic 的 input_tokens 不含缓存命中，OpenAI 的
// prompt_tokens 含，因此要把命中数减出来单列。
func anthropicUsage(usage *OpenAIUsage) *AnthropicUsage {
	if usage == nil {
		return nil
	}
	cached := int64(0)
	if usage.PromptTokensDetails != nil {
		cached = usage.PromptTokensDetails.CachedTokens
	}
	return splitOpenAIUsage(usage.PromptTokens, usage.CompletionTokens, cached)
}

func splitOpenAIUsage(prompt, completion, cached int64) *AnthropicUsage {
	return &AnthropicUsage{
		InputTokens:          max(prompt-cached, 0),
		OutputTokens:         completion,
		CacheReadInputTokens: cached,
	}
}

// anthropicMessageID 给 Anthropic 的 id 换个前缀。id 是给客户端做日志关联用的，
// 这里沿用上游的串，只把 OpenAI 的前缀换掉，方便对照排查。
func anthropicMessageID(openaiID string) string {
	return "msg_" + trimIDPrefix(openaiID)
}

func trimIDPrefix(id string) string {
	if id == "" {
		return "bridge"
	}
	for _, prefix := range []string{"chatcmpl-", "msg_"} {
		if len(id) > len(prefix) && id[:len(prefix)] == prefix {
			return id[len(prefix):]
		}
	}
	return id
}

// ---------------------------------------------------------------------------
// Anthropic → OpenAI
// ---------------------------------------------------------------------------

// AnthropicResponseToOpenAI 把一份 Messages 响应翻成 Chat Completions 响应。
func AnthropicResponseToOpenAI(raw []byte) ([]byte, []Note, error) {
	var res AnthropicResponse
	if err := json.Unmarshal(raw, &res); err != nil {
		return nil, nil, fmt.Errorf("not a JSON messages response: %w", err)
	}
	if res.Type == "error" {
		return translateError(raw, ProtocolOpenAI)
	}

	var notes noteList
	assistant := AnthropicMessage{Role: "assistant", Content: res.Content}
	msg, err := anthropicMessageToOpenAI(responseMessage, assistant, &notes, nil)
	if err != nil {
		return nil, nil, err
	}

	out := OpenAIResponse{
		ID:      openAIChatID(res.ID),
		Object:  "chat.completion",
		Created: time.Now().Unix(),
		Model:   res.Model,
		Choices: []OpenAIChoice{{
			Message:      msg,
			FinishReason: openAIFinishReason(res.StopReason, &notes),
		}},
		Usage: openAIUsage(res.Usage),
	}
	return translatedJSON(out, notes)
}

// openAIFinishReason 把 stop_reason 映射成 finish_reason。有损的档位在这里记账，
// 理由同 anthropicStopReason。
func openAIFinishReason(stop string, notes *noteList) string {
	switch stop {
	case "", "end_turn", "stop_sequence":
		return "stop"
	case "max_tokens":
		return "length"
	case "tool_use":
		return "tool_calls"
	case "refusal":
		// Anthropic 的 refusal 是模型自己拒答，OpenAI 的 content_filter 是内容被过滤器
		// 拦下——成因不同，只有档位名最接近。客户端看到 content_filter 会以为"被安全
		// 策略挡了"，实际未必，因此这一笔与 o2a 方向同样要记
		notes.record(NoteContentFiltered)
		return "content_filter"
	case "pause_turn":
		// 服务端主动暂停（长任务），OpenAI 没有这一档；客户端只会当作正常结束
		notes.record(NotePausedTurn)
		return "stop"
	default:
		notes.record(NoteUnknownFinishReason)
		return "stop"
	}
}

// openAIUsage 转换用量。llmio 自己记 Anthropic 用量时把缓存创建和命中并进 prompt_tokens
// （见 service.ProcesserAnthropic），这里照同一个口径还原，两边的成本算法才对得上。
func openAIUsage(usage *AnthropicUsage) *OpenAIUsage {
	if usage == nil {
		return nil
	}
	prompt := usage.InputTokens + usage.CacheCreationInputTokens + usage.CacheReadInputTokens
	return &OpenAIUsage{
		PromptTokens:        prompt,
		CompletionTokens:    usage.OutputTokens,
		TotalTokens:         prompt + usage.OutputTokens,
		PromptTokensDetails: &promptTokensDetails{CachedTokens: usage.CacheReadInputTokens},
	}
}

func openAIChatID(id string) string {
	return "chatcmpl-" + trimIDPrefix(id)
}

type errorDetail struct {
	Type    string `json:"type"`
	Message string `json:"message"`
}

func translateError(raw []byte, target Protocol) ([]byte, []Note, error) {
	var detail errorDetail
	if target == ProtocolOpenAI {
		var envelope struct {
			Error errorDetail `json:"error"`
		}
		_ = json.Unmarshal(raw, &envelope)
		detail = envelope.Error
	} else {
		_ = json.Unmarshal(raw, &detail)
	}
	if detail.Message == "" {
		detail.Message = string(raw)
	}
	if target == ProtocolAnthropic {
		return translatedJSON(map[string]any{
			"type":  "error",
			"error": map[string]string{"type": cmp.Or(detail.Type, "api_error"), "message": detail.Message},
		}, nil)
	}
	return translatedJSON(map[string]any{
		"error": map[string]string{"type": "api_error", "message": detail.Message, "code": detail.Type},
	}, nil)
}

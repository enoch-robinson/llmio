package bridge

import (
	"reflect"
	"testing"
)

// 每个进入转换层的字段都必须有明确处置：翻译、拒绝、丢+记账、或"按设计忽略"。
// 静默忽略是协议网关最难查的一类 bug——调用方看不出差别，排查时也找不到痕迹。
//
// 这张表是编译期的"隐形字段"绊线：给 OpenAIRequest/OpenAIMessage/AnthropicRequest/
// AnthropicMessage 加字段而不更新这里的处置，测试立刻失败。它不替代逐条行为测试，
// 只保证"新字段不会被忘记分类"。
func TestRequestFieldDispositionsAreExhaustive(t *testing.T) {
	cases := []struct {
		name  string
		typ   reflect.Type
		known map[string]string
	}{
		{
			name: "OpenAIRequest → AnthropicRequest",
			typ:  reflect.TypeOf(OpenAIRequest{}),
			known: map[string]string{
				"Model":               "translated: 原样带过，BuildReq 可覆盖",
				"Messages":            "translated: openAIMessagesToAnthropic",
				"MaxTokens":           "translated: max_tokens（缺省补默认值并记 NoteDefaultedMaxTokens）",
				"MaxCompletionTokens": "translated: max_completion_tokens → max_tokens",
				"Temperature":         "translated: temperature",
				"TopP":                "translated: top_p",
				"TopK":                "translated: top_k（兼容实现参数）",
				"Stop":                "translated: stop → stop_sequences",
				"Stream":              "translated: stream",
				"StreamOptions":       "ignored by design: Anthropic 流必然带 usage，include_usage 已满足",
				"Tools":               "translated: tools → tools（参数原样搬运）",
				"ToolChoice":          "translated/rejected: none 丢 tools，其余按模式映射",
				"ParallelToolCalls":   "translated: 保留工具时 false → tool_choice.disable_parallel_tool_use=true",
				"ResponseFormat":      "translated/rejected: json_schema/json_object 翻译并记 Note，其余拒绝",
				"N":                   "rejected when >1: Anthropic 只返回一条候选",
				"PresencePenalty":     "rejected when !=0: Anthropic 没有惩罚参数",
				"FrequencyPenalty":    "rejected when !=0: Anthropic 没有惩罚参数",
				"Logprobs":            "rejected when true: Anthropic 不返回 token 级对数概率",
				"TopLogprobs":         "rejected when >0: Anthropic 不返回 token 级对数概率",
				"Seed":                "dropped+noted: NoteDroppedSeed",
				"User":                "dropped+noted: NoteDroppedUser",
			},
		},
		{
			name: "OpenAIMessage（请求侧）",
			typ:  reflect.TypeOf(OpenAIMessage{}),
			known: map[string]string{
				"Role":             "translated: role 决定消息归属（system/user/assistant/tool）",
				"Content":          "translated: 字符串或块数组",
				"ToolCalls":        "translated: assistant 的 tool_calls → tool_use 块",
				"ToolCallID":       "translated: role=tool 的 tool_call_id → tool_result.tool_use_id",
				"Name":             "dropped+noted: NoteDroppedMessageName",
				"Refusal":          "response-only: 请求里出现时按未知扩展字段忽略（响应侧翻译并记 Note）",
				"ReasoningContent": "response-only: 请求里出现时按未知扩展字段忽略（响应侧翻译并记 Note）",
				"Reasoning":        "response-only: 请求里出现时按未知扩展字段忽略（响应侧翻译并记 Note）",
			},
		},
		{
			name: "AnthropicRequest → OpenAIRequest",
			typ:  reflect.TypeOf(AnthropicRequest{}),
			known: map[string]string{
				"Model":         "translated: model",
				"MaxTokens":     "translated: max_tokens → max_tokens",
				"System":        "translated: system → system 消息",
				"Messages":      "translated: anthropicMessagesToOpenAI",
				"Temperature":   "translated: temperature",
				"TopP":          "translated: top_p",
				"TopK":          "dropped+noted: NoteDroppedTopK",
				"StopSequences": "translated: stop_sequences → stop",
				"Stream":        "translated: stream（并主动补 stream_options.include_usage）",
				"Tools":         "translated: tools → tools",
				"ToolChoice":    "translated/rejected: 按模式映射，禁用档丢 tools",
				"Thinking":      "dropped+noted: NoteDroppedThinking",
				"Metadata":      "dropped+noted: NoteDroppedMetadata",
				"OutputConfig":  "translated/rejected: format → 严格的 response_format.json_schema，其他参数仍忽略",
				"OutputFormat":  "translated/rejected: 兼容旧格式，与 output_config.format 互斥",
			},
		},
		{
			name: "AnthropicMessage",
			typ:  reflect.TypeOf(AnthropicMessage{}),
			known: map[string]string{
				"Role":    "translated: role",
				"Content": "translated: content 块数组（字符串简写在 UnmarshalJSON 里展开）",
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			seen := make(map[string]bool, tc.typ.NumField())
			for i := 0; i < tc.typ.NumField(); i++ {
				f := tc.typ.Field(i)
				if !f.IsExported() {
					continue
				}
				seen[f.Name] = true
				if _, ok := tc.known[f.Name]; !ok {
					t.Fatalf("%s.%s 没有处置分类——新增字段必须明确：翻译、拒绝、丢+记账，或写明为何可忽略",
						tc.typ.Name(), f.Name)
				}
			}
			for name := range tc.known {
				if !seen[name] {
					t.Fatalf("处置表里的 %s.%s 已不存在，删除这一行", tc.typ.Name(), name)
				}
			}
		})
	}
}

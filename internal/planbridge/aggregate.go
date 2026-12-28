package planbridge

import (
	"cmp"
	"encoding/json"
	"strings"
)

type chatCompletion struct {
	Tier    string           `json:"service_tier,omitempty"`
	ID      string           `json:"id"`
	Object  string           `json:"object"`
	Created int64            `json:"created"`
	Model   string           `json:"model"`
	Choices []chatChoiceFull `json:"choices"`
	Usage   *chatUsage       `json:"usage,omitempty"`
}

type chatChoiceFull struct {
	Index        int         `json:"index"`
	Message      chatMessage `json:"message"`
	FinishReason string      `json:"finish_reason"`
}

type chatMessage struct {
	Role             string         `json:"role"`
	Content          *string        `json:"content"`
	ReasoningContent string         `json:"reasoning_content,omitempty"`
	Refusal          *string        `json:"refusal,omitempty"`
	ToolCalls        []chatToolCall `json:"tool_calls,omitempty"`
}

type chatToolCall struct {
	ID       string       `json:"id"`
	Type     string       `json:"type"`
	Function chatFunction `json:"function"`
}

type chatFunction struct {
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

func (a *conversion) aggregateChat(kind terminalKind, resp *responseObject, tier string) ([]byte, error) {
	msg := a.message(resp.Output)
	for _, tool := range msg.ToolCalls {
		if tool.ID == "" || tool.Function.Name == "" {
			return nil, errToolIncomplete
		}
	}
	return json.Marshal(chatCompletion{
		Tier:    tier,
		ID:      cmp.Or(a.id, "chatcmpl-planbridge"),
		Object:  "chat.completion",
		Created: a.created,
		Model:   a.model,
		Choices: []chatChoiceFull{{Message: msg, FinishReason: resp.finishReason(kind, len(msg.ToolCalls) > 0)}},
		Usage:   convertUsage(a.usage),
	})
}

func (a *conversion) message(items []responseItem) chatMessage {
	msg := chatMessage{Role: "assistant"}
	addTool := func(id, name, args string) {
		msg.ToolCalls = append(msg.ToolCalls, chatToolCall{
			ID:       id,
			Type:     "function",
			Function: chatFunction{Name: name, Arguments: args},
		})
	}
	var text, refusal, reasoning strings.Builder
	for i := range items {
		item := &items[i]
		switch item.Type {
		case "message":
			item.writeMessage(&text, &refusal)
		case "reasoning":
			reasoning.WriteString(reasoningText(item))
		case "function_call":
			addTool(item.CallID, item.Name, item.Arguments)
		}
	}
	if len(msg.ToolCalls) == 0 {
		for _, t := range a.tools {
			addTool(t.callID, t.name, t.args.String())
		}
	}
	content := cmp.Or(text.String(), a.text.value.String())
	if content != "" || len(msg.ToolCalls) == 0 {
		msg.Content = &content
	}
	if value := cmp.Or(refusal.String(), a.refusal.value.String()); value != "" {
		msg.Refusal = &value
	}
	msg.ReasoningContent = cmp.Or(reasoning.String(), a.reasoning.value.String())
	return msg
}

func (a *conversion) buildResponsesFallback(incomplete bool) ([]byte, error) {
	output := make([]any, 0, 3)
	if a.reasoning.value.Len() > 0 {
		output = append(output, map[string]any{
			"type": "reasoning",
			"summary": []any{
				map[string]any{"type": "summary_text", "text": a.reasoning.value.String()},
			},
		})
	}
	if a.text.value.Len() > 0 || a.refusal.value.Len() > 0 {
		content := make([]any, 0, 2)
		if a.text.value.Len() > 0 {
			content = append(content, map[string]any{"type": "output_text", "text": a.text.value.String()})
		}
		if a.refusal.value.Len() > 0 {
			content = append(content, map[string]any{"type": "refusal", "refusal": a.refusal.value.String()})
		}
		output = append(output, map[string]any{
			"type":    "message",
			"role":    "assistant",
			"content": content,
		})
	}
	for _, t := range a.tools {
		if t.callID == "" || t.name == "" {
			return nil, errToolIncomplete
		}
		item := map[string]any{
			"type":      "function_call",
			"call_id":   t.callID,
			"name":      t.name,
			"arguments": t.args.String(),
		}
		if t.id != "" {
			item["id"] = t.id
		}
		output = append(output, item)
	}
	status := "completed"
	if incomplete {
		status = "incomplete"
	}
	resp := map[string]any{
		"id":         cmp.Or(a.id, "resp_planbridge"),
		"object":     "response",
		"created_at": a.created,
		"status":     status,
		"model":      a.model,
		"output":     output,
	}
	if a.usage != nil {
		resp["usage"] = a.usage
	}
	return json.Marshal(resp)
}

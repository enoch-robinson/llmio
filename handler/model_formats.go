package handler

import (
	"strconv"
	"strings"

	"github.com/atopos31/llmio/service"
	"github.com/gin-gonic/gin"
)

// 管理员声明的是 USD/百万 token。两种对外协议都用 USD/token，
// OpenRouter 需要十进制字符串，LiteLLM 需要数字。未报价不等于免费。
const tokensPerMillion = 1_000_000

func openAIModel(m service.PublicModel) gin.H {
	inputs := []string{"text"}
	if m.Image {
		inputs = append(inputs, "image")
	}
	if m.PDF != nil && *m.PDF {
		inputs = append(inputs, "file")
	}
	params := make([]string, 0, 5)
	if m.ToolCall {
		params = append(params, "tools", "tool_choice")
	}
	if m.StructuredOutput {
		params = append(params, "response_format", "structured_outputs")
	}
	if m.Reasoning != nil && *m.Reasoning {
		params = append(params, "reasoning")
	}
	out := gin.H{
		"id": m.Name, "object": "model", "created": m.CreatedAt.Unix(), "owned_by": "llmio",
		"name": m.DisplayName, "description": m.Description, "endpoints": modelEndpoints(m),
		"architecture": gin.H{
			"modality":         strings.Join(inputs, "+") + "->text",
			"input_modalities": inputs, "output_modalities": []string{"text"},
		},
		"supported_parameters": params,
	}
	if len(m.ReasoningEfforts) > 0 {
		reasoning := gin.H{"supported_efforts": m.ReasoningEfforts}
		if m.DefaultReasoningEffort != "" {
			reasoning["default_effort"] = m.DefaultReasoningEffort
		}
		out["reasoning"] = reasoning
	}
	top := gin.H{}
	if m.ContextLimit > 0 {
		out["context_length"] = m.ContextLimit
		top["context_length"] = m.ContextLimit
	}
	if m.OutputLimit > 0 {
		top["max_completion_tokens"] = m.OutputLimit
	}
	if len(top) > 0 {
		out["top_provider"] = top
	}
	pricing := gin.H{}
	for key, price := range map[string]*float64{
		"prompt": m.InputPrice, "completion": m.OutputPrice, "input_cache_read": m.CacheReadPrice,
	} {
		if price != nil {
			pricing[key] = strconv.FormatFloat(*price/tokensPerMillion, 'f', -1, 64)
		}
	}
	if len(pricing) > 0 {
		out["pricing"] = pricing
	}
	return out
}

func modelEndpoints(m service.PublicModel) []string {
	var endpoints []string
	if m.Chat {
		endpoints = append(endpoints, "/v1/chat/completions")
	}
	if m.Responses {
		endpoints = append(endpoints, "/v1/responses")
	}
	if m.Messages {
		endpoints = append(endpoints, "/v1/messages")
	}
	return endpoints
}

func liteLLMModel(m service.PublicModel) gin.H {
	mode := "chat"
	if m.Responses && !m.Chat {
		mode = "responses"
	}
	info := gin.H{
		"id": m.Name, "mode": mode,
		"supports_function_calling": m.ToolCall,
		"supports_response_schema":  m.StructuredOutput,
		"supports_vision":           m.Image,
		"supported_endpoints":       modelEndpoints(m),
	}
	if m.PDF != nil {
		info["supports_pdf_input"] = *m.PDF
	}
	if m.Reasoning != nil {
		info["supports_reasoning"] = *m.Reasoning
	}
	if len(m.ReasoningEfforts) > 0 {
		info["reasoning_efforts"] = m.ReasoningEfforts
	}
	if m.ReasoningEfforts != nil {
		info["reasoning_effort_levels"] = m.ReasoningEfforts
	}
	if m.DefaultReasoningEffort != "" {
		info["default_reasoning_effort"] = m.DefaultReasoningEffort
	}
	if m.ContextLimit > 0 {
		info["max_input_tokens"] = m.ContextLimit
	}
	if m.OutputLimit > 0 {
		info["max_output_tokens"] = m.OutputLimit
		info["max_tokens"] = m.OutputLimit
	}
	for key, price := range map[string]*float64{
		"input_cost_per_token": m.InputPrice, "output_cost_per_token": m.OutputPrice,
		"cache_read_input_token_cost": m.CacheReadPrice,
	} {
		if price != nil {
			info[key] = *price / tokensPerMillion
		}
	}
	return gin.H{
		"model_name": m.Name, "model_info": info,
		"litellm_params": gin.H{"model": m.Name},
	}
}

func anthropicModel(m service.PublicModel) gin.H {
	capabilities := gin.H{
		"image_input":        gin.H{"supported": m.Image},
		"structured_outputs": gin.H{"supported": m.StructuredOutput},
		"tool_use":           gin.H{"supported": m.ToolCall},
	}
	if m.Reasoning != nil {
		capabilities["thinking"] = gin.H{"supported": *m.Reasoning}
	}
	if m.PDF != nil {
		capabilities["pdf_input"] = gin.H{"supported": *m.PDF}
	}
	if len(m.ReasoningEfforts) != 0 {
		effort := gin.H{}
		for _, level := range m.ReasoningEfforts {
			switch level {
			case "low", "medium", "high", "xhigh", "max":
				effort[level] = gin.H{"supported": true}
			}
		}
		if len(effort) != 0 {
			effort["supported"] = true
			capabilities["effort"] = effort
		}
	}
	out := gin.H{
		"id": m.Name, "type": "model", "created_at": m.CreatedAt.UTC(),
		"display_name": m.DisplayName, "capabilities": capabilities,
	}
	if m.Description != "" {
		out["description"] = m.Description
	}
	if m.ContextLimit > 0 {
		out["max_input_tokens"] = m.ContextLimit
	}
	if m.OutputLimit > 0 {
		out["max_tokens"] = m.OutputLimit
	}
	return out
}

func geminiModel(m service.PublicModel) gin.H {
	out := gin.H{
		"name": "models/" + m.Name, "displayName": m.DisplayName,
		"supportedGenerationMethods": []string{"generateContent", "streamGenerateContent"},
	}
	if m.Description != "" {
		out["description"] = m.Description
	}
	if m.ContextLimit > 0 {
		out["inputTokenLimit"] = m.ContextLimit
	}
	if m.OutputLimit > 0 {
		out["outputTokenLimit"] = m.OutputLimit
	}
	if m.Reasoning != nil {
		out["thinking"] = *m.Reasoning
	}
	return out
}

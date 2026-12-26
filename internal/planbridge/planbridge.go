// Package planbridge converts requests and responses between the public
// OpenAI Responses / Chat Completions shapes and the ChatGPT subscription
// /v1/responses shape.
//
// The subscription endpoint is stream-only and stateless: it requires an
// input array, store:false and stream:true. This package only transforms
// bytes; it never performs network I/O. HTTP wiring, billing and cancellation
// belong to the caller.
package planbridge

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// Prepare converts a client request into the request body for the
// subscription Responses endpoint.
//
// raw is the client request body. model overrides the model in the body when
// non-empty. chat reports whether raw uses the Chat Completions shape
// (messages/tools) instead of the Responses shape (input/tools).
//
// Errors never include request content. Unsupported fields are reported by
// their JSON path so callers can log them safely.
func Prepare(raw []byte, model string, chat bool) ([]byte, error) {
	body, _, err := PrepareWithDrops(raw, model, chat)
	return body, err
}

// PrepareWithDrops also returns the fixed names of parameters removed
// from the subscription request. Never inspect nested tool or schema fields.
func PrepareWithDrops(raw []byte, model string, chat bool) ([]byte, []string, error) {
	body, dropped, _, err := PrepareWithTier(raw, model, chat, "client")
	return body, dropped, err
}

// PrepareWithTier applies the subscription policy and returns the requested
// tier ("default" or "fast"), not the tier actually served.
func PrepareWithTier(raw []byte, model string, chat bool, policy string) ([]byte, []string, string, error) {
	return PrepareWithClientTier(raw, nil, model, chat, policy)
}

// PrepareWithClientTier takes the original client body only when extra_body
// was applied. JSON paths, not just literal keys, can override service_tier.
func PrepareWithClientTier(raw, client []byte, model string, chat bool, policy string) ([]byte, []string, string, error) {
	obj, err := parseObject(raw)
	if err != nil {
		return nil, nil, "", err
	}
	if client != nil {
		original, err := parseObject(client)
		if err != nil {
			return nil, nil, "", err
		}
		delete(obj, "service_tier")
		if v, ok := original["service_tier"]; ok {
			obj["service_tier"] = v
		}
	}
	if err := checkForbidden(obj); err != nil {
		return nil, nil, "", err
	}
	tier, err := applyTier(obj, policy)
	if err != nil {
		return nil, nil, "", err
	}
	var dropped []string
	for _, field := range droppedRequestFields {
		if value, ok := obj[field]; ok {
			delete(obj, field)
			if field == "stream_options" && chat {
				stream, _ := rawBool(obj["stream"])
				var opts map[string]json.RawMessage
				if stream && json.Unmarshal(value, &opts) == nil && len(opts) == 1 && rawPresent(opts["include_usage"]) {
					if _, valid := rawBool(opts["include_usage"]); valid {
						continue // handled locally by AdaptWithOptions
					}
				}
			}
			if rawPresent(value) {
				dropped = append(dropped, field)
			}
		}
	}
	var body []byte
	if chat {
		body, err = prepareChat(obj, model)
	} else {
		body, err = prepareResponses(obj, model)
	}
	if err != nil {
		return nil, nil, "", err
	}
	return body, dropped, tier, nil
}

func normalizeTier(value string) string {
	switch value {
	case "priority", "fast":
		return "fast"
	case "default":
		return "default"
	}
	return ""
}

func applyTier(obj map[string]json.RawMessage, policy string) (string, error) {
	value, err := optionalStringField(obj, "service_tier")
	if err != nil {
		return "", err
	}
	tier := normalizeTier(value)
	if tier == "" && value != "auto" && rawPresent(obj["service_tier"]) {
		return "", invalidField("service_tier", "auto, default, fast or priority")
	}
	switch policy {
	case "", "client":
	case "standard":
		if tier == "fast" {
			return "", unsupportedField("service_tier", "only standard speed is allowed")
		}
		tier = "default"
	case "fast", "prefer_fast":
		if policy == "fast" && tier == "default" {
			return "", unsupportedField("service_tier", "only fast speed is allowed")
		}
		if tier == "" {
			tier = "fast"
		}
	default:
		return "", errors.New("planbridge: invalid service_tier policy")
	}
	if tier == "" {
		delete(obj, "service_tier")
		return "default", nil
	}
	obj["service_tier"] = marshalRaw(tier)
	return tier, nil
}

var errInvalidBody = errors.New("planbridge: request body is not a valid JSON object")

type unsupportedError struct {
	field  string
	reason string
}

func (e *unsupportedError) Error() string {
	return fmt.Sprintf("planbridge: unsupported field %q: %s", e.field, e.reason)
}

func unsupportedField(field, reason string) error {
	return &unsupportedError{field: field, reason: reason}
}

// TierConflict identifies a valid client tier disallowed by this association,
// not an invalid request or a rejected safety constraint.
func TierConflict(err error) bool {
	var unsupported *unsupportedError
	return errors.As(err, &unsupported) && unsupported.field == "service_tier"
}

func invalidField(field, want string) error {
	return fmt.Errorf("planbridge: invalid field %q: expected %s", field, want)
}

func missingField(field string) error {
	return fmt.Errorf("planbridge: missing field %q", field)
}

func parseObject(raw []byte) (map[string]json.RawMessage, error) {
	if len(bytes.TrimSpace(raw)) == 0 {
		return nil, errInvalidBody
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(raw, &obj); err != nil || obj == nil {
		return nil, errInvalidBody
	}
	return obj, nil
}

func isNullRaw(raw json.RawMessage) bool {
	t := bytes.TrimSpace(raw)
	return len(t) == 0 || bytes.Equal(t, []byte("null"))
}

func rawPresent(raw json.RawMessage) bool {
	return !isNullRaw(raw)
}

func rawString(raw json.RawMessage) (string, bool) {
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		return "", false
	}
	return s, true
}

func rawBool(raw json.RawMessage) (bool, bool) {
	var b bool
	if err := json.Unmarshal(raw, &b); err != nil {
		return false, false
	}
	return b, true
}

func rawInt64(raw json.RawMessage) (int64, bool) {
	var n int64
	if err := json.Unmarshal(raw, &n); err != nil {
		return 0, false
	}
	return n, true
}

func marshalRaw(v any) json.RawMessage {
	b, err := json.Marshal(v)
	if err != nil {
		// All values passed here are constructed from JSON-safe primitives.
		return json.RawMessage("null")
	}
	return json.RawMessage(b)
}

func optionalStringField(obj map[string]json.RawMessage, field string) (string, error) {
	r, ok := obj[field]
	if !ok || isNullRaw(r) {
		return "", nil
	}
	s, ok := rawString(r)
	if !ok {
		return "", invalidField(field, "string")
	}
	return s, nil
}

func requiredStringField(obj map[string]json.RawMessage, field, path string) (string, error) {
	r, ok := obj[field]
	if !ok || isNullRaw(r) {
		return "", missingField(path)
	}
	s, ok := rawString(r)
	if !ok {
		return "", invalidField(path, "string")
	}
	if s == "" {
		return "", invalidField(path, "non-empty string")
	}
	return s, nil
}

func decodeObject(raw json.RawMessage, path string) (map[string]json.RawMessage, error) {
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(raw, &obj); err != nil || obj == nil {
		return nil, invalidField(path, "object")
	}
	return obj, nil
}

func isEmptyStringRaw(raw json.RawMessage) bool {
	s, ok := rawString(raw)
	return ok && s == ""
}

// checkForbidden rejects parameters that cannot be honored equivalently by
// the stateless subscription endpoint. Non-critical sampling/telemetry fields
// are dropped separately.
func checkForbidden(obj map[string]json.RawMessage) error {
	if r, ok := obj["previous_response_id"]; ok && rawPresent(r) && !isEmptyStringRaw(r) {
		return unsupportedField("previous_response_id", "stored responses are not supported by the subscription endpoint")
	}
	for _, field := range []string{"conversation", "prompt"} {
		if r, ok := obj[field]; ok && rawPresent(r) {
			return unsupportedField(field, "stored server-side state is not supported by the subscription endpoint")
		}
	}
	if r, ok := obj["background"]; ok && rawPresent(r) {
		b, ok := rawBool(r)
		if !ok {
			return invalidField("background", "boolean")
		}
		if b {
			return unsupportedField("background", "background responses are not supported by the subscription endpoint")
		}
	}
	if r, ok := obj["n"]; ok && rawPresent(r) {
		n, ok := rawInt64(r)
		if !ok {
			return invalidField("n", "integer")
		}
		if n != 1 {
			return unsupportedField("n", "multiple choices are not supported by the subscription endpoint")
		}
	}
	if r, ok := obj["stop"]; ok && rawPresent(r) {
		reject := false
		if s, ok := rawString(r); ok {
			reject = s != ""
		} else {
			var arr []string
			if json.Unmarshal(r, &arr) == nil {
				reject = len(arr) > 0
			} else {
				reject = true
			}
		}
		if reject {
			return unsupportedField("stop", "stop sequences are not supported by the subscription endpoint")
		}
	}
	if r, ok := obj["audio"]; ok && rawPresent(r) {
		return unsupportedField("audio", "audio output is not supported by the subscription endpoint")
	}
	if r, ok := obj["modalities"]; ok && rawPresent(r) {
		var mods []string
		if err := json.Unmarshal(r, &mods); err != nil {
			return invalidField("modalities", "array of strings")
		}
		for _, m := range mods {
			if m != "text" {
				return unsupportedField("modalities", "non-text output modalities are not supported by the subscription endpoint")
			}
		}
	}
	// Never silently discard a safety policy or an explicit tool budget.
	for _, field := range []string{"max_tool_calls", "moderation", "multi_agent"} {
		if r := obj[field]; rawPresent(r) {
			if b, ok := rawBool(r); field == "multi_agent" && ok && !b {
				continue
			}
			return unsupportedField(field, "unsupported by the subscription endpoint")
		}
	}
	for _, field := range []string{"programmatic_tool_calling", "tool_search"} {
		if r, ok := obj[field]; ok && rawPresent(r) {
			return unsupportedField(field, "top-level tool search and programmatic tool calling are not supported by the subscription endpoint")
		}
	}
	return nil
}

var droppedRequestFields = []string{
	"max_output_tokens", "max_tokens", "max_completion_tokens",
	"truncation", "prompt_cache_retention", "multi_agent", "moderation", "max_tool_calls",
	"temperature", "top_p", "top_k", "frequency_penalty", "presence_penalty",
	"logit_bias", "logprobs", "top_logprobs", "seed", "user", "metadata",
	"safety_identifier", "stream_options", "min_p",
	"repetition_penalty", "typical_p", "top_a",
}

func resolveModel(obj map[string]json.RawMessage, override string) (string, error) {
	if override != "" {
		return override, nil
	}
	r, ok := obj["model"]
	if !ok || isNullRaw(r) {
		return "", missingField("model")
	}
	s, ok := rawString(r)
	if !ok {
		return "", invalidField("model", "string")
	}
	if s == "" {
		return "", missingField("model")
	}
	return s, nil
}

func prepareResponses(obj map[string]json.RawMessage, model string) ([]byte, error) {
	modelName, err := resolveModel(obj, model)
	if err != nil {
		return nil, err
	}

	inputRaw, ok := obj["input"]
	if !ok || isNullRaw(inputRaw) {
		return nil, missingField("input")
	}
	inputOut, err := normalizeInput(inputRaw)
	if err != nil {
		return nil, err
	}

	var toolsRaw json.RawMessage
	var additionalTools []any
	if r, ok := obj["tools"]; ok && rawPresent(r) {
		additionalTools, toolsRaw, err = splitResponsesTools(r)
		if err != nil {
			return nil, err
		}
	} else if r, ok := obj["functions"]; ok && rawPresent(r) {
		additionalTools, err = legacyFunctionsAsAdditional(r)
		if err != nil {
			return nil, err
		}
	}
	inputOut, err = prependAdditionalTools(inputOut, additionalTools)
	if err != nil {
		return nil, err
	}

	var toolChoiceRaw json.RawMessage
	if r, ok := obj["tool_choice"]; ok && rawPresent(r) {
		toolChoiceRaw, err = normalizeToolChoice(r, false)
		if err != nil {
			return nil, err
		}
	} else if r, ok := obj["function_call"]; ok && rawPresent(r) {
		toolChoiceRaw, err = convertLegacyFunctionCall(r)
		if err != nil {
			return nil, err
		}
	}

	var reasoningRaw json.RawMessage
	if r, ok := obj["reasoning"]; ok && rawPresent(r) {
		reasoningRaw = r
	}
	if r, ok := obj["reasoning_effort"]; ok && rawPresent(r) {
		s, ok := rawString(r)
		if !ok {
			return nil, invalidField("reasoning_effort", "string")
		}
		reasoningRaw, err = mergeReasoning(reasoningRaw, "effort", s)
		if err != nil {
			return nil, err
		}
	}

	var textRaw json.RawMessage
	if r, ok := obj["text"]; ok && rawPresent(r) {
		textRaw = r
	}
	if r, ok := obj["response_format"]; ok && rawPresent(r) {
		formatRaw, err := convertResponseFormat(r)
		if err != nil {
			return nil, err
		}
		textRaw, err = mergeTextFormat(textRaw, formatRaw)
		if err != nil {
			return nil, err
		}
	}
	if r, ok := obj["verbosity"]; ok && rawPresent(r) {
		s, ok := rawString(r)
		if !ok {
			return nil, invalidField("verbosity", "string")
		}
		textRaw, err = mergeTextField(textRaw, "verbosity", s)
		if err != nil {
			return nil, err
		}
	}

	out := make(map[string]json.RawMessage, len(obj)+4)
	for k, v := range obj {
		switch k {
		case "model", "input", "tools", "functions", "tool_choice", "function_call",
			"reasoning", "reasoning_effort", "text", "response_format", "verbosity",
			"store", "stream", "previous_response_id", "conversation", "prompt",
			"background", "n", "stop", "audio", "modalities":
			continue
		default:
			out[k] = v
		}
	}
	out["model"] = marshalRaw(modelName)
	out["input"] = inputOut
	if toolsRaw != nil {
		out["tools"] = toolsRaw
	}
	if toolChoiceRaw != nil {
		out["tool_choice"] = toolChoiceRaw
	}
	if reasoningRaw != nil {
		out["reasoning"] = reasoningRaw
	}
	if textRaw != nil {
		out["text"] = textRaw
	}
	out["store"] = json.RawMessage("false")
	out["stream"] = json.RawMessage("true")
	return json.Marshal(out)
}

func prepareChat(obj map[string]json.RawMessage, model string) ([]byte, error) {
	modelName, err := resolveModel(obj, model)
	if err != nil {
		return nil, err
	}

	messagesRaw, ok := obj["messages"]
	if !ok || isNullRaw(messagesRaw) {
		return nil, missingField("messages")
	}
	inputOut, err := convertChatMessages(messagesRaw)
	if err != nil {
		return nil, err
	}

	var toolsRaw json.RawMessage
	var additionalTools []any
	if r, ok := obj["tools"]; ok && rawPresent(r) {
		additionalTools, err = splitChatTools(r)
		if err != nil {
			return nil, err
		}
	} else if r, ok := obj["functions"]; ok && rawPresent(r) {
		additionalTools, err = legacyFunctionsAsAdditional(r)
		if err != nil {
			return nil, err
		}
	}
	inputOut, err = prependAdditionalTools(inputOut, additionalTools)
	if err != nil {
		return nil, err
	}

	var toolChoiceRaw json.RawMessage
	if r, ok := obj["tool_choice"]; ok && rawPresent(r) {
		toolChoiceRaw, err = normalizeToolChoice(r, true)
		if err != nil {
			return nil, err
		}
	} else if r, ok := obj["function_call"]; ok && rawPresent(r) {
		toolChoiceRaw, err = convertLegacyFunctionCall(r)
		if err != nil {
			return nil, err
		}
	}

	var reasoningRaw json.RawMessage
	if r, ok := obj["reasoning"]; ok && rawPresent(r) {
		reasoningRaw = r
	}
	if r, ok := obj["reasoning_effort"]; ok && rawPresent(r) {
		s, ok := rawString(r)
		if !ok {
			return nil, invalidField("reasoning_effort", "string")
		}
		reasoningRaw, err = mergeReasoning(reasoningRaw, "effort", s)
		if err != nil {
			return nil, err
		}
	}

	var textRaw json.RawMessage
	if r, ok := obj["text"]; ok && rawPresent(r) {
		textRaw = r
	}
	if r, ok := obj["response_format"]; ok && rawPresent(r) {
		formatRaw, err := convertResponseFormat(r)
		if err != nil {
			return nil, err
		}
		textRaw, err = mergeTextFormat(textRaw, formatRaw)
		if err != nil {
			return nil, err
		}
	}
	if r, ok := obj["verbosity"]; ok && rawPresent(r) {
		s, ok := rawString(r)
		if !ok {
			return nil, invalidField("verbosity", "string")
		}
		textRaw, err = mergeTextField(textRaw, "verbosity", s)
		if err != nil {
			return nil, err
		}
	}

	out := map[string]json.RawMessage{
		"model":  marshalRaw(modelName),
		"input":  inputOut,
		"store":  json.RawMessage("false"),
		"stream": json.RawMessage("true"),
	}
	if toolsRaw != nil {
		out["tools"] = toolsRaw
	}
	if toolChoiceRaw != nil {
		out["tool_choice"] = toolChoiceRaw
	}
	if reasoningRaw != nil {
		out["reasoning"] = reasoningRaw
	}
	if textRaw != nil {
		out["text"] = textRaw
	}
	for _, k := range []string{"include", "parallel_tool_calls", "prompt_cache_key", "prompt_cache_options", "instructions", "service_tier"} {
		if r, ok := obj[k]; ok && rawPresent(r) {
			out[k] = r
		}
	}
	return json.Marshal(out)
}

func normalizeInput(raw json.RawMessage) (json.RawMessage, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return nil, missingField("input")
	}
	switch trimmed[0] {
	case '"':
		var s string
		if err := json.Unmarshal(trimmed, &s); err != nil {
			return nil, invalidField("input", "string or array")
		}
		item := newMessageItem("user", []any{map[string]any{"type": "input_text", "text": s}})
		return marshalRaw([]any{item}), nil
	case '[':
		var items []json.RawMessage
		if err := json.Unmarshal(trimmed, &items); err != nil {
			return nil, invalidField("input", "string or array")
		}
		out := make([]any, 0, len(items))
		for i, itemRaw := range items {
			item, err := normalizeInputItem(itemRaw, fmt.Sprintf("input[%d]", i))
			if err != nil {
				return nil, err
			}
			out = append(out, item)
		}
		return marshalRaw(out), nil
	default:
		return nil, invalidField("input", "string or array")
	}
}

func newMessageItem(role string, content any) map[string]any {
	return map[string]any{"type": "message", "role": role, "content": content}
}

func textPartType(role string) string {
	if role == "assistant" {
		return "output_text"
	}
	return "input_text"
}

func normalizeInputItem(raw json.RawMessage, path string) (any, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) > 0 && trimmed[0] == '"' {
		var s string
		if err := json.Unmarshal(trimmed, &s); err != nil {
			return nil, invalidField(path, "object or string")
		}
		return newMessageItem("user", []any{map[string]any{"type": "input_text", "text": s}}), nil
	}
	obj, err := decodeObject(trimmed, path)
	if err != nil {
		return nil, err
	}
	typ, _ := optionalStringField(obj, "type")
	if typ == "" {
		if _, hasRole := obj["role"]; hasRole {
			typ = "message"
		} else {
			return nil, missingField(path + ".type")
		}
	}
	switch typ {
	case "message":
		role, err := requiredStringField(obj, "role", path+".role")
		if err != nil {
			return nil, err
		}
		if role == "system" {
			role = "developer"
		}
		switch role {
		case "user", "assistant", "developer":
		default:
			return nil, unsupportedField(path+".role", "unsupported message role")
		}
		contentRaw, ok := obj["content"]
		if !ok || isNullRaw(contentRaw) {
			return nil, missingField(path + ".content")
		}
		parts, err := normalizeMessageContent(contentRaw, role, path+".content")
		if err != nil {
			return nil, err
		}
		// Copy all original fields so vendor/new fields are not lost; only
		// type/role/content are normalized.
		item := make(map[string]any, len(obj))
		for k, v := range obj {
			item[k] = v
		}
		item["type"] = "message"
		item["role"] = role
		item["content"] = parts
		return item, nil
	case "function_call":
		if _, err := requiredStringField(obj, "name", path+".name"); err != nil {
			return nil, err
		}
		callID, err := requiredStringField(obj, "call_id", path+".call_id")
		if err != nil {
			return nil, err
		}
		_ = callID // preserved verbatim; never substituted from id
		item := make(map[string]any, len(obj))
		for k, v := range obj {
			item[k] = v
		}
		if r, ok := obj["arguments"]; ok && rawPresent(r) {
			if _, ok := rawString(r); !ok {
				item["arguments"] = string(bytes.TrimSpace(r))
			}
		}
		return item, nil
	case "function_call_output":
		if _, err := requiredStringField(obj, "call_id", path+".call_id"); err != nil {
			return nil, err
		}
		output, err := normalizeToolOutput(obj["output"], path+".output", false)
		if err != nil {
			return nil, err
		}
		obj["output"] = marshalRaw(output)
		return obj, nil
	case "web_search_call":
		if _, err := requiredStringField(obj, "id", path+".id"); err != nil {
			return nil, err
		}
		status, err := requiredStringField(obj, "status", path+".status")
		if err != nil {
			return nil, err
		}
		if status != "completed" {
			return nil, unsupportedField(path+".status", "only completed web searches can be replayed")
		}
		// Older histories omit action; retain opaque sources and query details.
		if rawPresent(obj["action"]) {
			action, err := decodeObject(obj["action"], path+".action")
			if err != nil {
				return nil, err
			}
			kind, err := requiredStringField(action, "type", path+".action.type")
			if err != nil {
				return nil, err
			}
			switch kind {
			case "search", "open_page", "find_in_page":
			default:
				return nil, unsupportedField(path+".action.type", "unsupported web search action")
			}
		}
		return json.RawMessage(trimmed), nil
	case "reasoning":
		// Preserve the reasoning item verbatim (including encrypted_content and
		// any new fields); reasoning is opaque to the converter.
		return json.RawMessage(trimmed), nil
	case "additional_tools":
		// Tool definitions are not message content and cannot mark a breakpoint.
		if rawPresent(obj["prompt_cache_breakpoint"]) {
			return nil, unsupportedField(path+".prompt_cache_breakpoint", "additional_tools does not support cache breakpoints")
		}
		if err := rejectUnsupportedNestedTools(obj, path, 0); err != nil {
			return nil, err
		}
		return json.RawMessage(trimmed), nil
	case "custom_tool_call", "custom_tool_call_output":
		// Custom tool history is opaque here; preserve call IDs, names and
		// inputs exactly instead of translating them into function_call items.
		return json.RawMessage(trimmed), nil
	case "item_reference":
		return nil, unsupportedField(path, "stored item references are not supported by the subscription endpoint")
	case "mcp_call", "mcp_list_tools", "mcp_approval_request", "mcp_approval_response",
		"image_generation_call", "file_search_call", "code_interpreter_call",
		"computer_call", "computer_call_output":
		return nil, unsupportedField(path, "hosted tool history is not supported by the subscription endpoint")
	default:
		return nil, unsupportedField(path, "unsupported input item type")
	}
}

func normalizeMessageContent(raw json.RawMessage, role, path string) ([]any, error) {
	trimmed := bytes.TrimSpace(raw)
	switch trimmed[0] {
	case '"':
		var s string
		if err := json.Unmarshal(trimmed, &s); err != nil {
			return nil, invalidField(path, "string or array")
		}
		return []any{map[string]any{"type": textPartType(role), "text": s}}, nil
	case '[':
		var parts []json.RawMessage
		if err := json.Unmarshal(trimmed, &parts); err != nil {
			return nil, invalidField(path, "string or array")
		}
		out := make([]any, 0, len(parts))
		for i, p := range parts {
			part, err := normalizeContentPart(p, role, fmt.Sprintf("%s[%d]", path, i))
			if err != nil {
				return nil, err
			}
			out = append(out, part)
		}
		return out, nil
	default:
		return nil, invalidField(path, "string or array")
	}
}

func normalizeContentPart(raw json.RawMessage, role, path string) (any, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) > 0 && trimmed[0] == '"' {
		var s string
		if err := json.Unmarshal(trimmed, &s); err != nil {
			return nil, invalidField(path, "object or string")
		}
		return map[string]any{"type": textPartType(role), "text": s}, nil
	}
	obj, err := decodeObject(trimmed, path)
	if err != nil {
		return nil, err
	}
	typ, err := optionalStringField(obj, "type")
	if err != nil {
		return nil, invalidField(path+".type", "string")
	}
	if typ == "" {
		return nil, missingField(path + ".type")
	}
	switch typ {
	case "text", "input_text", "output_text":
		text := ""
		if r, ok := obj["text"]; ok && rawPresent(r) {
			s, ok := rawString(r)
			if !ok {
				return nil, invalidField(path+".text", "string")
			}
			text = s
		}
		part := map[string]any{"type": textPartType(role), "text": text}
		if role == "assistant" && rawPresent(obj["annotations"]) {
			part["annotations"] = obj["annotations"]
		}
		return withCacheBreakpoint(part, obj["prompt_cache_breakpoint"]), nil
	case "refusal":
		refusal := ""
		if r, ok := obj["refusal"]; ok && rawPresent(r) {
			s, ok := rawString(r)
			if !ok {
				return nil, invalidField(path+".refusal", "string")
			}
			refusal = s
		}
		return withCacheBreakpoint(map[string]any{"type": "refusal", "refusal": refusal}, obj["prompt_cache_breakpoint"]), nil
	case "input_image", "image_url":
		return normalizeImagePart(obj, path)
	case "input_file":
		return inlineFile(obj, path, obj["prompt_cache_breakpoint"])
	default:
		return nil, unsupportedField(path, "unsupported content part type")
	}
}

func withCacheBreakpoint(part map[string]any, breakpoint json.RawMessage) map[string]any {
	if rawPresent(breakpoint) {
		part["prompt_cache_breakpoint"] = breakpoint
	}
	return part
}

func inlineFile(obj map[string]json.RawMessage, path string, breakpoint json.RawMessage) (any, error) {
	for _, key := range []string{"file_id", "file_url"} {
		if rawPresent(obj[key]) {
			return nil, unsupportedField(path+"."+key, "file references are not supported by the subscription endpoint")
		}
	}
	data, err := requiredStringField(obj, "file_data", path+".file_data")
	if err != nil {
		return nil, err
	}
	name, err := requiredStringField(obj, "filename", path+".filename")
	if err != nil {
		return nil, err
	}
	return withCacheBreakpoint(map[string]any{"type": "input_file", "filename": name, "file_data": data}, breakpoint), nil
}

func normalizeImagePart(obj map[string]json.RawMessage, path string) (any, error) {
	if rawPresent(obj["file_id"]) {
		return nil, unsupportedField(path+".file_id", "stored images are not supported by the subscription endpoint")
	}
	out := map[string]any{"type": "input_image"}
	url := ""
	detail := ""
	if r, ok := obj["image_url"]; ok && rawPresent(r) {
		if s, ok := rawString(r); ok {
			url = s
		} else {
			imgObj, err := decodeObject(r, path+".image_url")
			if err != nil {
				return nil, err
			}
			if u, ok := imgObj["url"]; ok && rawPresent(u) {
				s, ok := rawString(u)
				if !ok {
					return nil, invalidField(path+".image_url.url", "string")
				}
				url = s
			}
			if d, ok := imgObj["detail"]; ok && rawPresent(d) {
				s, ok := rawString(d)
				if !ok {
					return nil, invalidField(path+".image_url.detail", "string")
				}
				detail = s
			}
		}
	}
	if url != "" {
		out["image_url"] = url
	}
	if r, ok := obj["detail"]; ok && rawPresent(r) {
		s, ok := rawString(r)
		if !ok {
			return nil, invalidField(path+".detail", "string")
		}
		detail = s
	}
	if detail != "" {
		out["detail"] = detail
	}
	if url == "" {
		return nil, missingField(path + ".image_url")
	}
	return withCacheBreakpoint(out, obj["prompt_cache_breakpoint"]), nil
}

func normalizeToolOutput(raw json.RawMessage, path string, chat bool) (any, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil, missingField(path)
	}
	switch trimmed[0] {
	case '"':
		return json.RawMessage(trimmed), nil
	case '[':
		var parts []json.RawMessage
		if err := json.Unmarshal(trimmed, &parts); err != nil {
			return nil, invalidField(path, "string or array")
		}
		out := make([]any, 0, len(parts))
		for i, p := range parts {
			var nativeMedia bool
			if !chat {
				// Responses also carries opaque vendor results. Inspect only
				// protocol media and references, not arbitrary tool data.
				var header struct {
					Type string `json:"type"`
				}
				_ = json.Unmarshal(p, &header)
				switch header.Type {
				case "input_image", "input_file":
					nativeMedia = true
				case "image_url", "file", "item_reference":
				default:
					out = append(out, p)
					continue
				}
			}
			part, err := convertChatContentPart(p, "tool", fmt.Sprintf("%s[%d]", path, i))
			if err != nil {
				return nil, err
			}
			if nativeMedia {
				// Validate without discarding Responses-specific metadata.
				part = p
			}
			out = append(out, part)
		}
		if chat {
			return collapseChatToolText(out), nil
		}
		return out, nil
	default:
		return nil, invalidField(path, "string or array")
	}
}

func unsupportedResponsesToolReason(typ string) (string, bool) {
	switch typ {
	case "", "function", "custom", "namespace", "additional_tools", "web_search", "web_search_preview", "web_search_preview_2025_03_11":
		return "", false
	case "mcp", "image_generation", "file_search", "code_interpreter",
		"computer_use_preview", "computer_use", "computer", "local_shell",
		"programmatic_tool_calling", "tool_search":
		return fmt.Sprintf("tool type %q is not supported by the subscription endpoint", typ), true
	}
	return "unsupported tool type", true
}

func isNamespacedTool(obj map[string]json.RawMessage) bool {
	r, ok := obj["namespace"]
	return ok && rawPresent(r) && !isEmptyStringRaw(r)
}

func toolTypeReason(typ string) string {
	if reason, ok := unsupportedResponsesToolReason(typ); ok {
		return reason
	}
	return "unsupported tool type"
}

// Follow only protocol containers. A function schema or custom format can
// legitimately contain an unrelated field named "tools".
func rejectUnsupportedNestedTools(obj map[string]json.RawMessage, path string, depth int) error {
	r, ok := obj["tools"]
	if !ok || isNullRaw(r) {
		return nil
	}
	if depth >= 8 {
		return unsupportedField(path+".tools", "tool containers nested too deeply")
	}
	var arr []json.RawMessage
	if err := json.Unmarshal(r, &arr); err != nil {
		return invalidField(path+".tools", "array")
	}
	for i, tr := range arr {
		child := fmt.Sprintf("%s.tools[%d]", path, i)
		item, err := decodeObject(tr, child)
		if err != nil {
			return err
		}
		typ, err := optionalStringField(item, "type")
		if err != nil {
			return invalidField(child+".type", "string")
		}
		switch typ {
		case "namespace", "additional_tools", "allowed_tools":
			if err := rejectUnsupportedNestedTools(item, child, depth+1); err != nil {
				return err
			}
			continue
		}
		if reason, bad := unsupportedResponsesToolReason(typ); bad {
			return unsupportedField(child, reason)
		}
	}
	return nil
}

// splitResponsesTools separates top-level ungrouped function/custom tools
// (which the subscription endpoint takes through additional_tools input items)
// from other top-level tools such as namespaces and web search. Existing
// namespace groupings are kept intact and every tool name is preserved.
func splitResponsesTools(raw json.RawMessage) (additional []any, remaining json.RawMessage, err error) {
	var remainingList []any
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '[' {
		return nil, nil, invalidField("tools", "array")
	}
	var arr []json.RawMessage
	if err := json.Unmarshal(trimmed, &arr); err != nil {
		return nil, nil, invalidField("tools", "array")
	}
	for i, tr := range arr {
		path := fmt.Sprintf("tools[%d]", i)
		obj, err := decodeObject(tr, path)
		if err != nil {
			return nil, nil, err
		}
		typ, _ := optionalStringField(obj, "type")
		if typ == "" {
			if _, ok := obj["function"]; ok {
				typ = "function"
			} else {
				return nil, nil, missingField(path + ".type")
			}
		}
		if reason, bad := unsupportedResponsesToolReason(typ); bad {
			return nil, nil, unsupportedField(path, reason)
		}
		switch typ {
		case "function":
			if nested, ok := obj["function"]; ok && rawPresent(nested) {
				tool, err := convertFunctionTool(obj, nested, path)
				if err != nil {
					return nil, nil, err
				}
				if isNamespacedTool(obj) {
					remainingList = append(remainingList, tool)
				} else {
					additional = append(additional, tool)
				}
				continue
			}
			if _, err := requiredStringField(obj, "name", path+".name"); err != nil {
				return nil, nil, err
			}
			if isNamespacedTool(obj) {
				remainingList = append(remainingList, json.RawMessage(tr))
			} else {
				additional = append(additional, json.RawMessage(tr))
			}
		case "custom":
			if isNamespacedTool(obj) {
				remainingList = append(remainingList, json.RawMessage(tr))
			} else {
				additional = append(additional, json.RawMessage(tr))
			}
		default:
			if typ == "namespace" || typ == "additional_tools" {
				if err := rejectUnsupportedNestedTools(obj, path, 0); err != nil {
					return nil, nil, err
				}
			}
			// Namespaces, web search and other allowed top-level tools stay
			// at the top level verbatim.
			remainingList = append(remainingList, json.RawMessage(tr))
		}
	}
	if len(remainingList) == 0 {
		return additional, nil, nil
	}
	return additional, marshalRaw(remainingList), nil
}

func splitChatTools(raw json.RawMessage) (additional []any, err error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '[' {
		return nil, invalidField("tools", "array")
	}
	var arr []json.RawMessage
	if err := json.Unmarshal(trimmed, &arr); err != nil {
		return nil, invalidField("tools", "array")
	}
	for i, tr := range arr {
		path := fmt.Sprintf("tools[%d]", i)
		obj, err := decodeObject(tr, path)
		if err != nil {
			return nil, err
		}
		typ, _ := optionalStringField(obj, "type")
		if typ == "" {
			typ = "function"
		}
		if typ != "function" {
			if reason, bad := unsupportedResponsesToolReason(typ); bad {
				return nil, unsupportedField(path, reason)
			}
			return nil, unsupportedField(path, "unsupported tool type")
		}
		nested, ok := obj["function"]
		if !ok || !rawPresent(nested) {
			if _, err := requiredStringField(obj, "name", path+".name"); err != nil {
				return nil, err
			}
			additional = append(additional, json.RawMessage(tr))
			continue
		}
		tool, err := convertFunctionTool(obj, nested, path)
		if err != nil {
			return nil, err
		}
		additional = append(additional, tool)
	}
	return additional, nil
}

func prependAdditionalTools(inputRaw json.RawMessage, tools []any) (json.RawMessage, error) {
	if len(tools) == 0 {
		return inputRaw, nil
	}
	var items []json.RawMessage
	if err := json.Unmarshal(inputRaw, &items); err != nil {
		return nil, errInvalidBody
	}
	out := make([]any, 0, len(items)+1)
	out = append(out, map[string]any{
		"type":  "additional_tools",
		"role":  "developer",
		"tools": tools,
	})
	for _, item := range items {
		out = append(out, json.RawMessage(item))
	}
	return marshalRaw(out), nil
}

func convertFunctionTool(outer map[string]json.RawMessage, nestedRaw json.RawMessage, path string) (map[string]any, error) {
	fn, err := decodeObject(nestedRaw, path+".function")
	if err != nil {
		return nil, err
	}
	name, err := requiredStringField(fn, "name", path+".function.name")
	if err != nil {
		return nil, err
	}
	tool := map[string]any{"type": "function", "name": name}
	if r, ok := fn["description"]; ok && rawPresent(r) {
		s, ok := rawString(r)
		if !ok {
			return nil, invalidField(path+".function.description", "string")
		}
		tool["description"] = s
	}
	if r, ok := fn["parameters"]; ok && rawPresent(r) {
		tool["parameters"] = r
	}
	if r, ok := fn["strict"]; ok && rawPresent(r) {
		b, ok := rawBool(r)
		if !ok {
			return nil, invalidField(path+".function.strict", "boolean")
		}
		tool["strict"] = b
	}
	// Preserve outer function-tool extras (for example format) when present.
	for k, v := range outer {
		if k == "type" || k == "function" {
			continue
		}
		if _, exists := tool[k]; !exists {
			tool[k] = v
		}
	}
	return tool, nil
}

func convertLegacyFunctions(raw json.RawMessage) (json.RawMessage, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '[' {
		return nil, invalidField("functions", "array")
	}
	var arr []json.RawMessage
	if err := json.Unmarshal(trimmed, &arr); err != nil {
		return nil, invalidField("functions", "array")
	}
	out := make([]any, 0, len(arr))
	for i, fr := range arr {
		path := fmt.Sprintf("functions[%d]", i)
		obj, err := decodeObject(fr, path)
		if err != nil {
			return nil, err
		}
		name, err := requiredStringField(obj, "name", path+".name")
		if err != nil {
			return nil, err
		}
		tool := map[string]any{"type": "function", "name": name}
		if r, ok := obj["description"]; ok && rawPresent(r) {
			s, ok := rawString(r)
			if !ok {
				return nil, invalidField(path+".description", "string")
			}
			tool["description"] = s
		}
		if r, ok := obj["parameters"]; ok && rawPresent(r) {
			tool["parameters"] = r
		}
		if r, ok := obj["strict"]; ok && rawPresent(r) {
			b, ok := rawBool(r)
			if !ok {
				return nil, invalidField(path+".strict", "boolean")
			}
			tool["strict"] = b
		}
		out = append(out, tool)
	}
	return marshalRaw(out), nil
}

func legacyFunctionsAsAdditional(raw json.RawMessage) ([]any, error) {
	converted, err := convertLegacyFunctions(raw)
	if err != nil {
		return nil, err
	}
	var tools []any
	if err := json.Unmarshal(converted, &tools); err != nil {
		return nil, errInvalidBody
	}
	return tools, nil
}

func normalizeToolChoice(raw json.RawMessage, chat bool) (json.RawMessage, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return nil, missingField("tool_choice")
	}
	if trimmed[0] == '"' {
		s, ok := rawString(trimmed)
		if !ok {
			return nil, invalidField("tool_choice", "string or object")
		}
		switch s {
		case "auto", "none", "required":
			return trimmed, nil
		default:
			return nil, unsupportedField("tool_choice", "unsupported tool choice")
		}
	}
	obj, err := decodeObject(trimmed, "tool_choice")
	if err != nil {
		return nil, err
	}
	typ, err := optionalStringField(obj, "type")
	if err != nil {
		return nil, invalidField("tool_choice.type", "string")
	}
	if typ == "" {
		return nil, missingField("tool_choice.type")
	}
	if !chat && (typ == "allowed_tools" || typ == "namespace" || typ == "additional_tools") {
		if err := rejectUnsupportedNestedTools(obj, "tool_choice", 0); err != nil {
			return nil, err
		}
		return trimmed, nil
	}
	if typ != "function" {
		if reason, bad := unsupportedResponsesToolReason(typ); bad {
			return nil, unsupportedField("tool_choice", reason)
		}
		if chat {
			return nil, unsupportedField("tool_choice", "unsupported tool choice")
		}
		return trimmed, nil
	}
	if nested, ok := obj["function"]; ok && rawPresent(nested) {
		fn, err := decodeObject(nested, "tool_choice.function")
		if err != nil {
			return nil, err
		}
		name, err := requiredStringField(fn, "name", "tool_choice.function.name")
		if err != nil {
			return nil, err
		}
		return marshalRaw(map[string]any{"type": "function", "name": name}), nil
	}
	if _, err := requiredStringField(obj, "name", "tool_choice.name"); err != nil {
		return nil, err
	}
	return trimmed, nil
}

func convertLegacyFunctionCall(raw json.RawMessage) (json.RawMessage, error) {
	trimmed := bytes.TrimSpace(raw)
	if trimmed[0] == '"' {
		s, ok := rawString(trimmed)
		if !ok {
			return nil, invalidField("function_call", "string or object")
		}
		switch s {
		case "auto", "none":
			return trimmed, nil
		default:
			return nil, unsupportedField("function_call", "unsupported function call mode")
		}
	}
	obj, err := decodeObject(trimmed, "function_call")
	if err != nil {
		return nil, err
	}
	name, err := requiredStringField(obj, "name", "function_call.name")
	if err != nil {
		return nil, err
	}
	return marshalRaw(map[string]any{"type": "function", "name": name}), nil
}

func mergeReasoning(raw json.RawMessage, field string, value any) (json.RawMessage, error) {
	obj := map[string]json.RawMessage{}
	if rawPresent(raw) {
		var err error
		obj, err = decodeObject(raw, "reasoning")
		if err != nil {
			return nil, err
		}
	}
	obj[field] = marshalRaw(value)
	return marshalRaw(obj), nil
}

func mergeTextFormat(raw json.RawMessage, format json.RawMessage) (json.RawMessage, error) {
	obj := map[string]json.RawMessage{}
	if rawPresent(raw) {
		var err error
		obj, err = decodeObject(raw, "text")
		if err != nil {
			return nil, err
		}
	}
	obj["format"] = format
	return marshalRaw(obj), nil
}

func mergeTextField(raw json.RawMessage, field string, value any) (json.RawMessage, error) {
	obj := map[string]json.RawMessage{}
	if rawPresent(raw) {
		var err error
		obj, err = decodeObject(raw, "text")
		if err != nil {
			return nil, err
		}
	}
	obj[field] = marshalRaw(value)
	return marshalRaw(obj), nil
}

func convertResponseFormat(raw json.RawMessage) (json.RawMessage, error) {
	obj, err := decodeObject(raw, "response_format")
	if err != nil {
		return nil, err
	}
	typ, err := optionalStringField(obj, "type")
	if err != nil {
		return nil, invalidField("response_format.type", "string")
	}
	switch typ {
	case "text", "json_object":
		return marshalRaw(map[string]any{"type": typ}), nil
	case "json_schema":
		nested, ok := obj["json_schema"]
		if !ok || !rawPresent(nested) {
			return nil, missingField("response_format.json_schema")
		}
		schemaObj, err := decodeObject(nested, "response_format.json_schema")
		if err != nil {
			return nil, err
		}
		name, err := requiredStringField(schemaObj, "name", "response_format.json_schema.name")
		if err != nil {
			return nil, err
		}
		schema, ok := schemaObj["schema"]
		if !ok || !rawPresent(schema) {
			return nil, missingField("response_format.json_schema.schema")
		}
		out := map[string]any{"type": "json_schema", "name": name, "schema": schema}
		if r, ok := schemaObj["description"]; ok && rawPresent(r) {
			s, ok := rawString(r)
			if !ok {
				return nil, invalidField("response_format.json_schema.description", "string")
			}
			out["description"] = s
		}
		if r, ok := schemaObj["strict"]; ok && rawPresent(r) {
			b, ok := rawBool(r)
			if !ok {
				return nil, invalidField("response_format.json_schema.strict", "boolean")
			}
			out["strict"] = b
		}
		return marshalRaw(out), nil
	default:
		return nil, unsupportedField("response_format", "unsupported response format type")
	}
}

func convertChatMessages(raw json.RawMessage) (json.RawMessage, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '[' {
		return nil, invalidField("messages", "array")
	}
	var msgs []json.RawMessage
	if err := json.Unmarshal(trimmed, &msgs); err != nil {
		return nil, invalidField("messages", "array")
	}
	if len(msgs) == 0 {
		return nil, invalidField("messages", "non-empty array")
	}
	out := make([]any, 0, len(msgs))
	for i, mr := range msgs {
		items, err := convertChatMessage(mr, fmt.Sprintf("messages[%d]", i))
		if err != nil {
			return nil, err
		}
		out = append(out, items...)
	}
	return marshalRaw(out), nil
}

func convertChatMessage(raw json.RawMessage, path string) ([]any, error) {
	obj, err := decodeObject(raw, path)
	if err != nil {
		return nil, err
	}
	role, err := requiredStringField(obj, "role", path+".role")
	if err != nil {
		return nil, err
	}
	switch role {
	case "system", "developer", "user":
		outRole := role
		if outRole == "system" {
			outRole = "developer"
		}
		contentRaw, ok := obj["content"]
		if !ok || isNullRaw(contentRaw) {
			return nil, missingField(path + ".content")
		}
		parts, err := convertChatContent(contentRaw, outRole, path+".content")
		if err != nil {
			return nil, err
		}
		return []any{newMessageItem(outRole, parts)}, nil
	case "assistant":
		items := make([]any, 0, 2)
		var parts []any
		if contentRaw, ok := obj["content"]; ok && rawPresent(contentRaw) {
			parts, err = convertChatContent(contentRaw, "assistant", path+".content")
			if err != nil {
				return nil, err
			}
		}
		if rawPresent(obj["refusal"]) {
			refusal, ok := rawString(obj["refusal"])
			if !ok {
				return nil, invalidField(path+".refusal", "string")
			}
			if refusal != "" {
				parts = append(parts, map[string]any{"type": "refusal", "refusal": refusal})
			}
		}
		if len(parts) > 0 {
			items = append(items, newMessageItem("assistant", parts))
		}
		if tcRaw, ok := obj["tool_calls"]; ok && rawPresent(tcRaw) {
			tcs, err := convertChatToolCalls(tcRaw, path+".tool_calls")
			if err != nil {
				return nil, err
			}
			items = append(items, tcs...)
		}
		if fcRaw, ok := obj["function_call"]; ok && rawPresent(fcRaw) {
			return nil, unsupportedField(path+".function_call", "legacy function_call messages are not supported")
		}
		return items, nil
	case "tool":
		callIDRaw, ok := obj["tool_call_id"]
		if !ok || isNullRaw(callIDRaw) {
			return nil, missingField(path + ".tool_call_id")
		}
		callID, ok := rawString(callIDRaw)
		if !ok {
			return nil, invalidField(path+".tool_call_id", "string")
		}
		if callID == "" {
			return nil, missingField(path + ".tool_call_id")
		}
		contentRaw, ok := obj["content"]
		if !ok || isNullRaw(contentRaw) {
			return nil, missingField(path + ".content")
		}
		output, err := normalizeToolOutput(contentRaw, path+".content", true)
		if err != nil {
			return nil, err
		}
		return []any{map[string]any{
			"type":    "function_call_output",
			"call_id": callID,
			"output":  output,
		}}, nil
	default:
		return nil, unsupportedField(path+".role", "unsupported message role")
	}
}

func convertChatContent(raw json.RawMessage, role, path string) ([]any, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil, missingField(path)
	}
	switch trimmed[0] {
	case '"':
		var s string
		if err := json.Unmarshal(trimmed, &s); err != nil {
			return nil, invalidField(path, "string or array")
		}
		return []any{map[string]any{"type": textPartType(role), "text": s}}, nil
	case '[':
		var parts []json.RawMessage
		if err := json.Unmarshal(trimmed, &parts); err != nil {
			return nil, invalidField(path, "string or array")
		}
		out := make([]any, 0, len(parts))
		for i, p := range parts {
			part, err := convertChatContentPart(p, role, fmt.Sprintf("%s[%d]", path, i))
			if err != nil {
				return nil, err
			}
			out = append(out, part)
		}
		return out, nil
	default:
		return nil, invalidField(path, "string or array")
	}
}

func convertChatContentPart(raw json.RawMessage, role, path string) (any, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) > 0 && trimmed[0] == '"' {
		var s string
		if err := json.Unmarshal(trimmed, &s); err != nil {
			return nil, invalidField(path, "object or string")
		}
		return map[string]any{"type": textPartType(role), "text": s}, nil
	}
	obj, err := decodeObject(trimmed, path)
	if err != nil {
		return nil, err
	}
	typ, err := optionalStringField(obj, "type")
	if err != nil {
		return nil, invalidField(path+".type", "string")
	}
	switch typ {
	case "text", "input_text", "output_text":
		text, err := optionalStringField(obj, "text")
		if err != nil {
			return nil, invalidField(path+".text", "string")
		}
		part := map[string]any{"type": textPartType(role), "text": text}
		return withCacheBreakpoint(part, obj["prompt_cache_breakpoint"]), nil
	case "image_url", "input_image":
		return normalizeImagePart(obj, path)
	case "file":
		if role != "user" && role != "tool" {
			return nil, unsupportedField(path, "file parts require a user or tool message")
		}
		file, err := decodeObject(obj["file"], path+".file")
		if err != nil {
			return nil, err
		}
		return inlineFile(file, path+".file", obj["prompt_cache_breakpoint"])
	case "input_file":
		return inlineFile(obj, path, obj["prompt_cache_breakpoint"])
	case "refusal":
		refusal := ""
		if r, ok := obj["refusal"]; ok && rawPresent(r) {
			s, ok := rawString(r)
			if !ok {
				return nil, invalidField(path+".refusal", "string")
			}
			refusal = s
		}
		return withCacheBreakpoint(map[string]any{"type": "refusal", "refusal": refusal}, obj["prompt_cache_breakpoint"]), nil
	default:
		return nil, unsupportedField(path, "unsupported content part type")
	}
}

func collapseChatToolText(parts []any) any {
	var b strings.Builder
	for _, p := range parts {
		part, ok := p.(map[string]any)
		if !ok || part["type"] != "input_text" || part["prompt_cache_breakpoint"] != nil {
			return parts
		}
		if s, ok := part["text"].(string); ok {
			b.WriteString(s)
		}
	}
	return b.String()
}

func convertChatToolCalls(raw json.RawMessage, path string) ([]any, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '[' {
		return nil, invalidField(path, "array")
	}
	var arr []json.RawMessage
	if err := json.Unmarshal(trimmed, &arr); err != nil {
		return nil, invalidField(path, "array")
	}
	out := make([]any, 0, len(arr))
	for i, tr := range arr {
		p := fmt.Sprintf("%s[%d]", path, i)
		obj, err := decodeObject(tr, p)
		if err != nil {
			return nil, err
		}
		typ, _ := optionalStringField(obj, "type")
		if typ != "" && typ != "function" {
			return nil, unsupportedField(p, "unsupported tool call type")
		}
		idRaw, ok := obj["id"]
		if !ok || isNullRaw(idRaw) {
			return nil, missingField(p + ".id")
		}
		id, ok := rawString(idRaw)
		if !ok || id == "" {
			return nil, invalidField(p+".id", "non-empty string")
		}
		fnRaw, ok := obj["function"]
		if !ok || isNullRaw(fnRaw) {
			return nil, missingField(p + ".function")
		}
		fn, err := decodeObject(fnRaw, p+".function")
		if err != nil {
			return nil, err
		}
		name, err := requiredStringField(fn, "name", p+".function.name")
		if err != nil {
			return nil, err
		}
		args := ""
		if r, ok := fn["arguments"]; ok && rawPresent(r) {
			if s, ok := rawString(r); ok {
				args = s
			} else {
				args = string(bytes.TrimSpace(r))
			}
		}
		out = append(out, map[string]any{
			"type":      "function_call",
			"call_id":   id,
			"name":      name,
			"arguments": args,
		})
	}
	return out, nil
}

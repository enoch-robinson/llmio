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
				stream, _ := decodeScalar[bool](obj["stream"])
				var opts map[string]json.RawMessage
				if stream && json.Unmarshal(value, &opts) == nil && len(opts) == 1 && rawPresent(opts["include_usage"]) {
					if _, valid := decodeScalar[bool](opts["include_usage"]); valid {
						continue // handled locally by AdaptWithOptions
					}
				}
			}
			if rawPresent(value) {
				dropped = append(dropped, field)
			}
		}
	}
	body, err := prepareRequest(obj, model, chat)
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

func decodeScalar[T string | bool | int64](raw json.RawMessage) (T, bool) {
	var value T
	err := json.Unmarshal(raw, &value)
	return value, err == nil
}

func rawString(raw json.RawMessage) (string, bool) {
	return decodeScalar[string](raw)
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

func decodeArray(raw json.RawMessage, path string) ([]json.RawMessage, error) {
	var arr []json.RawMessage
	if json.Unmarshal(raw, &arr) != nil || arr == nil {
		return nil, invalidField(path, "array")
	}
	return arr, nil
}

func isEmptyStringRaw(raw json.RawMessage) bool {
	s, ok := rawString(raw)
	return ok && s == ""
}

// checkForbidden rejects parameters that cannot be honored equivalently by
// the stateless subscription endpoint. Non-critical sampling/telemetry fields
// are dropped separately.
func checkForbidden(obj map[string]json.RawMessage) error {
	if r := obj["previous_response_id"]; rawPresent(r) && !isEmptyStringRaw(r) {
		return unsupportedField("previous_response_id", "stored responses are not supported by the subscription endpoint")
	}
	for _, field := range []string{"conversation", "prompt"} {
		if r := obj[field]; rawPresent(r) {
			return unsupportedField(field, "stored server-side state is not supported by the subscription endpoint")
		}
	}
	if r := obj["background"]; rawPresent(r) {
		b, ok := decodeScalar[bool](r)
		if !ok {
			return invalidField("background", "boolean")
		}
		if b {
			return unsupportedField("background", "background responses are not supported by the subscription endpoint")
		}
	}
	if r := obj["n"]; rawPresent(r) {
		n, ok := decodeScalar[int64](r)
		if !ok {
			return invalidField("n", "integer")
		}
		if n != 1 {
			return unsupportedField("n", "multiple choices are not supported by the subscription endpoint")
		}
	}
	if r := obj["stop"]; rawPresent(r) && !isEmptyStringRaw(r) {
		var stops []string
		if json.Unmarshal(r, &stops) != nil || len(stops) != 0 {
			return unsupportedField("stop", "stop sequences are not supported by the subscription endpoint")
		}
	}
	if r := obj["audio"]; rawPresent(r) {
		return unsupportedField("audio", "audio output is not supported by the subscription endpoint")
	}
	if r := obj["modalities"]; rawPresent(r) {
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
			if b, ok := decodeScalar[bool](r); field == "multi_agent" && ok && !b {
				continue
			}
			return unsupportedField(field, "unsupported by the subscription endpoint")
		}
	}
	for _, field := range []string{"programmatic_tool_calling", "tool_search"} {
		if r := obj[field]; rawPresent(r) {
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

func prepareRequest(obj map[string]json.RawMessage, model string, chat bool) ([]byte, error) {
	if model == "" {
		var err error
		model, err = optionalStringField(obj, "model")
		if err != nil {
			return nil, err
		}
		if model == "" {
			return nil, missingField("model")
		}
	}
	input, err := prepareInput(obj, chat)
	if err != nil {
		return nil, err
	}
	additional, tools, err := splitTools(obj, chat)
	if err != nil {
		return nil, err
	}
	if len(additional) != 0 {
		group := map[string]any{"type": "additional_tools", "role": "developer", "tools": additional}
		input = append([]any{group}, input...)
	}
	out := map[string]json.RawMessage{
		"model":  marshalRaw(model),
		"input":  marshalRaw(input),
		"store":  json.RawMessage("false"),
		"stream": json.RawMessage("true"),
	}
	if tools != nil {
		out["tools"] = tools
	}
	choice, err := normalizeToolChoice(obj, chat)
	if err != nil {
		return nil, err
	}
	if choice != nil {
		out["tool_choice"] = choice
	}
	for _, key := range []string{"text", "reasoning"} {
		if rawPresent(obj[key]) {
			out[key] = obj[key]
		}
	}
	for _, opt := range []struct{ source, target, field string }{
		{"reasoning_effort", "reasoning", "effort"},
		{"response_format", "text", "format"},
		{"verbosity", "text", "verbosity"},
	} {
		value := obj[opt.source]
		if !rawPresent(value) {
			continue
		}
		if opt.source == "response_format" {
			value, err = convertResponseFormat(value)
			if err != nil {
				return nil, err
			}
		} else {
			text, ok := rawString(value)
			if !ok {
				return nil, invalidField(opt.source, "string")
			}
			value = marshalRaw(text)
		}
		out[opt.target], err = mergeField(out[opt.target], opt.target, opt.field, value)
		if err != nil {
			return nil, err
		}
	}
	copyRequestFields(out, obj, chat)
	return json.Marshal(out)
}

func stringOrArray(raw json.RawMessage, path string) ([]json.RawMessage, error) {
	if !rawPresent(raw) {
		return nil, missingField(path)
	}
	if bytes.HasPrefix(raw, []byte("\"")) {
		return []json.RawMessage{raw}, nil
	}
	items, err := decodeArray(raw, path)
	if err != nil {
		return nil, invalidField(path, "string or array")
	}
	return items, nil
}

func prepareInput(obj map[string]json.RawMessage, chat bool) ([]any, error) {
	var items []json.RawMessage
	var err error
	key := "input"
	if chat {
		key = "messages"
		if !rawPresent(obj["messages"]) {
			return nil, missingField("messages")
		}
		items, err = decodeArray(obj[key], key)
		if err == nil && len(items) == 0 {
			return nil, invalidField("messages", "non-empty array")
		}
	} else {
		items, err = stringOrArray(obj[key], key)
	}
	if err != nil {
		return nil, err
	}
	out := make([]any, 0, len(items))
	for i, raw := range items {
		next, err := normalizeInputItem(raw, fmt.Sprintf("%s[%d]", key, i), chat)
		if err != nil {
			return nil, err
		}
		out = append(out, next...)
	}
	return out, nil
}

func copyRequestFields(out, obj map[string]json.RawMessage, chat bool) {
	if chat {
		for _, k := range []string{"include", "parallel_tool_calls", "prompt_cache_key", "prompt_cache_options", "instructions", "service_tier"} {
			if r := obj[k]; rawPresent(r) {
				out[k] = r
			}
		}
		return
	}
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

func normalizeInputItem(raw json.RawMessage, path string, chat bool) ([]any, error) {
	if !chat && bytes.HasPrefix(raw, []byte("\"")) {
		text, _ := rawString(raw)
		return []any{newMessageItem("user", []any{map[string]any{"type": "input_text", "text": text}})}, nil
	}
	obj, err := decodeObject(raw, path)
	if err != nil {
		return nil, err
	}
	if !chat {
		typ, _ := optionalStringField(obj, "type")
		if typ == "" {
			if _, ok := obj["role"]; !ok {
				return nil, missingField(path + ".type")
			}
		} else if typ != "message" {
			item, err := normalizeHistoryItem(typ, obj, raw, path)
			if err != nil {
				return nil, err
			}
			return []any{item}, nil
		}
	}
	role, err := requiredStringField(obj, "role", path+".role")
	if err != nil {
		return nil, err
	}
	switch role {
	case "system":
		role = "developer"
	case "user", "developer", "assistant":
	case "tool":
		if !chat {
			return nil, unsupportedField(path+".role", "unsupported message role")
		}
		callID, err := optionalStringField(obj, "tool_call_id")
		if err != nil {
			return nil, invalidField(path+".tool_call_id", "string")
		}
		if callID == "" {
			return nil, missingField(path + ".tool_call_id")
		}
		output, err := normalizeToolOutput(obj["content"], path+".content", true)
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
	var parts []any
	if !chat || role != "assistant" || rawPresent(obj["content"]) {
		parts, err = normalizeMessageContent(obj["content"], role, path+".content", chat)
		if err != nil {
			return nil, err
		}
	}
	if !chat {
		obj["type"] = marshalRaw("message")
		obj["role"] = marshalRaw(role)
		obj["content"] = marshalRaw(parts)
		return []any{obj}, nil
	}
	if role != "assistant" {
		return []any{newMessageItem(role, parts)}, nil
	}
	return assistantHistory(obj, parts, path)
}

func assistantHistory(obj map[string]json.RawMessage, parts []any, path string) ([]any, error) {
	items := make([]any, 0, 2)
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
	if tcRaw := obj["tool_calls"]; rawPresent(tcRaw) {
		tcs, err := convertChatToolCalls(tcRaw, path+".tool_calls")
		if err != nil {
			return nil, err
		}
		items = append(items, tcs...)
	}
	if fcRaw := obj["function_call"]; rawPresent(fcRaw) {
		return nil, unsupportedField(path+".function_call", "legacy function_call messages are not supported")
	}
	return items, nil
}

func normalizeHistoryItem(typ string, obj map[string]json.RawMessage, raw json.RawMessage, path string) (any, error) {
	switch typ {
	case "function_call":
		if _, err := requiredStringField(obj, "name", path+".name"); err != nil {
			return nil, err
		}
		// Preserve call_id verbatim; never substitute id.
		if _, err := requiredStringField(obj, "call_id", path+".call_id"); err != nil {
			return nil, err
		}
		if r := obj["arguments"]; rawPresent(r) {
			if _, ok := rawString(r); !ok {
				obj["arguments"] = marshalRaw(string(r))
			}
		}
		return obj, nil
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
		return raw, nil
	case "reasoning":
		// Preserve the reasoning item verbatim (including encrypted_content and
		// any new fields); reasoning is opaque to the converter.
		return raw, nil
	case "additional_tools":
		// Tool definitions are not message content and cannot mark a breakpoint.
		if rawPresent(obj["prompt_cache_breakpoint"]) {
			return nil, unsupportedField(path+".prompt_cache_breakpoint", "additional_tools does not support cache breakpoints")
		}
		if err := rejectUnsupportedNestedTools(obj, path, 0); err != nil {
			return nil, err
		}
		return raw, nil
	case "custom_tool_call", "custom_tool_call_output":
		// Custom tool history is opaque here; preserve call IDs, names and
		// inputs exactly instead of translating them into function_call items.
		return raw, nil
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

func normalizeMessageContent(raw json.RawMessage, role, path string, chat bool) ([]any, error) {
	parts, err := stringOrArray(raw, path)
	if err != nil {
		return nil, err
	}
	out := make([]any, 0, len(parts))
	for i, p := range parts {
		part, err := normalizeContentPart(p, role, fmt.Sprintf("%s[%d]", path, i), chat)
		if err != nil {
			return nil, err
		}
		out = append(out, part)
	}
	return out, nil
}

func normalizeContentPart(raw json.RawMessage, role, path string, chat bool) (any, error) {
	if bytes.HasPrefix(raw, []byte("\"")) {
		text, _ := rawString(raw)
		return map[string]any{"type": textPartType(role), "text": text}, nil
	}
	obj, err := decodeObject(raw, path)
	if err != nil {
		return nil, err
	}
	typ, err := optionalStringField(obj, "type")
	if err != nil {
		return nil, invalidField(path+".type", "string")
	}
	if !chat && typ == "" {
		return nil, missingField(path + ".type")
	}
	switch typ {
	case "text", "input_text", "output_text":
		text, err := optionalStringField(obj, "text")
		if err != nil {
			return nil, invalidField(path+".text", "string")
		}
		part := map[string]any{"type": textPartType(role), "text": text}
		if !chat && role == "assistant" && rawPresent(obj["annotations"]) {
			part["annotations"] = obj["annotations"]
		}
		return withCacheBreakpoint(part, obj["prompt_cache_breakpoint"]), nil
	case "image_url", "input_image":
		return normalizeImagePart(obj, path)
	case "file":
		if !chat {
			return nil, unsupportedField(path, "unsupported content part type")
		}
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
		refusal, err := optionalStringField(obj, "refusal")
		if err != nil {
			return nil, invalidField(path+".refusal", "string")
		}
		return withCacheBreakpoint(map[string]any{"type": "refusal", "refusal": refusal}, obj["prompt_cache_breakpoint"]), nil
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
	var url, detail string
	if r := obj["image_url"]; rawPresent(r) {
		if s, ok := rawString(r); ok {
			url = s
		} else {
			image, err := decodeObject(r, path+".image_url")
			if err != nil {
				return nil, err
			}
			url, err = optionalStringField(image, "url")
			if err != nil {
				return nil, invalidField(path+".image_url.url", "string")
			}
			detail, err = optionalStringField(image, "detail")
			if err != nil {
				return nil, invalidField(path+".image_url.detail", "string")
			}
		}
	}
	if rawPresent(obj["detail"]) {
		var ok bool
		detail, ok = rawString(obj["detail"])
		if !ok {
			return nil, invalidField(path+".detail", "string")
		}
	}
	if url == "" {
		return nil, missingField(path + ".image_url")
	}
	out := map[string]any{"type": "input_image", "image_url": url}
	if detail != "" {
		out["detail"] = detail
	}
	return withCacheBreakpoint(out, obj["prompt_cache_breakpoint"]), nil
}

func normalizeToolOutput(raw json.RawMessage, path string, chat bool) (any, error) {
	if bytes.HasPrefix(raw, []byte("\"")) {
		return raw, nil
	}
	if chat {
		parts, err := normalizeMessageContent(raw, "tool", path, true)
		if err != nil {
			return nil, err
		}
		return collapseChatToolText(parts), nil
	}
	parts, err := stringOrArray(raw, path)
	if err != nil {
		return nil, err
	}
	for i, p := range parts {
		// Responses also carries opaque vendor results. Inspect only
		// protocol media and references, not arbitrary tool data.
		var header struct {
			Type string `json:"type"`
		}
		_ = json.Unmarshal(p, &header)
		switch header.Type {
		case "input_image", "input_file", "image_url", "file", "item_reference":
			part, err := normalizeContentPart(p, "tool", fmt.Sprintf("%s[%d]", path, i), true)
			if err != nil {
				return nil, err
			}
			if header.Type != "input_image" && header.Type != "input_file" {
				parts[i] = marshalRaw(part)
			}
		}
	}
	return parts, nil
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

// splitTools separates top-level ungrouped function/custom tools
// (which the subscription endpoint takes through additional_tools input items)
// from other top-level tools such as namespaces and web search. Existing
// namespace groupings are kept intact and every tool name is preserved.
func splitTools(request map[string]json.RawMessage, chat bool) (additional []any, remaining json.RawMessage, err error) {
	field := "tools"
	if !rawPresent(request[field]) {
		field = "functions"
		if !rawPresent(request[field]) {
			return nil, nil, nil
		}
	}
	arr, err := decodeArray(request[field], field)
	if err != nil {
		return nil, nil, err
	}
	var top []any
	for i, tr := range arr {
		path := fmt.Sprintf("%s[%d]", field, i)
		obj, err := decodeObject(tr, path)
		if err != nil {
			return nil, nil, err
		}
		if field == "functions" {
			tool, err := functionDefinition(obj, path)
			if err != nil {
				return nil, nil, err
			}
			additional = append(additional, tool)
			continue
		}
		typ, _ := optionalStringField(obj, "type")
		if typ == "" {
			if _, ok := obj["function"]; !chat && !ok {
				return nil, nil, missingField(path + ".type")
			}
			typ = "function"
		}
		if reason, bad := unsupportedResponsesToolReason(typ); bad {
			return nil, nil, unsupportedField(path, reason)
		}
		if chat && typ != "function" {
			return nil, nil, unsupportedField(path, "unsupported tool type")
		}
		var tool any = tr
		switch typ {
		case "function":
			tool, err = convertFunctionTool(obj, tr, path)
		case "namespace", "additional_tools":
			err = rejectUnsupportedNestedTools(obj, path, 0)
		}
		if err != nil {
			return nil, nil, err
		}
		if chat || (typ == "function" || typ == "custom") && !isNamespacedTool(obj) {
			additional = append(additional, tool)
		} else {
			top = append(top, tool)
		}
	}
	if field == "functions" {
		var legacy []any
		if json.Unmarshal(marshalRaw(additional), &legacy) != nil {
			return nil, nil, errInvalidBody
		}
		additional = legacy
	}
	if len(top) > 0 {
		remaining = marshalRaw(top)
	}
	return additional, remaining, nil
}

func convertFunctionTool(outer map[string]json.RawMessage, raw json.RawMessage, path string) (any, error) {
	nested := outer["function"]
	if isNullRaw(nested) {
		if _, err := requiredStringField(outer, "name", path+".name"); err != nil {
			return nil, err
		}
		return raw, nil
	}
	fn, err := decodeObject(nested, path+".function")
	if err != nil {
		return nil, err
	}
	tool, err := functionDefinition(fn, path+".function")
	if err != nil {
		return nil, err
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

func functionDefinition(fn map[string]json.RawMessage, path string) (map[string]any, error) {
	name, err := requiredStringField(fn, "name", path+".name")
	if err != nil {
		return nil, err
	}
	tool := map[string]any{"type": "function", "name": name}
	if r := fn["parameters"]; rawPresent(r) {
		tool["parameters"] = r
	}
	return definitionOptions(fn, tool, path)
}

func definitionOptions(fn map[string]json.RawMessage, tool map[string]any, path string) (map[string]any, error) {
	if r := fn["description"]; rawPresent(r) {
		s, ok := rawString(r)
		if !ok {
			return nil, invalidField(path+".description", "string")
		}
		tool["description"] = s
	}
	if r := fn["strict"]; rawPresent(r) {
		b, ok := decodeScalar[bool](r)
		if !ok {
			return nil, invalidField(path+".strict", "boolean")
		}
		tool["strict"] = b
	}
	return tool, nil
}

func normalizeToolChoice(request map[string]json.RawMessage, chat bool) (json.RawMessage, error) {
	path := "tool_choice"
	if !rawPresent(request[path]) {
		path = "function_call"
		if !rawPresent(request[path]) {
			return nil, nil
		}
	}
	raw := request[path]
	if s, ok := rawString(raw); ok {
		if s == "auto" || s == "none" || path == "tool_choice" && s == "required" {
			return raw, nil
		}
		if path == "function_call" {
			return nil, unsupportedField(path, "unsupported function call mode")
		}
		return nil, unsupportedField(path, "unsupported tool choice")
	}
	obj, err := decodeObject(raw, path)
	if err != nil {
		return nil, err
	}
	if path == "tool_choice" {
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
			return raw, nil
		}
		if typ != "function" {
			if reason, bad := unsupportedResponsesToolReason(typ); bad {
				return nil, unsupportedField("tool_choice", reason)
			}
			if chat {
				return nil, unsupportedField("tool_choice", "unsupported tool choice")
			}
			return raw, nil
		}
		if !rawPresent(obj["function"]) {
			if _, err := requiredStringField(obj, "name", path+".name"); err != nil {
				return nil, err
			}
			return raw, nil
		}
		path += ".function"
		obj, err = decodeObject(obj["function"], path)
		if err != nil {
			return nil, err
		}
	}
	name, err := requiredStringField(obj, "name", path+".name")
	if err != nil {
		return nil, err
	}
	return marshalRaw(map[string]any{"type": "function", "name": name}), nil
}

func mergeField(raw json.RawMessage, path, field string, value json.RawMessage) (json.RawMessage, error) {
	obj := map[string]json.RawMessage{}
	if rawPresent(raw) {
		var err error
		obj, err = decodeObject(raw, path)
		if err != nil {
			return nil, err
		}
	}
	obj[field] = value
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
		out, err = definitionOptions(schemaObj, out, "response_format.json_schema")
		if err != nil {
			return nil, err
		}
		return marshalRaw(out), nil
	default:
		return nil, unsupportedField("response_format", "unsupported response format type")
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
	arr, err := decodeArray(raw, path)
	if err != nil {
		return nil, err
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
		if r := fn["arguments"]; rawPresent(r) {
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

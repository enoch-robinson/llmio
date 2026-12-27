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
		obj["service_tier"] = original["service_tier"]
	}
	if err := checkForbidden(obj); err != nil {
		return nil, nil, "", err
	}
	tier, err := applyTier(obj, policy)
	if err != nil {
		return nil, nil, "", err
	}
	dropped := dropRequestFields(obj, chat)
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

func applyTier(obj rawObject, policy string) (string, error) {
	value, err := optionalString(obj["service_tier"], "service_tier")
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

type rawObject map[string]json.RawMessage

func (obj rawObject) fillMissing(out map[string]any) {
	for key, value := range obj {
		if _, exists := out[key]; !exists {
			out[key] = value
		}
	}
}

func parseObject(raw []byte) (rawObject, error) {
	var obj rawObject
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

func optionalString(raw json.RawMessage, path string) (string, error) {
	if isNullRaw(raw) {
		return "", nil
	}
	s, ok := rawString(raw)
	if !ok {
		return "", invalidField(path, "string")
	}
	return s, nil
}

func nonEmptyString(raw json.RawMessage, path string) (string, error) {
	value, err := optionalString(raw, path)
	if err == nil && value == "" {
		return "", missingField(path)
	}
	return value, err
}

func (obj rawObject) requiredString(path, field string) (string, error) {
	path += "." + field
	if isNullRaw(obj[field]) {
		return "", missingField(path)
	}
	s, ok := rawString(obj[field])
	if !ok {
		return "", invalidField(path, "string")
	}
	if s == "" {
		return "", invalidField(path, "non-empty string")
	}
	return s, nil
}

func requiredObject(raw json.RawMessage, path string) (rawObject, error) {
	if isNullRaw(raw) {
		return nil, missingField(path)
	}
	return decodeObject(raw, path)
}

func decodeObject(raw json.RawMessage, path string) (rawObject, error) {
	obj, err := parseObject(raw)
	if err != nil {
		return nil, invalidField(path, "object")
	}
	return obj, nil
}

func typedObject(raw json.RawMessage, path string) (rawObject, string, error) {
	obj, err := decodeObject(raw, path)
	if err != nil {
		return nil, "", err
	}
	typ, err := optionalString(obj["type"], path+".type")
	return obj, typ, err
}

func decodeArray(raw json.RawMessage, path string) ([]json.RawMessage, error) {
	var arr []json.RawMessage
	if json.Unmarshal(raw, &arr) != nil || arr == nil {
		return nil, invalidField(path, "array")
	}
	return arr, nil
}

func isJSONString(raw json.RawMessage) bool {
	return len(raw) != 0 && raw[0] == '"'
}

// checkForbidden rejects parameters that cannot be honored equivalently by
// the stateless subscription endpoint. Non-critical sampling/telemetry fields
// are dropped separately.
func checkForbidden(obj rawObject) error {
	if r := obj["previous_response_id"]; rawPresent(r) && string(r) != `""` {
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
	if r := obj["stop"]; rawPresent(r) && string(r) != `""` {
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
			if field == "multi_agent" && string(r) == "false" {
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

func dropRequestFields(obj rawObject, chat bool) []string {
	var dropped []string
	for _, field := range droppedRequestFields {
		value := obj[field]
		delete(obj, field)
		if isNullRaw(value) {
			continue
		}
		if chat && field == "stream_options" && string(obj["stream"]) == "true" {
			opts, _ := parseObject(value)
			usage := string(opts["include_usage"])
			if len(opts) == 1 && (usage == "true" || usage == "false") {
				continue // handled locally by AdaptWithObserver
			}
		}
		dropped = append(dropped, field)
	}
	return dropped
}

func prepareRequest(obj rawObject, model string, chat bool) ([]byte, error) {
	if model == "" {
		var err error
		model, err = nonEmptyString(obj["model"], "model")
		if err != nil {
			return nil, err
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
	out := map[string]any{
		"model":  model,
		"input":  input,
		"store":  false,
		"stream": true,
	}
	if len(tools) != 0 {
		out["tools"] = tools
	}
	choice, err := normalizeToolChoice(obj, chat)
	if err != nil {
		return nil, err
	}
	if choice != nil {
		out["tool_choice"] = choice
	}
	if err := mergeOptions(out, obj); err != nil {
		return nil, err
	}
	copyRequestFields(out, obj, chat)
	return json.Marshal(out)
}

func mergeOptions(out map[string]any, obj rawObject) error {
	for _, opt := range []struct{ source, target, field string }{
		{"reasoning_effort", "reasoning", "effort"},
		{"response_format", "text", "format"},
		{"verbosity", "text", "verbosity"},
	} {
		raw := obj[opt.source]
		if isNullRaw(raw) {
			continue
		}
		var value any
		var err error
		if opt.source == "response_format" {
			value, err = convertResponseFormat(raw)
		} else {
			value, err = optionalString(raw, opt.source)
		}
		if err != nil {
			return err
		}
		if target, ok := out[opt.target].(map[string]any); ok {
			target[opt.field] = value
			continue
		}
		target := map[string]any{opt.field: value}
		if rawPresent(obj[opt.target]) {
			base, err := decodeObject(obj[opt.target], opt.target)
			if err != nil {
				return err
			}
			base.fillMissing(target)
		}
		out[opt.target] = target
	}
	return nil
}

func stringOrArray(raw json.RawMessage, path string) ([]json.RawMessage, error) {
	if !rawPresent(raw) {
		return nil, missingField(path)
	}
	if isJSONString(raw) {
		return []json.RawMessage{raw}, nil
	}
	items, err := decodeArray(raw, path)
	if err != nil {
		return nil, invalidField(path, "string or array")
	}
	return items, nil
}

func prepareInput(obj rawObject, chat bool) ([]any, error) {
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
		out, err = appendInputItem(out, raw, fmt.Sprintf("%s[%d]", key, i), chat)
		if err != nil {
			return nil, err
		}
	}
	return out, nil
}

func copyRequestFields(out map[string]any, obj rawObject, chat bool) {
	for _, key := range []string{"text", "reasoning"} {
		if out[key] == nil && rawPresent(obj[key]) {
			out[key] = obj[key]
		}
	}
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

func textPart(role, text string) map[string]any {
	typ := "input_text"
	if role == "assistant" {
		typ = "output_text"
	}
	return map[string]any{"type": typ, "text": text}
}

func appendInputItem(items []any, raw json.RawMessage, path string, chat bool) ([]any, error) {
	if !chat && isJSONString(raw) {
		text, _ := rawString(raw)
		return append(items, newMessageItem("user", []map[string]any{textPart("user", text)})), nil
	}
	obj, err := decodeObject(raw, path)
	if err != nil {
		return nil, err
	}
	if !chat {
		typ, _ := rawString(obj["type"])
		if typ == "" {
			if _, ok := obj["role"]; !ok {
				return nil, missingField(path + ".type")
			}
		} else if typ != "message" {
			item, err := normalizeHistoryItem(typ, obj, raw, path)
			if err != nil {
				return nil, err
			}
			return append(items, item), nil
		}
	}
	role, err := obj.requiredString(path, "role")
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
		callID, err := nonEmptyString(obj["tool_call_id"], path+".tool_call_id")
		if err != nil {
			return nil, err
		}
		output, err := normalizeToolOutput(obj["content"], path+".content", true)
		if err != nil {
			return nil, err
		}
		return append(items, map[string]any{
			"type":    "function_call_output",
			"call_id": callID,
			"output":  output,
		}), nil
	default:
		return nil, unsupportedField(path+".role", "unsupported message role")
	}
	parts, err := normalizeMessageContent(obj["content"], role, path+".content", chat)
	if err != nil {
		return nil, err
	}
	if chat && role == "assistant" {
		return appendAssistantHistory(items, obj, parts, path)
	}
	message := newMessageItem(role, parts)
	if !chat {
		obj.fillMissing(message)
	}
	return append(items, message), nil
}

func appendAssistantHistory(items []any, obj rawObject, parts []map[string]any, path string) ([]any, error) {
	refusal, err := optionalString(obj["refusal"], path+".refusal")
	if err != nil {
		return nil, err
	}
	if refusal != "" {
		parts = append(parts, map[string]any{"type": "refusal", "refusal": refusal})
	}
	if len(parts) > 0 {
		items = append(items, newMessageItem("assistant", parts))
	}
	if tcRaw := obj["tool_calls"]; rawPresent(tcRaw) {
		items, err = appendChatToolCalls(items, tcRaw, path+".tool_calls")
		if err != nil {
			return nil, err
		}
	}
	if fcRaw := obj["function_call"]; rawPresent(fcRaw) {
		return nil, unsupportedField(path+".function_call", "legacy function_call messages are not supported")
	}
	return items, nil
}

func normalizeHistoryItem(typ string, obj rawObject, raw json.RawMessage, path string) (any, error) {
	switch typ {
	case "function_call":
		if _, err := obj.requiredString(path, "name"); err != nil {
			return nil, err
		}
		// Preserve call_id verbatim; never substitute id.
		if _, err := obj.requiredString(path, "call_id"); err != nil {
			return nil, err
		}
		if r := obj["arguments"]; rawPresent(r) && !isJSONString(r) {
			obj["arguments"] = marshalRaw(string(r))
		}
		return obj, nil
	case "function_call_output":
		if _, err := obj.requiredString(path, "call_id"); err != nil {
			return nil, err
		}
		output, err := normalizeToolOutput(obj["output"], path+".output", false)
		if err != nil {
			return nil, err
		}
		item := map[string]any{"output": output}
		obj.fillMissing(item)
		return item, nil
	case "web_search_call":
		if _, err := obj.requiredString(path, "id"); err != nil {
			return nil, err
		}
		status, err := obj.requiredString(path, "status")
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
			kind, err := action.requiredString(path+".action", "type")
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
		return raw, rejectUnsupportedNestedTools(obj, path, 0)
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

func normalizeMessageContent(raw json.RawMessage, role, path string, chat bool) ([]map[string]any, error) {
	if chat && role == "assistant" && isNullRaw(raw) {
		return nil, nil
	}
	parts, err := stringOrArray(raw, path)
	if err != nil {
		return nil, err
	}
	out := make([]map[string]any, 0, len(parts))
	for i, p := range parts {
		part, err := normalizeContentPart(p, role, fmt.Sprintf("%s[%d]", path, i), chat)
		if err != nil {
			return nil, err
		}
		out = append(out, part)
	}
	return out, nil
}

func normalizeContentPart(raw json.RawMessage, role, path string, chat bool) (map[string]any, error) {
	if isJSONString(raw) {
		text, _ := rawString(raw)
		return textPart(role, text), nil
	}
	obj, typ, err := typedObject(raw, path)
	if err != nil {
		return nil, err
	}
	if !chat && typ == "" {
		return nil, missingField(path + ".type")
	}
	var part map[string]any
	switch typ {
	case "text", "input_text", "output_text":
		text, err := optionalString(obj["text"], path+".text")
		if err != nil {
			return nil, err
		}
		part = textPart(role, text)
		if !chat && role == "assistant" && rawPresent(obj["annotations"]) {
			part["annotations"] = obj["annotations"]
		}
	case "image_url", "input_image":
		part, err = normalizeImagePart(obj, path)
	case "file", "input_file":
		file := obj
		if typ == "file" {
			if !chat {
				return nil, unsupportedField(path, "unsupported content part type")
			}
			if role != "user" && role != "tool" {
				return nil, unsupportedField(path, "file parts require a user or tool message")
			}
			path += ".file"
			file, err = decodeObject(obj["file"], path)
			if err != nil {
				return nil, err
			}
		}
		part, err = inlineFile(file, path)
	case "refusal":
		var refusal string
		refusal, err = optionalString(obj["refusal"], path+".refusal")
		part = map[string]any{"type": "refusal", "refusal": refusal}
	default:
		return nil, unsupportedField(path, "unsupported content part type")
	}
	if err != nil {
		return nil, err
	}
	if breakpoint := obj["prompt_cache_breakpoint"]; rawPresent(breakpoint) {
		part["prompt_cache_breakpoint"] = breakpoint
	}
	return part, nil
}

func inlineFile(obj rawObject, path string) (map[string]any, error) {
	for _, key := range []string{"file_id", "file_url"} {
		if rawPresent(obj[key]) {
			return nil, unsupportedField(path+"."+key, "file references are not supported by the subscription endpoint")
		}
	}
	data, err := obj.requiredString(path, "file_data")
	if err != nil {
		return nil, err
	}
	name, err := obj.requiredString(path, "filename")
	if err != nil {
		return nil, err
	}
	return map[string]any{"type": "input_file", "filename": name, "file_data": data}, nil
}

func normalizeImagePart(obj rawObject, path string) (map[string]any, error) {
	if rawPresent(obj["file_id"]) {
		return nil, unsupportedField(path+".file_id", "stored images are not supported by the subscription endpoint")
	}
	var url, detail string
	var err error
	raw := obj["image_url"]
	if isJSONString(raw) {
		url, _ = rawString(raw)
	} else if rawPresent(raw) {
		image, err := decodeObject(raw, path+".image_url")
		if err != nil {
			return nil, err
		}
		url, err = optionalString(image["url"], path+".image_url.url")
		if err != nil {
			return nil, err
		}
		detail, err = optionalString(image["detail"], path+".image_url.detail")
		if err != nil {
			return nil, err
		}
	}
	if rawPresent(obj["detail"]) {
		detail, err = optionalString(obj["detail"], path+".detail")
		if err != nil {
			return nil, err
		}
	}
	if url == "" {
		return nil, missingField(path + ".image_url")
	}
	out := map[string]any{"type": "input_image", "image_url": url}
	if detail != "" {
		out["detail"] = detail
	}
	return out, nil
}

func normalizeToolOutput(raw json.RawMessage, path string, chat bool) (any, error) {
	if isJSONString(raw) {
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

func checkToolType(typ, path string) error {
	switch typ {
	case "", "function", "custom", "namespace", "additional_tools", "web_search", "web_search_preview", "web_search_preview_2025_03_11":
		return nil
	case "mcp", "image_generation", "file_search", "code_interpreter",
		"computer_use_preview", "computer_use", "computer", "local_shell",
		"programmatic_tool_calling", "tool_search":
		return unsupportedField(path, fmt.Sprintf("tool type %q is not supported by the subscription endpoint", typ))
	}
	return unsupportedField(path, "unsupported tool type")
}

func (obj rawObject) preferred(primary, legacy string) (string, json.RawMessage) {
	if rawPresent(obj[primary]) {
		return primary, obj[primary]
	}
	return legacy, obj[legacy]
}

// Follow only protocol containers. A function schema or custom format can
// legitimately contain an unrelated field named "tools".
func rejectUnsupportedNestedTools(obj rawObject, path string, depth int) error {
	r := obj["tools"]
	if isNullRaw(r) {
		return nil
	}
	if depth >= 8 {
		return unsupportedField(path+".tools", "tool containers nested too deeply")
	}
	arr, err := decodeArray(r, path+".tools")
	if err != nil {
		return err
	}
	for i, tr := range arr {
		child := fmt.Sprintf("%s.tools[%d]", path, i)
		item, typ, err := typedObject(tr, child)
		if err != nil {
			return err
		}
		switch typ {
		case "namespace", "additional_tools", "allowed_tools":
			err = rejectUnsupportedNestedTools(item, child, depth+1)
		default:
			err = checkToolType(typ, child)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// splitTools separates top-level ungrouped function/custom tools
// (which the subscription endpoint takes through additional_tools input items)
// from other top-level tools such as namespaces and web search. Existing
// namespace groupings are kept intact and every tool name is preserved.
func splitTools(request rawObject, chat bool) (additional, top []any, err error) {
	field, raw := request.preferred("tools", "functions")
	if isNullRaw(raw) {
		return nil, nil, nil
	}
	arr, err := decodeArray(raw, field)
	if err != nil {
		return nil, nil, err
	}
	for i, tr := range arr {
		path := fmt.Sprintf("%s[%d]", field, i)
		obj, err := decodeObject(tr, path)
		if err != nil {
			return nil, nil, err
		}
		if field == "functions" {
			tool, err := definition(obj, path, "function")
			if err != nil {
				return nil, nil, err
			}
			if params := obj["parameters"]; rawPresent(params) {
				dec := json.NewDecoder(bytes.NewReader(params))
				dec.UseNumber()
				var schema any
				if err := dec.Decode(&schema); err != nil {
					return nil, nil, errInvalidBody
				}
				tool["parameters"] = schema
			}
			additional = append(additional, tool)
			continue
		}
		typ, _ := rawString(obj["type"])
		if typ == "" {
			if _, ok := obj["function"]; !chat && !ok {
				return nil, nil, missingField(path + ".type")
			}
			typ = "function"
		}
		tool, err := obj.normalizeTool(tr, path, typ, chat, false)
		if err != nil {
			return nil, nil, err
		}
		ns := obj["namespace"]
		ungrouped := (typ == "function" || typ == "custom") && (isNullRaw(ns) || string(ns) == `""`)
		if chat || ungrouped {
			additional = append(additional, tool)
		} else {
			top = append(top, tool)
		}
	}
	return additional, top, nil
}

func (obj rawObject) normalizeTool(raw json.RawMessage, path, typ string, chat, choice bool) (any, error) {
	if !chat && (typ == "namespace" || typ == "additional_tools" || choice && typ == "allowed_tools") {
		return raw, rejectUnsupportedNestedTools(obj, path, 0)
	}
	if typ != "function" {
		if err := checkToolType(typ, path); err != nil {
			return nil, err
		}
		if !chat {
			return raw, nil
		}
		if choice {
			return nil, unsupportedField(path, "unsupported tool choice")
		}
		return nil, unsupportedField(path, "unsupported tool type")
	}
	if isNullRaw(obj["function"]) {
		_, err := obj.requiredString(path, "name")
		return raw, err
	}
	path += ".function"
	fn, err := decodeObject(obj["function"], path)
	if err != nil {
		return nil, err
	}
	if choice {
		return functionChoice(fn, path)
	}
	tool, err := definition(fn, path, "function")
	if err != nil {
		return nil, err
	}
	delete(obj, "function")
	obj.fillMissing(tool)
	return tool, nil
}

func definition(obj rawObject, path, typ string) (map[string]any, error) {
	name, err := obj.requiredString(path, "name")
	if err != nil {
		return nil, err
	}
	out := map[string]any{"type": typ, "name": name}
	if typ == "json_schema" {
		if isNullRaw(obj["schema"]) {
			return nil, missingField(path + ".schema")
		}
		out["schema"] = obj["schema"]
	} else if rawPresent(obj["parameters"]) {
		out["parameters"] = obj["parameters"]
	}
	if rawPresent(obj["description"]) {
		description, err := optionalString(obj["description"], path+".description")
		if err != nil {
			return nil, err
		}
		out["description"] = description
	}
	if rawPresent(obj["strict"]) {
		if _, ok := decodeScalar[bool](obj["strict"]); !ok {
			return nil, invalidField(path+".strict", "boolean")
		}
		out["strict"] = obj["strict"]
	}
	return out, nil
}

func normalizeToolChoice(request rawObject, chat bool) (any, error) {
	path, raw := request.preferred("tool_choice", "function_call")
	if isNullRaw(raw) {
		return nil, nil
	}
	if isJSONString(raw) {
		s, _ := rawString(raw)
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
	if path == "function_call" {
		return functionChoice(obj, path)
	}
	typ, err := nonEmptyString(obj["type"], "tool_choice.type")
	if err != nil {
		return nil, err
	}
	return obj.normalizeTool(raw, path, typ, chat, true)
}

func functionChoice(obj rawObject, path string) (any, error) {
	name, err := obj.requiredString(path, "name")
	if err != nil {
		return nil, err
	}
	return map[string]any{"type": "function", "name": name}, nil
}

func convertResponseFormat(raw json.RawMessage) (map[string]any, error) {
	obj, typ, err := typedObject(raw, "response_format")
	if err != nil {
		return nil, err
	}
	switch typ {
	case "text", "json_object":
		return map[string]any{"type": typ}, nil
	case "json_schema":
		const path = "response_format.json_schema"
		schema, err := requiredObject(obj["json_schema"], path)
		if err != nil {
			return nil, err
		}
		return definition(schema, path, typ)
	default:
		return nil, unsupportedField("response_format", "unsupported response format type")
	}
}

func collapseChatToolText(parts []map[string]any) any {
	var b strings.Builder
	for _, part := range parts {
		if part["type"] != "input_text" || part["prompt_cache_breakpoint"] != nil {
			return parts
		}
		b.WriteString(part["text"].(string))
	}
	return b.String()
}

func appendChatToolCalls(out []any, raw json.RawMessage, path string) ([]any, error) {
	arr, err := decodeArray(raw, path)
	if err != nil {
		return nil, err
	}
	for i, tr := range arr {
		p := fmt.Sprintf("%s[%d]", path, i)
		obj, err := decodeObject(tr, p)
		if err != nil {
			return nil, err
		}
		typ, _ := rawString(obj["type"])
		if typ != "" && typ != "function" {
			return nil, unsupportedField(p, "unsupported tool call type")
		}
		idRaw := obj["id"]
		if isNullRaw(idRaw) {
			return nil, missingField(p + ".id")
		}
		id, ok := rawString(idRaw)
		if !ok || id == "" {
			return nil, invalidField(p+".id", "non-empty string")
		}
		fn, err := requiredObject(obj["function"], p+".function")
		if err != nil {
			return nil, err
		}
		name, err := fn.requiredString(p+".function", "name")
		if err != nil {
			return nil, err
		}
		var args string
		if raw := fn["arguments"]; isJSONString(raw) {
			args, _ = rawString(raw)
		} else if rawPresent(raw) {
			args = string(raw)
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

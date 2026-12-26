// Package replay checks evidence that an upstream did not produce a result.
// Route selection, retry budgets and Fast policy belong to the callers.
package replay

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net"
	"strings"
)

// DialFailed distinguishes failure to connect from a read/write failure that
// could hide a completed POST.
func DialFailed(err error) bool {
	var op *net.OpError
	return errors.As(err, &op) && op.Op == "dial"
}

// Rejection requires a complete, non-streaming HTTP error body. The caller
// must check the HTTP status or configured error matcher separately.
func Rejection(status int, contentType string, body []byte) bool {
	// A gateway can wrap a failed stream (even one with usage) in a
	// syntactically valid error. Never infer rejection from that envelope.
	if status == 408 || status == 502 || status == 504 || strings.Contains(strings.ToLower(contentType), "text/event-stream") {
		return false
	}
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) == 0 {
		// A proxy may lose the upstream result and return a bare 5xx.
		return status == 401 || status == 403 || status == 404 || status == 429
	}
	if status == 429 && bytes.EqualFold(trimmed, []byte("Too Many Requests")) {
		return true
	}
	_, ok := errorFields(body, false)
	return ok
}

// StrictError returns only string fields of a single OpenAI error object.
// This narrower shape is required to validate a Fast parameter rejection.
func StrictError(body []byte) (map[string]string, bool) {
	return errorFields(body, true)
}

// Decode tokens instead of unmarshaling a struct: duplicate fields, unknown
// fields (including usage/output), case folding and trailing data are unsafe.
func errorFields(body []byte, strict bool) (map[string]string, bool) {
	d := json.NewDecoder(bytes.NewReader(body))
	take := func(want json.Token) bool {
		v, err := d.Token()
		return err == nil && v == want
	}
	if !take(json.Delim('{')) {
		return nil, false
	}
	key, err := d.Token()
	if !strict && key == "type" && take("error") {
		key, err = d.Token() // Anthropic error envelope
	}
	if err != nil || key != "error" {
		return nil, false
	}
	value, err := d.Token()
	if _, ok := value.(string); ok && !strict {
		return nil, take(json.Delim('}')) && d.Decode(new(any)) == io.EOF
	}
	if err != nil || value != json.Delim('{') {
		return nil, false
	}
	fields := make(map[string]string, 4)
	for d.More() {
		key, err := d.Token()
		if err != nil {
			return nil, false
		}
		switch key {
		case "code", "type", "param", "message":
		default:
			return nil, false
		}
		name := key.(string)
		if _, duplicate := fields[name]; duplicate {
			return nil, false
		}
		value, err := d.Token()
		if err != nil {
			return nil, false
		}
		switch {
		case !strict && name == "message" && value == json.Delim('['):
			for d.More() {
				item, err := d.Token()
				if _, ok := item.(string); err != nil || !ok {
					return nil, false
				}
			}
			if !take(json.Delim(']')) {
				return nil, false
			}
			fields[name] = ""
		case !strict && value == nil:
			fields[name] = ""
		default:
			text, ok := value.(string)
			if !ok {
				return nil, false
			}
			fields[name] = text
		}
	}
	return fields, take(json.Delim('}')) && take(json.Delim('}')) && d.Decode(new(any)) == io.EOF
}

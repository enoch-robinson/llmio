package planbridge

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"io"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// Bounds for SSE parsing and non-stream aggregation. Variables so tests can
// lower them without constructing multi-megabyte payloads.
var (
	maxSSEEventBytes    = 4 << 20                   // 4 MiB per event data
	maxSSELineBytes     = maxSSEEventBytes + 64<<10 // allow one max-size data line
	maxAggregateBytes   = 32 << 20
	maxBufferedToolArgs = 8 << 20 // bounded buffer while call_id/name are pending
)

const (
	errMsgEOF            = "upstream stream ended before completion"
	errMsgMalformed      = "upstream stream contained invalid data"
	errMsgTooLarge       = "upstream stream exceeded size limit"
	errMsgRead           = "upstream stream could not be read"
	errMsgToolIncomplete = "upstream function call is missing required call id or name"
)

var (
	errLineTooLong    = errors.New("planbridge: sse line too large")
	errEventTooLarge  = errors.New("planbridge: sse event too large")
	errMalformed      = errors.New("planbridge: malformed upstream event")
	errToolIncomplete = errors.New("planbridge: function call missing required fields")
	errStop           = errors.New("planbridge: stop")
)

// Adapt wraps an upstream subscription Responses SSE body and presents it in
// the shape the client asked for.
//
//   - chat=false, stream=true: suppress rate-limit metadata events and preserve
//     the original bytes of ordinary Responses SSE events. Stream failures can append an error.
//   - chat=true, stream=true: Responses SSE is converted to Chat Completions
//     chunks (including reasoning_content, tool_calls and usage).
//   - stream=false: the stream is aggregated into one JSON response, either
//     the final Responses object or a Chat Completion.
//
// Close closes the underlying body, which cancels an in-flight upstream
// request. Read never exposes upstream payload bytes in an error message.
func Adapt(body io.ReadCloser, chat, stream bool) io.ReadCloser {
	a := newAdapter(body, chat, stream)
	a.legacy = true
	return a
}

// AdaptWithOptions reports terminal metadata synchronously while reading.
// Chat streaming usage is metered independently of its visibility to clients.
func AdaptWithOptions(body io.ReadCloser, chat, stream, includeUsage bool, onFailure func(code, param string), onIncomplete func(reason string), onUsage func(AggregateUsage)) io.ReadCloser {
	return AdaptWithTier(body, chat, stream, includeUsage, onFailure, onIncomplete, onUsage, nil)
}

// AdaptWithTier also reports a known service tier from the first validated
// terminal event. Missing or unrecognized tiers never trigger onTier.
func AdaptWithTier(body io.ReadCloser, chat, stream, includeUsage bool, onFailure func(code, param string), onIncomplete func(reason string), onUsage func(AggregateUsage), onTier func(string)) io.ReadCloser {
	return AdaptWithObserver(body, chat, stream, includeUsage, ResponseObserver{
		OnFailure: onFailure, OnIncomplete: onIncomplete, OnUsage: onUsage, OnTier: onTier,
	})
}

// ResponseObserver receives upstream metadata as the response is read. Only
// a validated, successfully adapted completion triggers OnCompleted, even
// when the server omits usage or the service tier.
type ResponseObserver struct {
	OnFailure    func(code, param string)
	OnIncomplete func(reason string)
	OnUsage      func(AggregateUsage)
	OnTier       func(string)
	OnCompleted  func()
}

func AdaptWithObserver(body io.ReadCloser, chat, stream, includeUsage bool, observer ResponseObserver) io.ReadCloser {
	a := newAdapter(body, chat, stream)
	a.includeUsage = includeUsage
	a.lp.normalize = true
	a.observer = observer
	return a
}

func newAdapter(body io.ReadCloser, chat, stream bool) *adapter {
	if body == nil {
		body = io.NopCloser(bytes.NewReader(nil))
	}
	a := &adapter{
		src:    body,
		chat:   chat,
		stream: stream,
		buf:    make([]byte, 32<<10),
	}
	a.parser.maxEvent = maxSSEEventBytes
	a.lp.maxLine = maxSSELineBytes
	switch {
	case !chat && stream:
		a.mode = modePassthrough
	case stream:
		a.mode = modeChatStream
		a.cs = newChatStream(a)
	default:
		a.mode = modeAggregate
		a.agg = newAggregateState(a)
	}
	return a
}

// AggregateUsage preserves the counters observed at the subscription boundary,
// even when the downstream client did not request a usage chunk.
type AggregateUsage struct {
	InputTokens     int64
	OutputTokens    int64
	TotalTokens     int64
	CachedTokens    int64
	CacheUnreported bool
	ReasoningTokens int64
}

// AggregateError is the explicit error returned for a failed non-stream
// aggregation. Message and Code never contain upstream response content.
type AggregateError struct {
	Message string
	Code    string
	Usage   *AggregateUsage
}

func (e *AggregateError) Error() string {
	if e == nil {
		return errMsgMalformed
	}
	if e.Message == "" {
		return errMsgMalformed
	}
	return e.Message
}

func aggregateUsageFrom(u *responseUsage) *AggregateUsage {
	if u == nil {
		return nil
	}
	total := u.TotalTokens
	if total == 0 {
		total = u.InputTokens + u.OutputTokens
	}
	out := &AggregateUsage{
		InputTokens:  u.InputTokens,
		OutputTokens: u.OutputTokens,
		TotalTokens:  total,
	}
	if d := u.InputTokensDetails; d != nil && d.CachedTokens != nil {
		out.CachedTokens = *d.CachedTokens
	} else {
		out.CacheUnreported = true
	}
	if u.OutputTokensDetails != nil {
		out.ReasoningTokens = u.OutputTokensDetails.ReasoningTokens
	}
	return out
}

// CheckAggregate reads a non-stream adapted body to completion and converts an
// explicit aggregate failure (returned as a read error by Adapt) into an
// error. On success it returns a replayable body whose Close closes the
// original body. Callers own closing body on error.
func CheckAggregate(body io.ReadCloser) (io.ReadCloser, error) {
	if body == nil {
		return nil, &AggregateError{Message: errMsgMalformed}
	}
	data, err := io.ReadAll(io.LimitReader(body, int64(maxAggregateBytes)+1))
	if err != nil {
		var aggErr *AggregateError
		if errors.As(err, &aggErr) {
			return nil, aggErr
		}
		return nil, &AggregateError{Message: errMsgRead}
	}
	if len(data) > maxAggregateBytes {
		return nil, &AggregateError{Message: errMsgTooLarge}
	}
	return &checkedBody{Reader: bytes.NewReader(data), closer: body}, nil
}

type checkedBody struct {
	*bytes.Reader
	closer io.Closer
}

func (b *checkedBody) Close() error {
	if b.closer == nil {
		return nil
	}
	return b.closer.Close()
}

type adapterMode int

const (
	modePassthrough adapterMode = iota
	modeChatStream
	modeAggregate
)

type adapter struct {
	legacy       bool // Adapt preserves the older framing and usage contract.
	includeUsage bool
	observer     ResponseObserver
	tier         string

	src    io.ReadCloser
	chat   bool
	stream bool
	mode   adapterMode

	lp     lineParser
	parser sseParser
	buf    []byte

	pending    []byte
	pendingOff int
	done       bool

	closed    atomic.Bool
	closeOnce sync.Once
	closeErr  error

	ptTerminal bool
	ptTail     [4]byte
	ptTailN    int
	ptMode     uint8
	ptRaw      []byte
	cs         *chatStream
	agg        *aggregateState
	aggErr     error
}

func (a *adapter) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	if a.closed.Load() && a.pendingOff >= len(a.pending) {
		return 0, io.EOF
	}
	for {
		if a.pendingOff < len(a.pending) {
			n := copy(p, a.pending[a.pendingOff:])
			a.pendingOff += n
			if a.pendingOff >= len(a.pending) {
				a.pending = a.pending[:0]
				a.pendingOff = 0
			}
			return n, nil
		}
		if a.done {
			if a.aggErr != nil {
				return 0, a.aggErr
			}
			return 0, io.EOF
		}
		a.pending = a.pending[:0]
		a.pendingOff = 0
		switch a.mode {
		case modePassthrough:
			a.readPassthrough()
		case modeChatStream:
			a.readChatStream()
		case modeAggregate:
			a.aggregateOnce()
		}
		if a.closed.Load() && a.pendingOff >= len(a.pending) {
			return 0, io.EOF
		}
		if a.aggErr != nil && a.pendingOff >= len(a.pending) {
			return 0, a.aggErr
		}
	}
}

func (a *adapter) Close() error {
	a.closed.Store(true)
	a.closeOnce.Do(func() {
		a.closeErr = a.src.Close()
	})
	return a.closeErr
}

// ---------------------------------------------------------------------------
// Line and SSE parsing
// ---------------------------------------------------------------------------

type lineParser struct {
	maxLine   int
	line      []byte
	started   bool
	normalize bool
	skipLF    bool
}

// The adapter owns the read buffer. Normalize SSE CR and CRLF to LF before
// splitting lines, including CRLF split between two upstream reads.
func (lp *lineParser) normalizeEndings(data []byte) []byte {
	if !lp.skipLF && bytes.IndexByte(data, '\r') < 0 {
		return data
	}
	out := data[:0]
	for _, b := range data {
		if lp.skipLF {
			lp.skipLF = false
			if b == '\n' {
				continue
			}
		}
		if b == '\r' {
			lp.skipLF = true
			b = '\n'
		}
		out = append(out, b)
	}
	return out
}

func (lp *lineParser) emit(raw []byte, onLine func(line, raw []byte) error) error {
	if !lp.started {
		lp.started = true
		raw = bytes.TrimPrefix(raw, []byte("\ufeff"))
	}
	line := bytes.TrimSuffix(raw, []byte("\n"))
	return onLine(trimLineEnding(line), raw)
}

func (lp *lineParser) feed(data []byte, onLine func(line, raw []byte) error) error {
	if lp.normalize {
		data = lp.normalizeEndings(data)
	}
	for len(data) > 0 {
		idx := bytes.IndexByte(data, '\n')
		if idx < 0 {
			if len(lp.line)+len(data) > lp.maxLine {
				return errLineTooLong
			}
			lp.line = append(lp.line, data...)
			return nil
		}
		segment := data[:idx]
		if len(lp.line)+len(segment) > lp.maxLine {
			return errLineTooLong
		}
		if len(lp.line) == 0 {
			if err := lp.emit(data[:idx+1], onLine); err != nil {
				return err
			}
			data = data[idx+1:]
			continue
		}
		lp.line = append(lp.line, segment...)
		lp.line = append(lp.line, '\n')
		err := lp.emit(lp.line, onLine)
		lp.line = lp.line[:0]
		if err != nil {
			return err
		}
		data = data[idx+1:]
	}
	return nil
}

func (lp *lineParser) flush(onLine func(line, raw []byte) error) error {
	if len(lp.line) == 0 {
		return nil
	}
	err := lp.emit(lp.line, onLine)
	lp.line = lp.line[:0]
	return err
}

func trimLineEnding(line []byte) []byte {
	if len(line) > 0 && line[len(line)-1] == '\r' {
		return line[:len(line)-1]
	}
	return line
}

type sseEvent struct {
	name string
	data []byte
}

type sseParser struct {
	maxEvent  int
	eventName string
	data      []byte
	hasData   bool
	eventSize int
}

func (p *sseParser) feedLine(line []byte) (*sseEvent, error) {
	if len(line) == 0 {
		if !p.hasData && p.eventName == "" {
			return nil, nil
		}
		ev := &sseEvent{name: p.eventName, data: p.data}
		p.eventName = ""
		p.hasData = false
		p.eventSize = 0
		p.data = p.data[:0]
		return ev, nil
	}
	if line[0] == ':' {
		return nil, nil
	}
	field, value := splitSSEField(line)
	switch field {
	case "event":
		p.eventName = string(value)
	case "data":
		if p.hasData {
			if p.eventSize+1 > p.maxEvent {
				return nil, errEventTooLarge
			}
			p.eventSize++
			p.data = append(p.data, '\n')
		}
		if p.eventSize+len(value) > p.maxEvent {
			return nil, errEventTooLarge
		}
		p.eventSize += len(value)
		p.data = append(p.data, value...)
		p.hasData = true
	}
	return nil, nil
}

func (p *sseParser) pending() bool {
	return p.hasData || p.eventName != ""
}

func splitSSEField(line []byte) (string, []byte) {
	idx := bytes.IndexByte(line, ':')
	if idx < 0 {
		return string(line), nil
	}
	field := string(line[:idx])
	value := line[idx+1:]
	if len(value) > 0 && value[0] == ' ' {
		value = value[1:]
	}
	return field, value
}

func appendSSE(dst []byte, event string, data []byte) []byte {
	if event != "" {
		dst = append(dst, "event: "...)
		dst = append(dst, event...)
		dst = append(dst, '\n')
	}
	dst = append(dst, "data: "...)
	dst = append(dst, data...)
	dst = append(dst, '\n', '\n')
	return dst
}

func adaptErrorMessage(err error) string {
	switch {
	case errors.Is(err, errLineTooLong), errors.Is(err, errEventTooLarge):
		return errMsgTooLarge
	case errors.Is(err, errMalformed):
		return errMsgMalformed
	default:
		return errMsgMalformed
	}
}

func terminalName(name string) bool {
	switch name {
	case "response.completed", "response.incomplete", "response.failed", "error":
		return true
	}
	return false
}

type descriptor struct {
	Code  string `json:"code"`
	Param string `json:"param"`
	Type  string `json:"type"`
}

type terminalResponse struct {
	Tier    json.RawMessage   `json:"service_tier"`
	Status  string            `json:"status"`
	Error   *descriptor       `json:"error"`
	Details incompleteDetails `json:"incomplete_details"`
	Usage   json.RawMessage   `json:"usage"`
	Output  json.RawMessage   `json:"output"`
}

// Decode only protocol identifiers and numeric usage, never message text or output.
type terminalEnvelope struct {
	descriptor
	Tier     json.RawMessage   `json:"service_tier"`
	Error    *descriptor       `json:"error"`
	Response *terminalResponse `json:"response"`
	Details  incompleteDetails `json:"incomplete_details"`
	Usage    json.RawMessage   `json:"usage"`
}

type terminalEvent struct {
	seen    bool
	invalid bool
	failure string
	code    string
	usage   *responseUsage
}

func hasUsageCounters(raw json.RawMessage) bool {
	var counters struct {
		Input  *int64 `json:"input_tokens"`
		Output *int64 `json:"output_tokens"`
		Total  *int64 `json:"total_tokens"`
	}
	if len(raw) == 0 || json.Unmarshal(raw, &counters) != nil {
		return false
	}
	seen := false
	for _, n := range []*int64{counters.Input, counters.Output, counters.Total} {
		if n != nil {
			if *n < 0 {
				return false
			}
			seen = true // Explicit zero is a valid counter.
		}
	}
	return seen
}

func (a *adapter) observeTerminal(name string, data []byte) terminalEvent {
	var ev terminalEnvelope
	decodeErr := json.Unmarshal(data, &ev)
	if name == "" || name == "message" {
		name = ev.Type
	}
	if !terminalName(name) && !terminalName(ev.Type) {
		return terminalEvent{}
	}
	var r terminalResponse
	if ev.Response != nil {
		r = *ev.Response
	}
	// A broken optional field must not downgrade a failure to passthrough.
	// Conversely a bare event label isn't proof of successful inference.
	failed := name == "error" || name == "response.failed" || ev.Type == "error" || ev.Type == "response.failed" ||
		r.Status == "failed" || r.Error != nil || ev.Error != nil
	// Use the same precedence as eventUsage: response.usage takes priority.
	usage := r.Usage
	if !rawPresent(usage) {
		usage = ev.Usage
	}
	hasResult := r.Status == "completed" || r.Status == "incomplete" ||
		r.Status == "" && (bytes.HasPrefix(r.Output, []byte("[")) || hasUsageCounters(usage) || r.Details.Reason != "")
	if !failed && (decodeErr != nil || ev.Type != "" && ev.Type != name || !hasResult) {
		return terminalEvent{invalid: true}
	}
	fail, incomplete := a.observer.OnFailure, a.observer.OnIncomplete
	a.observer.OnFailure, a.observer.OnIncomplete = nil, nil
	rawTier := r.Tier
	if !rawPresent(rawTier) {
		rawTier = ev.Tier
	}
	value, _ := rawString(rawTier)
	a.tier = normalizeTier(value)
	if decodeErr != nil || ev.Type != "" && ev.Type != name || rawPresent(r.Output) && !bytes.HasPrefix(r.Output, []byte("[")) {
		// Responses passthrough does not decode output items. A malformed
		// envelope is not evidence of recovery, even with status=completed.
		a.observer.OnCompleted = nil
		a.tier = ""
	}
	// Meter before downstream aggregation loses event-level fields or hides
	// missing counters. Chat streams meter their final usage in emitUsage.
	if (!a.chat || !a.stream) && a.observer.OnUsage != nil {
		var u responseUsage
		if hasUsageCounters(usage) && json.Unmarshal(usage, &u) == nil {
			a.observer.OnUsage(*aggregateUsageFrom(&u))
		}
		a.observer.OnUsage = nil
	}
	event := terminalEvent{seen: true}
	switch {
	case failed:
		a.observer.OnCompleted = nil
		event.failure = "response.failed"
		if name == "error" {
			event.failure = name
		}
		var nested, top descriptor
		if r.Error != nil {
			nested = *r.Error
		}
		if ev.Error != nil {
			top = *ev.Error
		}
		event.code = cmp.Or(nested.Code, top.Code, ev.Code, nested.Type, top.Type)
		if fail != nil {
			fail(event.code, cmp.Or(nested.Param, top.Param, ev.Param))
		}
		var u responseUsage
		if hasUsageCounters(usage) && json.Unmarshal(usage, &u) == nil {
			event.usage = &u
		}
		a.reportTerminal() // The served tier and billed usage are independent.
	case name == "response.incomplete" || r.Status == "incomplete":
		a.observer.OnCompleted = nil
		if incomplete != nil {
			incomplete(cmp.Or(r.Details.Reason, ev.Details.Reason))
		}
	}
	return event
}

// Success must survive the mode-specific decoder before it becomes evidence.
func (a *adapter) reportTerminal() {
	if a.observer.OnCompleted != nil {
		a.observer.OnCompleted()
		a.observer.OnCompleted = nil
	}
	if a.observer.OnTier != nil && a.tier != "" {
		a.observer.OnTier(a.tier)
	}
	a.observer.OnTier = nil
}

// Error payloads
// ---------------------------------------------------------------------------

type apiError struct {
	Message string `json:"message"`
	Type    string `json:"type"`
	Code    string `json:"code,omitempty"`
}

type apiErrorResponse struct {
	Error apiError `json:"error"`
}

type responsesErrorEvent struct {
	Type    string `json:"type"`
	Code    string `json:"code,omitempty"`
	Message string `json:"message"`
}

func errorJSONBytes(message, code string) []byte {
	b, _ := json.Marshal(apiErrorResponse{Error: apiError{
		Message: message,
		Type:    "upstream_error",
		Code:    code,
	}})
	return b
}

// Only known protocol identifiers may be copied into synthesized errors.
func publicErrorCode(code string) string {
	switch code {
	case "rate_limit", "rate_limit_exceeded", "insufficient_quota", "server_error",
		"subscription_sharing_usage_limit_exceeded", "subscription_sharing_usage_unavailable",
		"subscription_sharing_user_unavailable", "subscription_sharing_unsupported_capability",
		"subscription_sharing_user_not_eligible", "subscription_sharing_route_not_supported",
		"context_length_exceeded", "invalid_request_error", "content_filter", "model_not_found":
		return code
	}
	return ""
}

func extractErrorCode(raw json.RawMessage, fallbackCode, fallbackType string) string {
	if rawPresent(raw) {
		var eb apiError
		if json.Unmarshal(raw, &eb) == nil {
			if eb.Code != "" {
				return eb.Code
			}
			if eb.Type != "" && eb.Type != "error" {
				return eb.Type
			}
		}
	}
	if fallbackCode != "" {
		return fallbackCode
	}
	if fallbackType != "" && fallbackType != "error" {
		return fallbackType
	}
	return ""
}

// ---------------------------------------------------------------------------
// Passthrough Responses stream
// ---------------------------------------------------------------------------

func (a *adapter) readPassthrough() {
	for !a.done {
		n, err := a.src.Read(a.buf)
		if n > 0 {
			if ferr := a.lp.feed(a.buf[:n], a.handlePassthroughRawLine); ferr != nil {
				if errors.Is(ferr, errStop) {
					return
				}
				if !a.closed.Load() {
					a.flushPassthroughRaw()
					a.failPassthrough(adaptErrorMessage(ferr))
				}
				return
			}
			if a.done {
				return
			}
		}
		if err != nil {
			if a.closed.Load() {
				a.ptRaw = a.ptRaw[:0]
				a.done = true
				return
			}
			if errors.Is(err, io.EOF) {
				if ferr := a.lp.flush(a.handlePassthroughRawLine); ferr != nil {
					if !errors.Is(ferr, errStop) && !a.closed.Load() {
						a.flushPassthroughRaw()
						a.failPassthrough(adaptErrorMessage(ferr))
					}
					return
				}
				a.flushPassthroughRaw()
				if a.ptTerminal {
					a.done = true
					return
				}
				a.failPassthrough(errMsgEOF)
				return
			}
			a.flushPassthroughRaw()
			a.failPassthrough(errMsgRead)
			return
		}
		if n > 0 {
			return
		}
	}
}

const (
	ptBuffer uint8 = iota
	ptStream
	ptDrop
)

func maxPassthroughEventBytes() int {
	return maxSSEEventBytes*4 + maxSSELineBytes
}

func (a *adapter) appendPassRaw(data []byte) {
	if len(data) == 0 {
		return
	}
	a.pending = append(a.pending, data...)
	a.notePTTail(data)
}

// Suppress independent quota metadata and unclassifiable JSON. The gateway
// buffers one bounded event so a failure can be redacted before any write.
func isCodexRateLimitsEvent(ev *sseEvent) bool {
	if ev.name != "" && ev.name != "message" {
		return ev.name == "codex.rate_limits"
	}
	data := bytes.TrimSpace(ev.data)
	if len(data) == 0 || data[0] != '{' {
		return false
	}
	var envelope struct {
		Type string `json:"type"`
	}
	if err := json.Unmarshal(data, &envelope); err != nil {
		return !json.Valid(data)
	}
	return envelope.Type == "codex.rate_limits"
}

func (a *adapter) observePassthroughEvent(ev *sseEvent) bool {
	if bytes.Equal(bytes.TrimSpace(ev.data), []byte("[DONE]")) {
		return !a.ptTerminal
	}
	isQuota := isCodexRateLimitsEvent(ev)
	if isQuota {
		return true
	}
	event := a.observeTerminal(ev.name, ev.data)
	if event.seen {
		a.ptTerminal = true
		if event.failure == "" {
			a.reportTerminal()
		}
	}
	if event.failure == "" {
		return event.invalid
	}
	// Rebuild failure events from allowed fields. Never copy upstream
	// error messages, parameters or partial response objects downstream.
	name, usage := event.failure, event.usage
	safe := apiError{Message: "upstream response failed", Type: "upstream_error", Code: publicErrorCode(event.code)}
	var payload []byte
	if name == "error" {
		payload, _ = json.Marshal(map[string]any{"type": name, "message": safe.Message, "code": safe.Code, "usage": usage})
	} else {
		payload, _ = json.Marshal(map[string]any{"type": name, "response": map[string]any{"status": "failed", "error": safe, "usage": usage}})
	}
	a.pending = appendSSE(a.pending, name, payload)
	return true
}

func (a *adapter) feedPassthroughLineOnly(line []byte) error {
	ev, err := a.parser.feedLine(line)
	if err != nil {
		return err
	}
	if ev != nil {
		a.observePassthroughEvent(ev)
	}
	return nil
}

func (a *adapter) startPassthroughStream(raw, line []byte) error {
	if len(a.ptRaw)+len(raw) > maxPassthroughEventBytes() {
		a.ptRaw = a.ptRaw[:0]
		a.ptMode = ptDrop
		return errEventTooLarge
	}
	a.ptRaw = append(a.ptRaw, raw...)
	a.appendPassRaw(a.ptRaw)
	a.ptRaw = a.ptRaw[:0]
	a.ptMode = ptStream
	return a.feedPassthroughLineOnly(line)
}

func (a *adapter) handlePassthroughRawLine(line, raw []byte) error {
	// Named events may already be streaming, or follow a buffered data
	// line. Never release a premature sentinel in either field order.
	if !a.ptTerminal && len(line) != 0 {
		if field, value := splitSSEField(line); field == "data" && bytes.Equal(bytes.TrimSpace(value), []byte("[DONE]")) {
			if a.ptMode == ptBuffer {
				a.ptMode = ptDrop
				a.ptRaw = a.ptRaw[:0]
			}
			return a.feedPassthroughLineOnly(line)
		}
	}
	switch a.ptMode {
	case ptStream:
		a.appendPassRaw(raw)
		ev, err := a.parser.feedLine(line)
		if err != nil {
			return err
		}
		if len(line) == 0 {
			if ev != nil {
				a.observePassthroughEvent(ev)
			}
			a.ptMode = ptBuffer
		}
		return nil
	case ptDrop:
		ev, err := a.parser.feedLine(line)
		if err != nil {
			return err
		}
		if len(line) == 0 {
			if ev != nil {
				a.observePassthroughEvent(ev)
			}
			a.ptMode = ptBuffer
			a.ptRaw = a.ptRaw[:0]
		}
		return nil
	}
	if len(line) == 0 {
		if len(a.ptRaw)+len(raw) > maxPassthroughEventBytes() {
			a.ptRaw = a.ptRaw[:0]
			a.ptMode = ptDrop
			return errEventTooLarge
		}
		a.ptRaw = append(a.ptRaw, raw...)
		ev, err := a.parser.feedLine(line)
		if err != nil {
			return err
		}
		if ev == nil || !a.observePassthroughEvent(ev) {
			a.appendPassRaw(a.ptRaw)
		}
		a.ptRaw = a.ptRaw[:0]
		if a.ptTerminal && !a.legacy {
			a.done = true
			return errStop
		}
		return nil
	}
	field, value := splitSSEField(line)
	switch field {
	case "event":
		name := string(value)
		if name == "codex.rate_limits" {
			a.ptRaw = a.ptRaw[:0]
			a.ptMode = ptDrop
			return a.feedPassthroughLineOnly(line)
		}
		if a.legacy && name != "" && name != "message" && !terminalName(name) {
			return a.startPassthroughStream(raw, line)
		}
	}
	// A data line can start with a nested object. Only classify the joined
	// payload at the event boundary, never the continuation line in isolation.
	if len(a.ptRaw)+len(raw) > maxPassthroughEventBytes() {
		a.ptRaw = a.ptRaw[:0]
		a.ptMode = ptDrop
		return errEventTooLarge
	}
	a.ptRaw = append(a.ptRaw, raw...)
	_, err := a.parser.feedLine(line)
	if err != nil {
		a.ptRaw = a.ptRaw[:0]
	}
	return err
}

// Never flush unclassified JSON metadata on EOF.
func (a *adapter) flushPassthroughRaw() {
	if a.ptMode == ptStream || a.ptMode == ptDrop || !a.legacy || terminalName(a.parser.eventName) {
		a.ptRaw = a.ptRaw[:0]
		return
	}
	if len(a.ptRaw) == 0 {
		return
	}
	if isCodexRateLimitsEvent(&sseEvent{name: a.parser.eventName, data: a.parser.data}) {
		a.ptRaw = a.ptRaw[:0]
		return
	}
	a.appendPassRaw(a.ptRaw)
	a.ptRaw = a.ptRaw[:0]
}

func (a *adapter) notePTTail(data []byte) {
	if len(data) >= 4 {
		copy(a.ptTail[:], data[len(data)-4:])
		a.ptTailN = 4
		return
	}
	total := a.ptTailN + len(data)
	if total > 4 {
		drop := total - 4
		copy(a.ptTail[:], a.ptTail[drop:a.ptTailN])
		a.ptTailN -= drop
	}
	copy(a.ptTail[a.ptTailN:], data)
	a.ptTailN += len(data)
}

func hasSSEEventBoundary(tail []byte) bool {
	return bytes.HasSuffix(tail, []byte("\n\n")) || bytes.HasSuffix(tail, []byte("\n\r\n"))
}

func (a *adapter) ensurePassthroughBoundary() {
	if a.ptTailN == 0 {
		return
	}
	tail := a.ptTail[:a.ptTailN]
	if hasSSEEventBoundary(tail) {
		return
	}
	if tail[len(tail)-1] == '\n' {
		a.pending = append(a.pending, '\n')
		return
	}
	a.pending = append(a.pending, '\n', '\n')
}

func (a *adapter) failPassthrough(msg string) {
	if a.ptTerminal {
		a.done = true
		return
	}
	data, _ := json.Marshal(responsesErrorEvent{
		Type:    "error",
		Code:    "upstream_error",
		Message: msg,
	})
	a.ensurePassthroughBoundary()
	a.pending = appendSSE(a.pending, "error", data)
	a.done = true
}

// ---------------------------------------------------------------------------
// Chat Completions stream conversion
// ---------------------------------------------------------------------------

type responseObject struct {
	ID                string             `json:"id"`
	Object            string             `json:"object"`
	CreatedAt         int64              `json:"created_at"`
	Status            string             `json:"status"`
	Model             string             `json:"model"`
	Output            []responseItem     `json:"output"`
	Usage             *responseUsage     `json:"usage"`
	IncompleteDetails *incompleteDetails `json:"incomplete_details"`
	Error             *responseError     `json:"error"`
}

type incompleteDetails struct {
	Reason string `json:"reason"`
}

type responseError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	Type    string `json:"type"`
}

type responseUsage struct {
	InputTokens         int64                       `json:"input_tokens"`
	OutputTokens        int64                       `json:"output_tokens"`
	TotalTokens         int64                       `json:"total_tokens"`
	InputTokensDetails  *responseInputTokenDetails  `json:"input_tokens_details"`
	OutputTokensDetails *responseOutputTokenDetails `json:"output_tokens_details"`
}

type responseInputTokenDetails struct {
	CachedTokens *int64 `json:"cached_tokens,omitempty"`
}

type responseOutputTokenDetails struct {
	ReasoningTokens int64 `json:"reasoning_tokens"`
}

type responseItem struct {
	ID        string            `json:"id"`
	Type      string            `json:"type"`
	Role      string            `json:"role"`
	Status    string            `json:"status"`
	Content   []responseContent `json:"content"`
	Summary   []responseSummary `json:"summary"`
	CallID    string            `json:"call_id"`
	Name      string            `json:"name"`
	Arguments string            `json:"arguments"`
}

type responseContent struct {
	Type    string `json:"type"`
	Text    string `json:"text"`
	Refusal string `json:"refusal"`
}

type responseSummary struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

type eventEnvelope struct {
	Type         string          `json:"type"`
	Refusal      string          `json:"refusal"`
	Delta        string          `json:"delta"`
	Text         string          `json:"text"`
	ItemID       string          `json:"item_id"`
	CallID       string          `json:"call_id"`
	OutputIndex  *int            `json:"output_index"`
	ContentIndex *int            `json:"content_index"`
	SummaryIndex *int            `json:"summary_index"`
	Name         string          `json:"name"`
	Arguments    string          `json:"arguments"`
	Item         json.RawMessage `json:"item"`
	Response     json.RawMessage `json:"response"`
	Error        json.RawMessage `json:"error"`
	Usage        json.RawMessage `json:"usage"`
	Code         string          `json:"code"`
	Message      string          `json:"message"`
}

func eventUsage(env *eventEnvelope, resp *responseObject) *responseUsage {
	if resp != nil && resp.Usage != nil {
		return resp.Usage
	}
	if env != nil && rawPresent(env.Usage) {
		var u responseUsage
		if json.Unmarshal(env.Usage, &u) == nil {
			return &u
		}
	}
	return nil
}

type chatChunk struct {
	Tier    string       `json:"service_tier,omitempty"`
	ID      string       `json:"id"`
	Object  string       `json:"object"`
	Created int64        `json:"created"`
	Model   string       `json:"model"`
	Choices []chatChoice `json:"choices"`
	Usage   *chatUsage   `json:"usage,omitempty"`
}

type chatChoice struct {
	Index        int       `json:"index"`
	Delta        chatDelta `json:"delta"`
	FinishReason *string   `json:"finish_reason"`
}

type chatDelta struct {
	Role             string              `json:"role,omitempty"`
	Content          string              `json:"content,omitempty"`
	ReasoningContent string              `json:"reasoning_content,omitempty"`
	Refusal          string              `json:"refusal,omitempty"`
	ToolCalls        []chatToolCallDelta `json:"tool_calls,omitempty"`
}

type chatToolCallDelta struct {
	Index    int               `json:"index"`
	ID       string            `json:"id,omitempty"`
	Type     string            `json:"type,omitempty"`
	Function chatFunctionDelta `json:"function"`
}

type chatFunctionDelta struct {
	Name      string `json:"name,omitempty"`
	Arguments string `json:"arguments,omitempty"`
}

type chatUsage struct {
	PromptTokens            int64                       `json:"prompt_tokens"`
	CompletionTokens        int64                       `json:"completion_tokens"`
	TotalTokens             int64                       `json:"total_tokens"`
	PromptTokensDetails     *chatPromptTokensDetails    `json:"prompt_tokens_details,omitempty"`
	CompletionTokensDetails *chatCompletionTokenDetails `json:"completion_tokens_details,omitempty"`
}

type chatPromptTokensDetails struct {
	CachedTokens int64 `json:"cached_tokens"`
}

type chatCompletionTokenDetails struct {
	ReasoningTokens int64 `json:"reasoning_tokens"`
}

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

func convertUsage(u *responseUsage) *chatUsage {
	if u == nil {
		return nil
	}
	out := &chatUsage{
		PromptTokens:     u.InputTokens,
		CompletionTokens: u.OutputTokens,
		TotalTokens:      u.TotalTokens,
	}
	if out.TotalTokens == 0 {
		out.TotalTokens = out.PromptTokens + out.CompletionTokens
	}
	if d := u.InputTokensDetails; d != nil && d.CachedTokens != nil {
		out.PromptTokensDetails = &chatPromptTokensDetails{CachedTokens: *d.CachedTokens}
	}
	if u.OutputTokensDetails != nil {
		out.CompletionTokensDetails = &chatCompletionTokenDetails{ReasoningTokens: u.OutputTokensDetails.ReasoningTokens}
	}
	return out
}

type streamTool struct {
	index    int
	itemID   string
	callID   string
	name     string
	started  bool
	argsSeen bool
	pending  strings.Builder
}

type chatStream struct {
	a        *adapter
	id       string
	model    string
	created  int64
	started  bool
	finished bool
	errored  bool

	textEmitted      bool
	refusalEmitted   bool
	reasoningEmitted bool
	tools            map[int]*streamTool
	byID             map[string]int
	byOut            map[int]int
	nextTool         int
	bufferedArgs     int
	reasoningItems   map[string]bool
	usage            *chatUsage
	usageEmitted     bool
}

func newChatStream(a *adapter) *chatStream {
	return &chatStream{
		a:              a,
		created:        time.Now().Unix(),
		tools:          map[int]*streamTool{},
		byID:           map[string]int{},
		byOut:          map[int]int{},
		reasoningItems: map[string]bool{},
	}
}

func (c *chatStream) chunkID() string {
	if c.id != "" {
		return c.id
	}
	return "chatcmpl-planbridge"
}

func (c *chatStream) applyMeta(resp *responseObject) {
	if resp == nil {
		return
	}
	if resp.ID != "" {
		c.id = resp.ID
	}
	if resp.Model != "" {
		c.model = resp.Model
	}
	if resp.CreatedAt > 0 {
		c.created = resp.CreatedAt
	}
}

func (c *chatStream) start() {
	if c.started {
		return
	}
	c.started = true
	c.emitChunk(chatDelta{Role: "assistant"}, nil, nil)
}

func (c *chatStream) emitChunk(delta chatDelta, finish *string, usage *chatUsage) {
	chunk := chatChunk{
		ID:      c.chunkID(),
		Object:  "chat.completion.chunk",
		Created: c.created,
		Model:   c.model,
		Choices: []chatChoice{{Index: 0, Delta: delta, FinishReason: finish}},
		Usage:   usage,
	}
	if finish != nil {
		chunk.Tier = c.a.tier
	}
	if usage != nil && !c.a.legacy {
		chunk.Choices = []chatChoice{}
	}
	b, _ := json.Marshal(chunk)
	c.a.pending = appendSSE(c.a.pending, "", b)
}

func (c *chatStream) emitDelta(delta chatDelta) {
	c.start()
	c.emitChunk(delta, nil, nil)
}

func (c *chatStream) finish(reason string) {
	if c.finished {
		return
	}
	if !c.toolsComplete() {
		c.emitFailure(errMsgToolIncomplete, "")
		return
	}
	c.a.reportTerminal()
	for _, t := range c.tools {
		c.maybeStartTool(t)
	}
	c.finished = true
	c.start()
	if reason == "" {
		reason = "stop"
	}
	fr := reason
	if c.a.legacy {
		c.emitChunk(chatDelta{}, &fr, c.usage)
	} else {
		c.emitChunk(chatDelta{}, &fr, nil)
		c.emitUsage()
	}
	c.a.pending = append(c.a.pending, "data: [DONE]\n\n"...)
	c.a.done = true
}

func (c *chatStream) emitUsage() {
	if c.usage == nil || c.usageEmitted {
		return
	}
	c.usageEmitted = true
	u := c.usage
	if c.a.observer.OnUsage != nil && u.TotalTokens > 0 && u.PromptTokens >= 0 && u.CompletionTokens >= 0 {
		usage := AggregateUsage{
			InputTokens: u.PromptTokens, OutputTokens: u.CompletionTokens, TotalTokens: u.TotalTokens,
			CacheUnreported: u.PromptTokensDetails == nil,
		}
		if u.PromptTokensDetails != nil {
			usage.CachedTokens = max(0, u.PromptTokensDetails.CachedTokens)
		}
		c.a.observer.OnUsage(usage)
	}
	if c.a.legacy || c.a.includeUsage {
		c.emitChunk(chatDelta{}, nil, u)
	}
}

func (c *chatStream) emitFailure(message, code string) {
	if c.finished {
		return
	}
	c.finished = true
	c.errored = true
	c.emitUsage()
	b := errorJSONBytes(message, publicErrorCode(code))
	c.a.pending = appendSSE(c.a.pending, "", b)
	c.a.done = true
}

// Decode failure metadata even if a field used only by deltas is ill-typed.
// An invalid non-terminal event must still fail normal protocol validation.
func (a *adapter) decodeEvent(name string, data []byte, env *eventEnvelope) (string, terminalEvent, error) {
	err := json.Unmarshal(data, env)
	if name == "" || name == "message" {
		name = env.Type
	}
	if !a.legacy && (terminalName(name) || terminalName(env.Type)) {
		event := a.observeTerminal(name, data)
		if event.invalid || event.failure != "" {
			return name, event, nil
		}
	}
	if err != nil {
		return "", terminalEvent{}, errMalformed
	}
	return name, terminalEvent{}, nil
}

func (c *chatStream) handleEvent(name string, data []byte) error {
	if len(data) == 0 {
		return nil
	}
	if string(data) == "[DONE]" {
		return errMalformed
	}
	var env eventEnvelope
	name, event, err := c.a.decodeEvent(name, data, &env)
	if err != nil || event.invalid {
		return err
	}
	if event.failure != "" {
		if event.usage != nil {
			c.usage = convertUsage(event.usage)
		}
		c.emitFailure("upstream response failed", event.code)
		return nil
	}
	switch name {
	case "response.created":
		if rawPresent(env.Response) {
			var resp responseObject
			if err := json.Unmarshal(env.Response, &resp); err != nil {
				return errMalformed
			}
			c.applyMeta(&resp)
		}
		c.start()
	case "response.output_text.delta":
		if env.Delta != "" {
			c.emitDelta(chatDelta{Content: env.Delta})
			c.textEmitted = true
		}
	case "response.refusal.delta":
		if env.Delta != "" {
			c.emitDelta(chatDelta{Refusal: env.Delta})
			c.refusalEmitted = true
		}
	case "response.refusal.done":
		c.emitMissingMessage("", env.Refusal)
	case "response.reasoning_summary_text.delta", "response.reasoning_text.delta":
		if env.Delta != "" {
			c.emitDelta(chatDelta{ReasoningContent: env.Delta})
			c.reasoningEmitted = true
			c.reasoningItems[itemKey(env.ItemID, env.OutputIndex)] = true
		}
	case "response.output_item.added":
		if rawPresent(env.Item) {
			var item responseItem
			if err := json.Unmarshal(env.Item, &item); err != nil {
				return errMalformed
			}
			if err := c.handleItemAdded(&item, env.OutputIndex); err != nil {
				return err
			}
		}
	case "response.function_call_arguments.delta":
		if err := c.handleArgsDelta(&env); err != nil {
			return err
		}
	case "response.function_call_arguments.done":
		if err := c.handleArgsDone(&env); err != nil {
			return err
		}
	case "response.output_item.done":
		if rawPresent(env.Item) {
			var item responseItem
			if err := json.Unmarshal(env.Item, &item); err != nil {
				return errMalformed
			}
			if err := c.handleItemDone(&item, env.OutputIndex); err != nil {
				return err
			}
		}
	case "response.completed", "response.incomplete":
		if rawPresent(env.Response) {
			var resp responseObject
			if err := json.Unmarshal(env.Response, &resp); err != nil {
				return errMalformed
			}
			if resp.Usage == nil {
				resp.Usage = eventUsage(&env, nil)
			}
			if err := c.handleCompleted(&resp, name == "response.incomplete"); err != nil {
				return err
			}
		} else if u := eventUsage(&env, nil); u != nil {
			c.usage = convertUsage(u)
			c.finish("stop")
		} else {
			c.finish("stop")
		}
	case "response.failed", "error":
		code := ""
		if rawPresent(env.Response) {
			var resp responseObject
			if json.Unmarshal(env.Response, &resp) == nil {
				c.applyMeta(&resp)
				if u := eventUsage(&env, &resp); u != nil {
					c.usage = convertUsage(u)
				}
				if resp.Error != nil {
					code = resp.Error.Code
				}
			}
		}
		if c.usage == nil {
			if u := eventUsage(&env, nil); u != nil {
				c.usage = convertUsage(u)
			}
		}
		if code == "" {
			code = extractErrorCode(env.Error, env.Code, env.Type)
		}
		if name == "error" {
			c.emitFailure("upstream error", code)
		} else {
			c.emitFailure("upstream response failed", code)
		}
	default:
		// Unknown valid events (content_part.added, output_item.done for
		// non-message items, keep-alives, vendor extensions) are ignored.
	}
	return nil
}

func itemKey(id string, outIdx *int) string {
	if id != "" {
		return "id:" + id
	}
	if outIdx != nil {
		return "out:" + strconv.Itoa(*outIdx)
	}
	return "out:0"
}

func (c *chatStream) toolsComplete() bool {
	for _, t := range c.tools {
		if t.callID == "" || t.name == "" {
			return false
		}
	}
	return true
}

func (c *chatStream) lookupTool(id string, outIdx *int) *streamTool {
	if id != "" {
		if idx, ok := c.byID[id]; ok {
			return c.tools[idx]
		}
	}
	if outIdx != nil {
		if idx, ok := c.byOut[*outIdx]; ok {
			return c.tools[idx]
		}
	}
	return nil
}

func (c *chatStream) registerTool(itemID string, outIdx *int) *streamTool {
	idx := c.nextTool
	c.nextTool++
	t := &streamTool{index: idx, itemID: itemID}
	c.tools[idx] = t
	if itemID != "" {
		c.byID[itemID] = idx
	}
	if outIdx != nil {
		c.byOut[*outIdx] = idx
	}
	return t
}

func (c *chatStream) bindTool(t *streamTool, itemID, callID string, outIdx *int) {
	if itemID != "" {
		if t.itemID == "" {
			t.itemID = itemID
		}
		c.byID[itemID] = t.index
		c.byID[t.itemID] = t.index
	}
	if callID != "" {
		if t.callID == "" {
			t.callID = callID
		}
		c.byID[callID] = t.index
		c.byID[t.callID] = t.index
	}
	if outIdx != nil {
		c.byOut[*outIdx] = t.index
	}
}

func (c *chatStream) maybeStartTool(t *streamTool) {
	if t.started || t.callID == "" || t.name == "" {
		return
	}
	t.started = true
	c.start()
	c.emitChunk(chatDelta{ToolCalls: []chatToolCallDelta{{
		Index: t.index,
		ID:    t.callID,
		Type:  "function",
		Function: chatFunctionDelta{
			Name: t.name,
		},
	}}}, nil, nil)
	if t.pending.Len() > 0 {
		args := t.pending.String()
		c.bufferedArgs -= len(args)
		t.pending.Reset()
		c.emitChunk(chatDelta{ToolCalls: []chatToolCallDelta{{
			Index:    t.index,
			Function: chatFunctionDelta{Arguments: args},
		}}}, nil, nil)
	}
}

func (c *chatStream) captureToolArgs(t *streamTool, args string) error {
	if args == "" {
		return nil
	}
	t.argsSeen = true
	c.maybeStartTool(t)
	if !t.started {
		if c.bufferedArgs+len(args) > maxBufferedToolArgs {
			return errEventTooLarge
		}
		t.pending.WriteString(args)
		c.bufferedArgs += len(args)
		return nil
	}
	c.start()
	c.emitChunk(chatDelta{ToolCalls: []chatToolCallDelta{{
		Index:    t.index,
		Function: chatFunctionDelta{Arguments: args},
	}}}, nil, nil)
	return nil
}

func (c *chatStream) handleItemAdded(item *responseItem, outIdx *int) error {
	if item.Type != "function_call" {
		return nil
	}
	t := c.lookupTool(item.ID, outIdx)
	if t == nil {
		t = c.registerTool(item.ID, outIdx)
	}
	c.bindTool(t, item.ID, item.CallID, outIdx)
	if t.name == "" && item.Name != "" {
		t.name = item.Name
	}
	c.maybeStartTool(t)
	if item.Arguments != "" && !t.argsSeen {
		return c.captureToolArgs(t, item.Arguments)
	}
	return nil
}

func (c *chatStream) handleArgsDelta(env *eventEnvelope) error {
	t := c.lookupTool(env.ItemID, env.OutputIndex)
	if t == nil {
		t = c.registerTool(env.ItemID, env.OutputIndex)
	}
	c.bindTool(t, env.ItemID, env.CallID, env.OutputIndex)
	if t.name == "" && env.Name != "" {
		t.name = env.Name
	}
	c.maybeStartTool(t)
	if env.Delta != "" {
		return c.captureToolArgs(t, env.Delta)
	}
	return nil
}

func (c *chatStream) handleArgsDone(env *eventEnvelope) error {
	t := c.lookupTool(env.ItemID, env.OutputIndex)
	if t == nil {
		t = c.registerTool(env.ItemID, env.OutputIndex)
	}
	c.bindTool(t, env.ItemID, env.CallID, env.OutputIndex)
	if t.name == "" && env.Name != "" {
		t.name = env.Name
	}
	c.maybeStartTool(t)
	if env.Arguments != "" && !t.argsSeen {
		return c.captureToolArgs(t, env.Arguments)
	}
	return nil
}

func (c *chatStream) handleItemDone(item *responseItem, outIdx *int) error {
	switch item.Type {
	case "function_call":
		t := c.lookupTool(item.ID, outIdx)
		if t == nil {
			t = c.registerTool(item.ID, outIdx)
		}
		c.bindTool(t, item.ID, item.CallID, outIdx)
		if t.name == "" && item.Name != "" {
			t.name = item.Name
		}
		c.maybeStartTool(t)
		if item.Arguments != "" && !t.argsSeen {
			return c.captureToolArgs(t, item.Arguments)
		}
	case "reasoning":
		key := itemKey(item.ID, outIdx)
		if !c.reasoningItems[key] {
			if text := reasoningText(item); text != "" {
				c.emitDelta(chatDelta{ReasoningContent: text})
				c.reasoningEmitted = true
				c.reasoningItems[key] = true
			}
		}
	case "message":
		c.emitMissingMessage(messageText(item))
	}
	return nil
}

func (c *chatStream) emitMissingMessage(text, refusal string) {
	if !c.textEmitted && text != "" {
		c.emitDelta(chatDelta{Content: text})
		c.textEmitted = true
	}
	if !c.refusalEmitted && refusal != "" {
		c.emitDelta(chatDelta{Refusal: refusal})
		c.refusalEmitted = true
	}
}

func (c *chatStream) handleCompleted(resp *responseObject, incomplete bool) error {
	c.applyMeta(resp)
	if resp.Usage != nil {
		c.usage = convertUsage(resp.Usage)
	}
	if resp.Status == "failed" {
		code := ""
		if resp.Error != nil {
			code = resp.Error.Code
		}
		c.emitFailure("upstream response failed", code)
		return nil
	}
	if err := c.fallbackFromOutput(resp); err != nil {
		return err
	}
	reason := "stop"
	if incomplete || resp.Status == "incomplete" {
		reason = mapIncompleteReason(resp.IncompleteDetails)
	} else if len(c.tools) > 0 {
		reason = "tool_calls"
	}
	c.finish(reason)
	return nil
}

func (c *chatStream) fallbackFromOutput(resp *responseObject) error {
	if resp == nil {
		return nil
	}
	if !c.textEmitted || !c.refusalEmitted {
		var b, refs strings.Builder
		for i := range resp.Output {
			if resp.Output[i].Type == "message" {
				text, refusal := messageText(&resp.Output[i])
				b.WriteString(text)
				refs.WriteString(refusal)
			}
		}
		c.emitMissingMessage(b.String(), refs.String())
	}
	if !c.reasoningEmitted {
		var b strings.Builder
		for i := range resp.Output {
			if resp.Output[i].Type == "reasoning" {
				b.WriteString(reasoningText(&resp.Output[i]))
			}
		}
		if b.Len() > 0 {
			c.emitDelta(chatDelta{ReasoningContent: b.String()})
			c.reasoningEmitted = true
		}
	}
	for i := range resp.Output {
		item := &resp.Output[i]
		if item.Type != "function_call" {
			continue
		}
		idx := i
		t := c.lookupTool(item.ID, &idx)
		if t == nil {
			t = c.registerTool(item.ID, &idx)
		}
		c.bindTool(t, item.ID, item.CallID, &idx)
		if t.name == "" && item.Name != "" {
			t.name = item.Name
		}
		c.maybeStartTool(t)
		if item.Arguments != "" && !t.argsSeen {
			if err := c.captureToolArgs(t, item.Arguments); err != nil {
				return err
			}
		}
	}
	return nil
}

func reasoningText(item *responseItem) string {
	var b strings.Builder
	for _, s := range item.Summary {
		if s.Type == "" || s.Type == "summary_text" || s.Type == "text" {
			b.WriteString(s.Text)
		}
	}
	for _, part := range item.Content {
		if part.Type == "reasoning_text" || part.Type == "text" {
			b.WriteString(part.Text)
		}
	}
	return b.String()
}

func messageText(item *responseItem) (string, string) {
	var text, refusal strings.Builder
	for _, part := range item.Content {
		switch part.Type {
		case "output_text", "text":
			text.WriteString(part.Text)
		case "refusal":
			refusal.WriteString(part.Refusal)
		}
	}
	return text.String(), refusal.String()
}

func mapIncompleteReason(details *incompleteDetails) string {
	if details == nil {
		return "stop"
	}
	switch details.Reason {
	case "max_output_tokens":
		return "length"
	case "content_filter":
		return "content_filter"
	default:
		return "stop"
	}
}

func (a *adapter) readChatStream() {
	for !a.done {
		n, err := a.src.Read(a.buf)
		if n > 0 {
			if ferr := a.lp.feed(a.buf[:n], a.handleChatLine); ferr != nil {
				if errors.Is(ferr, errStop) {
					return
				}
				if !a.closed.Load() {
					a.failChat(adaptErrorMessage(ferr))
				}
				return
			}
			if a.done {
				return
			}
		}
		if err != nil {
			if a.closed.Load() {
				a.done = true
				return
			}
			if errors.Is(err, io.EOF) {
				if ferr := a.lp.flush(a.handleChatLine); ferr != nil {
					if errors.Is(ferr, errStop) {
						return
					}
					if !a.closed.Load() {
						a.failChat(adaptErrorMessage(ferr))
					}
					return
				}
				if a.done {
					return
				}
				if a.cs.finished {
					a.done = true
					return
				}
				a.failChat(errMsgEOF)
				return
			}
			a.failChat(errMsgRead)
			return
		}
		if n > 0 {
			if a.pendingOff < len(a.pending) || len(a.pending) > 0 {
				return
			}
		}
	}
}

func (a *adapter) handleChatLine(line, _ []byte) error {
	ev, err := a.parser.feedLine(line)
	if err != nil {
		return err
	}
	if ev == nil {
		return nil
	}
	if err := a.cs.handleEvent(ev.name, ev.data); err != nil {
		return err
	}
	if a.done {
		return errStop
	}
	return nil
}

func (a *adapter) failChat(msg string) {
	if a.cs == nil {
		a.cs = newChatStream(a)
	}
	if !a.cs.finished {
		a.cs.emitFailure(msg, "")
	}
	a.done = true
}

// ---------------------------------------------------------------------------
// Non-stream aggregation
// ---------------------------------------------------------------------------

type aggTool struct {
	id     string
	callID string
	name   string
	args   strings.Builder
}

type aggregateState struct {
	a *adapter

	finalResponse json.RawMessage
	terminalSeen  bool
	failed        bool
	failureCode   string

	text              strings.Builder
	refusal           strings.Builder
	reasoning         strings.Builder
	hasTextDelta      bool
	hasReasoningDelta bool

	tools     []*aggTool
	toolByID  map[string]*aggTool
	toolByOut map[int]*aggTool

	id                string
	model             string
	created           int64
	status            string
	incompleteDetails *incompleteDetails
	usage             *responseUsage
}

func newAggregateState(a *adapter) *aggregateState {
	return &aggregateState{
		a:         a,
		toolByID:  map[string]*aggTool{},
		toolByOut: map[int]*aggTool{},
	}
}

func (s *aggregateState) registerTool(id string, outIdx *int) *aggTool {
	t := &aggTool{id: id}
	s.tools = append(s.tools, t)
	if id != "" {
		s.toolByID[id] = t
	}
	if outIdx != nil {
		s.toolByOut[*outIdx] = t
	}
	return t
}

func (s *aggregateState) findTool(id string, outIdx *int) *aggTool {
	if id != "" {
		if t, ok := s.toolByID[id]; ok {
			return t
		}
	}
	if outIdx != nil {
		if t, ok := s.toolByOut[*outIdx]; ok {
			return t
		}
	}
	return nil
}

func (s *aggregateState) bindTool(t *aggTool, id string, outIdx *int) {
	if id != "" && t.id == "" {
		t.id = id
	}
	if id != "" {
		s.toolByID[id] = t
	}
	if t.id != "" {
		s.toolByID[t.id] = t
	}
	if outIdx != nil {
		s.toolByOut[*outIdx] = t
	}
}

func (s *aggregateState) handleEvent(name string, data []byte) error {
	if len(data) == 0 {
		return nil
	}
	if string(data) == "[DONE]" {
		return errMalformed
	}
	var env eventEnvelope
	name, event, err := s.a.decodeEvent(name, data, &env)
	if err != nil || event.invalid {
		return err
	}
	if event.failure != "" {
		s.failed, s.terminalSeen = true, true
		s.failureCode = event.code
		if event.usage != nil {
			s.usage = event.usage
		}
		return nil
	}
	switch name {
	case "response.created":
		if rawPresent(env.Response) {
			var resp responseObject
			if err := json.Unmarshal(env.Response, &resp); err != nil {
				return errMalformed
			}
			s.applyMeta(&resp)
		}
	case "response.output_text.delta":
		s.text.WriteString(env.Delta)
		s.hasTextDelta = true
	case "response.refusal.delta":
		s.refusal.WriteString(env.Delta)
	case "response.refusal.done":
		if s.refusal.Len() == 0 {
			s.refusal.WriteString(env.Refusal)
		}
	case "response.reasoning_summary_text.delta", "response.reasoning_text.delta":
		s.reasoning.WriteString(env.Delta)
		s.hasReasoningDelta = true
	case "response.output_item.added":
		if rawPresent(env.Item) {
			var item responseItem
			if err := json.Unmarshal(env.Item, &item); err != nil {
				return errMalformed
			}
			s.handleItemAdded(&item, env.OutputIndex)
		}
	case "response.function_call_arguments.delta":
		s.handleArgsDelta(&env)
	case "response.function_call_arguments.done":
		s.handleArgsDone(&env)
	case "response.output_item.done":
		if rawPresent(env.Item) {
			var item responseItem
			if err := json.Unmarshal(env.Item, &item); err != nil {
				return errMalformed
			}
			s.handleItemDone(&item, env.OutputIndex)
		}
	case "response.completed", "response.incomplete":
		if rawPresent(env.Response) {
			s.finalResponse = append(json.RawMessage(nil), env.Response...)
			var resp responseObject
			if err := json.Unmarshal(env.Response, &resp); err != nil {
				return errMalformed
			}
			s.applyMeta(&resp)
			s.status = resp.Status
			s.incompleteDetails = resp.IncompleteDetails
			if u := eventUsage(&env, &resp); u != nil {
				s.usage = u
			}
			if resp.Status == "failed" {
				s.failed = true
				if resp.Error != nil {
					s.failureCode = resp.Error.Code
				}
			}
			if name == "response.incomplete" && s.status == "" {
				s.status = "incomplete"
			}
		} else {
			if u := eventUsage(&env, nil); u != nil {
				s.usage = u
			}
			if name == "response.incomplete" {
				s.status = "incomplete"
			}
		}
		s.terminalSeen = true
	case "response.failed", "error":
		s.failed = true
		s.terminalSeen = true
		if rawPresent(env.Response) {
			var resp responseObject
			if json.Unmarshal(env.Response, &resp) == nil {
				s.applyMeta(&resp)
				if resp.Status != "" {
					s.status = resp.Status
				}
				if u := eventUsage(&env, &resp); u != nil {
					s.usage = u
				}
				if resp.Error != nil {
					s.failureCode = resp.Error.Code
				}
			}
		}
		if s.usage == nil {
			if u := eventUsage(&env, nil); u != nil {
				s.usage = u
			}
		}
		if s.failureCode == "" {
			s.failureCode = extractErrorCode(env.Error, env.Code, env.Type)
		}
	default:
	}
	return nil
}

func (s *aggregateState) applyMeta(resp *responseObject) {
	if resp == nil {
		return
	}
	if resp.ID != "" {
		s.id = resp.ID
	}
	if resp.Model != "" {
		s.model = resp.Model
	}
	if resp.CreatedAt > 0 {
		s.created = resp.CreatedAt
	}
}

func (s *aggregateState) handleItemAdded(item *responseItem, outIdx *int) {
	if item.Type != "function_call" {
		return
	}
	t := s.findTool(item.ID, outIdx)
	if t == nil {
		t = s.registerTool(item.ID, outIdx)
	}
	s.bindTool(t, item.ID, outIdx)
	if item.CallID != "" {
		t.callID = item.CallID
	}
	if t.name == "" {
		t.name = item.Name
	}
	if item.Arguments != "" && t.args.Len() == 0 {
		t.args.WriteString(item.Arguments)
	}
}

func (s *aggregateState) handleArgsDelta(env *eventEnvelope) {
	t := s.findTool(env.ItemID, env.OutputIndex)
	if t == nil {
		t = s.registerTool(env.ItemID, env.OutputIndex)
	}
	s.bindTool(t, env.ItemID, env.OutputIndex)
	if t.name == "" && env.Name != "" {
		t.name = env.Name
	}
	t.args.WriteString(env.Delta)
}

func (s *aggregateState) handleArgsDone(env *eventEnvelope) {
	t := s.findTool(env.ItemID, env.OutputIndex)
	if t == nil {
		t = s.registerTool(env.ItemID, env.OutputIndex)
	}
	s.bindTool(t, env.ItemID, env.OutputIndex)
	if t.name == "" && env.Name != "" {
		t.name = env.Name
	}
	if t.args.Len() == 0 && env.Arguments != "" {
		t.args.WriteString(env.Arguments)
	}
}

func (s *aggregateState) handleItemDone(item *responseItem, outIdx *int) {
	switch item.Type {
	case "function_call":
		t := s.findTool(item.ID, outIdx)
		if t == nil {
			t = s.registerTool(item.ID, outIdx)
		}
		s.bindTool(t, item.ID, outIdx)
		if item.CallID != "" {
			t.callID = item.CallID
		}
		if t.name == "" {
			t.name = item.Name
		}
		if t.args.Len() == 0 && item.Arguments != "" {
			t.args.WriteString(item.Arguments)
		}
	case "reasoning":
		if !s.hasReasoningDelta && s.reasoning.Len() == 0 {
			s.reasoning.WriteString(reasoningText(item))
		}
	case "message":
		text, refusal := messageText(item)
		if !s.hasTextDelta && s.text.Len() == 0 {
			s.text.WriteString(text)
		}
		if s.refusal.Len() == 0 {
			s.refusal.WriteString(refusal)
		}
	}
}

func (a *adapter) aggregateOnce() {
	a.done = true
	var total int64
	for {
		if a.closed.Load() {
			a.pending = a.pending[:0]
			return
		}
		n, err := a.src.Read(a.buf)
		if n > 0 {
			total += int64(n)
			if total > int64(maxAggregateBytes) {
				a.setAggregateError(errMsgTooLarge, "")
				return
			}
			if ferr := a.lp.feed(a.buf[:n], a.handleAggregateLine); ferr != nil {
				if errors.Is(ferr, errStop) {
					a.finalizeAggregate()
					return
				}
				a.setAggregateError(adaptErrorMessage(ferr), "")
				return
			}
			if a.agg.terminalSeen {
				a.finalizeAggregate()
				return
			}
		}
		if err != nil {
			if a.closed.Load() {
				a.pending = a.pending[:0]
				return
			}
			if errors.Is(err, io.EOF) {
				if ferr := a.lp.flush(a.handleAggregateLine); ferr != nil {
					if errors.Is(ferr, errStop) {
						a.finalizeAggregate()
						return
					}
					a.setAggregateError(adaptErrorMessage(ferr), "")
					return
				}
				if a.agg.terminalSeen {
					a.finalizeAggregate()
					return
				}
				if a.parser.pending() {
					a.setAggregateError(errMsgEOF, "")
					return
				}
				a.setAggregateError(errMsgEOF, "")
				return
			}
			a.setAggregateError(errMsgRead, "")
			return
		}
	}
}

func (a *adapter) handleAggregateLine(line, _ []byte) error {
	ev, err := a.parser.feedLine(line)
	if err != nil {
		return err
	}
	if ev == nil {
		return nil
	}
	if err := a.agg.handleEvent(ev.name, ev.data); err != nil {
		return err
	}
	if a.agg.terminalSeen {
		return errStop
	}
	return nil
}

func (a *adapter) setAggregateError(message, code string) {
	a.pending = a.pending[:0]
	aggErr := &AggregateError{Message: message, Code: publicErrorCode(code)}
	if a.agg != nil {
		aggErr.Usage = aggregateUsageFrom(a.agg.usage)
	}
	a.aggErr = aggErr
}

func (a *adapter) setAggregateBuildError(err error) {
	if errors.Is(err, errToolIncomplete) {
		a.setAggregateError(errMsgToolIncomplete, "")
		return
	}
	a.setAggregateError(errMsgMalformed, "")
}

func (a *adapter) finalizeAggregate() {
	if a.agg.failed {
		a.setAggregateError("upstream response failed", a.agg.failureCode)
		return
	}
	if !a.agg.terminalSeen {
		a.setAggregateError(errMsgEOF, "")
		return
	}
	if a.chat {
		b, err := a.agg.buildChatCompletion()
		if err != nil {
			a.setAggregateBuildError(err)
			return
		}
		a.pending = append(a.pending[:0], b...)
		a.reportTerminal()
		return
	}
	if len(a.agg.finalResponse) > 0 {
		trimmed := bytes.TrimSpace(a.agg.finalResponse)
		if len(trimmed) == 0 || trimmed[0] != '{' || !json.Valid(trimmed) {
			a.setAggregateError(errMsgMalformed, "")
			return
		}
		a.pending = append(a.pending[:0], trimmed...)
		a.reportTerminal()
		return
	}
	b, err := a.agg.buildResponsesFallback()
	if err != nil {
		a.setAggregateBuildError(err)
		return
	}
	a.pending = append(a.pending[:0], b...)
	a.reportTerminal()
}

func (s *aggregateState) buildResponsesFallback() ([]byte, error) {
	id := s.id
	if id == "" {
		id = "resp_planbridge"
	}
	created := s.created
	if created == 0 {
		created = time.Now().Unix()
	}
	output := make([]any, 0, 3)
	if s.reasoning.Len() > 0 {
		output = append(output, map[string]any{
			"type": "reasoning",
			"summary": []any{
				map[string]any{"type": "summary_text", "text": s.reasoning.String()},
			},
		})
	}
	if s.text.Len() > 0 || s.refusal.Len() > 0 {
		content := make([]any, 0, 2)
		if s.text.Len() > 0 {
			content = append(content, map[string]any{"type": "output_text", "text": s.text.String()})
		}
		if s.refusal.Len() > 0 {
			content = append(content, map[string]any{"type": "refusal", "refusal": s.refusal.String()})
		}
		output = append(output, map[string]any{
			"type":    "message",
			"role":    "assistant",
			"content": content,
		})
	}
	for _, t := range s.tools {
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
	status := s.status
	if status == "" {
		status = "completed"
	}
	resp := map[string]any{
		"id":         id,
		"object":     "response",
		"created_at": created,
		"status":     status,
		"model":      s.model,
		"output":     output,
	}
	if s.usage != nil {
		resp["usage"] = s.usage
	}
	return json.Marshal(resp)
}

func (s *aggregateState) buildChatCompletion() ([]byte, error) {
	var resp *responseObject
	if len(s.finalResponse) > 0 {
		trimmed := bytes.TrimSpace(s.finalResponse)
		if len(trimmed) == 0 || trimmed[0] != '{' || !json.Valid(trimmed) {
			return nil, errMalformed
		}
		var parsed responseObject
		if err := json.Unmarshal(trimmed, &parsed); err != nil {
			return nil, errMalformed
		}
		resp = &parsed
	}
	id, model, created := s.id, s.model, s.created
	if resp != nil {
		if resp.ID != "" {
			id = resp.ID
		}
		if resp.Model != "" {
			model = resp.Model
		}
		if resp.CreatedAt > 0 {
			created = resp.CreatedAt
		}
	}
	if id == "" {
		id = "chatcmpl-planbridge"
	}
	if created == 0 {
		created = time.Now().Unix()
	}

	var content, refusal, reasoning strings.Builder
	var toolCalls []chatToolCall
	usedOutput := false
	if resp != nil && len(resp.Output) > 0 {
		usedOutput = true
		for i := range resp.Output {
			item := &resp.Output[i]
			switch item.Type {
			case "message":
				text, ref := messageText(item)
				content.WriteString(text)
				refusal.WriteString(ref)
			case "function_call":
				if item.CallID == "" || item.Name == "" {
					return nil, errToolIncomplete
				}
				toolCalls = append(toolCalls, chatToolCall{
					ID:   item.CallID,
					Type: "function",
					Function: chatFunction{
						Name:      item.Name,
						Arguments: item.Arguments,
					},
				})
			case "reasoning":
				reasoning.WriteString(reasoningText(item))
			}
		}
	}
	if !usedOutput {
		content.WriteString(s.text.String())
		refusal.WriteString(s.refusal.String())
		reasoning.WriteString(s.reasoning.String())
		for _, t := range s.tools {
			if t.callID == "" || t.name == "" {
				return nil, errToolIncomplete
			}
			toolCalls = append(toolCalls, chatToolCall{
				ID:   t.callID,
				Type: "function",
				Function: chatFunction{
					Name:      t.name,
					Arguments: t.args.String(),
				},
			})
		}
	} else {
		if content.Len() == 0 && s.text.Len() > 0 {
			content.WriteString(s.text.String())
		}
		if refusal.Len() == 0 {
			refusal.WriteString(s.refusal.String())
		}
		if reasoning.Len() == 0 && s.reasoning.Len() > 0 {
			reasoning.WriteString(s.reasoning.String())
		}
		if len(toolCalls) == 0 && len(s.tools) > 0 {
			for _, t := range s.tools {
				if t.callID == "" || t.name == "" {
					return nil, errToolIncomplete
				}
				toolCalls = append(toolCalls, chatToolCall{
					ID:   t.callID,
					Type: "function",
					Function: chatFunction{
						Name:      t.name,
						Arguments: t.args.String(),
					},
				})
			}
		}
	}

	var contentPtr *string
	if content.Len() > 0 || len(toolCalls) == 0 {
		v := content.String()
		contentPtr = &v
	}
	msg := chatMessage{
		Role:             "assistant",
		Content:          contentPtr,
		ReasoningContent: reasoning.String(),
		ToolCalls:        toolCalls,
	}
	if refusal.Len() > 0 {
		v := refusal.String()
		msg.Refusal = &v
	}
	finish := "stop"
	if len(toolCalls) > 0 {
		finish = "tool_calls"
	}
	if resp != nil {
		if resp.Status == "incomplete" {
			finish = mapIncompleteReason(resp.IncompleteDetails)
		}
	} else if s.status == "incomplete" {
		finish = mapIncompleteReason(s.incompleteDetails)
	}
	var usage *chatUsage
	if resp != nil && resp.Usage != nil {
		usage = convertUsage(resp.Usage)
	} else if s.usage != nil {
		usage = convertUsage(s.usage)
	}
	comp := chatCompletion{
		Tier:    s.a.tier,
		ID:      id,
		Object:  "chat.completion",
		Created: created,
		Model:   model,
		Choices: []chatChoiceFull{{
			Index:        0,
			Message:      msg,
			FinishReason: finish,
		}},
		Usage: usage,
	}
	return json.Marshal(comp)
}

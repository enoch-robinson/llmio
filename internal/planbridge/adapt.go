package planbridge

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"hash/maphash"
	"io"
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
	maxStreamParts      = 4096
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
	if chat && stream {
		a.created = time.Now().Unix()
		a.itemsByID = make(map[string]*streamItem)
		a.itemsByIndex = make(map[int]*streamItem)
		a.sent = make(map[streamPart]*sentPart)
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
	if e == nil || e.Message == "" {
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
	return &checkedBody{Reader: bytes.NewReader(data), Closer: body}, nil
}

type checkedBody struct {
	*bytes.Reader
	io.Closer
}

type adapter struct {
	legacy       bool // Adapt preserves the older framing and usage contract.
	includeUsage bool
	observer     ResponseObserver
	tier         string

	src    io.ReadCloser
	chat   bool
	stream bool

	lp     lineParser
	parser sseParser
	buf    []byte

	pending    []byte
	pendingOff int
	end        error
	total      int64

	closed    atomic.Bool
	closeOnce sync.Once
	closeErr  error

	ptTerminal bool
	ptTail     []byte
	ptMode     uint8
	ptRaw      []byte
	conversion
}

func (a *adapter) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	for a.pendingOff == len(a.pending) {
		if a.closed.Load() {
			return 0, io.EOF
		}
		if a.end != nil {
			return 0, a.end
		}
		a.pending = a.pending[:0]
		a.pendingOff = 0
		n, err := a.src.Read(a.buf)
		if !a.stream {
			a.total += int64(n)
			if a.total > int64(maxAggregateBytes) {
				a.fail(errMsgTooLarge, "")
				continue
			}
		}
		parseErr := a.lp.feed(a.buf[:n], a.handleLine)
		if parseErr == nil && errors.Is(err, io.EOF) && !a.closed.Load() {
			parseErr = a.lp.flush(a.handleLine)
		}
		switch {
		case parseErr == errStop, a.closed.Load():
		case parseErr != nil:
			a.fail(adaptErrorMessage(parseErr), "")
		case errors.Is(err, io.EOF):
			a.fail(errMsgEOF, "")
		case err != nil:
			a.fail(errMsgRead, "")
		}
	}
	n := copy(p, a.pending[a.pendingOff:])
	a.pendingOff += n
	return n, nil
}

func (a *adapter) handleLine(line, raw []byte) error {
	if a.stream && !a.chat {
		return a.handlePassthroughRawLine(line, raw)
	}
	ev, err := a.parser.feedLine(line)
	if err != nil || ev == nil || len(ev.data) == 0 {
		return err
	}
	if err := a.handleEvent(ev.name, ev.data); err != nil {
		return err
	}
	if a.end != nil {
		return errStop
	}
	return nil
}

func (a *adapter) fail(message, code string) {
	a.end = io.EOF
	switch {
	case !a.stream:
		a.end = &AggregateError{Message: message, Code: publicErrorCode(code), Usage: aggregateUsageFrom(a.usage)}
	case a.chat:
		a.emitUsage()
		a.pending = appendSSE(a.pending, "", errorJSONBytes(message, publicErrorCode(code)))
	default:
		a.flushPassthroughRaw()
		if !a.ptTerminal {
			a.ensurePassthroughBoundary()
			data, _ := json.Marshal(responsesErrorEvent{Type: "error", Code: "upstream_error", Message: message})
			a.pending = appendSSE(a.pending, "error", data)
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

// Line and SSE parsing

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
	return onLine(bytes.TrimSuffix(line, []byte("\r")), raw)
}

func (lp *lineParser) feed(data []byte, onLine func(line, raw []byte) error) error {
	if lp.normalize {
		data = lp.normalizeEndings(data)
	}
	for len(data) > 0 {
		segment, rest, complete := bytes.Cut(data, []byte("\n"))
		if len(lp.line)+len(segment) > lp.maxLine {
			return errLineTooLong
		}
		if !complete {
			lp.line = append(lp.line, segment...)
			return nil
		}
		raw := data[:len(segment)+1]
		if len(lp.line) != 0 {
			raw = append(lp.line, raw...)
			lp.line = raw[:0]
		}
		if err := lp.emit(raw, onLine); err != nil {
			return err
		}
		data = rest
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

type sseEvent struct {
	name string
	data []byte
}

type sseParser struct {
	maxEvent  int
	eventName string
	data      []byte
	hasData   bool
}

func (p *sseParser) feedLine(line []byte) (*sseEvent, error) {
	if len(line) == 0 {
		if !p.hasData && p.eventName == "" {
			return nil, nil
		}
		ev := &sseEvent{name: p.eventName, data: p.data}
		p.eventName = ""
		p.hasData = false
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
			if len(p.data)+1 > p.maxEvent {
				return nil, errEventTooLarge
			}
			p.data = append(p.data, '\n')
		}
		if len(p.data)+len(value) > p.maxEvent {
			return nil, errEventTooLarge
		}
		p.data = append(p.data, value...)
		p.hasData = true
	}
	return nil, nil
}

func splitSSEField(line []byte) (string, []byte) {
	field, value, _ := bytes.Cut(line, []byte(":"))
	return string(field), bytes.TrimPrefix(value, []byte(" "))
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
	case errors.Is(err, errToolIncomplete):
		return errMsgToolIncomplete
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

type terminalKind uint8

const (
	notTerminal terminalKind = iota
	invalidTerminal
	terminalCompleted
	terminalIncomplete
	terminalFailed
)

type terminalEvent struct {
	kind  terminalKind
	name  string
	code  string
	usage *responseUsage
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
	validEnvelope := decodeErr == nil && (ev.Type == "" || ev.Type == name)
	hasCounters := hasUsageCounters(usage)
	outputArray := bytes.HasPrefix(r.Output, []byte("["))
	hasResult := r.Status == "completed" || r.Status == "incomplete" ||
		r.Status == "" && (outputArray || hasCounters || r.Details.Reason != "")
	if !failed && (!validEnvelope || !hasResult) {
		return terminalEvent{kind: invalidTerminal}
	}
	fail, incomplete := a.observer.OnFailure, a.observer.OnIncomplete
	a.observer.OnFailure, a.observer.OnIncomplete = nil, nil
	rawTier := r.Tier
	if !rawPresent(rawTier) {
		rawTier = ev.Tier
	}
	value, _ := rawString(rawTier)
	a.tier = normalizeTier(value)
	if !validEnvelope || rawPresent(r.Output) && !outputArray {
		// Responses passthrough does not decode output items. A malformed
		// envelope is not evidence of recovery, even with status=completed.
		a.observer.OnCompleted = nil
		a.tier = ""
	}
	// Meter before downstream aggregation loses event-level fields or hides
	// missing counters. Chat streams meter their final usage in emitUsage.
	event := terminalEvent{kind: terminalCompleted}
	meter := (!a.chat || !a.stream) && a.observer.OnUsage != nil
	if hasCounters && (failed || meter) {
		var u responseUsage
		if json.Unmarshal(usage, &u) == nil {
			event.usage = &u
			if meter {
				a.observer.OnUsage(*aggregateUsageFrom(&u))
			}
		}
	}
	if meter {
		a.observer.OnUsage = nil
	}
	switch {
	case failed:
		a.observer.OnCompleted = nil
		event.kind = terminalFailed
		event.name = "response.failed"
		if name == "error" {
			event.name = name
		}
		nested := cmp.Or(r.Error, &descriptor{})
		top := cmp.Or(ev.Error, &descriptor{})
		event.code = cmp.Or(nested.Code, top.Code, ev.Code, nested.Type, top.Type)
		if fail != nil {
			fail(event.code, cmp.Or(nested.Param, top.Param, ev.Param))
		}
		a.reportTerminal()
	case name == "response.incomplete" || r.Status == "incomplete":
		event.kind = terminalIncomplete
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
	var eb apiError
	if json.Unmarshal(raw, &eb) != nil {
		eb = apiError{}
	}
	if eb.Type == "error" {
		eb.Type = ""
	}
	if fallbackType == "error" {
		fallbackType = ""
	}
	return cmp.Or(eb.Code, eb.Type, fallbackCode, fallbackType)
}

// Passthrough Responses stream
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
	if len(data) >= 3 {
		a.ptTail = append(a.ptTail[:0], data[len(data)-3:]...)
	} else {
		a.ptTail = append(a.ptTail, data...)
		a.ptTail = a.ptTail[max(0, len(a.ptTail)-3):]
	}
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
	if isCodexRateLimitsEvent(ev) {
		return true
	}
	event := a.observeTerminal(ev.name, ev.data)
	switch event.kind {
	case notTerminal:
		return false
	case invalidTerminal:
		return true
	case terminalCompleted, terminalIncomplete:
		a.ptTerminal = true
		a.reportTerminal()
		return false
	}
	a.ptTerminal = true
	// Rebuild failure events from allowed fields. Never copy upstream
	// error messages, parameters or partial response objects downstream.
	name, usage := event.name, event.usage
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

func (a *adapter) handlePassthroughRawLine(line, raw []byte) error {
	field, value := splitSSEField(line)
	sentinel := !a.ptTerminal && field == "data" && bytes.Equal(bytes.TrimSpace(value), []byte("[DONE]"))
	switch a.ptMode {
	case ptStream:
		if !sentinel {
			a.appendPassRaw(raw)
		}
	case ptBuffer:
		if sentinel || field == "event" && string(value) == "codex.rate_limits" {
			a.ptMode = ptDrop
			a.ptRaw = a.ptRaw[:0]
			break
		}
		if len(a.ptRaw)+len(raw) > maxPassthroughEventBytes() {
			a.ptRaw = a.ptRaw[:0]
			return errEventTooLarge
		}
		a.ptRaw = append(a.ptRaw, raw...)
		if a.legacy && field == "event" && len(value) > 0 && string(value) != "message" && !terminalName(string(value)) {
			a.ptMode = ptStream
			a.appendPassRaw(a.ptRaw)
			a.ptRaw = a.ptRaw[:0]
		}
	}
	ev, err := a.parser.feedLine(line)
	if err != nil {
		a.ptRaw = a.ptRaw[:0]
		return err
	}
	if len(line) != 0 {
		return nil
	}
	buffered := a.ptMode == ptBuffer
	a.ptMode = ptBuffer
	drop := ev != nil && a.observePassthroughEvent(ev)
	if buffered && !drop {
		a.appendPassRaw(a.ptRaw)
	}
	a.ptRaw = a.ptRaw[:0]
	if buffered && a.ptTerminal && !a.legacy {
		a.end = io.EOF
		return errStop
	}
	return nil
}

// Never flush unclassified JSON metadata on EOF.
func (a *adapter) flushPassthroughRaw() {
	if a.legacy && a.ptMode == ptBuffer && !terminalName(a.parser.eventName) &&
		!isCodexRateLimitsEvent(&sseEvent{name: a.parser.eventName, data: a.parser.data}) {
		a.appendPassRaw(a.ptRaw)
	}
	a.ptRaw = a.ptRaw[:0]
}

func hasSSEEventBoundary(tail []byte) bool {
	return bytes.HasSuffix(tail, []byte("\n\n")) || bytes.HasSuffix(tail, []byte("\n\r\n"))
}

func (a *adapter) ensurePassthroughBoundary() {
	if len(a.ptTail) == 0 {
		return
	}
	tail := a.ptTail
	if hasSSEEventBoundary(tail) {
		return
	}
	if tail[len(tail)-1] == '\n' {
		a.pending = append(a.pending, '\n')
		return
	}
	a.pending = append(a.pending, '\n', '\n')
}

// Chat Completions stream conversion

type responseObject struct {
	ID                string             `json:"id"`
	Object            string             `json:"object"`
	CreatedAt         int64              `json:"created_at"`
	Status            string             `json:"status"`
	Model             string             `json:"model"`
	Output            []responseItem     `json:"output"`
	Usage             *responseUsage     `json:"usage"`
	IncompleteDetails *incompleteDetails `json:"incomplete_details"`
	Error             *apiError          `json:"error"`
}

type incompleteDetails struct {
	Reason string `json:"reason"`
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

func (env *eventEnvelope) outputItem() (*responseItem, error) {
	if !rawPresent(env.Item) {
		return nil, nil
	}
	var item responseItem
	if err := json.Unmarshal(env.Item, &item); err != nil {
		return nil, errMalformed
	}
	return &item, nil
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
	CompletionTokensDetails *responseOutputTokenDetails `json:"completion_tokens_details,omitempty"`
}

type chatPromptTokensDetails struct {
	CachedTokens int64 `json:"cached_tokens"`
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
	totals := aggregateUsageFrom(u)
	if totals == nil {
		return nil
	}
	out := &chatUsage{
		PromptTokens:            totals.InputTokens,
		CompletionTokens:        totals.OutputTokens,
		TotalTokens:             totals.TotalTokens,
		CompletionTokensDetails: u.OutputTokensDetails,
	}
	if !totals.CacheUnreported {
		out.PromptTokensDetails = &chatPromptTokensDetails{CachedTokens: totals.CachedTokens}
	}
	return out
}

type toolCall struct {
	index    int
	id       string
	callID   string
	name     string
	started  bool
	argsSeen bool
	args     strings.Builder
}

type outputPart struct {
	seen  bool
	value strings.Builder
}

type streamItem struct {
	id        string
	reasoning bool
	indexed   bool
}

type streamPart struct {
	item    *streamItem
	channel *outputPart
	index   int
}

type sentPart struct {
	prefix maphash.Hash
	bytes  int
	done   bool
}

type conversion struct {
	id                       string
	model                    string
	created                  int64
	usage                    *responseUsage
	started                  bool
	text, refusal, reasoning outputPart
	itemsByID                map[string]*streamItem
	itemsByIndex             map[int]*streamItem
	unindexed                []*streamItem
	currentItem              *streamItem
	sent                     map[streamPart]*sentPart
	tools                    []*toolCall
	byID                     map[string]*toolCall
	byOut                    map[int]*toolCall
	bufferedArgs             int
}

func (a *adapter) start() {
	if a.stream && !a.started {
		a.started = true
		a.emitChunk(chatDelta{Role: "assistant"}, nil, nil)
	}
}

func (a *adapter) emitChunk(delta chatDelta, finish *string, usage *chatUsage) {
	chunk := chatChunk{
		ID:      cmp.Or(a.id, "chatcmpl-planbridge"),
		Object:  "chat.completion.chunk",
		Created: a.created,
		Model:   a.model,
		Choices: []chatChoice{{Index: 0, Delta: delta, FinishReason: finish}},
		Usage:   usage,
	}
	if finish != nil {
		chunk.Tier = a.tier
	}
	if usage != nil && !a.legacy {
		chunk.Choices = []chatChoice{}
	}
	b, _ := json.Marshal(chunk)
	a.pending = appendSSE(a.pending, "", b)
}

func (a *adapter) emitUsage() {
	u := convertUsage(a.usage)
	if u == nil {
		return
	}
	if a.observer.OnUsage != nil && u.TotalTokens > 0 && u.PromptTokens >= 0 && u.CompletionTokens >= 0 {
		usage := AggregateUsage{
			InputTokens: u.PromptTokens, OutputTokens: u.CompletionTokens, TotalTokens: u.TotalTokens,
			CacheUnreported: u.PromptTokensDetails == nil,
		}
		if u.PromptTokensDetails != nil {
			usage.CachedTokens = max(0, u.PromptTokensDetails.CachedTokens)
		}
		a.observer.OnUsage(usage)
	}
	if a.legacy || a.includeUsage {
		a.emitChunk(chatDelta{}, nil, u)
	}
}

func (a *adapter) handleEvent(name string, data []byte) error {
	if string(data) == "[DONE]" {
		return errMalformed
	}
	var env eventEnvelope
	// Decode failure metadata even if a field used only by deltas is ill-typed.
	// An invalid non-terminal event must still fail normal protocol validation.
	err := json.Unmarshal(data, &env)
	if name == "" || name == "message" {
		name = env.Type
	}
	if !a.legacy && (terminalName(name) || terminalName(env.Type)) {
		event := a.observeTerminal(name, data)
		switch event.kind {
		case invalidTerminal:
			return nil
		case terminalFailed:
			a.usage = event.usage
			a.fail("upstream response failed", event.code)
			return nil
		}
	}
	if err != nil {
		return errMalformed
	}
	switch name {
	case "response.created", "response.completed", "response.incomplete", "response.failed", "error":
		return a.handleResponse(name, &env)
	case "response.output_text.delta":
		return a.eventPart(&env, &a.text, env.Delta, false)
	case "response.output_text.done":
		if a.stream {
			return a.eventPart(&env, &a.text, env.Text, true)
		}
	case "response.refusal.delta":
		return a.eventPart(&env, &a.refusal, env.Delta, false)
	case "response.refusal.done":
		return a.eventPart(&env, &a.refusal, env.Refusal, true)
	case "response.reasoning_summary_text.delta", "response.reasoning_text.delta":
		return a.eventPart(&env, &a.reasoning, env.Delta, false)
	case "response.output_item.added", "response.output_item.done":
		item, err := env.outputItem()
		if err != nil || item == nil {
			return err
		}
		if item.Type == "message" || item.Type == "reasoning" {
			item.ID = cmp.Or(item.ID, env.ItemID)
		}
		return a.applyItem(item, env.OutputIndex, name == "response.output_item.done")
	case "response.function_call_arguments.delta", "response.function_call_arguments.done":
		delta := name == "response.function_call_arguments.delta"
		item := responseItem{ID: env.ItemID, Name: env.Name, Arguments: env.Arguments}
		if delta {
			item.Arguments = env.Delta
		}
		if a.stream {
			item.CallID = env.CallID
		}
		return a.updateTool(&item, env.OutputIndex, delta)
	}
	return nil
}

func (p *outputPart) fill(value string) {
	if !p.seen && value != "" {
		p.seen = true
		p.value.WriteString(value)
	}
}

func (a *adapter) matchesSnapshot(item *streamItem, snapshot *responseItem) bool {
	if snapshot == nil || len(snapshot.Content) == 0 {
		return true
	}
	part := snapshot.Content[0]
	channel, value := &a.text, part.Text
	if part.Type == "refusal" {
		channel, value = &a.refusal, part.Refusal
	}
	p := cmp.Or(a.sent[streamPart{item, channel, 0}], a.sent[streamPart{item, channel, -1}])
	return p != nil && p.matches(value)
}

func (a *adapter) resolveItem(id string, index *int, reasoning bool, snapshot *responseItem) (*streamItem, error) {
	if len(id) > 1024 {
		return nil, errEventTooLarge
	}
	matches := func(item *streamItem) bool {
		if item == nil || item.reasoning != reasoning || id != "" && item.id != "" && item.id != id {
			return false
		}
		return item.indexed || a.matchesSnapshot(item, snapshot)
	}
	item := a.itemsByID[id]
	if item == nil && index == nil && matches(a.currentItem) {
		item = a.currentItem
	}
	if item == nil && index != nil && matches(a.itemsByIndex[*index]) {
		item = a.itemsByIndex[*index]
	}
	if item == nil && (index != nil || id == "" && snapshot != nil && len(snapshot.Content) > 0) {
		for _, candidate := range a.unindexed {
			if !candidate.indexed && matches(candidate) {
				item = candidate
				break
			}
		}
	}
	if item == nil {
		item = &streamItem{reasoning: reasoning}
		if index == nil {
			a.unindexed = append(a.unindexed, item)
		}
	}
	if id != "" {
		item.id = id
		a.itemsByID[id] = item
	}
	if index != nil {
		item.indexed = true
		a.itemsByIndex[*index] = item
	}
	if len(a.itemsByID) > maxStreamParts || len(a.itemsByIndex) > maxStreamParts || len(a.unindexed) > maxStreamParts {
		return nil, errEventTooLarge
	}
	a.currentItem = item
	return item, nil
}

func (a *adapter) eventPart(env *eventEnvelope, part *outputPart, value string, done bool) error {
	if !a.stream {
		if done {
			part.fill(value)
		} else if value != "" || part != &a.refusal {
			part.seen = true
			part.value.WriteString(value)
		}
		return nil
	}
	item, err := a.resolveItem(env.ItemID, env.OutputIndex, part == &a.reasoning, nil)
	if err != nil {
		return err
	}
	index := 0
	if part != &a.reasoning {
		index = -1
		if env.ContentIndex != nil {
			index = *env.ContentIndex
		} else if a.sent[streamPart{item, part, 0}] != nil {
			index = 0
		}
	}
	return a.streamValue(streamPart{item, part, index}, value, done)
}

func (p *sentPart) matches(value string) bool {
	return len(value) >= p.bytes && maphash.String(p.prefix.Seed(), value[:p.bytes]) == p.prefix.Sum64()
}

func (a *adapter) streamValue(key streamPart, value string, done bool) error {
	if value == "" {
		return nil
	}
	p := a.sent[key]
	if p == nil && key.index >= 0 {
		unnumbered := streamPart{key.item, key.channel, -1}
		if p = a.sent[unnumbered]; p != nil {
			delete(a.sent, unnumbered)
			a.sent[key] = p
		}
	}
	if p == nil {
		if len(a.sent) >= maxStreamParts {
			return errEventTooLarge
		}
		p = &sentPart{}
		a.sent[key] = p
	}
	if done {
		p.done = true
		if p.bytes >= len(value) || !p.matches(value) {
			return nil
		}
		value = value[p.bytes:]
	} else if p.done {
		return nil
	}
	p.prefix.WriteString(value)
	p.bytes += len(value)
	a.start()
	var delta chatDelta
	switch key.channel {
	case &a.text:
		delta.Content = value
	case &a.refusal:
		delta.Refusal = value
	case &a.reasoning:
		delta.ReasoningContent = value
	}
	a.emitChunk(delta, nil, nil)
	return nil
}

func (a *adapter) applyItem(item *responseItem, index *int, done bool) error {
	switch item.Type {
	case "function_call":
		return a.updateTool(item, index, false)
	case "message", "reasoning":
	default:
		return nil
	}
	if !a.stream {
		if done && item.Type == "message" {
			text, refusal := messageText(item)
			a.text.fill(text)
			a.refusal.fill(refusal)
		} else if done {
			a.reasoning.fill(reasoningText(item))
		}
		return nil
	}
	key, err := a.resolveItem(item.ID, index, item.Type == "reasoning", item)
	if err != nil || !done {
		return err
	}
	a.currentItem = nil
	if item.Type == "reasoning" {
		return a.streamValue(streamPart{key, &a.reasoning, 0}, reasoningText(item), true)
	}
	for i, part := range item.Content {
		switch part.Type {
		case "output_text", "text":
			err = a.streamValue(streamPart{key, &a.text, i}, part.Text, true)
		case "refusal":
			err = a.streamValue(streamPart{key, &a.refusal, i}, part.Refusal, true)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func (a *adapter) resolveTool(item *responseItem, index *int) *toolCall {
	t := a.byID[item.ID]
	if t == nil && index != nil {
		t = a.byOut[*index]
	}
	if t == nil {
		if a.byID == nil {
			a.byID = make(map[string]*toolCall)
			a.byOut = make(map[int]*toolCall)
		}
		t = &toolCall{index: len(a.tools)}
		a.tools = append(a.tools, t)
	}
	if index != nil {
		a.byOut[*index] = t
	}
	if item.ID != "" {
		t.id = cmp.Or(t.id, item.ID)
		a.byID[item.ID] = t
	}
	if t.id != "" && (item.ID != "" || !a.stream) {
		a.byID[t.id] = t
	}
	t.name = cmp.Or(t.name, item.Name)
	if !a.stream {
		t.callID = cmp.Or(item.CallID, t.callID)
	} else if item.CallID != "" {
		t.callID = cmp.Or(t.callID, item.CallID)
		a.byID[item.CallID] = t
		a.byID[t.callID] = t
	}
	return t
}

func (a *adapter) updateTool(item *responseItem, index *int, delta bool) error {
	t := a.resolveTool(item, index)
	if a.stream && !t.started && t.callID != "" && t.name != "" {
		t.started = true
		a.start()
		a.emitTool(chatToolCallDelta{
			Index:    t.index,
			ID:       t.callID,
			Type:     "function",
			Function: chatFunctionDelta{Name: t.name},
		})
		if t.args.Len() > 0 {
			a.emitArgs(t, t.args.String())
			a.bufferedArgs -= t.args.Len()
			t.args.Reset()
		}
	}
	args := item.Arguments
	if args == "" || !delta && t.argsSeen {
		return nil
	}
	t.argsSeen = true
	if t.started {
		a.emitArgs(t, args)
		return nil
	}
	if a.stream {
		a.bufferedArgs += len(args)
		if a.bufferedArgs > maxBufferedToolArgs {
			return errEventTooLarge
		}
	}
	t.args.WriteString(args)
	return nil
}

func (a *adapter) emitArgs(t *toolCall, args string) {
	a.emitTool(chatToolCallDelta{Index: t.index, Function: chatFunctionDelta{Arguments: args}})
}

func (a *adapter) emitTool(call chatToolCallDelta) {
	a.emitChunk(chatDelta{ToolCalls: []chatToolCallDelta{call}}, nil, nil)
}

func (a *adapter) handleResponse(name string, env *eventEnvelope) error {
	failed := name == "response.failed" || name == "error"
	var resp responseObject
	hasResponse := rawPresent(env.Response)
	if hasResponse {
		if err := json.Unmarshal(env.Response, &resp); err != nil {
			if !failed {
				return errMalformed
			}
			resp = responseObject{}
		}
		a.id = cmp.Or(resp.ID, a.id)
		a.model = cmp.Or(resp.Model, a.model)
		if resp.CreatedAt > 0 {
			a.created = resp.CreatedAt
		}
	}
	if name == "response.created" {
		a.start()
		return nil
	}
	a.usage = eventUsage(env, &resp)
	if failed || resp.Status == "failed" {
		message, code := "upstream response failed", ""
		if resp.Error != nil {
			code = resp.Error.Code
		}
		if failed && code == "" {
			code = extractErrorCode(env.Error, env.Code, env.Type)
		}
		if a.stream && name == "error" {
			message = "upstream error"
		}
		a.fail(message, code)
		return nil
	}
	if !a.chat && hasResponse {
		a.pending = env.Response
	} else if err := a.finishConversion(name, &resp, hasResponse); err != nil {
		return err
	}
	if !a.stream {
		a.reportTerminal()
	}
	a.end = io.EOF
	return nil
}

func (a *adapter) finishConversion(name string, resp *responseObject, hasResponse bool) error {
	if err := a.mergeOutput(resp.Output); err != nil {
		return err
	}
	for _, t := range a.tools {
		if t.callID == "" || t.name == "" {
			return errToolIncomplete
		}
	}
	if a.created == 0 {
		a.created = time.Now().Unix()
	}
	incomplete := resp.Status == "incomplete" || name == "response.incomplete" && (a.stream || !hasResponse)
	var err error
	if !a.chat {
		a.pending, err = a.buildResponsesFallback(incomplete)
		return err
	}
	reason := "stop"
	if incomplete {
		reason = mapIncompleteReason(resp.IncompleteDetails)
	} else if len(a.tools) > 0 && (!a.stream || hasResponse) {
		reason = "tool_calls"
	}
	if a.stream {
		a.finishStream(reason)
	} else {
		a.pending, err = a.buildChatCompletion(reason)
	}
	return err
}

func (a *adapter) finishStream(reason string) {
	a.reportTerminal()
	a.start()
	if a.legacy {
		a.emitChunk(chatDelta{}, &reason, convertUsage(a.usage))
	} else {
		a.emitChunk(chatDelta{}, &reason, nil)
		a.emitUsage()
	}
	a.pending = append(a.pending, "data: [DONE]\n\n"...)
}

func (a *adapter) mergeOutput(items []responseItem) error {
	if a.stream {
		for i := range items {
			if err := a.applyItem(&items[i], &i, true); err != nil {
				return err
			}
		}
		return nil
	}
	var text, refusal, reasoning strings.Builder
	var tools []*toolCall
	for i := range items {
		item := &items[i]
		switch item.Type {
		case "message":
			content, ref := messageText(item)
			text.WriteString(content)
			refusal.WriteString(ref)
		case "reasoning":
			reasoning.WriteString(reasoningText(item))
		case "function_call":
			t := &toolCall{callID: item.CallID, name: item.Name}
			t.args.WriteString(item.Arguments)
			tools = append(tools, t)
		}
	}
	a.text.replace(text.String())
	a.refusal.replace(refusal.String())
	a.reasoning.replace(reasoning.String())
	if len(tools) > 0 {
		a.tools = tools
	}
	return nil
}

func (p *outputPart) replace(final string) {
	if final != "" {
		p.value.Reset()
		p.value.WriteString(final)
	}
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

func (a *adapter) buildResponsesFallback(incomplete bool) ([]byte, error) {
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

func (a *adapter) buildChatCompletion(finish string) ([]byte, error) {
	var toolCalls []chatToolCall
	for _, t := range a.tools {
		toolCalls = append(toolCalls, chatToolCall{
			ID:   t.callID,
			Type: "function",
			Function: chatFunction{
				Name:      t.name,
				Arguments: t.args.String(),
			},
		})
	}
	msg := chatMessage{Role: "assistant", ReasoningContent: a.reasoning.value.String(), ToolCalls: toolCalls}
	if a.text.value.Len() > 0 || len(toolCalls) == 0 {
		msg.Content = new(a.text.value.String())
	}
	if a.refusal.value.Len() > 0 {
		msg.Refusal = new(a.refusal.value.String())
	}
	comp := chatCompletion{
		Tier:    a.tier,
		ID:      cmp.Or(a.id, "chatcmpl-planbridge"),
		Object:  "chat.completion",
		Created: a.created,
		Model:   a.model,
		Choices: []chatChoiceFull{{
			Index:        0,
			Message:      msg,
			FinishReason: finish,
		}},
		Usage: convertUsage(a.usage),
	}
	return json.Marshal(comp)
}

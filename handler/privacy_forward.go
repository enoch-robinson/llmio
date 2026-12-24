package handler

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"strconv"
	"time"

	"github.com/atopos31/llmio/consts"
	"github.com/atopos31/llmio/models"
	"github.com/atopos31/llmio/privacy"
	"github.com/atopos31/llmio/providers"
	"github.com/atopos31/llmio/service"
	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
)

func privacyError(c *gin.Context, err error, issues ...privacy.InspectionIssue) {
	var failure *privacy.Failure
	if !errors.As(err, &failure) {
		failure = privacy.Unavailable
	}
	var input *service.DecisionInputError
	if errors.As(err, &input) {
		failure = &privacy.Failure{Status: input.Status, Code: "upstream_rejected_input"}
	}
	c.Header("Cache-Control", "no-store")
	detail := gin.H{"type": failure.Code, "message": failure.Code, "trace_id": c.Writer.Header().Get("X-LLMIO-Trace")}
	switch failure {
	case privacy.Blocked:
		detail["hint"] = "Remove sensitive content or ask your administrator to review the trace ID."
	case privacy.Limit:
		detail["hint"] = "Reduce the request size or split it into smaller requests."
	case privacy.Opaque:
		for _, issue := range issues {
			if issue.Decision == "reject" {
				detail["reason"], detail["hint"] = rejectionGuidance(issue.Reason)
				break
			}
		}
	}
	c.JSON(failure.Status, gin.H{"error": detail})
}

// Never forward issue fields or unrecognized detector codes to callers.
func rejectionGuidance(reason string) (string, string) {
	switch reason {
	case "image", "image_decode":
		return reason, "Replace the image with a text description or ask your administrator to review the trace ID."
	case "attachment", "encrypted", "unknown_data":
		return reason, "Remove the unsupported content or provide a non-sensitive text summary."
	case "reference":
		return reason, "Replace the external reference with the necessary non-sensitive text."
	case "arguments":
		return reason, "Send tool arguments as valid JSON."
	case "immutable":
		return reason, "Remove sensitive content from identifiers and other fixed fields."
	default:
		return "unsupported", "Ask your administrator to review the trace ID."
	}
}

type inspection struct {
	lease                    *privacyLease
	plan                     *privacy.Plan
	protocol, model, outcome string
	duration                 time.Duration
}

func beginInspection(c *gin.Context, protocol string, p *privacy.Plan) *inspection {
	if p == nil {
		return nil
	}
	p.Trace = service.NewLogTrace()
	c.Header("X-LLMIO-Trace", p.Trace)
	return &inspection{plan: p, protocol: protocol, outcome: "failed"}
}
func (a *inspection) finish() {
	a.lease.release()
	service.RecordPrivacy(a.plan, a.model, a.protocol, a.outcome, a.duration+a.plan.RouteDuration)
}
func (a *inspection) fail(c *gin.Context, err error) {
	var f *privacy.Failure
	var issues []privacy.InspectionIssue
	if a != nil && errors.As(err, &f) {
		a.outcome = f.Code
		issues = a.plan.Issues
	}
	privacyError(c, err, issues...)
}
func (a *inspection) inspect(ctx context.Context, b *service.Before) error {
	start := time.Now()
	defer func() { a.duration = time.Since(start) }()
	return b.Protect(ctx, a.plan)
}

// The client and the accounting path deliberately receive different views.
// Raw response bytes never pass through an encoder that has restored values.
func (a *inspection) forward(c *gin.Context, b *service.Before, res *http.Response, proc service.Processer, notes *service.BridgeNotes, start time.Time, id uint) {
	ctx := c.Request.Context()
	p := a.plan
	stream := b.Stream || isSSE(res.Header)
	safe, logIO := b.ForLog(ctx)
	b.Release()
	res.Header = service.PrivateResponseHeaders(res.Header)
	if !stream {
		r := &protectedReader{Reader: res.Body, lease: a.lease, remaining: 16 << 10}
		raw, err := io.ReadAll(io.LimitReader(r, 32<<20+1))
		if errors.Is(err, privacy.Unavailable) {
			service.FailProtected(id)
			a.fail(c, err)
			return
		}
		if err != nil || len(raw) > 32<<20 || !gjson.ValidBytes(raw) || gjson.GetBytes(raw, "error").Type != gjson.Null || gjson.GetBytes(raw, "status").Str == "failed" {
			service.FailProtected(id)
			a.fail(c, privacy.BadResponse)
			return
		}
		out, err := p.Restore(raw)
		if err != nil {
			service.FailProtected(id)
			a.fail(c, privacy.BadResponse)
			return
		}
		var projection []byte
		if logIO {
			projection, err = p.Projection(ctx, raw)
			if err != nil {
				logIO = false
				safe.ClearRaw()
			}
		}
		a.lease.users.Add(1)
		go recordProtected(a.lease, start, io.NopCloser(bytes.NewReader(raw)), proc, id, safe, logIO, notes, projection)
		writeHeader(c, false, res.Header)
		if _, err = c.Writer.Write(out); err == nil {
			a.outcome = "ok"
		}
		return
	}
	safe.Stream = true
	if !a.lease.grow(1 << 20) {
		service.FailProtected(id)
		a.fail(c, privacy.Unavailable)
		return
	}
	pipe := service.NewProtectedLogPipe()
	a.lease.users.Add(1)
	go recordProtected(a.lease, start, pipe, proc, id, safe, logIO, notes, nil)
	c.Header("Content-Type", "text/event-stream")
	c.Header("X-Accel-Buffering", "no")
	c.Header("Cache-Control", "no-store")
	restore := p.Stream(c.Writer)
	err := forwardChunks(c.Writer, res.Body, pipe, true, true, restore)
	if err != nil {
		pipe.CloseWithError(privacy.BadResponse)
		a.outcome = "stream_failed"
		if !c.Writer.Written() {
			c.Header("Content-Type", "application/json")
			privacyError(c, privacy.BadResponse)
		} else {
			abortRelay(c)
		}
		return
	}
	pipe.CloseWithError(nil)
	a.outcome = "ok"
}
func recordProtected(lease *privacyLease, start time.Time, body io.ReadCloser, proc service.Processer, id uint, b service.Before, logIO bool, notes *service.BridgeNotes, projection []byte) {
	defer lease.release()
	// For SSE, store the safe input only. Individual output fragments are not
	// safe to archive in isolation: one sensitive value may span many events.
	process := func(ctx context.Context, r io.Reader, stream bool, at time.Time, _ bool) (*models.ChatLog, *models.OutputUnion, error) {
		var sse *protectedSSEStream
		if stream {
			sse = newProtectedSSEStream(r)
			r = sse
		}
		info, _, err := proc(ctx, r, stream, at, false)
		if sse != nil && info != nil {
			info.Size = sse.size
			if !sse.first.IsZero() {
				first := sse.first.Sub(at)
				info.ChunkTime += info.FirstChunkTime - first
				info.FirstChunkTime = first
			}
		}
		if len(projection) > 0 {
			return info, &models.OutputUnion{OfString: string(projection)}, err
		}
		return info, nil, err
	}
	service.RecordLog(context.Background(), start, body, process, id, b, logIO, notes)
}

// Only the protected accounting path needs this adapter. Processers consume
// one JSON object per line; the upstream may split it across SSE data fields.
const maxProtectedSSEFrame = 1 << 20

type protectedSSEStream struct {
	scanner *bufio.Scanner
	event   []byte
	out     []byte
	pending []byte
	size    int
	first   time.Time
}

func newProtectedSSEStream(r io.Reader) *protectedSSEStream {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, service.InitScannerBufferSize), maxProtectedSSEFrame+1)
	// Keep the line ending to charge the same frame budget as privacy.Stream.
	// Resume at the previous boundary, even on byte-at-a-time reads.
	offset := 0
	scanner.Split(func(b []byte, eof bool) (int, []byte, error) {
		i := bytes.IndexAny(b[offset:], "\r\n")
		if i < 0 {
			if eof && len(b) > 0 {
				return 0, nil, privacy.BadResponse
			}
			offset = len(b)
			return 0, nil, nil
		}
		n := offset + i + 1
		if b[n-1] == '\r' {
			if n == len(b) && !eof {
				offset = n - 1
				return 0, nil, nil
			}
			if n < len(b) && b[n] == '\n' {
				n++
			}
		}
		offset = 0
		return n, b[:n], nil
	})
	return &protectedSSEStream{scanner: scanner}
}

func (s *protectedSSEStream) Read(p []byte) (int, error) {
	if len(s.pending) == 0 && len(p) > 0 {
		if err := s.next(); err != nil {
			return 0, err
		}
		s.pending = s.out
		if len(s.event) > 0 {
			s.event = append(s.event, s.out...)
			s.pending = s.event
		}
	}
	n := copy(p, s.pending)
	s.pending = s.pending[n:]
	return n, nil
}

func (s *protectedSSEStream) next() error {
	s.out = s.out[:0]
	s.event = s.event[:0]
	frame := 0
	for s.scanner.Scan() {
		raw := s.scanner.Bytes()
		frame += len(raw)
		if frame > maxProtectedSSEFrame {
			return privacy.Limit
		}
		line := bytes.TrimRight(raw, "\r\n")
		if len(line) == 0 {
			if len(s.out) > 0 {
				s.out = append(s.out, '\n')
				return nil
			}
			frame = 0
			s.event = s.event[:0]
			continue
		}
		if line[0] == ':' {
			continue
		}
		if s.first.IsZero() {
			s.first = time.Now()
		}
		s.size += len(line)
		if value, ok := bytes.CutPrefix(line, []byte("data:")); ok {
			// A physical newline in valid JSON is whitespace, never string data.
			if len(s.out) == 0 {
				s.out = append(s.out, "data:"...)
			}
			s.out = append(s.out, ' ')
			s.out = append(s.out, bytes.TrimPrefix(value, []byte(" "))...)
		} else if value, ok := bytes.CutPrefix(line, []byte("event:")); ok {
			s.event = append(s.event[:0], "event: "...)
			s.event = append(s.event, bytes.TrimPrefix(value, []byte(" "))...)
			s.event = append(s.event, '\n')
		}
	}
	if err := s.scanner.Err(); err != nil {
		if errors.Is(err, bufio.ErrTooLong) {
			return privacy.Limit
		}
		return err
	}
	if frame != 0 {
		return privacy.BadResponse
	}
	return io.EOF
}

func privateCountTokens(c *gin.Context, upstream providers.Anthropic, generation uint64) {
	snapshot := service.PrivacyEngine()
	ctx := c.Request.Context()
	if c.Request.ContentLength > maxChatBodyBytes {
		privacyError(c, privacy.Limit)
		return
	}
	if err := service.WaitForLogCapacity(ctx); err != nil {
		c.AbortWithStatus(http.StatusServiceUnavailable)
		return
	}
	body, err := readChatBody(http.MaxBytesReader(c.Writer, c.Request.Body, maxChatBodyBytes), c.Request.ContentLength)
	if err != nil {
		privacyError(c, privacy.Limit)
		return
	}
	model := gjson.GetBytes(body, "model").Str
	valid, err := validateAuthKey(ctx, model)
	if err != nil || !valid || model == "" {
		privacyError(c, &privacy.Failure{Status: 403, Code: "model_forbidden"})
		return
	}
	if !privacy.UnambiguousModel(body, model) {
		privacyError(c, privacy.Invalid)
		return
	}
	key, _ := ctx.Value(consts.ContextKeyAuthKeyID).(uint)
	a := beginInspection(c, "count_tokens", snapshot.Match(key, model))
	if a != nil {
		a.model = model
		defer a.finish()
	}
	if !service.ValidCountEndpoint(upstream.BaseURL) {
		a.fail(c, privacy.Unavailable)
		return
	}
	if a != nil {
		if err := a.reserve(len(body)); err != nil {
			a.fail(c, err)
			return
		}
		scoped, release, e := service.DispatchContext(ctx, a.plan)
		if e != nil {
			a.fail(c, e)
			return
		}
		defer release()
		ctx = scoped
		start := time.Now()
		p := a.plan
		body, err = p.Inspect(ctx, body)
		a.duration = time.Since(start)
		if err != nil {
			a.fail(c, err)
			return
		}
		p.DomainUsed = p.Domain(0, "count_tokens", upstream.BaseURL, "")
		if p.Route != "" || !p.Permits(p.DomainUsed, 0) || service.PrivacyEngine() != p.Engine {
			a.fail(c, privacy.Unavailable)
			return
		}
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	req, err := upstream.BuildCountTokensReq(ctx, service.SafeSource(c.Request.Header), bytes.NewReader(body))
	if err != nil {
		a.fail(c, privacy.Unavailable)
		return
	}
	if countGeneration.Load() != generation || snapshot != service.PrivacyEngine() || !snapshot.Active() {
		a.fail(c, privacy.Unavailable)
		return
	}
	if a != nil {
		// 计数响应只允许数字，不为它激活任何原值的还原权限。
		a.plan.Attempts++
	}
	res, err := providers.ProtectedClient("").Do(req)
	if err != nil {
		a.fail(c, privacy.Unavailable)
		return
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		a.fail(c, privacy.BadResponse)
		return
	}
	b, err := io.ReadAll(io.LimitReader(res.Body, 1<<20+1))
	if err != nil || len(b) > 1<<20 {
		a.fail(c, privacy.BadResponse)
		return
	}
	n, ok := countFromResponse(b)
	if !ok {
		a.fail(c, privacy.BadResponse)
		return
	}
	if a != nil {
		a.outcome = "ok"
	}
	c.JSON(200, gin.H{"input_tokens": n})
}

// 只接受一个顶层非负整数。检查解码后的键和原始数字，避免转义重名、
// 浮点截断或整数溢出把异常响应变成一次成功计数。
func countFromResponse(body []byte) (uint64, bool) {
	if !gjson.ValidBytes(body) {
		return 0, false
	}
	root := gjson.ParseBytes(body)
	if !root.IsObject() {
		return 0, false
	}
	var count uint64
	var found bool
	valid := true
	root.ForEach(func(k, v gjson.Result) bool {
		switch k.Str {
		case "input_tokens":
			if found || v.Type != gjson.Number {
				valid = false
				return false
			}
			var err error
			count, err = strconv.ParseUint(v.Raw, 10, 63)
			valid = err == nil
			found = true
		case "error":
			valid = v.Type == gjson.Null
		case "type":
			valid = v.Str != "error"
		case "status":
			valid = v.Str != "failed"
		}
		return valid
	})
	return count, valid && found
}

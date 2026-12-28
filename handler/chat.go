package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/atopos31/llmio/common"
	"github.com/atopos31/llmio/consts"
	"github.com/atopos31/llmio/internal/chatgpt"
	"github.com/atopos31/llmio/models"
	"github.com/atopos31/llmio/privacy"
	"github.com/atopos31/llmio/service"
	"github.com/gin-gonic/gin"
)

// 仅在上游静默时发 SSE 注释，避免代理因长时间没有输出而断流。
var streamHeartbeatIdle = 15 * time.Second

// streamHeartbeat 发给客户端的心跳帧。只发给客户端、不进日志管道——它不是上游说的话。
var streamHeartbeat = []byte(": keep-alive\n\n")

// pumpBuffer 上游读取领先转发侧的段数：转发侧写客户端期间上游还能再读一段，
// 不至于每段都串行等待。
const pumpBuffer = 2

// streamChunk 上游读到的一段字节；err 是这一段之后的结束/错误（与 io.Reader 约定一致）。
type streamChunk struct {
	buf []byte
	n   int
	err error
}

// SSE 事件以空行结束。Read 可能切在行中、两行之间，甚至 CRLF 中间。
// 只跟踪行状态，不缓存事件；末尾悬着 CR 时等下个字节再决定。
type sseBoundary struct {
	inLine, afterCR, inEvent bool
}

func (s *sseBoundary) observe(b []byte) {
	for _, ch := range b {
		if s.afterCR {
			s.afterCR = false
			if ch == '\n' {
				continue
			}
		}
		if ch == '\r' || ch == '\n' {
			s.inEvent = s.inLine
			s.inLine = false
			s.afterCR = ch == '\r'
		} else {
			s.inLine = true
		}
	}
}

func forwardChunks(w gin.ResponseWriter, body io.Reader, log *service.LogPipe, stream, flush bool, restore *privacy.Stream) error {
	ch := make(chan streamChunk, pumpBuffer)
	done := make(chan struct{})
	defer close(done)
	go pump(body, ch, done)

	var idle *time.Timer
	var idleC <-chan time.Time
	var boundary sseBoundary
	if stream {
		idle = time.NewTimer(streamHeartbeatIdle)
		defer idle.Stop()
		idleC = idle.C
	}
	write := func(b []byte) error {
		_, err := w.Write(b)
		if err == nil && flush {
			w.Flush()
		}
		return err
	}
	forward := func(data []byte) error {
		if restore != nil {
			_, err := restore.Write(data)
			if err == nil && w.Written() {
				w.Flush()
			}
			return err
		}
		if stream {
			boundary.observe(data)
		}
		return write(data)
	}

	for {
		select {
		case c := <-ch:
			var werr error
			if c.n > 0 {
				data := c.buf[:c.n]
				werr = forward(data)
				// 先发客户端；即使写失败，日志也只接收上游原始字节。
				_, _ = log.Write(data)
			}
			copyBufPool.Put(&c.buf)
			if werr != nil {
				return werr
			}
			if errors.Is(c.err, io.EOF) {
				if restore != nil {
					return restore.Finish()
				}
				return nil
			}
			if c.err != nil {
				return c.err
			}
			if idle != nil {
				idle.Reset(streamHeartbeatIdle)
			}
		case <-idleC:
			// 隐私恢复器按完整事件输出；直通路径必须等空行后才能注入。
			if boundary.inLine || boundary.inEvent || boundary.afterCR {
				continue // 下一次上游数据到达时重置计时器
			}
			if err := write(streamHeartbeat); err != nil {
				return err
			}
			idle.Reset(streamHeartbeatIdle)
		}
	}
}

// pump 读上游并把每段投进通道。转发侧退出后 done 关闭，pump 随之停止投递；
// 还阻塞在 Read 里的那一次由调用方随后 Close body 解除。
func pump(body io.Reader, ch chan<- streamChunk, done <-chan struct{}) {
	for {
		bufp := copyBufPool.Get().(*[]byte)
		n, err := body.Read(*bufp)
		if n == 0 && err == nil {
			copyBufPool.Put(bufp)
			continue
		}
		select {
		case ch <- streamChunk{buf: *bufp, n: n, err: err}:
		case <-done:
			copyBufPool.Put(bufp)
			return
		}
		if err != nil {
			return
		}
	}
}

// isSSE 上游是否在以 SSE 形态吐字节。
func isSSE(h http.Header) bool {
	return strings.Contains(strings.ToLower(h.Get("Content-Type")), "text/event-stream")
}

var copyBufPool = sync.Pool{
	New: func() any {
		buf := make([]byte, 32<<10)
		return &buf
	},
}

// copyStream 用池化缓冲把上游响应转发给客户端。
func copyStream(dst io.Writer, src io.Reader) (int64, error) {
	bufp := copyBufPool.Get().(*[]byte)
	defer copyBufPool.Put(bufp)
	return io.CopyBuffer(dst, src, *bufp)
}

func ChatCompletionsHandler(c *gin.Context) {
	chatHandler(c, service.BeforerOpenAI, service.ProcesserOpenAI, consts.StyleOpenAI)
}

func ResponsesHandler(c *gin.Context) {
	chatHandler(c, service.BeforerOpenAIRes, service.ProcesserOpenAiRes, consts.StyleOpenAIRes)
}

func DecisionsHandler(c *gin.Context) {
	chatHandler(c, service.BeforerOpenAIDecisions, service.ProcesserOpenAiRes, consts.StyleOpenAIDecisions)
}

func Messages(c *gin.Context) {
	chatHandler(c, service.BeforerAnthropic, service.ProcesserAnthropic, consts.StyleAnthropic)
}

// GeminiGenerateContentHandler 转发 Gemini 原生接口:
// POST /v1beta/models/{model}:generateContent
func GeminiGenerateContentHandler(c *gin.Context) {
	modelAction := strings.TrimPrefix(c.Param("modelAction"), "/")
	model, method, ok := strings.Cut(modelAction, ":")
	if !ok || model == "" || method == "" {
		common.BadRequest(c, "Invalid Gemini model action")
		return
	}
	stream := method == "streamGenerateContent"
	if !stream && method != "generateContent" {
		common.BadRequest(c, "Unsupported Gemini method")
		return
	}

	ctx := context.WithValue(c.Request.Context(), consts.ContextKeyGeminiStream, stream)
	c.Request = c.Request.WithContext(ctx)

	chatHandler(c, service.NewBeforerGemini(model, stream), service.ProcesserGemini, consts.StyleGemini)
}

// maxChatBodyBytes 是 var 而非 const：测试会调小以覆盖超限路径。
var maxChatBodyBytes = int64(32 << 20)

// 给 bytes.Buffer.ReadFrom 留出预读容量，避免探测 EOF 时把缓冲区扩一倍。
const chatBodyHeadroom = 1024

// 仅使用已通过长度上限检查的 hint 做预分配。
func readChatBody(r io.Reader, hint int64) ([]byte, error) {
	if hint <= 0 {
		return io.ReadAll(r)
	}
	buf := bytes.NewBuffer(make([]byte, 0, int(hint)+chatBodyHeadroom))
	_, err := io.Copy(buf, r)
	return buf.Bytes(), err
}

func bodyTooLarge(c *gin.Context, limit int64) {
	common.ErrorWithHttpStatus(c, http.StatusRequestEntityTooLarge, http.StatusRequestEntityTooLarge,
		fmt.Sprintf("request body too large (max %d bytes)", limit))
}

func readRelayRequest(c *gin.Context, privateCount bool) ([]byte, bool) {
	req := c.Request
	if req.ContentLength <= maxChatBodyBytes {
		if err := service.WaitForLogCapacity(req.Context()); err != nil {
			c.AbortWithStatus(http.StatusServiceUnavailable)
			return nil, false
		}
		limited := http.MaxBytesReader(c.Writer, req.Body, maxChatBodyBytes)
		if !privateCount {
			req.Body = limited
		}
		body, err := readChatBody(limited, req.ContentLength)
		if err == nil {
			if !privateCount {
				limited.Close()
			}
			return body, true
		}
		if _, oversized := errors.AsType[*http.MaxBytesError](err); !privateCount && !oversized {
			common.InternalServerError(c, err.Error())
			return nil, false
		}
	}
	if privateCount {
		privacyError(c, privacy.Limit)
	} else {
		bodyTooLarge(c, maxChatBodyBytes)
	}
	return nil, false
}

// 本地并发限制包装了 ErrLimited，必须先匹配，不能继承账号重试期限。
var subscriptionFailures = []struct {
	reason error
	status int
	kind   string
}{
	{chatgpt.ErrFastBusy, 429, "subscription_fast_busy"},
	{chatgpt.ErrFastUnsupported, 400, "subscription_fast_unsupported"},
	{chatgpt.ErrFastRestricted, 403, "subscription_fast_restricted"},
	{chatgpt.ErrFastTemporary, 503, "subscription_fast_unavailable"},
	{chatgpt.ErrFastExhausted, 429, "subscription_fast_exhausted"},
	{chatgpt.ErrBusy, 429, "subscription_busy"},
	{chatgpt.ErrExhausted, 429, "subscription_usage_limit_exceeded"},
	{chatgpt.ErrTemporary, 503, "subscription_temporarily_unavailable"},
	{chatgpt.ErrIdleTimeout, 504, "subscription_idle_timeout"},
	{chatgpt.ErrRestricted, 403, "subscription_restricted"},
	{chatgpt.ErrResponse, 502, "upstream_error"},
	{chatgpt.ErrForbidden, 403, "model_forbidden"},
	{chatgpt.ErrInvalid, 400, "invalid_request_error"},
	{chatgpt.ErrLimited, 429, "subscription_limited"},
	{chatgpt.ErrUnavailable, 503, "subscription_unavailable"},
}

func handleSubscriptionError(c *gin.Context, audit *inspection, err error) bool {
	for _, rule := range subscriptionFailures {
		if !errors.Is(err, rule.reason) {
			continue
		}
		reason, status, kind := rule.reason, rule.status, rule.kind
		if reason == chatgpt.ErrLimited || reason == chatgpt.ErrTemporary {
			if wait := time.Until(chatgpt.Default.Status().RetryAt); wait > 0 {
				c.Header("Retry-After", strconv.FormatInt(int64((wait+time.Second-1)/time.Second), 10))
			}
		}
		if audit != nil {
			switch reason {
			case chatgpt.ErrInvalid:
				kind = "invalid_request"
			case chatgpt.ErrResponse:
				kind = "upstream_response_failed"
			}
			audit.fail(c, &privacy.Failure{Status: status, Code: kind})
			return true
		}
		if reason == chatgpt.ErrInvalid {
			reason = err
		}
		body := gin.H{"error": gin.H{"type": kind, "message": reason.Error()}}
		if status != 400 && reason != chatgpt.ErrRestricted && reason != chatgpt.ErrResponse {
			body["code"], body["message"] = status, reason.Error()
		}
		c.JSON(status, body)
		return true
	}
	return false
}

func chatHandler(c *gin.Context, preProcessor service.Beforer, postProcessor service.Processer, style string) {
	reqBody, ok := readRelayRequest(c, false)
	if !ok {
		return
	}
	before, err := preProcessor(reqBody)
	if err != nil {
		if service.PrivacyEngine().Active() {
			privacyError(c, privacy.Invalid)
			return
		}
		if style == consts.StyleOpenAIDecisions {
			c.JSON(http.StatusBadRequest, gin.H{"error": gin.H{"message": err.Error(), "type": "invalid_request_error"}})
			return
		}
		common.InternalServerError(c, err.Error())
		return
	}

	ctx := c.Request.Context()
	valid, err := validateAuthKey(ctx, before.Model)
	if err != nil {
		if service.PrivacyEngine().Active() {
			privacyError(c, privacy.Unavailable)
			return
		}
		common.InternalServerError(c, err.Error())
		return
	}
	if !valid {
		if service.PrivacyEngine().Active() {
			privacyError(c, modelForbidden)
			return
		}
		common.ErrorWithHttpStatus(c, http.StatusForbidden, http.StatusForbidden, fmt.Sprintf("auth key has no permission to use %s", before.Model))
		return
	}
	key, _ := ctx.Value(consts.ContextKeyAuthKeyID).(uint)
	plan := service.PrivacyEngine().MatchRequest(key, before.Model)
	var routes *service.ProvidersWithMeta
	if plan != nil && !plan.HasBaseline() {
		var applies bool
		routes, applies, err = before.ConditionalRoutes(ctx, style, plan)
		if err == nil && !applies {
			plan = nil
		}
	}
	audit := beginInspection(c, style, before.Model, plan)
	if audit == nil && service.PrivacyEngine().Active() && style != consts.StyleGemini && !privacy.UnambiguousModel(reqBody, before.Model) {
		privacyError(c, privacy.Invalid)
		return
	}
	if audit != nil {
		defer audit.finish()
		if err != nil {
			audit.fail(c, privacy.Unavailable)
			return
		}
		ctx, err = audit.dispatch(ctx, len(reqBody))
		if err != nil {
			audit.fail(c, err)
			return
		}
		c.Request = c.Request.WithContext(ctx)
		if err := audit.inspect(ctx, before); err != nil {
			audit.fail(c, err)
			return
		}
	}
	if routes == nil {
		routes, err = service.ProvidersWithMetaBymodelsName(ctx, style, *before)
	}
	if err != nil {
		if audit != nil {
			audit.fail(c, privacy.Unavailable)
			return
		}
		common.InternalServerError(c, err.Error())
		return
	}

	if audit != nil {
		audit.model = before.Model
	}
	startReq := time.Now()
	// 协议互转的记账盒：转发路径往里写"改了什么"，日志落库时读
	bridgeNotes := service.NewBridgeNotes()
	// 调用负载均衡后的 provider 并转发
	res, log, logId, cancelUpstream, err := service.BalanceChat(ctx, startReq, style, *before, *routes, models.ReqMeta{
		Header:    c.Request.Header,
		RemoteIP:  c.ClientIP(),
		UserAgent: c.Request.UserAgent(),
	}, bridgeNotes)
	if err != nil {
		relayError(c, audit, err)
		return
	}
	defer cancelUpstream(nil)
	defer res.Body.Close()

	if audit != nil {
		audit.forward(c, before, res, postProcessor, bridgeNotes, startReq, logId)
		return
	}
	// 异步处理输出并记录 tokens
	authKeyIOLog, _ := ctx.Value(consts.ContextKeyAuthKeyIOLog).(bool)
	if !authKeyIOLog {
		before.ClearRaw()
	}
	slog.Debug("start recording log", "logId", logId, "authKeyIOLog", authKeyIOLog)
	// 日志走有界通道而不是 io.Pipe：管道是逐块同步会合的，日志协程每慢一拍客户端
	// 就晚一拍收到（见 service.LogPipe）。
	logPipe := service.NewLogPipe()
	go service.RecordLog(context.Background(), startReq, service.WithSizeHint(logPipe, res.ContentLength), postProcessor, logId, *before, authKeyIOLog, bridgeNotes)
	c.Status(res.StatusCode)
	writeHeader(c, before.Stream, res.Header)

	if !relayBody(c, res, logPipe, before.Stream, nil) {
		return
	}
	if notes := bridgeNotes.String(); notes != "" {
		slog.Warn("protocol bridged",
			"traceID", log.TraceID, "from", log.Style, "to", log.UpstreamStyle, "notes", notes)
	}
}

func relayError(c *gin.Context, audit *inspection, err error) {
	if handleSubscriptionError(c, audit, err) {
		return
	}
	if audit != nil || errors.Is(err, privacy.Unavailable) {
		audit.fail(c, err)
		return
	}
	if inputErr, ok := errors.AsType[*service.DecisionInputError](err); ok {
		if json.Valid(inputErr.Body) {
			c.Data(inputErr.Status, "application/json", inputErr.Body)
		} else {
			c.JSON(inputErr.Status, gin.H{"error": gin.H{"type": "invalid_request_error", "message": "upstream rejected decision input"}})
		}
		return
	}
	if relayErr, ok := errors.AsType[*service.RelayError](err); ok {
		if relayErr.RetryAfter != "" {
			c.Header("Retry-After", relayErr.RetryAfter)
		}
		// 保留既有诊断字段，SDK 可按 HTTP 状态决定是否重试。
		c.JSON(relayErr.Status, common.Response{
			Code: relayErr.Status, Error: relayErr.Error(), Message: relayErr.Error(),
		})
		return
	}
	common.InternalServerError(c, err.Error())
}

func relayBody(c *gin.Context, res *http.Response, pipe *service.LogPipe, stream bool, audit *inspection) bool {
	var restore *privacy.Stream
	if audit != nil {
		restore = audit.plan.Stream(c.Writer)
	}
	err := forwardChunks(c.Writer, res.Body, pipe, stream, stream || isSSE(res.Header), restore)
	if err == nil {
		pipe.CloseWithError(nil)
		if audit != nil {
			audit.outcome = "ok"
		}
		return true
	}
	if audit == nil {
		// 后台记账拿不到请求上下文，必须在这里识别客户端取消。
		pipe.CloseWithError(service.MarkStage(service.StageResponseStream, c.Request.Context(), err))
		slog.Error("io copy", "err:", err)
	} else {
		pipe.CloseWithError(privacy.BadResponse)
		audit.outcome = "stream_failed"
		if !c.Writer.Written() {
			c.Header("Content-Type", "application/json")
			privacyError(c, privacy.BadResponse)
			return false
		}
	}
	abortRelay(c)
	return false
}

// 策略撤销也会取消请求上下文，已提交的响应仍须由 net/http 中断传输。
func abortRelay(c *gin.Context) {
	if c.Request.Context().Value(http.ServerContextKey) != nil {
		panic(http.ErrAbortHandler)
	}
}

func writeHeader(c *gin.Context, stream bool, header http.Header) {
	// 逐跳头只适用于上游连接，不应复制到下游。
	for _, connection := range header.Values("Connection") {
		for name := range strings.SplitSeq(connection, ",") {
			header.Del(strings.TrimSpace(name))
		}
	}
	for _, name := range []string{"Connection", "Keep-Alive", "Proxy-Authenticate", "Proxy-Authorization", "Proxy-Connection", "Te", "Trailer", "Transfer-Encoding", "Upgrade"} {
		header.Del(name)
	}
	for k, values := range header {
		for _, value := range values {
			c.Writer.Header().Add(k, value)
		}
	}

	if stream {
		cache := header.Get("Cache-Control")
		if cache != "no-store" {
			cache = "no-cache"
		}
		streamHeaders(c, cache)
	}
	c.Writer.Flush()
}

func streamHeaders(c *gin.Context, cache string) {
	c.Writer.Header().Del("Content-Length")
	c.Header("Content-Type", "text/event-stream")
	c.Header("Cache-Control", cache)
	c.Header("X-Accel-Buffering", "no")
}

func validateAuthKey(ctx context.Context, model string) (bool, error) {
	allowAll, ok := ctx.Value(consts.ContextKeyAllowAllModel).(bool)
	if !ok {
		return false, errors.New("invalid auth key")
	}
	if allowAll {
		return true, nil
	}
	allowedModels, ok := ctx.Value(consts.ContextKeyAllowModels).([]string)
	if !ok {
		return false, errors.New("invalid auth key")
	}
	return slices.Contains(allowedModels, model), nil
}

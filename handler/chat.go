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

// streamHeartbeatIdle 上游静默多久给客户端发一帧 SSE 注释。
//
// 推理模型思考几十秒才吐第一个 token 是常态；期间 llmio 对客户端一个字节都不发，
// 中间的 nginx（proxy_read_timeout 默认 60s）/ 云负载均衡（常见 60~100s）会把
// 连接当成空闲掐掉——用户看到的是"流断了"。注释帧（以 : 开头的行）是 SSE 规范
// 定义的心跳，合规的解析器都忽略它。只在静默时发：忙着的流一个字节都不多。
// 是 var 而非 const：测试会调小。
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

// forwardResponse 把上游响应体转发给客户端，同时把字节抄送给日志管道。
//
// 读上游放在 goroutine 里（pump）：Read 本身不可超时，转发侧要在"有新字节"与
// "心跳到点"之间 select，只能靠另一个 goroutine 读。stream 为真时上游静默超过
// streamHeartbeatIdle 就给客户端写一帧注释；flush 为真时每段写出后立刻 Flush。
func forwardResponse(w gin.ResponseWriter, body io.Reader, log *service.LogPipe, stream, flush bool) error {
	return forwardChunks(w, body, log, stream, flush, nil)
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
		if _, err := w.Write(b); err != nil {
			return err
		}
		if flush {
			w.Flush()
		}
		return nil
	}

	for {
		select {
		case c := <-ch:
			var werr error
			if c.n > 0 {
				if restore != nil {
					_, werr = restore.Write(c.buf[:c.n])
					if werr == nil && w.Written() {
						w.Flush()
					}
				} else {
					if stream {
						boundary.observe(c.buf[:c.n])
					}
					werr = write(c.buf[:c.n])
				}
				// 先客户端后日志：日志侧卡住不能挡住这一段已经发出去的字节。
				// 客户端写失败也照记——日志记的是上游说了什么，不是客户端收到了什么
				_, _ = log.Write(c.buf[:c.n])
			}
			copyBufPool.Put(&c.buf)
			if werr != nil {
				return werr
			}
			if c.err != nil {
				if errors.Is(c.err, io.EOF) {
					if restore != nil {
						return restore.Finish()
					}
					return nil
				}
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

// copyBufPool 复用转发用的 32 KiB 缓冲。
//
// io.Copy 每次调用都会新分配一个 32 KiB 缓冲（标准库 copyBuffer 的默认大小），
// 而每个聊天请求都要走一次这条路。网关是"请求多、每个都不大"的形态，按请求数
// 计的 32 KiB 就是白白的 GC 压力。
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
	stream := false
	switch method {
	case "generateContent":
		stream = false
	case "streamGenerateContent":
		stream = true
	default:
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

// readChatBody 读完整请求体，并在 Content-Length 可知时一次性按它预分配。
//
// 正确性：hint<=0 时与 io.ReadAll 完全等价；hint>0 时只是把最终缓冲区提前
// 扩到 hint+固定余量，读到的字节与错误都与 io.ReadAll 相同。hint 由上面的
// Content-Length 检查保证不超过 maxChatBodyBytes，不会因为伪造的头申请超大内存。
func readChatBody(r io.Reader, hint int64) ([]byte, error) {
	if hint <= 0 {
		return io.ReadAll(r)
	}
	buf := bytes.NewBuffer(make([]byte, 0, int(hint)+chatBodyHeadroom))
	if _, err := io.Copy(buf, r); err != nil {
		return buf.Bytes(), err
	}
	return buf.Bytes(), nil
}

// Preserve the top-level fields for existing gateway clients while exposing
// the same failure to SDKs that only read error.type and error.message.
func subscriptionError(c *gin.Context, status int, kind string, reason error) {
	c.JSON(status, gin.H{
		"code": status, "message": reason.Error(),
		"error": gin.H{"type": kind, "message": reason.Error()},
	})
}

// Match local admission errors before ErrLimited: a busy device must not
// inherit the account's retry deadline or look like an exhausted plan.
func handleSubscriptionError(c *gin.Context, audit *inspection, err error) bool {
	var status int
	var kind string
	var reason error
	switch {
	case errors.Is(err, chatgpt.ErrFastBusy):
		status, kind, reason = 429, "subscription_fast_busy", chatgpt.ErrFastBusy
	case errors.Is(err, chatgpt.ErrFastUnsupported):
		status, kind, reason = 400, "subscription_fast_unsupported", chatgpt.ErrFastUnsupported
	case errors.Is(err, chatgpt.ErrFastRestricted):
		status, kind, reason = 403, "subscription_fast_restricted", chatgpt.ErrFastRestricted
	case errors.Is(err, chatgpt.ErrFastTemporary):
		status, kind, reason = 503, "subscription_fast_unavailable", chatgpt.ErrFastTemporary
	case errors.Is(err, chatgpt.ErrFastExhausted):
		status, kind, reason = 429, "subscription_fast_exhausted", chatgpt.ErrFastExhausted
	case errors.Is(err, chatgpt.ErrBusy):
		status, kind, reason = 429, "subscription_busy", chatgpt.ErrBusy
	case errors.Is(err, chatgpt.ErrExhausted):
		status, kind, reason = 429, "subscription_usage_limit_exceeded", chatgpt.ErrExhausted
	case errors.Is(err, chatgpt.ErrTemporary):
		status, kind, reason = 503, "subscription_temporarily_unavailable", chatgpt.ErrTemporary
	case errors.Is(err, chatgpt.ErrIdleTimeout):
		status, kind, reason = 504, "subscription_idle_timeout", chatgpt.ErrIdleTimeout
	case errors.Is(err, chatgpt.ErrRestricted):
		status, kind, reason = 403, "subscription_restricted", chatgpt.ErrRestricted
	case errors.Is(err, chatgpt.ErrResponse):
		status, kind, reason = 502, "upstream_error", chatgpt.ErrResponse
	case errors.Is(err, chatgpt.ErrForbidden):
		status, kind, reason = 403, "model_forbidden", chatgpt.ErrForbidden
	case errors.Is(err, chatgpt.ErrInvalid):
		status, kind, reason = 400, "invalid_request_error", err
	case errors.Is(err, chatgpt.ErrLimited):
		status, kind, reason = 429, "subscription_limited", chatgpt.ErrLimited
	case errors.Is(err, chatgpt.ErrUnavailable):
		status, kind, reason = 503, "subscription_unavailable", chatgpt.ErrUnavailable
	default:
		return false
	}
	if reason == chatgpt.ErrLimited || reason == chatgpt.ErrTemporary {
		if wait := time.Until(chatgpt.Default.Status().RetryAt); wait > 0 {
			c.Header("Retry-After", strconv.FormatInt(int64((wait+time.Second-1)/time.Second), 10))
		}
	}
	if audit != nil {
		switch kind {
		case "invalid_request_error":
			kind = "invalid_request"
		case "upstream_error":
			kind = "upstream_response_failed"
		}
		audit.fail(c, &privacy.Failure{Status: status, Code: kind})
	} else if status == 400 || reason == chatgpt.ErrRestricted || reason == chatgpt.ErrResponse {
		c.JSON(status, gin.H{"error": gin.H{"type": kind, "message": reason.Error()}})
	} else {
		subscriptionError(c, status, kind, reason)
	}
	return true
}

func chatHandler(c *gin.Context, preProcessor service.Beforer, postProcessor service.Processer, style string) {
	// Content-Length 已经明确超限时直接拒绝，不必先把最多 32 MB 读进内存再报错。
	// 正确性：超限判据与 MaxBytesReader 完全一致（max 本身是允许的，> max 才拒）；
	// ContentLength <= 0（chunked/未知）时跳过，仍由下面的 MaxBytesReader 兜底。
	if c.Request.ContentLength > maxChatBodyBytes {
		common.ErrorWithHttpStatus(c, http.StatusRequestEntityTooLarge, http.StatusRequestEntityTooLarge,
			fmt.Sprintf("request body too large (max %d bytes)", maxChatBodyBytes))
		return
	}

	if err := service.WaitForLogCapacity(c.Request.Context()); err != nil {
		c.AbortWithStatus(http.StatusServiceUnavailable)
		return
	}

	// 读取原始请求体。已知 Content-Length 时按它预分配，避免 io.ReadAll 在
	// 32 MB 上反复扩容（实测 32 MB body 会累计分配约 77 MB）。
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, maxChatBodyBytes)
	reqBody, err := readChatBody(c.Request.Body, c.Request.ContentLength)
	if err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			common.ErrorWithHttpStatus(c, http.StatusRequestEntityTooLarge, http.StatusRequestEntityTooLarge,
				fmt.Sprintf("request body too large (max %d bytes)", maxChatBodyBytes))
			return
		}
		common.InternalServerError(c, err.Error())
		return
	}
	c.Request.Body.Close()
	// 预处理、提取模型参数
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
	// 校验 authKey 是否有权限使用该模型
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
			privacyError(c, &privacy.Failure{Status: 403, Code: "model_forbidden"})
			return
		}
		common.ErrorWithHttpStatus(c, http.StatusForbidden, http.StatusForbidden, fmt.Sprintf("auth key has no permission to use %s", before.Model))
		return
	}
	key, _ := ctx.Value(consts.ContextKeyAuthKeyID).(uint)
	plan := service.PrivacyEngine().MatchRequest(key, before.Model)
	var providersWithMeta *service.ProvidersWithMeta
	if plan != nil && !plan.HasBaseline() {
		var applies bool
		providersWithMeta, applies, err = before.ConditionalRoutes(ctx, style, plan)
		if err == nil && !applies {
			plan = nil
		}
	}
	audit := beginInspection(c, style, plan)
	if audit == nil && service.PrivacyEngine().Active() && style != consts.StyleGemini && !privacy.UnambiguousModel(reqBody, before.Model) {
		privacyError(c, privacy.Invalid)
		return
	}
	if audit != nil {
		audit.model = before.Model
		defer audit.finish()
		if err != nil {
			audit.fail(c, privacy.Unavailable)
			return
		}
		if err := audit.reserve(len(reqBody)); err != nil {
			audit.fail(c, err)
			return
		}
		scoped, release, e := service.DispatchContext(ctx, audit.plan)
		if e != nil {
			audit.fail(c, e)
			return
		}
		defer release()
		ctx = scoped
		c.Request = c.Request.WithContext(ctx)
		if err := audit.inspect(ctx, before); err != nil {
			audit.fail(c, err)
			return
		}
		if target := audit.plan.Route; target != "" && target != before.Model {
			if ok, _ := validateAuthKey(ctx, target); !ok {
				audit.fail(c, &privacy.Failure{Status: 403, Code: "model_forbidden"})
				return
			}
			if err := before.Reroute(ctx, target); err != nil {
				audit.fail(c, err)
				return
			}
		}
	}
	// 按模型获取可用 provider
	if providersWithMeta == nil {
		providersWithMeta, err = service.ProvidersWithMetaBymodelsName(ctx, style, *before)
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
	res, log, logId, cancelUpstream, err := service.BalanceChat(ctx, startReq, style, *before, *providersWithMeta, models.ReqMeta{
		Header:    c.Request.Header,
		RemoteIP:  c.ClientIP(),
		UserAgent: c.Request.UserAgent(),
	}, bridgeNotes)
	if err != nil {
		if handleSubscriptionError(c, audit, err) {
			return
		}
		if audit != nil {
			audit.fail(c, err)
			return
		}
		if errors.Is(err, privacy.Unavailable) {
			privacyError(c, err)
			return
		}
		var inputErr *service.DecisionInputError
		if errors.As(err, &inputErr) {
			if json.Valid(inputErr.Body) {
				c.Data(inputErr.Status, "application/json", inputErr.Body)
			} else {
				c.JSON(inputErr.Status, gin.H{"error": gin.H{"type": "invalid_request_error", "message": "upstream rejected decision input"}})
			}
			return
		}
		var relayErr *service.RelayError
		if errors.As(err, &relayErr) {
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

	// 客户端要流式、或上游本来就在流式吐：每段写出后 Flush。后者是给"客户端没要
	// stream 但上游按 SSE 回"的形状兜底——不 Flush 的话 net/http 的 4KB 缓冲会把
	// 帧攒成一团一团地到。
	if err := forwardResponse(c.Writer, res.Body, logPipe, before.Stream, before.Stream || isSSE(res.Header)); err != nil {
		// 转发给客户端失败（多半是客户端/中间代理断开）。这里离请求 ctx 最近，
		// 由它负责打上阶段与「客户端断开」归因——错误经管道传给 RecordLog 落库，
		// 那边拿到的已是 Background ctx，补不出归因。
		logPipe.CloseWithError(service.MarkStage(service.StageResponseStream, c.Request.Context(), err))
		slog.Error("io copy", "err:", err)
		abortRelay(c)
		return
	}
	logPipe.CloseWithError(nil)

	// 这次转发改过什么（丢了参数、补了默认值）在这里提示一次：客户端从响应里看不出
	// 差别，日志是唯一能对上号的地方。同协议路径没有记账，不会有这条
	if notes := bridgeNotes.String(); notes != "" {
		slog.Warn("protocol bridged",
			"traceID", log.TraceID, "from", log.Style, "to", log.UpstreamStyle, "notes", notes)
	}
}

// 已提交响应后由 net/http 中断传输。策略撤销也会取消请求上下文，
// 不能凭 ctx.Err() 判断客户端已断开。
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
		c.Writer.Header().Del("Content-Length") // 心跳可能改变实际传输长度
		c.Header("Content-Type", "text/event-stream")
		if header.Get("Cache-Control") != "no-store" {
			c.Header("Cache-Control", "no-cache")
		}
		c.Header("X-Accel-Buffering", "no")
	}
	c.Writer.Flush()
}

// 校验auhtKey的模型使用权限
func validateAuthKey(ctx context.Context, model string) (bool, error) {
	// 验证是否为允许全部模型
	allowAll, ok := ctx.Value(consts.ContextKeyAllowAllModel).(bool)
	if !ok {
		return false, errors.New("invalid auth key")
	}
	if allowAll {
		return true, nil
	}
	// 验证是否有权限使用该模型
	allowedModels, ok := ctx.Value(consts.ContextKeyAllowModels).([]string)
	if !ok {
		return false, errors.New("invalid auth key")
	}
	return slices.Contains(allowedModels, model), nil
}

package handler

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/atopos31/llmio/common"
	"github.com/atopos31/llmio/consts"
	"github.com/atopos31/llmio/models"
	"github.com/atopos31/llmio/service"
	"github.com/gin-gonic/gin"
)

// flushWriter 包装 http.ResponseWriter，在每次 Write 后自动 Flush
// 用于 SSE 流式响应，确保客户端实时收到数据
type flushWriter struct {
	w http.ResponseWriter
}

func (fw *flushWriter) Write(p []byte) (n int, err error) {
	n, err = fw.w.Write(p)
	if n > 0 {
		if flusher, ok := fw.w.(http.Flusher); ok {
			flusher.Flush()
		}
	}
	return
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
		common.BadRequest(c, "Unsupported Gemini method: "+method)
		return
	}

	ctx := context.WithValue(c.Request.Context(), consts.ContextKeyGeminiStream, stream)
	c.Request = c.Request.WithContext(ctx)

	chatHandler(c, service.NewBeforerGemini(model, stream), service.ProcesserGemini, consts.StyleGemini)
}

// maxChatBodyBytes 是 var 而非 const：测试会调小以覆盖超限路径。
var maxChatBodyBytes = int64(32 << 20)

// chatBodyHeadroom 是预分配时额外多留的容量。
//
// 它服务两件事：
//  1. 给 service.BeforerOpenAI 在流式请求末尾注入 stream_options：有几十字节
//     余量时可以在原缓冲区里直接插入，省掉一次整包（最多 32 MB）的重新分配与拷贝。
//  2. 1024 也大于 bytes.Buffer.ReadFrom 的 512 字节预读步长：这样即使最后一次
//     网络 Read 恰好在剩余不足 512 字节时返回，也不会先扩到 2 倍容量再发现 EOF。
//
// 代价是每个请求多占 1 KiB 容量（不是长度），可以忽略。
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

func chatHandler(c *gin.Context, preProcessor service.Beforer, postProcessor service.Processer, style string) {
	// Content-Length 已经明确超限时直接拒绝，不必先把最多 32 MB 读进内存再报错。
	// 正确性：超限判据与 MaxBytesReader 完全一致（max 本身是允许的，> max 才拒）；
	// ContentLength <= 0（chunked/未知）时跳过，仍由下面的 MaxBytesReader 兜底。
	if c.Request.ContentLength > maxChatBodyBytes {
		common.ErrorWithHttpStatus(c, http.StatusRequestEntityTooLarge, http.StatusRequestEntityTooLarge,
			fmt.Sprintf("request body too large (max %d bytes)", maxChatBodyBytes))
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
		common.InternalServerError(c, err.Error())
		return
	}

	ctx := c.Request.Context()
	// 校验 authKey 是否有权限使用该模型
	valid, err := validateAuthKey(ctx, before.Model)
	if err != nil {
		common.InternalServerError(c, err.Error())
		return
	}
	if !valid {
		common.ErrorWithHttpStatus(c, http.StatusForbidden, http.StatusForbidden, fmt.Sprintf("auth key has no permission to use %s", before.Model))
		return
	}
	// 按模型获取可用 provider
	providersWithMeta, err := service.ProvidersWithMetaBymodelsName(ctx, style, *before)
	if err != nil {
		common.InternalServerError(c, err.Error())
		return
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
		common.InternalServerError(c, err.Error())
		return
	}
	defer cancelUpstream(nil)
	defer res.Body.Close()

	pr, pw := io.Pipe()
	tee := io.TeeReader(res.Body, pw)
	// 异步处理输出并记录 tokens
	authKeyIOLog, _ := ctx.Value(consts.ContextKeyAuthKeyIOLog).(bool)
	if !authKeyIOLog {
		before.ClearRaw()
	}
	slog.Debug("start recording log", "logId", logId, "authKeyIOLog", authKeyIOLog)
	go service.RecordLog(context.Background(), startReq, service.WithSizeHint(pr, res.ContentLength), postProcessor, logId, *before, authKeyIOLog, bridgeNotes)
	writeHeader(c, before.Stream, res.Header)

	// 流式响应使用 flushWriter 确保数据实时发送
	var writer io.Writer = c.Writer
	if before.Stream {
		writer = &flushWriter{w: c.Writer}
	}

	if _, err := copyStream(writer, tee); err != nil {
		// 转发给客户端失败（多半是客户端/中间代理断开）。这里离请求 ctx 最近，
		// 由它负责打上阶段与「客户端断开」归因——错误经管道传给 RecordLog 落库，
		// 那边拿到的已是 Background ctx，补不出归因。
		pw.CloseWithError(service.MarkStage(service.StageResponseStream, c.Request.Context(), err))
		slog.Error("io copy", "err:", err)
		return
	}

	pw.Close()

	// 这次转发改过什么（丢了参数、补了默认值）在这里提示一次：客户端从响应里看不出
	// 差别，日志是唯一能对上号的地方。同协议路径没有记账，不会有这条
	if notes := bridgeNotes.String(); notes != "" {
		slog.Warn("protocol bridged",
			"traceID", log.TraceID, "from", log.Style, "to", log.UpstreamStyle, "notes", notes)
	}
}

func writeHeader(c *gin.Context, stream bool, header http.Header) {
	for k, values := range header {
		for _, value := range values {
			c.Writer.Header().Add(k, value)
		}
	}

	if stream {
		c.Header("Content-Type", "text/event-stream")
		c.Header("Cache-Control", "no-cache")
		c.Header("Connection", "keep-alive")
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

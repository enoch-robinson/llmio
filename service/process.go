package service

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"iter"
	"strings"
	"sync"
	"time"

	"github.com/atopos31/llmio/models"
	"github.com/tidwall/gjson"
)

const (
	InitScannerBufferSize = 1024 * 8         // 8KB
	MaxScannerBufferSize  = 1024 * 1024 * 64 // 64MB
)

// SSE 帧前缀与结束标记。流式响应的每个 chunk 都要比一遍，用 []byte 常量免掉
// 每行的字符串分配。
var (
	sseDataPrefix  = []byte("data: ")
	sseEventPrefix = []byte("event: ")
	sseEventColon  = []byte("event:")
	sseJSONObject  = []byte("{")
	sseJSONArray   = []byte("[")
	sseDoneFrame   = []byte("[DONE]")

	// sseCommentPrefix SSE 注释行的首字节。以 : 开头的行是上游的心跳（如 OpenRouter
	// 的 ": OPENROUTER PROCESSING"），按规范解析器必须忽略；ScannerToken 据此跳过。
	sseCommentPrefix = byte(':')

	// 子串预筛用的键名。见 ProcesserOpenAI 里的说明。
	sseErrorKey     = []byte(`"error"`)
	sseUsageKey     = []byte(`"usage"`)
	sseUsageMetaKey = []byte(`"usageMetadata"`)
	sseTypeKey      = []byte(`"type"`)
	sseFailedMarker = []byte(`"response.failed"`)

	// 已知 SSE 事件名的字节形式，供 sseEventName 做零分配匹配。
	sseEvtPing             = []byte("ping")
	sseEvtError            = []byte("error")
	sseEvtMessageStart     = []byte("message_start")
	sseEvtMessageDelta     = []byte("message_delta")
	sseEvtMessageStop      = []byte("message_stop")
	sseEvtBlockStart       = []byte("content_block_start")
	sseEvtBlockDelta       = []byte("content_block_delta")
	sseEvtBlockStop        = []byte("content_block_stop")
	sseEvtRespCreated      = []byte("response.created")
	sseEvtRespInProgress   = []byte("response.in_progress")
	sseEvtRespCompleted    = []byte("response.completed")
	sseEvtRespFailed       = []byte("response.failed")
	sseEvtRespIncomplete   = []byte("response.incomplete")
	sseEvtRespOutputDelta  = []byte("response.output_text.delta")
	sseEvtRespOutputDone   = []byte("response.output_text.done")
	sseEvtRespRefusalDelta = []byte("response.refusal.delta")
)

// sseEventName 把事件名字节转成字符串，已知事件名零分配。
//
// 流式响应每个 chunk 都带一行 `event: <name>`，直接 string(after) 会为每个
// chunk 分配一个字符串，而事件名只有十几种取值。bytes.Equal 对包级字节常量
// 只做内容比较，不产生任何分配；未知名仍回退到 string(b)。
func sseEventName(b []byte) string {
	switch {
	case bytes.Equal(b, sseEvtMessageStart):
		return "message_start"
	case bytes.Equal(b, sseEvtMessageDelta):
		return "message_delta"
	case bytes.Equal(b, sseEvtMessageStop):
		return "message_stop"
	case bytes.Equal(b, sseEvtBlockStart):
		return "content_block_start"
	case bytes.Equal(b, sseEvtBlockDelta):
		return "content_block_delta"
	case bytes.Equal(b, sseEvtBlockStop):
		return "content_block_stop"
	case bytes.Equal(b, sseEvtPing):
		return "ping"
	case bytes.Equal(b, sseEvtError):
		return "error"
	case bytes.Equal(b, sseEvtRespCreated):
		return "response.created"
	case bytes.Equal(b, sseEvtRespInProgress):
		return "response.in_progress"
	case bytes.Equal(b, sseEvtRespCompleted):
		return "response.completed"
	case bytes.Equal(b, sseEvtRespFailed):
		return "response.failed"
	case bytes.Equal(b, sseEvtRespIncomplete):
		return "response.incomplete"
	case bytes.Equal(b, sseEvtRespOutputDelta):
		return "response.output_text.delta"
	case bytes.Equal(b, sseEvtRespOutputDone):
		return "response.output_text.done"
	case bytes.Equal(b, sseEvtRespRefusalDelta):
		return "response.refusal.delta"
	}
	return string(b)
}

// Processer 从响应流解析日志行与 token 用量；keepOutput=false（ioLog 关闭）时
// 跳过响应体累积，只保留统计所需的部分。
type Processer func(ctx context.Context, pr io.Reader, stream bool, start time.Time, keepOutput bool) (*models.ChatLog, *models.OutputUnion, error)

// chunkCollector 把流式响应逐块攒进一个缓冲区，最后一次性切出 []string。
//
// 旧实现每块都 string(chunk)：一次分配 + 一次拷贝。2000 块的回复实测 2031 次
// 分配（约 350 KB / 612 µs）。这里仍然产出一个"每块一个元素"的真数组（前端契约
// 不变），但所有元素共享同一份底层字符串，分配次数降到与块数无关的量级。
type chunkCollector struct {
	sb   strings.Builder
	ends []int
}

func (c *chunkCollector) Add(p []byte) {
	_, _ = c.sb.Write(p)
	c.ends = append(c.ends, c.sb.Len())
}

// Strings 返回按 Add 顺序切出的数组；元素互为同一切片，读取安全，不可修改。
func (c *chunkCollector) Strings() []string {
	if len(c.ends) == 0 {
		return nil
	}
	all := c.sb.String()
	out := make([]string, len(c.ends))
	start := 0
	for i, end := range c.ends {
		out[i] = all[start:end]
		start = end
	}
	return out
}

// readNonStreamBody 把非流式响应整包读入，最多 MaxScannerBufferSize。
//
// 旧实现让 bufio.Scanner 去读非流式 body，并在第一行 break：
//   - 紧凑 JSON（最常见）虽然能一次读完，但 Scanner 会为这一行反复扩容，
//     8 MB 实测累计分配约 33 MB；
//   - pretty-print / 多行 JSON 会在第一行就停下，usage 与 output 只记到 "{"；
//   - 单行超过 64 MB 时 Scanner 报 ErrTooLong，进而让 RecordLog 提前关闭转发管道。
//
// 非流式响应本来就要被完整消费一次，直接读入语义更正确、分配也更少。
// 上限沿用流式的单行上限：超过只截断**日志**，RecordLog 会把剩余字节排空，
// 客户端响应不受影响。
func readNonStreamBody(r io.Reader) ([]byte, error) {
	var hint int64
	if h, ok := r.(interface{ SizeHint() int64 }); ok {
		hint = h.SizeHint()
	}
	return readAllWithHint(io.LimitReader(r, MaxScannerBufferSize), hint)
}

// readAllWithHint 与 io.ReadAll 语义相同，但知道上游 Content-Length 时提前分配。
// 没有 hint 时直接走标准库；hint 只是容量提示，body 比它长会正常增长，
// 比它短也不会截断。
func readAllWithHint(r io.Reader, hint int64) ([]byte, error) {
	if hint <= 0 || hint > MaxScannerBufferSize {
		return io.ReadAll(r)
	}
	// 多留 512 字节：Reader 在最后一个 chunk 之后才会返回 EOF，
	// 没有余量时扩容逻辑会先分配 2 倍容量再发现已经读完。
	buf := make([]byte, 0, int(hint)+512)
	for {
		if len(buf) == cap(buf) {
			newCap := cap(buf) * 2
			if newCap <= 0 || int64(newCap) > MaxScannerBufferSize {
				newCap = MaxScannerBufferSize
			}
			if newCap <= cap(buf) {
				// 已经到达上限：继续用当前容量读，由 LimitReader 收尾。
				newCap = cap(buf) + 512
			}
			grown := make([]byte, len(buf), newCap)
			copy(grown, buf)
			buf = grown
		}
		n, err := r.Read(buf[len(buf):cap(buf)])
		buf = buf[:len(buf)+n]
		if err != nil {
			if errors.Is(err, io.EOF) {
				return buf, nil
			}
			return buf, err
		}
	}
}

// sizeHintReader 把上游 Content-Length 透传给 readNonStreamBody，不改变 Reader 语义。
type sizeHintReader struct {
	io.ReadCloser
	hint int64
}

func (r *sizeHintReader) SizeHint() int64 { return r.hint }

// WithSizeHint 给日志用的响应流附上长度提示（仅用于预分配）。
// hint<=0 时原样返回，避免为未知长度的响应多包一层。
func WithSizeHint(r io.ReadCloser, hint int64) io.ReadCloser {
	if hint <= 0 || r == nil {
		return r
	}
	return &sizeHintReader{ReadCloser: r, hint: hint}
}

func ProcesserOpenAI(ctx context.Context, pr io.Reader, stream bool, start time.Time, keepOutput bool) (*models.ChatLog, *models.OutputUnion, error) {
	// 首字时延
	var firstChunkTime time.Duration

	var usageStr string
	var hasUsage bool
	var streamErr error
	var output models.OutputUnion
	var collector chunkCollector
	var size int

	if !stream {
		body, err := readNonStreamBody(pr)
		if err != nil {
			return nil, nil, err
		}
		size = len(body)
		firstChunkTime = time.Since(start)
		if keepOutput {
			output.OfString = string(body)
		}
		usageStr = gjson.GetBytes(body, "usage").String()
	} else {
		var once sync.Once
		scanner := bufio.NewScanner(pr)
		scanner.Buffer(make([]byte, 0, InitScannerBufferSize), MaxScannerBufferSize)
		var event string
		for chunk, chunkSize := range ScannerToken(scanner) {
			size += chunkSize
			once.Do(func() {
				firstChunkTime = time.Since(start)
			})
			if after, ok := bytes.CutPrefix(chunk, sseEventPrefix); ok {
				event = sseEventName(after)
				continue
			}
			content := chunk
			if after, ok := bytes.CutPrefix(chunk, sseDataPrefix); ok {
				content = after
			} else if len(chunk) == 0 || (chunk[0] != '{' && chunk[0] != '[') {
				continue
			}
			if len(content) == 0 {
				continue
			}
			if bytes.Equal(content, sseDoneFrame) {
				break
			}
			// 每个 chunk 都要问两件事：有没有 error、有没有 usage。gjson 每次都要从头
			// 扫一遍整个对象（180 字节的 chunk 实测 ~114 ns/次），而绝大多数 chunk 两个
			// 键都没有——白白扫两遍。先用 bytes.Contains 做子串预筛，命中才解析：
			// 键在 JSON 里一定以 "error" / "usage" 的形式出现，所以不会漏；值里恰好
			// 出现这两个词只会多一次无害的扫描。
			//
			// OpenAI reports a final snapshot; compatible providers may repeat cumulative
			// snapshots. Keep the latest explicit total, including zero, and ignore null.
			if bytes.Contains(content, sseUsageKey) {
				usage := gjson.GetBytes(content, "usage")
				if usage.IsObject() && (usage.Get("total_tokens").Exists() ||
					usage.Get("prompt_tokens").Exists() || usage.Get("completion_tokens").Exists()) {
					usageStr = usage.String()
					hasUsage = true
				}
			}
			// 流式过程中错误：event 名、data.type 与顶层 error 对象都算显式失败。
			if event == "error" || event == "response.failed" {
				streamErr = errors.New("upstream error")
				break
			}
			if bytes.Contains(content, sseErrorKey) {
				if errStr := gjson.GetBytes(content, "error"); errStr.Exists() {
					streamErr = errors.New(errStr.String())
				} else if typ := gjson.GetBytes(content, "type").String(); typ == "error" || typ == "response.failed" {
					streamErr = errors.New("upstream error")
				}
			}
			if streamErr == nil && bytes.Contains(content, sseFailedMarker) {
				if typ := gjson.GetBytes(content, "type").String(); typ == "response.failed" {
					streamErr = errors.New("upstream response failed")
				}
			}
			if streamErr != nil {
				break
			}
			if keepOutput {
				collector.Add(content)
			}
		}
		if err := scanner.Err(); err != nil {
			return nil, nil, err
		}
		if keepOutput {
			output.OfStringArray = collector.Strings()
		}
	}

	// token用量
	var openaiUsage models.Usage
	usage := []byte(usageStr)
	if json.Valid(usage) {
		if err := json.Unmarshal(usage, &openaiUsage); err != nil {
			return nil, nil, err
		}
	}
	if openaiUsage.TotalTokens == 0 {
		openaiUsage.TotalTokens = openaiUsage.PromptTokens + openaiUsage.CompletionTokens
	}

	chunkTime := time.Since(start) - firstChunkTime
	log := &models.ChatLog{
		FirstChunkTime: firstChunkTime,
		ChunkTime:      chunkTime,
		Usage:          openaiUsage,
		Tps:            float64(openaiUsage.CompletionTokens) / time.Since(start).Seconds(),
		Size:           size,
	}
	if streamErr != nil {
		if !hasUsage {
			return nil, nil, streamErr
		}
		return log, &output, streamErr
	}
	return log, &output, nil
}

type OpenAIResUsage struct {
	InputTokens        int64              `json:"input_tokens"`
	OutputTokens       int64              `json:"output_tokens"`
	TotalTokens        int64              `json:"total_tokens"`
	InputTokensDetails InputTokensDetails `json:"input_tokens_details"`
}

type InputTokensDetails struct {
	CachedTokens int64 `json:"cached_tokens"`
}

type AnthropicUsage struct {
	InputTokens              int64  `json:"input_tokens"`
	CacheCreationInputTokens int64  `json:"cache_creation_input_tokens"`
	CacheReadInputTokens     int64  `json:"cache_read_input_tokens"`
	OutputTokens             int64  `json:"output_tokens"`
	ServiceTier              string `json:"service_tier"`
}

func ProcesserOpenAiRes(ctx context.Context, pr io.Reader, stream bool, start time.Time, keepOutput bool) (*models.ChatLog, *models.OutputUnion, error) {
	// 首字时延
	var firstChunkTime time.Duration

	var usageStr string
	var hasUsage bool
	var streamErr error
	var output models.OutputUnion
	var collector chunkCollector
	var size int

	if !stream {
		body, err := readNonStreamBody(pr)
		if err != nil {
			return nil, nil, err
		}
		size = len(body)
		firstChunkTime = time.Since(start)
		if keepOutput {
			output.OfString = string(body)
		}
		usageStr = gjson.GetBytes(body, "usage").String()
	} else {
		var once sync.Once
		scanner := bufio.NewScanner(pr)
		scanner.Buffer(make([]byte, 0, InitScannerBufferSize), MaxScannerBufferSize)
		var event string
		for chunk, chunkSize := range ScannerToken(scanner) {
			size += chunkSize
			once.Do(func() {
				firstChunkTime = time.Since(start)
			})

			if after, ok := bytes.CutPrefix(chunk, sseEventColon); ok {
				event = sseEventName(bytes.TrimSpace(after))
				continue
			}
			content := chunk
			if after, ok := bytes.CutPrefix(chunk, []byte("data:")); ok {
				content = bytes.TrimSpace(after)
			} else if len(chunk) == 0 || (chunk[0] != '{' && chunk[0] != '[') {
				continue
			}
			if len(content) == 0 {
				continue
			}
			if bytes.Equal(content, sseDoneFrame) {
				// A Chat sentinel is not a Responses completion. A truncated
				// subscription stream may still be followed by an error event.
				continue
			}
			if keepOutput {
				collector.Add(content)
			}
			if bytes.Contains(content, sseUsageKey) {
				usage := gjson.GetBytes(content, "response.usage")
				if !usage.Exists() {
					usage = gjson.GetBytes(content, "usage")
				}
				if usage.IsObject() && (usage.Get("total_tokens").Exists() ||
					usage.Get("input_tokens").Exists() || usage.Get("output_tokens").Exists()) {
					usageStr = usage.String()
					hasUsage = true
				}
			}
			dataType := ""
			if bytes.Contains(content, sseTypeKey) {
				dataType = gjson.GetBytes(content, "type").String()
			}
			if event == "response.failed" || dataType == "response.failed" ||
				((event == "response.completed" || dataType == "response.completed") && gjson.GetBytes(content, "response.status").String() == "failed") {
				streamErr = errors.New("upstream response failed")
				break
			}
			if event == "error" || dataType == "error" {
				streamErr = errors.New("upstream error")
				break
			}
		}
		if err := scanner.Err(); err != nil {
			return nil, nil, err
		}
		if keepOutput {
			output.OfStringArray = collector.Strings()
		}
	}

	var openAIResUsage OpenAIResUsage
	usage := []byte(usageStr)
	if json.Valid(usage) {
		if err := json.Unmarshal(usage, &openAIResUsage); err != nil {
			return nil, nil, err
		}
	}
	totalTokens := openAIResUsage.TotalTokens
	if totalTokens == 0 {
		totalTokens = openAIResUsage.InputTokens + openAIResUsage.OutputTokens
	}

	chunkTime := time.Since(start) - firstChunkTime
	log := &models.ChatLog{
		FirstChunkTime: firstChunkTime,
		ChunkTime:      chunkTime,
		Usage: models.Usage{
			PromptTokens:     openAIResUsage.InputTokens,
			CompletionTokens: openAIResUsage.OutputTokens,
			TotalTokens:      totalTokens,
			PromptTokensDetails: models.PromptTokensDetails{
				CachedTokens: openAIResUsage.InputTokensDetails.CachedTokens,
			},
		},
		Tps:  float64(openAIResUsage.OutputTokens) / time.Since(start).Seconds(),
		Size: size,
	}
	if streamErr != nil {
		if !hasUsage {
			return nil, nil, streamErr
		}
		return log, &output, streamErr
	}
	return log, &output, nil
}

func ProcesserAnthropic(ctx context.Context, pr io.Reader, stream bool, start time.Time, keepOutput bool) (*models.ChatLog, *models.OutputUnion, error) {
	// 首字时延
	var firstChunkTime time.Duration

	var usageStr string
	var anthropicUsage AnthropicUsage

	var output models.OutputUnion
	var collector chunkCollector
	var size int

	if !stream {
		body, err := readNonStreamBody(pr)
		if err != nil {
			return nil, nil, err
		}
		size = len(body)
		firstChunkTime = time.Since(start)
		if keepOutput {
			output.OfString = string(body)
		}
		usageStr = gjson.GetBytes(body, "usage").String()
		if usage := []byte(usageStr); json.Valid(usage) {
			if err := json.Unmarshal(usage, &anthropicUsage); err != nil {
				return nil, nil, err
			}
		}
	} else {
		var once sync.Once
		scanner := bufio.NewScanner(pr)
		scanner.Buffer(make([]byte, 0, InitScannerBufferSize), MaxScannerBufferSize)
		var event string
		for chunk, chunkSize := range ScannerToken(scanner) {
			size += chunkSize
			once.Do(func() {
				firstChunkTime = time.Since(start)
			})

			if after, ok := bytes.CutPrefix(chunk, sseEventPrefix); ok {
				event = sseEventName(after)
				continue
			}

			after, ok := bytes.CutPrefix(chunk, sseDataPrefix)
			if !ok {
				continue
			}

			if keepOutput {
				collector.Add(after)
			}
			switch event {
			case "message_start":
				usageStr = gjson.GetBytes(after, "message.usage").String()
			case "message_delta":
				usageStr = gjson.GetBytes(after, "usage").String()
			default:
				continue
			}
			// Usage updates are cumulative and may omit the input/cache fields from
			// message_start. Unmarshal into the current snapshot: absent fields stay,
			// while explicit zeros replace previous values.
			if usage := []byte(usageStr); json.Valid(usage) {
				if err := json.Unmarshal(usage, &anthropicUsage); err != nil {
					return nil, nil, err
				}
			}
		}
		if err := scanner.Err(); err != nil {
			return nil, nil, err
		}
		if keepOutput {
			output.OfStringArray = collector.Strings()
		}
	}

	chunkTime := time.Since(start) - firstChunkTime
	promptTokens := anthropicUsage.InputTokens + anthropicUsage.CacheCreationInputTokens + anthropicUsage.CacheReadInputTokens

	return &models.ChatLog{
		FirstChunkTime: firstChunkTime,
		ChunkTime:      chunkTime,
		Usage: models.Usage{
			PromptTokens:     promptTokens,
			CompletionTokens: anthropicUsage.OutputTokens,
			TotalTokens:      promptTokens + anthropicUsage.OutputTokens,
			PromptTokensDetails: models.PromptTokensDetails{
				CachedTokens: anthropicUsage.CacheReadInputTokens,
			},
		},
		Tps:  float64(anthropicUsage.OutputTokens) / time.Since(start).Seconds(),
		Size: size,
	}, &output, nil
}

func ProcesserGemini(ctx context.Context, pr io.Reader, stream bool, start time.Time, keepOutput bool) (*models.ChatLog, *models.OutputUnion, error) {
	// 首字时延
	var firstChunkTime time.Duration
	var once sync.Once

	var usageStr string
	var output models.OutputUnion
	var collector chunkCollector
	var size int

	if !stream {
		bodyBytes, err := readNonStreamBody(pr)
		if err != nil {
			return nil, nil, err
		}
		size += len(bodyBytes)
		once.Do(func() {
			firstChunkTime = time.Since(start)
		})
		if keepOutput {
			output.OfString = string(bodyBytes)
		}

		usageStr = gjson.GetBytes(bodyBytes, "usageMetadata").String()

	} else {
		scanner := bufio.NewScanner(pr)
		scanner.Buffer(make([]byte, 0, InitScannerBufferSize), MaxScannerBufferSize)
		for chunk, chunkSize := range ScannerToken(scanner) {
			size += chunkSize
			once.Do(func() {
				firstChunkTime = time.Since(start)
			})

			if bytes.HasPrefix(chunk, sseEventColon) {
				continue
			}

			var payload []byte
			if after, ok := bytes.CutPrefix(chunk, sseDataPrefix); ok {
				payload = after
			} else if bytes.HasPrefix(chunk, sseJSONObject) || bytes.HasPrefix(chunk, sseJSONArray) {
				payload = chunk
			} else {
				continue
			}
			if len(payload) == 0 {
				continue
			}
			if bytes.Equal(payload, sseDoneFrame) {
				break
			}

			// 流式过程中错误
			if bytes.Contains(payload, sseErrorKey) {
				if errStr := gjson.GetBytes(payload, "error"); errStr.Exists() {
					return nil, nil, errors.New(errStr.String())
				}
			}

			if keepOutput {
				collector.Add(payload)
			}
			if bytes.Contains(payload, sseUsageMetaKey) {
				usageMetadata := gjson.GetBytes(payload, "usageMetadata")
				if usageMetadata.Exists() && usageMetadata.Get("totalTokenCount").Int() != 0 {
					usageStr = usageMetadata.String()
				}
			}
		}
		if err := scanner.Err(); err != nil {
			return nil, nil, err
		}
		if keepOutput {
			output.OfStringArray = collector.Strings()
		}
	}

	var usage models.Usage
	usageMetadata := gjson.Parse(usageStr)
	if usageMetadata.Exists() {
		usage.PromptTokens = usageMetadata.Get("promptTokenCount").Int()
		usage.CompletionTokens = usageMetadata.Get("candidatesTokenCount").Int() + usageMetadata.Get("thoughtsTokenCount").Int()
		usage.TotalTokens = usageMetadata.Get("totalTokenCount").Int()
		if usage.TotalTokens == 0 {
			usage.TotalTokens = usage.PromptTokens + usage.CompletionTokens
		}
	}

	chunkTime := time.Since(start) - firstChunkTime

	return &models.ChatLog{
		FirstChunkTime: firstChunkTime,
		ChunkTime:      chunkTime,
		Usage:          usage,
		Tps:            float64(usage.CompletionTokens) / time.Since(start).Seconds(),
		Size:           size,
	}, &output, nil
}

// ScannerToken 逐行给出扫描结果与**该行在缓冲区里的字节数**。
//
// 它返回 []byte 而不是 string：bufio.Scanner.Text() 会为每一行复制一份字符串，
// 而流式响应一个 chunk 就是一行——2000 个 chunk 的响应因此多出 2000 次分配
// （实测 ~1 alloc/chunk）。代价是**返回值只在下一次 Scan 之前有效**：需要留存
// 的地方必须自己转成 string（见各 Processer 里的 append）。
//
// 以 : 开头的注释行直接跳过。不跳的话上游的心跳会成为"第一个 chunk"：首字时延
// 被记成心跳到达的时刻（而不是第一个 token），注释本身还会混进日志的输出里。
func ScannerToken(reader *bufio.Scanner) iter.Seq2[[]byte, int] {
	return func(yield func([]byte, int) bool) {
		for reader.Scan() {
			chunk := reader.Bytes()
			if len(chunk) == 0 || chunk[0] == sseCommentPrefix {
				continue
			}
			if !yield(chunk, len(chunk)) {
				return
			}
		}
	}
}

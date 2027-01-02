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
	"time"

	"github.com/atopos31/llmio/consts"
	"github.com/atopos31/llmio/models"
	"github.com/tidwall/gjson"
)

const (
	InitScannerBufferSize = 1024 * 8
	MaxScannerBufferSize  = 1024 * 1024 * 64
)

// Processer 从响应流解析日志行与 token 用量；keepOutput=false（ioLog 关闭）时
// 跳过响应体累积，只保留统计所需的部分。
type Processer func(ctx context.Context, pr io.Reader, stream bool, start time.Time, keepOutput bool) (*models.ChatLog, *models.OutputUnion, error)

// chunkCollector 保留逐块输出契约，所有元素共享底层字符串，避免每块分配。
type chunkCollector struct {
	sb   strings.Builder
	ends []int
}

func (c *chunkCollector) Add(p []byte) {
	c.sb.Write(p)
	c.ends = append(c.ends, c.sb.Len())
}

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

// 非流式响应可能是多行 JSON。超过上限只截断日志，RecordLog 会排空剩余字节。
func readNonStreamBody(r io.Reader) ([]byte, error) {
	var hint int64
	if h, ok := r.(interface{ SizeHint() int64 }); ok {
		hint = h.SizeHint()
	}
	return readAllWithHint(r, hint, MaxScannerBufferSize)
}

func readAllWithHint(r io.Reader, hint int64, limit int) ([]byte, error) {
	r = io.LimitReader(r, int64(limit))
	if hint <= 0 || hint > int64(limit) {
		return io.ReadAll(r)
	}
	// 多留 512 字节，避免恰好读满时为了探测 EOF 再扩容一次。
	buf := make([]byte, int(hint)+512)
	used := 0
	for {
		if used == len(buf) {
			grown := make([]byte, min(2*used, limit+512))
			copy(grown, buf)
			buf = grown
		}
		n, err := r.Read(buf[used:])
		used += n
		if err != nil {
			if errors.Is(err, io.EOF) {
				err = nil
			}
			return buf[:used], err
		}
	}
}

type sizeHintReader struct {
	io.ReadCloser
	hint int64
}

func (r *sizeHintReader) SizeHint() int64 { return r.hint }

// WithSizeHint 给日志用的响应流附上长度提示（仅用于预分配）。
func WithSizeHint(r io.ReadCloser, hint int64) io.ReadCloser {
	if hint <= 0 || r == nil {
		return r
	}
	return &sizeHintReader{ReadCloser: r, hint: hint}
}

func ProcesserOpenAI(ctx context.Context, pr io.Reader, stream bool, start time.Time, keepOutput bool) (*models.ChatLog, *models.OutputUnion, error) {
	return processResponse(consts.StyleOpenAI, pr, stream, start, keepOutput)
}

func ProcesserOpenAiRes(ctx context.Context, pr io.Reader, stream bool, start time.Time, keepOutput bool) (*models.ChatLog, *models.OutputUnion, error) {
	return processResponse(consts.StyleOpenAIRes, pr, stream, start, keepOutput)
}

func ProcesserOpenAIDecisions(ctx context.Context, pr io.Reader, stream bool, start time.Time, keepOutput bool) (*models.ChatLog, *models.OutputUnion, error) {
	return processResponse(consts.StyleOpenAIDecisions, pr, stream, start, keepOutput)
}

func ProcesserAnthropic(ctx context.Context, pr io.Reader, stream bool, start time.Time, keepOutput bool) (*models.ChatLog, *models.OutputUnion, error) {
	return processResponse(consts.StyleAnthropic, pr, stream, start, keepOutput)
}

func ProcesserGemini(ctx context.Context, pr io.Reader, stream bool, start time.Time, keepOutput bool) (*models.ChatLog, *models.OutputUnion, error) {
	return processResponse(consts.StyleGemini, pr, stream, start, keepOutput)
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

type responseUsage struct {
	raw       string
	responses responsesMeter
	anthropic AnthropicUsage
}

func processResponse(style consts.Style, r io.Reader, stream bool, start time.Time, keep bool) (*models.ChatLog, *models.OutputUnion, error) {
	var usage responseUsage
	var output models.OutputUnion
	var log models.ChatLog
	var responseErr error
	if !stream {
		body, err := readNonStreamBody(r)
		if err != nil && style == consts.StyleOpenAIRes {
			err = responsesReadError{err}
		}
		if err != nil && !json.Valid(body) {
			return nil, nil, err
		}
		log.FirstChunkTime = time.Since(start)
		log.Size = len(body)
		if keep && err == nil {
			output.OfString = string(body)
		}
		key := "usage"
		if style == consts.StyleGemini {
			key = "usageMetadata"
		}
		snapshot := gjson.GetBytes(body, key)
		if err != nil && !snapshot.IsObject() {
			return nil, nil, err
		}
		responseErr = err
		if style == consts.StyleOpenAIRes {
			usage.responses.update(snapshot)
			if responseErr == nil {
				_, responseErr = responsesTerminal("", body, "status")
			}
		} else {
			usage.raw = snapshot.String()
		}
	} else {
		var chunks chunkCollector
		scanner := bufio.NewScanner(r)
		scanner.Buffer(make([]byte, InitScannerBufferSize), MaxScannerBufferSize)
		if style == consts.StyleOpenAIRes {
			usage.responses.terminal = "unconfirmed"
		}
		awaitingDone := style == consts.StyleOpenAI
		for event, data := range responseFrames(scanner, style, start, &log) {
			if awaitingDone && string(data) == "[DONE]" {
				awaitingDone = false
				break
			}
			responseErr = usage.consume(style, event, data)
			if keep && (responseErr == nil || style == consts.StyleOpenAIRes) {
				chunks.Add(data)
			}
			if responseErr != nil {
				break
			}
		}
		if err := scanner.Err(); err != nil {
			switch style {
			case consts.StyleOpenAIRes:
				responseErr = responsesReadError{err}
			case consts.StyleOpenAI:
				responseErr = err
			default:
				return nil, nil, err
			}
		} else if awaitingDone && responseErr == nil {
			responseErr = errors.New("chat stream ended before [DONE]")
		}
		if responseErr != nil && usage.raw == "" && usage.anthropic == (AnthropicUsage{}) && style != consts.StyleOpenAIRes {
			return nil, nil, responseErr
		}
		output.OfStringArray = chunks.Strings()
	}

	tokens, err := usage.tokens(style)
	if err != nil {
		if responseErr != nil {
			return nil, nil, responseErr
		}
		return nil, nil, err
	}
	if tokens.TotalTokens == 0 {
		tokens.TotalTokens = tokens.PromptTokens + tokens.CompletionTokens
	}
	elapsed := time.Since(start)
	log.ChunkTime = elapsed - log.FirstChunkTime
	log.Tps = float64(tokens.CompletionTokens) / elapsed.Seconds()
	log.Usage = tokens
	return &log, &output, responseErr
}

func responseFrames(scanner *bufio.Scanner, style consts.Style, start time.Time, log *models.ChatLog) iter.Seq2[string, []byte] {
	return func(yield func(string, []byte) bool) {
		var event string
		eventPrefix, dataPrefix := []byte("event:"), []byte("data:")
		for line, n := range ScannerToken(scanner) {
			if log.Size == 0 {
				log.FirstChunkTime = time.Since(start)
			}
			log.Size += n
			if name, ok := bytes.CutPrefix(line, eventPrefix); ok {
				event = sseEventName(bytes.TrimSpace(name))
				continue
			}
			data, ok := bytes.CutPrefix(line, dataPrefix)
			if !ok {
				if style == consts.StyleAnthropic || (line[0] != '{' && line[0] != '[') {
					continue
				}
				data = line
			} else if style == consts.StyleOpenAI || style == consts.StyleOpenAIRes {
				data = bytes.TrimSpace(data)
			} else {
				data = bytes.TrimPrefix(data, []byte(" "))
			}
			if len(data) == 0 && style != consts.StyleAnthropic {
				continue
			}
			if string(data) == "[DONE]" {
				switch style {
				case consts.StyleOpenAIRes:
					// A truncated Responses stream may still be followed by an error event.
					continue
				case consts.StyleGemini:
					return
				}
			}
			if !yield(event, data) {
				return
			}
			if style == consts.StyleOpenAIRes || style == consts.StyleAnthropic {
				event = ""
			}
		}
	}
}

// 只保留影响用量或失败判断的事件名，不能跨 Scan 持有扫描缓冲。
func sseEventName(b []byte) string {
	switch string(b) {
	case "message_start":
		return "message_start"
	case "message_delta":
		return "message_delta"
	case "response.completed":
		return "response.completed"
	case "response.incomplete":
		return "response.incomplete"
	case "response.failed":
		return "response.failed"
	case "error":
		return "error"
	}
	return ""
}

func (u *responseUsage) consume(style consts.Style, event string, data []byte) error {
	switch style {
	case consts.StyleAnthropic:
		typ := gjson.GetBytes(data, "type").String()
		if event == "error" || typ == "error" {
			return errors.New("upstream error")
		}
		if event == "" {
			event = typ
		}
		// Absent fields retain the previous snapshot; explicit zeros replace them.
		switch event {
		case "message_start":
			return decodeUsage(gjson.GetBytes(data, "message.usage").String(), &u.anthropic)
		case "message_delta":
			return decodeUsage(gjson.GetBytes(data, "usage").String(), &u.anthropic)
		}
	case consts.StyleGemini:
		if bytes.Contains(data, []byte(`"error"`)) {
			if e := gjson.GetBytes(data, "error"); e.Type != gjson.Null {
				return errors.New("upstream error")
			}
		}
		if bytes.Contains(data, []byte(`"usageMetadata"`)) {
			if v := gjson.GetBytes(data, "usageMetadata"); v.Get("totalTokenCount").Int() != 0 {
				u.raw = v.String()
			}
		}
	case consts.StyleOpenAIRes:
		if !gjson.ValidBytes(data) {
			if event != "error" && event != "response.failed" {
				return nil
			}
			data = nil
		}
		if bytes.Contains(data, []byte(`"usage"`)) {
			v := gjson.GetBytes(data, "response.usage")
			if v.Type == gjson.Null {
				v = gjson.GetBytes(data, "usage")
			}
			u.responses.update(v)
		}
		terminal, err := responsesTerminal(event, data, "response.status")
		if terminal != "" {
			u.responses.terminal = terminal
		}
		return err
	default:
		if bytes.Contains(data, []byte(`"usage"`)) {
			v := gjson.GetBytes(data, "usage")
			if v.IsObject() && (v.Get("total_tokens").Exists() || v.Get("prompt_tokens").Exists() || v.Get("completion_tokens").Exists()) {
				u.raw = v.String()
			}
		}
		if event == "error" || event == "response.failed" {
			return errors.New("upstream error")
		}
		if bytes.Contains(data, []byte(`"error"`)) {
			if e := gjson.GetBytes(data, "error"); e.Type != gjson.Null {
				return errors.New("upstream error")
			}
			if typ := gjson.GetBytes(data, "type").String(); typ == "error" || typ == "response.failed" {
				return errors.New("upstream error")
			}
		}
		if bytes.Contains(data, []byte(`"response.failed"`)) && gjson.GetBytes(data, "type").String() == "response.failed" {
			return errors.New("upstream response failed")
		}
	}
	return nil
}

type responsesReadError struct{ cause error }

func (e responsesReadError) Error() string { return "upstream response read failed" }
func (e responsesReadError) Unwrap() error { return e.cause }

func responsesTerminal(event string, data []byte, statusPath string) (string, error) {
	typ := gjson.GetBytes(data, "type").String()
	status := gjson.GetBytes(data, statusPath).String()
	switch {
	case event == "response.failed" || typ == "response.failed" || status == "failed":
		return "failed", errors.New("upstream response failed")
	case event == "error" || typ == "error" || gjson.GetBytes(data, "error").IsObject():
		return "failed", errors.New("upstream error")
	case event == "response.incomplete" || typ == "response.incomplete" || status == "incomplete":
		return "incomplete", nil
	case event == "response.completed" || typ == "response.completed" || status == "completed":
		return "completed", nil
	}
	return "", nil
}

func decodeUsage(raw string, dst any) error {
	if data := []byte(raw); json.Valid(data) {
		return json.Unmarshal(data, dst)
	}
	return nil
}

func (u *responseUsage) tokens(style consts.Style) (models.Usage, error) {
	var tokens models.Usage
	switch style {
	case consts.StyleOpenAIRes:
		tokens = subscriptionUsage(u.responses.usage.Aggregate())
		tokens.PromptTokensDetails.StreamTerminal = u.responses.terminal
		tokens.PromptTokensDetails.CacheInvalid = u.responses.cacheInvalid
	case consts.StyleOpenAIDecisions:
		var v OpenAIResUsage
		if err := decodeUsage(u.raw, &v); err != nil {
			return tokens, err
		}
		tokens.PromptTokens = v.InputTokens
		tokens.CompletionTokens = v.OutputTokens
		tokens.TotalTokens = v.TotalTokens
		tokens.PromptTokensDetails.CachedTokens = v.InputTokensDetails.CachedTokens
	case consts.StyleAnthropic:
		v := &u.anthropic
		if err := decodeUsage(u.raw, v); err != nil {
			return tokens, err
		}
		tokens.PromptTokens = v.InputTokens + v.CacheCreationInputTokens + v.CacheReadInputTokens
		tokens.CompletionTokens = v.OutputTokens
		tokens.PromptTokensDetails.CachedTokens = v.CacheReadInputTokens
	case consts.StyleGemini:
		v := gjson.Parse(u.raw)
		tokens.PromptTokens = v.Get("promptTokenCount").Int()
		tokens.CompletionTokens = v.Get("candidatesTokenCount").Int() + v.Get("thoughtsTokenCount").Int()
		tokens.TotalTokens = v.Get("totalTokenCount").Int()
	default:
		var v struct {
			PromptTokens        int64 `json:"prompt_tokens"`
			CompletionTokens    int64 `json:"completion_tokens"`
			TotalTokens         int64 `json:"total_tokens"`
			PromptTokensDetails struct {
				CachedTokens    int64 `json:"cached_tokens"`
				AudioTokens     int64 `json:"audio_tokens"`
				CacheUnreported bool  `json:"cache_unreported"`
			} `json:"prompt_tokens_details"`
		}
		if err := decodeUsage(u.raw, &v); err != nil {
			return tokens, err
		}
		tokens.PromptTokens = v.PromptTokens
		tokens.CompletionTokens = v.CompletionTokens
		tokens.TotalTokens = v.TotalTokens
		tokens.PromptTokensDetails.CachedTokens = v.PromptTokensDetails.CachedTokens
		tokens.PromptTokensDetails.AudioTokens = v.PromptTokensDetails.AudioTokens
		tokens.PromptTokensDetails.CacheUnreported = v.PromptTokensDetails.CacheUnreported
	}
	return tokens, nil
}

// ScannerToken 跳过空行和心跳，以免污染首字时延和 Size。返回值只在下一次 Scan 之前有效。
func ScannerToken(reader *bufio.Scanner) iter.Seq2[[]byte, int] {
	return func(yield func([]byte, int) bool) {
		for reader.Scan() {
			chunk := reader.Bytes()
			if len(chunk) == 0 || chunk[0] == ':' {
				continue
			}
			if !yield(chunk, len(chunk)) {
				return
			}
		}
	}
}

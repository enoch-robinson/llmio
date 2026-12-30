package service

import (
	"context"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/atopos31/llmio/bridge"
	"github.com/atopos31/llmio/internal/planbridge"
	"github.com/atopos31/llmio/models"
)

func usageStream(start string, deltas ...string) string {
	var s strings.Builder
	fmt.Fprintf(&s, "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_test\",\"model\":\"test\",\"usage\":%s}}\n\n", start)
	for i, usage := range deltas {
		stop := "null"
		if i == len(deltas)-1 {
			stop = `"end_turn"`
		}
		fmt.Fprintf(&s, "event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":%s},\"usage\":%s}\n\n", stop, usage)
	}
	s.WriteString("event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n")
	return s.String()
}

func wantUsage(prompt, completion, cached int64) models.Usage {
	return models.Usage{PromptTokens: prompt, CompletionTokens: completion, TotalTokens: prompt + completion,
		PromptTokensDetails: models.PromptTokensDetails{CachedTokens: cached}}
}

func wantResponsesUsage(prompt, completion int64) models.Usage {
	want := wantUsage(prompt, completion, 0)
	want.PromptTokensDetails.CacheUnreported = true
	return want
}

func checkUsage(t *testing.T, processor Processer, body string, stream bool, want models.Usage) {
	t.Helper()
	log, output, err := processor(context.Background(), strings.NewReader(body), stream, time.Now(), true)
	requireNoError(t, err)
	if log == nil || output == nil {
		t.Fatal("missing log or output")
	}
	if !reflect.DeepEqual(log.Usage, want) {
		t.Fatalf("usage = %+v; want %+v", log.Usage, want)
	}
	if !stream && output.OfString != body {
		t.Fatal("non-streaming response was changed")
	}
	if stream {
		var payloads []string
		for _, line := range strings.Split(body, "\n") {
			if data, ok := strings.CutPrefix(line, "data: "); ok && data != "[DONE]" {
				payloads = append(payloads, data)
			}
		}
		if !slices.Equal(output.OfStringArray, payloads) {
			t.Fatal("streaming response payloads were changed")
		}
	}
}

// TestProcesserSkipOutput keepOutput=false 时输出累积被跳过，统计仍照常解析。
func TestProcesserSkipOutput(t *testing.T) {
	for _, tc := range []struct {
		name    string
		process Processer
		stream  bool
		body    string
		want    models.Usage
	}{
		{"anthropic stream", ProcesserAnthropic, true, usageStream(`{"input_tokens":23,"cache_read_input_tokens":7}`, `{"output_tokens":8}`), wantUsage(30, 8, 7)},
		{"openai nonstream", ProcesserOpenAI, false, `{"usage":{"prompt_tokens":23,"completion_tokens":8,"total_tokens":31}}`, wantUsage(23, 8, 0)},
		{"openaires stream", ProcesserOpenAiRes, true, "event: response.completed\ndata: " + `{"response":{"usage":{"input_tokens":9,"output_tokens":3,"total_tokens":12}}}` + "\n\n", wantResponsesUsage(9, 3)},
		{"gemini stream", ProcesserGemini, true, `data: {"candidates":[],"usageMetadata":{"promptTokenCount":5,"candidatesTokenCount":2,"totalTokenCount":7}}` + "\n\n", wantUsage(5, 2, 0)},
		{"openai chunks", ProcesserOpenAI, true, manyChunkStream(200), models.Usage{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			checkSkippedOutput(t, tc.process, tc.body, tc.stream, tc.want)
		})
	}
}

func checkSkippedOutput(t *testing.T, process Processer, body string, stream bool, want models.Usage) {
	t.Helper()
	log, output, err := process(t.Context(), strings.NewReader(body), stream, time.Now(), false)
	requireNoError(t, err)
	if len(output.OfStringArray) != 0 || output.OfString != "" {
		t.Fatalf("keepOutput=false 不应累积输出，实得 %+v", output)
	}
	logEqual(t, "usage", log.Usage, want)
	if log.Size == 0 {
		t.Fatal("keepOutput=false 不该丢掉 size 统计")
	}
}

// BenchmarkProcesserKeepOutput keep 两档的对照，~2MB 流式响应。
func BenchmarkProcesserKeepOutput(b *testing.B) {
	var sb strings.Builder
	chunk := "event: content_block_delta\n" +
		`data: {"type":"content_block_delta","delta":{"type":"text_delta","text":"hello world "}}` + "\n\n"
	for sb.Len() < 2<<20 {
		sb.WriteString(chunk)
	}
	body := sb.String()
	for _, keep := range []bool{true, false} {
		b.Run(map[bool]string{true: "keep", false: "skip"}[keep], func(b *testing.B) {
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				if _, _, err := ProcesserAnthropic(context.Background(), strings.NewReader(body), true, time.Now(), keep); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

func TestProcesserAnthropicUsage(t *testing.T) {
	for _, tc := range []struct {
		name, start string
		deltas      []string
		want        models.Usage
	}{
		{"standard", `{"input_tokens":11,"output_tokens":1}`, []string{`{"output_tokens":8}`}, wantUsage(11, 8, 0)},
		{"cache buckets", `{"input_tokens":11,"cache_creation_input_tokens":5,"cache_read_input_tokens":7,"output_tokens":1}`, []string{`{"output_tokens":8}`}, wantUsage(23, 8, 7)},
		{"cumulative deltas", `{"input_tokens":11,"output_tokens":1}`, []string{`{"output_tokens":3}`, `{"output_tokens":8}`}, wantUsage(11, 8, 0)},
		{"explicit zero overrides", `{"input_tokens":11,"cache_creation_input_tokens":5,"cache_read_input_tokens":7,"output_tokens":1}`, []string{`{"input_tokens":0,"cache_creation_input_tokens":0,"cache_read_input_tokens":0,"output_tokens":0}`}, wantUsage(0, 0, 0)},
		{"full final usage", `{"input_tokens":0,"output_tokens":0}`, []string{`{"input_tokens":11,"cache_creation_input_tokens":5,"cache_read_input_tokens":7,"output_tokens":8}`}, wantUsage(23, 8, 7)},
		{"null final usage", `{"input_tokens":11,"cache_read_input_tokens":7,"output_tokens":1}`, []string{`null`}, wantUsage(18, 1, 7)},
		{"empty final usage", `{"input_tokens":11,"cache_read_input_tokens":7,"output_tokens":1}`, []string{`{}`}, wantUsage(18, 1, 7)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := usageStream(tc.start, tc.deltas...)
			t.Run("native", func(t *testing.T) { checkUsage(t, ProcesserAnthropic, body, true, tc.want) })
			t.Run("bridged", func(t *testing.T) {
				converter := bridge.NewAnthropicToOpenAIStream()
				converted, err := converter.Write([]byte(body))
				requireNoError(t, err)
				end, err := converter.Close()
				requireNoError(t, err)
				checkUsage(t, ProcesserOpenAI, string(append(converted, end...)), true, tc.want)
			})
		})
	}
	const response = `{"type":"message","id":"msg_test","model":"test","role":"assistant","content":[],"stop_reason":"end_turn","usage":{"input_tokens":11,"cache_creation_input_tokens":5,"cache_read_input_tokens":7,"output_tokens":8}}`
	t.Run("nonstream native", func(t *testing.T) { checkUsage(t, ProcesserAnthropic, response, false, wantUsage(23, 8, 7)) })
	t.Run("nonstream bridged", func(t *testing.T) {
		body, _, err := bridge.AnthropicResponseToOpenAI([]byte(response))
		requireNoError(t, err)
		checkUsage(t, ProcesserOpenAI, string(body), false, wantUsage(23, 8, 7))
	})
}

func TestProcesserOpenAiResCacheUsage(t *testing.T) {
	for _, tc := range []struct {
		name, details string
		want          models.PromptTokensDetails
	}{
		{"missing", "", models.PromptTokensDetails{CacheUnreported: true}},
		{"null", `null`, models.PromptTokensDetails{CacheUnreported: true}},
		{"empty", `{}`, models.PromptTokensDetails{CacheUnreported: true}},
		{"wrong shape", `false`, models.PromptTokensDetails{CacheUnreported: true}},
		{"null counters", `{"cached_tokens":null,"cache_write_tokens":null,"cache_write_tokens_details":{}}`, models.PromptTokensDetails{CacheUnreported: true}},
		{"zero", `{"cached_tokens":0,"cache_write_tokens":0}`, models.PromptTokensDetails{CacheWriteTokens: new(int64(0))}},
		{"read and write", `{"cached_tokens":7,"cache_write_tokens":4,"cache_write_tokens_details":{"ttl_30m_tokens":4,"ttl_12h_tokens":0}}`, models.PromptTokensDetails{
			CachedTokens: 7, CacheWriteTokens: new(int64(4)), CacheWriteTokensDetails: &planbridge.CacheWriteTokensDetails{TTL30mTokens: new(int64(4)), TTL12hTokens: new(int64(0))},
		}},
		{"invalid read", `{"cached_tokens":"0","cache_write_tokens":3,"cache_write_tokens_details":false}`, models.PromptTokensDetails{CacheUnreported: true, CacheWriteTokens: new(int64(3))}},
		{"partial ttl", `{"cached_tokens":-1,"cache_write_tokens":1.5,"cache_write_tokens_details":{"ttl_30m_tokens":9223372036854775808,"ttl_12h_tokens":2}}`, models.PromptTokensDetails{
			CacheUnreported: true, CacheWriteTokensDetails: &planbridge.CacheWriteTokensDetails{TTL12hTokens: new(int64(2))},
		}},
		{"invalid writes", `{"cached_tokens":1,"cache_write_tokens":-1,"cache_write_tokens_details":{"ttl_30m_tokens":null,"ttl_12h_tokens":"bad"},"cache_diagnostic":{"key_present":true}}`, models.PromptTokensDetails{CachedTokens: 1}},
	} {
		fields := `"input_tokens":11,"output_tokens":8,"total_tokens":19`
		if tc.details != "" {
			fields += `,"input_tokens_details":` + tc.details
		}
		body := `{"usage":{` + fields + `}}`
		want := wantUsage(11, 8, 0)
		want.PromptTokensDetails = tc.want
		t.Run(tc.name+"/nonstream", func(t *testing.T) {
			checkUsage(t, ProcesserOpenAiRes, body, false, want)
		})
		t.Run(tc.name+"/stream", func(t *testing.T) {
			checkUsage(t, ProcesserOpenAiRes, `data: {"type":"response.completed","response":`+body+"}\n\n", true, want)
		})
	}
}

func TestProcesserOpenAiResCacheOnly(t *testing.T) {
	const body = `{"usage":{"input_tokens_details":{"cache_write_tokens_details":{"ttl_12h_tokens":0}}}}`
	want := wantResponsesUsage(0, 0)
	want.PromptTokensDetails.CacheWriteTokensDetails = &planbridge.CacheWriteTokensDetails{TTL12hTokens: new(int64(0))}
	checkUsage(t, ProcesserOpenAiRes, `data: {"type":"response.completed","response":`+body+"}\n\n", true, want)
	checkUsage(t, ProcesserOpenAiRes, body, false, want)
}

func TestProcesserOpenAiResCacheSnapshots(t *testing.T) {
	const totals = `data: {"response":{"usage":{"input_tokens":11,"output_tokens":8,"total_tokens":19}}}` + "\n\n"
	const cached = `data: {"type":"response.completed","response":{"usage":{"input_tokens_details":{"cached_tokens":7}}}}` + "\n\n"
	const invalid = `data: {"usage":{"input_tokens_details":{"cached_tokens":"bad"}}}` + "\n\n"
	checkUsage(t, ProcesserOpenAiRes, totals+cached, true, wantUsage(11, 8, 7))
	checkUsage(t, ProcesserOpenAiRes, totals+cached+invalid, true, wantUsage(11, 8, 7))
	checkUsage(t, ProcesserOpenAiRes, cached+totals, true, wantResponsesUsage(11, 8))
}

func TestProcesserOpenAiResPartialCacheSnapshots(t *testing.T) {
	const initial = `data: {"response":{"usage":{"input_tokens":20,"output_tokens":8,"total_tokens":28,"input_tokens_details":{"cached_tokens":7,"cache_write_tokens":5,"cache_write_tokens_details":{"ttl_30m_tokens":3,"ttl_12h_tokens":2}}}}}` + "\n\n"
	frame := func(details string) string {
		return `data: {"usage":{"input_tokens_details":` + details + `}}` + "\n\n"
	}
	for _, tc := range []struct {
		name, updates            string
		read, write, short, long int64
	}{
		{"write only", frame(`{"cache_write_tokens":5}`), 7, 5, 3, 2},
		{"zero read", frame(`{"cached_tokens":0}`), 0, 5, 3, 2},
		{"partial TTLs", frame(`{"cache_write_tokens":6,"cache_write_tokens_details":{"ttl_30m_tokens":6}}`) +
			frame(`{"cache_write_tokens_details":{"ttl_12h_tokens":0}}`), 7, 6, 6, 0},
		{"ignore null and invalid", frame(`{"cached_tokens":null,"cache_write_tokens":"bad","cache_write_tokens_details":{"ttl_30m_tokens":3,"ttl_12h_tokens":-1}}`), 7, 5, 3, 2},
		{"multiple updates", frame(`{"cached_tokens":9}`) + frame(`{"cache_write_tokens":0}`) +
			frame(`{"cache_write_tokens_details":{"ttl_30m_tokens":0,"ttl_12h_tokens":0}}`), 9, 0, 0, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			want := wantUsage(20, 8, tc.read)
			want.PromptTokensDetails.CacheWriteTokens = new(tc.write)
			want.PromptTokensDetails.CacheWriteTokensDetails = &planbridge.CacheWriteTokensDetails{
				TTL30mTokens: new(tc.short), TTL12hTokens: new(tc.long),
			}
			checkUsage(t, ProcesserOpenAiRes, initial+tc.updates, true, want)
		})
	}
}

func TestProcesserDecisionsUsage(t *testing.T) {
	const body = `{"answers":[{"type":"refusal"}],"usage":{"input_tokens":11,"output_tokens":8,"input_tokens_details":{"cache_write_tokens":4}}}`
	checkUsage(t, ProcesserOpenAIDecisions, body, false, wantUsage(11, 8, 0))
	want := wantResponsesUsage(11, 8)
	want.PromptTokensDetails.CacheWriteTokens = new(int64(4))
	checkUsage(t, ProcesserOpenAiRes, body, false, want)
}

func TestProcesserOpenAIIgnoresSubscriptionUsage(t *testing.T) {
	want := wantUsage(11, 8, 3)
	want.PromptTokensDetails.AudioTokens = 2
	want.PromptTokensDetails.CacheUnreported = true
	for name, extra := range map[string]string{
		"diagnostic": `"cache_diagnostic":{"key_present":true}`,
		"writes":     `"cache_write_tokens":5,"cache_write_tokens_details":{"ttl_30m_tokens":5}`,
		"malformed":  `"cache_write_tokens":"bad","cache_write_tokens_details":false`,
	} {
		body := `{"choices":[],"usage":{"prompt_tokens":11,"completion_tokens":8,"total_tokens":19,"prompt_tokens_details":{"cached_tokens":3,"audio_tokens":2,"cache_unreported":true,` + extra + `}}}`
		t.Run(name+"/nonstream", func(t *testing.T) {
			checkUsage(t, ProcesserOpenAI, body, false, want)
		})
		t.Run(name+"/stream", func(t *testing.T) {
			checkUsage(t, ProcesserOpenAI, "data: "+body+"\n\ndata: [DONE]\n\n", true, want)
		})
	}
}

func TestProcesserOpenAIUsage(t *testing.T) {
	for _, tc := range []struct {
		name   string
		usages []string
		want   models.Usage
	}{
		{"final only", []string{`null`, `{"prompt_tokens":11,"completion_tokens":8,"total_tokens":19}`}, wantUsage(11, 8, 0)},
		{"cumulative", []string{`{"prompt_tokens":11,"completion_tokens":3,"total_tokens":14}`, `{"prompt_tokens":11,"completion_tokens":8,"total_tokens":19}`}, wantUsage(11, 8, 0)},
		{"explicit zero final", []string{`{"prompt_tokens":11,"completion_tokens":3,"total_tokens":14}`, `{"prompt_tokens":0,"completion_tokens":0,"total_tokens":0}`}, wantUsage(0, 0, 0)},
		{"null is absent", []string{`{"prompt_tokens":11,"completion_tokens":8,"total_tokens":19}`, `null`}, wantUsage(11, 8, 0)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var body strings.Builder
			for _, usage := range tc.usages {
				fmt.Fprintf(&body, "data: {\"choices\":[],\"usage\":%s}\n\n", usage)
			}
			body.WriteString("data: [DONE]\n\n")
			checkUsage(t, ProcesserOpenAI, body.String(), true, tc.want)
		})
	}
}

// 非流式响应必须整包解析：pretty-print / 多行 JSON 的 usage 在后面的行上，
// 旧实现只读第一行会把它漏成 0；单行大 body 也不该再走 Scanner 的反复扩容。
func TestProcesserNonStreamReadsWholeBody(t *testing.T) {
	openaiPretty := "{\n" +
		`  "id": "chatcmpl-1",` + "\n" +
		`  "choices": [{"index":0,"message":{"role":"assistant","content":"hi"},"finish_reason":"stop"}],` + "\n" +
		`  "usage": {"prompt_tokens":11,"completion_tokens":8,"total_tokens":19}` + "\n" +
		"}\n"
	checkUsage(t, ProcesserOpenAI, openaiPretty, false, wantUsage(11, 8, 0))

	anthropicPretty := "{\n" +
		`  "type": "message",` + "\n" +
		`  "content": [{"type":"text","text":"hi"}],` + "\n" +
		`  "usage": {"input_tokens":11,"cache_creation_input_tokens":5,"cache_read_input_tokens":7,"output_tokens":8}` + "\n" +
		"}\n"
	checkUsage(t, ProcesserAnthropic, anthropicPretty, false, wantUsage(23, 8, 7))

	// ioLog 关闭时不应累积完整响应，但 usage 仍要解析出来。
	checkSkippedOutput(t, ProcesserOpenAI, openaiPretty, false, wantUsage(11, 8, 0))
}

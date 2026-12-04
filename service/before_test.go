package service

import (
	"bytes"
	"testing"

	"github.com/tidwall/gjson"
)

// 流式请求必须带上 stream_options.include_usage（否则上游不回 usage，token 全记 0），
// 但**只该加这一项**：客户端同时设的其它选项（如 include_obfuscation）不能被冲掉。
func TestBeforerOpenAIInjectsIncludeUsageOnly(t *testing.T) {
	cases := []struct {
		name string
		body string
	}{
		{
			name: "没有 stream_options",
			body: `{"model":"gpt-4o","stream":true,"messages":[]}`,
		},
		{
			name: "已有其它选项",
			body: `{"model":"gpt-4o","stream":true,"stream_options":{"include_obfuscation":false},"messages":[]}`,
		},
		{
			name: "已经开着",
			body: `{"model":"gpt-4o","stream":true,"stream_options":{"include_usage":true,"include_obfuscation":false},"messages":[]}`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			before, err := BeforerOpenAI([]byte(tc.body))
			if err != nil {
				t.Fatalf("解析失败：%v", err)
			}
			raw := before.raw
			if got := gjson.GetBytes(raw, "stream_options.include_usage").Bool(); !got {
				t.Fatalf("没有注入 include_usage：%s", raw)
			}
			if bytes.Contains([]byte(tc.body), []byte("include_obfuscation")) {
				if got := gjson.GetBytes(raw, "stream_options.include_obfuscation").Bool(); got {
					t.Fatalf("客户端设的 include_obfuscation=false 被冲掉了：%s", raw)
				}
			}
		})
	}
}

// 非流式请求不该被塞 stream_options：那是流式专用字段，部分上游会直接 400。
func TestBeforerOpenAINoStreamOptionsWhenNotStreaming(t *testing.T) {
	before, err := BeforerOpenAI([]byte(`{"model":"gpt-4o","messages":[]}`))
	if err != nil {
		t.Fatalf("解析失败：%v", err)
	}
	if gjson.GetBytes(before.raw, "stream_options").Exists() {
		t.Fatalf("非流式不该注入 stream_options：%s", before.raw)
	}
}

// 子串预筛只是加速，不能改变 toolCall / structuredOutput / image / session_id
// 的判定：键存在时结果必须与全量解析一致，键缺失时必须落到默认值。
// 这些预筛是每个请求都走的快路径，误判（漏判或误报）会直接选错供应商。
func TestBeforerOpenAIFastPathFlags(t *testing.T) {
	body := `{
		"model": "gpt-4o", "stream": false,
		"tools": [{"type":"function","function":{"name":"f"}}],
		"response_format": {"type":"json_object"},
		"session_id": "sess-1",
		"messages": [
			{"role":"system","content":"x"},
			{"role":"user","content":[{"type":"text","text":"hi"},{"type":"image_url","image_url":{"url":"data:image/png;base64,AA=="}}]}
		]
	}`
	b, err := BeforerOpenAI([]byte(body))
	if err != nil {
		t.Fatalf("解析失败：%v", err)
	}
	if !b.toolCall {
		t.Fatal("tools 非空应判定 toolCall=true")
	}
	if !b.structuredOutput {
		t.Fatal("response_format 存在应判定 structuredOutput=true")
	}
	if !b.image {
		t.Fatal("user 消息含 image_url 应判定 image=true")
	}
	if b.SessionID != "sess-1" {
		t.Fatalf("session_id 应被提取，实得 %q", b.SessionID)
	}
}

// tools 存在但为空数组（或非数组）时的判定必须与旧实现一致：空数组不算
// toolCall；非数组（对象/字符串）在旧实现里 Array() 返回单元素，算 toolCall。
func TestBeforerOpenAIToolsEdgeCases(t *testing.T) {
	cases := []struct {
		name string
		body string
		want bool
	}{
		{"空数组不算", `{"model":"m","tools":[]}`, false},
		{"非空数组算", `{"model":"m","tools":[{"type":"function"}]}`, true},
		{"对象算", `{"model":"m","tools":{"type":"function"}}`, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			b, err := BeforerOpenAI([]byte(tc.body))
			if err != nil {
				t.Fatalf("解析失败：%v", err)
			}
			if b.toolCall != tc.want {
				t.Fatalf("toolCall=%v，期望 %v", b.toolCall, tc.want)
			}
		})
	}
}

// 没有任何能力标记的纯文本请求必须落到默认值（证明预筛没有把 absence 当 presence）。
func TestBeforerOpenAIPlainRequestFlags(t *testing.T) {
	b, err := BeforerOpenAI([]byte(`{"model":"m","messages":[{"role":"user","content":"hi"}]}`))
	if err != nil {
		t.Fatalf("解析失败：%v", err)
	}
	if b.toolCall || b.structuredOutput || b.image || b.SessionID != "" {
		t.Fatalf("纯文本请求不该有任何能力标记：%+v", b)
	}
}

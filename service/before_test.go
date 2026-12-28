package service

import "testing"

func TestBeforeProtocolCapabilities(t *testing.T) {
	gemini := NewBeforerGemini("m", false)
	for _, tc := range []struct {
		name                     string
		parse                    Beforer
		body                     string
		tools, image, structured bool
	}{
		{
			name: "responses", parse: BeforerOpenAIRes,
			body:  `{"model":"m","tools":[{}],"input":[{"role":"user","content":[{"type":"input_image"}]}]}`,
			tools: true, image: true,
		},
		{
			name: "responses schema", parse: BeforerOpenAIRes,
			body: `{"model":"m","text":{"format":{"type":"json_schema"}},
				"input":[{"role":"assistant","content":[{"type":"input_image"}]}]}`,
			structured: true,
		},
		{
			name: "anthropic tools", parse: BeforerAnthropic,
			body:  `{"model":"m","tools":[{}],"messages":[{"role":"user","content":[{"type":"image"}]}]}`,
			tools: true, image: true, structured: true,
		},
		{
			name: "anthropic format", parse: BeforerAnthropic,
			body: `{"model":"m","tools":[],"output_config":{"format":{}},
				"messages":[{"role":"assistant","content":[{"type":"image"}]}]}`,
		},
		{
			name: "gemini mixed parts", parse: gemini,
			body: `{"contents":[{"parts":[{"functionCall":{}},{"file_data":{"mimeType":"image/png"}}]}],
				"generation_config":{"responseJsonSchema":{}}}`,
			tools: true, image: true, structured: true,
		},
		{
			name: "gemini aliases", parse: gemini,
			body: `{"contents":[{"parts":[{"inlineData":{"mime_type":"image/png"}},{"function_response":{}}]}],
				"config":{"response_mime_type":"Application/JSON"}}`,
			tools: true, image: true, structured: true,
		},
		{
			name: "first complete path", parse: BeforerOpenAIRes,
			body:       `{"model":"m","tools":[],"tools":[{}],"text":{"format":{}},"text":{"format":{"type":"json_schema"}}}`,
			structured: true,
		},
		{
			name: "gemini first mime", parse: gemini,
			body: `{"config":{"responseMimeType":"text/plain"},"config":{"responseMimeType":"application/json"}}`,
		},
		{
			name: "gemini escaped tool key", parse: gemini,
			body:  `{"contents":[{"parts":[{"\u0066unctionCall":{}}]}]}`,
			tools: true,
		},
		{
			name: "gemini precedence", parse: gemini,
			body: `{"contents":[{"parts":[{"inlineData":{"mimeType":"text/plain"},"inline_data":{"mime_type":"image/png"}}]}]}`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b, err := tc.parse([]byte(tc.body))
			requireNoError(t, err)
			if b.toolCall != tc.tools || b.image != tc.image || b.structuredOutput != tc.structured {
				t.Fatalf("tools=%t image=%t structured=%t", b.toolCall, b.image, b.structuredOutput)
			}
		})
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

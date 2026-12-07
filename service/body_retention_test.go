package service

import (
	"bytes"
	"testing"
	"unsafe"
)

// pointsInto 报告 s 的底层字节是否落在 body 的区间里。
//
// 这不是为了检查内容，而是钉住一个内存契约：Before.Model / SessionID 若还是
// 请求体的子串，整个 body（最大 32 MB）会被 ChatLog、路由缓存一路带到响应结束，
// ClearRaw 也无法释放。
func pointsInto(s string, body []byte) bool {
	if s == "" || len(body) == 0 {
		return false
	}
	p := uintptr(unsafe.Pointer(unsafe.StringData(s)))
	start := uintptr(unsafe.Pointer(unsafe.SliceData(body)))
	return p >= start && p < start+uintptr(len(body))
}

func TestBeforeFieldsDoNotPinRequestBody(t *testing.T) {
	cases := []struct {
		name    string
		body    []byte
		beforer Beforer
	}{
		{
			name:    "openai",
			body:    []byte(`{"model":"gpt-4o","session_id":"sess-1","messages":[]}`),
			beforer: BeforerOpenAI,
		},
		{
			name:    "openai-res",
			body:    []byte(`{"model":"gpt-4o","session_id":"sess-1","input":[]}`),
			beforer: BeforerOpenAIRes,
		},
		{
			name:    "anthropic",
			body:    []byte(`{"model":"claude","session_id":"sess-1","messages":[]}`),
			beforer: BeforerAnthropic,
		},
		{
			name:    "gemini",
			body:    []byte(`{"session_id":"sess-1","contents":[]}`),
			beforer: NewBeforerGemini("gemini-1.5", false),
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			before, err := tc.beforer(tc.body)
			if err != nil {
				t.Fatal(err)
			}
			if pointsInto(before.Model, tc.body) {
				t.Fatal("Model 仍是请求体的子串，会钉住整个 body")
			}
			if pointsInto(before.SessionID, tc.body) {
				t.Fatal("SessionID 仍是请求体的子串，会钉住整个 body")
			}
			// raw 仍应指向原 body 的内容：ClearRaw/日志路径依赖这个字段。
			if !bytes.Equal(before.raw, tc.body) {
				t.Fatal("raw 内容与请求体不一致")
			}
		})
	}
}

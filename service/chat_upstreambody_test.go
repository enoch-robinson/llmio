package service

import (
	"bytes"
	"testing"

	"github.com/tidwall/gjson"
)

// 没有 session_id 的请求体必须**原样**交给上游：不重编码、不复制。
// 判据取"同一块底层数组"——sjson 一旦被调用就会返回新分配的切片，指针必然变。
func TestBuildUpstreamBodyLeavesBodyUntouchedWithoutSessionID(t *testing.T) {
	raw := []byte(`{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}]}`)
	out, err := buildUpstreamBody(raw, nil)
	if err != nil {
		t.Fatalf("拼装失败：%v", err)
	}
	if !bytes.Equal(out, raw) {
		t.Fatalf("请求体被改了：\n got %s\nwant %s", out, raw)
	}
	if len(out) > 0 && &out[0] != &raw[0] {
		t.Fatal("没有 session_id 却重编码了整个 body（多了一次整包拷贝）")
	}
}

// 有 session_id 时仍然要删干净——那条契约由 chat_test.go 的
// TestBuildUpstreamBodyDeletesSessionID 盯着（含 extra_body 一起验），这里不重复。

func TestBuildUpstreamBodyKnownSkipsSessionScanWhenAbsent(t *testing.T) {
	raw := []byte(`{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}]}`)
	out, err := buildUpstreamBodyKnown(raw, nil, false)
	if err != nil {
		t.Fatalf("拼装失败：%v", err)
	}
	if len(out) > 0 && &out[0] != &raw[0] {
		t.Fatal("hasSessionID=false 却重编码了整个 body")
	}
}

func TestBuildUpstreamBodyKnownDeletesWhenPresent(t *testing.T) {
	raw := []byte(`{"model":"gpt-4o","session_id":"abc","messages":[]}`)
	out, err := buildUpstreamBodyKnown(raw, nil, true)
	if err != nil {
		t.Fatalf("拼装失败：%v", err)
	}
	if gjson.GetBytes(out, "session_id").Exists() {
		t.Fatalf("session_id 没被删掉：%s", out)
	}
}

// Before.hasSessionID 是 buildUpstreamBodyKnown 省掉整包扫描的依据，
// 必须与 gjson.GetBytes(body,"session_id").Exists() 逐例一致。
func TestBeforeParsersTrackSessionIDPresence(t *testing.T) {
	beforers := []struct {
		name    string
		beforer Beforer
	}{
		{"openai", BeforerOpenAI},
		{"openai-res", BeforerOpenAIRes},
		{"anthropic", BeforerAnthropic},
		{"gemini", NewBeforerGemini("m", false)},
	}
	bodies := []string{
		`{"model":"m","session_id":"abc","messages":[]}`,
		`{"model":"m","messages":[]}`,
		`{"model":"m","session_id":null,"messages":[]}`,
		`{"model":"m","session_id":123,"messages":[]}`,
	}
	for _, bf := range beforers {
		for _, raw := range bodies {
			t.Run(bf.name+"/"+raw, func(t *testing.T) {
				before, err := bf.beforer([]byte(raw))
				if err != nil {
					t.Fatal(err)
				}
				want := gjson.GetBytes([]byte(raw), "session_id").Exists()
				if before.hasSessionID != want {
					t.Fatalf("hasSessionID = %v, want %v", before.hasSessionID, want)
				}
			})
		}
	}
}

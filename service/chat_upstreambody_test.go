package service

import (
	"bytes"
	"testing"

	"github.com/tidwall/gjson"
)

// 没有 session_id 的请求体必须**原样**交给上游：不重编码、不复制。
// 判据取"同一块底层数组"——sjson 一旦被调用就会返回新分配的切片，指针必然变。
func checkBodyReuse(t *testing.T, raw, out []byte, err error) {
	t.Helper()
	if err != nil || !bytes.Equal(out, raw) || &out[0] != &raw[0] {
		t.Errorf("请求体应原样复用: body=%s err=%v", out, err)
	}
}

func TestBuildUpstreamBodyLeavesBodyUntouchedWithoutSessionID(t *testing.T) {
	raw := []byte(balanceTestBody)
	out, err := buildUpstreamBody(raw, nil)
	checkBodyReuse(t, raw, out, err)
}

func TestBuildUpstreamBodyKnownSkipsSessionScanWhenAbsent(t *testing.T) {
	raw := []byte(balanceTestBody)
	out, err := buildUpstreamBodyKnown(raw, nil, false)
	checkBodyReuse(t, raw, out, err)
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
				requireNoError(t, err)
				want := gjson.GetBytes([]byte(raw), "session_id").Exists()
				if before.hasSessionID != want {
					t.Fatalf("hasSessionID = %v, want %v", before.hasSessionID, want)
				}
			})
		}
	}
}

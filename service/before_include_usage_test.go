package service

import (
	"encoding/json"
	"testing"

	"github.com/tidwall/gjson"
)

// BeforerOpenAI 现在在"客户端没有 stream_options"时手工在末尾补键，而不是走
// sjson 的整包重编码。这里钉死两件事：
//  1. 补出来的 body 仍是合法 JSON，且 include_usage 确实为 true；
//  2. 客户端已经有 stream_options（且有其它选项）时，不产生重复键、也不冲掉原有选项。
func TestBeforerOpenAIIncludeUsage(t *testing.T) {
	cases := []struct {
		name string
		body string
	}{
		{"普通请求", `{"model":"gpt-4o","stream":true,"messages":[{"role":"user","content":"hi"}]}`},
		{"带前导空白", "\n{\"model\":\"gpt-4o\",\"stream\":true,\"messages\":[]}"},
		{"带尾随空白", `{"model":"gpt-4o","stream":true,"messages":[]} ` + "\n"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			before, err := BeforerOpenAI([]byte(tc.body))
			if err != nil {
				t.Fatalf("BeforerOpenAI: %v", err)
			}
			if !before.Stream {
				t.Fatal("stream 应当为 true")
			}
			if !json.Valid(before.raw) {
				t.Fatalf("改写后的 body 不是合法 JSON: %q", before.raw)
			}
			if got := gjson.GetBytes(before.raw, "stream_options.include_usage").Bool(); !got {
				t.Fatalf("include_usage 未生效: %q", before.raw)
			}
			// 原有的字段不能被弄丢
			if got := gjson.GetBytes(before.raw, "model").String(); got != "gpt-4o" {
				t.Fatalf("model 丢了: %q", before.raw)
			}
		})
	}

	t.Run("已有 stream_options 不重复", func(t *testing.T) {
		body := `{"model":"m","stream":true,"stream_options":{"include_obfuscation":true},"messages":[]}`
		before, err := BeforerOpenAI([]byte(body))
		if err != nil {
			t.Fatalf("BeforerOpenAI: %v", err)
		}
		if n := bytesCountKey(before.raw, `"stream_options"`); n != 1 {
			t.Fatalf("stream_options 出现了 %d 次（应为 1）: %q", n, before.raw)
		}
		if !gjson.GetBytes(before.raw, "stream_options.include_usage").Bool() {
			t.Fatalf("include_usage 未生效: %q", before.raw)
		}
		if !gjson.GetBytes(before.raw, "stream_options.include_obfuscation").Bool() {
			t.Fatalf("原有 include_obfuscation 被冲掉: %q", before.raw)
		}
	})

	t.Run("非流式不改写", func(t *testing.T) {
		body := `{"model":"m","messages":[]}`
		before, err := BeforerOpenAI([]byte(body))
		if err != nil {
			t.Fatalf("BeforerOpenAI: %v", err)
		}
		if string(before.raw) != body {
			t.Fatalf("非流式请求不该被改写: %q", before.raw)
		}
	})
}

func bytesCountKey(b []byte, key string) int {
	n := 0
	for i := 0; i+len(key) <= len(b); i++ {
		if string(b[i:i+len(key)]) == key {
			n++
		}
	}
	return n
}

package service

import (
	"encoding/json"
	"testing"

	"github.com/atopos31/llmio/privacy"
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

// 即使预处理时策略尚未启用，后续隐私校验仍可能读取原始请求。
func TestBeforerOpenAIPreservesOriginal(t *testing.T) {
	body := `{"model":"m","stream":true,"messages":[]}`
	buf := make([]byte, len(body), len(body)+64)
	copy(buf, body)
	original := buf[:len(body)]

	before, err := BeforerOpenAI(buf)
	if err != nil {
		t.Fatalf("BeforerOpenAI: %v", err)
	}
	if string(buf[:len(body)]) != body || !json.Valid(buf[:len(body)]) {
		t.Fatalf("原始请求体被原地改写: %q", buf[:len(body)])
	}
	if !json.Valid(before.raw) || !gjson.GetBytes(before.raw, "stream_options.include_usage").Bool() {
		t.Fatalf("改写后的 body 无效: %q", before.raw)
	}
	if !privacy.UnambiguousModel(original, "m") {
		t.Fatal("未篡改的原始请求体应通过模型唯一性校验")
	}

	dup := []byte(`{"model":"m","model":"m","stream":true,"messages":[]}`)
	dbuf := make([]byte, len(dup), len(dup)+64)
	copy(dbuf, dup)
	if _, err := BeforerOpenAI(dbuf); err != nil {
		t.Fatalf("BeforerOpenAI duplicate: %v", err)
	}
	if privacy.UnambiguousModel(dbuf[:len(dup)], "m") {
		t.Fatal("重复 model 键仍必须被判定为不明确")
	}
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

// appendStreamOptions 有两条路径：容量够时原地插入，不够时重新分配。
// 两条路径必须逐字节产出同一份合法 JSON；原地路径还要求返回的切片仍指向入参。
func TestAppendStreamOptionsBothPaths(t *testing.T) {
	cases := []struct {
		name string
		body string
		want string
	}{
		{"无尾部空白", `{"model":"m"}`, `{"model":"m","stream_options":{"include_usage":true}}`},
		{"有尾部空白", "{\"model\":\"m\"} \n\t", "{\"model\":\"m\",\"stream_options\":{\"include_usage\":true}} \n\t"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// 无余量：走重新分配分支，且不得改动入参。
			noRoom := []byte(tc.body)
			got := appendStreamOptions(noRoom)
			if string(got) != tc.want {
				t.Fatalf("分配分支: %q, want %q", got, tc.want)
			}
			if string(noRoom) != tc.body {
				t.Fatalf("分配分支不该改动入参: %q", noRoom)
			}
			if !json.Valid(got) {
				t.Fatalf("分配分支输出不是合法 JSON: %q", got)
			}

			// 有余量：走原地分支，结果必须与分配分支逐字节相同。
			room := make([]byte, len(tc.body), len(tc.body)+64)
			copy(room, tc.body)
			got = appendStreamOptions(room)
			if string(got) != tc.want {
				t.Fatalf("原地分支: %q, want %q", got, tc.want)
			}
			if &got[0] != &room[0] {
				t.Fatal("有余量却重新分配了")
			}
			if !json.Valid(got) {
				t.Fatalf("原地分支输出不是合法 JSON: %q", got)
			}
		})
	}

	if got := appendStreamOptions([]byte(`{}`)); got != nil {
		t.Fatalf("空对象应返回 nil: %q", got)
	}
	if got := appendStreamOptions([]byte("{  \n\t}")); got != nil {
		t.Fatalf("带空白的空对象应返回 nil: %q", got)
	}
	if got := appendStreamOptions([]byte(`[1,2]`)); got != nil {
		t.Fatalf("非对象应返回 nil: %q", got)
	}
}

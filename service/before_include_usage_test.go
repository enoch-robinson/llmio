package service

import (
	"bytes"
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
		{"没有 stream_options", `{"model":"gpt-4o","stream":true,"messages":[]}`},
		{"已有其它选项", `{"model":"gpt-4o","stream":true,"stream_options":{"include_obfuscation":false},"messages":[]}`},
		{"已经开着", `{"model":"gpt-4o","stream":true,"stream_options":{"include_usage":true,"include_obfuscation":false},"messages":[]}`},
		{"已有 stream_options 不重复", `{"model":"m","stream":true,"stream_options":{"include_obfuscation":true},"messages":[]}`},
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
			if bytes.Count(before.raw, []byte(`"stream_options"`)) != 1 {
				t.Fatalf("stream_options 重复: %q", before.raw)
			}
			if before.clientUsage != gjson.Get(tc.body, "stream_options.include_usage").Bool() {
				t.Fatal("客户端用量偏好被覆盖")
			}
			for _, path := range []string{"model", "stream_options.include_obfuscation"} {
				if gjson.GetBytes(before.raw, path).Raw != gjson.Get(tc.body, path).Raw {
					t.Fatalf("%s 被改写: %q", path, before.raw)
				}
			}
		})
	}

	for _, body := range []string{`{"model":"m","messages":[]}`, `{"model":"gpt-4o","messages":[]}`} {
		before, err := BeforerOpenAI([]byte(body))
		if err != nil {
			t.Fatalf("BeforerOpenAI: %v", err)
		}
		if string(before.raw) != body || gjson.GetBytes(before.raw, "stream_options").Exists() {
			t.Fatalf("非流式请求不该被改写: %q", before.raw)
		}
	}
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
			for _, spare := range []int{0, 64} {
				buf := make([]byte, len(tc.body), len(tc.body)+spare)
				copy(buf, tc.body)
				got := appendStreamOptions(buf)
				if string(got) != tc.want || !json.Valid(got) {
					t.Fatalf("余量 %d: %q, want %q", spare, got, tc.want)
				}
				if spare == 0 && string(buf) != tc.body {
					t.Fatalf("分配分支不该改动入参: %q", buf)
				}
				if spare > 0 && &got[0] != &buf[0] {
					t.Fatal("有余量却重新分配了")
				}
			}
		})
	}

	for _, body := range []string{`{}`, "{  \n\t}", `[1,2]`} {
		if got := appendStreamOptions([]byte(body)); got != nil {
			t.Fatalf("%q 应返回 nil: %q", body, got)
		}
	}
}

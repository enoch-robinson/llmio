package bridge

import (
	"bytes"
	"encoding/json"
	"testing"
)

// appendJSONString 必须与 encoding/json（escapeHTML=true）逐字节一致。
//
// 流式互转的热路径不再走 json.Marshal，而是手工拼 JSON；只要有一处转义规则
// 与 encoding/json 不同，客户端看到的文本就会变。这里用表驱动钉死。
func TestAppendJSONStringMatchesEncodingJSON(t *testing.T) {
	cases := []string{
		"",
		"plain ascii",
		"中文与 emoji 🚀",
		`quote " backslash \ slash /`,
		"control \x00 \x01 \x07 \b \f \n \r \t \x1f",
		"html <script> & </script>",
		"line sep \u2028 paragraph \u2029",
		"del \x7f",
		"invalid utf8 \xff\xfe end",
		"mixed 中文 <&> \"q\" \n \u2028 🚀",
	}
	for _, in := range cases {
		want, err := json.Marshal(in)
		if err != nil {
			t.Fatalf("json.Marshal(%q): %v", in, err)
		}
		got := appendJSONString(nil, in)
		if !bytes.Equal(got, want) {
			t.Errorf("不一致 for %q\n want: %q\n  got: %q", in, want, got)
		}
	}
}

// 复用同一个目标切片时也不能出错（热路径就是这么用的）。
func TestAppendJSONStringReuse(t *testing.T) {
	buf := make([]byte, 0, 64)
	for _, in := range []string{"a", "中", `"x"`, "<&>"} {
		buf = buf[:0]
		buf = appendJSONString(buf, in)
		want, _ := json.Marshal(in)
		if !bytes.Equal(buf, want) {
			t.Errorf("复用后不一致 for %q: %q != %q", in, buf, want)
		}
	}
}

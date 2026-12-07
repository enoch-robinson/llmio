package providers

import (
	"bytes"
	"io"
	"testing"

	"github.com/tidwall/gjson"
)

// setModelIfChanged 的契约：值已经相同就**原样返回同一块内存**；
// 其余情况与 sjson.SetBytes 的结果一致。
func TestSetModelIfChanged(t *testing.T) {
	t.Run("相同模型不重编码", func(t *testing.T) {
		raw := []byte(`{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}]}`)
		got, err := setModelIfChanged(raw, "gpt-4o")
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(got, raw) {
			t.Fatalf("body 被改了: %s", got)
		}
		if len(got) > 0 && &got[0] != &raw[0] {
			t.Fatal("值相同却重建了整个 body")
		}
	})

	t.Run("转义写法解码后相同也不重编码", func(t *testing.T) {
		// \u0067pt-4o 解码后就是 gpt-4o：语义相同，跳过重编码不改变行为。
		raw := []byte(`{"model":"\u0067pt-4o"}`)
		got, err := setModelIfChanged(raw, "gpt-4o")
		if err != nil {
			t.Fatal(err)
		}
		if len(got) > 0 && &got[0] != &raw[0] {
			t.Fatal("语义相同的 model 被重编码了")
		}
	})

	t.Run("不同模型按 sjson 语义更新", func(t *testing.T) {
		raw := []byte(`{"model":"local","messages":[]}`)
		got, err := setModelIfChanged(raw, "upstream-model")
		if err != nil {
			t.Fatal(err)
		}
		if gjson.GetBytes(got, "model").String() != "upstream-model" {
			t.Fatalf("model = %q", gjson.GetBytes(got, "model").String())
		}
		if gjson.GetBytes(got, "messages").Get("#").Int() != 0 {
			t.Fatalf("其他字段被破坏: %s", got)
		}
	})

	t.Run("缺少 model 时补上", func(t *testing.T) {
		got, err := setModelIfChanged([]byte(`{"messages":[]}`), "m")
		if err != nil {
			t.Fatal(err)
		}
		if gjson.GetBytes(got, "model").String() != "m" {
			t.Fatalf("body = %s", got)
		}
	})

	t.Run("非字符串 model 走旧路径", func(t *testing.T) {
		got, err := setModelIfChanged([]byte(`{"model":123}`), "m")
		if err != nil {
			t.Fatal(err)
		}
		if gjson.GetBytes(got, "model").String() != "m" {
			t.Fatalf("body = %s", got)
		}
	})
}

// modelBody 是 BuildReq 真正使用的零拷贝视图：内容必须与 sjson 等价，
// 长度必须与 Body 实际字节数一致，并且绝不能改动客户端原始 body。
func TestModelBody(t *testing.T) {
	raw := []byte(`{"model":"local","messages":[{"role":"user","content":"hi"}],"stream":true}`)

	cases := []struct {
		name  string
		body  []byte
		model string
	}{
		{name: "相同模型", body: raw, model: "local"},
		{name: "更短的新模型", body: raw, model: "m"},
		{name: "更长的新模型", body: raw, model: "upstream-model"},
		{name: "转义写法", body: []byte(`{"model":"\u0067pt-4o","messages":[]}`), model: "m"},
		{name: "缺少 model", body: []byte(`{"messages":[]}`), model: "m"},
		{name: "非字符串 model", body: []byte(`{"model":123}`), model: "m"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			before := append([]byte(nil), tc.body...)
			r, n, getBody, err := modelBody(tc.body, tc.model)
			if err != nil {
				t.Fatal(err)
			}
			got, err := io.ReadAll(r)
			if err != nil {
				t.Fatal(err)
			}
			if int64(len(got)) != n {
				t.Fatalf("ContentLength=%d, body=%d", n, len(got))
			}
			if gjson.GetBytes(got, "model").String() != tc.model {
				t.Fatalf("model=%q body=%s", gjson.GetBytes(got, "model").String(), got)
			}
			if gjson.GetBytes(got, "messages").Exists() != gjson.GetBytes(tc.body, "messages").Exists() {
				t.Fatalf("messages 丢失: %s", got)
			}
			if !bytes.Equal(tc.body, before) {
				t.Fatalf("modelBody 改动了原始 body: %s", tc.body)
			}

			replay, err := getBody()
			if err != nil {
				t.Fatal(err)
			}
			got2, err := io.ReadAll(replay)
			if err != nil {
				t.Fatal(err)
			}
			_ = replay.Close()
			if !bytes.Equal(got2, got) {
				t.Fatalf("GetBody 重放不一致: %s vs %s", got2, got)
			}
		})
	}
}

// segmentedReader 必须能跨段、按任意小缓冲区读取。
func TestSegmentedReaderTinyBuffer(t *testing.T) {
	r := &segmentedReader{segments: [3][]byte{[]byte("ab"), []byte(""), []byte("cdef")}}
	var out []byte
	buf := make([]byte, 1)
	for {
		n, err := r.Read(buf)
		out = append(out, buf[:n]...)
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	if string(out) != "abcdef" {
		t.Fatalf("got %q", out)
	}
}

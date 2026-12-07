package providers

import (
	"bytes"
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

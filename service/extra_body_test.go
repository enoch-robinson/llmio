package service

import (
	"bytes"
	"encoding/json"
	"testing"
)

func decodeObject(t *testing.T, raw []byte) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatalf("结果不是合法 JSON: %v\n%s", err, raw)
	}
	return m
}

func TestApplyExtraBodyAppendsNewTopLevelKeysInOnePass(t *testing.T) {
	raw := []byte(`{"model":"m","messages":[]}`)
	original := append([]byte(nil), raw...)
	extra := map[string]any{"temperature": 0.5, "stream": false, "top_p": "x"}

	got, err := applyExtraBody(raw, extra)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(raw, original) {
		t.Fatalf("applyExtraBody 改动了入参: %s", raw)
	}
	m := decodeObject(t, got)
	for k, want := range extra {
		if m[k] != want {
			t.Fatalf("%s=%v, want %v (%s)", k, m[k], want, got)
		}
	}
	if len(m) != len(extra)+2 {
		t.Fatalf("字段数=%d, body=%s", len(m), got)
	}
}

func TestApplyExtraBodyEmptyObject(t *testing.T) {
	got, err := applyExtraBody([]byte(`{  }`), map[string]any{"a": 1})
	if err != nil {
		t.Fatal(err)
	}
	if m := decodeObject(t, got); m["a"] != float64(1) {
		t.Fatalf("body=%s", got)
	}
}

func TestApplyExtraBodyReplacesExistingNull(t *testing.T) {
	raw := []byte(`{"a":null,"model":"m"}`)
	got, err := applyExtraBody(raw, map[string]any{"a": 1})
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Count(got, []byte(`"a"`)) != 1 {
		t.Fatalf("出现了重复键: %s", got)
	}
	if m := decodeObject(t, got); m["a"] != float64(1) {
		t.Fatalf("body=%s", got)
	}
}

func TestApplyExtraBodyNestedPathFallsBackToSJSON(t *testing.T) {
	raw := []byte(`{"a":{},"model":"m"}`)
	got, err := applyExtraBody(raw, map[string]any{"a.b": 2, "c": 3})
	if err != nil {
		t.Fatal(err)
	}
	m := decodeObject(t, got)
	nested, ok := m["a"].(map[string]any)
	if !ok || nested["b"] != float64(2) {
		t.Fatalf("嵌套字段错误: %s", got)
	}
	if m["c"] != float64(3) {
		t.Fatalf("顶层字段错误: %s", got)
	}
}

func TestApplyExtraBodyNonObjectFallsBack(t *testing.T) {
	// 非对象 body 无法走追加快路径；这里只要求不 panic，且不破坏原有 sjson 行为。
	got, err := applyExtraBody([]byte(`[]`), map[string]any{"a": 1})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) == 0 {
		t.Fatal("结果为空")
	}
}

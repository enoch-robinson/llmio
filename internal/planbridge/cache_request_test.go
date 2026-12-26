package planbridge

import (
	"reflect"
	"strings"
	"testing"
)

func TestPrepareCacheBreakpoints(t *testing.T) {
	const fields = `"prompt_cache_key":"prefix","prompt_cache_options":{"mode":"explicit","ttl":"12h"},"prompt_cache_retention":"24h",`
	const text = `{"type":"input_text","text":"a","prompt_cache_breakpoint":{"mode":"explicit"},"ignored":true}`
	const image = `{"type":"image_url","image_url":{"url":"data:image/png;base64,AA=="},"prompt_cache_breakpoint":{"mode":"explicit","ttl":"30m"}}`
	const file = `{"filename":"a.txt","file_data":"YQ=="}`
	const tool = `[{"type":"input_text","text":"first"},` + text + `]`
	for _, tc := range []struct {
		name string
		chat bool
		body string
	}{
		{"responses", false, `"input":[{"role":"user","content":[` + text + `,` + image + `,
			{"type":"input_file","filename":"a.txt","file_data":"YQ==","prompt_cache_breakpoint":{"mode":"explicit"}}]},
			{"type":"function_call_output","call_id":"c","output":` + tool + `}]`},
		{"chat", true, `"messages":[{"role":"user","content":[` + text + `,` + image + `,
			{"type":"file","file":` + file + `,"prompt_cache_breakpoint":{"mode":"explicit"}}]},
			{"role":"tool","tool_call_id":"c","content":` + tool + `}]`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw, drops, err := PrepareWithDrops([]byte(`{`+fields+tc.body+`}`), "m", tc.chat)
			if err != nil {
				t.Fatal(err)
			}
			out := decodePrepared(t, raw)
			if out["prompt_cache_key"] != "prefix" || !reflect.DeepEqual(out["prompt_cache_options"], map[string]any{"mode": "explicit", "ttl": "12h"}) {
				t.Error("cache key or options changed")
			}
			if _, ok := out["prompt_cache_retention"]; ok || !reflect.DeepEqual(drops, []string{"prompt_cache_retention"}) {
				t.Error("expected only legacy retention to be dropped")
			}
			input := mustSlice(t, out["input"])
			parts := mustSlice(t, mustMap(t, input[0])["content"])
			for i, typ := range []string{"input_text", "input_image", "input_file"} {
				part := mustMap(t, parts[i])
				want := map[string]any{"mode": "explicit"}
				if i == 1 {
					want["ttl"] = "30m"
				}
				if part["type"] != typ || !reflect.DeepEqual(part["prompt_cache_breakpoint"], want) || part["ignored"] != nil {
					t.Errorf("incorrect normalization of %s", typ)
				}
			}
			result := mustSlice(t, mustMap(t, input[1])["output"])
			if mustMap(t, result[0])["prompt_cache_breakpoint"] != nil || !reflect.DeepEqual(mustMap(t, result[1])["prompt_cache_breakpoint"], map[string]any{"mode": "explicit"}) {
				t.Error("tool output breakpoint misplaced")
			}
		})
	}
}

func TestPrepareCacheRefusalHistory(t *testing.T) {
	for chat, key := range map[bool]string{true: "messages", false: "input"} {
		body := `{"` + key + `":[{"role":"assistant","content":[
			{"type":"refusal","refusal":"first"},
			{"type":"refusal","refusal":"second","prompt_cache_breakpoint":{"mode":"explicit","ttl":"30m"},"ignored":true}
		]}]}`
		out, err := Prepare([]byte(body), "m", chat)
		if err != nil {
			t.Fatal(err)
		}
		input := mustSlice(t, decodePrepared(t, out)["input"])
		parts := mustMap(t, input[0])["content"]
		want := []any{
			map[string]any{"type": "refusal", "refusal": "first"},
			map[string]any{"type": "refusal", "refusal": "second", "prompt_cache_breakpoint": map[string]any{"mode": "explicit", "ttl": "30m"}},
		}
		if !reflect.DeepEqual(parts, want) {
			t.Errorf("%s: refusal history or breakpoint changed: %v", key, parts)
		}
	}
}

func TestPrepareCacheAbsentAndFilePrivacy(t *testing.T) {
	if _, err := Prepare([]byte(`{"input":[{"type":"additional_tools","tools":[],"prompt_cache_breakpoint":{"mode":"private-mode"}}]}`), "m", false); err == nil || !strings.Contains(err.Error(), "prompt_cache_breakpoint") || strings.Contains(err.Error(), "private") {
		t.Error("expected redacted rejection of additional_tools breakpoint")
	}
	for chat, key := range map[bool]string{true: "messages", false: "input"} {
		body := `{"` + key + `":[{"role":"user","content":[{"type":"input_file","file_id":"private-file","prompt_cache_breakpoint":{"mode":"private-mode"}}]}],"prompt_cache_key":"private-key"}`
		if _, err := Prepare([]byte(body), "m", chat); err == nil || !strings.Contains(err.Error(), "file_id") || strings.Contains(err.Error(), "private") {
			t.Errorf("chat=%v: expected redacted file_id rejection", chat)
		}
		body = `{"` + key + `":[{"role":"user","content":[{"type":"text","text":"hello"}]}]}`
		out, err := Prepare([]byte(body), "m", chat)
		if err != nil || strings.Contains(string(out), "prompt_cache") {
			t.Errorf("chat=%v: uncached request failed or gained cache fields", chat)
		}
	}
	out, err := Prepare([]byte(`{"messages":[{"role":"tool","tool_call_id":"c","content":["a","b"]}]}`), "m", true)
	if err != nil {
		t.Fatal(err)
	}
	if mustMap(t, mustSlice(t, decodePrepared(t, out)["input"])[0])["output"] != "ab" {
		t.Error("unmarked tool text should still collapse")
	}
}

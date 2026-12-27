package planbridge

import (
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
			requireEqual(t, out["prompt_cache_key"], "prefix")
			requireJSON(t, out["prompt_cache_options"], `{"mode":"explicit","ttl":"12h"}`)
			requireOmitted(t, out, "prompt_cache_retention")
			requireEqual(t, drops, []string{"prompt_cache_retention"})
			input := mustSlice(t, out["input"])
			requireJSON(t, mustMap(t, input[0])["content"], `[
  {"type":"input_text","text":"a","prompt_cache_breakpoint":{"mode":"explicit"}},
  {"type":"input_image","image_url":"data:image/png;base64,AA==","prompt_cache_breakpoint":{"mode":"explicit","ttl":"30m"}},
  {"type":"input_file","filename":"a.txt","file_data":"YQ==","prompt_cache_breakpoint":{"mode":"explicit"}}
 ]`)
			result := mustSlice(t, mustMap(t, input[1])["output"])
			requireOmitted(t, mustMap(t, result[0]), "prompt_cache_breakpoint")
			requireJSON(t, mustMap(t, result[1])["prompt_cache_breakpoint"], `{"mode":"explicit"}`)
		})
	}
}

func TestPrepareCacheRefusalHistory(t *testing.T) {
	for chat, key := range map[bool]string{true: "messages", false: "input"} {
		body := `{"` + key + `":[{"role":"assistant","content":[
			{"type":"refusal","refusal":"first"},
			{"type":"refusal","refusal":"second","prompt_cache_breakpoint":{"mode":"explicit","ttl":"30m"},"ignored":true}
		]}]}`
		out := mustPrepareBody(t, []byte(body), "m", chat)
		msg := mustMap(t, mustSlice(t, out["input"])[0])
		requireJSON(t, msg["content"], `[
  {"type":"refusal","refusal":"first"},
  {"type":"refusal","refusal":"second","prompt_cache_breakpoint":{"mode":"explicit","ttl":"30m"}}
 ]`)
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
	out := mustPrepareBody(t, []byte(`{"messages":[{"role":"tool","tool_call_id":"c","content":["a","b"]}]}`), "m", true)
	requireEqual(t, mustMap(t, mustSlice(t, out["input"])[0])["output"], "ab")
}

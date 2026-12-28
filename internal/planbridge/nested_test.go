package planbridge

import (
	"fmt"
	"strings"
	"testing"
)

func TestNestedToolContainers(t *testing.T) {
	for _, template := range []string{
		`{"input":"hi","tools":[{"type":"namespace","name":"ns","tools":[%s]}]}`,
		`{"input":[{"type":"additional_tools","tools":[%s]}]}`,
		`{"input":"hi","tool_choice":{"type":"allowed_tools","tools":[%s]}}`,
		`{"input":"hi","tool_choice":{"type":"namespace","tools":[%s]}}`,
	} {
		for _, typ := range []string{"mcp", "future_hosted"} {
			nested := `{"type":"namespace","tools":[{"type":"additional_tools","tools":[{"type":"` + typ + `"}]}]}`
			if _, err := Prepare([]byte(fmt.Sprintf(template, nested)), "m", false); err == nil || !strings.Contains(err.Error(), ".tools[0].tools[0].tools[0]") {
				t.Errorf("%s accepted nested %s or lost error path: %v", template, typ, err)
			}
		}
		schema := `{"type":"namespace","tools":[{"type":"function","name":"f","parameters":{"type":"object","tools":[{"type":"mcp"}]}},{"type":"custom","name":"c","format":{"tools":[{"type":"mcp"}]}}]}`
		if got, err := Prepare([]byte(fmt.Sprintf(template, schema)), "m", false); err != nil || strings.Count(string(got), `"type":"mcp"`) != 2 {
			t.Errorf("rewrote opaque schema: %v %s", err, got)
		}
		for _, invalid := range []string{`{"type":"namespace","tools":{}}`, `{"type":"allowed_tools","tools":[{"type":"mcp"}]}`, `{"type":"namespace","tools":[42]}`} {
			if _, err := Prepare([]byte(fmt.Sprintf(template, invalid)), "m", false); err == nil {
				t.Errorf("%s accepted malformed nested container %s", template, invalid)
			}
		}
		deep := strings.Repeat(`{"type":"namespace","tools":[`, 20) + schema + strings.Repeat(`]}`, 20)
		if _, err := Prepare([]byte(fmt.Sprintf(template, deep)), "m", false); err == nil {
			t.Errorf("%s allowed unbounded nesting", template)
		}
	}
}

func TestNestedFunctionFields(t *testing.T) {
	raw := []byte(`{"input":[],"tools":[
		{"name":"outer","description":"fallback","strict":true,"extra":null,
		 "function":{"name":"inner","description":null,"strict":false,"ignored":true}},
		{"type":"function","name":"flat","function":null,"parameters":null}],
		"tool_choice":{"type":"function","function":{"name":"inner","strict":1},"extra":true}}`)
	got := mustPrepareBody(t, raw, "m", false)
	requireJSON(t, got["input"], `[{"type":"additional_tools","role":"developer","tools":[
		{"type":"function","name":"inner","description":"fallback","strict":false,"extra":null},
		{"type":"function","name":"flat","function":null,"parameters":null}]}]`)
	requireJSON(t, got["tool_choice"], `{"type":"function","name":"inner"}`)
}

func TestNestedToolResults(t *testing.T) {
	for _, chat := range []bool{false, true} {
		template := `{"input":[{"type":"function_call_output","call_id":"c","output":[%s]}]}`
		if chat {
			template = `{"messages":[{"role":"tool","tool_call_id":"c","content":[%s]}]}`
		}
		for _, part := range []string{
			`{"type":"input_file","file_id":"foreign"}`,
			`{"type":"file","file":{"file_id":"foreign"}}`,
			`{"type":"input_file","filename":"a.pdf","file_data":123}`,
			`{"type":"input_image","file_id":"foreign"}`,
			`{"type":"image_url","image_url":{"url":1}}`,
			`{"type":"item_reference","id":"foreign"}`,
		} {
			if _, err := Prepare([]byte(fmt.Sprintf(template, part)), "m", chat); err == nil || strings.Contains(err.Error(), "foreign") {
				t.Errorf("chat=%t invalid part %s: %v", chat, part, err)
			}
		}
		parts := `{"type":"input_text","text":"ok"},{"type":"input_image","image_url":"data:image/png;base64,YQ=="},{"type":"input_file","file_data":"YQ==","filename":"a.pdf"}`
		if chat {
			parts = `{"type":"text","text":"ok"},{"type":"image_url","image_url":{"url":"data:image/png;base64,YQ=="}},{"type":"file","file":{"file_data":"YQ==","filename":"a.pdf"}}`
		}
		got, err := Prepare([]byte(fmt.Sprintf(template, parts)), "m", chat)
		if err != nil || !strings.Contains(string(got), `"type":"input_file"`) || !strings.Contains(string(got), `"type":"input_image"`) || !strings.Contains(string(got), `"text":"ok"`) {
			t.Errorf("chat=%t media result %s: %v", chat, got, err)
		}
	}
	for _, tc := range []struct {
		chat       bool
		body, want string
	}{
		{false, `{"input":[{"type":"function_call_output","call_id":"c","output":["a",{"type":"vendor_result","data":{"file_id":"opaque"}}]}]}`, `"output":["a",{"type":"vendor_result","data":{"file_id":"opaque"}}]`},
		{false, `{"input":[{"type":"function_call_output","call_id":"c","output":[{"type":"input_image","image_url":"https://example.org/p.png","vendor":"kept"}]}]}`, `"vendor":"kept"`},
		{true, `{"messages":[{"role":"tool","tool_call_id":"c","content":["a",{"type":"text","text":"b"}]}]}`, `"output":"ab"`},
	} {
		if got, err := Prepare([]byte(tc.body), "m", tc.chat); err != nil || !strings.Contains(string(got), tc.want) {
			t.Errorf("result lost %s: %v", got, err)
		}
	}
}

func TestNestedSearchHistory(t *testing.T) {
	for _, fields := range []string{`"id":3,"status":"completed"`, `"id":"ws","status":"in_progress"`, `"status":"completed"`, `"id":"ws","status":"completed","action":[]`, `"id":"ws","status":"completed","action":{"type":"mcp"}`} {
		if _, err := Prepare([]byte(`{"input":[{"type":"web_search_call",`+fields+`}]}`), "m", false); err == nil {
			t.Errorf("accepted malformed search history %s", fields)
		}
	}
	item := `{"type":"web_search_call","id":"ws","status":"completed","action":{"type":"search","queries":["a"],"sources":[]}}`
	if got, err := Prepare([]byte(`{"input":[`+item+`]}`), "m", false); err != nil || !strings.Contains(string(got), item) {
		t.Errorf("lost completed search %s: %v", got, err)
	}
}

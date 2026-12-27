package bridge

import (
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/tidwall/gjson"
)

// 请求互转的测试。
//
// 这一层要钉的不是"能转"，而是**转错了会不会被发现**：工具调用参数有没有丢、
// tool_use 与 tool_result 有没有配上对、表达不了的东西是拒绝还是悄悄丢掉。因此
// 每个用例都同时看两样东西：转换结果，以及 []Note（有损改写的记录）。

func toOpenAI(t *testing.T, body string) (map[string]any, []Note) {
	t.Helper()
	out, notes, err := AnthropicRequestToOpenAI([]byte(body), Options{})
	if err != nil {
		t.Fatalf("转换失败: %v", err)
	}
	return decode(t, out), notes
}

func decode(t *testing.T, raw []byte) map[string]any {
	t.Helper()
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("结果不是合法 JSON: %v\n%s", err, raw)
	}
	return out
}

func rejected(t *testing.T, body string, wantField string) {
	t.Helper()
	_, _, err := OpenAIRequestToAnthropic([]byte(body), Options{})
	assertUnsupported(t, err, wantField)
}

func rejectedReverse(t *testing.T, body string, wantField string) {
	t.Helper()
	_, _, err := AnthropicRequestToOpenAI([]byte(body), Options{})
	assertUnsupported(t, err, wantField)
}

func assertUnsupported(t *testing.T, err error, wantField string) *Unsupported {
	t.Helper()
	if err == nil {
		t.Fatal("期望被拒绝，但转换成功了")
	}
	unsupported, ok := err.(*Unsupported)
	if !ok {
		t.Fatalf("期望 *Unsupported，得到 %T: %v", err, err)
	}
	if unsupported.Field != wantField {
		t.Fatalf("拒绝的字段应为 %q，实际 %q（%s）", wantField, unsupported.Field, err)
	}
	if !strings.Contains(err.Error(), "cannot bridge") {
		t.Fatalf("错误文本应说明是桥接的问题: %v", err)
	}
	return unsupported
}

func requireExactNotes(t *testing.T, notes []Note, want ...Note) {
	t.Helper()
	if !slices.Equal(notes, want) {
		t.Fatalf("期望 Note %v，实际 %v", want, notes)
	}
}

func TestDedupeNotes(t *testing.T) {
	// 一条都没有时给 nil 而不是空切片：调用方拿它做判空
	if got := dedupeNotes(nil); got != nil {
		t.Fatalf("空输入应当原样给 nil: %v", got)
	}
	// 去重但保持首次出现的次序
	got := dedupeNotes([]Note{NoteDroppedUser, NoteDroppedSeed, NoteDroppedUser})
	if len(got) != 2 || got[0] != NoteDroppedUser || got[1] != NoteDroppedSeed {
		t.Fatalf("去重结果不对: %v", got)
	}
}

func openAIWithFields(fields string) string {
	if fields != "" {
		fields = "," + fields
	}
	return `{"messages":[{"role":"user","content":"hi"}]` + fields + `}`
}

func anthropicWithFields(fields string) string {
	return `{"max_tokens":10,"messages":[{"role":"user","content":[{"type":"text","text":"hi"}]}],` + fields + `}`
}

func anthropicHistory(messages ...string) string {
	return `{"max_tokens":10,"messages":[` + strings.Join(messages, ",") + `]}`
}

func requireJSON(t *testing.T, got any, want string) {
	t.Helper()
	var expected any
	if err := json.Unmarshal([]byte(want), &expected); err != nil {
		t.Fatalf("无效预期 JSON: %s: %v", want, err)
	}
	if !reflect.DeepEqual(got, expected) {
		raw, _ := json.Marshal(got)
		t.Fatalf("期望 %s\n实际 %s", want, raw)
	}
}

func checkRequest(t *testing.T, convert func([]byte, Options) ([]byte, []Note, error), body, want string, notes ...Note) {
	t.Helper()
	raw, got, err := convert([]byte(body), Options{})
	if err != nil {
		t.Fatalf("%s: %v", body, err)
	}
	requireJSON(t, decode(t, raw), want)
	requireExactNotes(t, got, notes...)
}

const (
	hiUser   = `{"role":"user","content":"hi"}`
	hiBlocks = `{"role":"user","content":[{"type":"text","text":"hi"}]}`
	pngBlock = `{"type":"image","source":{"type":"base64","media_type":"image/png","data":"QUJD"}}`
	pngURL   = `{"type":"image_url","image_url":{"url":"data:image/png;base64,QUJD"}}`
	webBlock = `{"type":"image","source":{"type":"url","url":"https://a/b.png"}}`
	webURL   = `{"type":"image_url","image_url":{"url":"https://a/b.png"}}`
	twoTexts = `[{"type":"text","text":"第一段"},{"type":"text","text":"第二段"}]`
)

func TestOpenAIToAnthropicBasic(t *testing.T) {
	checkRequest(t, OpenAIRequestToAnthropic, `{
		"model":"gpt-4o","temperature":0.5,"top_p":0.9,"stream":true,
		"messages":[
			{"role":"system","content":"你是助手"},
			{"role":"system","content":"请简短"},
			{"role":"developer","content":"务必用中文"},
			{"role":"user","content":"你好"}
		]
		}`, `{
		"model":"gpt-4o","temperature":0.5,"top_p":0.9,"stream":true,"max_tokens":8192,
		"system":"你是助手\n\n请简短\n\n务必用中文",
		"messages":[{"role":"user","content":[{"type":"text","text":"你好"}]}]
		}`, NoteDefaultedMaxTokens)
}

func TestOpenAIToAnthropicMaxTokens(t *testing.T) {
	for _, tc := range []struct {
		fields         string
		fallback, want int
		notes          []Note
	}{
		{`"max_tokens":123`, 0, 123, nil},
		{`"max_tokens":123,"max_completion_tokens":456`, 0, 456, nil},
		{"", 0, DefaultMaxTokens, []Note{NoteDefaultedMaxTokens}},
		{"", 999, 999, []Note{NoteDefaultedMaxTokens}},
		{`"max_tokens":0`, 0, DefaultMaxTokens, []Note{NoteDefaultedMaxTokens}},
	} {
		t.Run(tc.fields, func(t *testing.T) {
			raw, notes, err := OpenAIRequestToAnthropic([]byte(openAIWithFields(tc.fields)), Options{MaxTokens: tc.fallback})
			if err != nil || decode(t, raw)["max_tokens"] != float64(tc.want) {
				t.Fatalf("max_tokens 应为 %d: %s %v", tc.want, raw, err)
			}
			requireExactNotes(t, notes, tc.notes...)
		})
	}
}

type rejectionCase struct {
	name  string
	body  string
	field string
}

func TestOpenAIToAnthropicRejectsObservableLoss(t *testing.T) {
	cases := []rejectionCase{
		{"n>1", openAIWithFields(`"n":4`), "n"},
		{"presence_penalty", openAIWithFields(`"presence_penalty":0.5`), "presence_penalty"},
		{"frequency_penalty", openAIWithFields(`"frequency_penalty":-0.5`), "frequency_penalty"},
		{"logprobs", openAIWithFields(`"logprobs":true`), "logprobs"},
		{"top_logprobs", openAIWithFields(`"top_logprobs":3`), "top_logprobs"},
		// json_schema / json_object 已改为翻译（见 TestOpenAIToAnthropicTranslatesResponseFormat）；
		// 仍拒绝的是认不出的 type 与缺 schema 的 json_schema
		{"response_format 未知 type", openAIWithFields(`"response_format":{"type":"yaml"}`), "response_format"},
		{"json_schema 缺 schema", openAIWithFields(`"response_format":{"type":"json_schema"}`), "response_format.json_schema"},
		{"未知 role", `{"messages":[{"role":"user","content":"hi"},{"role":"critic","content":"x"}]}`, "messages[1].role"},
		{"未知 content 块", `{"messages":[{"role":"user","content":[{"type":"audio","text":"x"}]}]}`, "messages[0].content[].type"},
		{"助手消息里的图片", `{"messages":[{"role":"user","content":"hi"},{"role":"assistant","content":[{"type":"image_url","image_url":{"url":"https://a/b.png"}}]}]}`, "messages[1].content[].type"},
		{"图片缺 url", `{"messages":[{"role":"user","content":[{"type":"image_url","image_url":{}}]}]}`, "messages[0].content[].image_url"},
		{"工具图片缺对象", openAIToolHistory("查图", openAIToolResult(`[{"type":"image_url"}]`)), "messages[2].content[].image_url"},
		{"工具图片 URL 非法", openAIToolHistory("查图", openAIToolResult(`[{"type":"image_url","image_url":{"url":"ftp://a"}}]`)), "messages[2].content[].image_url"},
		{"工具结果类型不支持", openAIToolHistory("查", openAIToolResult(`[{"type":"audio"}]`)), "messages[2].content[].type"},
		{"工具类型不是 function", openAIWithFields(`"tools":[{"type":"web_search","function":{"name":"f"}}]`), "tools[0].type"},
		{"工具调用参数不是对象", `{"messages":[{"role":"user","content":"hi"},{"role":"assistant","tool_calls":[{"id":"c1","function":{"name":"f","arguments":"[1,2]"}}]}]}`, "messages[1].tool_calls[0].function.arguments"},
		{"工具调用没有 id", `{"messages":[{"role":"user","content":"hi"},{"role":"assistant","tool_calls":[{"function":{"name":"f","arguments":"{}"}}]}]}`, "messages[1].tool_calls[0].id"},
		{"历史以助手开头", `{"messages":[{"role":"assistant","content":"我先说一句"}]}`, "messages[0].role"},
		{"没有任何消息", `{"messages":[{"role":"system","content":"只有系统"}]}`, "messages"},
		{"tool_choice 认不出", openAIWithFields(`"tool_choice":"somehow"`), "tool_choice"},
		{"tool_choice 形状认不出", openAIWithFields(`"tool_choice":{"type":"function"}`), "tool_choice"},
		{"图片源认不出", `{"messages":[{"role":"user","content":[{"type":"image_url","image_url":{"url":"ftp://a/b.png"}}]}]}`, "image_url.url"},
		{"data URL 缺逗号", `{"messages":[{"role":"user","content":[{"type":"image_url","image_url":{"url":"data:image/png;base64"}}]}]}`, "image_url.url"},
		{"data URL 不是 base64", `{"messages":[{"role":"user","content":[{"type":"image_url","image_url":{"url":"data:image/png,abc"}}]}]}`, "image_url.url"},
		{"content 既不是字符串也不是数组", `{"messages":[{"role":"user","content":42}]}`, "messages[0].content"},
		{"system 的 content 形状不对", `{"messages":[{"role":"system","content":42},{"role":"user","content":"hi"}]}`, "messages[0].content"},
		{"tool 消息的 content 形状不对", `{"messages":[{"role":"user","content":"hi"},{"role":"tool","tool_call_id":"c1","content":42}]}`, "messages[1].content"},
		{"助手消息的 content 形状不对", `{"messages":[{"role":"user","content":"hi"},{"role":"assistant","content":42}]}`, "messages[1].content"},
		{"整份请求不是 JSON", `{`, "body"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rejected(t, tc.body, tc.field)
		})
	}
}

func TestOpenAIToAnthropicFields(t *testing.T) {
	const schema = `{"type":"object","properties":{"a":{"type":"string"}}}`
	const weather = `{"name":"get_weather","description":"查天气"`
	const params = `{"type":"object","properties":{"city":{"type":"string"}}}`
	for _, tc := range []struct {
		name, fields, extra string
		notes               []Note
	}{
		{"未带 top_k", "", "", nil},
		{"停止数组", `"stop":["a","b"]`, `,"stop_sequences":["a","b"]`, nil},
		{"停止串", `"stop":"###"`, `,"stop_sequences":["###"]`, nil},
		{"空数组", `"stop":[]`, "", nil},
		{"空串", `"stop":""`, "", nil},
		{"非法停止形状", `"stop":42`, "", nil},
		{"text", `"response_format":{"type":"text"}`, "", nil},
		{"json_object", `"response_format":{"type":"json_object"}`,
			`,"output_config":{"format":{"type":"json_schema","schema":{"type":"object"}}}`, []Note{NoteTranslatedOutputFormat}},
		{"json_schema", `"response_format":{"type":"json_schema","json_schema":{"name":"r","strict":true,"schema":` + schema + `}}`,
			`,"output_config":{"format":{"type":"json_schema","schema":` + schema + `}}`, []Note{NoteTranslatedOutputFormat}},
		{"软提示与默认值", `"n":1,"presence_penalty":0,"frequency_penalty":0,"logprobs":false,
				"top_logprobs":0,"response_format":{"type":"text"},"seed":7,"user":"u-1"`, "", []Note{NoteDroppedSeed, NoteDroppedUser}},
		{"工具声明", `"tools":[
				{"type":"function","function":` + weather + `,"parameters":` + params + `}},
				{"type":"function","function":{"name":"noop","strict":true}}]`,
			`,"tools":[` + weather + `,"input_schema":` + params + `},
					{"name":"noop","input_schema":{"type":"object","properties":{}}}]`,
			[]Note{NoteDefaultedInputSchema, NoteDroppedToolStrict}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			want := `{"model":"","max_tokens":8192,"messages":[` + hiBlocks + `]` + tc.extra + `}`
			notes := append([]Note{NoteDefaultedMaxTokens}, tc.notes...)
			checkRequest(t, OpenAIRequestToAnthropic, openAIWithFields(tc.fields), want, notes...)
		})
	}
	checkRequest(t, OpenAIRequestToAnthropic, openAIWithFields(`"max_tokens":10,"top_k":40`),
		`{"model":"","max_tokens":10,"top_k":40,"messages":[`+hiBlocks+`]}`)
	checkRequest(t, OpenAIRequestToAnthropic, `{"messages":[{"role":"user","name":"alice","content":"hi"}],"max_tokens":10}`,
		`{"model":"","max_tokens":10,"messages":[`+hiBlocks+`]}`, NoteDroppedMessageName)
}

func TestOpenAIToAnthropicToolChoice(t *testing.T) {
	const tools = `"tools":[{"type":"function","function":{"name":"get_weather","parameters":{"type":"object"}}}]`
	for _, tc := range []struct{ openAI, anthropic string }{
		{`"auto"`, `{"type":"auto"}`},
		{`"required"`, `{"type":"any"}`},
		{`"none"`, ""},
		{`{"type":"function","function":{"name":"get_weather"}}`, `{"type":"tool","name":"get_weather"}`},
	} {
		t.Run(tc.openAI, func(t *testing.T) {
			extra := ""
			if tc.anthropic != "" {
				extra = `,"tools":[{"name":"get_weather","input_schema":{"type":"object"}}],"tool_choice":` + tc.anthropic
			}
			checkRequest(t, OpenAIRequestToAnthropic, openAIWithFields(tools+`,"tool_choice":`+tc.openAI),
				`{"model":"","max_tokens":8192,"messages":[`+hiBlocks+`]`+extra+`}`, NoteDefaultedMaxTokens)
		})
	}
}

func openAIToolHistory(question string, following ...string) string {
	messages := []string{
		`{"role":"user","content":"` + question + `"}`,
		`{"role":"assistant","tool_calls":[{"id":"call_1","function":{"name":"f","arguments":"{}"}}]}`,
	}
	return `{"messages":[` + strings.Join(append(messages, following...), ",") + `]}`
}

func openAIToolResult(content string) string {
	return `{"role":"tool","tool_call_id":"call_1","content":` + content + `}`
}

func TestOpenAIToAnthropicMessageHygiene(t *testing.T) {
	const text = `{"type":"text","text":"有内容"}`
	const valid = `{"role":"user","content":[` + text + `]}`
	const empty = `{"type":"text","text":"   "}`
	const orphan = `{"role":"tool","tool_call_id":"call_不存在","content":"谁的结果"}`
	for _, tc := range []struct {
		name, in, want string
		notes          []Note
	}{
		{"空 system", `{"role":"system","content":"   "},` + hiUser, hiBlocks, nil},
		{"三个连续 user", `{"role":"user","content":"第一句"},{"role":"user","content":"第二句"},{"role":"user","content":"第三句"}`,
			`{"role":"user","content":[{"type":"text","text":"第一句"},{"type":"text","text":"第二句"},{"type":"text","text":"第三句"}]}`, nil},
		{"空文本", `{"role":"user","content":[` + text + "," + empty + `]}`, valid, []Note{NoteDroppedEmptyText}},
		{"重复空文本只记一次", `{"role":"user","content":[` + empty + "," + text + `,{"type":"text","text":""}]}`, valid, []Note{NoteDroppedEmptyText}},
		{"空助手不隔断合并", `{"role":"user","content":"真问题"},{"role":"assistant","content":""},{"role":"user","content":"接着问"}`,
			`{"role":"user","content":[{"type":"text","text":"真问题"},{"type":"text","text":"接着问"}]}`, []Note{NoteDroppedEmptyMessage}},
		{"空数组", `{"role":"user","content":[]},` + valid, valid, []Note{NoteDroppedEmptyMessage}},
		{"空白用户", `{"role":"user","content":"   "},` + valid, valid, []Note{NoteDroppedEmptyMessage}},
		{"孤儿不影响正文", hiUser + "," + orphan, hiBlocks, []Note{NoteReorderedToolResult, NoteDroppedOrphanToolResult}},
		{"纯孤儿轮消失", hiUser + `,{"role":"assistant","content":"在呢"},` + orphan,
			hiBlocks + `,{"role":"assistant","content":[{"type":"text","text":"在呢"}]}`, []Note{NoteDroppedOrphanToolResult, NoteDroppedEmptyMessage}},
		{"base64 和 detail", `{"role":"user","content":[` + text + `,{"type":"image_url","image_url":{"url":"data:image/png;base64,QUJD","detail":"high"}}]}`,
			`{"role":"user","content":[` + text + "," + pngBlock + `]}`, []Note{NoteDroppedImageDetail}},
		{"URL", `{"role":"user","content":[` + webURL + `]}`, `{"role":"user","content":[` + webBlock + `]}`, []Note{NoteImageByURL}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			checkRequest(t, OpenAIRequestToAnthropic, `{"messages":[`+tc.in+`]}`,
				`{"model":"","max_tokens":8192,"messages":[`+tc.want+`]}`, append([]Note{NoteDefaultedMaxTokens}, tc.notes...)...)
		})
	}
	checkRequest(t, OpenAIRequestToAnthropic, `{"messages":[{"role":"system","content":`+twoTexts+`},`+hiUser+`]}`,
		`{"model":"","max_tokens":8192,"system":"第一段第二段","messages":[`+hiBlocks+`]}`, NoteDefaultedMaxTokens)
	rejected(t, `{"messages":[{"role":"system","content":[`+webURL+`]},`+hiUser+`]}`, "messages[0].content[].type")
}

func TestOpenAIToAnthropicToolPairing(t *testing.T) {
	const missing = `{"type":"tool_result","tool_use_id":"call_1","is_error":true,"content":"The tool call was not answered; treat it as failed."}`
	const result = `{"type":"tool_result","tool_use_id":"call_1","content":`
	const both = `{"messages":[
		{"role":"user","content":"北京和上海"},
		{"role":"assistant","content":null,"tool_calls":[
			{"id":"call_1","type":"function","function":{"name":"get_weather","arguments":"{\"city\":\"beijing\"}"}},
			{"id":"call_2","type":"function","function":{"name":"get_weather","arguments":""}}]},`
	const second = `{"role":"tool","tool_call_id":"call_2","content":"多云"}]}`
	const wantBoth = `{"role":"user","content":[{"type":"text","text":"北京和上海"}]},
		{"role":"assistant","content":[
			{"type":"tool_use","id":"call_1","name":"get_weather","input":{"city":"beijing"}},
			{"type":"tool_use","id":"call_2","name":"get_weather","input":{}}]},`
	const secondResult = `,{"type":"tool_result","tool_use_id":"call_2","content":"多云"}`
	const one = `{"role":"user","content":[{"type":"text","text":"查"}]},
				{"role":"assistant","content":[{"type":"tool_use","id":"call_1","name":"f","input":{}}]},`
	for _, tc := range []struct {
		name, body, prefix, results string
		notes                       []Note
	}{
		{"部分缺失", both + second, wantBoth, missing + secondResult, []Note{NoteFilledMissingToolResult}},
		{"双工具配对", both + openAIToolResult(`"晴"`) + "," + second, wantBoth, result + `"晴"}` + secondResult, nil},
		{"末尾悬空", openAIToolHistory("查"), one, missing, []Note{NoteFilledMissingToolResult}},
		{"重复结果", openAIToolHistory("查", openAIToolResult(`"第一次"`), openAIToolResult(`"第二次"`)), one,
			result + `"第一次"}`, []Note{NoteDroppedOrphanToolResult}},
		{"结果前移", openAIToolHistory("查", hiUser, openAIToolResult(`"结果"`)), one,
			result + `"结果"},{"type":"text","text":"hi"}`, []Note{NoteReorderedToolResult}},
		{"无需重排", openAIToolHistory("查", openAIToolResult(`"结果"`)), one, result + `"结果"}`, nil},
		{"文本拼接", openAIToolHistory("查", openAIToolResult(twoTexts)), one, result + `"第一段第二段"}`, nil},
		{"截图", openAIToolHistory("查", openAIToolResult("["+pngURL+"]")), one, result + "[" + pngBlock + "]}", []Note{NoteCarriedToolResultImage}},
		{"链接", openAIToolHistory("查", openAIToolResult("["+webURL+"]")), one, result + "[" + webBlock + "]}", []Note{NoteImageByURL, NoteCarriedToolResultImage}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			want := `{"model":"","max_tokens":8192,"messages":[` + tc.prefix + `{"role":"user","content":[` + tc.results + `]}]}`
			checkRequest(t, OpenAIRequestToAnthropic, tc.body, want, append([]Note{NoteDefaultedMaxTokens}, tc.notes...)...)
		})
	}
}

func TestAnthropicToOpenAIBasic(t *testing.T) {
	checkRequest(t, AnthropicRequestToOpenAI, `{
		"model":"claude-sonnet-5","max_tokens":1024,"temperature":0.3,"top_p":0.8,"stream":true,
		"system":"你是助手","stop_sequences":["###"],
		"messages":[{"role":"user","content":[{"type":"text","text":"你好"}]}]
		}`, `{
		"model":"claude-sonnet-5","max_tokens":1024,"temperature":0.3,"top_p":0.8,"stream":true,
		"stream_options":{"include_usage":true},"stop":["###"],
		"messages":[{"role":"system","content":"你是助手"},{"role":"user","content":"你好"}]
		}`)
	checkRequest(t, AnthropicRequestToOpenAI, `{"max_tokens":0,"messages":[`+hiBlocks+`]}`,
		`{"model":"","messages":[`+hiUser+`]}`)
	checkRequest(t, AnthropicRequestToOpenAI, `{"model":"claude-sonnet-5","max_tokens":64,"messages":[
		{"role":"user","content":"你好"},{"role":"assistant","content":"在的"},{"role":"user","content":""}]}`,
		`{"model":"claude-sonnet-5","max_tokens":64,"messages":[{"role":"user","content":"你好"},{"role":"assistant","content":"在的"}]}`,
		NoteDroppedEmptyText, NoteDroppedEmptyMessage)
}

func TestAnthropicToOpenAIContentShapes(t *testing.T) {
	const thinking = `{"type":"thinking","thinking":"心里话","signature":"sig"}`
	const answer = `{"type":"text","text":"答案"}`
	const assistant = `{"role":"assistant","content":"答案"}`
	const blank = `{"type":"text","text":"  "}`
	const mid = `{"role":"user","content":"你好"},{"role":"system","content":"现在开始只回一个字"},{"role":"assistant","content":"好"}`
	for _, tc := range []struct {
		name, in, want string
		notes          []Note
	}{
		{"null", `{"role":"user","content":null},` + hiUser, hiUser, []Note{NoteDroppedEmptyMessage}},
		{"空数组", `{"role":"user","content":[]},` + hiBlocks, hiUser, []Note{NoteDroppedEmptyMessage}},
		{"中途 system", mid, mid, nil},
		{"空 system", `{"role":"system","content":"   "},` + hiUser, hiUser, []Note{NoteDroppedEmptyText, NoteDroppedEmptyMessage}},
		{"system 思考", `{"role":"system","content":[` + thinking + "," + answer + `]}`, `{"role":"system","content":"答案"}`, []Note{NoteDroppedThinking}},
		{"用户思考", `{"role":"user","content":[` + thinking + "," + answer + `]}`, `{"role":"user","content":"答案"}`, []Note{NoteDroppedThinking}},
		{"用户空文本", `{"role":"user","content":[` + blank + "," + answer + `]}`, `{"role":"user","content":"答案"}`, []Note{NoteDroppedEmptyText}},
		{"用户多段", `{"role":"user","content":` + twoTexts + `}`, `{"role":"user","content":"第一段第二段"}`, nil},
		{"URL", `{"role":"user","content":[` + webBlock + `]}`, `{"role":"user","content":[` + webURL + `]}`, nil},
		{"助手思考", hiBlocks + `,{"role":"assistant","content":[` + thinking + "," + answer + `]}`, hiUser + "," + assistant, []Note{NoteDroppedThinking}},
		{"助手脱敏思考", hiBlocks + `,{"role":"assistant","content":[{"type":"redacted_thinking","data":"xxx"}]}`,
			hiUser, []Note{NoteDroppedThinking, NoteDroppedEmptyMessage}},
		{"空助手", hiBlocks + `,{"role":"assistant","content":[]}`, hiUser, []Note{NoteDroppedEmptyMessage}},
		{"助手空文本", hiBlocks + `,{"role":"assistant","content":[` + blank + "," + answer + `]}`, hiUser + "," + assistant, []Note{NoteDroppedEmptyText}},
		{"工具缺 input", hiBlocks + `,{"role":"assistant","content":[{"type":"tool_use","id":"toolu_1","name":"f"}]}`,
			hiUser + `,{"role":"assistant","tool_calls":[{"id":"toolu_1","type":"function","function":{"name":"f","arguments":"{}"}}]}`, nil},
		{"正文与工具", hiBlocks + `,{"role":"assistant","content":[` + answer + `,{"type":"tool_use","id":"toolu_1","name":"f","input":{"a": 1}}]}`,
			hiUser + `,{"role":"assistant","content":"答案","tool_calls":[{"id":"toolu_1","type":"function","function":{"name":"f","arguments":"{\"a\": 1}"}}]}`,
			[]Note{NoteFlattenedContentOrder}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			checkRequest(t, AnthropicRequestToOpenAI, anthropicHistory(tc.in), `{"model":"","max_tokens":10,"messages":[`+tc.want+`]}`, tc.notes...)
		})
	}
	for _, role := range []string{"system", "user"} {
		prefix := `{"role":"` + role + `","content":[` + answer + ","
		checkRequest(t, AnthropicRequestToOpenAI, anthropicHistory(prefix+pngBlock+`]}`),
			`{"model":"","max_tokens":10,"messages":[`+prefix+pngURL+`]}]}`, NoteFlattenedContentOrder)
	}
}

func TestAnthropicToOpenAIFields(t *testing.T) {
	for _, tc := range []struct {
		name, fields, extra string
		notes               []Note
	}{
		{"空白 system", `"system":"   "`, "", nil},
		{"软提示", `"top_k":40,"thinking":{"type":"enabled","budget_tokens":2048},"metadata":{"user_id":"u-1"}`,
			"", []Note{NoteDroppedTopK, NoteDroppedThinking, NoteDroppedMetadata}},
		{"auto", `"tool_choice":{"type":"auto"}`, `,"tool_choice":"auto"`, nil},
		{"none", `"tool_choice":{"type":"none"}`, `,"tool_choice":"none"`, nil},
		{"指定函数", `"tool_choice":{"type":"tool","name":"f"}`, `,"tool_choice":{"function":{"name":"f"},"type":"function"}`, nil},
		{"工具与 any", `"tools":[{"name":"get_weather","description":"查天气","input_schema":{"type":"object","properties":{}}},
				{"name":"noop"}],"tool_choice":{"type":"any"}`,
			`,"tools":[
						{"type":"function","function":{"name":"get_weather","description":"查天气","parameters":{"type":"object","properties":{}}}},
						{"type":"function","function":{"name":"noop","parameters":{"type":"object","properties":{}}}}],"tool_choice":"required"`,
			[]Note{NoteDefaultedInputSchema}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			checkRequest(t, AnthropicRequestToOpenAI, anthropicWithFields(tc.fields),
				`{"model":"","max_tokens":10,"messages":[`+hiUser+`]`+tc.extra+`}`, tc.notes...)
		})
	}
	checkRequest(t, AnthropicRequestToOpenAI, anthropicWithFields(`"system":`+twoTexts),
		`{"model":"","max_tokens":10,"messages":[{"role":"system","content":"第一段第二段"},`+hiUser+`]}`)
}

func anthropicToolHistory(name string, userBlocks ...string) string {
	return anthropicHistory(
		`{"role":"assistant","content":[{"type":"tool_use","id":"toolu_1","name":"`+name+`","input":{}}]}`,
		`{"role":"user","content":[`+strings.Join(userBlocks, ",")+`]}`,
	)
}

func TestAnthropicToOpenAIToolResults(t *testing.T) {
	checkRequest(t, AnthropicRequestToOpenAI, anthropicHistory(hiBlocks,
		`{"role":"assistant","content":[{"type":"tool_use","id":"toolu_1","name":"get_weather","input":{"city": "beijing"}}]}`,
		`{"role":"user","content":[
				{"type":"tool_result","tool_use_id":"toolu_1","content":"晴"},
				{"type":"tool_result","tool_use_id":"toolu_2","content":[{"type":"text","text":"多云"}],"is_error":true}]}`),
		`{"model":"","max_tokens":10,"messages":[`+hiUser+`,
				{"role":"assistant","tool_calls":[{"id":"toolu_1","type":"function","function":{"name":"get_weather","arguments":"{\"city\": \"beijing\"}"}}]},
				{"role":"tool","tool_call_id":"toolu_1","content":"晴"},
				{"role":"tool","tool_call_id":"toolu_2","content":"[tool_error] 多云"}]}`, NotePrefixedToolError)
	const result = `{"type":"tool_result","tool_use_id":"toolu_1"`
	const plain = result + `,"content":"结果"}`
	const text = `{"type":"text","text":"顺带说一句"}`
	for _, tc := range []struct {
		name, blocks, content, after string
		notes                        []Note
	}{
		{"缺正文", result + "}", `""`, "", nil},
		{"结果在前", plain, `"结果"`, "", nil},
		{"正文前置", text + "," + plain, `"结果"`, `,{"role":"user","content":"顺带说一句"}`, []Note{NoteReorderedToolResult}},
		{"图片前置", pngBlock + "," + plain, `"结果"`, `,{"role":"user","content":[` + pngURL + `]}`, []Note{NoteReorderedToolResult}},
		{"忽略空白和思考", `{"type":"text","text":" "},{"type":"thinking","thinking":"思考"},` + plain,
			`"结果"`, "", []Note{NoteDroppedEmptyText, NoteDroppedThinking}},
		{"图文", result + `,"content":[` + text + "," + pngBlock + `]}`, "[" + text + "," + pngURL + "]", "", []Note{NoteCarriedToolResultImage}},
		{"失败截图", result + `,"is_error":true,"content":[` + pngBlock + `]}`,
			`[{"type":"text","text":"[tool_error] "},` + pngURL + "]", "", []Note{NoteCarriedToolResultImage, NotePrefixedToolError}},
		{"失败图文", result + `,"is_error":true,"content":[` + pngBlock + "," + text + `]}`,
			`[{"type":"text","text":"[tool_error] 顺带说一句"},` + pngURL + "]", "", []Note{NoteCarriedToolResultImage, NotePrefixedToolError}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			checkRequest(t, AnthropicRequestToOpenAI, anthropicToolHistory("f", tc.blocks), `{"model":"","max_tokens":10,"messages":[
						{"role":"assistant","tool_calls":[{"id":"toolu_1","type":"function","function":{"name":"f","arguments":"{}"}}]},
						{"role":"tool","tool_call_id":"toolu_1","content":`+tc.content+`}`+tc.after+`]}`, tc.notes...)
		})
	}
}

func TestAnthropicToOpenAIOutputFormat(t *testing.T) {
	const schema = `{"type":"object","properties":{"id":{"type":"integer","enum":[9007199254740993]}},"required":["id"],"additionalProperties":false}`
	const format = `{"type":"json_schema","schema":` + schema + `}`
	for _, tc := range []struct {
		name, fields string
		stream       bool
	}{
		{"output_config.format", `"output_config":{"format":` + format + `}`, false},
		{"output_format", `"output_format":` + format, false},
		{"流式请求带其他配置", `"stream":true,"output_config":{"effort":"high","format":` + format + `}`, true},
		{"旧格式与其他配置共存", `"output_config":{"effort":"low"},"output_format":` + format, false},
		{"新格式与空旧字段共存", `"output_config":{"format":` + format + `},"output_format":null`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body, notes, err := AnthropicRequestToOpenAI([]byte(anthropicWithFields(tc.fields)), Options{})
			if err != nil {
				t.Fatal(err)
			}
			out := decode(t, body)
			rf, _ := out["response_format"].(map[string]any)
			js, _ := rf["json_schema"].(map[string]any)
			if rf["type"] != "json_schema" || js["name"] != "response" || js["strict"] != true {
				t.Fatalf("应要求 OpenAI 严格遵守 JSON Schema: %s", body)
			}
			if got := gjson.GetBytes(body, "response_format.json_schema.schema").Raw; got != schema {
				t.Fatalf("Schema 约束或大整数被改写: %s", body)
			}
			if tc.stream {
				opts, _ := out["stream_options"].(map[string]any)
				if out["stream"] != true || opts["include_usage"] != true {
					t.Fatalf("格式转换不应影响流式用量: %s", body)
				}
			}
			for _, key := range []string{"output_config", "output_format", "effort"} {
				if _, ok := out[key]; ok {
					t.Fatalf("不应透传 %s: %s", key, body)
				}
			}
			requireExactNotes(t, notes, NoteTranslatedOutputFormat)
		})
	}
}

func TestAnthropicToOpenAIRejectsOutputFormat(t *testing.T) {
	const valid = `{"type":"json_schema","schema":{"type":"object"}}`
	for _, tc := range []struct{ name, fields, field string }{
		{"配置不是对象", `"output_config":[]`, "output_config"},
		{"格式不是对象", `"output_config":{"format":"json_schema"}`, "output_config.format"},
		{"缺少类型", `"output_config":{"format":{"schema":{}}}`, "output_config.format.type"},
		{"未知类型", `"output_config":{"format":{"type":"yaml"}}`, "output_config.format.type"},
		{"缺少 Schema", `"output_config":{"format":{"type":"json_schema"}}`, "output_config.format.schema"},
		{"Schema 为 null", `"output_config":{"format":{"type":"json_schema","schema":null}}`, "output_config.format.schema"},
		{"Schema 不是对象", `"output_config":{"format":{"type":"json_schema","schema":[]}}`, "output_config.format.schema"},
		{"旧格式类型未知", `"output_format":{"type":"unknown"}`, "output_format.type"},
		{"旧格式缺少 Schema", `"output_format":{"type":"json_schema"}`, "output_format.schema"},
		{"新旧约束冲突", `"output_config":{"format":` + valid + `},"output_format":{"type":"json_schema","schema":{"type":"object","required":["id"]}}`, "output_format"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body, notes, err := AnthropicRequestToOpenAI([]byte(anthropicWithFields(tc.fields)), Options{})
			assertUnsupported(t, err, tc.field)
			if body != nil || notes != nil {
				t.Fatalf("拒绝时不能返回可派发的请求或转换记录: %s %v", body, notes)
			}
		})
	}
}

func TestAnthropicToOpenAINoOutputFormat(t *testing.T) {
	const fields = `"stream":true,"top_k":40`
	want, wantNotes := toOpenAI(t, anthropicWithFields(fields))
	if _, ok := want["response_format"]; ok {
		t.Fatalf("普通请求不应添加格式约束: %v", want)
	}
	requireExactNotes(t, wantNotes, NoteDroppedTopK)
	for _, extra := range []string{
		`"output_config":null`,
		`"output_config":{}`,
		`"output_config":{"effort":"high","future_option":true}`,
		`"output_config":{"format":null},"output_format":null`,
	} {
		t.Run(extra, func(t *testing.T) {
			got, notes := toOpenAI(t, anthropicWithFields(fields+","+extra))
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("非格式配置不应改变请求：期望 %v，实际 %v", want, got)
			}
			requireExactNotes(t, notes, wantNotes...)
		})
	}
}

func TestAnthropicToOpenAIRoleSpecificBlocks(t *testing.T) {
	for _, tc := range []struct {
		role, block, reason string
	}{
		{"system", "tool_result", `unsupported content block "tool_result" in a system message`},
		{"user", "tool_removal", `unsupported content block "tool_removal"`},
	} {
		t.Run(tc.role, func(t *testing.T) {
			body := anthropicHistory(`{"role":"` + tc.role + `","content":[{"type":"` + tc.block + `"}]}`)
			_, _, err := AnthropicRequestToOpenAI([]byte(body), Options{})
			unsupported := assertUnsupported(t, err, "messages[0].content[].type")
			if got := unsupported.Reason; got != tc.reason {
				t.Fatalf("拒绝原因应为 %q，实际 %q", tc.reason, got)
			}
		})
	}
}

func TestAnthropicToOpenAIRejects(t *testing.T) {
	for _, tc := range []rejectionCase{

		{"content 对象", anthropicHistory(`{"role":"user","content":{"type":"text","text":"你好"}}`), "body"},
		{"content 数值", anthropicHistory(`{"role":"user","content":42}`), "body"},
		{"消息不是对象", anthropicHistory(`"你好"`), "body"},
		{"system 非文本", anthropicWithFields(`"system":[` + webBlock + `]`), "system"},
		{"system 数值", anthropicWithFields(`"system":42`), "system"},
		{"system 坏图片", anthropicHistory(`{"role":"system","content":[{"type":"image","source":{"type":"base64"}}]}`), "image.source"},
		{"system 工具", anthropicHistory(`{"role":"system","content":[{"type":"tool_use","id":"t","name":"f","input":{}}]}`), "messages[0].content[].type"},
		{"用户工具变更", anthropicHistory(`{"role":"user","content":[{"type":"tool_addition","tool":{"type":"tool_reference","name":"f"}}]}`), "messages[0].content[].type"},
		{"工具结果类型", anthropicHistory(`{"role":"user","content":[{"type":"tool_result","tool_use_id":"t","content":42}]}`), "tool_result.content"},
		{"工具结果文档", anthropicToolHistory("f", `{"type":"tool_result","tool_use_id":"toolu_1","content":[
				{"type":"document","source":{"type":"base64","media_type":"application/pdf","data":"AAAA"}}]}`), "tool_result.content"},
		{"整份请求不是 JSON", `{`, "body"},
		// tool 是 OpenAI 的角色，Anthropic 侧没有；system 不在此列——它搬得过去
		{"未知角色", anthropicHistory(`{"role":"tool","content":[{"type":"text","text":"x"}]}`), "messages[0].role"},
		{"未知内容块", anthropicHistory(`{"role":"user","content":[{"type":"document","source":{}}]}`), "messages[0].content[].type"},
		{"助手消息里的未知块", anthropicHistory(
			`{"role":"user","content":[{"type":"text","text":"hi"}]}`,
			`{"role":"assistant","content":[{"type":"document"}]}`,
		), "messages[1].content[].type"},
		{"图片缺 source", anthropicHistory(`{"role":"user","content":[{"type":"image"}]}`), "image.source"},
		{"base64 图片缺字段", anthropicHistory(`{"role":"user","content":[{"type":"image","source":{"type":"base64","media_type":"image/png"}}]}`), "image.source"},
		{"url 图片缺 url", anthropicHistory(`{"role":"user","content":[{"type":"image","source":{"type":"url"}}]}`), "image.source"},
		{"图片源类型认不出", anthropicHistory(`{"role":"user","content":[{"type":"image","source":{"type":"file","url":"x"}}]}`), "image.source.type"},
		{"tool_choice 类型认不出", anthropicWithFields(`"tool_choice":{"type":"whatever"}`), "tool_choice.type"},
		{"tool_choice 指定函数却没给名字", anthropicWithFields(`"tool_choice":{"type":"tool"}`), "tool_choice.name"},
		{"没有消息", anthropicHistory(), "messages"},
		{"消息都转没了", anthropicHistory(`{"role":"user","content":[]}`), "messages"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rejectedReverse(t, tc.body, tc.field)
		})
	}
}

func TestNewTranslator(t *testing.T) {
	cases := []struct {
		client, upstream Protocol
		want             bool
	}{
		{ProtocolOpenAI, ProtocolAnthropic, true},
		{ProtocolAnthropic, ProtocolOpenAI, true},
		{ProtocolOpenAI, ProtocolOpenAI, false},
		{ProtocolAnthropic, ProtocolAnthropic, false},
		{ProtocolOpenAI, Protocol("gemini"), false},
		{Protocol("openai-res"), ProtocolOpenAI, false},
		{Protocol("openai-res"), ProtocolAnthropic, false},
	}
	for _, tc := range cases {
		tr, ok := NewTranslator(tc.client, tc.upstream)
		if ok != tc.want {
			t.Fatalf("NewTranslator(%q, %q) = %v，期望 %v", tc.client, tc.upstream, ok, tc.want)
		}
		if !ok {
			if tr != nil {
				t.Fatalf("两端不用翻时不该给出翻译器: %v", tr)
			}
			continue
		}
		if tr.From() != tc.client || tr.To() != tc.upstream {
			t.Fatalf("方向记错了: %v → %v", tr.From(), tr.To())
		}
	}
}

func TestTranslatorBothWays(t *testing.T) {
	t.Run("openai 客户端 → anthropic 上游", func(t *testing.T) {
		tr, _ := NewTranslator(ProtocolOpenAI, ProtocolAnthropic)
		body, _, err := tr.Request([]byte(`{"model":"m","messages":[{"role":"user","content":"hi"}]}`), Options{})
		if err != nil {
			t.Fatalf("请求转换失败: %v", err)
		}
		out := decode(t, body)
		if _, ok := out["messages"]; !ok {
			t.Fatalf("应当转成 messages 形状: %v", out)
		}
		if out["max_tokens"] != float64(DefaultMaxTokens) {
			t.Fatalf("Anthropic 方向的 max_tokens 必填: %v", out)
		}
		res, _, err := tr.Response([]byte(`{"id":"msg_1","type":"message","role":"assistant","model":"m","content":[{"type":"text","text":"你好"}],"stop_reason":"end_turn"}`))
		if err != nil {
			t.Fatalf("响应转换失败: %v", err)
		}
		if choice(t, decode(t, res))["message"].(map[string]any)["content"] != "你好" {
			t.Fatalf("响应没翻回 OpenAI 形状: %s", res)
		}
		if _, ok := tr.Stream().(*AnthropicToOpenAIStream); !ok {
			t.Fatal("流式方向应当是从 Anthropic 翻回 OpenAI")
		}
	})

	t.Run("anthropic 客户端 → openai 上游", func(t *testing.T) {
		tr, _ := NewTranslator(ProtocolAnthropic, ProtocolOpenAI)
		body, _, err := tr.Request([]byte(`{"model":"m","max_tokens":10,"messages":[{"role":"user","content":[{"type":"text","text":"hi"}]}]}`), Options{})
		if err != nil {
			t.Fatalf("请求转换失败: %v", err)
		}
		out := decode(t, body)
		if out["messages"].([]any)[0].(map[string]any)["role"] != "user" {
			t.Fatalf("应当转成 OpenAI 的 messages 形状: %v", out)
		}
		res, _, err := tr.Response([]byte(`{"id":"chatcmpl-1","model":"m","choices":[{"index":0,"message":{"role":"assistant","content":"你好"},"finish_reason":"stop"}]}`))
		if err != nil {
			t.Fatalf("响应转换失败: %v", err)
		}
		if decode(t, res)["type"] != "message" {
			t.Fatalf("响应没翻回 Anthropic 形状: %s", res)
		}
		if _, ok := tr.Stream().(*OpenAIToAnthropicStream); !ok {
			t.Fatal("流式方向应当是从 OpenAI 翻回 Anthropic")
		}
	})
}

func TestAnthropicRequestToOpenAIStreamOptions(t *testing.T) {
	// Anthropic 的流一定带 usage，OpenAI 的默认不带：不主动要，token 全记成 0
	out, _ := toOpenAI(t, anthropicWithFields(`"model":"m","stream":true`))
	opts, ok := out["stream_options"].(map[string]any)
	if !ok || opts["include_usage"] != true {
		t.Fatalf("流式请求应当注入 include_usage: %v", out)
	}

	// 非流式不注入：多带一个字段就可能让挑剔的上游 400
	out, _ = toOpenAI(t, anthropicWithFields(`"model":"m"`))
	if _, ok := out["stream_options"]; ok {
		t.Fatalf("非流式不该注入 stream_options: %v", out)
	}
}

func TestAnthropicToOpenAIToolChanges(t *testing.T) {
	const addition = `{"type":"tool_addition","tool":{"type":"tool_definition","definition":{"name":"f","input_schema":{"type":"object"}}}}`
	const top = `{"name":"f","description":"top","input_schema":{"type":"object"}}`
	const weather = `{"name":"get_weather","input_schema":{"type":"object"}}`
	const dbSchema = `{"type":"object","properties":{"sql":{"type":"string"}}}`
	for _, tc := range []struct {
		name, tools, blocks, wantTools, mid string
		notes                               []Note
	}{
		{"引用", `{"name":"mcp__x","input_schema":{"type":"object"}},` + weather,
			`{"type":"text","text":"tools surfacing now"},
						{"type":"tool_addition","tool":{"type":"tool_reference","name":"mcp__x"}},
						{"type":"tool_addition","tool":{"type":"tool_reference","name":"get_weather"}}`,
			`{"type":"function","function":{"name":"mcp__x","parameters":{"type":"object"}}},
						{"type":"function","function":{"name":"get_weather","parameters":{"type":"object"}}}`,
			`{"role":"system","content":"tools surfacing now"},`, []Note{NoteDroppedToolChange}},
		{"内联", "", `{"type":"tool_addition","tool":{"type":"tool_definition","definition":{
					"name":"db_query","description":"read-only sql","input_schema":` + dbSchema + `}}}`,
			`{"type":"function","function":{"name":"db_query","description":"read-only sql","parameters":` + dbSchema + `}}`, "",
			[]Note{NoteMergedToolDefinition, NoteDroppedToolChange, NoteDroppedEmptyMessage}},
		{"幂等", "", addition + "," + addition, `{"type":"function","function":{"name":"f","parameters":{"type":"object"}}}`, "",
			[]Note{NoteMergedToolDefinition, NoteDroppedToolChange, NoteDroppedEmptyMessage}},
		{"顶层优先", top, addition, `{"type":"function","function":{"name":"f","description":"top","parameters":{"type":"object"}}}`, "",
			[]Note{NoteDroppedToolChange, NoteDroppedEmptyMessage}},
		{"撤回保留工具", weather, `{"type":"tool_removal","tool":{"type":"tool_reference","name":"get_weather"}}`,
			`{"type":"function","function":{"name":"get_weather","parameters":{"type":"object"}}}`, "", []Note{NoteDroppedToolChange, NoteDroppedEmptyMessage}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			checkRequest(t, AnthropicRequestToOpenAI, `{"max_tokens":10,"tools":[`+tc.tools+`],
						"messages":[`+hiUser+`,{"role":"system","content":[`+tc.blocks+`]},`+hiUser+`]}`,
				`{"model":"","max_tokens":10,"tools":[`+tc.wantTools+`],"messages":[`+hiUser+","+tc.mid+hiUser+`]}`, tc.notes...)
		})
	}
}

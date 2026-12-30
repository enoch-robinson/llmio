package bridge

import (
	"encoding/json"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/tidwall/gjson"
)

// 请求互转的测试。
//
// 这一层要钉的不是"能转"，而是**转错了会不会被发现**：工具调用参数有没有丢、
// tool_use 与 tool_result 有没有配上对、表达不了的东西是拒绝还是悄悄丢掉。因此
// 每个用例都同时看两样东西：转换结果，以及 []Note（有损改写的记录）。

func decode[T any](t *testing.T, raw []byte) T {
	t.Helper()
	var out T
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("结果不是合法 JSON: %v\n%s", err, raw)
	}
	return out
}

type requestConverter func([]byte, Options) ([]byte, []Note, error)

func rejected(t *testing.T, convert requestConverter, body, wantField string) *Unsupported {
	t.Helper()
	raw, notes, err := convert([]byte(body), Options{})
	unsupported, ok := err.(*Unsupported)
	if !ok || unsupported == nil {
		t.Fatalf("期望 *Unsupported，得到 %T: %v", err, err)
	}
	requireEqual(t, "拒绝字段", unsupported.Field, wantField)
	if !strings.Contains(err.Error(), "cannot bridge") {
		t.Fatalf("错误文本应说明是桥接的问题: %v", err)
	}
	if raw != nil || notes != nil {
		t.Fatalf("拒绝时不能返回可派发的请求或转换记录: %s %v", raw, notes)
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
	_, empty, err := OpenAIRequestToAnthropic([]byte(openAIWithFields(`"max_tokens":10`)), Options{})
	if err != nil || empty != nil {
		t.Fatalf("无改写时应当给 nil: %v, %v", empty, err)
	}
	// 去重但保持首次出现的次序
	var got noteList
	got.record(NoteDroppedUser)
	got.record(NoteDroppedSeed)
	got.record(NoteDroppedUser)
	requireExactNotes(t, got, NoteDroppedUser, NoteDroppedSeed)
}

func openAIWithFields(fields string) string {
	if fields != "" {
		fields = "," + fields
	}
	return `{"messages":[` + hiUser + `]` + fields + `}`
}

func anthropicWithFields(fields string) string {
	return `{"max_tokens":10,"messages":[` + hiBlocks + `],` + fields + `}`
}

func blockMessage(role string, blocks ...string) string {
	return `{"role":"` + role + `","content":[` + strings.Join(blocks, ",") + `]}`
}

func openAIHistory(messages ...string) string {
	return `{"messages":[` + strings.Join(messages, ",") + `]}`
}

func anthropicHistory(messages ...string) string {
	return `{"max_tokens":10,"messages":[` + strings.Join(messages, ",") + `]}`
}

func requireEqual(t *testing.T, field string, got, want any) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("%s: 期望 %#v，实际 %#v", field, want, got)
	}
}

func requireJSON(t *testing.T, got any, want string) {
	t.Helper()
	requireEqual(t, "JSON", got, decode[any](t, []byte(want)))
}

func checkRequest(t *testing.T, convert requestConverter, body, want string, notes ...Note) []byte {
	t.Helper()
	raw, got, err := convert([]byte(body), Options{})
	if err != nil {
		t.Fatalf("%s: %v", body, err)
	}
	requireJSON(t, decode[any](t, raw), want)
	requireExactNotes(t, got, notes...)
	return raw
}

const (
	hiUser      = `{"role":"user","content":"hi"}`
	hiBlocks    = `{"role":"user","content":[{"type":"text","text":"hi"}]}`
	pngBlock    = `{"type":"image","source":{"type":"base64","media_type":"image/png","data":"QUJD"}}`
	pngURL      = `{"type":"image_url","image_url":{"url":"data:image/png;base64,QUJD"}}`
	webBlock    = `{"type":"image","source":{"type":"url","url":"https://a/b.png"}}`
	webURL      = `{"type":"image_url","image_url":{"url":"https://a/b.png"}}`
	twoTexts    = `[{"type":"text","text":"第一段"},{"type":"text","text":"第二段"}]`
	streamUsage = `,"stream":true,"stream_options":{"include_usage":true}`
	openAIHi    = `{"model":"","max_tokens":10,"messages":[` + hiUser + `]`
	anthropicHi = `{"model":"","max_tokens":8192,"messages":[` + hiBlocks + `]`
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
			if err != nil || decode[map[string]any](t, raw)["max_tokens"] != float64(tc.want) {
				t.Fatalf("max_tokens 应为 %d: %s %v", tc.want, raw, err)
			}
			requireExactNotes(t, notes, tc.notes...)
		})
	}
}

type rejectionCase struct {
	name, body, field string
}

func checkRejections(t *testing.T, convert requestConverter, cases []rejectionCase) {
	t.Helper()
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rejected(t, convert, tc.body, tc.field)
		})
	}
}

func TestOpenAIToAnthropicRejectsObservableLoss(t *testing.T) {
	checkRejections(t, OpenAIRequestToAnthropic, []rejectionCase{
		{"n>1", openAIWithFields(`"n":4`), "n"},
		{"优先拒绝 n", openAIWithFields(`"logprobs":true,"presence_penalty":1,"n":2`), "n"},
		{"工具缺 ID 且参数非法", openAIHistory(hiUser, `{"role":"assistant","tool_calls":[{"function":{"arguments":"[]"}}]}`), "messages[1].tool_calls[0].id"},
		{"presence_penalty", openAIWithFields(`"presence_penalty":0.5`), "presence_penalty"},
		{"frequency_penalty", openAIWithFields(`"frequency_penalty":-0.5`), "frequency_penalty"},
		{"logprobs", openAIWithFields(`"logprobs":true`), "logprobs"},
		{"top_logprobs", openAIWithFields(`"top_logprobs":3`), "top_logprobs"},
		{"response_format 未知 type", openAIWithFields(`"response_format":{"type":"yaml"}`), "response_format"},
		{"json_schema 缺 schema", openAIWithFields(`"response_format":{"type":"json_schema"}`), "response_format.json_schema"},
		{"未知 role", openAIHistory(hiUser, `{"role":"critic","content":"x"}`), "messages[1].role"},
		{"未知 content 块", openAIHistory(blockMessage("user", `{"type":"audio","text":"x"}`)), "messages[0].content[].type"},
		{"助手消息里的图片", openAIHistory(hiUser, blockMessage("assistant", webURL)), "messages[1].content[].type"},
		{"图片缺 url", openAIHistory(blockMessage("user", `{"type":"image_url","image_url":{}}`)), "messages[0].content[].image_url"},
		{"工具图片缺对象", openAIToolHistory("查图", openAIToolResult(`[{"type":"image_url"}]`)), "messages[2].content[].image_url"},
		{"工具图片 URL 非法", openAIToolHistory("查图", openAIToolResult(`[{"type":"image_url","image_url":{"url":"ftp://a"}}]`)), "messages[2].content[].image_url"},
		{"工具结果类型不支持", openAIToolHistory("查", openAIToolResult(`[{"type":"audio"}]`)), "messages[2].content[].type"},
		{"工具类型不是 function", openAIWithFields(`"tools":[{"type":"web_search","function":{"name":"f"}}]`), "tools[0].type"},
		{"工具调用参数不是对象", openAIHistory(hiUser, `{"role":"assistant","tool_calls":[{"id":"c1","function":{"name":"f","arguments":"[1,2]"}}]}`), "messages[1].tool_calls[0].function.arguments"},
		{"工具调用没有 id", openAIHistory(hiUser, `{"role":"assistant","tool_calls":[{"function":{"name":"f","arguments":"{}"}}]}`), "messages[1].tool_calls[0].id"},
		{"历史以助手开头", openAIHistory(`{"role":"assistant","content":"我先说一句"}`), "messages[0].role"},
		{"没有任何消息", openAIHistory(`{"role":"system","content":"只有系统"}`), "messages"},
		{"tool_choice 认不出", openAIWithFields(`"tool_choice":"somehow"`), "tool_choice"},
		{"tool_choice 形状认不出", openAIWithFields(`"tool_choice":{"type":"function"}`), "tool_choice"},
		{"图片源认不出", openAIHistory(blockMessage("user", `{"type":"image_url","image_url":{"url":"ftp://a/b.png"}}`)), "image_url.url"},
		{"data URL 缺逗号", openAIHistory(blockMessage("user", `{"type":"image_url","image_url":{"url":"data:image/png;base64"}}`)), "image_url.url"},
		{"data URL 不是 base64", openAIHistory(blockMessage("user", `{"type":"image_url","image_url":{"url":"data:image/png,abc"}}`)), "image_url.url"},
		{"content 既不是字符串也不是数组", openAIHistory(`{"role":"user","content":42}`), "messages[0].content"},
		{"system 的 content 形状不对", openAIHistory(`{"role":"system","content":42}`, hiUser), "messages[0].content"},
		{"tool 消息的 content 形状不对", openAIHistory(hiUser, `{"role":"tool","tool_call_id":"c1","content":42}`), "messages[1].content"},
		{"助手消息的 content 形状不对", openAIHistory(hiUser, `{"role":"assistant","content":42}`), "messages[1].content"},
		{"整份请求不是 JSON", `{`, "body"},
	})
}

type requestCase struct {
	name, in, want string
	notes          []Note
}

func TestOpenAIToAnthropicFields(t *testing.T) {
	const schema = `{"type":"object","properties":{"a":{"type":"string"}}}`
	const weather = `{"name":"get_weather","description":"查天气"`
	const params = `{"type":"object","properties":{"city":{"type":"string"}}}`
	for _, tc := range []requestCase{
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
			want := anthropicHi + tc.want + `}`
			notes := append([]Note{NoteDefaultedMaxTokens}, tc.notes...)
			checkRequest(t, OpenAIRequestToAnthropic, openAIWithFields(tc.in), want, notes...)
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
				anthropicHi+extra+`}`, NoteDefaultedMaxTokens)
		})
	}
}

func TestOpenAIToAnthropicParallelToolCalls(t *testing.T) {
	const tools = `"tools":[{"type":"function","function":{"name":"f","parameters":{"type":"object"}}}]`
	const translated = `,"tools":[{"name":"f","input_schema":{"type":"object"}}]`
	const serial = `"parallel_tool_calls":false`
	const auto = `,"tool_choice":{"type":"auto","disable_parallel_tool_use":true}`
	for _, tc := range []struct{ name, in, want string }{
		{"默认选择", tools + `,` + serial, translated + auto},
		{"流式 auto", tools + `,"stream":true,"tool_choice":"auto",` + serial, translated + auto + `,"stream":true`},
		{"required", tools + `,"tool_choice":"required",` + serial, translated + `,"tool_choice":{"type":"any","disable_parallel_tool_use":true}`},
		{"指定函数", tools + `,"tool_choice":{"type":"function","function":{"name":"f"}},` + serial, translated + `,"tool_choice":{"type":"tool","name":"f","disable_parallel_tool_use":true}`},
		{"none", tools + `,"tool_choice":"none",` + serial, ""},
		{"无工具", serial, ""},
		{"空工具列表", `"tools":[],` + serial, ""},
		{"未指定并行", tools, translated},
		{"允许并行", tools + `,"parallel_tool_calls":true`, translated},
		{"允许并行且必选", tools + `,"tool_choice":"required","parallel_tool_calls":true`, translated + `,"tool_choice":{"type":"any"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			checkRequest(t, OpenAIRequestToAnthropic, openAIWithFields(tc.in), anthropicHi+tc.want+`}`, NoteDefaultedMaxTokens)
		})
	}
}

func openAIToolHistory(question string, following ...string) string {
	messages := []string{
		`{"role":"user","content":"` + question + `"}`,
		`{"role":"assistant","tool_calls":[{"id":"call_1","function":{"name":"f","arguments":"{}"}}]}`,
	}
	return openAIHistory(append(messages, following...)...)
}

func openAIToolResult(content string) string {
	return `{"role":"tool","tool_call_id":"call_1","content":` + content + `}`
}

func TestOpenAIToAnthropicMessageHygiene(t *testing.T) {
	const text = `{"type":"text","text":"有内容"}`
	valid := blockMessage("user", text)
	const empty = `{"type":"text","text":"   "}`
	const orphan = `{"role":"tool","tool_call_id":"call_不存在","content":"谁的结果"}`
	for _, tc := range []requestCase{
		{"空 system", `{"role":"system","content":"   "},` + hiUser, hiBlocks, nil},
		{"三个连续 user", `{"role":"user","content":"第一句"},{"role":"user","content":"第二句"},{"role":"user","content":"第三句"}`,
			blockMessage("user", `{"type":"text","text":"第一句"}`, `{"type":"text","text":"第二句"}`, `{"type":"text","text":"第三句"}`), nil},
		{"空文本", blockMessage("user", text, empty), valid, []Note{NoteDroppedEmptyText}},
		{"重复空文本只记一次", blockMessage("user", empty, text, `{"type":"text","text":""}`), valid, []Note{NoteDroppedEmptyText}},
		{"空助手不隔断合并", `{"role":"user","content":"真问题"},{"role":"assistant","content":""},{"role":"user","content":"接着问"}`,
			blockMessage("user", `{"type":"text","text":"真问题"}`, `{"type":"text","text":"接着问"}`), []Note{NoteDroppedEmptyMessage}},
		{"空数组", `{"role":"user","content":[]},` + valid, valid, []Note{NoteDroppedEmptyMessage}},
		{"空白用户", `{"role":"user","content":"   "},` + valid, valid, []Note{NoteDroppedEmptyMessage}},
		{"孤儿不影响正文", hiUser + "," + orphan, hiBlocks, []Note{NoteReorderedToolResult, NoteDroppedOrphanToolResult}},
		{"纯孤儿轮消失", hiUser + `,{"role":"assistant","content":"在呢"},` + orphan,
			hiBlocks + "," + blockMessage("assistant", `{"type":"text","text":"在呢"}`), []Note{NoteDroppedOrphanToolResult, NoteDroppedEmptyMessage}},
		{"base64 和 detail", blockMessage("user", text, `{"type":"image_url","image_url":{"url":"data:image/png;base64,QUJD","detail":"high"}}`),
			blockMessage("user", text, pngBlock), []Note{NoteDroppedImageDetail}},
		{"URL", blockMessage("user", webURL), blockMessage("user", webBlock), []Note{NoteImageByURL}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			checkRequest(t, OpenAIRequestToAnthropic, openAIHistory(tc.in),
				`{"model":"","max_tokens":8192,"messages":[`+tc.want+`]}`, append([]Note{NoteDefaultedMaxTokens}, tc.notes...)...)
		})
	}
	checkRequest(t, OpenAIRequestToAnthropic, `{"messages":[{"role":"system","content":`+twoTexts+`},`+hiUser+`]}`,
		`{"model":"","max_tokens":8192,"system":"第一段第二段","messages":[`+hiBlocks+`]}`, NoteDefaultedMaxTokens)
	rejected(t, OpenAIRequestToAnthropic, `{"messages":[{"role":"system","content":[`+webURL+`]},`+hiUser+`]}`, "messages[0].content[].type")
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
	for _, tc := range []requestCase{
		{"null", `{"role":"user","content":null},` + hiUser, hiUser, []Note{NoteDroppedEmptyMessage}},
		{"空数组", `{"role":"user","content":[]},` + hiBlocks, hiUser, []Note{NoteDroppedEmptyMessage}},
		{"中途 system", mid, mid, nil},
		{"空 system", `{"role":"system","content":"   "},` + hiUser, hiUser, []Note{NoteDroppedEmptyText, NoteDroppedEmptyMessage}},
		{"system 思考", blockMessage("system", thinking, answer), `{"role":"system","content":"答案"}`, []Note{NoteDroppedThinking}},
		{"用户思考", blockMessage("user", thinking, answer), `{"role":"user","content":"答案"}`, []Note{NoteDroppedThinking}},
		{"用户空文本", blockMessage("user", blank, answer), `{"role":"user","content":"答案"}`, []Note{NoteDroppedEmptyText}},
		{"用户多段", `{"role":"user","content":` + twoTexts + `}`, `{"role":"user","content":"第一段第二段"}`, nil},
		{"URL", blockMessage("user", webBlock), blockMessage("user", webURL), nil},
		{"正文图文合并文本", blockMessage("user", answer, webBlock, answer),
			blockMessage("user", `{"type":"text","text":"答案答案"}`, webURL), []Note{NoteFlattenedContentOrder}},
		{"助手思考", hiBlocks + "," + blockMessage("assistant", thinking, answer), hiUser + "," + assistant, []Note{NoteDroppedThinking}},
		{"助手脱敏思考", hiBlocks + "," + blockMessage("assistant", `{"type":"redacted_thinking","data":"xxx"}`),
			hiUser, []Note{NoteDroppedThinking, NoteDroppedEmptyMessage}},
		{"空助手", hiBlocks + "," + blockMessage("assistant"), hiUser, []Note{NoteDroppedEmptyMessage}},
		{"助手空文本", hiBlocks + "," + blockMessage("assistant", blank, answer), hiUser + "," + assistant, []Note{NoteDroppedEmptyText}},
		{"历史工具不补 ID", blockMessage("assistant", `{"type":"tool_use","name":"f","input":null}`),
			`{"role":"assistant","tool_calls":[{"id":"","type":"function","function":{"name":"f","arguments":"{}"}}]}`, nil},
		{"工具缺 input", hiBlocks + "," + blockMessage("assistant", `{"type":"tool_use","id":"toolu_1","name":"f"}`),
			hiUser + `,{"role":"assistant","tool_calls":[{"id":"toolu_1","type":"function","function":{"name":"f","arguments":"{}"}}]}`, nil},
		{"正文与工具", hiBlocks + "," + blockMessage("assistant", answer, `{"type":"tool_use","id":"toolu_1","name":"f","input":{"a": 1}}`),
			hiUser + `,{"role":"assistant","content":"答案","tool_calls":[{"id":"toolu_1","type":"function","function":{"name":"f","arguments":"{\"a\": 1}"}}]}`,
			[]Note{NoteFlattenedContentOrder}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			checkRequest(t, AnthropicRequestToOpenAI, anthropicHistory(tc.in), `{"model":"","max_tokens":10,"messages":[`+tc.want+`]}`, tc.notes...)
		})
	}
	for _, role := range []string{"system", "user"} {
		checkRequest(t, AnthropicRequestToOpenAI, anthropicHistory(blockMessage(role, answer, pngBlock)),
			`{"model":"","max_tokens":10,"messages":[`+blockMessage(role, answer, pngURL)+`]}`, NoteFlattenedContentOrder)
	}
}

func TestAnthropicToOpenAIFields(t *testing.T) {
	for _, tc := range []requestCase{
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
			checkRequest(t, AnthropicRequestToOpenAI, anthropicWithFields(tc.in), openAIHi+tc.want+`}`, tc.notes...)
		})
	}
	checkRequest(t, AnthropicRequestToOpenAI, anthropicWithFields(`"system":`+twoTexts),
		`{"model":"","max_tokens":10,"messages":[{"role":"system","content":"第一段第二段"},`+hiUser+`]}`)
}

func anthropicToolHistory(name string, userBlocks ...string) string {
	return anthropicHistory(
		`{"role":"assistant","content":[{"type":"tool_use","id":"toolu_1","name":"`+name+`","input":{}}]}`,
		blockMessage("user", userBlocks...),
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
		{"工具图文保留文本分块", result + `,"content":[` + text + "," + pngBlock + "," + text + `]}`,
			"[" + text + "," + text + "," + pngURL + "]", "", []Note{NoteCarriedToolResultImage}},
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
		name, fields, extra string
	}{
		{"output_config.format", `"output_config":{"format":` + format + `}`, ""},
		{"output_format", `"output_format":` + format, ""},
		{"流式请求带其他配置", `"stream":true,"output_config":{"effort":"high","format":` + format + `}`, streamUsage},
		{"旧格式与其他配置共存", `"output_config":{"effort":"low"},"output_format":` + format, ""},
		{"新格式与空旧字段共存", `"output_config":{"format":` + format + `},"output_format":null`, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			want := openAIHi + tc.extra + `,"response_format":{"type":"json_schema",
                "json_schema":{"name":"response","strict":true,"schema":` + schema + `}}}`
			body := checkRequest(t, AnthropicRequestToOpenAI, anthropicWithFields(tc.fields), want, NoteTranslatedOutputFormat)
			requireEqual(t, "Schema 原文", gjson.GetBytes(body, "response_format.json_schema.schema").Raw, schema)
		})
	}
}

func TestAnthropicToOpenAIRejectsOutputFormat(t *testing.T) {
	const valid = `{"type":"json_schema","schema":{"type":"object"}}`
	checkRejections(t, AnthropicRequestToOpenAI, []rejectionCase{
		{"配置不是对象", anthropicWithFields(`"output_config":[]`), "output_config"},
		{"格式不是对象", anthropicWithFields(`"output_config":{"format":"json_schema"}`), "output_config.format"},
		{"缺少类型", anthropicWithFields(`"output_config":{"format":{"schema":{}}}`), "output_config.format.type"},
		{"未知类型", anthropicWithFields(`"output_config":{"format":{"type":"yaml"}}`), "output_config.format.type"},
		{"缺少 Schema", anthropicWithFields(`"output_config":{"format":{"type":"json_schema"}}`), "output_config.format.schema"},
		{"Schema 为 null", anthropicWithFields(`"output_config":{"format":{"type":"json_schema","schema":null}}`), "output_config.format.schema"},
		{"Schema 不是对象", anthropicWithFields(`"output_config":{"format":{"type":"json_schema","schema":[]}}`), "output_config.format.schema"},
		{"旧格式类型未知", anthropicWithFields(`"output_format":{"type":"unknown"}`), "output_format.type"},
		{"旧格式缺少 Schema", anthropicWithFields(`"output_format":{"type":"json_schema"}`), "output_format.schema"},
		{"新旧约束冲突", anthropicWithFields(`"output_config":{"format":` + valid + `},"output_format":{"type":"json_schema","schema":{"type":"object","required":["id"]}}`), "output_format"},
	})
}

func TestAnthropicToOpenAINoOutputFormat(t *testing.T) {
	const fields = `"stream":true,"top_k":40`
	const want = openAIHi + streamUsage + `}`
	checkRequest(t, AnthropicRequestToOpenAI, anthropicWithFields(fields), want, NoteDroppedTopK)
	for _, extra := range []string{
		`"output_config":null`,
		`"output_config":{}`,
		`"output_config":{"effort":"high","future_option":true}`,
		`"output_config":{"format":null},"output_format":null`,
	} {
		t.Run(extra, func(t *testing.T) {
			checkRequest(t, AnthropicRequestToOpenAI, anthropicWithFields(fields+","+extra), want, NoteDroppedTopK)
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
			body := anthropicHistory(blockMessage(tc.role, `{"type":"`+tc.block+`"}`))
			unsupported := rejected(t, AnthropicRequestToOpenAI, body, "messages[0].content[].type")
			requireEqual(t, "拒绝原因", unsupported.Reason, tc.reason)
		})
	}
}

func TestAnthropicToOpenAIRejects(t *testing.T) {
	checkRejections(t, AnthropicRequestToOpenAI, []rejectionCase{
		{"content 对象", anthropicHistory(`{"role":"user","content":{"type":"text","text":"你好"}}`), "body"},
		{"content 数值", anthropicHistory(`{"role":"user","content":42}`), "body"},
		{"消息不是对象", anthropicHistory(`"你好"`), "body"},
		{"system 非文本", anthropicWithFields(`"system":[` + webBlock + `]`), "system"},
		{"system 数值", anthropicWithFields(`"system":42`), "system"},
		{"system 坏图片", anthropicHistory(blockMessage("system", `{"type":"image","source":{"type":"base64"}}`)), "image.source"},
		{"system 工具", anthropicHistory(blockMessage("system", `{"type":"tool_use","id":"t","name":"f","input":{}}`)), "messages[0].content[].type"},
		{"用户工具变更", anthropicHistory(blockMessage("user", `{"type":"tool_addition","tool":{"type":"tool_reference","name":"f"}}`)), "messages[0].content[].type"},
		{"工具结果类型", anthropicHistory(blockMessage("user", `{"type":"tool_result","tool_use_id":"t","content":42}`)), "tool_result.content"},
		{"工具结果文档", anthropicToolHistory("f", `{"type":"tool_result","tool_use_id":"toolu_1","content":[
				{"type":"document","source":{"type":"base64","media_type":"application/pdf","data":"AAAA"}}]}`), "tool_result.content"},
		{"整份请求不是 JSON", `{`, "body"},
		// tool 是 OpenAI 的角色，Anthropic 侧没有；system 不在此列——它搬得过去
		{"未知角色", anthropicHistory(blockMessage("tool", `{"type":"text","text":"x"}`)), "messages[0].role"},
		{"未知内容块", anthropicHistory(blockMessage("user", `{"type":"document","source":{}}`)), "messages[0].content[].type"},
		{"助手消息里的未知块", anthropicHistory(hiBlocks, blockMessage("assistant", `{"type":"document"}`)), "messages[1].content[].type"},
		{"图片缺 source", anthropicHistory(blockMessage("user", `{"type":"image"}`)), "image.source"},
		{"base64 图片缺字段", anthropicHistory(blockMessage("user", `{"type":"image","source":{"type":"base64","media_type":"image/png"}}`)), "image.source"},
		{"url 图片缺 url", anthropicHistory(blockMessage("user", `{"type":"image","source":{"type":"url"}}`)), "image.source"},
		{"图片源类型认不出", anthropicHistory(blockMessage("user", `{"type":"image","source":{"type":"file","url":"x"}}`)), "image.source.type"},
		{"tool_choice 类型认不出", anthropicWithFields(`"tool_choice":{"type":"whatever"}`), "tool_choice.type"},
		{"tool_choice 指定函数却没给名字", anthropicWithFields(`"tool_choice":{"type":"tool"}`), "tool_choice.name"},
		{"没有消息", anthropicHistory(), "messages"},
		{"消息都转没了", anthropicHistory(blockMessage("user")), "messages"},
	})
}

func TestNewTranslator(t *testing.T) {
	for _, tc := range []struct {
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
	} {
		tr, ok := NewTranslator(tc.client, tc.upstream)
		requireEqual(t, string(tc.client)+" → "+string(tc.upstream), ok, tc.want)
		if ok {
			requireEqual(t, "客户端", tr.From(), tc.client)
			requireEqual(t, "上游", tr.To(), tc.upstream)
		} else {
			requireEqual(t, "同协议或不支持的方向", tr, (*Translator)(nil))
		}
	}
}

func TestTranslatorBothWays(t *testing.T) {
	const openAI = `{"id":"chatcmpl-1","model":"m","choices":[{"index":0,"message":{"role":"assistant","content":"你好"},"finish_reason":"stop"}]`
	const anthropic = `{"id":"msg_1","type":"message","role":"assistant","model":"m","content":[{"type":"text","text":"你好"}],"stop_reason":"end_turn"`
	t.Run("openai 客户端 → anthropic 上游", func(t *testing.T) {
		tr, _ := NewTranslator(ProtocolOpenAI, ProtocolAnthropic)
		checkRequest(t, tr.Request, `{"model":"m","messages":[`+hiUser+`]}`,
			`{"model":"m","max_tokens":`+strconv.Itoa(DefaultMaxTokens)+`,"messages":[`+hiBlocks+`]}`, NoteDefaultedMaxTokens)
		requireCompletion(t, response(t, tr.Response, anthropic+`}`), openAI+`,"object":"chat.completion"}`)
		if _, ok := tr.Stream().(*AnthropicToOpenAIStream); !ok {
			t.Fatal("流式方向应当是从 Anthropic 翻回 OpenAI")
		}
	})
	t.Run("anthropic 客户端 → openai 上游", func(t *testing.T) {
		tr, _ := NewTranslator(ProtocolAnthropic, ProtocolOpenAI)
		checkRequest(t, tr.Request, `{"model":"m","max_tokens":10,"messages":[`+hiBlocks+`]}`,
			`{"model":"m","max_tokens":10,"messages":[`+hiUser+`]}`)
		requireJSON(t, response(t, tr.Response, openAI+`}`), anthropic+`,"stop_sequence":null}`)
		if _, ok := tr.Stream().(*OpenAIToAnthropicStream); !ok {
			t.Fatal("流式方向应当是从 OpenAI 翻回 Anthropic")
		}
	})
}

func TestAnthropicRequestToOpenAIStreamOptions(t *testing.T) {
	const base = `{"model":"m","max_tokens":10,"messages":[` + hiUser + `]`
	// Anthropic 的流一定带 usage，OpenAI 的默认不带：不主动要，token 全记成 0
	checkRequest(t, AnthropicRequestToOpenAI, anthropicWithFields(`"model":"m","stream":true`), base+streamUsage+`}`)
	// 非流式不注入：多带一个字段就可能让挑剔的上游 400
	checkRequest(t, AnthropicRequestToOpenAI, anthropicWithFields(`"model":"m"`), base+`}`)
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

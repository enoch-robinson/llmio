package handler

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/atopos31/llmio/consts"
	"github.com/atopos31/llmio/models"
	"github.com/atopos31/llmio/privacy"
	"github.com/atopos31/llmio/service"
	"github.com/tidwall/gjson"
)

// 同一个标签同时出现在两个工具、多个字段中。只有 send.to 是整值且
// 工具、路径和类别都获授权；URL 即使误配为允许也必须保持遮盖。
func TestPrivacyCrossProviderTools(t *testing.T) {
	for _, scope := range []string{"expanded", "focused"} {
		t.Run(scope, func(t *testing.T) { checkCrossProviderTools(t, scope) })
	}
}

func checkCrossProviderTools(t *testing.T, scope string) {
	for _, route := range exitRoutes() {
		if route.client.style == route.upstream.style {
			continue
		}
		t.Run(route.name, func(t *testing.T) {
			must := func(err error) {
				t.Helper()
				if err != nil {
					t.Fatal(err)
				}
			}
			var primaryCalls, backupCalls atomic.Int32
			primary := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				primaryCalls.Add(1)
				captureExitRequest(t, "primary tool request", r, "messages.0.content")
				http.Error(w, exitError+" "+exitTicket, 502)
			}))
			defer primary.Close()
			captured := make(chan string, 3)
			backup := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				attempt := backupCalls.Add(1)
				raw := captureExitRequest(t, "backup tool request", r, "messages.0.content")
				tag := strings.TrimPrefix(exitInput(raw, "messages.0.content"), exitAuth)
				if len(tag) < 12 || attempt > 3 {
					t.Error("unexpected backup request")
					w.WriteHeader(500)
					return
				}
				captured <- tag
				toolPath := "tools.0.name"
				if route.upstream.style == consts.StyleOpenAI {
					toolPath = "tools.0.function.name"
				}
				if gjson.GetBytes(raw, toolPath).Str != "send" || gjson.GetBytes(raw, "tools.#").Int() != 2 {
					t.Error("tool schemas lost on backup")
				}
				w.Header().Set("X-Internal", exitError)
				writeToolReply(w, route.upstream.style, tag, gjson.GetBytes(raw, "stream").Bool(), attempt == 3)
			}))
			defer backup.Close()
			cfg := setupPrivacyScope(t, primary.URL, scope)
			db := models.DB
			var link models.ModelWithProvider
			must(db.First(&link).Error)
			must(db.Model(&models.Model{}).Where("id=?", link.ModelID).Updates(map[string]any{"prefer_direct": false, "max_retry": 2}).Error)
			must(db.Model(&link).Updates(map[string]any{"tool_call": true, "structured_output": true}).Error)
			must(db.Model(&models.Provider{}).Where("id=?", link.ProviderID).Update("type", route.client.style).Error)
			alt := models.Provider{Name: "tool-backup", Type: route.upstream.style, Config: `{"base_url":"` + backup.URL + `","api_key":"testing"}`}
			must(db.Create(&alt).Error)
			must(db.Create(&models.ModelWithProvider{ModelID: link.ModelID, ProviderID: alt.ID, ProviderModel: "backup-model", ToolCall: new(true), StructuredOutput: new(true), Status: new(true), Weight: 1, Backup: new(true)}).Error)
			p := &cfg.Policies[0]
			p.Retention = "sanitized"
			p.Tools = []privacy.Permission{
				{Tool: "send", Path: "/to", Kind: "TOKEN"},
				{Tool: "send", Path: "/wrong", Kind: "EMAIL"},
				{Tool: "send", Path: "/url", Kind: "TOKEN"},
			}
			publish(t, cfg)
			router := exitRouter(route.client.route, route.client.handler)
			schema := `{"name":%q,"input_schema":{"type":"object"}}`
			if route.client.style == consts.StyleOpenAI {
				schema = `{"type":"function","function":{"name":%q,"parameters":{"type":"object"}}}`
			}
			request := fmt.Sprintf(exitMessages, exitAuth+exitTicket)
			request = request[:len(request)-1] + `,"tools":[` + fmt.Sprintf(schema, "send") + `,` + fmt.Sprintf(schema, "preview") + `]`
			var prior string
			var streamLog uint
			for i, mode := range []string{"json", "sse", "invalid_identity"} {
				stream := i != 0
				w := exitRequest(router, route.client.route, fmt.Sprintf(`%s,"stream":%t}`, request, stream))
				if primaryCalls.Load() != int32(i+1) || backupCalls.Load() != int32(i+1) {
					t.Fatalf("%s: HTTP %d primary=%d backup=%d", mode, w.Code, primaryCalls.Load(), backupCalls.Load())
				}
				var tag string
				select {
				case tag = <-captured:
				default:
					t.Fatal("missing backup marker")
				}
				if tag == prior {
					t.Fatal("mapping reused across requests")
				}
				prior = tag
				body := w.Body.String()
				invalid := i == 2
				checkPrivateExit(t, "tool response", fmt.Sprint(w.Header(), strings.ReplaceAll(body, exitTicket, "")))
				if invalid {
					if strings.Contains(body, exitTicket) || strings.Contains(body, "[DONE]") || strings.Contains(body, "message_stop") {
						t.Errorf("%s: ambiguous call restored a value or finished normally", mode)
					}
				} else {
					if w.Code != 200 || strings.Count(body, exitTicket) != 1 {
						t.Errorf("%s: HTTP %d, restored %d values", mode, w.Code, strings.Count(body, exitTicket))
					}
					checkToolReply(t, route.client.style, body, tag, stream)
				}
				waitFor(t, "tool logs", func() bool { return len(service.RunningLogs()) == 0 })
				flushAsyncLogs(t)
				trace := w.Header().Get("X-LLMIO-Trace")
				var ev models.PrivacyEvent
				must(db.Where("trace=?", trace).First(&ev).Error)
				if ev.Attempts != 2 || ev.Protocol != route.client.style || (!invalid && (ev.Restored != 1 || ev.Outcome != "ok")) || invalid && (ev.Restored != 0 || ev.Outcome != "stream_failed") {
					t.Errorf("%s: attempts=%d restored=%d outcome=%s", mode, ev.Attempts, ev.Restored, ev.Outcome)
				}
				var logs []models.ChatLog
				must(db.Where("trace_id=?", trace).Order("id").Find(&logs).Error)
				if len(logs) != 2 || logs[0].Backup || logs[0].Status != consts.StatusError || logs[0].ChatIO || !logs[1].Backup || logs[1].UpstreamStyle != route.upstream.style {
					t.Fatal("unexpected failover accounting", mode)
				}
				if invalid {
					if logs[1].ChatIO || logs[1].Status != consts.StatusError {
						t.Error("invalid tool saved as success")
					}
				} else if logs[1].TotalTokens != 7 || logs[1].Status != consts.StatusSuccess {
					t.Errorf("%s: tokens=%d status=%s", mode, logs[1].TotalTokens, logs[1].Status)
				} else if logs[1].ChatIO != stream {
					// JSON 的 url 触发不可安全投影，退回元数据；SSE 只保留安全输入。
					t.Errorf("%s: unexpected IO retention", mode)
				} else if stream {
					streamLog = logs[1].ID
				}
				data, err := json.Marshal([]any{ev, logs})
				must(err)
				checkPrivateExit(t, "tool logs", string(data))
				checkExitAdmin(t, router, "privacy/events?trace="+trace, trace)
			}
			var ios []models.ChatIO
			must(db.Find(&ios).Error)
			if len(ios) != 1 || ios[0].LogId != streamLog || ios[0].OfString != "" || len(ios[0].OfStringArray) != 0 {
				t.Fatalf("io rows=%d", len(ios))
			}
			s := string(ios[0].Input)
			checkPrivateExit(t, "tool projection", s)
			if !strings.Contains(s, "[REDACTED]") || strings.Contains(s, privacy.Prefix) {
				t.Error("unsafe tool projection")
			}
			checkExitAdmin(t, router, fmt.Sprintf("io/%d", streamLog), "[REDACTED]")
		})
	}
}

func writeToolReply(w http.ResponseWriter, style, tag string, stream, invalid bool) {
	args := fmt.Sprintf(`{"to":%[1]q,"copy":%[1]q,"wrong":%[1]q,"url":%[1]q}`, tag)
	if !stream {
		w.Header().Set("Content-Type", "application/json")
		if style == consts.StyleOpenAI {
			fmt.Fprintf(w, `{"choices":[{"index":0,"message":{"role":"assistant","tool_calls":[{"id":"call_a","type":"function","function":{"name":"send","arguments":%[1]q}},{"id":"call_b","type":"function","function":{"name":"preview","arguments":%[1]q}}]},"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":4,"completion_tokens":3,"total_tokens":7}}`, args)
		} else {
			fmt.Fprintf(w, `{"type":"message","role":"assistant","content":[{"type":"tool_use","id":"call_a","name":"send","input":%[1]s},{"type":"tool_use","id":"call_b","name":"preview","input":%[1]s}],"stop_reason":"tool_use","usage":{"input_tokens":4,"output_tokens":3}}`, args)
		}
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	emit := func(data string) {
		io.WriteString(w, "data: "+data+"\n\n")
		w.(http.Flusher).Flush()
	}
	cut := strings.Index(args, tag) + 8
	if style == consts.StyleOpenAI {
		delta := func(call string) { emit(`{"choices":[{"index":0,"delta":{"tool_calls":[` + call + `]}}]}`) }
		delta(fmt.Sprintf(`{"index":0,"id":"call_a","type":"function","function":{"name":"send","arguments":%q}}`, args[:cut]))
		if invalid {
			// 重用通道号，但后半段属于另一个工具。
			delta(fmt.Sprintf(`{"index":0,"id":"call_b","function":{"name":"preview","arguments":%q}}`, args[cut:]))
		} else {
			delta(fmt.Sprintf(`{"index":1,"id":"call_b","type":"function","function":{"name":"preview","arguments":%q}}`, args))
			delta(fmt.Sprintf(`{"index":0,"function":{"arguments":%q}}`, args[cut:]))
		}
		emit(`{"choices":[],"usage":{"prompt_tokens":4,"completion_tokens":3,"total_tokens":7}}`)
		emit("[DONE]")
		return
	}
	emit(`{"type":"message_start","message":{"id":"msg_a","usage":{"input_tokens":4}}}`)
	for i, name := range []string{"send", "preview"} {
		emit(fmt.Sprintf(`{"type":"content_block_start","index":%d,"content_block":{"type":"tool_use","id":"call_%c","name":%q,"input":{}}}`, i, 'a'+i, name))
		for j, part := range []string{args[:cut], args[cut:]} {
			index := i
			if invalid && j == 1 {
				index = 7
			} // 未开始的块不能借用第 0 路的授权。
			emit(fmt.Sprintf(`{"type":"content_block_delta","index":%d,"delta":{"type":"input_json_delta","partial_json":%q}}`, index, part))
		}
		emit(fmt.Sprintf(`{"type":"content_block_stop","index":%d}`, i))
		if invalid {
			break
		}
	}
	emit(`{"type":"message_delta","delta":{"stop_reason":"tool_use"},"usage":{"output_tokens":3}}`)
	emit(`{"type":"message_stop"}`)
}

// 按客户端协议重新组装参数，不用原始 SSE 中的字符串次数代替通道核验。
func checkToolReply(t *testing.T, style, body, tag string, stream bool) {
	t.Helper()
	names, args := map[int]string{}, map[int]string{}
	if stream {
		for line := range strings.SplitSeq(body, "\n") {
			data, ok := strings.CutPrefix(line, "data: ")
			if !ok || data == "[DONE]" {
				continue
			}
			v := gjson.Parse(data)
			if style == consts.StyleOpenAI {
				v.Get("choices.0.delta.tool_calls").ForEach(func(_, call gjson.Result) bool {
					i := int(call.Get("index").Int())
					names[i] += call.Get("function.name").Str
					args[i] += call.Get("function.arguments").Str
					return true
				})
			} else {
				i := int(v.Get("index").Int())
				if v.Get("type").Str == "content_block_start" {
					names[i] = v.Get("content_block.name").Str
				}
				if v.Get("type").Str == "content_block_delta" {
					args[i] += v.Get("delta.partial_json").Str
				}
			}
		}
	} else if style == consts.StyleOpenAI {
		for i, v := range gjson.Get(body, "choices.0.message.tool_calls").Array() {
			names[i] = v.Get("function.name").Str
			args[i] = v.Get("function.arguments").Str
		}
	} else {
		for i, v := range gjson.Get(body, "content").Array() {
			names[i] = v.Get("name").Str
			args[i] = v.Get("input").Raw
		}
	}
	if len(names) != 2 || names[0] != "send" || names[1] != "preview" || len(args) != 2 {
		t.Fatal("unexpected tool lanes")
	}
	for i, raw := range args {
		v := gjson.Parse(raw)
		to := tag
		if i == 0 {
			to = exitTicket
		}
		if !gjson.Valid(raw) || v.Get("to").Str != to || v.Get("wrong").Str != tag || v.Get("url").Str != tag || v.Get("copy").Str != tag {
			t.Errorf("incorrect restoration on lane %d stream=%t", i, stream)
		}
	}
}

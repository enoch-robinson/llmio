package service

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/atopos31/llmio/consts"
)

const sessionHeader = "x-opencode-session"

func TestResolveSessionKeyPriority(t *testing.T) {
	raw := []byte(`{"messages":[{"role":"user","content":"hello world"}]}`)
	for _, tt := range []struct {
		name      string
		header    http.Header
		sessionID string
		want      string
	}{
		{"请求体 session_id 优先级最高", http.Header{"X-Opencode-Session": {"from-header"}}, "from-body", "from-body"},
		{"无请求体时取 x-opencode-session", http.Header{"X-Opencode-Session": {"from-opencode"}}, "", "from-opencode"},
		{"无 opencode 头时取 x-session-id", http.Header{"X-Session-Id": {"from-session-id"}}, "", "from-session-id"},
		{"无 x-session-id 时取 session_id 头", http.Header{"Session_id": {"from-snake"}}, "", "from-snake"},
		{"空值与空白值的头被跳过", http.Header{"X-Opencode-Session": {"   "}, "X-Session-Id": {""}}, "", ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got := ResolveSessionKey(tt.header, tt.sessionID, "m", 1, raw)
			if tt.want == "" {
				if !strings.HasPrefix(got, sessionKeyPrefix) {
					t.Fatalf("ResolveSessionKey() = %q, want 对话根哈希兜底（前缀 %q）", got, sessionKeyPrefix)
				}
			} else if got != tt.want {
				t.Fatalf("ResolveSessionKey() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestResolveSessionKeyFromConversationRootIsStable(t *testing.T) {
	raw1 := []byte(`{"messages":[{"role":"user","content":"同一个对话的首条消息"}]}`)
	raw2 := []byte(`{"messages":[{"role":"user","content":"同一个对话的首条消息"},{"role":"assistant","content":"回复"},{"role":"user","content":"追问"}]}`)
	rawOther := []byte(`{"messages":[{"role":"user","content":"另一个对话"}]}`)

	first := ResolveSessionKey(nil, "", "model-a", 7, raw1)
	if second := ResolveSessionKey(nil, "", "model-a", 7, raw2); second != first {
		t.Errorf("同一对话多轮派生不一致: %q != %q", second, first)
	}
	if other := ResolveSessionKey(nil, "", "model-a", 7, rawOther); other == first {
		t.Errorf("不同对话派生出了相同会话键: %q", other)
	}
	if diffKey := ResolveSessionKey(nil, "", "model-a", 8, raw1); diffKey == first {
		t.Errorf("不同 AuthKey 派生出了相同会话键: %q", diffKey)
	}
	if diffModel := ResolveSessionKey(nil, "", "model-b", 7, raw1); diffModel == first {
		t.Errorf("不同模型派生出了相同会话键: %q", diffModel)
	}
}

// 该用例把旧公式原样保留在测试里，钉住"会话键不因这次优化而漂移"。
func TestConversationSessionKeyMatchesLegacyFormula(t *testing.T) {
	for _, tc := range []struct {
		id    uint
		model string
		root  string
	}{
		{1, "gpt-4o", "hello world"},
		{0, "", ""},
		{42, "model-a", strings.Repeat("粘贴的对话根 ", 1024)},
		{7, "模型-带中文", "root|with|separator"},
	} {
		sum := sha256.Sum256([]byte(fmt.Sprintf("%d|%s|%s", tc.id, tc.model, tc.root)))
		want := sessionKeyPrefix + hex.EncodeToString(sum[:8])
		if got := conversationSessionKey(tc.id, tc.model, tc.root); got != want {
			t.Fatalf("conversationSessionKey(%d,%q,%d bytes) = %q, want %q",
				tc.id, tc.model, len(tc.root), got, want)
		}
	}
}

func TestResolveSessionKeyRandomFallback(t *testing.T) {
	resolve := func(t *testing.T) string {
		t.Helper()
		got := ResolveSessionKey(nil, "", "m", 0, nil)
		if !strings.HasPrefix(got, sessionKeyPrefix) {
			t.Fatalf("ResolveSessionKey() = %q, want 前缀 %q", got, sessionKeyPrefix)
		}
		return got
	}
	t.Run("无法提取对话根时回落到随机值", func(t *testing.T) {
		if got := resolve(t); len(got) <= len(sessionKeyPrefix) {
			t.Fatalf("ResolveSessionKey() = %q, want 前缀以外还有随机内容", got)
		}
	})
	t.Run("随机源异常时退化为时间戳且非空", func(t *testing.T) {
		t.Cleanup(stubRandomChars(func(int) (string, error) {
			return "", errors.New("random source unavailable")
		}))
		if got := resolve(t); got == sessionKeyPrefix {
			t.Fatal("ResolveSessionKey() 返回了只有前缀的空值")
		}
	})
}

func TestConversationRoot(t *testing.T) {
	for _, tt := range []struct {
		name, raw, want string
	}{
		{"openai 字符串 content", `{"messages":[{"role":"system","content":"sys"},{"role":"user","content":"openai 首条"}]}`, "openai 首条"},
		{"openai content block 数组", `{"messages":[{"role":"user","content":[{"type":"text","text":"第一段"},{"type":"text","text":"第二段"}]}]}`, "第一段第二段"},
		{"anthropic 风格 content block", `{"system":"sys","messages":[{"role":"user","content":[{"type":"text","text":"anthropic 首条"}]}]}`, "anthropic 首条"},
		{"openai-res input 数组", `{"input":[{"role":"user","content":[{"type":"input_text","text":"responses 首条"}]}]}`, "responses 首条"},
		{"openai-res input 为字符串", `{"input":"responses 字符串输入"}`, "responses 字符串输入"},
		{"gemini contents parts", `{"contents":[{"parts":[{"text":"gemini 首条"}]}]}`, "gemini 首条"},
		{"gemini 跳过 model 角色", `{"contents":[{"role":"model","parts":[{"text":"模型旧回复"}]},{"role":"user","parts":[{"text":"gemini 用户消息"}]}]}`, "gemini 用户消息"},
		{"role 缺省时视为 user", `{"messages":[{"content":"无角色字段"}]}`, "无角色字段"},
		{"跳过非 user 角色", `{"messages":[{"role":"assistant","content":"助手"},{"role":"user","content":"用户"}]}`, "用户"},
		{"content 缺失时继续向后查找", `{"messages":[{"role":"user"},{"role":"user","content":"后面的用户消息"}]}`, "后面的用户消息"},
		{"空 body", ``, ""},
		{"无法识别结构", `{"foo":"bar"}`, ""},
		{"messages 非数组", `{"messages":"not-an-array"}`, ""},
		{"content 为空串时继续查找", `{"messages":[{"role":"user","content":""},{"role":"user","content":"有效内容"}]}`, "有效内容"},
		{"content 为非法结构时返回空", `{"messages":[{"role":"user","content":{"nested":"object"}}]}`, ""},
		{"input 为空白字符串时落到后续结构", `{"input":"   ","messages":[{"role":"user","content":"退回到 messages"}]}`, "退回到 messages"},
		{"多种载荷共存时优先 messages，与字段顺序无关", `{"contents":[{"parts":[{"text":"第三"}]}],"input":"第二","messages":[{"content":"第一"}]}`, "第一"},
		{"空白 input 回落到首条非空 parts", `{"input":"  ","contents":[{}, {"parts":[{"text":"有效"}]}]}`, "有效"},
		{"gemini contents 无 parts", `{"contents":[{"role":"user"}]}`, ""},
		{"gemini parts 无文本", `{"contents":[{"role":"user","parts":[{"inlineData":{"mimeType":"image/png"}}]}]}`, ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := conversationRoot([]byte(tt.raw)); got != tt.want {
				t.Fatalf("conversationRoot(%s) = %q, want %q", tt.raw, got, tt.want)
			}
		})
	}
}

func TestContentTextArrayPrefersTextThenInputText(t *testing.T) {
	raw := []byte(`{"messages":[{"role":"user","content":[{"type":"input_text","input_text":"来自 input_text"},{"type":"text","text":"来自 text"}]}]}`)
	if got := conversationRoot(raw); got != "来自 input_text来自 text" {
		t.Fatalf("conversationRoot() = %q, want 两个字段都被拼接", got)
	}
}

func TestRenderHeaderValue(t *testing.T) {
	vars := HeaderVars{
		Session:       "llmio-sess-abc",
		SessionID:     "body-session",
		Model:         "gpt-x",
		ProviderModel: "upstream-x",
		TraceID:       "trace123",
		AuthKeyID:     42,
	}
	for _, tt := range []struct {
		name, value, want string
	}{
		{"字面量原样返回", "static-value", "static-value"},
		{"空字面量原样返回", "", ""},
		{"单个 session 占位符", "{{session}}", "llmio-sess-abc"},
		{"session_id 占位符", "{{session_id}}", "body-session"},
		{"model 占位符", "{{model}}", "gpt-x"},
		{"provider_model 占位符", "{{provider_model}}", "upstream-x"},
		{"trace_id 占位符", "{{trace_id}}", "trace123"},
		{"auth_key_id 占位符", "{{auth_key_id}}", "42"},
		{"混排字面量与占位符", "sess-{{session}}-{{model}}", "sess-llmio-sess-abc-gpt-x"},
		{"占位符允许内部空格", "{{  session  }}", "llmio-sess-abc"},
		{"未识别占位符原样保留", "{{unknown}}", "{{unknown}}"},
		{"未识别与已识别混排", "a{{unknown}}b{{model}}", "a{{unknown}}bgpt-x"},
		{"非法占位符语法不匹配", "{{}}", "{{}}"},
		{"单花括号不触发求值", "{session}", "{session}"},
		{"前缀加空占位符", "prefix-", "prefix-"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := renderHeaderValue(tt.value, vars); got != tt.want {
				t.Fatalf("renderHeaderValue(%q) = %q, want %q", tt.value, got, tt.want)
			}
		})
	}
}

func TestRenderHeaderValueUuidIsFreshAndNonEmpty(t *testing.T) {
	first := renderHeaderValue("{{uuid}}", HeaderVars{})
	second := renderHeaderValue("{{uuid}}", HeaderVars{})

	if !strings.HasPrefix(first, sessionKeyPrefix) || !strings.HasPrefix(second, sessionKeyPrefix) {
		t.Fatalf("{{uuid}} 未生成带前缀的值: %q, %q", first, second)
	}
	if first == second {
		t.Errorf("{{uuid}} 两次求值相同: %q", first)
	}
}

func TestRenderHeaderValueEmptySessionFallsBack(t *testing.T) {
	for _, value := range []string{"{{session}}", "{{session_id}}", " {{session}} "} {
		if got := renderHeaderValue(value, HeaderVars{}); !strings.HasPrefix(got, sessionKeyPrefix) {
			t.Errorf("renderHeaderValue(%q) = %q, want 随机兜底", value, got)
		}
	}
}

func TestRenderHeaderValueZeroAuthKeyID(t *testing.T) {
	// auth_key_id 为 0（admin token 调用）时仍应给出非空值，不做兜底替换
	if got := renderHeaderValue("{{auth_key_id}}", HeaderVars{AuthKeyID: 0}); got != "0" {
		t.Fatalf("renderHeaderValue() = %q, want \"0\"", got)
	}
}

func sessionHeaders(value string) map[string]string {
	return map[string]string{sessionHeader: value}
}

func checkHeaderValue(t *testing.T, header http.Header, name, want string) {
	t.Helper()
	if got := header.Get(name); got != want {
		t.Errorf("%s = %q, want %q", name, got, want)
	}
}

func TestBuildHeadersRendersSessionTemplate(t *testing.T) {
	custom := sessionHeaders("{{session}}")
	custom["x-static"] = "keep"
	header := BuildHeaders(http.Header{}, false, custom, false, HeaderVars{Session: "llmio-session-1", Model: "m1"})
	checkHeaderValue(t, header, sessionHeader, "llmio-session-1")
	checkHeaderValue(t, header, "x-static", "keep")
}

func TestBuildHeadersConfiguredHeaderIsNeverEmpty(t *testing.T) {
	for _, tt := range []struct{ name, value string }{
		{"空字面量", ""},
		{"空白字面量", "   "},
		{"求值为空的占位符", "{{session}}"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			header := BuildHeaders(http.Header{}, false, sessionHeaders(tt.value), false, HeaderVars{})
			if got := header.Get(sessionHeader); got == "" {
				t.Fatal("已配置的自定义头为空值，上游会返回 400")
			}
		})
	}
}

func TestBuildHeadersTemplateOverridesForwardedHeader(t *testing.T) {
	src := http.Header{"X-Opencode-Session": {"from-client"}}
	custom := map[string]string{"X-Opencode-Session": "{{session}}"}
	header := BuildHeaders(src, true, custom, false, HeaderVars{Session: "llmio-wins"})
	checkHeaderValue(t, header, "X-Opencode-Session", "llmio-wins")
}

func TestBuildHeadersLiteralStillStripsAcceptEncoding(t *testing.T) {
	// 模板求值不得重新引入 Accept-Encoding（该项目曾因此记录 gzip 二进制导致乱码）
	custom := map[string]string{"Accept-Encoding": "{{session}}"}
	header := BuildHeaders(http.Header{}, false, custom, false, HeaderVars{Session: "s"})
	checkHeaderValue(t, header, "Accept-Encoding", "")
}

func TestSessionHeaderSatisfiesStrictUpstream(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.TrimSpace(r.Header.Get(sessionHeader)) == "" {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			io.WriteString(w, `{"type":"error","error":{"type":"MissingSessionID"}}`)
			return
		}
		io.WriteString(w, `{"id":"ok","choices":[{"message":{"content":"ok"}}]}`)
	}))
	defer upstream.Close()

	call := func(t *testing.T, custom map[string]string, session string, wantStatus int) string {
		t.Helper()
		req, err := http.NewRequest(http.MethodPost, upstream.URL, strings.NewReader("{}"))
		requireNoError(t, err)
		req.Header = BuildHeaders(http.Header{}, false, custom, false, HeaderVars{Session: session})
		res, err := http.DefaultClient.Do(req)
		requireNoError(t, err)
		defer res.Body.Close()
		body, err := io.ReadAll(res.Body)
		requireNoError(t, err)
		if res.StatusCode != wantStatus {
			t.Fatalf("status = %d body=%s, want %d", res.StatusCode, body, wantStatus)
		}
		return req.Header.Get(sessionHeader)
	}

	t.Run("未配置会话头时上游拒绝", func(t *testing.T) {
		call(t, map[string]string{}, "", http.StatusBadRequest)
	})
	t.Run("静态值可以通过但会话不区分", func(t *testing.T) {
		static := sessionHeaders("llmio-fixed")
		first := call(t, static, "", http.StatusOK)
		second := call(t, static, "another", http.StatusOK)
		if first != second {
			t.Errorf("静态值不应随会话变化: %q != %q", first, second)
		}
	})
	t.Run("模板值通过且随会话变化", func(t *testing.T) {
		tmpl := sessionHeaders("{{session}}")
		raw := []byte(`{"messages":[{"role":"user","content":"端到端对话"}]}`)
		key := ResolveSessionKey(nil, "", "mock-model", 1, raw)
		if got := call(t, tmpl, key, http.StatusOK); got != key {
			t.Errorf("session header = %q, want %q", got, key)
		}
		if other := call(t, tmpl, "sess-2", http.StatusOK); other == key {
			t.Error("不同会话应得到不同的 header 值")
		}
	})
}

func TestBalanceChatSessionHeaders(t *testing.T) {
	setupBalanceTestDB(t)
	const key = sessionKeyPrefix + "sample-1"
	const mixed = "{{model}}-{{  session  }}"
	for _, tt := range []struct {
		name, primary, backup string
		primaryStatus, random int
		wantHeaders           []string
	}{
		{"未配置模板", "", "", 200, 0, []string{""}},
		{"仅 session_id", "id-{{session_id}}", "", 200, 0, []string{"id-"}},
		{"仅主路空格混排", mixed, "", 200, 1, []string{"test-model-" + key}},
		{"仅备用配置且主路成功", "", mixed, 200, 1, []string{""}},
		{"仅备用空格混排", "", mixed, 500, 1, []string{"", "test-model-" + key}},
		{"切备共用随机会话键", "{{session}}", "{{session}}", 500, 1, []string{key, key}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			calls := 0
			t.Cleanup(stubRandomChars(func(int) (string, error) {
				calls++
				return fmt.Sprintf("sample-%d", calls), nil
			}))

			var mu sync.Mutex
			var got []string
			upstream := func(status int) string {
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					mu.Lock()
					got = append(got, r.Header.Get(sessionHeader))
					mu.Unlock()
					w.WriteHeader(status)
					io.WriteString(w, `{}`)
				}))
				t.Cleanup(srv.Close)
				return srv.URL
			}
			meta := balanceTestMeta(upstream(tt.primaryStatus), upstream(http.StatusOK))
			for id, value := range map[uint]string{101: tt.primary, 102: tt.backup} {
				if value != "" {
					link := meta.ModelWithProviderMap[id]
					link.CustomerHeaders = sessionHeaders(value)
					meta.ModelWithProviderMap[id] = link
				}
			}
			before := Before{Model: "test-model", raw: []byte(`{"model":"test-model","messages":[]}`)}
			_, log := chatOK(t, consts.StyleOpenAI, before, meta)
			if calls != tt.random || log.Backup != (tt.primaryStatus == 500) {
				t.Errorf("random calls=%d, want %d; backup=%t, primary status=%d", calls, tt.random, log.Backup, tt.primaryStatus)
			}
			mu.Lock()
			defer mu.Unlock()
			if !slices.Equal(got, tt.wantHeaders) {
				t.Errorf("upstream headers = %q, want %q", got, tt.wantHeaders)
			}
		})
	}
}

// stubRandomChars 临时替换随机源，返回还原函数。
func stubRandomChars(fn func(int) (string, error)) func() {
	original := randomChars
	randomChars = fn
	return func() { randomChars = original }
}

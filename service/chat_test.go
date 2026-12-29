package service

import (
	"compress/gzip"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/atopos31/llmio/consts"

	"github.com/atopos31/llmio/providers"
	"github.com/tidwall/gjson"
)

func TestOrdinaryOpenAIKeepsOutputLimits(t *testing.T) {
	setupBalanceTestDB(t)
	for _, tc := range []struct{ style, field, input string }{
		{consts.StyleOpenAIRes, "max_output_tokens", `"input":"hi"`},
		{consts.StyleOpenAI, "max_tokens", `"messages":[{"role":"user","content":"hi"}]`},
		{consts.StyleOpenAI, "max_completion_tokens", `"messages":[{"role":"user","content":"hi"}]`},
	} {
		t.Run(tc.field, func(t *testing.T) {
			up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				body, err := io.ReadAll(req.Body)
				if err != nil || gjson.GetBytes(body, tc.field).Raw != "8192" {
					t.Errorf("missing ordinary API limit %s: %v", tc.field, err)
				}
				if gjson.GetBytes(body, "service_tier").String() != "priority" {
					t.Error("ordinary API service tier was dropped or normalized")
				}
				io.WriteString(w, `{}`)
			}))
			t.Cleanup(up.Close)
			meta := relayTestMeta(up.URL)
			provider := meta.ProviderMap[1]
			provider.Type = tc.style
			meta.ProviderMap[1] = provider
			raw := fmt.Sprintf(`{"model":"test-model",%s,"%s":8192,"service_tier":"priority"}`, tc.input, tc.field)
			before := Before{Model: "test-model", raw: []byte(raw)}
			_, log := chatOK(t, tc.style, before, meta)
			if log.BridgeNotes != "" {
				t.Errorf("unexpected notes: %s", log.BridgeNotes)
			}
		})
	}
}

func TestBuildUpstreamBodyDeletesSessionID(t *testing.T) {
	raw := []byte(`{"model":"local-model","session_id":"owu-session","messages":[{"role":"user","content":"hi"}]}`)
	body, err := buildUpstreamBody(raw, map[string]any{
		"temperature": 0.2,
		"session_id":  "extra-session",
	})
	if err != nil {
		t.Fatalf("buildUpstreamBody() error = %v", err)
	}

	if gjson.GetBytes(body, "session_id").Exists() {
		t.Fatalf("session_id should not be sent upstream, body=%s", string(body))
	}
	if got := gjson.GetBytes(body, "model").String(); got != "local-model" {
		t.Fatalf("model=%q, want local-model", got)
	}
	if got := gjson.GetBytes(body, "temperature").Float(); got != 0.2 {
		t.Fatalf("temperature=%v, want 0.2", got)
	}
}

// Accept-Encoding 必须被剔除：Go Transport 只在自己协商该头时才透明解压响应。
// 若透传客户端的 Accept-Encoding，上游返回的 gzip 字节会被记录进 ChatIO（乱码），
// 且 usage 无法解析（token 统计为 0）。
func TestBuildHeadersConnectionScope(t *testing.T) {
	src := http.Header{
		"Connection": {"keep-alive, X-Local", "x-override"},
		"X-Local":    {"local"}, "X-Override": {"old"}, "Keep-Alive": {"timeout=5"},
		"Proxy-Authorization": {"local"}, "X-Opencode-Session": {"session"},
	}
	h := BuildHeaders(src, true, map[string]string{"X-Override": "configured"}, true, HeaderVars{})
	for _, name := range []string{"Connection", "X-Local", "Keep-Alive", "Proxy-Authorization"} {
		if h.Get(name) != "" {
			t.Errorf("forwarded hop-by-hop header %s", name)
		}
	}
	if h.Get("X-Override") != "configured" || h.Get("X-Opencode-Session") != "session" || src.Get("X-Local") != "local" {
		t.Fatal("lost upstream override, end-to-end session or original headers")
	}
	if BuildHeaders(src, false, nil, true, HeaderVars{}).Get("X-Opencode-Session") != "" {
		t.Fatal("session forwarded without opt-in")
	}
}

func TestBuildHeadersStripsAcceptEncoding(t *testing.T) {
	src := http.Header{}
	src.Set("Accept-Encoding", "gzip, deflate, br")
	src.Set("Accept", "application/json")
	src.Set("X-Trace", "keep-me")

	t.Run("隐私模式只保留安全来源头", func(t *testing.T) {
		h := SafeSource(src)
		if len(h) != 1 || h.Get("Accept") != "application/json" {
			t.Fatal("unexpected private source headers")
		}
	})

	checkStrippedHeader(t, src, "Accept-Encoding", "gzip")
	for _, stream := range []bool{false, true} {
		header := BuildHeaders(src, false, nil, stream, HeaderVars{})
		want := ""
		if stream {
			want = "no"
		}
		if got := header.Get("X-Accel-Buffering"); got != want {
			t.Errorf("stream=%t: X-Accel-Buffering=%q want=%q", stream, got, want)
		}
	}
}

func checkStrippedHeader(t *testing.T, src http.Header, key, value string) {
	t.Helper()
	for _, tc := range []struct {
		name    string
		forward bool
		custom  map[string]string
	}{
		{"透传", true, nil},
		{"非透传", false, nil},
		{"自定义头无法重新引入", true, map[string]string{key: value}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			header := BuildHeaders(src, tc.forward, tc.custom, false, HeaderVars{})
			for _, name := range []string{key, "Authorization", "X-Api-Key", "X-Goog-Api-Key"} {
				if got := header.Get(name); got != "" {
					t.Errorf("unexpected %s=%q", name, got)
				}
			}
			if tc.forward && (header.Get("X-Trace") != "keep-me" || header.Get("Accept") != src.Get("Accept")) {
				t.Errorf("lost forwarded headers: %v", header)
			}
		})
	}
}

// 端到端复现：mock 一个按 Accept-Encoding 返回 gzip 的上游（真实网关/CDN 的常见行为），
// 验证 BuildHeaders → Transport → ProcesserOpenAI 全链路拿到的是明文 JSON 且 usage 可解析。
func TestBuildHeadersKeepsGzipResponseReadable(t *testing.T) {
	const wantContent = "llmio-gzip-check"
	payload := fmt.Sprintf(
		`{"model":"mock-model","choices":[{"message":{"role":"assistant","content":%q}}],"usage":{"prompt_tokens":11,"completion_tokens":22,"total_tokens":33}}`,
		wantContent,
	)

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// 仅当上游请求声明支持 gzip 时才压缩，模拟真实上游行为
		if strings.Contains(r.Header.Get("Accept-Encoding"), "gzip") {
			w.Header().Set("Content-Encoding", "gzip")
			gz := gzip.NewWriter(w)
			if _, err := gz.Write([]byte(payload)); err != nil {
				t.Errorf("write gzip payload: %v", err)
			}
			if err := gz.Close(); err != nil {
				t.Errorf("close gzip writer: %v", err)
			}
			return
		}
		if _, err := io.WriteString(w, payload); err != nil {
			t.Errorf("write payload: %v", err)
		}
	}))
	defer upstream.Close()

	// 模拟 Python AsyncOpenAI / httpx 等客户端：入站请求自带 Accept-Encoding
	src := http.Header{}
	src.Set("Accept-Encoding", "gzip, deflate")
	src.Set("Content-Type", "application/json")

	// withHeader=true 即开启请求头透传的关联配置
	header := BuildHeaders(src, true, nil, false, HeaderVars{})

	req, err := http.NewRequest(http.MethodPost, upstream.URL, strings.NewReader(`{"model":"mock-model"}`))
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	req.Header = header

	res, err := providers.GetClient("").Do(req)
	if err != nil {
		t.Fatalf("do request: %v", err)
	}
	defer res.Body.Close()

	if !res.Uncompressed {
		t.Errorf("res.Uncompressed = false，上游响应未被透明解压，ChatIO 将记录 gzip 二进制")
	}

	// 与 handler/chat.go 一致：用 Processer 解析原始响应体
	log, output, err := ProcesserOpenAI(context.Background(), res.Body, false, time.Now(), true)
	if err != nil {
		t.Fatalf("ProcesserOpenAI() error = %v", err)
	}

	if output.OfString != payload {
		t.Fatalf("记录到的输出不是明文 JSON\n got: %q\nwant: %q", output.OfString, payload)
	}
	if got := gjson.Get(output.OfString, "choices.0.message.content").String(); got != wantContent {
		t.Errorf("content = %q, want %q", got, wantContent)
	}
	if log.TotalTokens != 33 {
		t.Errorf("TotalTokens = %d, want 33（usage 解析失败会导致 token 统计为 0）", log.TotalTokens)
	}
}

func TestBuildHeadersStripsAdminTokenHeader(t *testing.T) {
	src := http.Header{}
	src.Set("Authorization", "Bearer client-token")
	src.Set("X-Api-Key", "anthropic-token")
	src.Set("X-Goog-Api-Key", "gemini-token")
	src.Set("x-llmio-admin-token", "console-admin-secret")
	src.Set("X-Trace", "keep-me")

	checkStrippedHeader(t, src, "X-LLMIO-Admin-Token", "reintroduced")
}

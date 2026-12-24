package handler

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/atopos31/llmio/privacy"
	"github.com/atopos31/llmio/service"
	"github.com/tidwall/gjson"
)

func TestPrivacyRelayRevocationAbortsTransfer(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, sseFrame(0))
		w.(http.Flusher).Flush()
		select {
		case <-r.Context().Done():
		case <-time.After(5 * time.Second):
			t.Error("upstream was not canceled on revocation")
		}
	}))
	defer up.Close()
	publish(t, setupPrivacy(t, up.URL))
	res, _ := streamRequest(t, serveLLMIO(t).URL, "/v1/chat/completions", relayStreamRequest)
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("status=%d", res.StatusCode)
	}
	// 客户端仍在读，只有绑定旧策略的上游请求被撤销。
	publish(t, privacy.Default())
	b, err := io.ReadAll(res.Body)
	if err == nil || !bytes.Contains(b, []byte("tok 0")) {
		t.Fatalf("revoked response: body=%q err=%v", b, err)
	}
}

func TestPrivacyRelayInterruptedAfterEvent(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, sseFrame(0))
		w.(http.Flusher).Flush()
		io.WriteString(w, `data: {"choices":[{"delta":{"content":"partial`)
	}))
	defer up.Close()
	publish(t, setupPrivacy(t, up.URL))
	res, _ := streamRequest(t, serveLLMIO(t).URL, "/v1/chat/completions", relayStreamRequest)
	b, err := io.ReadAll(res.Body)
	if res.StatusCode != 200 || err == nil || !bytes.Contains(b, []byte("tok 0")) || bytes.Contains(b, []byte("partial")) {
		t.Fatalf("protected stream: status=%d body=%q err=%v", res.StatusCode, b, err)
	}
}

// 隐私引擎已启用但请求没有匹配任何策略时，流式请求仍按普通网关路径放行。
// 预处理不能再原地改写 handler 后续用来校验的原始 reqBody。
func TestPrivacyUnmatchedStreamPreservesRequest(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		if !gjson.ValidBytes(raw) {
			t.Errorf("upstream received invalid JSON: %q", raw)
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"ok\"}}]}\n\ndata: [DONE]\n\n")
	}))
	defer up.Close()

	cfg := setupPrivacy(t, up.URL)
	cfg.Policies[0].Bind.Models = []string{"other"}
	publish(t, cfg)

	body := `{"model":"m-test","stream":true,"messages":[{"role":"user","content":"hi"}]}`
	w := gatewayRequest(ChatCompletionsHandler, body)
	if w.Code != http.StatusOK {
		t.Fatalf("unmatched privacy stream request: %d %s", w.Code, w.Body.String())
	}
	if !bytes.Contains(w.Body.Bytes(), []byte(`"content":"ok"`)) {
		t.Fatalf("unexpected response: %s", w.Body.String())
	}
	waitFor(t, "unmatched stream logs", func() bool { return len(service.RunningLogs()) == 0 })

	// 重复 model 键的防护不能因为放行普通请求而失效。
	dup := `{"model":"m-test","model":"m-test","stream":true,"messages":[{"role":"user","content":"hi"}]}`
	if w := gatewayRequest(ChatCompletionsHandler, dup); w.Code != http.StatusBadRequest {
		t.Fatalf("duplicate model request: %d %s", w.Code, w.Body.String())
	}
}

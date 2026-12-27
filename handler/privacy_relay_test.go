package handler

import (
	"bytes"
	"io"
	"net/http"
	"testing"
	"time"

	"github.com/atopos31/llmio/consts"
	"github.com/atopos31/llmio/models"
	"github.com/atopos31/llmio/privacy"
	"github.com/tidwall/gjson"
)

func TestPrivacyRelayRevocationAbortsTransfer(t *testing.T) {
	checkInterruptedPrivacyRelay(t, true)
}

func TestPrivacyRelayInterruptedAfterEvent(t *testing.T) {
	checkInterruptedPrivacyRelay(t, false)
}

func checkInterruptedPrivacyRelay(t *testing.T, revoke bool) {
	t.Helper()
	up := relayServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		writeFrame(w, sseFrame(0))
		if !revoke {
			io.WriteString(w, `data: {"choices":[{"delta":{"content":"partial`)
			return
		}
		select {
		case <-r.Context().Done():
		case <-time.After(5 * time.Second):
			t.Error("upstream was not canceled on revocation")
		}
	})
	publish(t, setupPrivacy(t, up.URL))
	res, _ := relayRequest(t, relayStreamRequest)
	if res.StatusCode != http.StatusOK {
		t.Fatalf("status=%d", res.StatusCode)
	}
	if revoke {
		publish(t, privacy.Default())
	}
	b, err := io.ReadAll(res.Body)
	if err == nil || !bytes.Contains(b, []byte("tok 0")) || bytes.Contains(b, []byte("partial")) {
		t.Fatalf("protected stream: body=%q err=%v", b, err)
	}
	log := waitRelayLog(t, consts.StatusError)
	if log.ChatIO || log.TraceID != res.Header.Get("X-LLMIO-Trace") {
		t.Fatalf("incorrect failure log: %+v", log)
	}
	waitFor(t, "failure audit", func() bool {
		var event models.PrivacyEvent
		return models.DB.Where("trace = ?", log.TraceID).Limit(1).Find(&event).Error == nil && event.Outcome == "stream_failed" && event.Attempts == 1
	})
}

// 隐私引擎已启用但请求没有匹配任何策略时，流式请求仍按普通网关路径放行。
// 预处理不能再原地改写 handler 后续用来校验的原始 reqBody。
func TestPrivacyUnmatchedStreamPreservesRequest(t *testing.T) {
	up := relayServer(t, func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		if !gjson.ValidBytes(raw) {
			t.Errorf("upstream received invalid JSON: %q", raw)
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"ok\"}}]}\n\ndata: [DONE]\n\n")
	})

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
	waitRelayLogs(t)

	// 重复 model 键的防护不能因为放行普通请求而失效。
	dup := `{"model":"m-test","model":"m-test","stream":true,"messages":[{"role":"user","content":"hi"}]}`
	if w := gatewayRequest(ChatCompletionsHandler, dup); w.Code != http.StatusBadRequest {
		t.Fatalf("duplicate model request: %d %s", w.Code, w.Body.String())
	}
}

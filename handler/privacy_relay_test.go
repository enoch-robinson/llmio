package handler

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/atopos31/llmio/consts"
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
	up := privacyUpstream(t, func(w http.ResponseWriter, r privacyRequest) {
		w.Header().Set("Content-Type", "text/event-stream")
		tag := r.text(chatProtocol.inputPath)
		if !strings.HasPrefix(tag, privacy.Prefix) || len(tag) < 11 {
			t.Error("missing email marker")
			return
		}
		writeFrame(w, fmt.Sprintf("data: "+chatProtocol.delta+"\n\n", "tok 0 "+tag[:10]))
		if !revoke {
			io.WriteString(w, `data: {"choices":[{"delta":{"content":"partial alice@company.cn`)
			return
		}
		select {
		case <-r.Context().Done():
		case <-time.After(5 * time.Second):
			t.Error("upstream was not canceled on revocation")
		}
	})
	publish(t, setupPrivacy(t, up.URL))
	res, _ := relayRequest(t, chatProtocol.payload(sampleAddress, true))
	if res.StatusCode != http.StatusOK {
		t.Fatalf("status=%d", res.StatusCode)
	}
	if revoke {
		publish(t, privacy.Default())
	}
	b, err := io.ReadAll(res.Body)
	if err == nil || !bytes.Contains(b, []byte("tok 0")) {
		t.Fatalf("expected interrupted stream after first event: %v", err)
	}
	checkAbsent(t, "interrupted stream", string(b), "partial", "alice", privacy.Prefix)
	log := waitRelayLog(t, consts.StatusError)
	if log.ChatIO || log.TraceID != res.Header.Get("X-LLMIO-Trace") {
		t.Fatalf("incorrect failure log: %+v", log)
	}
	if event := relayAudit(t, log.TraceID); event.Outcome != "stream_failed" || event.Attempts != 1 {
		t.Fatal("missing single-attempt stream failure")
	}
}

// 隐私引擎已启用但请求没有匹配任何策略时，流式请求仍按普通网关路径放行。
// 预处理不能再原地改写 handler 后续用来校验的原始 reqBody。
func TestPrivacyUnmatchedStreamPreservesRequest(t *testing.T) {
	up := privacyUpstream(t, func(w http.ResponseWriter, r privacyRequest) {
		if !gjson.Valid(r.body) {
			t.Error("upstream received invalid JSON")
		}
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"ok\"}}]}\n\ndata: [DONE]\n\n")
	})

	cfg := setupPrivacy(t, up.URL)
	cfg.Policies[0].Bind.Models = []string{"other"}
	publish(t, cfg)

	body := chatProtocol.payload("hi", true)
	w := gatewayRequest(ChatCompletionsHandler, body)
	checkGateway(t, "unmatched stream", w, 200, `"content":"ok"`)
	waitRelayLogs(t)

	// 重复 model 键的防护不能因为放行普通请求而失效。
	checkGateway(t, "duplicate model", gatewayRequest(ChatCompletionsHandler, `{"model":"m-test",`+body[1:]), 400, "")
	checkCalls(t, "duplicate model", 1, up)
}

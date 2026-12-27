package handler

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/atopos31/llmio/consts"
	"github.com/atopos31/llmio/models"
	"github.com/atopos31/llmio/privacy"
	"github.com/tidwall/gjson"
)

func TestPrivacyReferenceRetry(t *testing.T) {
	for _, tc := range []struct {
		name, callerField string
		wantStatus        int
		wantBackup        int32
	}{
		{"extra_body", "", http.StatusOK, 1},
		{"caller", `"previous_response_id":"resp_synthetic",`, http.StatusServiceUnavailable, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var a, b atomic.Int32
			server := func(calls *atomic.Int32, primary bool) *httptest.Server {
				return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					calls.Add(1)
					body, err := io.ReadAll(r.Body)
					if err != nil {
						t.Error(err)
					}
					ref := gjson.GetBytes(body, "previous_response_id")
					if ref.Exists() != primary || primary && ref.Str != "resp_synthetic" || gjson.GetBytes(body, "messages.0.content").Str != "ordinary text" {
						t.Errorf("unexpected outbound payload (primary=%t)", primary)
					}
					w.Header().Set("Content-Type", "application/json")
					if primary {
						w.WriteHeader(http.StatusServiceUnavailable)
						fmt.Fprint(w, `{"error":{"message":"unavailable"}}`)
						return
					}
					fmt.Fprint(w, `{"choices":[{"message":{"content":"ok"}}],"usage":{"total_tokens":3}}`)
				}))
			}
			primary, backup := server(&a, true), server(&b, false)
			defer primary.Close()
			defer backup.Close()
			cfg := setupPrivacy(t, primary.URL)
			db := models.DB
			link := relayLink(t)
			if tc.callerField == "" {
				link.ExtraBody = map[string]any{"previous_response_id": "resp_synthetic"}
				requireNoError(t, db.Save(&link).Error)
			}
			requireNoError(t, db.Model(&models.Model{}).Where("id=?", link.ModelID).Update("max_retry", 2).Error)
			other := relayBackup(t, backup.URL, "ordinary", consts.StyleOpenAI, models.ModelWithProvider{
				ModelID: link.ModelID, ProviderModel: "backup-model",
			})
			cfg.Destinations = []privacy.Destination{{Provider: link.ProviderID, Protocol: consts.StyleOpenAI, BaseURL: primary.URL, Domain: "internal"}}
			cfg.Policies[0].Retention = "sanitized"
			cfg.Policies[0].AllowUnchecked = []string{"reference"}
			cfg.Policies[0].UncheckedDomains = []string{"internal"}
			publish(t, cfg)
			w := gatewayRequest(ChatCompletionsHandler, `{"model":"m-test",`+tc.callerField+`"messages":[{"role":"user","content":"ordinary text"}]}`)
			if w.Code != tc.wantStatus || a.Load() != 1 || b.Load() != tc.wantBackup {
				t.Fatalf("HTTP %d primary=%d backup=%d", w.Code, a.Load(), b.Load())
			}
			waitRelayLogs(t)
			ev := relayAudit(t, w.Header().Get("X-LLMIO-Trace"))
			if !ev.Partial || gjson.GetBytes(ev.Issues, "0.reason").Str != "reference" {
				t.Error("missing reference gap in audit")
			}
			if ev.Attempts != 1+int(tc.wantBackup) || tc.wantBackup == 1 && (ev.Outcome != "ok" || ev.AssociationID != other.ID) {
				t.Errorf("attempts=%d outcome=%s association=%d", ev.Attempts, ev.Outcome, ev.AssociationID)
			}
			var n int64
			requireNoError(t, db.Model(&models.ChatIO{}).Count(&n).Error)
			if n != 0 {
				t.Error("unexpected persisted body")
			}
		})
	}
}

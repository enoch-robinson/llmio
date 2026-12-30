package service

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/atopos31/llmio/consts"
	"github.com/atopos31/llmio/models"
	"github.com/tidwall/gjson"
)

const (
	paramError = "Unrecognized request argument supplied: "
	toolError  = "Invalid type for 'content': expected a string, but got an array instead"
	healBody   = `{"model":"gpt-selfheal","messages":[{"role":"user","content":"hi"}],"top_k":40}`
	healParams = `"top_k":40,"logit_bias":{"a":1},"stop_sequences":["x"],"metadata":{"u":1}`
)

func waitChatLogs(t *testing.T, name string, want int) []models.ChatLog {
	t.Helper()
	requireNoError(t, flushTestLogs(t.Context()))
	var rows []models.ChatLog
	if err := models.DB.Where("name = ?", name).Order("id asc").Find(&rows).Error; err != nil || len(rows) != want {
		t.Fatalf("%s: logs=%d want=%d err=%v", name, len(rows), want, err)
	}
	for _, row := range rows {
		if row.Status == consts.StatusRunning {
			t.Fatalf("log %d still running", row.ID)
		}
	}
	return rows
}

func runHeal(t *testing.T, before Before, style string, status int, complaints ...string) (gjson.Result, string, error) {
	t.Helper()
	var mu sync.Mutex
	var bodies []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
		}
		mu.Lock()
		i := len(bodies)
		bodies = append(bodies, string(raw))
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if i < len(complaints) {
			w.WriteHeader(status)
			fmt.Fprintf(w, `{"error":{"message":%q,"type":"invalid_request_error"}}`, complaints[i])
			return
		}
		io.WriteString(w, `{"choices":[{"message":{"role":"assistant","content":"ok"}}]}`)
	}))
	defer server.Close()
	meta := relayTestMeta(server.URL)
	p := meta.ProviderMap[1]
	p.Type = style
	meta.ProviderMap[1] = p
	notes := NewBridgeNotes()
	res, log, id, cancel, err := BalanceChat(t.Context(), time.Now(), consts.StyleOpenAI, before, meta, models.ReqMeta{}, notes)
	want := len(complaints)
	if err == nil {
		defer cancel(nil)
		defer res.Body.Close()
		want++
		if res.StatusCode != http.StatusOK {
			t.Errorf("status=%d, want 200", res.StatusCode)
		}
		log.Status, log.ID, log.CreatedAt = consts.StatusSuccess, id, time.Now()
		requireNoError(t, FinishLog(t.Context(), *log, false, nil, nil))
	}
	mu.Lock()
	defer mu.Unlock()
	if len(bodies) != want {
		t.Fatalf("requests=%d want=%d err=%v", len(bodies), want, err)
	}
	return gjson.Parse(bodies[want-1]), notes.String(), err
}

func TestBalanceChatSelfHealKeepsSerialToolCalls(t *testing.T) {
	setupBalanceTestDB(t)
	before, err := BeforerOpenAI([]byte(`{"model":"serial","messages":[{"role":"user","content":"hi"}],"tools":[{"type":"function","function":{"name":"f","parameters":{"type":"object"}}}],"parallel_tool_calls":false}`))
	requireNoError(t, err)
	const path = "tool_choice.disable_parallel_tool_use"
	last, notes, err := runHeal(t, *before, consts.StyleAnthropic, 400, "Unsupported parameter: '"+path+"'")
	if !last.Get(path).Bool() || err == nil || !strings.Contains(err.Error(), path) || strings.Contains(notes, SelfHealNotePrefix) {
		t.Fatalf("body=%s notes=%s err=%v", last.Raw, notes, err)
	}
}

func TestBalanceChatSelfHealKeepsOutputContract(t *testing.T) {
	setupBalanceTestDB(t)
	for _, tc := range []struct{ style, path string }{
		{consts.StyleOpenAI, "response_format"},
		{consts.StyleOpenAI, "response_format.json_schema.schema"},
		{consts.StyleAnthropic, "output_config"},
		{consts.StyleAnthropic, "output_config.format.schema"},
	} {
		t.Run(tc.path, func(t *testing.T) {
			before, err := BeforerOpenAI([]byte(`{"model":"format","messages":[{"role":"user","content":"hi"}],"response_format":{"type":"json_schema","json_schema":{"name":"r","schema":{"type":"object"}}}}`))
			requireNoError(t, err)
			last, notes, err := runHeal(t, *before, tc.style, 400, "Unsupported parameter: '"+tc.path+"'")
			if !last.Get(tc.path).Exists() || err == nil || !strings.Contains(err.Error(), tc.path) || strings.Contains(notes, SelfHealNotePrefix) {
				t.Fatalf("body=%s notes=%s err=%v", last.Raw, notes, err)
			}
		})
	}
}

func checkHeal(t *testing.T, raw string, status int, successNote string, complaints ...string) gjson.Result {
	t.Helper()
	before := Before{Model: "gpt-selfheal", raw: []byte(raw)}
	last, _, err := runHeal(t, before, consts.StyleOpenAI, status, complaints...)
	if successNote == "" {
		if err == nil || !strings.Contains(err.Error(), "All retry failed") {
			t.Fatalf("expected retry exhaustion, got %v", err)
		}
		for _, row := range waitChatLogs(t, before.Model, len(complaints)) {
			if row.Status != consts.StatusError {
				t.Fatalf("unexpected status: %s", row.Status)
			}
		}
		return last
	}
	requireNoError(t, err)
	rows := waitChatLogs(t, before.Model, 2)
	failed, success := rows[0], rows[1]
	if failed.Status != consts.StatusError || !strings.Contains(failed.Error, complaints[0]) {
		t.Fatalf("missing upstream rejection: %+v", failed)
	}
	if success.Status != consts.StatusSuccess || success.Retry != 1 || success.BridgeNotes != successNote {
		t.Fatalf("unexpected success attribution: %+v", success)
	}
	if successNote == "self_heal_dropped:top_k" && !strings.Contains(failed.Error, "(self-heal: dropped top_k)") {
		t.Fatalf("missing drop: %q", failed.Error)
	}
	return last
}

func TestBalanceChatSelfHealsDroppedParam(t *testing.T) {
	setupBalanceTestDB(t)
	last := checkHeal(t, healBody, 400, "self_heal_dropped:top_k", paramError+"top_k")
	if last.Get("top_k").Exists() || !last.Get("messages.0.content").Exists() {
		t.Fatalf("unexpected retry: %s", last.Raw)
	}
}

func TestBalanceChatDowngradesToolContentArray(t *testing.T) {
	setupBalanceTestDB(t)
	raw := `{"model":"gpt-selfheal","messages":[{"role":"user","content":"hi"},{"role":"tool","tool_call_id":"t1","content":[{"type":"text","text":"结果"},{"type":"image_url","image_url":{"url":"data:image/png;base64,QUJD"}}]}]}`
	last := checkHeal(t, raw, 400, "dropped_tool_result_image", toolError)
	if got := last.Get("messages.1.content"); got.Type != gjson.String || got.String() != "结果" {
		t.Fatalf("unexpected tool content: %v", got)
	}
}

func TestBalanceChatSelfHealBudgetExhausted(t *testing.T) {
	setupBalanceTestDB(t)
	raw := `{"model":"gpt-selfheal","messages":[{"role":"user","content":"hi"}],` + healParams + `}`
	last := checkHeal(t, raw, 400, "", paramError+"top_k", paramError+"logit_bias", paramError+"stop_sequences", paramError+"metadata")
	for _, key := range []string{"top_k", "logit_bias", "stop_sequences"} {
		if last.Get(key).Exists() {
			t.Fatalf("last request still includes %s", key)
		}
	}
	if !last.Get("metadata").Exists() {
		t.Fatal("fourth parameter dropped beyond budget")
	}
}

func TestBalanceChatWorstCaseStillWritesAllFailRows(t *testing.T) {
	setupBalanceTestDB(t)
	raw := `{"model":"gpt-selfheal","messages":[{"role":"user","content":"hi"},{"role":"tool","tool_call_id":"t1","content":[{"type":"text","text":"结果"}]}],` + healParams + `}`
	checkHeal(t, raw, 400, "", paramError+"top_k", paramError+"logit_bias", paramError+"stop_sequences", toolError, paramError+"metadata")
}

func TestBalanceChatSelfHealDisabled(t *testing.T) {
	setupBalanceTestDB(t)
	requireNoError(t, models.DB.Create(&models.Config{Key: models.KeySelfHealPolicy, Value: `{"enabled":false}`}).Error)
	InvalidateSelfHealPolicy()
	t.Cleanup(InvalidateSelfHealPolicy)
	checkHeal(t, healBody, 400, "", paramError+"top_k")
}

func TestBalanceChat429NotSelfHealed(t *testing.T) {
	setupBalanceTestDB(t)
	checkHeal(t, healBody, 429, "", "Unknown parameter: 'top_k'.")
}

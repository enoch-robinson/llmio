package service

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/atopos31/llmio/consts"
	"github.com/atopos31/llmio/models"
)

func TestResponsesSessionSources(t *testing.T) {
	for _, tc := range []struct {
		template, source, want string
		fallback               bool
	}{
		{"{{session_id}}", "", "random", true},
		{"prefix-{{session_id}}", "", "custom", false},
		{"{{session}}", "root", "root", false},
		{"{{session}}", "random", "random", true},
		{"{{uuid}}", "", "random", false},
		{"{{session}}-{{uuid}}", "header", "mixed", false},
		{"fixed", "", "custom", false},
	} {
		t.Run(tc.template+tc.source, func(t *testing.T) {
			var origins sessionOrigins
			header := buildHeaders(nil, false, sessionHeaders(tc.template), false, HeaderVars{Session: "resolved"}, &origins, tc.source)
			var d models.ResponsesDiagnostic
			origins.describe(header, &d)
			if d.SessionSource != tc.want || d.RandomFallback != tc.fallback || !d.SessionHeaderPresent {
				t.Fatalf("source: %+v", d)
			}
		})
	}
}

func TestResponsesHistoryBounds(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := responseHistory{entries: make(map[fingerprint]*responseHistoryEntry)}
		size := func() int {
			h.mu.Lock()
			defer h.mu.Unlock()
			return len(h.entries)
		}
		now := time.Now()
		for i := range responseHistoryLimit + 1 {
			h.exchange(fingerprint{byte(i), byte(i >> 8)}, responseSnapshot{sent: now})
		}
		if size() != responseHistoryLimit {
			t.Fatal("history capacity")
		}
		scope := fingerprint{123, 123}
		var wg sync.WaitGroup
		for i := range 20 {
			wg.Go(func() { h.exchange(scope, responseSnapshot{sent: now.Add(time.Duration(i) * time.Second)}) })
		}
		wg.Wait()
		if prev, ok := h.exchange(scope, responseSnapshot{sent: now.Add(time.Minute)}); !ok || prev.sent != now.Add(19*time.Second) {
			t.Fatal("late arrivals replaced the newest dispatch")
		}
		time.Sleep(responseHistoryTTL + time.Second)
		synctest.Wait()
		if size() != 1 {
			t.Fatal("stale history retained or refresh expired too soon")
		}
		time.Sleep(time.Minute)
		synctest.Wait()
		if size() != 0 {
			t.Fatal("expired history retained")
		}
	})
}

func TestResponsesDiagnosticBoundaries(t *testing.T) {
	before := &Before{Model: "m"}
	a := chatAttempt{chatRequest: &chatRequest{Before: before}}
	check := func(body string) *models.ResponsesDiagnostic {
		a.raw, a.body = []byte(body), []byte(body)
		return a.responsesDiagnostic(nil, nil, sessionOrigins{}, time.Now())
	}
	for range 2 {
		d := check(`{"input":"same","prompt_cache_key":"shared"}`)
		if d.History != "" || d.PreviousKey != "" || d.SessionSource != "none" || d.KeyChanged == nil || *d.KeyChanged {
			t.Fatalf("implicit scope: %+v", d)
		}
	}
	a.SessionID = NewLogTrace()
	for range 2 {
		d := check(`{"input":["one"],"prompt_cache_key":"shared"}`)
		if d.History != "" || d.PreviousKey != "" || d.KeyPresent == nil || !*d.KeyPresent {
			t.Fatal("requests without an authenticated caller must only receive per-hop diagnostics")
		}
	}
	a.log.AuthKeyID = 1
	check(`{"input":["one"],"tools":[],"reasoning":{},"instructions":"a"}`)
	d := check(`{"input":["one"],"tools":[{}],"instructions":"b","prompt_cache_key":false}`)
	if d.PreviousHeader != "absent" || d.PreviousKey != "unknown" || d.KeyChanged != nil || d.Tools != "different" || d.Instructions != "different" || d.Reasoning != "different" || d.History != "same" {
		t.Fatalf("unexpected comparison: %+v", d)
	}
	check(strings.Repeat(" ", responseDiagnosticLimit+1) + `{}`)
	if check(`{"input":["one","two"]}`).History != "" {
		t.Fatal("compared across a skipped request")
	}
}

func TestBalanceChatDuplicateHeaders(t *testing.T) {
	setupBalanceTestDB(t)
	srv, calls := newUpstream(t, 200, `{}`)
	meta := balanceTestMeta(srv.URL, srv.URL)
	meta.BackupWeightItems = nil
	link := meta.ModelWithProviderMap[101]
	link.CustomerHeaders = map[string]string{"X-Session-Id": "{{session}}", "x-session-id": "{{uuid}}"}
	meta.ModelWithProviderMap[101] = link
	_, _, err := tryChat(t, t.Context(), consts.StyleOpenAI, relayInput(), meta)
	if !errors.Is(err, ErrDuplicateCustomerHeader) || atomic.LoadInt32(calls) != 0 {
		t.Fatalf("conflicting headers were not rejected locally: %v", err)
	}
}

func TestResponsesDiagnosticNoIO(t *testing.T) {
	setupBalanceTestDB(t)
	server, _ := newUpstream(t, 200, "data: "+`{"type":"response.completed","response":{"usage":{"input_tokens":9,"output_tokens":3,"input_tokens_details":{"cached_tokens":7}}}}`+"\n\n")
	session := "PRIVATE-" + NewLogTrace()
	send := func(auth uint, session, key, input, template string) *models.ResponsesDiagnostic {
		t.Helper()
		meta := balanceTestMeta(server.URL, server.URL)
		p := meta.ProviderMap[1]
		p.Type = consts.StyleOpenAIRes
		meta.ProviderMap[1] = p
		link := meta.ModelWithProviderMap[101]
		link.ExtraBody = map[string]any{"prompt_cache_key": key}
		link.CustomerHeaders = sessionHeaders(template)
		meta.ModelWithProviderMap[101] = link
		before, err := BeforerOpenAIRes([]byte(`{"model":"test-model","stream":true,"tools":[{"name":"PRIVATE_TOOL"}],"instructions":"PRIVATE_RULE","input":` + input + `}`))
		requireNoError(t, err)
		start, notes := time.Now(), NewBridgeNotes()
		ctx := context.WithValue(t.Context(), consts.ContextKeyAuthKeyID, auth)
		res, _, id, cancel, err := BalanceChat(ctx, start, consts.StyleOpenAIRes, *before, meta, models.ReqMeta{Header: http.Header{"X-Session-Id": {session}}}, notes)
		requireNoError(t, err)
		defer cancel(nil)
		before.ClearRaw()
		RecordLog(ctx, start, res.Body, ProcesserOpenAiRes, id, *before, false, notes)
		requireNoError(t, flushTestLogs(ctx))
		var row models.ChatLog
		requireNoError(t, models.DB.First(&row, id).Error)
		details := row.PromptTokensDetails
		raw, err := json.Marshal(details)
		requireNoError(t, err)
		if row.ChatIO || details.CachedTokens != 7 || details.StreamTerminal != "completed" || strings.Contains(string(raw), "PRIVATE") || details.ResponsesDiagnostic == nil {
			t.Fatal("missing or unsafe metadata")
		}
		return details.ResponsesDiagnostic
	}
	const original = `[{"role":"user","content":"PRIVATE_MSG"}]`
	a := send(1, session, "PRIVATE_A", original, "{{session}}")
	if a.KeyPresent == nil || *a.KeyPresent || a.UpstreamKeyPresent == nil || !*a.UpstreamKeyPresent || a.KeyChanged == nil || !*a.KeyChanged || a.SessionSource != "header" || !a.SessionHeaderPresent || a.RandomFallback || a.History != "" {
		t.Fatalf("first hop: %+v", a)
	}
	for _, other := range []*models.ResponsesDiagnostic{send(2, session, "PRIVATE_A", original, "{{session}}"), send(1, session+"-other", "PRIVATE_A", original, "{{session}}")} {
		if other.PreviousHeader != "" || other.History != "" {
			t.Fatal("cross-scope comparison")
		}
	}
	b := send(1, session, "PRIVATE_B", `[{"role":"user","content":"PRIVATE_MSG"},"second"]`, "{{session_id}}")
	if b.PreviousKey != "different" || b.PreviousHeader != "different" || !b.RandomFallback || b.SessionSource != "random" || b.History != "append" || b.Tools != "same" || b.Instructions != "same" || b.Reasoning != "absent" {
		t.Fatalf("second hop: %+v", b)
	}
	c := send(1, session, "PRIVATE_B", original, "{{session}}")
	if c.PreviousKey != "same" || c.History != "different" {
		t.Fatalf("shortened input: %+v", c)
	}
	var count int64
	requireNoError(t, models.DB.Model(&models.ChatIO{}).Count(&count).Error)
	if count != 0 {
		t.Fatalf("unexpected IO rows: %d", count)
	}
}

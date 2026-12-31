package chatgpt

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/atopos31/llmio/internal/planbridge"
	"github.com/atopos31/llmio/internal/siwc"
	"github.com/atopos31/llmio/models"
)

func TestCacheKeyChangeDiagnostic(t *testing.T) {
	const original = `{"prompt_cache_key":"private-original"}`
	const changed = `{"prompt_cache_key":"private-replacement"}`
	for _, tc := range []struct {
		name, before, after, want string
	}{
		{"same", original, original, "false"},
		{"override", original, changed, "true"},
		{"added", `{}`, original, "true"},
		{"removed", original, `{"prompt_cache_key":null}`, "true"},
		{"absent", `{}`, `{}`, ""},
		{"invalid", original, `{"prompt_cache_key":42}`, ""},
	} {
		for _, policy := range []string{"passthrough", "affinity"} {
			t.Run(policy+"/"+tc.name, func(t *testing.T) {
				var d models.CacheDiagnostic
				ctx := WithCacheOptions(t.Context(), []byte(tc.before), []byte(tc.after), nil, policy, func(got models.CacheDiagnostic) { d = got })
				new(boundTransport).applyCacheOptions(httptest.NewRequestWithContext(ctx, "POST", "/", nil))
				raw, err := json.Marshal(d)
				checkErr(t, err)
				var fields map[string]json.RawMessage
				checkErr(t, json.Unmarshal(raw, &fields))
				if got := string(fields["key_changed"]); got != tc.want || strings.Contains(string(raw), "private-") {
					t.Fatalf("key_changed = %q, want %q, or diagnostic contains a key", got, tc.want)
				}
			})
		}
	}
}

func TestCacheAffinity(t *testing.T) {
	const client = `{"prompt_cache_key":"ses_example"}`
	const prepared = `{"prompt_cache_key":"ses_example","input":[{"type":"function_call_output","output":[{"prompt_cache_breakpoint":{"mode":"explicit"}}]},{"content":[{"text":"prompt_cache_breakpoint"}]}]}`
	for _, tc := range []struct {
		name, policy, original, body string

		reason  string
		applied bool
	}{
		{"legacy", "", client, prepared, "", false},
		{"default", "passthrough", client, prepared, "", false},
		{"enabled", "affinity", client, prepared, "", true},
		{"missing", "affinity", `{}`, `{}`, "missing_key", false},
		{"extra body only", "affinity", `{}`, prepared, "missing_key", false},
		{"changed", "affinity", client, `{"prompt_cache_key":"other"}`, "invalid_key", false},
		{"removed", "affinity", client, `{}`, "missing_key", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var d models.CacheDiagnostic
			ctx := WithCacheOptions(t.Context(), []byte(tc.original), []byte(tc.body), nil, tc.policy, func(got models.CacheDiagnostic) { d = got })
			tr := boundTransport{DeviceID: 1, model: "m", authorizedAt: time.Unix(100, 0)}
			send := func(tr boundTransport) string {
				r := httptest.NewRequestWithContext(ctx, "POST", "/", nil)
				tr.applyCacheOptions(r)
				id := r.Header.Get("session-id")
				if r.Header.Get("thread-id") != id || r.Header.Get("session_id") != "" {
					t.Fatal("unexpected subscription session or thread header")
				}
				return id
			}
			id := send(tr)
			if (id != "") != tc.applied || d.SessionHeaderApplied != tc.applied || d.SkipReason != tc.reason || d.CacheMode != "implicit" {
				t.Fatalf("unexpected diagnostic: %+v", d)
			}
			if tc.body == prepared && d.ExplicitBreakpoints != 1 {
				t.Fatal("incorrect tool breakpoint count")
			}
			raw, err := json.Marshal(d)
			if err != nil || strings.Contains(string(raw), "ses_example") {
				t.Fatal("invalid diagnostic")
			}
			if !tc.applied {
				return
			}
			if id != send(tr) || id == "ses_example" {
				t.Fatal("unstable or unscoped session")
			}
			for _, change := range []func(*boundTransport){func(t *boundTransport) { t.DeviceID++ }, func(t *boundTransport) { t.model = "other" }, func(t *boundTransport) { t.authorizedAt = time.Unix(200, 0) }} {
				other := tr
				change(&other)
				if send(other) == id {
					t.Fatal("session crossed scopes")
				}
			}
		})
	}
}

func TestCacheAffinityHeaderBoundaries(t *testing.T) {
	const key = `{"prompt_cache_key":"client"}`
	for _, tc := range []struct {
		name, policy, original, prepared string
		values                           []string
	}{
		{"disabled", "passthrough", key, key, []string{"private-session"}},
		{"ambiguous", "affinity", `{}`, `{}`, []string{"private-a", "private-b"}},
		{"changed key", "affinity", key, `{"prompt_cache_key":"other"}`, []string{"private-session"}},
		{"removed key", "affinity", key, `{}`, []string{"private-session"}},
		{"added key", "affinity", `{}`, key, []string{"private-session"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			source := http.Header{"Session-Id": tc.values, "Thread-Id": {"private-thread"}}
			var d models.CacheDiagnostic
			ctx := WithCacheOptions(t.Context(), []byte(tc.original), []byte(tc.prepared), source, tc.policy, func(got models.CacheDiagnostic) { d = got })
			r := httptest.NewRequestWithContext(ctx, "POST", "/", nil)
			new(boundTransport).applyCacheOptions(r)
			raw, err := json.Marshal(d)
			checkErr(t, err)
			if len(r.Header) != 0 || d.SessionHeaderApplied || strings.Contains(string(raw), "private-") {
				t.Fatal("unexpected affinity or unredacted session diagnostic")
			}
		})
	}
}

func TestCacheAffinityAcrossTurns(t *testing.T) {
	m := connectedManager(t)
	m.refresh = func(_ context.Context, c siwc.Credentials) (siwc.Credentials, error) {
		c.AccessToken = "rotated"
		return c, nil
	}
	var session string
	http.DefaultTransport = mockHTTP(func(r *http.Request) (*http.Response, error) {
		session = r.Header.Get("session-id")
		if r.Header.Get("thread-id") != session || r.Header.Get("session_id") != "" || r.Header.Get("X-Client-Request-Id") != "" {
			t.Fatal("unexpected outbound session headers")
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader("data: [DONE]\n\n"))}, nil
	})
	const prefix = `{"prompt_cache_key":"thread","messages":[{"role":"user","content":[{"type":"text","text":"first","prompt_cache_breakpoint":{"mode":"explicit"}}]}`
	const history = `,{"role":"assistant","content":null,"tool_calls":[{"id":"c","type":"function","function":{"name":"lookup","arguments":"{}"}}]},{"role":"tool","tool_call_id":"c","content":[{"type":"text","text":"result","prompt_cache_breakpoint":{"mode":"explicit"}}]},{"role":"user","content":"next"}`
	send := func(turn, policy string, count int) string {
		t.Helper()
		tr, _, err := m.BindForLog(m.Status().ProviderID, 1, "visible", true, true)
		checkErr(t, err)
		raw := []byte(prefix + turn + `]}`)
		body, _, _, err := planbridge.PrepareWithClientTier(raw, nil, "visible", true, "client")
		checkErr(t, err)
		var diag models.CacheDiagnostic
		ctx := WithCacheOptions(t.Context(), raw, body, nil, policy, func(d models.CacheDiagnostic) { diag = d })
		req := responseRequest(ctx, string(body))
		req.Header.Set("session_id", "client")
		req.Header.Set("session-id", "client")
		req.Header.Set("thread-id", "client")
		req.Header.Set("X-Client-Request-Id", "client")
		res, err := tr.RoundTrip(req)
		checkErr(t, err)
		res.Body.Close()
		if diag.ExplicitBreakpoints != count || diag.SessionHeaderApplied != (session != "") || session == "client" {
			t.Fatalf("unexpected outbound cache state: %+v", diag)
		}
		return session
	}
	first := send("", "affinity", 1)
	if first == "" || send(history, "affinity", 2) != first {
		t.Fatal("history changed affinity")
	}
	checkErr(t, m.Refresh(t.Context()))
	if send(history, "affinity", 2) != first {
		t.Fatal("token refresh changed affinity")
	}
	if send(history, "passthrough", 2) != "" || send(history, "affinity", 2) != first {
		t.Fatal("policy transition leaked or lost affinity")
	}
	checkErr(t, m.Disconnect(t.Context()))
	connect(t, m)
	if next := send("", "affinity", 1); next == "" || next == first {
		t.Fatal("replacement grant reused prior affinity")
	}
}

func TestInvalidCacheKey(t *testing.T) {
	for _, key := range []any{"", "test\r\nother: value", strings.Repeat("a", 65), "abc def", 42, []string{"test"}} {
		raw, _ := json.Marshal(map[string]any{"prompt_cache_key": key})
		var d models.CacheDiagnostic
		ctx := WithCacheOptions(t.Context(), raw, raw, http.Header{"Session-Id": {"ses_valid"}}, "affinity", func(got models.CacheDiagnostic) { d = got })
		r := httptest.NewRequestWithContext(ctx, "POST", "/", nil)
		tr := boundTransport{}
		tr.applyCacheOptions(r)
		if d.SkipReason != "invalid_key" || len(r.Header) > 0 {
			t.Fatal("invalid key used for affinity")
		}
	}
}

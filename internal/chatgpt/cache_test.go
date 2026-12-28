package chatgpt

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/atopos31/llmio/models"
)

func TestCacheAffinity(t *testing.T) {
	const client = `{"prompt_cache_key":"ses_example"}`
	const prepared = `{"prompt_cache_key":"ses_example","input":[{"type":"function_call_output","output":[{"prompt_cache_breakpoint":{"mode":"explicit"}}]},{"content":[{"text":"prompt_cache_breakpoint"}]}]}`
	for _, tc := range []struct {
		name, policy, original, body string
		protected                    bool
		reason                       string
		applied                      bool
	}{
		{"legacy", "", client, prepared, false, "", false},
		{"default", "passthrough", client, prepared, false, "", false},
		{"enabled", "affinity", client, prepared, false, "", true},
		{"privacy", "affinity", client, prepared, true, "protected", false},
		{"missing", "affinity", `{}`, `{}`, false, "missing_key", false},
		{"extra body only", "affinity", `{}`, prepared, false, "missing_key", false},
		{"changed", "affinity", client, `{"prompt_cache_key":"other"}`, false, "invalid_key", false},
		{"removed", "affinity", client, `{}`, false, "missing_key", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var d models.CacheDiagnostic
			ctx := WithCacheOptions(t.Context(), []byte(tc.original), []byte(tc.body), tc.policy, tc.protected, func(got models.CacheDiagnostic) { d = got })
			tr := boundTransport{DeviceID: 1, model: "m", authorizedAt: time.Unix(100, 0)}
			send := func(tr boundTransport) string {
				r := httptest.NewRequestWithContext(ctx, "POST", "/", nil)
				tr.applyCacheOptions(r)
				return r.Header.Get("session_id")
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

func TestInvalidCacheKey(t *testing.T) {
	for _, key := range []any{"", "test\r\nother: value", strings.Repeat("a", 65), "abc def", 42, []string{"test"}} {
		raw, _ := json.Marshal(map[string]any{"prompt_cache_key": key})
		var d models.CacheDiagnostic
		ctx := WithCacheOptions(t.Context(), raw, raw, "affinity", false, func(got models.CacheDiagnostic) { d = got })
		r := httptest.NewRequestWithContext(ctx, "POST", "/", nil)
		tr := boundTransport{}
		tr.applyCacheOptions(r)
		if d.SkipReason != "invalid_key" || len(r.Header) > 0 {
			t.Fatal("invalid key used for affinity")
		}
	}
}

package planbridge

import (
	"strings"
	"testing"
)

func TestCacheDetailsDoNotConfirmSuccess(t *testing.T) {
	raw := sse("response.completed", `{"response":{"usage":{"input_tokens_details":{"cached_tokens":1}}}}`)
	testResponseModes(t, func(t *testing.T, mode responseMode) {
		_, calls, _ := mode.observe(raw, 1, false)
		if len(calls) != 0 {
			t.Fatalf("cache details alone triggered callbacks: %v", calls)
		}
	})
}

func TestCacheOnlyTerminalUsage(t *testing.T) {
	for _, tc := range []struct {
		name, details string
		want          AggregateUsage
	}{
		{"zero", `{"cached_tokens":0}`, AggregateUsage{}},
		{"write", `{"cache_write_tokens":4,"cache_write_tokens_details":{"ttl_30m_tokens":4}}`, AggregateUsage{CacheUnreported: true, CacheWriteTokens: new(int64(4)), CacheWriteTokensDetails: &CacheWriteTokensDetails{TTL30mTokens: new(int64(4))}}},
		{"read", `{"cached_tokens":3}`, AggregateUsage{CachedTokens: 3}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			testResponseModes(t, func(t *testing.T, mode responseMode) {
				for _, status := range []string{"completed", "incomplete", "failed"} {
					raw := sse("response."+status, `{"response":{"status":"`+status+`","service_tier":"fast","usage":{"input_tokens_details":`+tc.details+`}}}`)
					got, calls, err := mode.observe(raw+raw, 1, false)
					var terminal any = "completed"
					switch status {
					case "failed":
						terminal = failureCall{}
						if !mode.stream {
							failure, ok := err.(*AggregateError)
							if !ok {
								t.Fatalf("expected aggregate failure, got %v", err)
							}
							requireEqual(t, failure.Usage, &tc.want)
						}
					case "incomplete":
						terminal = "incomplete:"
					}
					if status != "failed" || mode.stream {
						requireEqual(t, err, nil)
					}
					if mode.chat && mode.stream {
						requireEqual(t, strings.Contains(string(got), `"usage":`), false)
					}
					mode.checkTieredCalls(t, calls, terminal, tc.want)
				}
			})
		})
	}
}

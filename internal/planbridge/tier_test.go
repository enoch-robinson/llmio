package planbridge

import (
	"encoding/json"
	"io"
	"strings"
	"testing"
)

func TestSubscriptionTierRequest(t *testing.T) {
	for chat, input := range map[bool]string{
		false: `"input":"hello"`,
		true:  `"messages":[{"role":"user","content":"hello"}]`,
	} {
		for _, tc := range []struct{ policy, value, tier, wire string }{
			{"", "", "default", ""},
			{"client", `null`, "default", ""},
			{"standard", `"auto"`, "default", `"default"`},
			{"standard", "", "default", `"default"`},
			{"client", `"priority"`, "fast", `"fast"`},
			{"client", `"fast"`, "fast", `"fast"`},
			{"standard", `"default"`, "default", `"default"`},
			{"prefer_fast", `"default"`, "default", `"default"`},
			{"prefer_fast", `"auto"`, "fast", `"fast"`},
			{"prefer_fast", "", "fast", `"fast"`},
			{"fast", `null`, "fast", `"fast"`},
			{"fast", `"priority"`, "fast", `"fast"`},
			{"fast", `"default"`, "", ""},
			{"standard", `"priority"`, "", ""},
			{"standard", `"fast"`, "", ""},
			{"client", `"flex"`, "", ""},
			{"fast", `"PRIVATE"`, "", ""},
			{"client", `{"PRIVATE":1}`, "", ""},
			{"prefer_fast", `""`, "", ""},
			{"client", `123`, "", ""},
		} {
			raw := `{` + input + `,"reasoning":{"effort":"high","service_tier":"flex"}`
			if tc.value != "" {
				raw += `,"service_tier":` + tc.value
			}
			raw += `}`
			body, dropped, tier, err := PrepareWithTier([]byte(raw), "m", chat, tc.policy)
			if tc.tier == "" {
				if err == nil || !strings.Contains(err.Error(), "service_tier") || strings.Contains(err.Error(), "PRIVATE") || body != nil || tier != "" {
					t.Errorf("chat=%t %+v: tier=%q body=%s err=%v", chat, tc, tier, body, err)
				}
				continue
			}
			var obj map[string]json.RawMessage
			if err != nil || tier != tc.tier || len(dropped) != 0 || json.Unmarshal(body, &obj) != nil ||
				string(obj["service_tier"]) != tc.wire || string(obj["reasoning"]) != `{"effort":"high","service_tier":"flex"}` {
				t.Errorf("chat=%t %+v: tier=%q dropped=%v body=%s err=%v", chat, tc, tier, dropped, body, err)
			}
		}
	}
}

func TestSubscriptionTierTerminal(t *testing.T) {
	for _, chat := range []bool{false, true} {
		for _, stream := range []bool{false, true} {
			premature := "data: [DONE]\n\n"
			body := AdaptWithObserver(source(premature, 0), chat, stream, false, ResponseObserver{
				OnTier: func(v string) { t.Errorf("premature tier %q", v) },
			})
			out, err := io.ReadAll(body)
			body.Close()
			if stream && !strings.Contains(string(out), `"error"`) || !stream && err == nil {
				t.Errorf("accepted premature DONE: chat=%t stream=%t out=%s", chat, stream, out)
			}
			for _, tc := range []struct{ fields, want string }{
				{`"response":{"status":"completed","service_tier":"priority"},"service_tier":"default"`, "fast"},
				{`"response":{"status":"completed"},"service_tier":"default"`, "default"},
				{`"response":{"status":"incomplete","service_tier":"fast"}`, "fast"},
				{`"response":{"status":"completed","service_tier":"flex"}`, ""},
				{`"response":{"status":"completed","service_tier":{}}`, ""},
				{`"response":{"status":"completed"}`, ""},
			} {
				final := sse("response.completed", `{`+tc.fields+`}`)
				src := sse("response.created", `{"response":{"service_tier":"fast"}}`) +
					sse("response.completed", `{"response":{"service_tier":"fast"}}`) + final
				var calls []string
				body := AdaptWithObserver(source(src, 0), chat, stream, false, ResponseObserver{
					OnTier: func(v string) { calls = append(calls, v) },
				})
				out, err := io.ReadAll(body)
				body.Close()
				if err != nil || len(calls) > 1 || strings.Join(calls, "") != tc.want || len(calls) == 1 && tc.want == "" {
					t.Errorf("chat=%t stream=%t %+v calls=%v out=%s err=%v", chat, stream, tc, calls, out, err)
				}
				if chat {
					var got map[string]json.RawMessage
					for _, line := range strings.Split(string(out), "\n") {
						line = strings.TrimPrefix(line, "data: ")
						if strings.Contains(line, `"finish_reason":"`) {
							if err := json.Unmarshal([]byte(line), &got); err != nil {
								t.Fatal(err)
							}
						}
					}
					if got == nil || strings.Trim(string(got["service_tier"]), `"`) != tc.want {
						t.Errorf("stream=%t %+v out=%s", stream, tc, out)
					}
				} else if stream && !strings.Contains(string(out), final) || !stream && strings.Contains(tc.fields, `"priority"`) && !strings.Contains(string(out), `"priority"`) {
					t.Errorf("lost Responses tier: %s", out)
				}
			}
		}
	}
}

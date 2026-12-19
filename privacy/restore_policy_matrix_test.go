package privacy

import (
	"bytes"
	"fmt"
	"strings"
	"testing"

	"github.com/tidwall/gjson"
)

const (
	matrixEmail    = "matrix.case@example.org"
	matrixMixedKey = "ghp_R7matrixK2pQ"
	matrixToolName = "matrix_send"
	matrixToolPath = "/address"
)

func matrixPerm(kind string) Permission {
	return Permission{Tool: matrixToolName, Path: matrixToolPath, Kind: kind}
}

func matrixArg(v string) string { return fmt.Sprintf(`{"address":%q}`, v) }

type matrixSpec struct {
	noRestore bool
	tools     []Permission
}

func matrixBody(content string, args [3]string) []byte {
	return fmt.Appendf(nil, `{"choices":[{"index":0,"message":{"content":%q,"tool_calls":[`+
		`{"index":0,"id":"call-0","function":{"name":%q,"arguments":%q}},`+
		`{"index":1,"id":"call-1","function":{"name":%q,"arguments":%q}},`+
		`{"index":2,"id":"call-2","function":{"name":%q,"arguments":%q}}]}}]}`,
		content, matrixToolName, args[0], matrixToolName, args[1], matrixToolName, args[2])
}

func matrixFields(t *testing.T, raw []byte) (string, [3]string) {
	t.Helper()
	if !gjson.ValidBytes(raw) {
		t.Fatalf("invalid JSON: %s", raw)
	}
	var args [3]string
	for i := range args {
		args[i] = gjson.GetBytes(raw, fmt.Sprintf("choices.0.message.tool_calls.%d.function.arguments", i)).Str
	}
	return gjson.GetBytes(raw, "choices.0.message.content").Str, args
}

// matrixStreamFields feeds the same response as split SSE events.
func matrixStreamFields(t *testing.T, plan *Plan, content string, args [3]string) (string, [3]string) {
	t.Helper()
	var in strings.Builder
	cut := strings.Index(content, Prefix)
	if cut < 0 {
		t.Fatal("stream fixture requires a tag")
	}
	cut += len(Prefix) + 2
	for _, part := range []string{content[:cut], content[cut:]} {
		fmt.Fprintf(&in, `data: {"choices":[{"index":0,"delta":{"content":%q}}]}`+"\n\n", part)
	}
	for i, arg := range args {
		cut := len(arg) / 2
		for _, chunk := range []string{arg[:cut], arg[cut:]} {
			fmt.Fprintf(&in, `data: {"choices":[{"index":0,"delta":{"tool_calls":[{"index":%d,"id":"call-%d","function":{"name":%q,"arguments":%q}}]}}]}`+"\n\n",
				i, i, matrixToolName, chunk)
		}
	}
	in.WriteString(`data: {"choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}` + "\n\ndata: [DONE]\n\n")
	var out bytes.Buffer
	stream := plan.Stream(&out)
	if _, err := stream.Write([]byte(in.String())); err != nil {
		t.Fatalf("stream write: %v", err)
	}
	if err := stream.Finish(); err != nil {
		t.Fatalf("stream finish: %v", err)
	}
	var gotContent strings.Builder
	var gotArgs [3]strings.Builder
	for line := range strings.SplitSeq(out.String(), "\n") {
		payload, ok := strings.CutPrefix(line, "data: ")
		if !ok || payload == "[DONE]" {
			continue
		}
		root := gjson.Parse(payload)
		gotContent.WriteString(root.Get("choices.0.delta.content").Str)
		root.Get("choices.0.delta.tool_calls").ForEach(func(_, call gjson.Result) bool {
			gotArgs[int(call.Get("index").Int())].WriteString(call.Get("function.arguments").Str)
			return true
		})
	}
	return gotContent.String(), [3]string{gotArgs[0].String(), gotArgs[1].String(), gotArgs[2].String()}
}

func TestRestorePolicyMatrixOrderAndIntersections(t *testing.T) {
	email := []Permission{matrixPerm("EMAIL")}
	api := []Permission{matrixPerm("API_KEY")}
	all := []Permission{matrixPerm("EMAIL"), matrixPerm("API_KEY"), matrixPerm("SECRET")}
	cases := []struct {
		name            string
		specs           []matrixSpec
		text, tool, api bool
	}{
		{"text_only", []matrixSpec{{false, nil}, {false, nil}}, true, false, false},
		{"missing_grant", []matrixSpec{{false, email}, {false, nil}}, true, false, false},
		{"mismatch_grant", []matrixSpec{{false, email}, {false, api}}, true, false, false},
		{"all_authorize", []matrixSpec{{false, all}, {false, all}}, true, true, true},
		{"no_restore_separate", []matrixSpec{{true, all}, {false, all}}, false, true, true},
		{"three_policy", []matrixSpec{{false, email}, {false, all}, {true, email}}, false, true, false},
	}
	orders := map[int][][]int{
		2: {{0, 1}, {1, 0}},
		3: {{0, 1, 2}, {0, 2, 1}, {1, 0, 2}, {1, 2, 0}, {2, 0, 1}, {2, 1, 0}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			for _, order := range orders[len(tc.specs)] {
				policies := make([]Policy, len(order))
				for i, j := range order {
					p := policy()
					p.Name = fmt.Sprintf("p%d", j)
					p.NoRestore, p.Tools = tc.specs[j].noRestore, tc.specs[j].tools
					policies[i] = p
				}
				plan := engineFor(t, policies...).Match(1, "m")
				if plan.RestoreText != tc.text ||
					plan.AllowsTool(matrixToolName, matrixToolPath, "EMAIL") != tc.tool ||
					plan.AllowsTool(matrixToolName, matrixToolPath, "API_KEY") != tc.api ||
					plan.AllowsTool(matrixToolName, matrixToolPath, "SECRET") != tc.api ||
					plan.AllowsTool(matrixToolName, matrixToolPath, "MIXED") {
					t.Fatalf("order %v: text=%v tool=%v api=%v mixed allowed", order, plan.RestoreText,
						plan.AllowsTool(matrixToolName, matrixToolPath, "EMAIL"), plan.AllowsTool(matrixToolName, matrixToolPath, "API_KEY"))
				}
				masked := inspect(t, plan, fmt.Sprintf(`{"content":"contact %[1]s","api_key":"%[2]s","password":"%[2]s"}`, matrixEmail, matrixMixedKey))
				if bytes.Contains(masked, []byte(matrixEmail)) || bytes.Contains(masked, []byte(matrixMixedKey)) {
					t.Fatalf("order %v: request not masked: %s", order, masked)
				}
				emailTag, mixedTag := plan.known[matrixEmail], plan.known[matrixMixedKey]
				if emailTag == "" || mixedTag == "" || emailTag == mixedTag || plan.values[mixedTag].Kind != "MIXED" {
					t.Fatalf("order %v: tags %q %q kind %q", order, emailTag, mixedTag, plan.values[mixedTag].Kind)
				}
				rawContent := "Hello " + emailTag + " and " + mixedTag + "!"
				rawArgs := [3]string{
					fmt.Sprintf(`{"address":%q,"other":%q}`, emailTag, emailTag),
					matrixArg(mixedTag),
					matrixArg("before " + emailTag + " after"),
				}
				wantContent, wantArgs := rawContent, rawArgs
				if tc.text {
					wantContent = "Hello " + matrixEmail + " and " + matrixMixedKey + "!"
				}
				if tc.tool {
					wantArgs[0] = fmt.Sprintf(`{"address":%q,"other":%q}`, matrixEmail, emailTag)
				}
				restored, err := plan.Restore(matrixBody(rawContent, rawArgs))
				if err != nil {
					t.Fatalf("order %v: restore: %v", order, err)
				}
				if content, args := matrixFields(t, restored); content != wantContent || args != wantArgs {
					t.Fatalf("order %v ordinary: content=%q args=%v, want %q %v", order, content, args, wantContent, wantArgs)
				}
				if content, args := matrixStreamFields(t, plan, rawContent, rawArgs); content != wantContent || args != wantArgs {
					t.Fatalf("order %v stream: content=%q args=%v, want %q %v", order, content, args, wantContent, wantArgs)
				}
			}
		})
	}
}

func TestRestoreUnknownAndStaleTags(t *testing.T) {
	cfg := policy()
	cfg.Tools = []Permission{matrixPerm("EMAIL")}
	plan := engineFor(t, cfg).Match(1, "m")
	const keep, stale = "matrix.keep@example.org", "matrix.expired@example.org"
	inspect(t, plan, fmt.Sprintf(`{"content":%q}`, keep+" "+stale))
	keepTag, staleTag := plan.known[keep], plan.known[stale]
	if keepTag == "" || staleTag == "" || keepTag == staleTag {
		t.Fatalf("tags %q %q", keepTag, staleTag)
	}
	// Only the label actually sent on the active attempt may be restored.
	plan.Activate(fmt.Appendf(nil, `{"content":%q}`, keepTag))
	if len(plan.active) != 1 {
		t.Fatalf("active labels = %d, want 1", len(plan.active))
	}
	unknown := Prefix + "EMAIL:" + strings.Repeat("M", 22) + "]]"
	rawContent := fmt.Sprintf("keep %s, expired %s, unknown %s!", keepTag, staleTag, unknown)
	wantContent := fmt.Sprintf("keep %s, expired %s, unknown %s!", keep, staleTag, unknown)
	rawArgs := [3]string{matrixArg(keepTag), matrixArg(staleTag), matrixArg(unknown)}
	wantArgs := [3]string{matrixArg(keep), matrixArg(staleTag), matrixArg(unknown)}
	plan.Restored, plan.Missing = 0, 0
	restored, err := plan.Restore(matrixBody(rawContent, rawArgs))
	if err != nil {
		t.Fatal(err)
	}
	if content, args := matrixFields(t, restored); content != wantContent || args != wantArgs || plan.Restored != 2 || plan.Missing != 2 {
		t.Fatalf("ordinary: content=%q args=%v restored=%d missing=%d", content, args, plan.Restored, plan.Missing)
	}
	plan.Restored, plan.Missing = 0, 0
	if content, args := matrixStreamFields(t, plan, rawContent, rawArgs); content != wantContent || args != wantArgs || plan.Restored != 2 || plan.Missing != 2 {
		t.Fatalf("stream: content=%q args=%v restored=%d missing=%d", content, args, plan.Restored, plan.Missing)
	}
}

package privacy

import (
	"encoding/json"
	"fmt"
	"testing"
)

func TestAnalyzeOnlyCountsReportedKinds(t *testing.T) {
	phones := make([]map[string]string, 101)
	for i := range phones {
		phones[i] = map[string]string{"phone": fmt.Sprintf("138%08d", i)}
	}
	raw, err := json.Marshal(map[string]any{"contacts": phones, "email": "user@example.org"})
	if err != nil {
		t.Fatal(err)
	}
	got, err := Analyze(t.Context(), raw)
	if err != nil || len(got.Findings) != 1 || got.Findings[0].Path != "/email" || got.Omitted != 0 {
		t.Fatalf("findings=%d omitted=%d err=%v", len(got.Findings), got.Omitted, err)
	}
}

func TestAnalyzeJoinedAndNestedInput(t *testing.T) {
	input := []byte(`{"messages":[{"content":[{"text":"前 demo@"},{"text":"example.org"}],"tool_calls":[{"function":{"arguments":"{\"password\":\"demo-only\"}"}}]}]}`)
	got, err := Analyze(t.Context(), input)
	if err != nil || len(got.Findings) != 2 {
		t.Fatalf("findings=%d err=%v", len(got.Findings), err)
	}
	mail, password := got.Findings[0], got.Findings[1]
	if mail.Kind != "EMAIL" || mail.Path != "/messages/0/content/0/text…" || mail.Offset != len("前 ") ||
		password.Kind != "SECRET" || password.Path != "/messages/0/tool_calls/0/function/arguments/password" || password.Offset != 0 {
		t.Fatalf("locations: %+v", got.Findings)
	}
}

func TestAnalyzeGroupsWithinOriginalBlock(t *testing.T) {
	input := []byte(`{"type":"reasoning","content":[{"text":"demo@example.org demo@example.org "},{"text":"demo@example.org"}]}`)
	got, err := Analyze(t.Context(), input)
	if err != nil || len(got.Findings) != 2 {
		t.Fatalf("findings=%d err=%v", len(got.Findings), err)
	}
	first, second := got.Findings[0], got.Findings[1]
	if first.Path != "/content/0/text" || first.Count != 2 || second.Path != "/content/1/text" || second.Count != 1 || second.Offset != 0 {
		t.Fatalf("locations: %+v", got.Findings)
	}
}

func TestAnalyzeInputCoverage(t *testing.T) {
	input := []byte(`{"messages":[{"role":"user","content":[{"type":"image_url","image_url":{"url":"https://example.org/image.png"}}]}]}`)
	partial, err := Analyze(t.Context(), input)
	if err != nil || !partial.Partial || len(partial.Findings) != 0 {
		t.Fatalf("image: partial=%t findings=%d err=%v", partial.Partial, len(partial.Findings), err)
	}
	values := make([]string, 103)
	for i := range values {
		values[i] = fmt.Sprintf("user%d@example.org", i)
	}
	raw, err := json.Marshal(map[string]any{"phone": "13800138000", "token": "test", "items": values})
	if err != nil {
		t.Fatal(err)
	}
	result, err := Analyze(t.Context(), raw)
	if err != nil || result.Partial || len(result.Findings) != 100 || result.Omitted != 3 {
		t.Fatalf("partial=%t findings=%d omitted=%d err=%v", result.Partial, len(result.Findings), result.Omitted, err)
	}
	for _, f := range result.Findings {
		if f.Kind != "EMAIL" {
			t.Fatalf("unexpected category %s", f.Kind)
		}
	}
}

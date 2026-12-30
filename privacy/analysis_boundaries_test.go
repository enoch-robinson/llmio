package privacy

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

func TestAnalyzeRejectsInvalidOrExcessiveInput(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if got, err := Analyze(ctx, []byte(`{"password":"demo-only"}`)); err != Unavailable || got.Findings != nil {
		t.Fatalf("cancelled: %+v %v", got, err)
	}
	for _, raw := range []string{`[]`, `null`, `{"email":"a@example.org"} []`, `{"password":"demo-only","\u0070assword":"again"}`, `{"arguments":"{\"x\":1,\"x\":2}"}`, `{"text":"\ud800"}`, "{\"text\":\"\xff\"}"} {
		if got, err := Analyze(t.Context(), []byte(raw)); err != Invalid || got.Findings != nil {
			t.Fatalf("invalid: %+v %v", got, err)
		}
	}
	for _, raw := range [][]byte{make([]byte, MaxBodyBytes+1), []byte(`{"` + strings.Repeat("a", 4097) + `":1}`), []byte(`{"items":` + strings.Repeat("[", 129) + strings.Repeat("]", 129) + `}`), []byte(`{"content":[` + strings.Repeat(`{},`, 8192) + `{}]}`), []byte(`{"text":"` + strings.Repeat("a@example.org ", maxScanHits+1) + `"}`)} {
		if got, err := Analyze(t.Context(), raw); err != Limit || got.Findings != nil {
			t.Fatalf("size %d: %+v %v", len(raw), got, err)
		}
	}
}

func TestAnalyzeRedactedOutput(t *testing.T) {
	raw := []byte(`{"metadata":{"private/name~1":{"password":"demo-only"},"owner@example.org":"one@example.org two@example.org one@example.org"}}`)
	before := bytes.Clone(raw)
	got, err := Analyze(t.Context(), raw)
	if err != nil || got.DetectorVersion == "" || len(got.Findings) != 4 || !bytes.Equal(before, raw) {
		t.Fatalf("analysis: %+v %v", got, err)
	}
	f := got.Findings
	if f[0].Path != "/metadata/*/password" || f[1].Path != "/metadata/@key" || f[2].Path != "/metadata/*" || f[2].Count != 2 || f[3].Count != 1 || f[3].Offset != len("one@example.org ") || f[2].FieldIndex != f[3].FieldIndex {
		t.Fatalf("locations: %+v", f)
	}
	data, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	for _, value := range []string{"private/name", "demo-only", "example.org"} {
		if bytes.Contains(data, []byte(value)) {
			t.Fatal("analysis exposed an input key or value")
		}
	}
}

func TestAnalyzePartialAndNestedArguments(t *testing.T) {
	raw := []byte(`{"previous_response_id":"ignored@example.org","content":[{"text":"not@"},{"type":"image_url","image_url":{"url":"https://example.org/?token=ignored"}},{"text":"example.org"},{"text":" 前 "},{"text":"demo@"},{"text":"example.org","metadata":{"api_key":"test-only"}}],"arguments":"not-json visible@example.org","output":"[{\"arguments\":\"{\\\"url\\\":\\\"https://example.org/?email=alice%40example.org\\\"}\"}]"}`)
	got, err := Analyze(t.Context(), raw)
	if err != nil || !got.Partial || len(got.Findings) != 4 {
		t.Fatalf("analysis: %+v %v", got, err)
	}
	for i, path := range []string{"/content/4/text…", "/content/5/metadata/api_key", "/arguments", "/output/0/arguments/url"} {
		if got.Findings[i].Path != path {
			t.Fatalf("locations: %+v", got.Findings)
		}
	}
	if got.Findings[0].Offset != 0 || got.Findings[2].Offset != len("not-json ") {
		t.Fatalf("offsets: %+v", got.Findings)
	}
}

func TestAnalyzeFocusedOnly(t *testing.T) {
	raw := []byte(`{"seed":"test","secret":"test","token":"test","credential":"test","pwd":"test","mnemonic":"test","phone":"13800138000","card":"4111111111111111","text":"11010519491231002X 192.0.2.1","content":"const token = \"if\";"}`)
	got, err := Analyze(t.Context(), raw)
	if err != nil || got.Partial || got.Findings == nil || len(got.Findings) != 0 || got.Omitted != 0 {
		t.Fatalf("analysis: %+v %v", got, err)
	}
}

func TestAnalyzeAggregatesAfterTruncation(t *testing.T) {
	var text strings.Builder
	for i := 0; i <= maxAnalysisFindings; i++ {
		fmt.Fprintf(&text, "user%d@example.org ", i)
	}
	text.WriteString(strings.Repeat("user0@example.org ", maxScanHits-maxAnalysisFindings-1))
	raw, err := json.Marshal(map[string]string{"text": text.String()})
	if err != nil {
		t.Fatal(err)
	}
	got, err := Analyze(t.Context(), raw)
	if err != nil || len(got.Findings) != maxAnalysisFindings || got.Omitted != 1 || got.Findings[0].Count != maxScanHits-maxAnalysisFindings || got.Findings[0].Offset != 0 {
		t.Fatalf("findings=%d omitted=%d err=%v", len(got.Findings), got.Omitted, err)
	}
}

func TestAnalyzeCountsProtocolSpanOnce(t *testing.T) {
	raw, err := json.Marshal(map[string]string{"text": "note := `\nAuthorization: Bearer demo-only\n`"})
	if err != nil {
		t.Fatal(err)
	}
	got, err := Analyze(t.Context(), raw)
	if err != nil || len(got.Findings) != 1 || got.Findings[0].Count != 1 {
		t.Fatalf("analysis: %+v %v", got, err)
	}
}

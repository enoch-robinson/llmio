package privacy

import (
	"bytes"
	"strconv"
	"testing"
)

func TestToolURLIsText(t *testing.T) {
	p := engineFor(t, policy()).Match(1, "m")
	b := inspect(t, p, `{"messages":[{"tool_calls":[{"function":{"arguments":"{\"url\":\"https://example.org/?email=alice@example.org\"}"}}]}]}`)
	if bytes.Contains(b, []byte("alice")) || p.Masked == 0 {
		t.Fatalf("unscanned tool URL %s", b)
	}
}

func TestURLPreviewDoesNotRelaxRetention(t *testing.T) {
	p := engineFor(t, policy()).Match(1, "m")
	raw := []byte(`{"url":"https://example.org/?email=alice@example.org"}`)
	if out, err := p.PreviewDocument(t.Context(), raw); err != nil || len(out) > 0 || p.Masked == 0 || p.Store {
		t.Fatal(err, string(out), p.Masked, p.Store)
	}
}

func TestSelectiveInspection(t *testing.T) {
	raw := []byte(`{"messages":[{"role":"user","content":[{"type":"image_url","image_url":{"url":"https://example.org/private.png"}},{"type":"text","text":"alice@example.org"}]}]}`)
	strict := policy()
	compatible := policy()
	compatible.Name = "pictures"
	compatible.AllowUnchecked = []string{"image"}
	for _, tc := range []struct {
		name   string
		rules  []Policy
		reject bool
	}{
		{"strict", []Policy{strict}, true},
		{"only_image", []Policy{compatible}, false},
		{"overlap", []Policy{compatible, strict}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := engineFor(t, tc.rules...).Match(1, "m")
			out, err := p.Inspect(t.Context(), raw)
			if len(p.Issues) != 1 || p.Issues[0].Path != "/messages/0/content/0/image_url/url" || p.Issues[0].Reason != "image" {
				t.Fatal(p.Issues)
			}
			if tc.reject {
				if err != Opaque || p.Issues[0].Policy != "test" {
					t.Fatal(err, p.Issues)
				}
				return
			}
			if err != nil || !p.Partial || p.Store || bytes.Contains(out, []byte("alice")) || !bytes.Contains(out, []byte("private.png")) {
				t.Fatal(err, string(out))
			}
			if b, err := p.Projection(t.Context(), raw); err == nil || len(b) > 0 {
				t.Fatal("projection of partial request")
			}
			q := engineFor(t, tc.rules...).Match(1, "m")
			if b, err := q.PreviewDocument(t.Context(), raw); err != nil || len(b) > 0 || q.Counts["EMAIL"] != 1 {
				t.Fatal("preview", err, string(b))
			}
		})
	}
	compatible.Actions = map[string]Action{"EMAIL": {Action: "block"}}
	if _, err := engineFor(t, compatible).Match(1, "m").Inspect(t.Context(), raw); err != Blocked {
		t.Fatal("bypassed explicit block", err)
	}
}

func TestIssueLimitPreservesNonImageObservations(t *testing.T) {
	p := &Plan{}
	s := scanner{plan: p}
	for i := range 8 {
		s.auditPath = "/content/" + strconv.Itoa(i)
		s.noteIssue(InspectionIssue{Reason: "image", Decision: "observe"})
	}
	s.auditPath = "/content/8"
	s.noteIssue(InspectionIssue{Reason: "attachment", Decision: "observe"})
	s.auditPath = "/content/9"
	s.noteIssue(InspectionIssue{Reason: "image_decode", Decision: "observe"})
	if len(p.Issues) != 8 || p.Issues[5].Path != "/content/5" || p.Issues[6].Reason != "image_decode" || p.Issues[7].Reason != "attachment" {
		t.Fatal(p.Issues)
	}
	s.noteIssue(InspectionIssue{Reason: "image", Decision: "reject"})
	s.noteIssue(InspectionIssue{Reason: "reference", Decision: "observe"})
	if len(p.Issues) != 8 || p.Issues[5].Reason != "reference" || p.Issues[7].Decision != "reject" {
		t.Fatal(p.Issues)
	}
}

func TestInspectionScopeAndObservation(t *testing.T) {
	for _, tc := range []struct{ kind, doc string }{
		{"image", `{"image_url":"data:image/png;base64,xxx"}`},
		{"image", `{"inlineData":{"mimeType":"image/png","data":"opaque"}}`},
		{"reference", `{"previous_response_id":"test"}`},
		{"encrypted", `{"type":"redacted_thinking","data":"opaque"}`},
		{"attachment", `{"type":"document","source":{"data":"opaque"}}`},
		{"arguments", `{"function":{"arguments":"read file"}}`},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			cfg := policy()
			cfg.Bind.Models = []string{"m"}
			cfg.Bind.Associations = []uint{2}
			e := engineFor(t, cfg)
			if e.MatchRequest(1, "n") != nil {
				t.Fatal("unexpected match")
			}
			p := e.MatchRequest(1, "m").ForRoute(1, 2)
			if _, err := p.Inspect(t.Context(), []byte(tc.doc)); err != Opaque {
				t.Fatal(err)
			}
			cfg.AllowUnchecked = []string{tc.kind}
			p = engineFor(t, cfg).MatchRequest(1, "m").ForRoute(1, 2)
			if out := inspect(t, p, tc.doc); string(out) != tc.doc || !p.Partial {
				t.Fatal(string(out), p.Issues)
			}
			cfg.Mode = "observe"
			cfg.AllowUnchecked = nil
			p = engineFor(t, cfg).MatchRequest(1, "m").ForRoute(1, 2)
			if out := inspect(t, p, tc.doc); string(out) != tc.doc || len(p.Issues) == 0 || p.Issues[0].Decision != "observe" {
				t.Fatal(string(out), p.Issues)
			}
		})
	}
}

func TestImageExceptionBoundaries(t *testing.T) {
	cfg := policy()
	cfg.AllowUnchecked = []string{"image"}
	for _, raw := range []string{
		`{"data":"alice@example.org"}`,
		`{"inlineData":{"mimeType":"application/pdf","data":"opaque"}}`,
		`{"file_id":"abc"}`,
		`{"id":"alice@example.org"}`,
	} {
		p := engineFor(t, cfg).Match(1, "m")
		if _, err := p.Inspect(t.Context(), []byte(raw)); err != Opaque {
			t.Fatalf("expected rejection for %s: %v", raw, err)
		}
	}
}

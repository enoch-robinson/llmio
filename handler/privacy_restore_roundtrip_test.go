package handler

import (
	"fmt"

	"net/http"
	"strings"
	"testing"

	"github.com/atopos31/llmio/consts"
	"github.com/atopos31/llmio/models"
	"github.com/atopos31/llmio/privacy"
	"github.com/tidwall/gjson"
)

// Synthetic credentials with spaces and escaped quotes, mixed with source
// references that must stay untouched. Values are distinct from existing
// privacy fixtures.
const (
	roundtripPassword   = `cobalt \"lark\" 4821`
	roundtripPassphrase = `silver \'heron\' lane 73`
	roundtripText       = "function sync(client, account) {\n" +
		"  client.password = account.password;\n" +
		"  this.csrfToken = session.csrfToken;\n" +
		"  const password = \"" + roundtripPassword + "\";\n" +
		"  const passphrase = '" + roundtripPassphrase + "';\n" +
		"}"
)

// Unescaped fragments appear verbatim in raw JSON, stored copies and admin
// views regardless of how the full synthetic values are encoded.
var (
	roundtripMarkers = []string{"cobalt", "heron"}
	roundtripLeaks   = append(append([]string{}, roundtripMarkers...), privacy.Prefix)
)

func splitMaskedAcrossEvents(text string) []string {
	var chunks []string
	pos := 0
	for {
		rel := strings.Index(text[pos:], privacy.Prefix)
		if rel < 0 {
			break
		}
		start := pos + rel
		cut := start + len(privacy.Prefix) + 3
		if cut <= pos || cut >= len(text) {
			break
		}
		chunks = append(chunks, text[pos:cut])
		pos = cut
	}
	if pos < len(text) {
		chunks = append(chunks, text[pos:])
	}
	return chunks
}

func streamRoundtripText(t *testing.T, body, deltaPath string) string {
	t.Helper()
	var text strings.Builder
	for line := range strings.SplitSeq(body, "\n") {
		data, ok := strings.CutPrefix(line, "data: ")
		if !ok || data == "[DONE]" {
			continue
		}
		if !gjson.Valid(data) {
			t.Fatalf("invalid SSE data (%d bytes)", len(data))
		}
		v := gjson.Parse(data)
		text.WriteString(v.Get(deltaPath).Str)
	}
	return text.String()
}

func TestPrivacyRestoreRoundtrip(t *testing.T) {
	for _, proto := range []gatewayProtocol{chatProtocol, messagesProtocol, responsesProtocol, geminiProtocol} {
		t.Run(proto.style, func(t *testing.T) {
			if proto.handler == nil {
				t.Fatal("missing protocol handler")
			}
			up := privacyUpstream(t, func(w http.ResponseWriter, r privacyRequest) {
				content := r.text(proto.inputPath)
				checkAbsent(t, "upstream content", content, roundtripMarkers...)
				checkAbsent(t, "upstream wire", r.body, roundtripMarkers...)
				checkAbsent(t, "upstream header", fmt.Sprint(r.Header), roundtripMarkers...)
				if strings.Count(content, privacy.Prefix) != 2 ||
					!strings.Contains(content, `const password = "`+privacy.Prefix) ||
					!strings.Contains(content, `const passphrase = '`+privacy.Prefix) {
					t.Error("unexpected markers in masked payload")
				}
				for _, ref := range []string{"client.password = account.password;", "this.csrfToken = session.csrfToken;"} {
					if !strings.Contains(content, ref) {
						t.Errorf("source reference changed: %q", ref)
					}
				}
				if r.stream() {
					w.Header().Set("Content-Type", "text/event-stream")
					for _, chunk := range splitMaskedAcrossEvents(content) {
						writeFrame(w, fmt.Sprintf("data: "+proto.delta+"\n\n", chunk))
					}
					return
				}
				w.Header().Set("Content-Type", "application/json")
				fmt.Fprintf(w, proto.reply, content)
			})

			cfg := proto.setup(t, up.URL)
			cfg.Policies[0].Retention = "sanitized"
			publish(t, cfg)
			router := proto.router()

			for _, stream := range []bool{false, true} {
				name := "json"
				if stream {
					name = "stream"
				}
				t.Run(name, func(t *testing.T) {
					before := up.calls.Load()
					w := proto.send(router, roundtripText, stream)
					checkCalls(t, name, before+1, up)
					body := checkGateway(t, name, w, 200, "", privacy.Prefix)
					got := gjson.Get(body, proto.outputPath).Str
					if stream {
						got = streamRoundtripText(t, body, proto.deltaPath)
					}
					if got != roundtripText {
						t.Errorf("restore mismatch: got %d bytes, want %d", len(got), len(roundtripText))
					}

					trace := w.Header().Get("X-LLMIO-Trace")
					waitRelayLogs(t)
					event := relayAudit(t, trace)
					proto.checkAudit(t, event, "ok", 1)
					if event.Masked != 2 || event.Restored != 2 || event.Missing != 0 || event.Warned != 0 || event.Model != "m-test" {
						t.Errorf("audit: masked=%d restored=%d missing=%d warned=%d model match=%t", event.Masked, event.Restored, event.Missing, event.Warned, event.Model == "m-test")
					}
					if gjson.Get(event.Counts, "SECRET").Int() != 2 {
						t.Error("expected two secrets in audit counts")
					}
					checkAbsent(t, "audit event", relayJSON(t, event), roundtripLeaks...)

					logs := privacyRows[models.ChatLog](t, models.DB.Where("trace_id = ?", trace), 1)
					log := logs[0]
					if log.Status != consts.StatusSuccess || log.Style != proto.style || log.UpstreamStyle != proto.style {
						t.Error("wrong chat status or protocol")
					}
					checkAbsent(t, "chat log", relayJSON(t, logs), roundtripLeaks...)
					row := privacyRows[models.ChatIO](t, models.DB.Where("log_id = ?", log.ID), 1)[0]
					checkProjection(t, row, log.ID, roundtripLeaks...)

					adminBody := checkExitAdmin(t, router, "privacy/events?trace="+trace, `"outcome":"ok"`)
					checkAbsent(t, "management audit view", adminBody, roundtripLeaks...)
				})
			}
		})
	}
}

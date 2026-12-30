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

const (
	roundtripPassword   = `cobalt \"lark\" 4821`
	roundtripPassphrase = `silver \'heron\' lane 73`
	roundtripText       = sampleAddress + "\nfunction sync(client, account) {\n" +
		"  client.password = account.password;\n" +
		"  this.csrfToken = session.csrfToken;\n" +
		"  const password = \"" + roundtripPassword + "\";\n" +
		"  const passphrase = '" + roundtripPassphrase + "';\n" +
		"}"
)

// Only the data frames carrying a protocol payload contribute to the reply.
func replyFrames(t *testing.T, body string) []gjson.Result {
	t.Helper()
	var frames []gjson.Result
	for line := range strings.SplitSeq(body, "\n") {
		data, ok := strings.CutPrefix(line, "data: ")
		if !ok || data == "[DONE]" {
			continue
		}
		if !gjson.Valid(data) {
			t.Fatalf("invalid SSE data (%d bytes)", len(data))
		}
		frames = append(frames, gjson.Parse(data))
	}
	return frames
}

func streamRoundtripText(t *testing.T, body, deltaPath string) string {
	t.Helper()
	var text strings.Builder
	for _, frame := range replyFrames(t, body) {
		text.WriteString(frame.Get(deltaPath).Str)
	}
	return text.String()
}

func TestPrivacyPasswordBeforeProse(t *testing.T) {
	const text = "password = \"demo-only\"\nplease rotate demo-only today"
	up := privacyUpstream(t, func(w http.ResponseWriter, r privacyRequest) {
		content := r.text(chatProtocol.inputPath)
		checkAbsent(t, "upstream", r.body, "demo-only")
		if strings.Count(content, privacy.Prefix) != 2 {
			t.Error("expected both the assignment and its copy to be masked")
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, chatProtocol.reply, content)
	})
	publish(t, setupPrivacyScope(t, up.URL, "focused", syntheticSQLite))
	w := chatProtocol.send(chatProtocol.router(), text, false)
	body := checkGateway(t, "client", w, 200, "", privacy.Prefix)
	if gjson.Get(body, chatProtocol.outputPath).Str != text {
		t.Error("client did not receive the original text")
	}
	waitRelayLogs(t)
	checkCalls(t, "password before prose", 1, up)
}

// One round trip covers personal data, two escaped credentials and code
// references. Each SSE marker spans two events.
func TestPrivacyGateway(t *testing.T) {
	markers := []string{sampleAddress, "cobalt", "heron", exitCaller, "server-secret"}
	for _, route := range exitRoutes {
		t.Run(route.name, func(t *testing.T) {
			client, provider := route.client, route.upstream
			up := privacyUpstream(t, func(w http.ResponseWriter, r privacyRequest) {
				content := r.text(provider.inputPath)
				checkAbsent(t, "upstream", fmt.Sprint(r.Header, r.body, content), markers...)
				if strings.Count(content, privacy.Prefix) != 3 || !strings.HasPrefix(content, privacy.Prefix) ||
					!strings.Contains(content, `const password = "`+privacy.Prefix) ||
					!strings.Contains(content, `const passphrase = '`+privacy.Prefix) ||
					!strings.Contains(content, `client.password = account.password;`) ||
					!strings.Contains(content, `this.csrfToken = session.csrfToken;`) {
					t.Error("incorrect masking or changed code reference")
				}
				w.Header().Set("X-Unsafe", "server-secret")
				if !r.stream() {
					w.Header().Set("Content-Type", "application/json")
					fmt.Fprintf(w, provider.reply, content)
					return
				}
				w.Header().Set("Content-Type", "text/event-stream")
				for chunk := range strings.SplitAfterSeq(content, privacy.Prefix) {
					writeFrame(w, fmt.Sprintf("data: "+provider.delta+"\n\n", chunk))
				}
				if provider.style == consts.StyleOpenAI {
					writeFrame(w, "data: [DONE]\n\n")
				}
			})
			cfg := setupPrivacyScope(t, up.URL, "expanded", syntheticSQLite)
			requireNoError(t, models.DB.Model(&models.Provider{}).Where("type = ?", consts.StyleOpenAI).Update("type", provider.style).Error)
			publish(t, cfg)
			router := client.router()
			for _, stream := range []bool{false, true} {
				// Bridge streams use protocol-specific terminal frames in the exit and tool tests.
				if stream && (client.delta == "" || client.style != provider.style) {
					continue
				}
				t.Run(fmt.Sprintf("stream=%t", stream), func(t *testing.T) {
					before := up.calls.Load()
					w := client.send(router, roundtripText, stream)
					checkCalls(t, "round trip", before+1, up)
					body := checkGateway(t, "client", w, 200, "", privacy.Prefix, "server-secret")
					got := gjson.Get(body, client.outputPath).Str
					if stream {
						got = streamRoundtripText(t, body, client.deltaPath)
					}
					if got != roundtripText || w.Header().Get("X-Unsafe") != "" || w.Header().Get("Cache-Control") != "no-store" {
						t.Fatal("incorrect restoration or unsafe headers")
					}
					waitRelayLogs(t)
					trace := w.Header().Get("X-LLMIO-Trace")
					ev := relayAudit(t, trace)
					client.checkAudit(t, ev, "ok", 1)
					if ev.Masked != 3 || ev.Restored != 3 || ev.Missing != 0 || ev.Warned != 0 || ev.Model != "m-test" ||
						gjson.Get(ev.Counts, "SECRET").Int() != 2 || gjson.Get(ev.Counts, "EMAIL").Int() != 1 || gjson.GetBytes(ev.Profile, "personal_ns").Int() <= 0 {
						t.Error("unexpected audit counts, model or personal inspection timing")
					}
					log := checkPrivacyChatLog(t, trace)
					privacyRows[models.ChatLog](t, models.DB, int(before)+1)
					if log.Style != client.style || log.UpstreamStyle != provider.style || !stream && log.TotalTokens != 7 {
						t.Errorf("unexpected route or token count: %s -> %s, %d", log.Style, log.UpstreamStyle, log.TotalTokens)
					}
					admin := checkExitAdmin(t, router, "privacy/events?trace="+trace, `"outcome":"ok"`)
					checkAbsent(t, "billing and audit", relayJSON(t, []any{log, ev})+admin, append(markers, privacy.Prefix)...)
				})
			}
		})
	}
}

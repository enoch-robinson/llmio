package handler

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/atopos31/llmio/consts"
	"github.com/atopos31/llmio/models"
	"github.com/atopos31/llmio/privacy"
	"github.com/atopos31/llmio/service"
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
		"  this.#csrfToken = session.csrfToken;\n" +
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

func checkRoundtripLeaks(t *testing.T, where, data string, markers []string) {
	t.Helper()
	for _, marker := range markers {
		if strings.Contains(data, marker) {
			t.Errorf("%s leaked %q: %s", where, marker, data)
		}
	}
}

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
			t.Fatalf("invalid SSE data: %q", data)
		}
		v := gjson.Parse(data)
		text.WriteString(v.Get(deltaPath).Str)
	}
	return text.String()
}

func TestPrivacyRestoreRoundtrip(t *testing.T) {
	styles := []string{consts.StyleOpenAI, consts.StyleAnthropic, consts.StyleOpenAIRes, consts.StyleGemini}
	for _, style := range styles {
		t.Run(style, func(t *testing.T) {
			var proto exitProtocol
			for _, candidate := range generationExits {
				if candidate.style == style {
					proto = candidate
					break
				}
			}
			if proto.handler == nil {
				t.Fatalf("missing protocol fixture for %s", style)
			}
			var calls atomic.Int32
			up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				raw, err := io.ReadAll(r.Body)
				if err != nil {
					t.Errorf("read upstream request: %v", err)
					w.WriteHeader(500)
					return
				}
				content := exitInput(raw, proto.inputPath)
				checkRoundtripLeaks(t, "upstream content", content, roundtripMarkers)
				checkRoundtripLeaks(t, "upstream wire", string(raw), roundtripMarkers)
				checkRoundtripLeaks(t, "upstream header", fmt.Sprint(r.Header), roundtripMarkers)
				if strings.Count(content, privacy.Prefix) != 2 ||
					!strings.Contains(content, `const password = "`+privacy.Prefix) ||
					!strings.Contains(content, `const passphrase = '`+privacy.Prefix) {
					t.Errorf("unexpected masked payload: %q", content)
				}
				for _, ref := range []string{"client.password = account.password;", "this.#csrfToken = session.csrfToken;"} {
					if !strings.Contains(content, ref) {
						t.Errorf("source reference changed: %q in %q", ref, content)
					}
				}
				stream := gjson.GetBytes(raw, "stream").Bool() || strings.HasSuffix(r.URL.Path, ":streamGenerateContent")
				if stream {
					w.Header().Set("Content-Type", "text/event-stream")
					for _, chunk := range splitMaskedAcrossEvents(content) {
						fmt.Fprintf(w, "data: "+proto.delta+"\n\n", chunk)
						if flusher, ok := w.(http.Flusher); ok {
							flusher.Flush()
						}
					}
					return
				}
				w.Header().Set("Content-Type", "application/json")
				fmt.Fprintf(w, proto.reply, content)
			}))
			defer up.Close()

			cfg := setupPrivacy(t, up.URL)
			cfg.Policies[0].Retention = "sanitized"
			if err := models.DB.Model(&models.Provider{}).Where("type = ?", consts.StyleOpenAI).Update("type", style).Error; err != nil {
				t.Fatal(err)
			}
			publish(t, cfg)
			router := exitRouter(proto.route, proto.handler)

			for _, stream := range []bool{false, true} {
				name := "json"
				if stream {
					name = "stream"
				}
				t.Run(name, func(t *testing.T) {
					path := proto.route
					raw := fmt.Sprintf(proto.request, roundtripText)
					if style == consts.StyleGemini {
						action := "generateContent"
						if stream {
							action = "streamGenerateContent"
						}
						path = strings.Replace(path, "*modelAction", "m-test:"+action, 1)
					} else if stream {
						raw = `{"stream":true,` + raw[1:]
					}
					before := calls.Load()
					w := exitRequest(router, path, raw)
					if calls.Load() != before+1 {
						t.Errorf("upstream calls=%d, want %d", calls.Load(), before+1)
					}
					if w.Code != 200 {
						t.Fatalf("HTTP %d: %s", w.Code, w.Body.String())
					}
					body := w.Body.String()
					if strings.Contains(body, privacy.Prefix) {
						t.Errorf("client response still contains mask tag: %s", body)
					}
					got := gjson.Get(body, proto.outputPath).Str
					if stream {
						got = streamRoundtripText(t, body, proto.deltaPath)
					}
					if got != roundtripText {
						t.Errorf("restore mismatch:\n got=%q\nwant=%q", got, roundtripText)
					}

					trace := w.Header().Get("X-LLMIO-Trace")
					if trace == "" {
						t.Fatal("missing trace header")
					}
					waitFor(t, "completed logs", func() bool { return len(service.RunningLogs()) == 0 })
					flushAsyncLogs(t)
					var event models.PrivacyEvent
					if err := models.DB.Where("trace = ?", trace).First(&event).Error; err != nil {
						t.Fatalf("audit event: %v", err)
					}
					if event.Outcome != "ok" || event.Attempts != 1 || event.Masked != 2 || event.Restored != 2 ||
						event.Missing != 0 || event.Warned != 0 || event.KeyID != 42 ||
						event.Protocol != style || event.Model != "m-test" {
						t.Errorf("audit event: %+v", event)
					}
					if gjson.Get(event.Counts, "SECRET").Int() != 2 {
						t.Errorf("audit counts: %s", event.Counts)
					}
					rawEvent, err := json.Marshal(event)
					if err != nil {
						t.Fatal(err)
					}
					checkRoundtripLeaks(t, "audit event", string(rawEvent), roundtripLeaks)

					var logs []models.ChatLog
					if err := models.DB.Where("trace_id = ?", trace).Find(&logs).Error; err != nil {
						t.Fatal(err)
					}
					if len(logs) != 1 {
						t.Fatalf("unexpected chat logs: %+v", logs)
					}
					if logs[0].Status != consts.StatusSuccess ||
						logs[0].Style != style || logs[0].UpstreamStyle != style {
						t.Errorf("unexpected chat logs: %+v", logs)
					}
					rawLogs, err := json.Marshal(logs)
					if err != nil {
						t.Fatal(err)
					}
					checkRoundtripLeaks(t, "chat log", string(rawLogs), roundtripLeaks)
					var ios []models.ChatIO
					if err := models.DB.Where("log_id = ?", logs[0].ID).Find(&ios).Error; err != nil {
						t.Fatal(err)
					}
					if len(ios) != 1 || ios[0].LogId != logs[0].ID {
						t.Errorf("unexpected stored copies: %+v", ios)
					} else {
						stored := string(ios[0].Input) + ios[0].OfString + strings.Join(ios[0].OfStringArray, "")
						if !strings.Contains(stored, "[REDACTED]") {
							t.Errorf("stored copy lacks redaction: %s", stored)
						}
						checkRoundtripLeaks(t, "stored copy", stored, roundtripLeaks)
					}

					admin := httptest.NewRecorder()
					req := httptest.NewRequest("GET", "/api/privacy/events?trace="+trace, nil)
					req.Header.Set("Authorization", "Bearer admin")
					router.ServeHTTP(admin, req)
					adminBody := admin.Body.String()
					if admin.Code != 200 || !strings.Contains(adminBody, `"outcome":"ok"`) {
						t.Errorf("management audit view: HTTP %d %s", admin.Code, adminBody)
					}
					checkRoundtripLeaks(t, "management audit view", adminBody, roundtripLeaks)
				})
			}
		})
	}
}

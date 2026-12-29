package handler

import (
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/atopos31/llmio/consts"
	"github.com/atopos31/llmio/models"
	"github.com/atopos31/llmio/service"
	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
)

const relayStreamRequest = `{"model":"m-test","stream":true,"messages":[{"role":"user","content":"hi"}]}`

func TestRelayStatus(t *testing.T) {
	for _, status := range []int{201, 202, 400, 422, 429} {
		t.Run(strconv.Itoa(status), func(t *testing.T) {
			body := `{"error":{"message":"invalid request"}}`
			if status < 300 {
				body = largeCompletionBody(5)
			}
			retry := ""
			if status == 429 {
				retry = "10"
			}
			checkRelayResponse(t, status, "application/json", body, "", retry, status)
			waitRelayLogs(t)
		})
	}
}

type inspectingDelivery struct {
	gin.ResponseWriter
	beforeWrite func()
}

func (w inspectingDelivery) Write(p []byte) (int, error) {
	w.beforeWrite()
	return w.ResponseWriter.Write(p)
}

func TestProtectedUsageBeforeDelivery(t *testing.T) {
	up := privacyUpstream(t, func(w http.ResponseWriter, _ privacyRequest) {
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, largeCompletionBody(16))
	})
	publish(t, setupPrivacy(t, up.URL))
	c, _ := relayContext(gatewayContext(t.Context()), sampleChat)
	var pending models.ChatLog
	c.Writer = inspectingDelivery{c.Writer, func() {
		waitFor(t, "交付前的在途用量", func() bool {
			logs := service.RunningLogs()
			if len(logs) != 1 || logs[0].TotalTokens != 2 {
				return false
			}
			pending = logs[0]
			return true
		})
	}}
	ChatCompletionsHandler(c)
	waitRelayLogs(t)
	waitPrivacyRelease(t)
	log := privacyRows[models.ChatLog](t, models.DB, 1)[0]
	if pending.Status != consts.StatusRunning || pending.FirstChunkTime <= 0 || pending.Tps <= 0 ||
		log.ID != pending.ID || log.Status != consts.StatusSuccess || log.TotalTokens != 2 ||
		log.FirstChunkTime != pending.FirstChunkTime || log.Tps != pending.Tps {
		t.Errorf("before/after delivery: status=%s/%s first=%v/%v tps=%v/%v usage=%d", pending.Status, log.Status, pending.FirstChunkTime, log.FirstChunkTime, pending.Tps, log.Tps, log.TotalTokens)
	}
}

type failedDelivery struct {
	gin.ResponseWriter
	writes int
}

func (w *failedDelivery) Write([]byte) (int, error) {
	w.writes++
	return 0, io.ErrClosedPipe
}

func TestRelayNonStreamDeliveryFailure(t *testing.T) {
	for _, protected := range []bool{false, true} {
		t.Run("protected="+strconv.FormatBool(protected), func(t *testing.T) {
			up := privacyUpstream(t, func(w http.ResponseWriter, _ privacyRequest) {
				w.Header().Set("Content-Type", "application/json")
				io.WriteString(w, largeCompletionBody(16))
			})
			if protected {
				publish(t, setupPrivacy(t, up.URL))
			} else {
				setupModelDB(t, up.URL, 5, 3, "m-test", syntheticSQLite)
				requireNoError(t, models.DB.AutoMigrate(&models.ChatIO{}))
			}
			c, _ := relayContext(gatewayContext(t.Context()), sampleChat)
			client := &failedDelivery{ResponseWriter: c.Writer}
			c.Writer = client
			ChatCompletionsHandler(c)
			waitRelayLogs(t)
			checkCalls(t, "failed delivery", 1, up)
			log := privacyRows[models.ChatLog](t, models.DB, 1)[0]
			if client.writes != 1 || log.Status != consts.StatusError || log.Retry != 0 || log.AuthKeyID != 42 || log.PromptTokens != 1 || log.CompletionTokens != 1 || log.TotalTokens != 2 {
				t.Errorf("writes=%d status=%s retry=%d key=%d usage=%+v", client.writes, log.Status, log.Retry, log.AuthKeyID, log.Usage)
			}
			if protected {
				waitPrivacyRelease(t)
				if relayAudit(t, log.TraceID).Outcome == "ok" || log.ChatIO || log.Error != "[response_stream] protected response failed" {
					t.Error("protected delivery failure not recorded safely")
				}
				checkNoRows(t, &models.ChatIO{})
			} else if !strings.Contains(log.Error, io.ErrClosedPipe.Error()) {
				t.Errorf("lost write error: %q", log.Error)
			}
		})
	}
}

func TestRelayChatStreamOutcome(t *testing.T) {
	const usage = "data: {\"choices\":[],\"usage\":{\"prompt_tokens\":7,\"completion_tokens\":3}}\n\n"
	const finish = "data: {\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n"
	const done = "data: [DONE]\n\n"
	for _, tc := range []struct {
		name, tail, status string
		tokens             int64
	}{
		{"silent EOF", "", consts.StatusError, 0},
		{"choice only", finish, consts.StatusError, 0},
		{"usage before EOF", finish + usage, consts.StatusError, 10},
		{"done without finish reason", done, consts.StatusSuccess, 0},
		{"usage after choice", finish + usage + done, consts.StatusSuccess, 10},
		{"compact SSE", "data:[DONE]\r\n\r\n", consts.StatusSuccess, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var attempts atomic.Int32
			up := relayServer(t, func(w http.ResponseWriter, r *http.Request) {
				attempts.Add(1)
				w.Header().Set("Content-Type", "text/event-stream")
				writeFrame(w, sseFrame(0))
				io.WriteString(w, tc.tail)
			})
			setupModelDB(t, up.URL, 5, 3, "m-test", syntheticSQLite)
			backup := relayServer(t, func(w http.ResponseWriter, _ *http.Request) {
				attempts.Add(1)
				w.Header().Set("Content-Type", "text/event-stream")
				writeFrame(w, done)
			})
			relayBackup(t, backup.URL, "backup", consts.StyleOpenAI, models.ModelWithProvider{ModelID: relayLink(t).ModelID, ProviderModel: "fallback"})
			res, _ := relayRequest(t, relayStreamRequest)
			body, err := io.ReadAll(res.Body)
			requireNoError(t, err)
			if res.StatusCode != http.StatusOK || string(body) != sseFrame(0)+tc.tail {
				t.Fatalf("unexpected delivery: HTTP %d %q", res.StatusCode, body)
			}
			waitRelayLogs(t)
			var logs []models.ChatLog
			requireNoError(t, models.DB.Find(&logs).Error)
			if attempts.Load() != 1 || len(logs) != 1 || logs[0].Retry != 0 {
				t.Fatalf("attempts=%d logs=%d, expected a single attempt", attempts.Load(), len(logs))
			}
			log := logs[0]
			if log.Status != tc.status || log.TotalTokens != tc.tokens || (tc.status == consts.StatusError && !strings.HasPrefix(log.Error, "[response_stream]")) {
				t.Fatalf("status=%s tokens=%d error=%q, want %s/%d", log.Status, log.TotalTokens, log.Error, tc.status, tc.tokens)
			}
		})
	}
}

func TestRelaySerialToolAccounting(t *testing.T) {
	up := privacyUpstream(t, func(w http.ResponseWriter, r privacyRequest) {
		if r.get("tool_choice.type").Str != "any" || r.get("tool_choice.disable_parallel_tool_use").Type != gjson.True || r.get("tools.0.name").Str != "lookup" {
			t.Error("upstream did not receive the required serial tool constraint")
		}
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"id":"m","type":"message","role":"assistant","content":[{"type":"tool_use","id":"call_1","name":"lookup","input":{}}],"stop_reason":"tool_use","usage":{"input_tokens":7,"output_tokens":3}}`)
	})
	setupErrstageDB(t, up.URL, syntheticSQLite)
	db := models.DB
	requireNoError(t, db.AutoMigrate(&models.ChatIO{}))
	link := relayLink(t)
	requireNoError(t, db.Model(&link).Update("tool_call", true).Error)
	requireNoError(t, db.Model(&models.Provider{}).Where("id = ?", link.ProviderID).Update("type", consts.StyleAnthropic).Error)
	for i, rejectIO := range []bool{false, true} {
		if rejectIO {
			requireNoError(t, db.Exec(`CREATE TRIGGER reject_detail BEFORE INSERT ON chat_ios BEGIN SELECT RAISE(ABORT, 'detail rejected'); END`).Error)
		}
		w := gatewayRequest(ChatCompletionsHandler, `{"model":"m-test","messages":[{"role":"user","content":"hi"}],"tools":[{"type":"function","function":{"name":"lookup","parameters":{"type":"object"}}}],"tool_choice":"required","parallel_tool_calls":false}`)
		choice := gjson.GetBytes(w.Body.Bytes(), "choices.0")
		if w.Code != http.StatusOK || choice.Get("finish_reason").Str != "tool_calls" || choice.Get("message.tool_calls.#").Int() != 1 || choice.Get("message.tool_calls.0.function.name").Str != "lookup" {
			t.Fatalf("unexpected tool response: HTTP %d %s", w.Code, w.Body)
		}
		waitRelayLogs(t)
		checkCalls(t, "serial tool", int32(i+1), up)
		var log models.ChatLog
		requireNoError(t, db.Last(&log).Error)
		if log.AuthKeyID != 42 || log.Status != consts.StatusSuccess || log.Retry != 0 || log.ChatIO == rejectIO || log.PromptTokens != 7 || log.CompletionTokens != 3 || log.TotalTokens != 10 {
			t.Fatalf("rejectIO=%t key=%d status=%s retries=%d IO=%t usage=%+v", rejectIO, log.AuthKeyID, log.Status, log.Retry, log.ChatIO, log.Usage)
		}
	}
}

func TestRelayInterruptedBody(t *testing.T) {
	for _, stream := range []bool{true, false} {
		t.Run("stream="+strconv.FormatBool(stream), func(t *testing.T) {
			up := relayServer(t, func(w http.ResponseWriter, r *http.Request) {
				if stream {
					w.Header().Set("Content-Type", "text/event-stream")
					io.WriteString(w, sseFrame(0))
				} else {
					io.WriteString(w, `{"choices":[`)
				}
				w.(http.Flusher).Flush()
				panic(http.ErrAbortHandler)
			})
			setupErrorBodyDB(t, up.URL, "")
			body := strings.Replace(relayStreamRequest, "true", strconv.FormatBool(stream), 1)
			res, _ := relayRequest(t, body)
			if b, err := io.ReadAll(res.Body); err == nil {
				t.Errorf("unexpected clean EOF after upstream abort: %q", b)
			}
			waitRelayLogs(t)
		})
	}
}

func TestRelayIntegrity(t *testing.T) {
	const end = "data: [DONE]\n\n"
	frame := sseFrame(0)
	for _, tc := range []struct {
		name, first, last string
		length, sample    bool
	}{
		{"sample", frame, end, false, true},
		{"inside data", frame[:18], frame[18:] + end, false, false},
		{"between lines", "event: message\r\n", frame + end, false, false},
		{"declared length", frame, end, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			withHeartbeat(t, 50*time.Millisecond)
			up := relayServer(t, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				if tc.sample {
					w.Header().Set("Content-Type", "application/json")
				}
				if tc.length {
					w.Header().Set("Content-Length", strconv.Itoa(len(tc.first)+len(tc.last)))
				}
				io.WriteString(w, tc.first)
				w.(http.Flusher).Flush()
				if !tc.sample {
					time.Sleep(140 * time.Millisecond)
				}
				io.WriteString(w, tc.last)
			})
			setupErrorBodyDB(t, up.URL, "not-a-match")
			res, _ := relayRequest(t, relayStreamRequest)
			b, err := io.ReadAll(res.Body)
			got := string(b)
			if tc.length {
				if res.ContentLength != -1 || !strings.Contains(got, ": keep-alive\n\n") {
					t.Errorf("length=%d body=%q", res.ContentLength, got)
				}
				got = strings.ReplaceAll(got, ": keep-alive\n\n", "")
			}
			if err != nil || got != tc.first+tc.last {
				t.Errorf("response damaged: %q, err=%v", b, err)
			}
			waitRelayLogs(t)
		})
	}
}

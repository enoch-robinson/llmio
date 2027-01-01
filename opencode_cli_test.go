package main

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/atopos31/llmio/internal/planbridge"
	"github.com/atopos31/llmio/models"
	"github.com/atopos31/llmio/service"
	"github.com/tidwall/gjson"
)

func TestGatewayOpenCodeCLI(t *testing.T) {
	if os.Getenv("LLMIO_TEST_OPENCODE") != "1" {
		t.Skip("set LLMIO_TEST_OPENCODE=1 to run the installed OpenCode v2 and Bun")
	}
	discoveryFixture(t)
	db := models.DB
	pool, err := db.DB()
	discoveryOK(t, err)
	pool.SetMaxOpenConns(1)
	discoveryOK(t, db.AutoMigrate(&models.ChatLog{}, &models.ChatIO{}))
	discoveryOK(t, service.InitLogRecorder(t.Context()))
	t.Cleanup(service.InvalidateModelRouteCache)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		discoveryOK(t, service.WaitForLogIdle(ctx))
	})
	discoveryOK(t, db.Model(&models.Model{}).Where("name = ?", "org/chat").UpdateColumn("discovery", `{"reasoning_efforts":["low","high"],"default_reasoning_effort":"low","context_limit":64000,"output_limit":8192}`).Error)
	discoveryOK(t, db.Model(&models.ModelWithProvider{}).Where("model_id = 1").Updates(map[string]any{"tool_call": true, "with_header": true}).Error)
	gateway := httptest.NewServer(newRouter("admin"))
	defer gateway.Close()
	t.Run("three native providers", func(t *testing.T) {
		testOpenCodeNativeProviders(t, gateway.URL)
	})
	for _, protocol := range []string{"responses", "chat-completions"} {
		t.Run(protocol, func(t *testing.T) {
			type turn struct{ session, cacheKey string }
			var selected atomic.Pointer[turn]
			up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				raw, err := io.ReadAll(r.Body)
				body := gjson.ParseBytes(raw)
				if err != nil || r.Header.Get("Authorization") != "Bearer upstream" || r.Header.Get("X-Opencode-Session") == "" || !body.Get("stream").Bool() || body.Get("model").Str != "private-upstream" {
					t.Error("unexpected upstream credentials, session, stream or model")
				}
				if body.Get("tools.#").Int() > 0 {
					effort := "reasoning_effort"
					if protocol == "responses" {
						effort = "reasoning.effort"
					}
					if body.Get(effort).Str == "high" {
						selected.Store(&turn{r.Header.Get("X-Opencode-Session"), body.Get("prompt_cache_key").Str})
					}
					prepared, err := planbridge.Prepare(raw, "subscription", protocol == "chat-completions")
					converted := gjson.ParseBytes(prepared)
					if err != nil || converted.Get("reasoning.effort").Str != "high" || converted.Get("prompt_cache_key").Raw != body.Get("prompt_cache_key").Raw || !converted.Get("stream").Bool() || converted.Get("store").Raw != "false" {
						t.Errorf("subscription adaptation lost effort, cache key or streaming contract: %v", err)
					}
				}
				w.Header().Set("Content-Type", "text/event-stream")
				if protocol == "responses" {
					if r.URL.Path != "/responses" || body.Get("prompt_cache_key").Str == "" || body.Get("reasoning.summary").Str != "auto" {
						t.Error("missing Responses cache key or reasoning summary")
					}

					io.WriteString(w, `data: {"type":"response.created","response":{"id":"resp_1","status":"in_progress","output":[]}}

data: {"type":"response.output_item.added","output_index":0,"item":{"type":"message","id":"msg_1","role":"assistant","status":"in_progress","content":[]}}

data: {"type":"response.content_part.added","output_index":0,"content_index":0,"item_id":"msg_1","part":{"type":"output_text","text":"","annotations":[]}}

data: {"type":"response.output_text.delta","output_index":0,"content_index":0,"item_id":"msg_1","delta":"probe-ok"}

data: {"type":"response.output_text.done","output_index":0,"content_index":0,"item_id":"msg_1","text":"probe-ok"}

data: {"type":"response.output_item.done","output_index":0,"item":{"type":"message","id":"msg_1","role":"assistant","status":"completed","content":[{"type":"output_text","text":"probe-ok","annotations":[]}]}}

data: {"type":"response.completed","response":{"id":"resp_1","status":"completed","output":[{"type":"message","id":"msg_1","role":"assistant","status":"completed","content":[{"type":"output_text","text":"probe-ok","annotations":[]}]}],"usage":{"input_tokens":2,"output_tokens":1,"total_tokens":3}}}

`)
				} else {
					if r.URL.Path != "/chat/completions" || !body.Get("stream_options.include_usage").Bool() {
						t.Error("missing Chat stream usage")
					}

					io.WriteString(w, `data: {"id":"chatcmpl-1","object":"chat.completion.chunk","choices":[{"index":0,"delta":{"role":"assistant","content":"probe-ok"},"finish_reason":"stop"}]}

data: [DONE]

`)
				}
			}))
			defer up.Close()
			discoveryOK(t, db.Model(&models.Provider{}).Where("id > 0").Update("config", `{"base_url":"`+up.URL+`","api_key":"upstream"}`).Error)
			service.InvalidateModelRouteCache()
			dir := t.TempDir()
			ctx, cancel := context.WithTimeout(t.Context(), 25*time.Second)
			defer cancel()
			writeOpenCodeConfig(t, ctx, dir, gateway.URL+"/v1", "", false, protocol)
			var first *turn
			for i, extra := range [][]string{{"--title", "Local probe", "hello"}, {"--continue", "again"}} {
				args := append([]string{"run", "--standalone", "--model", "llmio/org/chat#high"}, extra...)
				cmd := exec.CommandContext(ctx, "opencode", args...)
				cmd.Dir = dir
				cmd.Env = openCodeTestEnv(dir, "limited")
				out, err := cmd.CombinedOutput()
				current := selected.Swap(nil)
				if err != nil || current == nil || !strings.Contains(string(out), "probe-ok") {
					t.Fatalf("turn %d: discovery → #high → SSE failed: selected=%t, err=%v, output=%s", i+1, current != nil, err, out)
				}
				if first != nil && *first != *current {
					t.Fatal("session header or prompt cache key changed on continuation")
				}
				t.Logf("turn %d: prompt_cache_key present=%t", i+1, current.cacheKey != "")
				first = current
			}
		})
	}
}

func writeOpenCodeConfig(t *testing.T, ctx context.Context, dir, baseURL, existing string, nativeOnly bool, protocols ...string) {
	t.Helper()
	const script = `
		import { buildOpenCodeProviders } from './webui/src/lib/opencode-config.ts'
		import { mergeOpenCodeProviders } from './webui/src/lib/opencode-merge.ts'
		const [baseURL, existing, nativeOnly, ...protocols] = process.argv.slice(1)
		const { configText, providers } = buildOpenCodeProviders({
			id: 'llmio', name: 'Local', baseURL, protocols, nativeOnly: nativeOnly === 'true',
		})
		process.stdout.write(existing ? mergeOpenCodeProviders(existing, providers) : configText)
	`
	args := []string{"--no-install", "--no-env-file", "-e", script, baseURL, existing, fmt.Sprint(nativeOnly)}
	gen := exec.CommandContext(ctx, "bun", append(args, protocols...)...)
	gen.Env = openCodeTestEnv(dir, "")
	config, err := gen.Output()
	if exit, ok := err.(*exec.ExitError); ok {
		t.Fatalf("generate opencode.json: %v: %.600s", err, exit.Stderr)
	}
	discoveryOK(t, err)
	discoveryOK(t, os.WriteFile(filepath.Join(dir, "opencode.json"), config, 0600))
}

func openCodeTestEnv(dir, key string) []string {
	return []string{
		"PATH=" + os.Getenv("PATH"), "HOME=" + dir, "TMPDIR=" + dir, "XDG_CONFIG_HOME=" + dir, "XDG_CACHE_HOME=" + dir,
		"XDG_DATA_HOME=" + dir, "XDG_STATE_HOME=" + dir, "LLMIO_API_KEY=" + key,
		"OPENCODE_DISABLE_MODELS_FETCH=1", "OPENCODE_DISABLE_AUTOUPDATE=1",
	}
}

func testOpenCodeNativeProviders(t *testing.T, gatewayURL string) {
	key := models.AuthKey{Key: "native-probe", Status: new(true), Models: []string{"org/chat", "other"}}
	discoveryOK(t, models.DB.Create(&key).Error)
	var called atomic.Bool
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, err := io.ReadAll(r.Body)
		body := gjson.ParseBytes(raw)
		if err != nil || r.URL.Path != "/v1/messages" || r.Header.Get("x-api-key") != "upstream" ||
			!body.Get("stream").Bool() || body.Get("model").Str != "private-upstream" || body.Get("tools.#").Int() == 0 {
			t.Error("expected native streaming Messages with tools and upstream authorization")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		called.Store(true)
		w.Header().Set("Content-Type", "text/event-stream")
		for _, event := range []string{
			`{"type":"message_start","message":{"id":"msg_1","type":"message","role":"assistant","content":[],"model":"private-upstream","stop_reason":null,"stop_sequence":null,"usage":{"input_tokens":2,"output_tokens":0}}}`,
			`{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`,
			`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"messages-probe-ok"}}`,
			`{"type":"content_block_stop","index":0}`,
			`{"type":"message_delta","delta":{"stop_reason":"end_turn","stop_sequence":null},"usage":{"output_tokens":3}}`,
			`{"type":"message_stop"}`,
		} {
			fmt.Fprintf(w, "event: %s\ndata: %s\n\n", gjson.Get(event, "type").Str, event)
		}
	}))
	defer up.Close()
	discoveryOK(t, models.DB.Model(&models.Provider{}).Where("id > 0").Update("config", `{"base_url":"`+up.URL+`/v1","api_key":"upstream","version":"2023-06-01"}`).Error)
	service.InvalidateModelRouteCache()
	dir := t.TempDir()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	const existing = `{"model":"llmio-anthropic/org/chat","providers":{}}`
	writeOpenCodeConfig(t, ctx, dir, gatewayURL+"/openai/v1", existing, true, "responses", "chat-completions", "anthropic")
	run := func(args ...string) string {
		t.Helper()
		cmd := exec.CommandContext(ctx, "opencode", args...)
		cmd.Dir, cmd.Env = dir, openCodeTestEnv(dir, key.Key)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("opencode %s: %v: %.600s", args[0], err, out)
		}
		return string(out)
	}
	list := run("models", "--standalone")
	for _, protocol := range []string{"responses", "chat", "anthropic"} {
		prefix := "llmio-" + protocol + "/"
		if !strings.Contains(list, prefix+"org/chat") || strings.Contains(list, prefix+"other") != (protocol == "anthropic") || strings.Contains(list, prefix+"responses") {
			t.Fatalf("unexpected %s model list: %.600s", protocol, list)
		}
	}
	out := run("run", "--standalone", "--title", "Messages probe", "hello")
	if !called.Load() || !strings.Contains(out, "messages-probe-ok") {
		t.Fatalf("Anthropic discovery → Messages → SSE failed: %.600s", out)
	}
}

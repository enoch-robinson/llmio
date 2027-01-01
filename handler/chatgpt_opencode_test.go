package handler

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/tidwall/gjson"
)

const openCodeCacheStream = `data: {"type":"response.created","response":{"id":"resp_cache","status":"in_progress","output":[]}}

data: {"type":"response.output_item.added","output_index":0,"item":{"type":"message","id":"msg_1","role":"assistant","status":"in_progress","content":[]}}

data: {"type":"response.content_part.added","output_index":0,"content_index":0,"item_id":"msg_1","part":{"type":"output_text","text":"","annotations":[]}}

data: {"type":"response.output_text.delta","output_index":0,"content_index":0,"item_id":"msg_1","delta":"probe-ok"}

data: {"type":"response.output_text.done","output_index":0,"content_index":0,"item_id":"msg_1","text":"probe-ok"}

data: {"type":"response.output_item.done","output_index":0,"item":{"type":"message","id":"msg_1","role":"assistant","status":"completed","content":[{"type":"output_text","text":"probe-ok","annotations":[]}]}}

data: {"type":"response.completed","response":{"id":"resp_cache","status":"completed","output":[{"type":"message","id":"msg_1","role":"assistant","status":"completed","content":[{"type":"output_text","text":"probe-ok","annotations":[]}]}],"usage":{"input_tokens":30000,"input_tokens_details":{"cached_tokens":28000,"cache_write_tokens":500,"cache_write_tokens_details":{"ttl_30m_tokens":500,"ttl_12h_tokens":0}},"output_tokens":1,"total_tokens":30001}}}

`

func checkOpenCodeSubscriptionUsage(t *testing.T, router http.Handler) {
	t.Helper()
	gateway := httptest.NewServer(router)
	defer gateway.Close()
	dir := t.TempDir()
	ctx, cancel := context.WithTimeout(t.Context(), 25*time.Second)
	defer cancel()
	gen := exec.CommandContext(ctx, "bun", "-e", `import {buildOpenCodeProvider} from '../webui/src/lib/opencode-config.ts'; const {provider}=buildOpenCodeProvider({id:'llmio',name:'Local',baseURL:process.argv[1],protocol:'responses'}); console.log(JSON.stringify({providers:{llmio:provider}}))`, gateway.URL+"/v1")
	config, err := gen.Output()
	requireNoError(t, err)
	requireNoError(t, os.WriteFile(filepath.Join(dir, "opencode.json"), config, 0600))
	cmd := exec.CommandContext(ctx, "opencode", "run", "--standalone", "--format", "json", "--model", "llmio/personal", "--title", "Cache probe", "hello")
	cmd.Dir = dir
	cmd.Env = []string{
		"PATH=" + os.Getenv("PATH"), "HOME=" + dir, "XDG_CONFIG_HOME=" + dir, "XDG_CACHE_HOME=" + dir,
		"XDG_DATA_HOME=" + dir, "XDG_STATE_HOME=" + dir, "LLMIO_API_KEY=device",
		"OPENCODE_DISABLE_MODELS_FETCH=1", "OPENCODE_DISABLE_AUTOUPDATE=1",
	}
	out, err := cmd.Output()
	requireNoError(t, err)
	for line := range bytes.Lines(out) {
		event := gjson.ParseBytes(line)
		if event.Get("type").Str != "step_finish" {
			continue
		}
		tokens := event.Get("part.tokens")
		if tokens.Get("cache.read").Int() != 28000 || tokens.Get("cache.write").Int() != 500 || tokens.Get("input").Int() != 1500 {
			t.Fatal("OpenCode did not receive the expected cached, written and ordinary inputs")
		}
		return
	}
	t.Fatal("missing OpenCode step_finish event")
}

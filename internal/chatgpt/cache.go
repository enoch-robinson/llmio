package chatgpt

import (
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"net/http"
	"regexp"

	"github.com/atopos31/llmio/models"
	"github.com/tidwall/gjson"
)

type cacheContextKey struct{}

type cacheOptions struct {
	key        string
	diagnostic models.CacheDiagnostic
	report     func(models.CacheDiagnostic)
}

var validSessionKey = regexp.MustCompile(`^[A-Za-z0-9_.:-]{1,64}$`)

func WithCacheOptions(ctx context.Context, original, prepared []byte, policy string, report func(models.CacheDiagnostic)) context.Context {
	clientKey := gjson.GetBytes(original, "prompt_cache_key")
	key := gjson.GetBytes(prepared, "prompt_cache_key")
	d := models.CacheDiagnostic{
		SessionPolicy:      "passthrough",
		KeyPresent:         clientKey.Exists() && clientKey.Type != gjson.Null,
		UpstreamKeyPresent: key.Exists() && key.Type != gjson.Null,
		CacheMode:          "implicit",
	}
	switch {
	case clientKey.Type == gjson.String && key.Type == gjson.String:
		d.KeyChanged = new(clientKey.Str != key.Str)
	case !d.KeyPresent && key.Type == gjson.String, !d.UpstreamKeyPresent && clientKey.Type == gjson.String:
		d.KeyChanged = new(true)
	}
	if mode := gjson.GetBytes(prepared, "prompt_cache_options.mode"); mode.Exists() {
		switch mode.Str {
		case "implicit", "explicit":
			d.CacheMode = mode.Str
		default:
			d.CacheMode = "unknown"
		}
	}
	if bytes.Contains(prepared, []byte(`"prompt_cache_breakpoint"`)) {
		gjson.GetBytes(prepared, "input").ForEach(func(_, item gjson.Result) bool {
			for _, name := range []string{"content", "output"} {
				blocks := item.Get(name)
				if !blocks.IsArray() {
					continue
				}
				blocks.ForEach(func(_, block gjson.Result) bool {
					if block.Get("prompt_cache_breakpoint.mode").Str == "explicit" {
						d.ExplicitBreakpoints++
					}
					return true
				})
			}
			return true
		})
	}
	var session string
	if policy == "affinity" {
		d.SessionPolicy = policy
		switch {

		case !d.KeyPresent || !d.UpstreamKeyPresent:
			d.SkipReason = "missing_key"
		case key.Str != clientKey.Str || !validSessionKey.MatchString(key.Str):
			d.SkipReason = "invalid_key"
		default:
			session = key.Str
		}
	}
	return context.WithValue(ctx, cacheContextKey{}, cacheOptions{session, d, report})
}

func (t *boundTransport) applyCacheOptions(r *http.Request) {
	opts, ok := r.Context().Value(cacheContextKey{}).(cacheOptions)
	if !ok {
		return
	}
	if opts.key != "" {
		scope := fmt.Sprintf("%d:%d:%q:%s", t.authorizedAt.UnixNano(), t.DeviceID, t.model, opts.key)
		r.Header.Set("session_id", fmt.Sprintf("%x", sha256.Sum256([]byte(scope))))
		opts.diagnostic.SessionHeaderApplied = true
	}
	if opts.report != nil {
		opts.report(opts.diagnostic)
	}
}

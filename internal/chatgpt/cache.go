package chatgpt

import (
	"bytes"
	"cmp"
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
	session    string
	thread     string
	diagnostic models.CacheDiagnostic
	report     func(models.CacheDiagnostic)
}

var validSessionKey = regexp.MustCompile(`^[A-Za-z0-9_.:-]{1,64}$`)

func sessionHeader(source http.Header, name string) string {
	values := source.Values(name)
	if len(values) != 1 || !validSessionKey.MatchString(values[0]) {
		return ""
	}
	return values[0]
}

func WithCacheOptions(ctx context.Context, original, prepared []byte, source http.Header, policy string, report func(models.CacheDiagnostic)) context.Context {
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
	var session, thread string
	if policy == "affinity" {
		d.SessionPolicy = policy
		switch {
		case d.KeyPresent != d.UpstreamKeyPresent:
			d.SkipReason = "missing_key"
		case d.KeyPresent && (key.Type != gjson.String || clientKey.Type != gjson.String || key.Str != clientKey.Str || !validSessionKey.MatchString(key.Str)):
			d.SkipReason = "invalid_key"
		default:
			openCode := sessionHeader(source, "X-Opencode-Session")
			session = cmp.Or(sessionHeader(source, "session-id"), openCode, key.Str)
			if session == "" {
				d.SkipReason = "missing_key"
			} else {
				thread = cmp.Or(sessionHeader(source, "thread-id"), openCode, session)
			}
		}
	}
	return context.WithValue(ctx, cacheContextKey{}, cacheOptions{session: session, thread: thread, diagnostic: d, report: report})
}

func (t *boundTransport) applyCacheOptions(r *http.Request) {
	opts, ok := r.Context().Value(cacheContextKey{}).(cacheOptions)
	if !ok {
		return
	}
	if opts.session != "" {
		scopedID := func(value string) string {
			scope := fmt.Sprintf("%d:%d:%q:%s", t.authorizedAt.UnixNano(), t.DeviceID, t.model, value)
			return fmt.Sprintf("%x", sha256.Sum256([]byte(scope)))
		}
		r.Header.Set("session-id", scopedID(opts.session))
		r.Header.Set("thread-id", scopedID(opts.thread))
		opts.diagnostic.SessionHeaderApplied = true
	}
	if opts.report != nil {
		opts.report(opts.diagnostic)
	}
}

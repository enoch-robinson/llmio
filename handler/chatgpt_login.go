package handler

import (
	"context"
	"crypto/subtle"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/atopos31/llmio/common"
	"github.com/atopos31/llmio/internal/chatgpt"
	"github.com/gin-gonic/gin"
)

// A browser on a different machine cannot reach a server-side loopback
// listener. Never use proxy-supplied client IPs to make this decision.
func directLoopback(r *http.Request) bool {
	peer, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil || !net.ParseIP(peer).IsLoopback() {
		return false
	}
	for _, h := range []string{"Forwarded", "X-Forwarded-For", "X-Forwarded-Host", "X-Real-IP"} {
		if r.Header.Get(h) != "" {
			return false
		}
	}
	host, _, err := net.SplitHostPort(r.Host)
	if err != nil {
		host = strings.Trim(r.Host, "[]")
	}
	if host != "localhost" && host != "127.0.0.1" && host != "::1" {
		return false
	}
	origin := r.Header.Get("Origin")
	return origin == "" || origin == "http://"+r.Host || origin == "https://"+r.Host
}

func localLogin(m *chatgpt.Manager) gin.HandlerFunc {
	return func(c *gin.Context) {
		if !directLoopback(c.Request) {
			c.AbortWithStatus(http.StatusForbidden)
			return
		}
		l, err := net.Listen("tcp4", "127.0.0.1:0")
		if err != nil {
			common.BadRequest(c, "Use the local pairing helper")
			return
		}
		host := l.Addr().String()
		link, secret, err := m.StartLocal(uint16(l.Addr().(*net.TCPAddr).Port), func() { _ = l.Close() })
		if err != nil {
			common.BadRequest(c, "Cannot start local login")
			return
		}
		auth, _ := url.Parse(link) // produced by siwc.Begin
		state := auth.Query().Get("state")
		var used atomic.Bool
		srv := &http.Server{
			ReadHeaderTimeout: 5 * time.Second, MaxHeaderBytes: 16 << 10,
			Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Cache-Control", "no-store")
				w.Header().Set("Content-Security-Policy", "default-src 'none'; frame-ancestors 'none'")
				w.Header().Set("Referrer-Policy", "no-referrer")
				query, err := url.ParseQuery(r.URL.RawQuery)
				if r.Method != "GET" || r.Host != host || r.URL.Path != "/auth/callback" || len(r.URL.RawQuery) > 16<<10 ||
					err != nil || len(query["state"]) != 1 || state == "" || subtle.ConstantTimeCompare([]byte(query.Get("state")), []byte(state)) != 1 || !used.CompareAndSwap(false, true) {
					http.NotFound(w, r)
					return
				}
				ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
				defer cancel()
				if m.Complete(ctx, secret, r.URL.RawQuery) != nil {
					http.Error(w, "Authorization failed. Return to LLMIO and try again.", http.StatusBadRequest)
					return
				}
				fmt.Fprintln(w, "Connected. You may close this tab and return to LLMIO.")
				if f, ok := w.(http.Flusher); ok {
					f.Flush()
				}
				syncAuthorizedAccount(ctx, m)
			}),
		}
		srv.SetKeepAlivesEnabled(false)
		go func() {
			// Manager cancels the listener on success, failure, replacement
			// and logout. Also cap its life independently of the scheduler.
			timer := time.AfterFunc(5*time.Minute, func() { _ = l.Close() })
			defer timer.Stop()
			_ = srv.Serve(l)
		}()
		common.Success(c, gin.H{"url": link})
	}
}

var helperNames = []string{
	"llmio-auth-windows-amd64.exe", "llmio-auth-windows-arm64.exe",
	"llmio-auth-darwin-arm64", "llmio-auth-darwin-amd64",
	"llmio-auth-linux-amd64", "llmio-auth-linux-arm64",
}

// Only distribute the fixed set of build products shipped next to the
// executable. Never look for executables on the writable database volume.
func helperPath(name string) string {
	if !slices.Contains(helperNames, name) {
		return ""
	}
	exe, err := os.Executable()
	if err != nil {
		return ""
	}
	return checkedHelper(filepath.Join(filepath.Dir(exe), "helpers"), name)
}

func checkedHelper(dir, name string) string {
	if info, err := os.Lstat(dir); err != nil || !info.IsDir() {
		return ""
	}
	path := filepath.Join(dir, name)
	if info, err := os.Lstat(path); err != nil || !info.Mode().IsRegular() || info.Size() == 0 {
		return ""
	}
	return path
}

func availableHelpers(enabled bool) []string {
	names := []string{}
	if enabled {
		for _, name := range helperNames {
			if helperPath(name) != "" {
				names = append(names, name)
			}
		}
	}
	return names
}

func downloadHelper(c *gin.Context) {
	name := c.Param("name")
	path := helperPath(name)
	if path == "" {
		c.AbortWithStatus(http.StatusNotFound)
		return
	}
	c.Header("X-Content-Type-Options", "nosniff")
	c.Header("Content-Type", "application/octet-stream")
	c.FileAttachment(path, name)
}

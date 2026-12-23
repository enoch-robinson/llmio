package handler

import (
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
)

func TestLocalLoginBoundary(t *testing.T) {
	for _, tc := range []struct {
		peer, host, origin, forwarded string
		want                          bool
	}{
		{"127.0.0.1:5050", "localhost:7070", "http://localhost:7070", "", true},
		{"[::1]:5050", "[::1]:7070", "", "", true},
		{"192.0.2.2:5050", "localhost:7070", "", "127.0.0.1", false},
		{"127.0.0.1:5050", "localhost:7070", "", "192.0.2.2", false},
		{"127.0.0.1:5050", "llmio.example", "", "", false},
		{"127.0.0.1:5050", "127.0.0.1:7070", "https://other.example", "", false},
	} {
		req := httptest.NewRequest("POST", "/api/chatgpt/local", nil)
		req.Host, req.RemoteAddr = tc.host, tc.peer
		req.Header.Set("Origin", tc.origin)
		req.Header.Set("X-Forwarded-For", tc.forwarded)
		if directLoopback(req) != tc.want {
			t.Errorf("unexpected login decision: %+v", tc)
		}
	}
}

func TestLocalLoginCanceledAndSuperseded(t *testing.T) {
	_, m := setupChatGPTSetupHandlerDB(t)
	for _, stop := range []func(){m.Cancel, func() { m.Pair() }} {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest("POST", "http://localhost:7070/api/chatgpt/local", nil)
		c.Request.RemoteAddr = "127.0.0.1:45678"
		localLogin(m)(c)
		var res struct{ Data struct{ URL string } }
		if json.Unmarshal(w.Body.Bytes(), &res) != nil || !m.Status().LocalPending {
			t.Fatal("missing local attempt")
		}
		link, _ := url.Parse(res.Data.URL)
		callback, _ := url.Parse(link.Query().Get("redirect_uri"))
		if callback.Hostname() != "127.0.0.1" {
			t.Fatal("bad callback host")
		}
		stop()
		if m.Status().LocalPending {
			t.Error("stale local status")
		}
		if conn, err := net.DialTimeout("tcp", callback.Host, time.Second); err == nil {
			conn.Close()
			t.Fatal("callback still listening")
		}
	}
}

func TestHelperDownloadPaths(t *testing.T) {
	dir := t.TempDir()
	name := helperNames[0]
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte("test"), 0600); err != nil {
		t.Fatal(err)
	}
	if checkedHelper(dir, name) != path || helperPath("../llmio") != "" || helperPath(".credential.key") != "" {
		t.Fatal("invalid helper allowlist")
	}
	if err := os.Symlink(path, filepath.Join(dir, helperNames[1])); err == nil && checkedHelper(dir, helperNames[1]) != "" {
		t.Fatal("helper symlink allowed")
	}
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Params = gin.Params{{Key: "name", Value: "unknown"}}
	downloadHelper(c)
	if w.Code != http.StatusNotFound {
		t.Fatalf("unexpected download code %d", w.Code)
	}
}

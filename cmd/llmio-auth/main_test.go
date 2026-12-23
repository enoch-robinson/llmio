package main

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestServerOrigin(t *testing.T) {
	for origin, ok := range map[string]bool{"https://example.com": true, "http://127.0.0.1:8080": true, "http://[::1]": true, "http://example.com": false, "http://localhost.evil": false, "https://user@example.com": false, "https://example.com?key=foo": false, "https://example.com/path": false, "file:///etc": false} {
		if validServer(origin) != ok {
			t.Errorf("wrong decision for %s", origin)
		}
	}
}

func TestPairingDoesNotFollowRedirectOrExposeSecrets(t *testing.T) {
	var redirected atomic.Bool
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		redirected.Store(true)
	}))
	defer target.Close()
	gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" || r.URL.RawQuery != "" || r.Method != "POST" {
			t.Error("unexpected credentials or method")
		}
		body, _ := io.ReadAll(r.Body)
		if !strings.Contains(string(body), "one-time-secret") {
			t.Error("missing POST capability")
		}
		w.Header().Set("Location", target.URL)
		w.WriteHeader(http.StatusTemporaryRedirect)
		_, _ = w.Write(body)
	}))
	defer gateway.Close()
	err := post(t.Context(), gateway.URL, map[string]string{"code": "one-time-secret"}, nil)
	if err == nil || strings.Contains(err.Error(), "one-time-secret") || redirected.Load() {
		t.Fatal("unsafe pairing redirect")
	}
}

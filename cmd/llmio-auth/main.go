// llmio-auth listens only on the browser machine. The gateway owns the PKCE
// verifier, exchanges the code and is the only process holding refresh tokens.
package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync/atomic"
	"time"
)

func main() {
	server := flag.String("server", "", "LLMIO origin (HTTPS, or HTTP on loopback)")
	flag.Parse()
	if err := run(*server); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func validServer(server string) bool {
	u, err := url.Parse(server)
	if err != nil || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.Path != "" || u.ForceQuery {
		return false
	}
	return u.Scheme == "https" || (u.Scheme == "http" && (u.Hostname() == "127.0.0.1" || u.Hostname() == "::1" || u.Hostname() == "localhost"))
}

func post(ctx context.Context, endpoint string, data, result any) error {
	failed := errors.New("pairing failed; check the gateway and request a new code")
	raw, err := json.Marshal(data)
	if err != nil {
		return failed
	}
	req, err := http.NewRequestWithContext(ctx, "POST", endpoint, bytes.NewReader(raw))
	if err != nil {
		return failed
	}
	req.Header.Set("Content-Type", "application/json")
	client := http.Client{Timeout: 65 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	res, err := client.Do(req)
	if err != nil {
		return failed
	}
	defer res.Body.Close()
	var response struct {
		Code int
		Data json.RawMessage
	}
	if res.StatusCode != 200 || json.NewDecoder(io.LimitReader(res.Body, 32<<10)).Decode(&response) != nil || response.Code != 200 {
		return failed
	}
	if result != nil && json.Unmarshal(response.Data, result) != nil {
		return failed
	}
	return nil
}

func run(server string) error {
	server = strings.TrimRight(server, "/")
	if !validServer(server) {
		return errors.New("provide -server https://your-gateway or a loopback origin")
	}
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return err
	}
	defer l.Close()
	host := l.Addr().String()
	fmt.Printf("Pair only with your own gateway (%s). Enter its one-time code: ", server)
	var code string
	if _, err = fmt.Scanln(&code); err != nil {
		return errors.New("missing pairing code")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	var start struct{ URL, Secret string }
	if err = post(ctx, server+"/oauth/chatgpt/start", map[string]any{"code": code, "port": l.Addr().(*net.TCPAddr).Port}, &start); err != nil {
		return err
	}
	u, err := url.Parse(start.URL)
	if err != nil || u.Scheme != "https" || u.Host != "auth.openai.com" || u.User != nil || u.Path != "/api/accounts/authorize" || u.Query().Get("redirect_uri") != "http://"+host+"/auth/callback" || u.Query().Get("state") == "" || start.Secret == "" {
		return errors.New("invalid authorization destination")
	}
	done := make(chan error, 1)
	var consumed atomic.Bool
	path := "/" + rand.Text()
	srv := http.Server{ReadHeaderTimeout: 5 * time.Second, MaxHeaderBytes: 16 << 10, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("Content-Security-Policy", "default-src 'none'; frame-ancestors 'none'")
		if r.Method != "GET" || r.Host != host {
			http.NotFound(w, r)
			return
		}
		if r.URL.Path == path {
			http.Redirect(w, r, start.URL, http.StatusFound)
			return
		}
		if r.URL.Path != "/auth/callback" || r.URL.Query().Get("state") != u.Query().Get("state") || !consumed.CompareAndSwap(false, true) {
			http.NotFound(w, r)
			return
		}
		err := post(ctx, server+"/oauth/chatgpt/finish", map[string]string{"secret": start.Secret, "query": r.URL.RawQuery}, nil)
		if err != nil {
			http.Error(w, "Authorization failed. Check the gateway.", 400)
		} else {
			fmt.Fprintln(w, "Connected. You may close this tab.")
		}
		done <- err
	})}
	go func() {
		if err := srv.Serve(l); err != nil && !errors.Is(err, http.ErrServerClosed) {
			done <- errors.New("loopback listener failed")
		}
	}()
	fmt.Printf("Continue with ChatGPT: http://%s%s\n", host, path)
	select {
	case err = <-done:
	case <-ctx.Done():
		err = errors.New("authorization expired")
	}
	shutdown, stop := context.WithTimeout(context.Background(), 2*time.Second)
	defer stop()
	_ = srv.Shutdown(shutdown)
	return err
}

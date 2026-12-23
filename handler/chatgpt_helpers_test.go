package handler

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
)

type helperTestTransport func(*http.Request) (*http.Response, error)

func (f helperTestTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func helperTestResponse(req *http.Request, status int, body []byte) *http.Response {
	return &http.Response{
		StatusCode:    status,
		Status:        fmt.Sprintf("%d %s", status, http.StatusText(status)),
		Header:        make(http.Header),
		Body:          io.NopCloser(bytes.NewReader(body)),
		ContentLength: int64(len(body)),
		Request:       req,
	}
}

func helperManifestFor(target string, data []byte) helperManifest {
	m := helperManifest{version: "auth-v1.0.0", hashes: make(map[string][sha256.Size]byte, len(helperNames))}
	for _, name := range helperNames {
		m.hashes[name] = [sha256.Size]byte{}
	}
	if target != "" {
		sum := sha256.Sum256(data)
		m.hashes[target] = sum
	}
	return m
}

func helperTestDelivery(manifest helperManifest, transport http.RoundTripper, localPath func(string) string, remote bool) helperDelivery {
	if localPath == nil {
		localPath = func(string) string { return "" }
	}
	return helperDelivery{
		manifest:      manifest,
		client:        newRemoteHelperClient(transport),
		localPath:     localPath,
		remoteEnabled: remote,
		slots:         make(chan struct{}, helperDownloadConcurrency),
	}
}

func helperTestContext(name string, ctx context.Context, w *httptest.ResponseRecorder) *gin.Context {
	c, _ := gin.CreateTestContext(w)
	req := httptest.NewRequest(http.MethodGet, "http://example.com/api/chatgpt/helpers/"+name, nil)
	if ctx != nil {
		req = req.WithContext(ctx)
	}
	req.Header.Set("Authorization", "Bearer inbound-secret")
	req.Header.Set("Cookie", "session=inbound-secret")
	req.Header.Set("X-Forwarded-For", "192.0.2.1")
	c.Request = req
	c.Params = gin.Params{{Key: "name", Value: name}}
	return c
}

func TestParseHelperManifest(t *testing.T) {
	m, err := parseHelperManifest(embeddedAuthHelperManifest)
	if err != nil {
		t.Fatalf("embedded manifest invalid: %v", err)
	}
	header, _, _ := strings.Cut(string(embeddedAuthHelperManifest), "\n")
	if strings.TrimSpace(header) != "# "+m.version || len(m.hashes) != len(helperNames) {
		t.Fatalf("unexpected embedded manifest: %+v", m)
	}
	for _, name := range helperNames {
		if !m.supports(name) {
			t.Fatalf("missing helper %s", name)
		}
	}
	good := "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	var valid strings.Builder
	valid.WriteString("# auth-v1.0.0\n")
	for _, name := range helperNames {
		valid.WriteString(good + "  " + name + "\n")
	}
	if _, err := parseHelperManifest([]byte(valid.String())); err != nil {
		t.Fatalf("valid manifest rejected: %v", err)
	}
	for name, bad := range map[string]string{
		"empty":          "",
		"header":         "# other-v1.0.0\n" + strings.TrimPrefix(valid.String(), "# auth-v1.0.0\n"),
		"version":        "# auth-../v1\n" + strings.TrimPrefix(valid.String(), "# auth-v1.0.0\n"),
		"version-suffix": "# auth-v1.0.0-beta\n" + strings.TrimPrefix(valid.String(), "# auth-v1.0.0\n"),
		"uppercase":      "# auth-v1.0.0\n" + strings.ToUpper(good) + "  " + helperNames[0] + "\n",
		"single-space":   "# auth-v1.0.0\n" + good + " " + helperNames[0] + "\n",
		"unknown-name":   "# auth-v1.0.0\n" + good + "  .credential.key\n",
		"duplicate":      valid.String() + good + "  " + helperNames[0] + "\n",
		"incomplete":     "# auth-v1.0.0\n" + good + "  " + helperNames[0] + "\n",
		"trailing-space": valid.String() + " \n",
	} {
		if _, err := parseHelperManifest([]byte(bad)); err == nil {
			t.Errorf("malformed manifest accepted: %s", name)
		}
	}
}

func TestHelperReleaseURLUsesEmbeddedVersion(t *testing.T) {
	var got string
	client := newRemoteHelperClient(helperTestTransport(func(req *http.Request) (*http.Response, error) {
		got = req.URL.String()
		return nil, errors.New("stop")
	}))
	_, _ = fetchRemoteHelper(context.Background(), helperNames[0], helperReleaseManifest, client)
	want := "https://github.com/enoch-robinson/llmio/releases/download/" + helperReleaseManifest.version + "/" + helperNames[0]
	if got != want {
		t.Fatalf("release URL = %q, want %q", got, want)
	}
}

func TestHelperAvailabilityAndStatusStayOffline(t *testing.T) {
	manifest := helperManifestFor("", nil)
	if got := availableHelpersFrom(true, manifest, nil, true); !slices.Equal(got, helperNames) {
		t.Fatalf("remote helpers missing from status: %v", got)
	}
	if got := availableHelpersFrom(false, manifest, nil, true); len(got) != 0 {
		t.Fatalf("disabled account received helpers: %v", got)
	}
	if got := availableHelpersFrom(true, manifest, nil, false); len(got) != 0 {
		t.Fatalf("remote disabled but helpers returned: %v", got)
	}
	t.Setenv(helperDownloadEnabledEnv, "1")
	if got := availableHelpers(true); !slices.Equal(got, helperNames) {
		t.Fatalf("status wrapper missing remote helpers: %v", got)
	}
	if got := availableHelpers(false); len(got) != 0 {
		t.Fatalf("disabled status wrapper returned helpers: %v", got)
	}
	for _, value := range []string{"", "0", "true", "yes", " 1"} {
		t.Setenv(helperDownloadEnabledEnv, value)
		if remoteHelpersEnabled() {
			t.Fatalf("env %q enabled remote helpers", value)
		}
	}
}

func TestHelperDownloadLocalPriority(t *testing.T) {
	dir := t.TempDir()
	local := helperNames[0]
	localData := []byte("local-helper")
	path := filepath.Join(dir, local)
	if err := os.WriteFile(path, localData, 0600); err != nil {
		t.Fatal(err)
	}
	calls := 0
	manifest := helperManifestFor(local, []byte("remote-helper"))
	delivery := helperTestDelivery(manifest, helperTestTransport(func(*http.Request) (*http.Response, error) {
		calls++
		return nil, errors.New("network used")
	}), func(name string) string {
		if name == local {
			return path
		}
		return ""
	}, true)
	if got := availableHelpersFrom(true, manifest, delivery.localPath, true); !slices.Equal(got, helperNames) {
		t.Fatalf("helpers status mismatch: %v", got)
	}
	if got := availableHelpersFrom(true, manifest, delivery.localPath, false); !slices.Equal(got, []string{local}) {
		t.Fatalf("local-only status mismatch: %v", got)
	}
	w := httptest.NewRecorder()
	serveHelper(helperTestContext(local, nil, w), delivery)
	if w.Code != http.StatusOK || !bytes.Equal(w.Body.Bytes(), localData) {
		t.Fatalf("local helper not served: %d %q", w.Code, w.Body.String())
	}
	if w.Header().Get("X-Content-Type-Options") != "nosniff" || w.Header().Get("Content-Type") != "application/octet-stream" {
		t.Fatal("local helper headers changed")
	}
	if calls != 0 {
		t.Fatalf("local helper used network %d times", calls)
	}
}

func TestHelperDownloadSuccessAndHeaders(t *testing.T) {
	name := helperNames[2]
	payload := []byte("verified helper bytes")
	calls := 0
	delivery := helperTestDelivery(helperManifestFor(name, payload), helperTestTransport(func(req *http.Request) (*http.Response, error) {
		calls++
		if req.Method != http.MethodGet {
			t.Errorf("unexpected method %s", req.Method)
		}
		wantURL := "https://github.com/enoch-robinson/llmio/releases/download/auth-v1.0.0/" + name
		if req.URL.String() != wantURL {
			t.Errorf("request URL = %q, want %q", req.URL.String(), wantURL)
		}
		if len(req.Header) != 0 {
			t.Errorf("inbound headers forwarded: %v", req.Header)
		}
		return helperTestResponse(req, http.StatusOK, payload), nil
	}), nil, true)
	for i := 0; i < 2; i++ {
		w := httptest.NewRecorder()
		serveHelper(helperTestContext(name, nil, w), delivery)
		if w.Code != http.StatusOK || !bytes.Equal(w.Body.Bytes(), payload) {
			t.Fatalf("download %d failed: %d %q", i, w.Code, w.Body.String())
		}
		if got := w.Header().Get("X-Content-Type-Options"); got != "nosniff" {
			t.Errorf("nosniff = %q", got)
		}
		if got := w.Header().Get("Content-Type"); got != "application/octet-stream" {
			t.Errorf("content type = %q", got)
		}
		if got := w.Header().Get("Content-Disposition"); got != `attachment; filename="`+name+`"` {
			t.Errorf("disposition = %q", got)
		}
		if got := w.Header().Get("Content-Length"); got != fmt.Sprint(len(payload)) {
			t.Errorf("content length = %q", got)
		}
		if got := w.Header().Get("Cache-Control"); got != "no-store" {
			t.Errorf("cache control = %q", got)
		}
	}
	if calls != 2 {
		t.Fatalf("downloads were cached: calls=%d", calls)
	}
}

func TestHelperDownloadRejectsBadDigestAndErrors(t *testing.T) {
	name := helperNames[1]
	payload := []byte("tampered helper bytes")
	tests := map[string]struct {
		manifest helperManifest
		respond  func(*http.Request) (*http.Response, error)
	}{
		"bad-digest": {
			manifest: helperManifestFor(name, []byte("expected other bytes")),
			respond: func(req *http.Request) (*http.Response, error) {
				return helperTestResponse(req, http.StatusOK, payload), nil
			},
		},
		"offline": {
			manifest: helperManifestFor(name, payload),
			respond: func(*http.Request) (*http.Response, error) {
				return nil, errors.New("dial secret.invalid: refused")
			},
		},
		"http-error": {
			manifest: helperManifestFor(name, payload),
			respond: func(req *http.Request) (*http.Response, error) {
				return helperTestResponse(req, http.StatusInternalServerError, []byte("upstream details")), nil
			},
		},
		"empty": {
			manifest: helperManifestFor(name, []byte{}),
			respond: func(req *http.Request) (*http.Response, error) {
				return helperTestResponse(req, http.StatusOK, nil), nil
			},
		},
	}
	for label, tc := range tests {
		t.Run(label, func(t *testing.T) {
			delivery := helperTestDelivery(tc.manifest, helperTestTransport(tc.respond), nil, true)
			w := httptest.NewRecorder()
			serveHelper(helperTestContext(name, nil, w), delivery)
			if w.Code != http.StatusBadGateway || w.Body.String() != helperDownloadError {
				t.Fatalf("unexpected failure response: %d %q", w.Code, w.Body.String())
			}
			if strings.Contains(w.Body.String(), "secret.invalid") || strings.Contains(w.Body.String(), "upstream") {
				t.Fatalf("failure leaked details: %q", w.Body.String())
			}
		})
	}
}

func TestHelperDownloadWhitelistAndDisabled(t *testing.T) {
	calls := 0
	delivery := helperTestDelivery(helperManifestFor(helperNames[0], []byte("payload")), helperTestTransport(func(*http.Request) (*http.Response, error) {
		calls++
		return nil, errors.New("network used")
	}), nil, true)
	for _, name := range []string{"unknown", "../llmio", ".credential.key", "https://evil.example/x", ""} {
		w := httptest.NewRecorder()
		serveHelper(helperTestContext(name, nil, w), delivery)
		if w.Code != http.StatusNotFound {
			t.Fatalf("invalid name %q returned %d", name, w.Code)
		}
	}
	delivery.remoteEnabled = false
	w := httptest.NewRecorder()
	serveHelper(helperTestContext(helperNames[0], nil, w), delivery)
	if w.Code != http.StatusNotFound {
		t.Fatalf("remote disabled returned %d", w.Code)
	}
	if calls != 0 {
		t.Fatalf("rejected downloads used network %d times", calls)
	}
}

func TestHelperDownloadSizeLimit(t *testing.T) {
	name := helperNames[3]
	t.Run("chunked-too-large", func(t *testing.T) {
		payload := bytes.Repeat([]byte{'x'}, helperMaxBytes+1)
		delivery := helperTestDelivery(helperManifestFor(name, payload), helperTestTransport(func(req *http.Request) (*http.Response, error) {
			resp := helperTestResponse(req, http.StatusOK, payload)
			resp.ContentLength = -1
			return resp, nil
		}), nil, true)
		w := httptest.NewRecorder()
		serveHelper(helperTestContext(name, nil, w), delivery)
		if w.Code != http.StatusBadGateway || w.Body.String() != helperDownloadError {
			t.Fatalf("oversized body accepted: %d", w.Code)
		}
	})
	t.Run("declared-too-large", func(t *testing.T) {
		payload := []byte("small")
		delivery := helperTestDelivery(helperManifestFor(name, payload), helperTestTransport(func(req *http.Request) (*http.Response, error) {
			resp := helperTestResponse(req, http.StatusOK, payload)
			resp.ContentLength = helperMaxBytes + 1
			return resp, nil
		}), nil, true)
		w := httptest.NewRecorder()
		serveHelper(helperTestContext(name, nil, w), delivery)
		if w.Code != http.StatusBadGateway || w.Body.String() != helperDownloadError {
			t.Fatalf("oversized response accepted: %d", w.Code)
		}
	})
}

func TestHelperDownloadRedirects(t *testing.T) {
	name := helperNames[4]
	payload := []byte("redirected helper bytes")
	t.Run("allowed-and-stripped", func(t *testing.T) {
		calls := 0
		delivery := helperTestDelivery(helperManifestFor(name, payload), helperTestTransport(func(req *http.Request) (*http.Response, error) {
			calls++
			if calls == 1 {
				resp := helperTestResponse(req, http.StatusFound, nil)
				resp.Header.Set("Location", "https://release-assets.githubusercontent.com/github-production-release-asset-abc?token=xyz")
				return resp, nil
			}
			if got := req.URL.String(); got != "https://release-assets.githubusercontent.com/github-production-release-asset-abc?token=xyz" {
				t.Errorf("redirect URL = %q", got)
			}
			if len(req.Header) != 0 {
				t.Errorf("redirect carried headers: %v", req.Header)
			}
			return helperTestResponse(req, http.StatusOK, payload), nil
		}), nil, true)
		w := httptest.NewRecorder()
		serveHelper(helperTestContext(name, nil, w), delivery)
		if w.Code != http.StatusOK || !bytes.Equal(w.Body.Bytes(), payload) || calls != 2 {
			t.Fatalf("valid redirect failed: code=%d calls=%d body=%q", w.Code, calls, w.Body.String())
		}
	})
	for label, location := range map[string]string{
		"http":       "http://github.com/enoch-robinson/llmio/releases/download/auth-v1.0.0/" + name,
		"other-host": "https://evil.example/helper",
		"port":       "https://github.com:8443/helper",
		"userinfo":   "https://user:pass@github.com/helper",
		"lookalike":  "https://github.com.evil.example/helper",
	} {
		t.Run(label, func(t *testing.T) {
			calls := 0
			delivery := helperTestDelivery(helperManifestFor(name, payload), helperTestTransport(func(req *http.Request) (*http.Response, error) {
				calls++
				resp := helperTestResponse(req, http.StatusFound, nil)
				resp.Header.Set("Location", location)
				return resp, nil
			}), nil, true)
			w := httptest.NewRecorder()
			serveHelper(helperTestContext(name, nil, w), delivery)
			if w.Code != http.StatusBadGateway || w.Body.String() != helperDownloadError || calls != 1 {
				t.Fatalf("unsafe redirect accepted: code=%d calls=%d body=%q", w.Code, calls, w.Body.String())
			}
		})
	}
}

func TestHelperDownloadConcurrencyLimit(t *testing.T) {
	name := helperNames[5]
	calls := 0
	delivery := helperTestDelivery(helperManifestFor(name, []byte("payload")), helperTestTransport(func(*http.Request) (*http.Response, error) {
		calls++
		return nil, errors.New("network used")
	}), nil, true)
	for i := 0; i < helperDownloadConcurrency; i++ {
		delivery.slots <- struct{}{}
	}
	w := httptest.NewRecorder()
	serveHelper(helperTestContext(name, nil, w), delivery)
	if w.Code != http.StatusBadGateway || w.Body.String() != helperDownloadError || calls != 0 {
		t.Fatalf("busy download not rejected safely: code=%d calls=%d", w.Code, calls)
	}
}

func TestHelperDownloadHonorsCanceledRequest(t *testing.T) {
	name := helperNames[0]
	payload := []byte("payload")
	delivery := helperTestDelivery(helperManifestFor(name, payload), helperTestTransport(func(req *http.Request) (*http.Response, error) {
		<-req.Context().Done()
		return nil, req.Context().Err()
	}), nil, true)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	w := httptest.NewRecorder()
	serveHelper(helperTestContext(name, ctx, w), delivery)
	if w.Code != http.StatusBadGateway || w.Body.String() != helperDownloadError {
		t.Fatalf("canceled download response: %d %q", w.Code, w.Body.String())
	}
}

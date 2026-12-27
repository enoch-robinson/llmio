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

func helperTestDelivery(manifest helperManifest, transport http.RoundTripper, localPath func(string) string) helperDelivery {
	if localPath == nil {
		localPath = func(string) string { return "" }
	}
	return helperDelivery{
		manifest:      manifest,
		client:        newRemoteHelperClient(transport),
		localPath:     localPath,
		remoteEnabled: true,
		slots:         make(chan struct{}, helperDownloadConcurrency),
	}
}

func requestHelper(d helperDelivery, name string, ctx context.Context) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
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
	serveHelper(c, d)
	return w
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
	client := newRemoteHelperClient(planMock(func(req *http.Request) (*http.Response, error) {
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
	requireNoError(t, os.WriteFile(path, localData, 0600))
	calls := 0
	manifest := helperManifestFor(local, []byte("remote-helper"))
	delivery := helperTestDelivery(manifest, planMock(func(*http.Request) (*http.Response, error) {
		calls++
		return nil, errors.New("network used")
	}), func(name string) string {
		if name == local {
			return path
		}
		return ""
	})
	if got := availableHelpersFrom(true, manifest, delivery.localPath, true); !slices.Equal(got, helperNames) {
		t.Fatalf("helpers status mismatch: %v", got)
	}
	if got := availableHelpersFrom(true, manifest, delivery.localPath, false); !slices.Equal(got, []string{local}) {
		t.Fatalf("local-only status mismatch: %v", got)
	}
	w := requestHelper(delivery, local, nil)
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
	delivery := helperTestDelivery(helperManifestFor(name, payload), planMock(func(req *http.Request) (*http.Response, error) {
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
	}), nil)
	for i := 0; i < 2; i++ {
		w := requestHelper(delivery, name, nil)
		if w.Code != http.StatusOK || !bytes.Equal(w.Body.Bytes(), payload) {
			t.Fatalf("download %d failed: %d %q", i, w.Code, w.Body.String())
		}
		for field, want := range map[string]string{
			"X-Content-Type-Options": "nosniff",
			"Content-Type":           "application/octet-stream",
			"Content-Disposition":    `attachment; filename="` + name + `"`,
			"Content-Length":         fmt.Sprint(len(payload)),
			"Cache-Control":          "no-store",
		} {
			if got := w.Header().Get(field); got != want {
				t.Errorf("%s = %q, want %q", field, got, want)
			}
		}
	}
	if calls != 2 {
		t.Fatalf("downloads were cached: calls=%d", calls)
	}
}

func TestHelperDownloadRejectsBadDigestAndErrors(t *testing.T) {
	name := helperNames[1]
	payload := []byte("tampered helper bytes")
	for _, tc := range []struct {
		name           string
		expected, body []byte
		status         int
	}{
		{"bad-digest", []byte("expected other bytes"), payload, http.StatusOK},
		{"offline", payload, nil, 0},
		{"http-error", payload, []byte("upstream details"), http.StatusInternalServerError},
		{"empty", nil, nil, http.StatusOK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			transport := planMock(func(req *http.Request) (*http.Response, error) {
				if tc.status == 0 {
					return nil, errors.New("dial secret.invalid: refused")
				}
				return helperTestResponse(req, tc.status, tc.body), nil
			})
			delivery := helperTestDelivery(helperManifestFor(name, tc.expected), transport, nil)
			w := requestHelper(delivery, name, nil)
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
	delivery := helperTestDelivery(helperManifestFor(helperNames[0], []byte("payload")), planMock(func(*http.Request) (*http.Response, error) {
		calls++
		return nil, errors.New("network used")
	}), nil)
	for _, name := range []string{"unknown", "../llmio", ".credential.key", "https://evil.example/x", ""} {
		w := requestHelper(delivery, name, nil)
		if w.Code != http.StatusNotFound {
			t.Fatalf("invalid name %q returned %d", name, w.Code)
		}
	}
	delivery.remoteEnabled = false
	w := requestHelper(delivery, helperNames[0], nil)
	if w.Code != http.StatusNotFound {
		t.Fatalf("remote disabled returned %d", w.Code)
	}
	if calls != 0 {
		t.Fatalf("rejected downloads used network %d times", calls)
	}
}

func TestHelperDownloadSizeLimit(t *testing.T) {
	name := helperNames[3]
	for _, tc := range []struct {
		name    string
		payload []byte
		length  int64
	}{
		{"chunked-too-large", bytes.Repeat([]byte("x"), helperMaxBytes+1), -1},
		{"declared-too-large", []byte("small"), helperMaxBytes + 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			delivery := helperTestDelivery(helperManifestFor(name, tc.payload), planMock(func(req *http.Request) (*http.Response, error) {
				resp := helperTestResponse(req, http.StatusOK, tc.payload)
				resp.ContentLength = tc.length
				return resp, nil
			}), nil)
			w := requestHelper(delivery, name, nil)
			if w.Code != http.StatusBadGateway || w.Body.String() != helperDownloadError {
				t.Fatalf("oversized response accepted: %d", w.Code)
			}
		})
	}
}

func TestHelperDownloadRedirects(t *testing.T) {
	name := helperNames[4]
	payload := []byte("redirected helper bytes")
	t.Run("allowed-and-stripped", func(t *testing.T) {
		calls := 0
		delivery := helperTestDelivery(helperManifestFor(name, payload), planMock(func(req *http.Request) (*http.Response, error) {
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
		}), nil)
		w := requestHelper(delivery, name, nil)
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
			delivery := helperTestDelivery(helperManifestFor(name, payload), planMock(func(req *http.Request) (*http.Response, error) {
				calls++
				resp := helperTestResponse(req, http.StatusFound, nil)
				resp.Header.Set("Location", location)
				return resp, nil
			}), nil)
			w := requestHelper(delivery, name, nil)
			if w.Code != http.StatusBadGateway || w.Body.String() != helperDownloadError || calls != 1 {
				t.Fatalf("unsafe redirect accepted: code=%d calls=%d body=%q", w.Code, calls, w.Body.String())
			}
		})
	}
}

func TestHelperDownloadConcurrencyLimit(t *testing.T) {
	name := helperNames[5]
	calls := 0
	delivery := helperTestDelivery(helperManifestFor(name, []byte("payload")), planMock(func(*http.Request) (*http.Response, error) {
		calls++
		return nil, errors.New("network used")
	}), nil)
	for i := 0; i < helperDownloadConcurrency; i++ {
		delivery.slots <- struct{}{}
	}
	w := requestHelper(delivery, name, nil)
	if w.Code != http.StatusBadGateway || w.Body.String() != helperDownloadError || calls != 0 {
		t.Fatalf("busy download not rejected safely: code=%d calls=%d", w.Code, calls)
	}
}

func TestHelperDownloadHonorsCanceledRequest(t *testing.T) {
	name := helperNames[0]
	payload := []byte("payload")
	delivery := helperTestDelivery(helperManifestFor(name, payload), planMock(func(req *http.Request) (*http.Response, error) {
		<-req.Context().Done()
		return nil, req.Context().Err()
	}), nil)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	w := requestHelper(delivery, name, ctx)
	if w.Code != http.StatusBadGateway || w.Body.String() != helperDownloadError {
		t.Fatalf("canceled download response: %d %q", w.Code, w.Body.String())
	}
}

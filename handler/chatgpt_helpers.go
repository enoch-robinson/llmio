package handler

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
)

var helperNames = []string{
	"llmio-auth-windows-amd64.exe", "llmio-auth-windows-arm64.exe",
	"llmio-auth-darwin-arm64", "llmio-auth-darwin-amd64",
	"llmio-auth-linux-amd64", "llmio-auth-linux-arm64",
}

const (
	helperDownloadEnabledEnv  = "LLMIO_AUTH_HELPER_DOWNLOAD"
	helperReleaseBaseURL      = "https://github.com/enoch-robinson/llmio/releases/download/"
	helperMaxBytes            = 10 << 20
	helperDownloadTimeout     = 30 * time.Second
	helperMaxRedirects        = 5
	helperDownloadConcurrency = 2
	helperDownloadError       = "Helper download unavailable"
)

var helperVersionPattern = regexp.MustCompile(`^auth-v[0-9]+\.[0-9]+\.[0-9]+$`)

// Release downloads use a reviewed, embedded manifest, never remote checksums.
// Invalid metadata disables remote downloads without affecting local helpers.
//
//go:embed auth-helpers.sha256
var embeddedAuthHelperManifest []byte

type helperManifest struct {
	version string
	hashes  map[string][sha256.Size]byte
}

func parseHelperManifest(data []byte) (helperManifest, error) {
	var m helperManifest
	scanner := bufio.NewScanner(bytes.NewReader(data))
	if !scanner.Scan() {
		return m, errors.New("missing manifest header")
	}
	version, ok := strings.CutPrefix(scanner.Text(), "# ")
	if !ok || !helperVersionPattern.MatchString(version) {
		return m, errors.New("invalid manifest header")
	}
	m.version = version
	m.hashes = make(map[string][sha256.Size]byte, len(helperNames))
	for scanner.Scan() {
		digest, name, ok := strings.Cut(scanner.Text(), "  ")
		if !ok || !slices.Contains(helperNames, name) {
			return helperManifest{}, errors.New("invalid manifest entry")
		}
		decoded, err := hex.DecodeString(digest)
		if err != nil || len(decoded) != sha256.Size || strings.ToLower(digest) != digest {
			return helperManifest{}, errors.New("invalid manifest digest")
		}
		if _, exists := m.hashes[name]; exists {
			return helperManifest{}, errors.New("duplicate manifest entry")
		}
		m.hashes[name] = [sha256.Size]byte(decoded)
	}
	if err := scanner.Err(); err != nil {
		return helperManifest{}, err
	}
	if len(m.hashes) != len(helperNames) {
		return helperManifest{}, errors.New("incomplete manifest")
	}
	return m, nil
}

var helperReleaseManifest, _ = parseHelperManifest(embeddedAuthHelperManifest)

func (m helperManifest) supports(name string) bool {
	_, ok := m.hashes[name]
	return ok
}

func remoteHelpersEnabled() bool {
	return os.Getenv(helperDownloadEnabledEnv) == "1"
}

// Only use local overrides next to the executable, never the database volume.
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
	return availableHelpersFrom(enabled, helperReleaseManifest, helperPath, remoteHelpersEnabled())
}

func availableHelpersFrom(enabled bool, manifest helperManifest, localPath func(string) string, remote bool) []string {
	names := []string{}
	if !enabled {
		return names
	}
	for _, name := range helperNames {
		local := localPath != nil && localPath(name) != ""
		if local || (remote && manifest.supports(name)) {
			names = append(names, name)
		}
	}
	return names
}

type helperDelivery struct {
	manifest      helperManifest
	client        *http.Client
	localPath     func(string) string
	remoteEnabled bool
	slots         chan struct{}
}

var helperDownloadClient = newRemoteHelperClient(nil)
var helperDownloadSlots = make(chan struct{}, helperDownloadConcurrency)

func downloadHelper(c *gin.Context) {
	serveHelper(c, helperDelivery{
		manifest:      helperReleaseManifest,
		client:        helperDownloadClient,
		localPath:     helperPath,
		remoteEnabled: remoteHelpersEnabled(),
		slots:         helperDownloadSlots,
	})
}

func serveHelper(c *gin.Context, d helperDelivery) {
	name := c.Param("name")
	if !slices.Contains(helperNames, name) {
		c.AbortWithStatus(http.StatusNotFound)
		return
	}
	if path := d.localPath(name); path != "" {
		c.Header("X-Content-Type-Options", "nosniff")
		c.Header("Content-Type", "application/octet-stream")
		c.FileAttachment(path, name)
		return
	}
	if !d.remoteEnabled || !d.manifest.supports(name) {
		c.AbortWithStatus(http.StatusNotFound)
		return
	}
	// Keep the slot until the verified buffer is sent, including slow clients.
	c.Header("X-Content-Type-Options", "nosniff")
	select {
	case d.slots <- struct{}{}:
		defer func() { <-d.slots }()
	default:
		c.String(http.StatusBadGateway, helperDownloadError)
		return
	}
	data, err := fetchRemoteHelper(c.Request.Context(), name, d.manifest, d.client)
	if err != nil {
		c.String(http.StatusBadGateway, helperDownloadError)
		return
	}
	c.Header("Cache-Control", "no-store")
	c.Header("Content-Disposition", fmt.Sprintf("attachment; filename=%q", name))
	c.Header("Content-Length", strconv.Itoa(len(data)))
	c.Data(http.StatusOK, "application/octet-stream", data)
}

var errHelperDownload = errors.New("helper download failed")

func fetchRemoteHelper(ctx context.Context, name string, m helperManifest, client *http.Client) ([]byte, error) {
	expected, ok := m.hashes[name]
	if !ok || client == nil || !helperVersionPattern.MatchString(m.version) {
		return nil, errHelperDownload
	}
	// Start a clean request without forwarding browser credentials or cookies.
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, helperReleaseBaseURL+m.version+"/"+name, nil)
	if err != nil {
		return nil, errHelperDownload
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, errHelperDownload
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK || resp.Request == nil || validateHelperURL(resp.Request.URL) != nil {
		return nil, errHelperDownload
	}
	if resp.ContentLength > helperMaxBytes {
		return nil, errHelperDownload
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, helperMaxBytes+1))
	if err != nil || len(data) == 0 || len(data) > helperMaxBytes {
		return nil, errHelperDownload
	}
	if sha256.Sum256(data) != expected {
		return nil, errHelperDownload
	}
	return data, nil
}

func validateHelperURL(u *url.URL) error {
	if u == nil || u.Scheme != "https" || u.User != nil || u.Port() != "" {
		return errHelperDownload
	}
	host := u.Hostname()
	if host != "github.com" && host != "release-assets.githubusercontent.com" {
		return errHelperDownload
	}
	return nil
}

func checkHelperRedirect(req *http.Request, via []*http.Request) error {
	if len(via) >= helperMaxRedirects {
		return errHelperDownload
	}
	if err := validateHelperURL(req.URL); err != nil {
		return err
	}
	// Redirect requests must stay bare; do not carry headers or referrers.
	req.Header = make(http.Header)
	return nil
}

func newRemoteHelperClient(transport http.RoundTripper) *http.Client {
	if transport == nil {
		transport = &http.Transport{
			Proxy:                 nil,
			DialContext:           (&net.Dialer{Timeout: 5 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
			TLSHandshakeTimeout:   5 * time.Second,
			ResponseHeaderTimeout: 10 * time.Second,
			IdleConnTimeout:       30 * time.Second,
			ForceAttemptHTTP2:     true,
		}
	}
	return &http.Client{
		Transport:     transport,
		CheckRedirect: checkHelperRedirect,
		Timeout:       helperDownloadTimeout,
	}
}

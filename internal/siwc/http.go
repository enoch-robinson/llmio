package siwc

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/atopos31/llmio/providers"
)

// transportOverride is used by package tests; nil means http.DefaultTransport
// (which external tests may also replace).
var transportOverride http.RoundTripper

func currentTransport() http.RoundTripper {
	if transportOverride != nil {
		return transportOverride
	}
	return OfficialTransport()
}

// OfficialTransport uses the gateway's direct, no-environment-proxy pool.
// Tests may supply a process-isolated in-memory RoundTripper.
func OfficialTransport() http.RoundTripper {
	if _, ok := http.DefaultTransport.(*http.Transport); !ok {
		return http.DefaultTransport
	}
	return providers.ProtectedClient("").Transport
}

func noRedirect(*http.Request, []*http.Request) error {
	return http.ErrUseLastResponse
}

func postForm(ctx context.Context, endpoint string, form url.Values, timeout time.Duration) (int, []byte, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return 0, nil, transportError(err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return 0, nil, errors.New("siwc: failed to build request")
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")

	client := &http.Client{
		Transport:     currentTransport(),
		Timeout:       timeout,
		CheckRedirect: noRedirect,
	}
	resp, err := client.Do(req)
	if err != nil {
		return 0, nil, transportError(err)
	}
	defer resp.Body.Close()

	body, err := readLimited(resp.Body)
	if err != nil {
		if errors.Is(err, errResponseTooLarge) {
			return 0, nil, errors.New("siwc: response too large")
		}
		return 0, nil, errors.New("siwc: failed to read response")
	}
	return resp.StatusCode, body, nil
}

func getEndpoint(ctx context.Context, endpoint string, timeout time.Duration) (int, []byte, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return 0, nil, transportError(err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return 0, nil, errors.New("siwc: failed to build request")
	}
	req.Header.Set("Accept", "application/json")

	client := &http.Client{
		Transport:     currentTransport(),
		Timeout:       timeout,
		CheckRedirect: noRedirect,
	}
	resp, err := client.Do(req)
	if err != nil {
		return 0, nil, transportError(err)
	}
	defer resp.Body.Close()

	body, err := readLimited(resp.Body)
	if err != nil {
		if errors.Is(err, errResponseTooLarge) {
			return 0, nil, errors.New("siwc: response too large")
		}
		return 0, nil, errors.New("siwc: failed to read response")
	}
	return resp.StatusCode, body, nil
}

func transportError(err error) error {
	if errors.Is(err, context.DeadlineExceeded) {
		return fmt.Errorf("siwc: request timed out: %w", context.DeadlineExceeded)
	}
	if errors.Is(err, context.Canceled) {
		return fmt.Errorf("siwc: request canceled: %w", context.Canceled)
	}
	return errors.New("siwc: request failed")
}

var errResponseTooLarge = errors.New("response too large")

func readLimited(r io.Reader) ([]byte, error) {
	lr := io.LimitReader(r, maxResponseBytes+1)
	b, err := io.ReadAll(lr)
	if err != nil {
		return nil, err
	}
	if len(b) > maxResponseBytes {
		return nil, errResponseTooLarge
	}
	return b, nil
}

type tokenResponse struct {
	AccessToken  string          `json:"access_token"`
	RefreshToken string          `json:"refresh_token"`
	IDToken      string          `json:"id_token"`
	TokenType    string          `json:"token_type"`
	ExpiresIn    json.RawMessage `json:"expires_in"`
	Scope        json.RawMessage `json:"scope"`
	Error        string          `json:"error"`
}

type oauthEndpointError struct {
	endpoint string
	status   int
	code     string
}

func (e *oauthEndpointError) Error() string {
	msg := fmt.Sprintf("siwc: %s endpoint returned HTTP %d", e.endpoint, e.status)
	if e.code != "" {
		msg += " (" + e.code + ")"
	}
	return msg
}

func requestToken(ctx context.Context, form url.Values) (tokenResponse, error) {
	status, body, err := postForm(ctx, tokenEndpoint, form, tokenRequestTimeout)
	if err != nil {
		return tokenResponse{}, err
	}
	if status != http.StatusOK {
		return tokenResponse{}, &oauthEndpointError{
			endpoint: "token",
			status:   status,
			code:     oauthErrorCodeFromBody(body),
		}
	}
	var tr tokenResponse
	if err := json.Unmarshal(body, &tr); err != nil {
		return tokenResponse{}, errors.New("siwc: invalid token response")
	}
	if tr.Error != "" {
		return tokenResponse{}, &oauthEndpointError{
			endpoint: "token",
			status:   status,
			code:     sanitizeErrorCode(tr.Error),
		}
	}
	if tr.AccessToken == "" {
		return tokenResponse{}, errors.New("siwc: token response missing access_token")
	}
	if tr.TokenType != "" && !strings.EqualFold(tr.TokenType, "Bearer") {
		return tokenResponse{}, errors.New("siwc: token response has unsupported token_type")
	}
	// RFC 6749 §§5.1, 6: an unscoped refresh can omit an unchanged grant.
	// Initial grants must prove permission. Explicit null/empty is not omission.
	if form.Get("grant_type") != "refresh_token" || form.Has("scope") || tr.Scope != nil {
		var scope string
		if json.Unmarshal(tr.Scope, &scope) != nil || !scopeContains(scope, requiredPlanScope) {
			return tokenResponse{}, errors.New("siwc: token response missing required scope " + requiredPlanScope)
		}
	}
	return tr, nil
}

func parseExpiresIn(raw json.RawMessage) (int64, error) {
	s := strings.TrimSpace(string(raw))
	if s == "" || s == "null" {
		return 0, errors.New("siwc: token response missing expires_in")
	}
	if len(s) >= 2 && s[0] == '"' && s[len(s)-1] == '"' {
		var str string
		if err := json.Unmarshal(raw, &str); err != nil {
			return 0, errors.New("siwc: invalid token response expires_in")
		}
		s = strings.TrimSpace(str)
	}
	if s == "" {
		return 0, errors.New("siwc: invalid token response expires_in")
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return 0, errors.New("siwc: invalid token response expires_in")
		}
	}
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil || n <= 0 || n > maxExpiresInSeconds {
		return 0, errors.New("siwc: invalid token response expires_in")
	}
	return n, nil
}

func expiresAtFrom(seconds int64) time.Time {
	return time.Now().UTC().Add(time.Duration(seconds) * time.Second)
}

func scopeContains(scope, want string) bool {
	for _, f := range strings.Fields(scope) {
		if f == want {
			return true
		}
	}
	return false
}

func oauthErrorCodeFromBody(body []byte) string {
	var e struct {
		Error string `json:"error"`
	}
	if err := json.Unmarshal(body, &e); err != nil {
		return ""
	}
	return sanitizeErrorCode(e.Error)
}

func sanitizeErrorCode(code string) string {
	if code == "" || len(code) > 64 {
		return ""
	}
	for i := 0; i < len(code); i++ {
		c := code[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') ||
			(c >= '0' && c <= '9') || c == '_' || c == '-' || c == '.' {
			continue
		}
		return ""
	}
	return code
}

func needsReauthorizeCode(code string) bool {
	switch code {
	case "invalid_grant", "invalid_refresh_token", "token_expired",
		"refresh_token_expired", "refresh_token_invalidated", "refresh_token_reused":
		return true
	default:
		return false
	}
}

func maybeReauthorize(err error) error {
	var oe *oauthEndpointError
	if errors.As(err, &oe) && needsReauthorizeCode(oe.code) {
		return fmt.Errorf("%w: %v", ErrReauthorize, err)
	}
	return err
}

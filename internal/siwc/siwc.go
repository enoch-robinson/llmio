// Package siwc implements the OpenAI Sign in with ChatGPT open-source
// client OAuth flow (PKCE, ID token validation, refresh, and revocation).
//
// It uses only the Go standard library and fixed official OpenAI endpoints.
// Callers own credential storage, session lifecycle, and logging; this
// package never logs or includes tokens, authorization codes, verifiers,
// state, nonce, or hints in error messages.
package siwc

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	issuer                = "https://auth.openai.com"
	authorizationEndpoint = "https://auth.openai.com/api/accounts/authorize"
	tokenEndpoint         = "https://auth.openai.com/api/accounts/oauth/token"
	revocationEndpoint    = "https://auth.openai.com/api/accounts/oauth/revoke"
	jwksEndpoint          = "https://auth.openai.com/.well-known/jwks.json"

	dynamicAgentClientID = "dynamic_agent_client"
	agentNameHint        = "LLMIO"
	resource             = "https://api.openai.com/v1"
	requestedScope       = "openid profile email offline_access resource.invoke chatgpt.tokens.use.direct"
	requiredPlanScope    = "chatgpt.tokens.use.direct"
	callbackPath         = "/auth/callback"

	attemptTTL          = 10 * time.Minute
	clockSkew           = 5 * time.Second
	tokenRequestTimeout = 15 * time.Second
	jwksRequestTimeout  = 10 * time.Second
	jwksCacheTTL        = 5 * time.Minute
	maxResponseBytes    = 1 << 20
	maxTokenBytes       = 64 << 10
	maxExpiresInSeconds = 7 * 24 * 60 * 60
)

// ErrReauthorize is returned (possibly wrapped) when credentials cannot be
// refreshed and the user must repeat authorization using the saved issued
// client ID.
var ErrReauthorize = errors.New("siwc: reauthorization required")

// Credentials holds one ChatGPT account registration and its token set.
type Credentials struct {
	ClientID     string
	Subject      string
	Email        string
	AccessToken  string
	RefreshToken string
	IDToken      string
	ExpiresAt    time.Time
}

// Attempt is a single pending authorization transaction. It is consumed on
// the first callback that validates state, whether or not exchange succeeds.
type Attempt struct {
	hostID       string
	redirectURI  string
	state        string
	nonce        string
	codeVerifier string
	clientID     string
	previous     *Credentials
	authURL      string
	expiresAt    time.Time

	mu       sync.Mutex
	consumed bool
}

// URL returns the official authorization URL for this attempt.
//
// For reauthorization the URL can contain id_token_hint. Do not log or
// otherwise expose it.
func (a *Attempt) URL() string {
	if a == nil {
		return ""
	}
	return a.authURL
}

// String redacts attempt internals if an Attempt is formatted for logging.
func (a *Attempt) String() string {
	return "siwc.Attempt"
}

var urnUUIDPattern = regexp.MustCompile(`(?i)^urn:uuid:[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

// Begin starts a new authorization attempt. With previous == nil it starts a
// first-time dynamic registration with client_id=dynamic_agent_client and
// agent_name_hint=LLMIO. Otherwise it starts reauthorization using the saved
// issued client ID, omitting agent_name_hint and adding id_token_hint and
// login_hint when available.
func Begin(hostID, redirectURI string, previous *Credentials) (*Attempt, error) {
	if !urnUUIDPattern.MatchString(hostID) {
		return nil, errors.New("siwc: hostID must be a urn:uuid identifier")
	}
	redirect, err := validateRedirectURI(redirectURI)
	if err != nil {
		return nil, err
	}

	var prev *Credentials
	clientID := dynamicAgentClientID
	if previous != nil {
		if !validIssuedClientID(previous.ClientID) {
			return nil, errors.New("siwc: previous credentials must contain an issued client_id")
		}
		if len(previous.IDToken) > maxTokenBytes {
			return nil, errors.New("siwc: previous id_token is too large")
		}
		copied := *previous
		prev = &copied
		clientID = previous.ClientID
	}

	state, err := randomValue(32)
	if err != nil {
		return nil, err
	}
	nonce, err := randomValue(32)
	if err != nil {
		return nil, err
	}
	verifier, err := randomValue(64)
	if err != nil {
		return nil, err
	}
	digest := sha256.Sum256([]byte(verifier))
	challenge := base64.RawURLEncoding.EncodeToString(digest[:])

	q := url.Values{}
	q.Set("client_id", clientID)
	if prev == nil {
		q.Set("agent_name_hint", agentNameHint)
	} else {
		if prev.IDToken != "" {
			q.Set("id_token_hint", prev.IDToken)
		}
		if prev.Email != "" {
			q.Set("login_hint", prev.Email)
		}
	}
	q.Set("ext_agent_host_id", hostID)
	q.Set("response_type", "code")
	q.Set("redirect_uri", redirect)
	q.Set("scope", requestedScope)
	q.Set("resource", resource)
	q.Set("state", state)
	q.Set("nonce", nonce)
	q.Set("code_challenge_method", "S256")
	q.Set("code_challenge", challenge)

	u := url.URL{
		Scheme:   "https",
		Host:     "auth.openai.com",
		Path:     "/api/accounts/authorize",
		RawQuery: q.Encode(),
	}

	return &Attempt{
		hostID:       hostID,
		redirectURI:  redirect,
		state:        state,
		nonce:        nonce,
		codeVerifier: verifier,
		clientID:     clientID,
		previous:     prev,
		authURL:      u.String(),
		expiresAt:    time.Now().Add(attemptTTL),
	}, nil
}

// Exchange validates the callback query, exchanges the authorization code,
// validates the ID token and granted scopes, and returns new credentials.
//
// The granted scope is checked from the token response, never from the
// callback. For new registration the callback must contain the issued
// client_id (never dynamic_agent_client). For reauthorization the callback may
// omit client_id; if present it must match the pending registration.
func (a *Attempt) Exchange(ctx context.Context, query url.Values) (Credentials, error) {
	if a == nil {
		return Credentials{}, errors.New("siwc: nil authorization attempt")
	}
	if ctx == nil {
		ctx = context.Background()
	}

	// Consume the attempt only after state matches, so a stray callback cannot
	// burn a pending attempt, while concurrent valid callbacks are serialized.
	a.mu.Lock()
	if a.consumed {
		a.mu.Unlock()
		return Credentials{}, errors.New("siwc: authorization attempt already used")
	}
	if !a.expiresAt.IsZero() && time.Now().After(a.expiresAt) {
		a.consumed = true
		a.mu.Unlock()
		return Credentials{}, errors.New("siwc: authorization attempt expired")
	}
	state, err := singleValue(query, "state", true)
	if err != nil || subtle.ConstantTimeCompare([]byte(state), []byte(a.state)) != 1 {
		a.mu.Unlock()
		return Credentials{}, errors.New("siwc: invalid callback state")
	}
	a.consumed = true
	a.mu.Unlock()

	if vals, ok := query["iss"]; ok {
		if len(vals) != 1 || vals[0] != issuer {
			return Credentials{}, errors.New("siwc: invalid callback issuer")
		}
	}

	if vals, ok := query["error"]; ok {
		if len(vals) != 1 {
			return Credentials{}, errors.New("siwc: invalid authorization error response")
		}
		code := sanitizeErrorCode(vals[0])
		if code == "" {
			code = "authorization_failed"
		}
		return Credentials{}, fmt.Errorf("siwc: authorization failed: %s", code)
	}

	var clientID string
	if a.previous == nil {
		cid, err := singleValue(query, "client_id", true)
		if err != nil || !validIssuedClientID(cid) {
			return Credentials{}, errors.New("siwc: callback missing or invalid issued client_id")
		}
		clientID = cid
	} else {
		if vals, ok := query["client_id"]; ok {
			if len(vals) != 1 || vals[0] != a.previous.ClientID {
				return Credentials{}, errors.New("siwc: callback client_id does not match pending registration")
			}
		}
		clientID = a.previous.ClientID
	}

	code, err := singleValue(query, "code", true)
	if err != nil || len(code) > 8192 {
		return Credentials{}, errors.New("siwc: callback missing authorization code")
	}

	form := url.Values{}
	form.Set("grant_type", "authorization_code")
	form.Set("client_id", clientID)
	form.Set("code", code)
	form.Set("code_verifier", a.codeVerifier)
	form.Set("redirect_uri", a.redirectURI)
	form.Set("resource", resource)

	tr, err := requestToken(ctx, form)
	if err != nil {
		return Credentials{}, maybeReauthorize(err)
	}
	if tr.RefreshToken == "" {
		return Credentials{}, errors.New("siwc: token response missing refresh_token")
	}
	if tr.IDToken == "" {
		return Credentials{}, errors.New("siwc: token response missing id_token")
	}
	expiresIn, err := parseExpiresIn(tr.ExpiresIn)
	if err != nil {
		return Credentials{}, err
	}

	claims, err := verifyIDToken(ctx, tr.IDToken, clientID, a.nonce)
	if err != nil {
		return Credentials{}, err
	}
	if a.previous != nil && claims.Subject != a.previous.Subject {
		return Credentials{}, fmt.Errorf("%w: reauthorized identity does not match stored subject", ErrReauthorize)
	}

	email := claims.VerifiedEmail
	if a.previous != nil && email == "" {
		email = a.previous.Email
	}

	return Credentials{
		ClientID:     clientID,
		Subject:      claims.Subject,
		Email:        email,
		AccessToken:  tr.AccessToken,
		RefreshToken: tr.RefreshToken,
		IDToken:      tr.IDToken,
		ExpiresAt:    expiresAtFrom(expiresIn),
	}, nil
}

// Refresh exchanges the stored rotating refresh token for a replacement token
// set. It uses the saved issued client_id, omits scope, and sends the fixed
// resource. Unusable refresh-token errors wrap ErrReauthorize; network and 5xx
// errors do not, so callers can retain credentials and retry.
func Refresh(ctx context.Context, old Credentials) (Credentials, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if !validIssuedClientID(old.ClientID) {
		return Credentials{}, errors.New("siwc: credentials must contain an issued client_id")
	}
	if old.RefreshToken == "" {
		return Credentials{}, errors.New("siwc: credentials missing refresh_token")
	}
	if strings.TrimSpace(old.Subject) == "" {
		return Credentials{}, errors.New("siwc: credentials missing subject")
	}

	form := url.Values{}
	form.Set("grant_type", "refresh_token")
	form.Set("client_id", old.ClientID)
	form.Set("refresh_token", old.RefreshToken)
	form.Set("resource", resource)

	tr, err := requestToken(ctx, form)
	if err != nil {
		return Credentials{}, maybeReauthorize(err)
	}
	if tr.RefreshToken == "" {
		return Credentials{}, errors.New("siwc: token response missing replacement refresh_token")
	}
	expiresIn, err := parseExpiresIn(tr.ExpiresIn)
	if err != nil {
		return Credentials{}, err
	}

	subject := old.Subject
	email := old.Email
	idToken := old.IDToken
	if tr.IDToken != "" {
		claims, err := verifyIDToken(ctx, tr.IDToken, old.ClientID, "")
		if err != nil {
			return Credentials{}, err
		}
		if claims.Subject != old.Subject {
			return Credentials{}, fmt.Errorf("%w: refreshed identity does not match stored subject", ErrReauthorize)
		}
		subject = claims.Subject
		idToken = tr.IDToken
		if claims.VerifiedEmail != "" {
			email = claims.VerifiedEmail
		}
	}

	return Credentials{
		ClientID:     old.ClientID,
		Subject:      subject,
		Email:        email,
		AccessToken:  tr.AccessToken,
		RefreshToken: tr.RefreshToken,
		IDToken:      idToken,
		ExpiresAt:    expiresAtFrom(expiresIn),
	}, nil
}

// Revoke revokes the renewable session's refresh token using the official
// revocation endpoint. It does not clear local credentials.
func Revoke(ctx context.Context, old Credentials) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if !validIssuedClientID(old.ClientID) {
		return errors.New("siwc: credentials must contain an issued client_id")
	}
	if old.RefreshToken == "" {
		return errors.New("siwc: credentials missing refresh_token")
	}

	form := url.Values{}
	form.Set("token", old.RefreshToken)
	form.Set("token_type_hint", "refresh_token")
	form.Set("client_id", old.ClientID)

	status, body, err := postForm(ctx, revocationEndpoint, form, tokenRequestTimeout)
	if err != nil {
		return err
	}
	if status != http.StatusOK {
		return &oauthEndpointError{
			endpoint: "revocation",
			status:   status,
			code:     oauthErrorCodeFromBody(body),
		}
	}
	return nil
}

func validateRedirectURI(raw string) (string, error) {
	if raw == "" || len(raw) > 512 {
		return "", errors.New("siwc: invalid redirect_uri")
	}
	for i := 0; i < len(raw); i++ {
		if raw[i] <= 0x20 || raw[i] == 0x7f {
			return "", errors.New("siwc: invalid redirect_uri")
		}
	}
	u, err := url.Parse(raw)
	if err != nil {
		return "", errors.New("siwc: invalid redirect_uri")
	}
	if u.Scheme != "http" || u.Opaque != "" || u.User != nil {
		return "", errors.New("siwc: redirect_uri must be an http loopback callback on 127.0.0.1")
	}
	if u.Hostname() != "127.0.0.1" {
		return "", errors.New("siwc: redirect_uri must use host 127.0.0.1")
	}
	port := u.Port()
	if !validPort(port) || u.Host != "127.0.0.1:"+port {
		return "", errors.New("siwc: redirect_uri must include a valid port on 127.0.0.1")
	}
	if u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return "", errors.New("siwc: redirect_uri must not contain query or fragment")
	}
	if u.Path != callbackPath || u.EscapedPath() != callbackPath {
		return "", errors.New("siwc: redirect_uri path must be /auth/callback")
	}
	return u.String(), nil
}

func validPort(port string) bool {
	if port == "" || len(port) > 5 || port[0] == '0' {
		return false
	}
	for i := 0; i < len(port); i++ {
		if port[i] < '0' || port[i] > '9' {
			return false
		}
	}
	n, err := strconv.Atoi(port)
	return err == nil && n >= 1 && n <= 65535
}

func validIssuedClientID(id string) bool {
	if id == "" || id == dynamicAgentClientID || len(id) > 512 {
		return false
	}
	for i := 0; i < len(id); i++ {
		if id[i] < 0x21 || id[i] > 0x7e {
			return false
		}
	}
	return true
}

func randomValue(n int) (string, error) {
	buf := make([]byte, n)
	if _, err := io.ReadFull(rand.Reader, buf); err != nil {
		return "", errors.New("siwc: failed to generate random value")
	}
	return base64.RawURLEncoding.EncodeToString(buf), nil
}

func singleValue(q url.Values, key string, required bool) (string, error) {
	vals, ok := q[key]
	if !ok {
		if required {
			return "", errors.New("missing value")
		}
		return "", nil
	}
	if len(vals) != 1 {
		return "", errors.New("multiple values")
	}
	if required && vals[0] == "" {
		return "", errors.New("empty value")
	}
	return vals[0], nil
}

package siwc

import (
	"bytes"
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	testHostID      = "urn:uuid:11111111-2222-3333-4444-555555555555"
	testRedirectURI = "http://127.0.0.1:1455/auth/callback"
	testClientID    = "oaiapp_test_client"
	testSubject     = "subject-123"
)

var (
	testKeyOnce sync.Once
	testKey     *rsa.PrivateKey
	testKeyErr  error
)

func signingKeyForTest(t *testing.T) *rsa.PrivateKey {
	t.Helper()
	testKeyOnce.Do(func() {
		testKey, testKeyErr = rsa.GenerateKey(rand.Reader, 2048)
	})
	if testKeyErr != nil {
		t.Fatal(testKeyErr)
	}
	return testKey
}

type recordedRequest struct {
	Method string
	URL    string
	Header http.Header
	Body   string
	Form   url.Values
}

type mockTransport struct {
	t          *testing.T
	mu         sync.Mutex
	requests   []recordedRequest
	token      func(url.Values) (*http.Response, error)
	jwks       func() (*http.Response, error)
	revocation func(url.Values) (*http.Response, error)
}

func installMock(t *testing.T, m *mockTransport) {
	t.Helper()
	m.t = t
	resetJWKSCache()
	oldTransport := transportOverride
	transportOverride = roundTripFunc(func(req *http.Request) (*http.Response, error) {
		var body []byte
		if req.Body != nil {
			var err error
			body, err = io.ReadAll(req.Body)
			if err != nil {
				return nil, err
			}
			_ = req.Body.Close()
		}
		rec := recordedRequest{
			Method: req.Method,
			URL:    req.URL.String(),
			Header: req.Header.Clone(),
			Body:   string(body),
		}
		if req.Method == http.MethodPost {
			rec.Form, _ = url.ParseQuery(string(body))
		}
		m.mu.Lock()
		m.requests = append(m.requests, rec)
		m.mu.Unlock()

		switch req.URL.String() {
		case tokenEndpoint:
			if m.token != nil {
				return m.token(rec.Form)
			}
			return jsonResponse(t, http.StatusInternalServerError, map[string]any{"error": "unexpected_token_request"}), nil
		case jwksEndpoint:
			if m.jwks != nil {
				return m.jwks()
			}
			return jsonResponse(t, http.StatusInternalServerError, map[string]any{"error": "unexpected_jwks_request"}), nil
		case revocationEndpoint:
			if m.revocation != nil {
				return m.revocation(rec.Form)
			}
			return jsonResponse(t, http.StatusInternalServerError, map[string]any{"error": "unexpected_revocation_request"}), nil
		default:
			return nil, fmt.Errorf("unexpected URL %s", req.URL.String())
		}
	})
	t.Cleanup(func() {
		transportOverride = oldTransport
		resetJWKSCache()
	})
}

func (m *mockTransport) allRequests() []recordedRequest {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]recordedRequest, len(m.requests))
	copy(out, m.requests)
	return out
}

func (m *mockTransport) countURL(target string) int {
	n := 0
	for _, r := range m.allRequests() {
		if r.URL == target {
			n++
		}
	}
	return n
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

func rawResponse(status int, body string) *http.Response {
	return &http.Response{
		StatusCode: status,
		Header:     http.Header{"Content-Type": {"application/json"}},
		Body:       io.NopCloser(strings.NewReader(body)),
	}
}

func jsonResponse(t *testing.T, status int, v any) *http.Response {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return rawResponse(status, string(b))
}

func jwksResponse(t *testing.T, pub *rsa.PublicKey, kid string) *http.Response {
	t.Helper()
	key := map[string]any{
		"kty": "RSA",
		"kid": kid,
		"use": "sig",
		"alg": "RS256",
		"n":   base64.RawURLEncoding.EncodeToString(pub.N.Bytes()),
		"e":   base64.RawURLEncoding.EncodeToString(big.NewInt(int64(pub.E)).Bytes()),
	}
	return jsonResponse(t, http.StatusOK, map[string]any{"keys": []any{key}})
}

func jwksResponseWithKey(t *testing.T, key map[string]any) *http.Response {
	t.Helper()
	return jsonResponse(t, http.StatusOK, map[string]any{"keys": []any{key}})
}

func makeJWK(pub *rsa.PublicKey, kid string) map[string]any {
	return map[string]any{
		"kty": "RSA",
		"kid": kid,
		"use": "sig",
		"alg": "RS256",
		"n":   base64.RawURLEncoding.EncodeToString(pub.N.Bytes()),
		"e":   base64.RawURLEncoding.EncodeToString(big.NewInt(int64(pub.E)).Bytes()),
	}
}

func baseClaims(clientID, nonce, sub string) map[string]any {
	now := time.Now().Unix()
	return map[string]any{
		"iss":            issuer,
		"aud":            clientID,
		"sub":            sub,
		"nonce":          nonce,
		"email":          "user@example.com",
		"email_verified": true,
		"iat":            now,
		"exp":            now + 3600,
	}
}

func defaultHeader(kid string) map[string]any {
	return map[string]any{"alg": "RS256", "kid": kid, "typ": "JWT"}
}

func signJWT(t *testing.T, key *rsa.PrivateKey, header, claims map[string]any) string {
	t.Helper()
	hb, err := json.Marshal(header)
	if err != nil {
		t.Fatal(err)
	}
	pb, err := json.Marshal(claims)
	if err != nil {
		t.Fatal(err)
	}
	signingInput := base64.RawURLEncoding.EncodeToString(hb) + "." + base64.RawURLEncoding.EncodeToString(pb)
	digest := sha256.Sum256([]byte(signingInput))
	sig, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, digest[:])
	if err != nil {
		t.Fatal(err)
	}
	return signingInput + "." + base64.RawURLEncoding.EncodeToString(sig)
}

func makeIDToken(t *testing.T, key *rsa.PrivateKey, kid string, claims map[string]any) string {
	t.Helper()
	return signJWT(t, key, defaultHeader(kid), claims)
}

func tokenResponseBody(access, refresh, id string, expiresIn any, scope string) map[string]any {
	return map[string]any{
		"access_token":  access,
		"refresh_token": refresh,
		"id_token":      id,
		"token_type":    "Bearer",
		"expires_in":    expiresIn,
		"scope":         scope,
	}
}

func authQuery(t *testing.T, attempt *Attempt) url.Values {
	t.Helper()
	u, err := url.Parse(attempt.URL())
	if err != nil {
		t.Fatal(err)
	}
	if u.Scheme != "https" || u.Host != "auth.openai.com" || u.Path != "/api/accounts/authorize" {
		t.Fatalf("unexpected authorization URL: %s", attempt.URL())
	}
	return u.Query()
}

func TestBeginNewRegistration(t *testing.T) {
	a1, err := Begin(testHostID, testRedirectURI, nil)
	if err != nil {
		t.Fatal(err)
	}
	q := authQuery(t, a1)
	if q.Get("client_id") != dynamicAgentClientID {
		t.Errorf("client_id = %q", q.Get("client_id"))
	}
	if q.Get("agent_name_hint") != agentNameHint {
		t.Errorf("agent_name_hint = %q", q.Get("agent_name_hint"))
	}
	if q.Get("ext_agent_host_id") != testHostID {
		t.Errorf("ext_agent_host_id = %q", q.Get("ext_agent_host_id"))
	}
	if q.Get("response_type") != "code" {
		t.Errorf("response_type = %q", q.Get("response_type"))
	}
	if q.Get("redirect_uri") != testRedirectURI {
		t.Errorf("redirect_uri = %q", q.Get("redirect_uri"))
	}
	if q.Get("scope") != requestedScope {
		t.Errorf("scope = %q", q.Get("scope"))
	}
	if q.Get("resource") != resource {
		t.Errorf("resource = %q", q.Get("resource"))
	}
	if q.Get("code_challenge_method") != "S256" {
		t.Errorf("code_challenge_method = %q", q.Get("code_challenge_method"))
	}
	if q.Get("state") == "" || q.Get("nonce") == "" || q.Get("code_challenge") == "" {
		t.Fatal("missing state, nonce, or challenge")
	}
	if q.Get("state") != a1.state || q.Get("nonce") != a1.nonce {
		t.Fatal("URL state/nonce do not match attempt")
	}
	if _, ok := q["id_token_hint"]; ok {
		t.Error("new registration must not include id_token_hint")
	}
	if _, ok := q["login_hint"]; ok {
		t.Error("new registration must not include login_hint")
	}
	digest := sha256.Sum256([]byte(a1.codeVerifier))
	if q.Get("code_challenge") != base64.RawURLEncoding.EncodeToString(digest[:]) {
		t.Error("code_challenge does not match verifier")
	}

	a2, err := Begin(testHostID, testRedirectURI, nil)
	if err != nil {
		t.Fatal(err)
	}
	q2 := authQuery(t, a2)
	if q2.Get("state") == q.Get("state") || q2.Get("nonce") == q.Get("nonce") || q2.Get("code_challenge") == q.Get("code_challenge") {
		t.Error("attempts must use fresh state, nonce, and PKCE values")
	}
}

func TestBeginReauthorization(t *testing.T) {
	prev := &Credentials{
		ClientID:     testClientID,
		Subject:      testSubject,
		Email:        "user@example.com",
		IDToken:      "retained.id.token",
		RefreshToken: "old-refresh",
	}
	a, err := Begin(testHostID, testRedirectURI, prev)
	if err != nil {
		t.Fatal(err)
	}
	q := authQuery(t, a)
	if q.Get("client_id") != testClientID {
		t.Errorf("client_id = %q", q.Get("client_id"))
	}
	if _, ok := q["agent_name_hint"]; ok {
		t.Error("reauthorization must omit agent_name_hint")
	}
	if q.Get("id_token_hint") != prev.IDToken {
		t.Errorf("id_token_hint = %q", q.Get("id_token_hint"))
	}
	if q.Get("login_hint") != prev.Email {
		t.Errorf("login_hint = %q", q.Get("login_hint"))
	}
	if q.Get("ext_agent_host_id") != testHostID {
		t.Errorf("ext_agent_host_id = %q", q.Get("ext_agent_host_id"))
	}
	if q.Get("resource") != resource || q.Get("scope") != requestedScope {
		t.Error("missing resource or requested scope")
	}

	prevNoHints := &Credentials{ClientID: testClientID, Subject: testSubject}
	aNoHints, err := Begin(testHostID, testRedirectURI, prevNoHints)
	if err != nil {
		t.Fatal(err)
	}
	qNoHints := authQuery(t, aNoHints)
	if _, ok := qNoHints["id_token_hint"]; ok {
		t.Error("empty id_token_hint must be omitted")
	}
	if _, ok := qNoHints["login_hint"]; ok {
		t.Error("empty login_hint must be omitted")
	}
	if _, ok := qNoHints["agent_name_hint"]; ok {
		t.Error("reauthorization must omit agent_name_hint")
	}
}

func TestBeginValidation(t *testing.T) {
	validPrev := &Credentials{ClientID: testClientID, Subject: testSubject}
	cases := []struct {
		name     string
		hostID   string
		redirect string
		prev     *Credentials
	}{
		{"empty host", "", testRedirectURI, nil},
		{"host not urn uuid", "host-123", testRedirectURI, nil},
		{"host invalid uuid", "urn:uuid:not-a-uuid", testRedirectURI, nil},
		{"localhost redirect", testHostID, "http://localhost:1455/auth/callback", nil},
		{"https redirect", testHostID, "https://127.0.0.1:1455/auth/callback", nil},
		{"wrong path", testHostID, "http://127.0.0.1:1455/callback", nil},
		{"missing port", testHostID, "http://127.0.0.1/auth/callback", nil},
		{"bad port", testHostID, "http://127.0.0.1:0/auth/callback", nil},
		{"query in redirect", testHostID, "http://127.0.0.1:1455/auth/callback?x=1", nil},
		{"fragment in redirect", testHostID, "http://127.0.0.1:1455/auth/callback#x", nil},
		{"dynamic previous client", testHostID, testRedirectURI, &Credentials{ClientID: dynamicAgentClientID, Subject: testSubject}},
		{"empty previous client", testHostID, testRedirectURI, &Credentials{Subject: testSubject}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := Begin(tc.hostID, tc.redirect, tc.prev); err == nil {
				t.Fatal("expected error")
			}
		})
	}
	if _, err := Begin(testHostID, testRedirectURI, validPrev); err != nil {
		t.Fatalf("valid previous rejected: %v", err)
	}
}

func TestExchangeSuccessNewRegistration(t *testing.T) {
	key := signingKeyForTest(t)
	a, err := Begin(testHostID, testRedirectURI, nil)
	if err != nil {
		t.Fatal(err)
	}
	issuedID := "oaiapp_issued_123"
	idToken := makeIDToken(t, key, "kid-1", baseClaims(issuedID, a.nonce, testSubject))

	m := &mockTransport{}
	m.jwks = func() (*http.Response, error) {
		return jwksResponse(t, &key.PublicKey, "kid-1"), nil
	}
	m.token = func(form url.Values) (*http.Response, error) {
		if form.Get("grant_type") != "authorization_code" {
			t.Errorf("grant_type = %q", form.Get("grant_type"))
		}
		if form.Get("client_id") != issuedID {
			t.Errorf("client_id = %q", form.Get("client_id"))
		}
		if form.Get("code") != "code-123" {
			t.Errorf("code = %q", form.Get("code"))
		}
		if form.Get("code_verifier") != a.codeVerifier {
			t.Error("code_verifier mismatch")
		}
		if form.Get("redirect_uri") != testRedirectURI {
			t.Errorf("redirect_uri = %q", form.Get("redirect_uri"))
		}
		if form.Get("resource") != resource {
			t.Errorf("resource = %q", form.Get("resource"))
		}
		if form.Get("client_secret") != "" {
			t.Error("public client must not send client_secret")
		}
		return jsonResponse(t, http.StatusOK, tokenResponseBody("access-1", "refresh-1", idToken, 3600, requestedScope)), nil
	}
	installMock(t, m)

	before := time.Now()
	creds, err := a.Exchange(context.Background(), url.Values{
		"code":      {"code-123"},
		"state":     {a.state},
		"client_id": {issuedID},
		"scope":     {"openid"}, // callback scope must not control permission check
	})
	if err != nil {
		t.Fatal(err)
	}
	if creds.ClientID != issuedID || creds.Subject != testSubject || creds.Email != "user@example.com" {
		t.Errorf("unexpected identity: %+v", creds)
	}
	if creds.AccessToken != "access-1" || creds.RefreshToken != "refresh-1" || creds.IDToken != idToken {
		t.Error("unexpected tokens")
	}
	if creds.ExpiresAt.Before(before.Add(3590*time.Second)) || creds.ExpiresAt.After(time.Now().Add(3610*time.Second)) {
		t.Errorf("unexpected ExpiresAt: %v", creds.ExpiresAt)
	}

	reqs := m.allRequests()
	if len(reqs) != 2 {
		t.Fatalf("expected token + JWKS requests, got %d", len(reqs))
	}
	if reqs[0].Method != http.MethodPost || reqs[0].URL != tokenEndpoint {
		t.Errorf("unexpected token request: %+v", reqs[0])
	}
	if reqs[0].Header.Get("Content-Type") != "application/x-www-form-urlencoded" {
		t.Errorf("content type = %q", reqs[0].Header.Get("Content-Type"))
	}
	if reqs[0].Header.Get("Authorization") != "" {
		t.Error("unexpected Authorization header")
	}
	if reqs[1].Method != http.MethodGet || reqs[1].URL != jwksEndpoint {
		t.Errorf("unexpected JWKS request: %+v", reqs[1])
	}
}

func TestExchangeReauthorizationSuccess(t *testing.T) {
	key := signingKeyForTest(t)
	prev := &Credentials{
		ClientID:     testClientID,
		Subject:      testSubject,
		Email:        "old@example.com",
		IDToken:      "old-id-token",
		RefreshToken: "old-refresh",
	}

	for _, tc := range []struct {
		name        string
		callbackCID string
		includeCID  bool
	}{
		{"callback omits client_id", "", false},
		{"callback matching client_id", testClientID, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, err := Begin(testHostID, testRedirectURI, prev)
			if err != nil {
				t.Fatal(err)
			}
			claims := baseClaims(testClientID, a.nonce, testSubject)
			claims["email"] = "new@example.com"
			idToken := makeIDToken(t, key, "kid-1", claims)
			m := &mockTransport{}
			m.jwks = func() (*http.Response, error) { return jwksResponse(t, &key.PublicKey, "kid-1"), nil }
			m.token = func(form url.Values) (*http.Response, error) {
				if form.Get("client_id") != testClientID {
					t.Errorf("client_id = %q", form.Get("client_id"))
				}
				return jsonResponse(t, http.StatusOK, tokenResponseBody("access-2", "refresh-2", idToken, 3600, requestedScope)), nil
			}
			installMock(t, m)
			q := url.Values{"code": {"code-2"}, "state": {a.state}}
			if tc.includeCID {
				q.Set("client_id", tc.callbackCID)
			}
			creds, err := a.Exchange(context.Background(), q)
			if err != nil {
				t.Fatal(err)
			}
			if creds.ClientID != testClientID || creds.Subject != testSubject || creds.Email != "new@example.com" {
				t.Errorf("unexpected credentials: %+v", creds)
			}
		})
	}
}

func TestExchangeCallbackValidation(t *testing.T) {
	newAttempt := func(t *testing.T) *Attempt {
		a, err := Begin(testHostID, testRedirectURI, nil)
		if err != nil {
			t.Fatal(err)
		}
		return a
	}
	cases := []struct {
		name    string
		query   func(*Attempt) url.Values
		prev    *Credentials
		expired bool
	}{
		{"missing state", func(a *Attempt) url.Values { return url.Values{"code": {"c"}, "client_id": {testClientID}} }, nil, false},
		{"wrong state", func(a *Attempt) url.Values {
			return url.Values{"state": {"wrong"}, "code": {"c"}, "client_id": {testClientID}}
		}, nil, false},
		{"duplicate state", func(a *Attempt) url.Values {
			return url.Values{"state": {a.state, a.state}, "code": {"c"}, "client_id": {testClientID}}
		}, nil, false},
		{"access denied", func(a *Attempt) url.Values {
			return url.Values{"state": {a.state}, "error": {"access_denied"}, "error_description": {"secret-description"}}
		}, nil, false},
		{"wrong issuer", func(a *Attempt) url.Values {
			return url.Values{"state": {a.state}, "code": {"c"}, "client_id": {testClientID}, "iss": {"https://evil.example"}}
		}, nil, false},
		{"missing code", func(a *Attempt) url.Values { return url.Values{"state": {a.state}, "client_id": {testClientID}} }, nil, false},
		{"missing client id", func(a *Attempt) url.Values { return url.Values{"state": {a.state}, "code": {"c"}} }, nil, false},
		{"dynamic callback client id", func(a *Attempt) url.Values {
			return url.Values{"state": {a.state}, "code": {"c"}, "client_id": {dynamicAgentClientID}}
		}, nil, false},
		{"reauth different client id", func(a *Attempt) url.Values {
			return url.Values{"state": {a.state}, "code": {"c"}, "client_id": {"oaiapp_other"}}
		}, &Credentials{ClientID: testClientID, Subject: testSubject}, false},
		{"expired attempt", func(a *Attempt) url.Values {
			return url.Values{"state": {a.state}, "code": {"c"}, "client_id": {testClientID}}
		}, nil, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			a := newAttempt(t)
			if tc.prev != nil {
				var err error
				a, err = Begin(testHostID, testRedirectURI, tc.prev)
				if err != nil {
					t.Fatal(err)
				}
			}
			if tc.expired {
				a.expiresAt = time.Now().Add(-time.Second)
			}
			m := &mockTransport{}
			m.jwks = func() (*http.Response, error) {
				t.Error("JWKS must not be requested")
				return nil, errors.New("unexpected")
			}
			m.token = func(url.Values) (*http.Response, error) {
				t.Error("token endpoint must not be requested")
				return nil, errors.New("unexpected")
			}
			installMock(t, m)
			_, err := a.Exchange(context.Background(), tc.query(a))
			if err == nil {
				t.Fatal("expected error")
			}
			if strings.Contains(err.Error(), "secret-description") {
				t.Errorf("error leaked description: %v", err)
			}
			if m.countURL(tokenEndpoint) != 0 {
				t.Error("token endpoint was called")
			}
			if tc.name == "access denied" {
				if !strings.Contains(err.Error(), "access_denied") {
					t.Errorf("error should include safe error code: %v", err)
				}
				// A valid-state error callback consumes the attempt.
				_, err2 := a.Exchange(context.Background(), url.Values{"state": {a.state}, "code": {"c"}, "client_id": {testClientID}})
				if err2 == nil {
					t.Fatal("expected consumed attempt error")
				}
			}
		})
	}
}

func TestExchangeAttemptSingleUse(t *testing.T) {
	key := signingKeyForTest(t)
	a, err := Begin(testHostID, testRedirectURI, nil)
	if err != nil {
		t.Fatal(err)
	}
	idToken := makeIDToken(t, key, "kid-1", baseClaims(testClientID, a.nonce, testSubject))
	m := &mockTransport{}
	m.jwks = func() (*http.Response, error) { return jwksResponse(t, &key.PublicKey, "kid-1"), nil }
	m.token = func(url.Values) (*http.Response, error) {
		return jsonResponse(t, http.StatusOK, tokenResponseBody("access", "refresh", idToken, 3600, requestedScope)), nil
	}
	installMock(t, m)
	q := url.Values{"state": {a.state}, "code": {"c"}, "client_id": {testClientID}}
	if _, err := a.Exchange(context.Background(), q); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Exchange(context.Background(), q); err == nil {
		t.Fatal("second Exchange must fail")
	}
	if m.countURL(tokenEndpoint) != 1 {
		t.Errorf("token endpoint calls = %d", m.countURL(tokenEndpoint))
	}
}

func TestIDTokenValidation(t *testing.T) {
	key := signingKeyForTest(t)
	otherKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().Unix()
	type testCase struct {
		name   string
		claims func(a *Attempt) map[string]any
		header func() map[string]any
		key    *rsa.PrivateKey
		kid    string
	}
	cases := []testCase{
		{
			name:   "wrong signature",
			claims: func(a *Attempt) map[string]any { return baseClaims(testClientID, a.nonce, testSubject) },
			key:    otherKey,
			kid:    "kid-1",
		},
		{
			name:   "unsupported alg",
			claims: func(a *Attempt) map[string]any { return baseClaims(testClientID, a.nonce, testSubject) },
			header: func() map[string]any { return map[string]any{"alg": "HS256", "kid": "kid-1"} },
			kid:    "kid-1",
		},
		{
			name:   "missing kid",
			claims: func(a *Attempt) map[string]any { return baseClaims(testClientID, a.nonce, testSubject) },
			header: func() map[string]any { return map[string]any{"alg": "RS256"} },
			kid:    "kid-1",
		},
		{
			name:   "unknown kid",
			claims: func(a *Attempt) map[string]any { return baseClaims(testClientID, a.nonce, testSubject) },
			kid:    "other-kid",
		},
		{
			name: "wrong issuer",
			claims: func(a *Attempt) map[string]any {
				c := baseClaims(testClientID, a.nonce, testSubject)
				c["iss"] = "https://evil.example"
				return c
			},
			kid: "kid-1",
		},
		{
			name: "wrong audience",
			claims: func(a *Attempt) map[string]any {
				c := baseClaims("oaiapp_other", a.nonce, testSubject)
				return c
			},
			kid: "kid-1",
		},
		{
			name: "multiple audience without azp",
			claims: func(a *Attempt) map[string]any {
				c := baseClaims(testClientID, a.nonce, testSubject)
				c["aud"] = []string{testClientID, "oaiapp_other"}
				return c
			},
			kid: "kid-1",
		},
		{
			name: "wrong azp",
			claims: func(a *Attempt) map[string]any {
				c := baseClaims(testClientID, a.nonce, testSubject)
				c["aud"] = []string{testClientID, "oaiapp_other"}
				c["azp"] = "oaiapp_other"
				return c
			},
			kid: "kid-1",
		},
		{
			name: "expired",
			claims: func(a *Attempt) map[string]any {
				c := baseClaims(testClientID, a.nonce, testSubject)
				c["iat"] = now - 7200
				c["exp"] = now - 3600
				return c
			},
			kid: "kid-1",
		},
		{
			name: "future iat",
			claims: func(a *Attempt) map[string]any {
				c := baseClaims(testClientID, a.nonce, testSubject)
				c["iat"] = now + 3600
				c["exp"] = now + 7200
				return c
			},
			kid: "kid-1",
		},
		{
			name: "future nbf",
			claims: func(a *Attempt) map[string]any {
				c := baseClaims(testClientID, a.nonce, testSubject)
				c["nbf"] = now + 3600
				return c
			},
			kid: "kid-1",
		},
		{
			name: "exp not after iat",
			claims: func(a *Attempt) map[string]any {
				c := baseClaims(testClientID, a.nonce, testSubject)
				c["iat"] = now
				c["exp"] = now
				return c
			},
			kid: "kid-1",
		},
		{
			name: "missing exp",
			claims: func(a *Attempt) map[string]any {
				c := baseClaims(testClientID, a.nonce, testSubject)
				delete(c, "exp")
				return c
			},
			kid: "kid-1",
		},
		{
			name: "missing iat",
			claims: func(a *Attempt) map[string]any {
				c := baseClaims(testClientID, a.nonce, testSubject)
				delete(c, "iat")
				return c
			},
			kid: "kid-1",
		},
		{
			name: "wrong nonce",
			claims: func(a *Attempt) map[string]any {
				c := baseClaims(testClientID, "wrong-nonce", testSubject)
				return c
			},
			kid: "kid-1",
		},
		{
			name: "missing nonce",
			claims: func(a *Attempt) map[string]any {
				c := baseClaims(testClientID, a.nonce, testSubject)
				delete(c, "nonce")
				return c
			},
			kid: "kid-1",
		},
		{
			name: "missing sub",
			claims: func(a *Attempt) map[string]any {
				c := baseClaims(testClientID, a.nonce, testSubject)
				delete(c, "sub")
				return c
			},
			kid: "kid-1",
		},
		{
			name: "empty sid",
			claims: func(a *Attempt) map[string]any {
				c := baseClaims(testClientID, a.nonce, testSubject)
				c["sid"] = ""
				return c
			},
			kid: "kid-1",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			a, err := Begin(testHostID, testRedirectURI, nil)
			if err != nil {
				t.Fatal(err)
			}
			claims := tc.claims(a)
			header := defaultHeader(tc.kid)
			if tc.header != nil {
				header = tc.header()
			}
			signKey := key
			if tc.key != nil {
				signKey = tc.key
			}
			idToken := signJWT(t, signKey, header, claims)
			m := &mockTransport{}
			m.jwks = func() (*http.Response, error) {
				return jwksResponse(t, &key.PublicKey, "kid-1"), nil
			}
			m.token = func(url.Values) (*http.Response, error) {
				return jsonResponse(t, http.StatusOK, tokenResponseBody("access", "refresh", idToken, 3600, requestedScope)), nil
			}
			installMock(t, m)
			_, err = a.Exchange(context.Background(), url.Values{"state": {a.state}, "code": {"c"}, "client_id": {testClientID}})
			if err == nil {
				t.Fatal("expected ID token validation error")
			}
		})
	}
}

func TestIDTokenValidAudienceArrayAndUnverifiedEmail(t *testing.T) {
	key := signingKeyForTest(t)
	a, err := Begin(testHostID, testRedirectURI, nil)
	if err != nil {
		t.Fatal(err)
	}
	claims := baseClaims(testClientID, a.nonce, testSubject)
	claims["aud"] = []string{testClientID, "oaiapp_other"}
	claims["azp"] = testClientID
	claims["email"] = "unverified@example.com"
	claims["email_verified"] = false
	claims["sid"] = "sid-1"
	claims["nbf"] = time.Now().Unix() - 10
	idToken := makeIDToken(t, key, "kid-1", claims)
	m := &mockTransport{}
	m.jwks = func() (*http.Response, error) { return jwksResponse(t, &key.PublicKey, "kid-1"), nil }
	m.token = func(url.Values) (*http.Response, error) {
		return jsonResponse(t, http.StatusOK, tokenResponseBody("access", "refresh", idToken, 3600, requestedScope)), nil
	}
	installMock(t, m)
	creds, err := a.Exchange(context.Background(), url.Values{"state": {a.state}, "code": {"c"}, "client_id": {testClientID}})
	if err != nil {
		t.Fatal(err)
	}
	if creds.Email != "" {
		t.Errorf("unverified email must not be stored, got %q", creds.Email)
	}
}

func TestExchangePermissionScope(t *testing.T) {
	key := signingKeyForTest(t)
	cases := []struct {
		name    string
		scope   string
		wantErr bool
	}{
		{"missing permission", "openid profile email offline_access resource.invoke", true},
		{"prefix only", "chatgpt.tokens.use.direct_extra", true},
		{"empty scope", "", true},
		{"omitted scope", "", true},
		{"all requested scopes", requestedScope, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			a, err := Begin(testHostID, testRedirectURI, nil)
			if err != nil {
				t.Fatal(err)
			}
			idToken := makeIDToken(t, key, "kid-1", baseClaims(testClientID, a.nonce, testSubject))
			m := &mockTransport{}
			m.jwks = func() (*http.Response, error) { return jwksResponse(t, &key.PublicKey, "kid-1"), nil }
			m.token = func(url.Values) (*http.Response, error) {
				body := tokenResponseBody("access", "refresh", idToken, 3600, tc.scope)
				if tc.name == "omitted scope" {
					delete(body, "scope")
				}
				return jsonResponse(t, http.StatusOK, body), nil
			}
			installMock(t, m)
			_, err = a.Exchange(context.Background(), url.Values{
				"state":     {a.state},
				"code":      {"c"},
				"client_id": {testClientID},
				"scope":     {requestedScope}, // callback scope is ignored
			})
			if tc.wantErr && err == nil {
				t.Fatal("expected error")
			}
			if !tc.wantErr && err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestExchangeReauthorizationSubjectMismatch(t *testing.T) {
	key := signingKeyForTest(t)
	prev := &Credentials{ClientID: testClientID, Subject: testSubject, Email: "old@example.com"}
	a, err := Begin(testHostID, testRedirectURI, prev)
	if err != nil {
		t.Fatal(err)
	}
	idToken := makeIDToken(t, key, "kid-1", baseClaims(testClientID, a.nonce, "different-subject"))
	m := &mockTransport{}
	m.jwks = func() (*http.Response, error) { return jwksResponse(t, &key.PublicKey, "kid-1"), nil }
	m.token = func(url.Values) (*http.Response, error) {
		return jsonResponse(t, http.StatusOK, tokenResponseBody("access", "refresh", idToken, 3600, requestedScope)), nil
	}
	installMock(t, m)
	_, err = a.Exchange(context.Background(), url.Values{"state": {a.state}, "code": {"c"}})
	if err == nil {
		t.Fatal("expected identity mismatch")
	}
	if !errors.Is(err, ErrReauthorize) {
		t.Errorf("expected ErrReauthorize, got %v", err)
	}
}

func TestJWKSValidation(t *testing.T) {
	key := signingKeyForTest(t)
	smallKey, err := rsa.GenerateKey(rand.Reader, 1024)
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name string
		key  map[string]any
	}{
		{"kty not RSA", func() map[string]any {
			k := makeJWK(&key.PublicKey, "kid-1")
			k["kty"] = "EC"
			return k
		}()},
		{"use not sig", func() map[string]any {
			k := makeJWK(&key.PublicKey, "kid-1")
			k["use"] = "enc"
			return k
		}()},
		{"alg not RS256", func() map[string]any {
			k := makeJWK(&key.PublicKey, "kid-1")
			k["alg"] = "RS512"
			return k
		}()},
		{"key_ops without verify", func() map[string]any {
			k := makeJWK(&key.PublicKey, "kid-1")
			k["key_ops"] = []string{"encrypt"}
			return k
		}()},
		{"small modulus", makeJWK(&smallKey.PublicKey, "kid-1")},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			a, err := Begin(testHostID, testRedirectURI, nil)
			if err != nil {
				t.Fatal(err)
			}
			idToken := makeIDToken(t, key, "kid-1", baseClaims(testClientID, a.nonce, testSubject))
			m := &mockTransport{}
			m.jwks = func() (*http.Response, error) { return jwksResponseWithKey(t, tc.key), nil }
			m.token = func(url.Values) (*http.Response, error) {
				return jsonResponse(t, http.StatusOK, tokenResponseBody("access", "refresh", idToken, 3600, requestedScope)), nil
			}
			installMock(t, m)
			_, err = a.Exchange(context.Background(), url.Values{"state": {a.state}, "code": {"c"}, "client_id": {testClientID}})
			if err == nil {
				t.Fatal("expected JWKS validation error")
			}
		})
	}
}

func TestJWKSAmbiguousKid(t *testing.T) {
	key := signingKeyForTest(t)
	a, err := Begin(testHostID, testRedirectURI, nil)
	if err != nil {
		t.Fatal(err)
	}
	idToken := makeIDToken(t, key, "kid-1", baseClaims(testClientID, a.nonce, testSubject))
	m := &mockTransport{}
	m.jwks = func() (*http.Response, error) {
		k := makeJWK(&key.PublicKey, "kid-1")
		return jsonResponse(t, http.StatusOK, map[string]any{"keys": []any{k, k}}), nil
	}
	m.token = func(url.Values) (*http.Response, error) {
		return jsonResponse(t, http.StatusOK, tokenResponseBody("access", "refresh", idToken, 3600, requestedScope)), nil
	}
	installMock(t, m)
	if _, err := a.Exchange(context.Background(), url.Values{"state": {a.state}, "code": {"c"}, "client_id": {testClientID}}); err == nil {
		t.Fatal("expected ambiguous key error")
	}
}

func TestJWKSCacheRefreshesForNewKid(t *testing.T) {
	key := signingKeyForTest(t)
	m := &mockTransport{}
	jwksCalls := 0
	m.jwks = func() (*http.Response, error) {
		jwksCalls++
		if jwksCalls == 1 {
			return jwksResponse(t, &key.PublicKey, "kid-1"), nil
		}
		return jwksResponse(t, &key.PublicKey, "kid-2"), nil
	}
	old := Credentials{
		ClientID:     testClientID,
		Subject:      testSubject,
		Email:        "user@example.com",
		RefreshToken: "refresh-old",
	}
	firstIDToken := makeIDToken(t, key, "kid-1", baseClaims(testClientID, "", testSubject))
	secondIDToken := makeIDToken(t, key, "kid-2", baseClaims(testClientID, "", testSubject))
	call := 0
	m.token = func(url.Values) (*http.Response, error) {
		call++
		id := firstIDToken
		if call == 2 {
			id = secondIDToken
		}
		return jsonResponse(t, http.StatusOK, tokenResponseBody("access", "refresh-new", id, 3600, requestedScope)), nil
	}
	installMock(t, m)
	if _, err := Refresh(context.Background(), old); err != nil {
		t.Fatal(err)
	}
	old.RefreshToken = "refresh-new"
	if _, err := Refresh(context.Background(), old); err != nil {
		t.Fatal(err)
	}
	if jwksCalls != 2 {
		t.Errorf("JWKS fetches = %d, want 2", jwksCalls)
	}
}

func TestRefreshScopeInheritance(t *testing.T) {
	old := Credentials{ClientID: testClientID, Subject: testSubject, RefreshToken: "old"}
	for _, tc := range []struct {
		name  string
		scope any
		ok    bool
	}{
		{"omitted", nil, true}, {"explicit", requiredPlanScope, true}, {"reduced", "openid", false},
		{"empty", "", false}, {"malformed", 123, false}, {"null", json.RawMessage("null"), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := &mockTransport{}
			m.token = func(form url.Values) (*http.Response, error) {
				body := tokenResponseBody("new-access", "rotated", "", 3600, requestedScope)
				if tc.scope == nil {
					delete(body, "scope")
				} else {
					body["scope"] = tc.scope
				}
				return jsonResponse(t, http.StatusOK, body), nil
			}
			installMock(t, m)
			got, err := Refresh(t.Context(), old)
			if (err == nil) != tc.ok || tc.ok && (got.RefreshToken != "rotated" || got.AccessToken != "new-access" || got.Subject != old.Subject) {
				t.Fatalf("unexpected refresh result: %v", err)
			}
		})
	}
}

func TestRefreshSuccessAndRotation(t *testing.T) {
	key := signingKeyForTest(t)
	old := Credentials{
		ClientID:     testClientID,
		Subject:      testSubject,
		Email:        "user@example.com",
		AccessToken:  "access-old",
		RefreshToken: "refresh-old",
		IDToken:      "id-old",
		ExpiresAt:    time.Now().Add(-time.Hour),
	}
	newClaims := baseClaims(testClientID, "", testSubject)
	newClaims["email"] = "new@example.com"
	newIDToken := makeIDToken(t, key, "kid-1", newClaims)

	m := &mockTransport{}
	m.jwks = func() (*http.Response, error) { return jwksResponse(t, &key.PublicKey, "kid-1"), nil }
	m.token = func(form url.Values) (*http.Response, error) {
		if form.Get("grant_type") != "refresh_token" {
			t.Errorf("grant_type = %q", form.Get("grant_type"))
		}
		if form.Get("client_id") != testClientID {
			t.Errorf("client_id = %q", form.Get("client_id"))
		}
		if form.Get("refresh_token") != old.RefreshToken {
			t.Errorf("refresh_token = %q", form.Get("refresh_token"))
		}
		if form.Get("resource") != resource {
			t.Errorf("resource = %q", form.Get("resource"))
		}
		if _, ok := form["scope"]; ok {
			t.Error("refresh must omit scope")
		}
		return jsonResponse(t, http.StatusOK, tokenResponseBody("access-new", "refresh-new", newIDToken, 3600, requestedScope)), nil
	}
	installMock(t, m)

	before := time.Now()
	creds, err := Refresh(context.Background(), old)
	if err != nil {
		t.Fatal(err)
	}
	if creds.ClientID != testClientID || creds.Subject != testSubject || creds.Email != "new@example.com" {
		t.Errorf("unexpected identity: %+v", creds)
	}
	if creds.AccessToken != "access-new" || creds.RefreshToken != "refresh-new" || creds.IDToken != newIDToken {
		t.Error("tokens were not rotated")
	}
	if old.RefreshToken != "refresh-old" || old.AccessToken != "access-old" {
		t.Error("old credentials were mutated")
	}
	if creds.ExpiresAt.Before(before.Add(3590*time.Second)) || creds.ExpiresAt.After(time.Now().Add(3610*time.Second)) {
		t.Errorf("unexpected ExpiresAt: %v", creds.ExpiresAt)
	}
	reqs := m.allRequests()
	if len(reqs) != 2 || reqs[0].URL != tokenEndpoint || reqs[0].Header.Get("Authorization") != "" {
		t.Errorf("unexpected requests: %+v", reqs)
	}
}

func TestRefreshWithoutIDTokenRetainsIdentity(t *testing.T) {
	old := Credentials{
		ClientID:     testClientID,
		Subject:      testSubject,
		Email:        "user@example.com",
		RefreshToken: "refresh-old",
		IDToken:      "id-old",
	}
	m := &mockTransport{}
	m.token = func(url.Values) (*http.Response, error) {
		return jsonResponse(t, http.StatusOK, tokenResponseBody("access-new", "refresh-new", "", 3600, requestedScope)), nil
	}
	installMock(t, m)
	creds, err := Refresh(context.Background(), old)
	if err != nil {
		t.Fatal(err)
	}
	if creds.Subject != testSubject || creds.Email != old.Email || creds.IDToken != old.IDToken {
		t.Errorf("identity not retained: %+v", creds)
	}
	if m.countURL(jwksEndpoint) != 0 {
		t.Error("JWKS should not be fetched without an ID token")
	}
}

func TestRefreshErrors(t *testing.T) {
	key := signingKeyForTest(t)
	old := Credentials{
		ClientID:     testClientID,
		Subject:      testSubject,
		Email:        "user@example.com",
		RefreshToken: "refresh-old-secret",
		IDToken:      "id-old",
	}
	unusable := []string{
		"invalid_grant",
		"invalid_refresh_token",
		"token_expired",
		"refresh_token_expired",
		"refresh_token_invalidated",
		"refresh_token_reused",
	}
	for _, code := range unusable {
		t.Run("reauth_"+code, func(t *testing.T) {
			m := &mockTransport{}
			m.token = func(url.Values) (*http.Response, error) {
				return jsonResponse(t, http.StatusBadRequest, map[string]any{
					"error":             code,
					"error_description": "leaked refresh-old-secret and other-secret",
				}), nil
			}
			installMock(t, m)
			_, err := Refresh(context.Background(), old)
			if err == nil || !errors.Is(err, ErrReauthorize) {
				t.Fatalf("expected ErrReauthorize, got %v", err)
			}
			if strings.Contains(err.Error(), "refresh-old-secret") || strings.Contains(err.Error(), "other-secret") {
				t.Errorf("error leaked sensitive data: %v", err)
			}
		})
	}

	t.Run("invalid_client", func(t *testing.T) {
		m := &mockTransport{}
		m.token = func(url.Values) (*http.Response, error) {
			return jsonResponse(t, http.StatusBadRequest, map[string]any{"error": "invalid_client"}), nil
		}
		installMock(t, m)
		_, err := Refresh(context.Background(), old)
		if err == nil || errors.Is(err, ErrReauthorize) {
			t.Fatalf("expected non-reauth error, got %v", err)
		}
	})

	t.Run("server error is retryable", func(t *testing.T) {
		m := &mockTransport{}
		m.token = func(url.Values) (*http.Response, error) {
			return rawResponse(http.StatusServiceUnavailable, "secret body refresh-old-secret"), nil
		}
		installMock(t, m)
		_, err := Refresh(context.Background(), old)
		if err == nil || errors.Is(err, ErrReauthorize) {
			t.Fatalf("expected non-reauth error, got %v", err)
		}
		if strings.Contains(err.Error(), "refresh-old-secret") || strings.Contains(err.Error(), "secret body") {
			t.Errorf("error leaked body: %v", err)
		}
	})

	t.Run("redirect not followed", func(t *testing.T) {
		m := &mockTransport{}
		m.token = func(url.Values) (*http.Response, error) {
			return rawResponse(http.StatusFound, ""), nil
		}
		installMock(t, m)
		_, err := Refresh(context.Background(), old)
		if err == nil || errors.Is(err, ErrReauthorize) {
			t.Fatalf("expected non-reauth error, got %v", err)
		}
		if m.countURL(tokenEndpoint) != 1 {
			t.Errorf("redirect was followed or request repeated: %d", m.countURL(tokenEndpoint))
		}
	})

	t.Run("network error redacted", func(t *testing.T) {
		m := &mockTransport{}
		m.token = func(url.Values) (*http.Response, error) {
			return nil, errors.New("transport failure refresh-old-secret")
		}
		installMock(t, m)
		_, err := Refresh(context.Background(), old)
		if err == nil || errors.Is(err, ErrReauthorize) {
			t.Fatalf("expected non-reauth error, got %v", err)
		}
		if strings.Contains(err.Error(), "refresh-old-secret") {
			t.Errorf("error leaked transport detail: %v", err)
		}
	})

	t.Run("missing replacement refresh token", func(t *testing.T) {
		m := &mockTransport{}
		m.token = func(url.Values) (*http.Response, error) {
			return jsonResponse(t, http.StatusOK, tokenResponseBody("access-new", "", "", 3600, requestedScope)), nil
		}
		installMock(t, m)
		if _, err := Refresh(context.Background(), old); err == nil {
			t.Fatal("expected error")
		}
	})

	t.Run("missing scope", func(t *testing.T) {
		m := &mockTransport{}
		m.token = func(url.Values) (*http.Response, error) {
			return jsonResponse(t, http.StatusOK, tokenResponseBody("access-new", "refresh-new", "", 3600, "openid")), nil
		}
		installMock(t, m)
		if _, err := Refresh(context.Background(), old); err == nil {
			t.Fatal("expected error")
		}
	})

	t.Run("bad expires_in", func(t *testing.T) {
		m := &mockTransport{}
		m.token = func(url.Values) (*http.Response, error) {
			return jsonResponse(t, http.StatusOK, tokenResponseBody("access-new", "refresh-new", "", "not-a-number", requestedScope)), nil
		}
		installMock(t, m)
		if _, err := Refresh(context.Background(), old); err == nil {
			t.Fatal("expected error")
		}
	})

	t.Run("id token subject mismatch", func(t *testing.T) {
		idToken := makeIDToken(t, key, "kid-1", baseClaims(testClientID, "", "other-subject"))
		m := &mockTransport{}
		m.jwks = func() (*http.Response, error) { return jwksResponse(t, &key.PublicKey, "kid-1"), nil }
		m.token = func(url.Values) (*http.Response, error) {
			return jsonResponse(t, http.StatusOK, tokenResponseBody("access-new", "refresh-new", idToken, 3600, requestedScope)), nil
		}
		installMock(t, m)
		_, err := Refresh(context.Background(), old)
		if err == nil || !errors.Is(err, ErrReauthorize) {
			t.Fatalf("expected ErrReauthorize, got %v", err)
		}
	})
}

func TestRefreshInputValidation(t *testing.T) {
	cases := []struct {
		name string
		old  Credentials
	}{
		{"dynamic client", Credentials{ClientID: dynamicAgentClientID, Subject: testSubject, RefreshToken: "r"}},
		{"missing refresh token", Credentials{ClientID: testClientID, Subject: testSubject}},
		{"missing subject", Credentials{ClientID: testClientID, RefreshToken: "r"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m := &mockTransport{}
			installMock(t, m)
			if _, err := Refresh(context.Background(), tc.old); err == nil {
				t.Fatal("expected error")
			}
			if len(m.allRequests()) != 0 {
				t.Error("network must not be used for invalid input")
			}
		})
	}
}

func TestRevoke(t *testing.T) {
	old := Credentials{ClientID: testClientID, RefreshToken: "refresh-old-secret"}
	m := &mockTransport{}
	m.revocation = func(form url.Values) (*http.Response, error) {
		if form.Get("token") != old.RefreshToken {
			t.Errorf("token = %q", form.Get("token"))
		}
		if form.Get("token_type_hint") != "refresh_token" {
			t.Errorf("token_type_hint = %q", form.Get("token_type_hint"))
		}
		if form.Get("client_id") != testClientID {
			t.Errorf("client_id = %q", form.Get("client_id"))
		}
		if len(form) != 3 {
			t.Errorf("unexpected revocation form fields: %v", form)
		}
		return rawResponse(http.StatusOK, ""), nil
	}
	installMock(t, m)
	if err := Revoke(context.Background(), old); err != nil {
		t.Fatal(err)
	}
	reqs := m.allRequests()
	if len(reqs) != 1 || reqs[0].Method != http.MethodPost || reqs[0].URL != revocationEndpoint {
		t.Fatalf("unexpected requests: %+v", reqs)
	}
	if reqs[0].Header.Get("Authorization") != "" {
		t.Error("revocation must not send Authorization header")
	}
}

func TestRevokeErrors(t *testing.T) {
	old := Credentials{ClientID: testClientID, RefreshToken: "refresh-old-secret"}

	t.Run("non-200 redacted", func(t *testing.T) {
		m := &mockTransport{}
		m.revocation = func(url.Values) (*http.Response, error) {
			return jsonResponse(t, http.StatusBadRequest, map[string]any{
				"error":             "invalid_request",
				"error_description": "refresh-old-secret",
			}), nil
		}
		installMock(t, m)
		err := Revoke(context.Background(), old)
		if err == nil {
			t.Fatal("expected error")
		}
		if strings.Contains(err.Error(), "refresh-old-secret") {
			t.Errorf("error leaked token: %v", err)
		}
		if !strings.Contains(err.Error(), "invalid_request") {
			t.Errorf("error should include safe error code: %v", err)
		}
	})

	t.Run("server error", func(t *testing.T) {
		m := &mockTransport{}
		m.revocation = func(url.Values) (*http.Response, error) {
			return rawResponse(http.StatusInternalServerError, "refresh-old-secret"), nil
		}
		installMock(t, m)
		err := Revoke(context.Background(), old)
		if err == nil || strings.Contains(err.Error(), "refresh-old-secret") {
			t.Fatalf("unexpected error: %v", err)
		}
	})

	t.Run("redirect not followed", func(t *testing.T) {
		m := &mockTransport{}
		m.revocation = func(url.Values) (*http.Response, error) {
			return rawResponse(http.StatusFound, ""), nil
		}
		installMock(t, m)
		if err := Revoke(context.Background(), old); err == nil {
			t.Fatal("expected error")
		}
		if m.countURL(revocationEndpoint) != 1 {
			t.Errorf("request count = %d", m.countURL(revocationEndpoint))
		}
	})

	t.Run("invalid input", func(t *testing.T) {
		m := &mockTransport{}
		installMock(t, m)
		for _, c := range []Credentials{
			{ClientID: dynamicAgentClientID, RefreshToken: "r"},
			{ClientID: testClientID},
		} {
			if err := Revoke(context.Background(), c); err == nil {
				t.Fatal("expected error")
			}
		}
		if len(m.allRequests()) != 0 {
			t.Error("network must not be used for invalid input")
		}
	})
}

func TestRedactionAndLimits(t *testing.T) {
	t.Run("exchange error response redacted", func(t *testing.T) {
		a, err := Begin(testHostID, testRedirectURI, nil)
		if err != nil {
			t.Fatal(err)
		}
		m := &mockTransport{}
		m.token = func(url.Values) (*http.Response, error) {
			return jsonResponse(t, http.StatusBadRequest, map[string]any{
				"error":             "invalid_grant",
				"error_description": "secret-code secret-verifier " + a.state + " " + a.nonce,
			}), nil
		}
		installMock(t, m)
		_, err = a.Exchange(context.Background(), url.Values{
			"state":     {a.state},
			"code":      {"secret-code"},
			"client_id": {testClientID},
		})
		if err == nil {
			t.Fatal("expected error")
		}
		for _, secret := range []string{"secret-code", "secret-verifier", a.state, a.nonce, a.codeVerifier} {
			if strings.Contains(err.Error(), secret) {
				t.Errorf("error leaked %q: %v", secret, err)
			}
		}
	})

	t.Run("oversized response rejected", func(t *testing.T) {
		old := Credentials{ClientID: testClientID, Subject: testSubject, RefreshToken: "refresh"}
		m := &mockTransport{}
		m.token = func(url.Values) (*http.Response, error) {
			return rawResponse(http.StatusOK, strings.Repeat("a", maxResponseBytes+1)), nil
		}
		installMock(t, m)
		_, err := Refresh(context.Background(), old)
		if err == nil || !strings.Contains(err.Error(), "too large") {
			t.Fatalf("expected response too large error, got %v", err)
		}
	})

	t.Run("context cancellation", func(t *testing.T) {
		old := Credentials{ClientID: testClientID, Subject: testSubject, RefreshToken: "refresh"}
		m := &mockTransport{}
		m.token = func(url.Values) (*http.Response, error) {
			return jsonResponse(t, http.StatusOK, tokenResponseBody("a", "r", "", 3600, requestedScope)), nil
		}
		installMock(t, m)
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		_, err := Refresh(ctx, old)
		if err == nil || !errors.Is(err, context.Canceled) {
			t.Fatalf("expected context canceled error, got %v", err)
		}
	})

	t.Run("attempt string redacts secrets", func(t *testing.T) {
		a, err := Begin(testHostID, testRedirectURI, &Credentials{
			ClientID: testClientID,
			Subject:  testSubject,
			IDToken:  "secret-id-token-hint",
		})
		if err != nil {
			t.Fatal(err)
		}
		s := fmt.Sprintf("%v", a)
		if strings.Contains(s, "secret-id-token-hint") || strings.Contains(s, a.state) || strings.Contains(s, a.codeVerifier) {
			t.Errorf("attempt formatting leaked secrets: %s", s)
		}
	})
}

func TestJWKSResponseTooLarge(t *testing.T) {
	key := signingKeyForTest(t)
	a, err := Begin(testHostID, testRedirectURI, nil)
	if err != nil {
		t.Fatal(err)
	}
	idToken := makeIDToken(t, key, "kid-1", baseClaims(testClientID, a.nonce, testSubject))
	m := &mockTransport{}
	m.token = func(url.Values) (*http.Response, error) {
		return jsonResponse(t, http.StatusOK, tokenResponseBody("access", "refresh", idToken, 3600, requestedScope)), nil
	}
	m.jwks = func() (*http.Response, error) {
		return rawResponse(http.StatusOK, strings.Repeat(" ", maxResponseBytes+1)), nil
	}
	installMock(t, m)
	if _, err := a.Exchange(context.Background(), url.Values{"state": {a.state}, "code": {"c"}, "client_id": {testClientID}}); err == nil {
		t.Fatal("expected JWKS size error")
	}
}

func TestNoRedirectsOnTokenAndJWKS(t *testing.T) {
	key := signingKeyForTest(t)
	a, err := Begin(testHostID, testRedirectURI, nil)
	if err != nil {
		t.Fatal(err)
	}
	m := &mockTransport{}
	m.token = func(url.Values) (*http.Response, error) {
		return rawResponse(http.StatusFound, ""), nil
	}
	m.jwks = func() (*http.Response, error) {
		return rawResponse(http.StatusFound, ""), nil
	}
	installMock(t, m)
	if _, err := a.Exchange(context.Background(), url.Values{"state": {a.state}, "code": {"c"}, "client_id": {testClientID}}); err == nil {
		t.Fatal("expected redirect error")
	}
	if m.countURL(tokenEndpoint) != 1 {
		t.Errorf("token request count = %d", m.countURL(tokenEndpoint))
	}
	// Also verify JWKS redirect is not followed when token succeeds.
	a2, err := Begin(testHostID, testRedirectURI, nil)
	if err != nil {
		t.Fatal(err)
	}
	idToken2 := makeIDToken(t, key, "kid-1", baseClaims(testClientID, a2.nonce, testSubject))
	m2 := &mockTransport{}
	m2.token = func(url.Values) (*http.Response, error) {
		return jsonResponse(t, http.StatusOK, tokenResponseBody("access", "refresh", idToken2, 3600, requestedScope)), nil
	}
	m2.jwks = func() (*http.Response, error) {
		return rawResponse(http.StatusFound, ""), nil
	}
	installMock(t, m2)
	if _, err := a2.Exchange(context.Background(), url.Values{"state": {a2.state}, "code": {"c"}, "client_id": {testClientID}}); err == nil {
		t.Fatal("expected JWKS redirect error")
	}
	if m2.countURL(jwksEndpoint) != 1 {
		t.Errorf("JWKS request count = %d", m2.countURL(jwksEndpoint))
	}
}

func TestRedirectURIValidation(t *testing.T) {
	valid := []string{
		"http://127.0.0.1:1/auth/callback",
		"http://127.0.0.1:65535/auth/callback",
		"http://127.0.0.1:54321/auth/callback",
	}
	for _, r := range valid {
		if _, err := Begin(testHostID, r, nil); err != nil {
			t.Errorf("valid redirect %q rejected: %v", r, err)
		}
	}
	invalid := []string{
		"http://127.0.0.1:1455/auth/callback/",
		"http://127.0.0.1:1455/AUTH/callback",
		"http://127.0.0.1:1455/auth/%63allback",
		"http://127.0.0.1:01455/auth/callback",
		"http://127.0.0.1:65536/auth/callback",
		"http://127.0.0.1.:1455/auth/callback",
		"http://[::1]:1455/auth/callback",
		"http://user@127.0.0.1:1455/auth/callback",
	}
	for _, r := range invalid {
		if _, err := Begin(testHostID, r, nil); err == nil {
			t.Errorf("invalid redirect %q accepted", r)
		}
	}
}

func TestHostIDValidation(t *testing.T) {
	valid := []string{
		"urn:uuid:00000000-0000-0000-0000-000000000000",
		"URN:UUID:ABCDEFAB-1234-5678-9ABC-DEF012345678",
	}
	for _, h := range valid {
		if _, err := Begin(h, testRedirectURI, nil); err != nil {
			t.Errorf("valid host %q rejected: %v", h, err)
		}
	}
	invalid := []string{
		"urn:uuid:",
		"urn:uuid:1234",
		"uuid:11111111-2222-3333-4444-555555555555",
		"urn:uuid:11111111-2222-3333-4444-55555555555g",
	}
	for _, h := range invalid {
		if _, err := Begin(h, testRedirectURI, nil); err == nil {
			t.Errorf("invalid host %q accepted", h)
		}
	}
}

func TestRequestBodyAndHeaders(t *testing.T) {
	// Ensure form bodies are encoded and never carry the verifier/code in the URL.
	key := signingKeyForTest(t)
	a, err := Begin(testHostID, testRedirectURI, nil)
	if err != nil {
		t.Fatal(err)
	}
	idToken := makeIDToken(t, key, "kid-1", baseClaims(testClientID, a.nonce, testSubject))
	m := &mockTransport{}
	m.jwks = func() (*http.Response, error) { return jwksResponse(t, &key.PublicKey, "kid-1"), nil }
	m.token = func(url.Values) (*http.Response, error) {
		return jsonResponse(t, http.StatusOK, tokenResponseBody("access", "refresh", idToken, 3600, requestedScope)), nil
	}
	installMock(t, m)
	if _, err := a.Exchange(context.Background(), url.Values{"state": {a.state}, "code": {"secret-code"}, "client_id": {testClientID}}); err != nil {
		t.Fatal(err)
	}
	for _, r := range m.allRequests() {
		if strings.Contains(r.URL, "secret-code") || strings.Contains(r.URL, a.codeVerifier) || strings.Contains(r.URL, "access") {
			t.Errorf("request URL leaked secrets: %s", r.URL)
		}
	}
}

func TestJSONEscapedFormValues(t *testing.T) {
	// url.Values.Encode must be used for form encoding (e.g. resource URL).
	key := signingKeyForTest(t)
	a, err := Begin(testHostID, testRedirectURI, nil)
	if err != nil {
		t.Fatal(err)
	}
	idToken := makeIDToken(t, key, "kid-1", baseClaims(testClientID, a.nonce, testSubject))
	m := &mockTransport{}
	m.jwks = func() (*http.Response, error) { return jwksResponse(t, &key.PublicKey, "kid-1"), nil }
	m.token = func(form url.Values) (*http.Response, error) {
		if form.Get("resource") != "https://api.openai.com/v1" {
			t.Errorf("resource did not round-trip: %q", form.Get("resource"))
		}
		return jsonResponse(t, http.StatusOK, tokenResponseBody("access", "refresh", idToken, 3600, requestedScope)), nil
	}
	installMock(t, m)
	if _, err := a.Exchange(context.Background(), url.Values{"state": {a.state}, "code": {"c"}, "client_id": {testClientID}}); err != nil {
		t.Fatal(err)
	}
}

func TestTokenResponseExpiresInStringAccepted(t *testing.T) {
	key := signingKeyForTest(t)
	a, err := Begin(testHostID, testRedirectURI, nil)
	if err != nil {
		t.Fatal(err)
	}
	idToken := makeIDToken(t, key, "kid-1", baseClaims(testClientID, a.nonce, testSubject))
	m := &mockTransport{}
	m.jwks = func() (*http.Response, error) { return jwksResponse(t, &key.PublicKey, "kid-1"), nil }
	m.token = func(url.Values) (*http.Response, error) {
		return jsonResponse(t, http.StatusOK, tokenResponseBody("access", "refresh", idToken, "3600", requestedScope)), nil
	}
	installMock(t, m)
	if _, err := a.Exchange(context.Background(), url.Values{"state": {a.state}, "code": {"c"}, "client_id": {testClientID}}); err != nil {
		t.Fatal(err)
	}
}

func TestTokenResponseOversizedIDTokenRejected(t *testing.T) {
	a, err := Begin(testHostID, testRedirectURI, nil)
	if err != nil {
		t.Fatal(err)
	}
	m := &mockTransport{}
	m.token = func(url.Values) (*http.Response, error) {
		return jsonResponse(t, http.StatusOK, tokenResponseBody("access", "refresh", strings.Repeat("a", maxTokenBytes+1), 3600, requestedScope)), nil
	}
	installMock(t, m)
	if _, err := a.Exchange(context.Background(), url.Values{"state": {a.state}, "code": {"c"}, "client_id": {testClientID}}); err == nil {
		t.Fatal("expected oversized ID token error")
	}
}

func TestLargeBodyNotReadBeyondLimit(t *testing.T) {
	// Ensure readLimited handles a body much larger than the limit without
	// buffering it all.
	old := Credentials{ClientID: testClientID, Subject: testSubject, RefreshToken: "refresh"}
	m := &mockTransport{}
	m.token = func(url.Values) (*http.Response, error) {
		return rawResponse(http.StatusOK, strings.Repeat("x", maxResponseBytes*2)), nil
	}
	installMock(t, m)
	if _, err := Refresh(context.Background(), old); err == nil {
		t.Fatal("expected size error")
	}
}

func TestIDTokenMalformed(t *testing.T) {
	key := signingKeyForTest(t)
	badTokens := []string{
		"",
		"a.b",
		"a.b.c.d",
		"....",
		base64.RawURLEncoding.EncodeToString([]byte("not-json")) + ".e30.c2ln",
	}
	for _, tok := range badTokens {
		a, err := Begin(testHostID, testRedirectURI, nil)
		if err != nil {
			t.Fatal(err)
		}
		m := &mockTransport{}
		m.jwks = func() (*http.Response, error) { return jwksResponse(t, &key.PublicKey, "kid-1"), nil }
		m.token = func(url.Values) (*http.Response, error) {
			return jsonResponse(t, http.StatusOK, tokenResponseBody("access", "refresh", tok, 3600, requestedScope)), nil
		}
		installMock(t, m)
		if _, err := a.Exchange(context.Background(), url.Values{"state": {a.state}, "code": {"c"}, "client_id": {testClientID}}); err == nil {
			t.Errorf("malformed token %q accepted", tok)
		}
	}
}

func TestIDTokenDuplicatePartsAndTrailingJSON(t *testing.T) {
	key := signingKeyForTest(t)
	a, err := Begin(testHostID, testRedirectURI, nil)
	if err != nil {
		t.Fatal(err)
	}
	header := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"RS256","kid":"kid-1"} trailing`))
	payload := base64.RawURLEncoding.EncodeToString([]byte(`{"iss":"https://auth.openai.com"}`))
	m := &mockTransport{}
	m.jwks = func() (*http.Response, error) { return jwksResponse(t, &key.PublicKey, "kid-1"), nil }
	m.token = func(url.Values) (*http.Response, error) {
		return jsonResponse(t, http.StatusOK, tokenResponseBody("access", "refresh", header+"."+payload+".c2ln", 3600, requestedScope)), nil
	}
	installMock(t, m)
	if _, err := a.Exchange(context.Background(), url.Values{"state": {a.state}, "code": {"c"}, "client_id": {testClientID}}); err == nil {
		t.Fatal("expected error")
	}
}

func TestRefreshIDTokenInvalidSignatureRejected(t *testing.T) {
	key := signingKeyForTest(t)
	otherKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	old := Credentials{ClientID: testClientID, Subject: testSubject, RefreshToken: "refresh"}
	idToken := makeIDToken(t, otherKey, "kid-1", baseClaims(testClientID, "", testSubject))
	m := &mockTransport{}
	m.jwks = func() (*http.Response, error) { return jwksResponse(t, &key.PublicKey, "kid-1"), nil }
	m.token = func(url.Values) (*http.Response, error) {
		return jsonResponse(t, http.StatusOK, tokenResponseBody("access", "refresh-new", idToken, 3600, requestedScope)), nil
	}
	installMock(t, m)
	if _, err := Refresh(context.Background(), old); err == nil {
		t.Fatal("expected signature error")
	}
}

func TestIDTokenEmptyEmailClaim(t *testing.T) {
	key := signingKeyForTest(t)
	a, err := Begin(testHostID, testRedirectURI, nil)
	if err != nil {
		t.Fatal(err)
	}
	claims := baseClaims(testClientID, a.nonce, testSubject)
	claims["email"] = ""
	claims["email_verified"] = true
	idToken := makeIDToken(t, key, "kid-1", claims)
	m := &mockTransport{}
	m.jwks = func() (*http.Response, error) { return jwksResponse(t, &key.PublicKey, "kid-1"), nil }
	m.token = func(url.Values) (*http.Response, error) {
		return jsonResponse(t, http.StatusOK, tokenResponseBody("access", "refresh", idToken, 3600, requestedScope)), nil
	}
	installMock(t, m)
	creds, err := a.Exchange(context.Background(), url.Values{"state": {a.state}, "code": {"c"}, "client_id": {testClientID}})
	if err != nil {
		t.Fatal(err)
	}
	if creds.Email != "" {
		t.Errorf("empty email claim stored: %q", creds.Email)
	}
}

func TestResponseBodyNotIncludedInInvalidJSONError(t *testing.T) {
	old := Credentials{ClientID: testClientID, Subject: testSubject, RefreshToken: "refresh"}
	m := &mockTransport{}
	m.token = func(url.Values) (*http.Response, error) {
		return rawResponse(http.StatusOK, `{"access_token":"secret-access-token"`), nil
	}
	installMock(t, m)
	_, err := Refresh(context.Background(), old)
	if err == nil {
		t.Fatal("expected error")
	}
	if strings.Contains(err.Error(), "secret-access-token") {
		t.Errorf("error leaked response body: %v", err)
	}
}

func TestURLMethodNilSafe(t *testing.T) {
	var a *Attempt
	if a.URL() != "" {
		t.Error("nil attempt URL must be empty")
	}
}

func TestEnsureNoTokenInURL(t *testing.T) {
	key := signingKeyForTest(t)
	prev := &Credentials{ClientID: testClientID, Subject: testSubject, Email: "user@example.com", IDToken: "hint-token"}
	a, err := Begin(testHostID, testRedirectURI, prev)
	if err != nil {
		t.Fatal(err)
	}
	u := a.URL()
	if strings.Contains(u, key.D.String()) {
		t.Fatal("unexpected key material")
	}
	// The authorization URL intentionally carries id_token_hint, which callers
	// must redact from logs; ensure it is the only sensitive value there.
	if !strings.Contains(u, "id_token_hint=hint-token") {
		t.Error("reauthorization URL missing id_token_hint")
	}
	if strings.Contains(u, "refresh") {
		t.Error("authorization URL must not contain refresh tokens")
	}
}

func TestExchangeErrorResponseWith200ErrorField(t *testing.T) {
	a, err := Begin(testHostID, testRedirectURI, nil)
	if err != nil {
		t.Fatal(err)
	}
	m := &mockTransport{}
	m.token = func(url.Values) (*http.Response, error) {
		return jsonResponse(t, http.StatusOK, map[string]any{"error": "invalid_grant"}), nil
	}
	installMock(t, m)
	_, err = a.Exchange(context.Background(), url.Values{"state": {a.state}, "code": {"c"}, "client_id": {testClientID}})
	if err == nil || !errors.Is(err, ErrReauthorize) {
		t.Fatalf("expected ErrReauthorize, got %v", err)
	}
}

func TestRevokeErrorCodeRedactionWithUnsafeCode(t *testing.T) {
	old := Credentials{ClientID: testClientID, RefreshToken: "refresh"}
	m := &mockTransport{}
	m.revocation = func(url.Values) (*http.Response, error) {
		return jsonResponse(t, http.StatusBadRequest, map[string]any{"error": "bad code refresh"}), nil
	}
	installMock(t, m)
	err := Revoke(context.Background(), old)
	if err == nil {
		t.Fatal("expected error")
	}
	if strings.Contains(err.Error(), "refresh") {
		t.Errorf("unsafe error code leaked: %v", err)
	}
}

func TestRequestContextTimeoutPropagates(t *testing.T) {
	old := Credentials{ClientID: testClientID, Subject: testSubject, RefreshToken: "refresh"}
	m := &mockTransport{}
	m.token = func(url.Values) (*http.Response, error) {
		<-time.After(50 * time.Millisecond)
		return nil, context.DeadlineExceeded
	}
	installMock(t, m)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer cancel()
	_, err := Refresh(ctx, old)
	if err == nil || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected deadline exceeded, got %v", err)
	}
}

func TestResponseBodyClose(t *testing.T) {
	// Verify responses are closed by using a body that records Close.
	old := Credentials{ClientID: testClientID, Subject: testSubject, RefreshToken: "refresh"}
	closed := false
	m := &mockTransport{}
	m.token = func(url.Values) (*http.Response, error) {
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": {"application/json"}},
			Body:       &closeRecorder{Reader: bytes.NewReader([]byte(`{}`)), onClose: func() { closed = true }},
		}, nil
	}
	installMock(t, m)
	_, _ = Refresh(context.Background(), old)
	if !closed {
		t.Error("response body was not closed")
	}
}

type closeRecorder struct {
	io.Reader
	onClose func()
}

func (c *closeRecorder) Close() error {
	if c.onClose != nil {
		c.onClose()
	}
	return nil
}

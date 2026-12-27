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
	"maps"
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
	Form   url.Values
}

type mockReply func() (*http.Response, error)

type mockTransport struct {
	mu         sync.Mutex
	requests   []recordedRequest
	token      mockReply
	jwks       mockReply
	revocation mockReply
}

func installMock(t *testing.T, m *mockTransport) *mockTransport {
	t.Helper()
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
		}
		if req.Method == http.MethodPost {
			rec.Form, _ = url.ParseQuery(string(body))
		}
		m.mu.Lock()
		m.requests = append(m.requests, rec)
		m.mu.Unlock()

		var reply mockReply
		switch rec.URL {
		case tokenEndpoint:
			reply = m.token
		case jwksEndpoint:
			reply = m.jwks
		case revocationEndpoint:
			reply = m.revocation
		default:
			return nil, fmt.Errorf("unexpected URL %s", rec.URL)
		}
		if reply == nil {
			t.Errorf("unexpected request to %s", rec.URL)
			return nil, errors.New("unexpected request")
		}
		return reply()
	})
	t.Cleanup(func() {
		transportOverride = oldTransport
		resetJWKSCache()
	})
	return m
}

func (m *mockTransport) allRequests() []recordedRequest {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]recordedRequest, len(m.requests))
	copy(out, m.requests)
	return out
}

func (m *mockTransport) assertCalls(t *testing.T, target string, want int) {
	t.Helper()
	n := 0
	for _, r := range m.allRequests() {
		if r.URL == target {
			n++
		}
	}
	if n != want {
		t.Errorf("calls to %s = %d, want %d", target, n, want)
	}
}

func (m *mockTransport) tokenForm(t *testing.T) url.Values {
	t.Helper()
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
	return reqs[0].Form
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

func rawReply(status int, body string) mockReply {
	return func() (*http.Response, error) {
		return &http.Response{
			StatusCode: status,
			Header:     http.Header{"Content-Type": {"application/json"}},
			Body:       io.NopCloser(strings.NewReader(body)),
		}, nil
	}
}

func jsonReply(t *testing.T, status int, body any) mockReply {
	t.Helper()
	b, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	return rawReply(status, string(b))
}

func jwksReply(t *testing.T, keys ...map[string]any) mockReply {
	t.Helper()
	return jsonReply(t, http.StatusOK, map[string]any{"keys": keys})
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

func tokenResponseBody(access, refresh, id string, expiresIn, scope any) map[string]any {
	body := map[string]any{
		"access_token":  access,
		"refresh_token": refresh,
		"id_token":      id,
		"token_type":    "Bearer",
		"expires_in":    expiresIn,
	}
	if scope != nil {
		body["scope"] = scope
	}
	return body
}

func beginTest(t *testing.T, prev *Credentials) *Attempt {
	t.Helper()
	a, err := Begin(testHostID, testRedirectURI, prev)
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func callback(a *Attempt, code string) url.Values {
	return url.Values{"state": {a.state}, "code": {code}, "client_id": {testClientID}}
}

func refreshCredentials() Credentials {
	return Credentials{ClientID: testClientID, Subject: testSubject, RefreshToken: "refresh"}
}

func registrationTokens(t *testing.T, a *Attempt, scope any) map[string]any {
	t.Helper()
	claims := baseClaims(testClientID, a.nonce, testSubject)
	id := makeIDToken(t, signingKeyForTest(t), "kid-1", claims)
	return tokenResponseBody("access", "refresh", id, 3600, scope)
}

func mockSignedTokens(t *testing.T, body map[string]any) *mockTransport {
	t.Helper()
	key := signingKeyForTest(t)
	return installMock(t, &mockTransport{
		token: jsonReply(t, http.StatusOK, body),
		jwks:  jwksReply(t, makeJWK(&key.PublicKey, "kid-1")),
	})
}

func exchangeIDToken(t *testing.T, a *Attempt, id string) (Credentials, error) {
	t.Helper()
	mockSignedTokens(t, tokenResponseBody("access", "refresh", id, 3600, requestedScope))
	return a.Exchange(context.Background(), callback(a, "c"))
}

func exchangeWithJWKS(t *testing.T, reply mockReply) (*mockTransport, error) {
	t.Helper()
	a := beginTest(t, nil)
	m := installMock(t, &mockTransport{
		token: jsonReply(t, http.StatusOK, registrationTokens(t, a, requestedScope)),
		jwks:  reply,
	})
	_, err := a.Exchange(context.Background(), callback(a, "c"))
	return m, err
}

func assertFields(t *testing.T, values url.Values, want map[string]string, omitted ...string) {
	t.Helper()
	for name, value := range want {
		if got := values.Get(name); got != value {
			t.Errorf("%s = %q, want %q", name, got, value)
		}
	}
	for _, name := range omitted {
		if _, ok := values[name]; ok {
			t.Errorf("%s must be omitted", name)
		}
	}
}

func assertIssuedTokens(t *testing.T, creds Credentials, before time.Time, want Credentials) {
	t.Helper()
	if creds.ClientID != want.ClientID || creds.Subject != want.Subject || creds.Email != want.Email {
		t.Errorf("unexpected identity: %+v", creds)
	}
	if creds.AccessToken != want.AccessToken || creds.RefreshToken != want.RefreshToken || creds.IDToken != want.IDToken {
		t.Error("unexpected tokens")
	}
	if creds.ExpiresAt.Before(before.Add(3590*time.Second)) || creds.ExpiresAt.After(time.Now().Add(3610*time.Second)) {
		t.Errorf("unexpected ExpiresAt: %v", creds.ExpiresAt)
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
	a1 := beginTest(t, nil)
	q := authQuery(t, a1)
	assertFields(t, q, map[string]string{
		"client_id":             dynamicAgentClientID,
		"agent_name_hint":       agentNameHint,
		"ext_agent_host_id":     testHostID,
		"response_type":         "code",
		"redirect_uri":          testRedirectURI,
		"scope":                 requestedScope,
		"resource":              resource,
		"code_challenge_method": "S256",
	}, "id_token_hint", "login_hint")
	if q.Get("state") == "" || q.Get("nonce") == "" || q.Get("code_challenge") == "" {
		t.Fatal("missing state, nonce, or challenge")
	}
	if q.Get("state") != a1.state || q.Get("nonce") != a1.nonce {
		t.Fatal("URL state/nonce do not match attempt")
	}
	digest := sha256.Sum256([]byte(a1.codeVerifier))
	if q.Get("code_challenge") != base64.RawURLEncoding.EncodeToString(digest[:]) {
		t.Error("code_challenge does not match verifier")
	}

	q2 := authQuery(t, beginTest(t, nil))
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
	q := authQuery(t, beginTest(t, prev))
	assertFields(t, q, map[string]string{
		"client_id":         testClientID,
		"id_token_hint":     prev.IDToken,
		"login_hint":        prev.Email,
		"ext_agent_host_id": testHostID,
		"resource":          resource,
		"scope":             requestedScope,
	}, "agent_name_hint")

	prevNoHints := &Credentials{ClientID: testClientID, Subject: testSubject}
	qNoHints := authQuery(t, beginTest(t, prevNoHints))
	assertFields(t, qNoHints, nil, "id_token_hint", "login_hint", "agent_name_hint")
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
	a := beginTest(t, nil)
	issuedID := "oaiapp_issued_123"
	idToken := makeIDToken(t, key, "kid-1", baseClaims(issuedID, a.nonce, testSubject))

	m := mockSignedTokens(t, tokenResponseBody("access-1", "refresh-1", idToken, 3600, requestedScope))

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
	assertIssuedTokens(t, creds, before, Credentials{
		ClientID:     issuedID,
		Subject:      testSubject,
		Email:        "user@example.com",
		AccessToken:  "access-1",
		RefreshToken: "refresh-1",
		IDToken:      idToken,
	})
	assertFields(t, m.tokenForm(t), map[string]string{
		"grant_type":    "authorization_code",
		"client_id":     issuedID,
		"code":          "code-123",
		"code_verifier": a.codeVerifier,
		"redirect_uri":  testRedirectURI,
		"resource":      resource,
		"client_secret": "",
	})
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
			a := beginTest(t, prev)
			claims := baseClaims(testClientID, a.nonce, testSubject)
			claims["email"] = "new@example.com"
			idToken := makeIDToken(t, key, "kid-1", claims)
			m := mockSignedTokens(t, tokenResponseBody("access-2", "refresh-2", idToken, 3600, requestedScope))
			q := url.Values{"code": {"code-2"}, "state": {a.state}}
			if tc.includeCID {
				q.Set("client_id", tc.callbackCID)
			}
			creds, err := a.Exchange(context.Background(), q)
			if err != nil {
				t.Fatal(err)
			}
			assertFields(t, m.tokenForm(t), map[string]string{"client_id": testClientID})
			if creds.ClientID != testClientID || creds.Subject != testSubject || creds.Email != "new@example.com" {
				t.Errorf("unexpected credentials: %+v", creds)
			}
		})
	}
}

func TestExchangeCallbackValidation(t *testing.T) {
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
			a := beginTest(t, tc.prev)
			if tc.expired {
				a.expiresAt = time.Now().Add(-time.Second)
			}
			m := installMock(t, &mockTransport{})
			_, err := a.Exchange(context.Background(), tc.query(a))
			assertRedactedError(t, err, "secret-description")
			m.assertCalls(t, tokenEndpoint, 0)
			m.assertCalls(t, jwksEndpoint, 0)
			if tc.name == "access denied" {
				if !strings.Contains(err.Error(), "access_denied") {
					t.Errorf("error should include safe error code: %v", err)
				}
				// A valid-state error callback consumes the attempt.
				_, err2 := a.Exchange(context.Background(), callback(a, "c"))
				if err2 == nil {
					t.Fatal("expected consumed attempt error")
				}
			}
		})
	}
}

func TestExchangeAttemptSingleUse(t *testing.T) {
	a := beginTest(t, nil)
	m := mockSignedTokens(t, registrationTokens(t, a, requestedScope))
	q := callback(a, "c")
	if _, err := a.Exchange(context.Background(), q); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Exchange(context.Background(), q); err == nil {
		t.Fatal("second Exchange must fail")
	}
	m.assertCalls(t, tokenEndpoint, 1)
}

func TestIDTokenValidation(t *testing.T) {
	key := signingKeyForTest(t)
	otherKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().Unix()
	audiences := []string{testClientID, "oaiapp_other"}
	for _, tc := range []struct {
		name   string
		header map[string]any
		key    *rsa.PrivateKey
		claims map[string]any
		omit   string
	}{
		{name: "wrong signature", key: otherKey},
		{name: "unsupported alg", header: map[string]any{"alg": "HS256", "kid": "kid-1"}},
		{name: "missing kid", header: map[string]any{"alg": "RS256"}},
		{name: "unknown kid", header: defaultHeader("other-kid")},
		{name: "wrong issuer", claims: map[string]any{"iss": "https://evil.example"}},
		{name: "wrong audience", claims: map[string]any{"aud": "oaiapp_other"}},
		{name: "multiple audience without azp", claims: map[string]any{"aud": audiences}},
		{name: "wrong azp", claims: map[string]any{"aud": audiences, "azp": "oaiapp_other"}},
		{name: "expired", claims: map[string]any{"iat": now - 7200, "exp": now - 3600}},
		{name: "future iat", claims: map[string]any{"iat": now + 3600, "exp": now + 7200}},
		{name: "future nbf", claims: map[string]any{"nbf": now + 3600}},
		{name: "exp not after iat", claims: map[string]any{"iat": now, "exp": now}},
		{name: "missing exp", omit: "exp"},
		{name: "missing iat", omit: "iat"},
		{name: "wrong nonce", claims: map[string]any{"nonce": "wrong-nonce"}},
		{name: "missing nonce", omit: "nonce"},
		{name: "missing sub", omit: "sub"},
		{name: "empty sid", claims: map[string]any{"sid": ""}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := beginTest(t, nil)
			claims := baseClaims(testClientID, a.nonce, testSubject)
			maps.Copy(claims, tc.claims)
			if tc.omit != "" {
				delete(claims, tc.omit)
			}
			header := tc.header
			if header == nil {
				header = defaultHeader("kid-1")
			}
			signKey := key
			if tc.key != nil {
				signKey = tc.key
			}
			idToken := signJWT(t, signKey, header, claims)
			_, err := exchangeIDToken(t, a, idToken)
			if err == nil {
				t.Fatal("expected ID token validation error")
			}
		})
	}
}

func TestIDTokenValidAudienceArrayAndUnverifiedEmail(t *testing.T) {
	key := signingKeyForTest(t)
	a := beginTest(t, nil)
	claims := baseClaims(testClientID, a.nonce, testSubject)
	claims["aud"] = []string{testClientID, "oaiapp_other"}
	claims["azp"] = testClientID
	claims["email"] = "unverified@example.com"
	claims["email_verified"] = false
	claims["sid"] = "sid-1"
	claims["nbf"] = time.Now().Unix() - 10
	idToken := makeIDToken(t, key, "kid-1", claims)
	creds, err := exchangeIDToken(t, a, idToken)
	if err != nil {
		t.Fatal(err)
	}
	if creds.Email != "" {
		t.Errorf("unverified email must not be stored, got %q", creds.Email)
	}
}

func TestExchangePermissionScope(t *testing.T) {
	cases := []struct {
		name    string
		scope   any
		wantErr bool
	}{
		{"missing permission", "openid profile email offline_access resource.invoke", true},
		{"prefix only", "chatgpt.tokens.use.direct_extra", true},
		{"empty scope", "", true},
		{"omitted scope", nil, true},
		{"all requested scopes", requestedScope, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			a := beginTest(t, nil)
			body := registrationTokens(t, a, tc.scope)
			mockSignedTokens(t, body)
			q := callback(a, "c")
			q.Set("scope", requestedScope) // callback scope is ignored
			_, err := a.Exchange(context.Background(), q)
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
	a := beginTest(t, prev)
	idToken := makeIDToken(t, key, "kid-1", baseClaims(testClientID, a.nonce, "different-subject"))
	mockSignedTokens(t, tokenResponseBody("access", "refresh", idToken, 3600, requestedScope))
	_, err := a.Exchange(context.Background(), url.Values{"state": {a.state}, "code": {"c"}})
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
	modifiedKey := func(field string, value any) map[string]any {
		k := makeJWK(&key.PublicKey, "kid-1")
		k[field] = value
		return k
	}
	cases := []struct {
		name string
		key  map[string]any
	}{
		{"kty not RSA", modifiedKey("kty", "EC")},
		{"use not sig", modifiedKey("use", "enc")},
		{"alg not RS256", modifiedKey("alg", "RS512")},
		{"key_ops without verify", modifiedKey("key_ops", []string{"encrypt"})},
		{"small modulus", makeJWK(&smallKey.PublicKey, "kid-1")},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := exchangeWithJWKS(t, jwksReply(t, tc.key))
			if err == nil {
				t.Fatal("expected JWKS validation error")
			}
		})
	}
}

func TestJWKSAmbiguousKid(t *testing.T) {
	key := signingKeyForTest(t)
	k := makeJWK(&key.PublicKey, "kid-1")
	if _, err := exchangeWithJWKS(t, jwksReply(t, k, k)); err == nil {
		t.Fatal("expected ambiguous key error")
	}
}

func TestJWKSCacheRefreshesForNewKid(t *testing.T) {
	key := signingKeyForTest(t)
	old := Credentials{
		ClientID:     testClientID,
		Subject:      testSubject,
		Email:        "user@example.com",
		RefreshToken: "refresh-old",
	}
	m := installMock(t, &mockTransport{})
	for i, kid := range []string{"kid-1", "kid-2"} {
		id := makeIDToken(t, key, kid, baseClaims(testClientID, "", testSubject))
		body := tokenResponseBody("access", "refresh-new", id, 3600, requestedScope)
		m.token = jsonReply(t, http.StatusOK, body)
		m.jwks = jwksReply(t, makeJWK(&key.PublicKey, kid))
		if _, err := Refresh(context.Background(), old); err != nil {
			t.Fatal(err)
		}
		m.assertCalls(t, tokenEndpoint, i+1)
		m.assertCalls(t, jwksEndpoint, i+1)
		old.RefreshToken = "refresh-new"
	}
}

func TestRefreshScopeInheritance(t *testing.T) {
	old := Credentials{ClientID: testClientID, Subject: testSubject, RefreshToken: "old"}
	for _, tc := range []struct {
		name  string
		scope any
		ok    bool
	}{
		{"omitted", nil, true},
		{"explicit", requiredPlanScope, true},
		{"reduced", "openid", false},
		{"empty", "", false},
		{"malformed", 123, false},
		{"null", json.RawMessage("null"), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := tokenResponseBody("new-access", "rotated", "", 3600, tc.scope)
			installMock(t, &mockTransport{token: jsonReply(t, http.StatusOK, body)})
			got, err := Refresh(t.Context(), old)
			if (err == nil) != tc.ok {
				t.Fatalf("refresh success = %v, want %v (error=%v)", err == nil, tc.ok, err)
			}
			if tc.ok && (got.RefreshToken != "rotated" || got.AccessToken != "new-access" || got.Subject != old.Subject) {
				t.Fatal("refresh did not rotate tokens and retain the subject")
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

	body := tokenResponseBody("access-new", "refresh-new", newIDToken, 3600, requestedScope)
	m := mockSignedTokens(t, body)

	before := time.Now()
	creds, err := Refresh(context.Background(), old)
	if err != nil {
		t.Fatal(err)
	}
	assertIssuedTokens(t, creds, before, Credentials{
		ClientID:     testClientID,
		Subject:      testSubject,
		Email:        "new@example.com",
		AccessToken:  "access-new",
		RefreshToken: "refresh-new",
		IDToken:      newIDToken,
	})
	if old.RefreshToken != "refresh-old" || old.AccessToken != "access-old" {
		t.Error("old credentials were mutated")
	}
	form := m.tokenForm(t)
	assertFields(t, form, map[string]string{
		"grant_type":    "refresh_token",
		"client_id":     testClientID,
		"refresh_token": old.RefreshToken,
		"resource":      resource,
	}, "scope")
}

func TestRefreshWithoutIDTokenRetainsIdentity(t *testing.T) {
	old := Credentials{
		ClientID:     testClientID,
		Subject:      testSubject,
		Email:        "user@example.com",
		RefreshToken: "refresh-old",
		IDToken:      "id-old",
	}
	body := tokenResponseBody("access-new", "refresh-new", "", 3600, requestedScope)
	m := installMock(t, &mockTransport{token: jsonReply(t, http.StatusOK, body)})
	creds, err := Refresh(context.Background(), old)
	if err != nil {
		t.Fatal(err)
	}
	if creds.Subject != testSubject || creds.Email != old.Email || creds.IDToken != old.IDToken {
		t.Errorf("identity not retained: %+v", creds)
	}
	m.assertCalls(t, jwksEndpoint, 0)
}

func assertRedactedError(t *testing.T, err error, secrets ...string) {
	t.Helper()
	if err == nil {
		t.Fatal("expected error")
	}
	for _, secret := range secrets {
		if strings.Contains(err.Error(), secret) {
			t.Errorf("error leaked %q: %v", secret, err)
		}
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
			body := map[string]any{
				"error":             code,
				"error_description": "leaked refresh-old-secret and other-secret",
			}
			installMock(t, &mockTransport{token: jsonReply(t, http.StatusBadRequest, body)})
			_, err := Refresh(context.Background(), old)
			assertRedactedError(t, err, old.RefreshToken, "other-secret")
			if !errors.Is(err, ErrReauthorize) {
				t.Fatalf("expected ErrReauthorize, got %v", err)
			}
		})
	}

	for _, tc := range []struct {
		name  string
		reply mockReply
	}{
		{"invalid_client", jsonReply(t, http.StatusBadRequest, map[string]any{"error": "invalid_client"})},
		{"server error is retryable", rawReply(http.StatusServiceUnavailable, "secret body refresh-old-secret")},
		{"redirect not followed", rawReply(http.StatusFound, "")},
		{"network error redacted", func() (*http.Response, error) {
			return nil, errors.New("transport failure refresh-old-secret")
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := installMock(t, &mockTransport{token: tc.reply})
			_, err := Refresh(context.Background(), old)
			assertRedactedError(t, err, old.RefreshToken, "secret body")
			if errors.Is(err, ErrReauthorize) {
				t.Fatalf("expected non-reauth error, got %v", err)
			}
			m.assertCalls(t, tokenEndpoint, 1)
		})
	}

	for _, tc := range []struct {
		name    string
		refresh string
		expires any
		scope   string
	}{
		{"missing replacement refresh token", "", 3600, requestedScope},
		{"missing scope", "refresh-new", 3600, "openid"},
		{"bad expires_in", "refresh-new", "not-a-number", requestedScope},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := tokenResponseBody("access-new", tc.refresh, "", tc.expires, tc.scope)
			installMock(t, &mockTransport{token: jsonReply(t, http.StatusOK, body)})
			if _, err := Refresh(context.Background(), old); err == nil {
				t.Fatal("expected error")
			}
		})
	}

	t.Run("id token subject mismatch", func(t *testing.T) {
		idToken := makeIDToken(t, key, "kid-1", baseClaims(testClientID, "", "other-subject"))
		mockSignedTokens(t, tokenResponseBody("access-new", "refresh-new", idToken, 3600, requestedScope))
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
			m := installMock(t, &mockTransport{})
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
	m := installMock(t, &mockTransport{revocation: rawReply(http.StatusOK, "")})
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
	form := reqs[0].Form
	assertFields(t, form, map[string]string{
		"token":           old.RefreshToken,
		"token_type_hint": "refresh_token",
		"client_id":       testClientID,
	})
	if len(form) != 3 {
		t.Errorf("unexpected revocation form fields: %v", form)
	}
}

func TestRevokeErrors(t *testing.T) {
	old := Credentials{ClientID: testClientID, RefreshToken: "refresh-old-secret"}
	badRequest := map[string]any{
		"error":             "invalid_request",
		"error_description": old.RefreshToken,
	}
	for _, tc := range []struct {
		name     string
		reply    mockReply
		wantCode string
	}{
		{"non-200 redacted", jsonReply(t, http.StatusBadRequest, badRequest), "invalid_request"},
		{"server error", rawReply(http.StatusInternalServerError, old.RefreshToken), ""},
		{"redirect not followed", rawReply(http.StatusFound, ""), ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := installMock(t, &mockTransport{revocation: tc.reply})
			err := Revoke(context.Background(), old)
			assertRedactedError(t, err, old.RefreshToken)
			if tc.wantCode != "" && !strings.Contains(err.Error(), tc.wantCode) {
				t.Errorf("error should include safe error code: %v", err)
			}
			m.assertCalls(t, revocationEndpoint, 1)
		})
	}

	t.Run("invalid input", func(t *testing.T) {
		m := installMock(t, &mockTransport{})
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
		a := beginTest(t, nil)
		body := map[string]any{
			"error":             "invalid_grant",
			"error_description": "secret-code secret-verifier " + a.state + " " + a.nonce,
		}
		installMock(t, &mockTransport{token: jsonReply(t, http.StatusBadRequest, body)})
		_, err := a.Exchange(context.Background(), callback(a, "secret-code"))
		assertRedactedError(t, err, "secret-code", "secret-verifier", a.state, a.nonce, a.codeVerifier)
	})

	t.Run("oversized response rejected", func(t *testing.T) {
		reply := rawReply(http.StatusOK, strings.Repeat("a", maxResponseBytes+1))
		installMock(t, &mockTransport{token: reply})
		_, err := Refresh(context.Background(), refreshCredentials())
		if err == nil || !strings.Contains(err.Error(), "too large") {
			t.Fatalf("expected response too large error, got %v", err)
		}
	})

	t.Run("context cancellation", func(t *testing.T) {
		body := tokenResponseBody("a", "r", "", 3600, requestedScope)
		installMock(t, &mockTransport{token: jsonReply(t, http.StatusOK, body)})
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		_, err := Refresh(ctx, refreshCredentials())
		if err == nil || !errors.Is(err, context.Canceled) {
			t.Fatalf("expected context canceled error, got %v", err)
		}
	})

	t.Run("attempt string redacts secrets", func(t *testing.T) {
		a := beginTest(t, &Credentials{
			ClientID: testClientID,
			Subject:  testSubject,
			IDToken:  "secret-id-token-hint",
		})
		s := fmt.Sprintf("%v", a)
		if strings.Contains(s, "secret-id-token-hint") || strings.Contains(s, a.state) || strings.Contains(s, a.codeVerifier) {
			t.Errorf("attempt formatting leaked secrets: %s", s)
		}
	})
}

func TestJWKSResponseTooLarge(t *testing.T) {
	_, err := exchangeWithJWKS(t, rawReply(http.StatusOK, strings.Repeat(" ", maxResponseBytes+1)))
	if err == nil {
		t.Fatal("expected JWKS size error")
	}
}

func TestNoRedirectsOnTokenAndJWKS(t *testing.T) {
	redirect := rawReply(http.StatusFound, "")
	a := beginTest(t, nil)
	m := installMock(t, &mockTransport{token: redirect, jwks: redirect})
	if _, err := a.Exchange(context.Background(), callback(a, "c")); err == nil {
		t.Fatal("expected redirect error")
	}
	m.assertCalls(t, tokenEndpoint, 1)
	// Also verify JWKS redirect is not followed when token succeeds.
	m2, err := exchangeWithJWKS(t, redirect)
	if err == nil {
		t.Fatal("expected JWKS redirect error")
	}
	m2.assertCalls(t, jwksEndpoint, 1)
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
	a := beginTest(t, nil)
	m := mockSignedTokens(t, registrationTokens(t, a, requestedScope))
	if _, err := a.Exchange(context.Background(), callback(a, "secret-code")); err != nil {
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
	a := beginTest(t, nil)
	m := mockSignedTokens(t, registrationTokens(t, a, requestedScope))
	if _, err := a.Exchange(context.Background(), callback(a, "c")); err != nil {
		t.Fatal(err)
	}
	assertFields(t, m.tokenForm(t), map[string]string{"resource": "https://api.openai.com/v1"})
}

func TestTokenResponseExpiresInStringAccepted(t *testing.T) {
	a := beginTest(t, nil)
	body := registrationTokens(t, a, requestedScope)
	body["expires_in"] = "3600"
	mockSignedTokens(t, body)
	if _, err := a.Exchange(context.Background(), callback(a, "c")); err != nil {
		t.Fatal(err)
	}
}

func TestTokenResponseOversizedIDTokenRejected(t *testing.T) {
	a := beginTest(t, nil)
	body := tokenResponseBody("access", "refresh", strings.Repeat("a", maxTokenBytes+1), 3600, requestedScope)
	installMock(t, &mockTransport{token: jsonReply(t, http.StatusOK, body)})
	if _, err := a.Exchange(context.Background(), callback(a, "c")); err == nil {
		t.Fatal("expected oversized ID token error")
	}
}

func TestLargeBodyNotReadBeyondLimit(t *testing.T) {
	// Ensure readLimited handles a body much larger than the limit without
	// buffering it all.
	reply := rawReply(http.StatusOK, strings.Repeat("x", maxResponseBytes*2))
	installMock(t, &mockTransport{token: reply})
	if _, err := Refresh(context.Background(), refreshCredentials()); err == nil {
		t.Fatal("expected size error")
	}
}

func TestIDTokenMalformed(t *testing.T) {
	badTokens := []string{
		"",
		"a.b",
		"a.b.c.d",
		"....",
		base64.RawURLEncoding.EncodeToString([]byte("not-json")) + ".e30.c2ln",
	}
	for _, tok := range badTokens {
		if _, err := exchangeIDToken(t, beginTest(t, nil), tok); err == nil {
			t.Errorf("malformed token %q accepted", tok)
		}
	}
}

func TestIDTokenDuplicatePartsAndTrailingJSON(t *testing.T) {
	header := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"RS256","kid":"kid-1"} trailing`))
	payload := base64.RawURLEncoding.EncodeToString([]byte(`{"iss":"https://auth.openai.com"}`))
	if _, err := exchangeIDToken(t, beginTest(t, nil), header+"."+payload+".c2ln"); err == nil {
		t.Fatal("expected error")
	}
}

func TestRefreshIDTokenInvalidSignatureRejected(t *testing.T) {
	otherKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	idToken := makeIDToken(t, otherKey, "kid-1", baseClaims(testClientID, "", testSubject))
	mockSignedTokens(t, tokenResponseBody("access", "refresh-new", idToken, 3600, requestedScope))
	if _, err := Refresh(context.Background(), refreshCredentials()); err == nil {
		t.Fatal("expected signature error")
	}
}

func TestIDTokenEmptyEmailClaim(t *testing.T) {
	key := signingKeyForTest(t)
	a := beginTest(t, nil)
	claims := baseClaims(testClientID, a.nonce, testSubject)
	claims["email"] = ""
	claims["email_verified"] = true
	idToken := makeIDToken(t, key, "kid-1", claims)
	creds, err := exchangeIDToken(t, a, idToken)
	if err != nil {
		t.Fatal(err)
	}
	if creds.Email != "" {
		t.Errorf("empty email claim stored: %q", creds.Email)
	}
}

func TestResponseBodyNotIncludedInInvalidJSONError(t *testing.T) {
	reply := rawReply(http.StatusOK, `{"access_token":"secret-access-token"`)
	installMock(t, &mockTransport{token: reply})
	_, err := Refresh(context.Background(), refreshCredentials())
	assertRedactedError(t, err, "secret-access-token")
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
	a := beginTest(t, prev)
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
	a := beginTest(t, nil)
	reply := jsonReply(t, http.StatusOK, map[string]any{"error": "invalid_grant"})
	installMock(t, &mockTransport{token: reply})
	_, err := a.Exchange(context.Background(), callback(a, "c"))
	if err == nil || !errors.Is(err, ErrReauthorize) {
		t.Fatalf("expected ErrReauthorize, got %v", err)
	}
}

func TestRevokeErrorCodeRedactionWithUnsafeCode(t *testing.T) {
	old := Credentials{ClientID: testClientID, RefreshToken: "refresh"}
	reply := jsonReply(t, http.StatusBadRequest, map[string]any{"error": "bad code refresh"})
	installMock(t, &mockTransport{revocation: reply})
	assertRedactedError(t, Revoke(context.Background(), old), "refresh")
}

func TestRequestContextTimeoutPropagates(t *testing.T) {
	m := &mockTransport{}
	m.token = func() (*http.Response, error) {
		<-time.After(50 * time.Millisecond)
		return nil, context.DeadlineExceeded
	}
	installMock(t, m)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer cancel()
	_, err := Refresh(ctx, refreshCredentials())
	if err == nil || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected deadline exceeded, got %v", err)
	}
}

func TestResponseBodyClose(t *testing.T) {
	// Verify responses are closed by using a body that records Close.
	closed := false
	m := &mockTransport{}
	m.token = func() (*http.Response, error) {
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": {"application/json"}},
			Body:       &closeRecorder{Reader: bytes.NewReader([]byte(`{}`)), onClose: func() { closed = true }},
		}, nil
	}
	installMock(t, m)
	_, _ = Refresh(context.Background(), refreshCredentials())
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

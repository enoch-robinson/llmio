package siwc

import (
	"bytes"
	"context"
	"crypto"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"math/big"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

type idTokenClaims struct {
	Subject       string
	VerifiedEmail string
}

type jwksCacheState struct {
	mu        sync.Mutex
	keys      map[string]*rsa.PublicKey
	expiresAt time.Time
}

var jwksCache = &jwksCacheState{}

func resetJWKSCache() {
	jwksCache.mu.Lock()
	jwksCache.keys = nil
	jwksCache.expiresAt = time.Time{}
	jwksCache.mu.Unlock()
}

func verifyIDToken(ctx context.Context, raw, expectedClientID, expectedNonce string) (idTokenClaims, error) {
	if raw == "" || len(raw) > maxTokenBytes {
		return idTokenClaims{}, errors.New("siwc: invalid ID token")
	}
	parts := strings.Split(raw, ".")
	if len(parts) != 3 || parts[0] == "" || parts[1] == "" || parts[2] == "" {
		return idTokenClaims{}, errors.New("siwc: invalid ID token")
	}

	header, err := decodeJSONPart(parts[0])
	if err != nil {
		return idTokenClaims{}, errors.New("siwc: invalid ID token header")
	}
	if header == nil {
		return idTokenClaims{}, errors.New("siwc: invalid ID token header")
	}
	alg, ok := header["alg"].(string)
	if !ok || alg != "RS256" {
		return idTokenClaims{}, errors.New("siwc: unsupported ID token algorithm")
	}
	kid, ok := header["kid"].(string)
	if !ok || kid == "" || len(kid) > 512 {
		return idTokenClaims{}, errors.New("siwc: invalid ID token key id")
	}
	if _, ok := header["crit"]; ok {
		return idTokenClaims{}, errors.New("siwc: unsupported ID token header parameter")
	}

	key, err := signingKey(ctx, kid)
	if err != nil {
		return idTokenClaims{}, err
	}

	sig, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil || len(sig) == 0 {
		return idTokenClaims{}, errors.New("siwc: invalid ID token signature")
	}
	digest := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if err := rsa.VerifyPKCS1v15(key, crypto.SHA256, digest[:], sig); err != nil {
		return idTokenClaims{}, errors.New("siwc: ID token signature verification failed")
	}

	payload, err := decodeJSONPart(parts[1])
	if err != nil || payload == nil {
		return idTokenClaims{}, errors.New("siwc: invalid ID token payload")
	}
	return validateIDTokenClaims(payload, expectedClientID, expectedNonce)
}

func validateIDTokenClaims(payload map[string]any, expectedClientID, expectedNonce string) (idTokenClaims, error) {
	if expectedClientID == "" {
		return idTokenClaims{}, errors.New("siwc: missing expected client id")
	}

	iss, ok := stringClaim(payload, "iss")
	if !ok || iss != issuer {
		return idTokenClaims{}, errors.New("siwc: invalid ID token issuer")
	}

	audCount, audOK, err := audienceClaim(payload, expectedClientID)
	if err != nil || !audOK {
		return idTokenClaims{}, errors.New("siwc: invalid ID token audience")
	}
	azp, hasAzp, err := optionalStringClaim(payload, "azp")
	if err != nil {
		return idTokenClaims{}, errors.New("siwc: invalid ID token authorized party")
	}
	if hasAzp {
		if azp != expectedClientID {
			return idTokenClaims{}, errors.New("siwc: invalid ID token authorized party")
		}
	} else if audCount > 1 {
		return idTokenClaims{}, errors.New("siwc: invalid ID token authorized party")
	}

	now := time.Now().Unix()
	skew := int64(clockSkew / time.Second)

	exp, present, ok := intClaim(payload, "exp")
	if !present || !ok {
		return idTokenClaims{}, errors.New("siwc: invalid ID token expiration")
	}
	if exp <= now-skew {
		return idTokenClaims{}, errors.New("siwc: ID token expired")
	}

	iat, present, ok := intClaim(payload, "iat")
	if !present || !ok {
		return idTokenClaims{}, errors.New("siwc: invalid ID token issued-at")
	}
	if iat > now+skew {
		return idTokenClaims{}, errors.New("siwc: ID token issued in the future")
	}
	if exp <= iat {
		return idTokenClaims{}, errors.New("siwc: invalid ID token lifetime")
	}

	if nbf, present, ok := intClaim(payload, "nbf"); present {
		if !ok || nbf > now+skew {
			return idTokenClaims{}, errors.New("siwc: invalid ID token not-before")
		}
	}

	if expectedNonce != "" {
		nonce, ok := stringClaim(payload, "nonce")
		if !ok || nonce == "" || subtle.ConstantTimeCompare([]byte(nonce), []byte(expectedNonce)) != 1 {
			return idTokenClaims{}, errors.New("siwc: invalid ID token nonce")
		}
	} else if _, _, err := optionalStringClaim(payload, "nonce"); err != nil {
		return idTokenClaims{}, errors.New("siwc: invalid ID token nonce")
	}

	sub, ok := stringClaim(payload, "sub")
	if !ok || strings.TrimSpace(sub) == "" {
		return idTokenClaims{}, errors.New("siwc: invalid ID token subject")
	}

	if _, hasSid, err := optionalStringClaim(payload, "sid"); err != nil || (hasSid && strings.TrimSpace(mustString(payload, "sid")) == "") {
		return idTokenClaims{}, errors.New("siwc: invalid ID token session id")
	}

	email, hasEmail, err := optionalStringClaim(payload, "email")
	if err != nil {
		return idTokenClaims{}, errors.New("siwc: invalid ID token email")
	}
	verified := false
	if hasEmail && email != "" {
		if v, ok := payload["email_verified"]; ok {
			if b, ok := v.(bool); ok && b {
				verified = true
			}
		}
	}

	claims := idTokenClaims{Subject: sub}
	if verified {
		claims.VerifiedEmail = email
	}
	return claims, nil
}

func decodeJSONPart(part string) (map[string]any, error) {
	raw, err := base64.RawURLEncoding.DecodeString(part)
	if err != nil {
		return nil, err
	}
	if len(raw) > maxTokenBytes {
		return nil, errors.New("part too large")
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var m map[string]any
	if err := dec.Decode(&m); err != nil {
		return nil, err
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		return nil, errors.New("trailing data")
	}
	if m == nil {
		return nil, errors.New("not an object")
	}
	return m, nil
}

func stringClaim(m map[string]any, key string) (string, bool) {
	v, ok := m[key]
	if !ok {
		return "", false
	}
	s, ok := v.(string)
	return s, ok
}

func optionalStringClaim(m map[string]any, key string) (string, bool, error) {
	v, ok := m[key]
	if !ok {
		return "", false, nil
	}
	s, ok := v.(string)
	if !ok {
		return "", true, errors.New("not a string")
	}
	return s, true, nil
}

func mustString(m map[string]any, key string) string {
	s, _ := m[key].(string)
	return s
}

func intClaim(m map[string]any, key string) (int64, bool, bool) {
	v, ok := m[key]
	if !ok {
		return 0, false, false
	}
	n, ok := v.(json.Number)
	if !ok {
		return 0, true, false
	}
	i, err := strconv.ParseInt(n.String(), 10, 64)
	if err != nil {
		return 0, true, false
	}
	return i, true, true
}

func audienceClaim(m map[string]any, expectedClientID string) (int, bool, error) {
	v, ok := m["aud"]
	if !ok {
		return 0, false, errors.New("missing aud")
	}
	switch aud := v.(type) {
	case string:
		return 1, aud == expectedClientID, nil
	case []any:
		if len(aud) == 0 {
			return 0, false, errors.New("empty aud")
		}
		found := false
		for _, item := range aud {
			s, ok := item.(string)
			if !ok {
				return 0, false, errors.New("invalid aud")
			}
			if s == expectedClientID {
				found = true
			}
		}
		return len(aud), found, nil
	default:
		return 0, false, errors.New("invalid aud")
	}
}

type jwk struct {
	Kty    string   `json:"kty"`
	Kid    string   `json:"kid"`
	Use    string   `json:"use"`
	Alg    string   `json:"alg"`
	KeyOps []string `json:"key_ops"`
	N      string   `json:"n"`
	E      string   `json:"e"`
}

type jwksDocument struct {
	Keys []jwk `json:"keys"`
}

func signingKey(ctx context.Context, kid string) (*rsa.PublicKey, error) {
	now := time.Now()
	jwksCache.mu.Lock()
	if jwksCache.keys != nil && now.Before(jwksCache.expiresAt) {
		if key, ok := jwksCache.keys[kid]; ok {
			jwksCache.mu.Unlock()
			return key, nil
		}
	}
	jwksCache.mu.Unlock()

	key, err := fetchSigningKey(ctx, kid)
	if err != nil {
		return nil, err
	}

	jwksCache.mu.Lock()
	if jwksCache.keys == nil || !time.Now().Before(jwksCache.expiresAt) {
		jwksCache.keys = make(map[string]*rsa.PublicKey)
	}
	jwksCache.keys[kid] = key
	jwksCache.expiresAt = time.Now().Add(jwksCacheTTL)
	jwksCache.mu.Unlock()
	return key, nil
}

func fetchSigningKey(ctx context.Context, kid string) (*rsa.PublicKey, error) {
	status, body, err := getEndpoint(ctx, jwksEndpoint, jwksRequestTimeout)
	if err != nil {
		return nil, err
	}
	if status != http.StatusOK {
		return nil, errors.New("siwc: JWKS endpoint returned HTTP " + strconv.Itoa(status))
	}
	var doc jwksDocument
	if err := json.Unmarshal(body, &doc); err != nil {
		return nil, errors.New("siwc: invalid JWKS response")
	}
	var matches []jwk
	for _, k := range doc.Keys {
		if k.Kid == kid {
			matches = append(matches, k)
		}
	}
	if len(matches) != 1 {
		return nil, errors.New("siwc: unknown or ambiguous signing key")
	}
	return parseRSAJWK(matches[0])
}

func parseRSAJWK(k jwk) (*rsa.PublicKey, error) {
	if k.Kty != "RSA" {
		return nil, errors.New("siwc: invalid signing key type")
	}
	if k.Use != "" && k.Use != "sig" {
		return nil, errors.New("siwc: invalid signing key use")
	}
	if k.Alg != "" && k.Alg != "RS256" {
		return nil, errors.New("siwc: invalid signing key algorithm")
	}
	if k.KeyOps != nil {
		hasVerify := false
		for _, op := range k.KeyOps {
			if op == "verify" {
				hasVerify = true
				break
			}
		}
		if !hasVerify {
			return nil, errors.New("siwc: invalid signing key operations")
		}
	}
	if k.N == "" || k.E == "" {
		return nil, errors.New("siwc: invalid signing key parameters")
	}
	nb, err := base64.RawURLEncoding.DecodeString(k.N)
	if err != nil || len(nb) == 0 {
		return nil, errors.New("siwc: invalid signing key modulus")
	}
	eb, err := base64.RawURLEncoding.DecodeString(k.E)
	if err != nil || len(eb) == 0 {
		return nil, errors.New("siwc: invalid signing key exponent")
	}
	n := new(big.Int).SetBytes(nb)
	e := new(big.Int).SetBytes(eb)
	if n.BitLen() < 2048 {
		return nil, errors.New("siwc: signing key is too small")
	}
	if !e.IsInt64() {
		return nil, errors.New("siwc: invalid signing key exponent")
	}
	e64 := e.Int64()
	if e64 < 3 || e64 > (1<<31)-1 || e64%2 == 0 {
		return nil, errors.New("siwc: invalid signing key exponent")
	}
	return &rsa.PublicKey{N: n, E: int(e64)}, nil
}

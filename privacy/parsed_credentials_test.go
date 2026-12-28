package privacy

import (
	"crypto/ed25519"
	"crypto/x509"
	"encoding/base64"
	encodingpem "encoding/pem"
	"reflect"
	"strings"
	"testing"
)

type parsedCredentialHit struct {
	kind, rule, raw string
}

func checkParsedCredentials(t *testing.T, text, key string, want ...parsedCredentialHit) {
	t.Helper()
	var got []parsedCredentialHit
	parser := credentialParser{emit: func(kind, rule string, start, end int) {
		if start < 0 || end <= start || end > len(text) {
			t.Fatalf("invalid span [%d,%d)", start, end)
		}
		got = append(got, parsedCredentialHit{kind, rule, text[start:end]})
	}}
	parser.credentials(text, key)
	if !reflect.DeepEqual(got, want) {
		t.Errorf("%q key=%q: got %v, want %v", text, key, got, want)
	}
}

func TestParsedCredentialFields(t *testing.T) {
	checkParsedCredentials(t, "a", "api_key", parsedCredentialHit{"API_KEY", "structured_field", "a"})
	checkParsedCredentials(t, ` [{"说明":"值","api\u005fkey" : "a\"b","api_key":"二","nested":[{"password":"p\u0031"}],"token":null,"secret":false,"authorization":"Bearer abc"}] `, "",
		parsedCredentialHit{"API_KEY", "structured_field", `a\"b`},
		parsedCredentialHit{"API_KEY", "structured_field", "二"},
		parsedCredentialHit{"SECRET", "structured_field", `p\u0031`},
		parsedCredentialHit{"SECRET", "structured_field", "Bearer abc"},
		parsedCredentialHit{"TOKEN", "http_auth", "abc"})
	checkParsedCredentials(t, `{"secret":"x","token":"y"}`, "",
		parsedCredentialHit{"SECRET", "structured_field", "x"},
		parsedCredentialHit{"SECRET", "structured_field", "y"})
	for _, key := range []string{"密码", "口令", "密碼", "パスワード", "비밀번호", "passwd", "pwd", "passphrase", "token", "client-secret", "access_token"} {
		checkParsedCredentials(t, "x", key, parsedCredentialHit{"SECRET", "structured_field", "x"})
	}
	checkParsedCredentials(t, "x", "db_password", parsedCredentialHit{"DB_PASSWORD", "structured_field", "x"})
	checkParsedCredentials(t, "Basic dTpw", "Authorization",
		parsedCredentialHit{"SECRET", "structured_field", "Basic dTpw"},
		parsedCredentialHit{"TOKEN", "http_auth", "dTpw"})
	checkParsedCredentials(t, `{"authorization":"Bearer\u0020a\/b\u003d\t"}`, "",
		parsedCredentialHit{"SECRET", "structured_field", `Bearer\u0020a\/b\u003d\t`},
		parsedCredentialHit{"TOKEN", "http_auth", `a\/b\u003d`})
	for _, key := range []string{"foo.api_key", "my_password", "token_count", " secret", "authorization_status"} {
		checkParsedCredentials(t, "abc", key)
	}
	for _, raw := range []string{`{"api_key":"x"} trailing`, `{"api_key":"x"`, `{"not_token":"abc","password_hint":"abc","secret":"","api_key":["x"]}`} {
		checkParsedCredentials(t, raw, "")
	}
}

func TestParsedCredentialHTTP(t *testing.T) {
	checkParsedCredentials(t, "GET / HTTP/1.1\r\nHost: example.test\r\nAuthorization:\tBeArEr  a.b~+/== \r\nProxy-Authorization: Basic dTpw\r\n\r\n", "",
		parsedCredentialHit{"TOKEN", "http_auth", "a.b~+/=="},
		parsedCredentialHit{"TOKEN", "http_auth", "dTpw"})
	for _, raw := range []string{"Authorization : Bearer abc", "Authorization: Bearer ==", "Authorization: Basic YWJj", "Authorization: Bearer abc tail", "Authorization: Bearer a=b", "X-Auth: Bearer xyz", "Bearer abc", "see Authorization: Bearer abc"} {
		checkParsedCredentials(t, raw, "")
	}
}

func TestParsedCredentialHTTPApiKey(t *testing.T) {
	checkParsedCredentials(t, "GET / HTTP/1.1\r\nAuthorization:\tApIkEy  a-b.c_~+/== \t\r\n", "",
		parsedCredentialHit{"SECRET", "http_auth", "ApIkEy  a-b.c_~+/=="},
		parsedCredentialHit{"API_KEY", "http_auth", "a-b.c_~+/=="})
	checkParsedCredentials(t, "ApiKey abc", "Authorization",
		parsedCredentialHit{"SECRET", "structured_field", "ApiKey abc"},
		parsedCredentialHit{"API_KEY", "http_auth", "abc"})
	checkParsedCredentials(t, `{"authorization":" ApiKey\u0020a\/b\u003d\t"}`, "",
		parsedCredentialHit{"SECRET", "structured_field", ` ApiKey\u0020a\/b\u003d\t`},
		parsedCredentialHit{"API_KEY", "http_auth", `a\/b\u003d`})
	for _, value := range []string{"ApiKey", "ApiKey   ", "ApiKey ==", "ApiKey a=b", "ApiKey abc tail", "ApiKey abc,def", "ApiKey\tabc", "ApiKey abc:123"} {
		checkParsedCredentials(t, "Authorization: "+value, "")
		checkParsedCredentials(t, value, "authorization", parsedCredentialHit{"SECRET", "structured_field", value})
	}
}

func TestParsedCredentialURL(t *testing.T) {
	checkParsedCredentials(t, "https://alice@example.test/path", "")
	checkParsedCredentials(t, "git+ssh://git@example.test/project", "")
	checkParsedCredentials(t, "https://alice:p%40ss@example.test/path", "",
		parsedCredentialHit{"PASSWORD", "url_credential", "p%40ss"})
	checkParsedCredentials(t, "说明\n  postgres://us%40er:p%3ass%2F@[::1]:5432/库?%61pi_key=a%2fb+z&token=t==&token=%41#?password=ignore", "",
		parsedCredentialHit{"PASSWORD", "url_credential", "p%3ass%2F"},
		parsedCredentialHit{"API_KEY", "url_credential", "a%2fb+z"},
		parsedCredentialHit{"TOKEN", "url_credential", "t=="},
		parsedCredentialHit{"TOKEN", "url_credential", "%41"})
	for _, raw := range []string{"?token=abc", "https://example.test/?not_token=x&password=%zz", "see https://example.test/?token=x", "https:///?token=x"} {
		checkParsedCredentials(t, raw, "")
	}
}

func TestParsedCredentialJWT(t *testing.T) {
	encode := func(s string) string { return base64.RawURLEncoding.EncodeToString([]byte(s)) }
	header, payload := encode(`{ "alg":"HS256"}`), encode(`{"sub":"demo"}`)
	raw := header + "." + payload + ".YWJj"
	checkParsedCredentials(t, raw, "", parsedCredentialHit{"TOKEN", "jwt_structure", raw})
	checkParsedCredentials(t, raw+".YWJj", "")
	checkParsedCredentials(t, strings.Repeat("the quick brown fox jumps over the lazy dog. ", 1456), "")
	for _, newline := range []string{"\r", "\n"} {
		if parsedJWT(raw + newline + "YWJj") {
			t.Error("accepted a line break inside the signature")
		}
	}
	for _, v := range []string{"eyJ123456789.abc.xyz", encode(`{}`) + "." + payload + ".YWJj", header + "." + encode(`[]`) + ".YWJj", raw + ".", raw + "!", "example " + raw} {
		checkParsedCredentials(t, v, "")
	}
}

func TestParsedCredentialPEM(t *testing.T) {
	der, err := x509.MarshalPKCS8PrivateKey(ed25519.NewKeyFromSeed(make([]byte, ed25519.SeedSize)))
	if err != nil {
		t.Fatal(err)
	}
	block := string(encodingpem.EncodeToMemory(&encodingpem.Block{Type: "PRIVATE KEY", Bytes: der}))
	checkParsedCredentials(t, "前\n"+block+"后", "", parsedCredentialHit{"PRIVATE_KEY", "private_key", strings.TrimSuffix(block, "\n")})
	checkParsedCredentials(t, "-----BEGIN PRIVATE KEY-----\nYWJj\n-----END PRIVATE KEY-----", "")
}

func TestParsedCredentialBuildOutput(t *testing.T) {
	for _, raw := range []string{
		"-rw-r--r-- 1 user staff 42 Jun 12 09:10 xtask-clippy-7.log",
		"/build/xtask-compile-8.log", "task-package-12.log", "xtask-integration-103.log",
		"// Test fixtures (synthetic bearer identities\n// only) are local.",
		"Fixtures ( Mock\tBEARER  Identity )", "// TEST  bearer credentials",
		"# synthetic bearer TOKENS", "/* mock bearer identities */",
		"sk-aB12cd34", "api_key=xtask-compile-8.log", "password is abc", "curl --oauth2-bearer identities",
	} {
		checkParsedCredentials(t, raw, "content")
	}
}

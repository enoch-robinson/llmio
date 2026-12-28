package privacy

import (
	"bytes"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	encodingpem "encoding/pem"
	"net/url"
	"strings"
	"unicode/utf8"
)

type credentialEmitter = func(kind, rule string, start, end int)

// Scope controls recognition. Only a grammar that decoded an escaped
// literal can attest its source for alias propagation.
type credentialParser struct {
	emit    credentialEmitter
	focused bool
	source  *literalSource
}

func (p credentialParser) literalSink(source literalSource) credentialEmitter {
	if p.source == nil {
		return p.emit
	}
	return func(kind, rule string, start, end int) {
		*p.source = source
		p.emit(kind, rule, start, end)
		*p.source = literalNone
	}
}

// key is a decoded field name, never a path or a fragment of surrounding text.
func (p credentialParser) credentials(text, key string) {
	if text == "" || p.emit == nil {
		return
	}
	if emitCredentialField(text, text, key, 0, p.focused, p.emit) {
		return
	}
	doc := strings.TrimSpace(text)
	if doc == "" {
		return
	}
	if doc[0] == '{' || doc[0] == '[' {
		if utf8.ValidString(text) && json.Valid([]byte(text)) {
			parseCredentialJSON(text, p.focused, p.literalSink(literalJSON))
		}
		return
	}

	parseCredentialRecords(text, p.focused, p.emit)
}

// Only complete protocol records, not substrings of arbitrary prose.
func parseCredentialRecords(text string, focused bool, emit credentialEmitter) {
	begin := -1
	var label string
	for pos := 0; pos < len(text); {
		line, _, _ := strings.Cut(text[pos:], "\n")
		start := pos
		pos += len(line) + 1
		line = strings.TrimSuffix(line, "\r")
		if keyLabel := privateKeyLabel(line); keyLabel != "" {
			begin, label = start, keyLabel
			continue
		}
		if begin >= 0 && line == "-----END "+label+"-----" {
			end := start + len(line)
			if end-begin <= 64<<10 && parsedPrivateKey(text[begin:end], label) {
				emit("PRIVATE_KEY", "private_key", begin, end)
			}
			begin = -1
			continue
		}
		if len(line) > 64<<10 {
			continue
		}
		name, value, ok := strings.Cut(line, ":")
		if ok && (strings.EqualFold(name, "Authorization") || strings.EqualFold(name, "Proxy-Authorization")) {
			emitHTTPAuth(value, start+len(name)+1, false, emit)
			continue
		}
		raw := strings.Trim(line, " \t")
		if raw == "" {
			continue
		}
		start += len(line) - len(strings.TrimLeft(line, " \t"))
		if ok {
			parseCredentialURL(raw, start, focused, emit)
		} else if parsedJWT(raw) {
			emit("TOKEN", "jwt_structure", start, start+len(raw))
		}
	}
}

func credentialSchema(name string) string {
	switch strings.ToLower(name) {
	case "api_key", "api-key", "apikey", "api key", `api\_key`, "x-api-key":
		return "API_KEY"
	case "db_password":
		return "DB_PASSWORD"
	case "password", "passwd", "pwd", "passphrase", "db_pass", "db-pass", "dbpass",
		"密码", "密碼", "登录密码", "登入密碼", "口令", "パスワード", "비밀번호",
		"wachtwoord", "passwort", "contraseña", "mot de passe",
		"token", "access_token", "access-token", "accesstoken", "access token", "refresh_token", "id_token",
		"secret", "client_secret", "client-secret", "clientsecret", "client secret", "api_secret", "api-secret", "apisecret",
		"secret_key", "secret-key", "secretkey", "access_key", "access-key", "accesskey", "access_key_secret",
		"authorization", "proxy-authorization", "credential", "mnemonic", "seed", "private-key",
		"cvv", "cvc", "cvv2", "cvc2", "passcode", "access_code", "access-code", "accesscode", "access code":
		return "SECRET"
	case "private_key", "privatekey":
		return "PRIVATE_KEY"
	}
	return ""
}

// Generic names describe many non-credential values (for instance, parser
// tokens or random seeds). Scope is a property of the parsed field, never
// of the literal. A complete protocol record is independent evidence.
func ambiguousCredential(name string) bool {
	switch strings.ToLower(name) {
	case "token", "seed", "secret", "credential", "pwd", "mnemonic":
		return true
	}
	return false
}

func emitCredentialField(raw, decoded, key string, start int, focused bool, emit credentialEmitter) bool {
	kind := credentialSchema(key)
	if raw == "" || kind == "" || focused && ambiguousCredential(key) {
		return false
	}
	emit(kind, "structured_field", start, start+len(raw))
	// Preserve the field policy and separately identify the payload for
	// copy protection before the caller merges overlapping spans.
	if strings.EqualFold(key, "authorization") || strings.EqualFold(key, "proxy-authorization") {
		emitHTTPAuth(decoded, 0, true, literalOffsets(raw, decoded, start, emit))
	}
	return true
}

// The entire document has already passed json.Valid. Token offsets preserve
// escapes and duplicate members; decoding into a map would lose both.
func parseCredentialJSON(text string, focused bool, emit credentialEmitter) {
	d := json.NewDecoder(strings.NewReader(text))
	d.UseNumber()
	var stack []json.Delim
	for {
		start := int(d.InputOffset())
		token, err := d.Token()
		if err != nil {
			return
		}
		var key string
		if len(stack) > 0 && stack[len(stack)-1] == '{' && token != json.Delim('}') {
			var ok bool
			key, ok = token.(string)
			if !ok {
				return
			}
			start = int(d.InputOffset())
			token, err = d.Token()
			if err != nil {
				return
			}
		}
		if decoded, ok := token.(string); ok {
			end := int(d.InputOffset()) - 1
			for text[start] != '"' {
				start++
			}
			raw := text[start+1 : end]
			if !emitCredentialField(raw, decoded, key, start+1, focused, emit) && focused {
				parseLiteralRecords(raw, decoded, start+1, emit)
			}
		}
		if delim, ok := token.(json.Delim); ok {
			switch delim {
			case '{', '[':
				stack = append(stack, delim)
			default:
				stack = stack[:len(stack)-1]
			}
		}
	}
}

func parseLiteralRecords(raw, decoded string, offset int, emit credentialEmitter) {
	// Nested protocol records are only parsed in focused scope.
	parseCredentialRecords(decoded, true, literalOffsets(raw, decoded, offset, emit))
}

// Both structured authorization payloads and nested records report decoded
// byte ranges. Always pass their original, escaped spans to the policy.
func literalOffsets(raw, decoded string, offset int, emit credentialEmitter) credentialEmitter {
	// Record offsets are monotone, except for a payload inside a complete
	// ApiKey header. Map from the start of the last span, not its end.
	var source, pos int
	advance := func(i, j, target int) int {
		for j < target {
			if raw[i] != '\\' {
				i++
				j++
				continue
			}
			switch raw[i+1] {
			case 'u', 'U':
				_, n := utf8.DecodeRuneInString(decoded[j:])
				if raw[i+1] == 'U' {
					i += 10
				} else if n == 4 {
					i += 12 // JSON surrogate pair
				} else {
					i += 6
				}
				j += n
			case 'x', '0', '1', '2', '3':
				i += 4
				j++
			default:
				i += 2
				j++
			}
		}
		return i
	}
	return func(kind, rule string, a, b int) {
		if raw != decoded {
			if a < pos {
				source, pos = 0, 0
			}
			source, pos = advance(source, pos, a), a
			a, b = source, advance(source, pos, b)
		}
		emit(kind, rule, offset+a, offset+b)
	}
}

func emitHTTPAuth(value string, offset int, structured bool, emit credentialEmitter) bool {
	v := strings.Trim(value, " \t")
	scheme, rest, ok := strings.Cut(v, " ")
	payload := strings.TrimLeft(rest, " ")
	if !ok || payload == "" || len(payload) > 64<<10 {
		return false
	}
	apiKey := len(scheme) == 6 && strings.EqualFold(scheme, "ApiKey")
	switch {
	case apiKey, len(scheme) == 6 && strings.EqualFold(scheme, "Bearer"):
		body := strings.TrimRight(payload, "=")
		if body == "" {
			return false
		}
		for i := range len(body) {
			c := body[i]
			if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.IndexByte("-._~+/", c) >= 0) {
				return false
			}
		}
	case len(scheme) == 5 && strings.EqualFold(scheme, "Basic"):
		if strings.ContainsAny(payload, "\r\n") {
			return false
		}
		data, err := base64.StdEncoding.Strict().DecodeString(payload)
		if err != nil || bytes.IndexByte(data, ':') < 0 {
			return false
		}
		for _, c := range data {
			if c < 32 || c == 127 {
				return false
			}
		}
	default:
		return false
	}
	end := offset + len(strings.TrimRight(value, " \t"))
	kind := "TOKEN"
	if apiKey {
		kind = "API_KEY"
		// Structured authorization fields already emitted a whole-value SECRET.
		if !structured {
			emit("SECRET", "http_auth", end-len(v), end)
		}
	}
	emit(kind, "http_auth", end-len(payload), end)
	return true
}

func privateKeyLabel(line string) string {
	switch line {
	case "-----BEGIN PRIVATE KEY-----", "-----BEGIN RSA PRIVATE KEY-----", "-----BEGIN EC PRIVATE KEY-----":
		return line[11 : len(line)-5]
	}
	return ""
}

func parseCredentialURL(raw string, offset int, focused bool, emit credentialEmitter) {
	if focused {
		parseURLComponents(raw, offset, seedProtocol, emit)
		return
	}
	parseURLComponents(raw, offset, nil, emit)
}

// A rendering seed is not a credential by name. Preserve whole-value URL
// protection for an independently valid record, without following seed chains.
func seedProtocol(value string) bool {
	if parsedJWT(value) {
		return true
	}
	name, payload, ok := strings.Cut(value, ":")
	if !ok {
		first, _, _ := strings.Cut(value, "\n")
		label := privateKeyLabel(strings.TrimSuffix(first, "\r"))
		return label != "" && parsedPrivateKey(value, label)
	}
	found := false
	record := func(string, string, int, int) { found = true }
	if strings.EqualFold(name, "Authorization") || strings.EqualFold(name, "Proxy-Authorization") {
		return emitHTTPAuth(payload, 0, false, record)
	}
	parseURLComponents(value, 0, func(string) bool { return false }, record)
	return found
}

func parseURLComponents(raw string, offset int, acceptSeed func(string) bool, emit credentialEmitter) {
	if strings.ContainsAny(raw, " \t\r\n") {
		return
	}
	u, err := url.Parse(raw)
	if err != nil || !u.IsAbs() || u.Hostname() == "" {
		return
	}
	// Split the original authority and query, never u.String() or User.String().
	beforeFragment, _, _ := strings.Cut(raw, "#")
	main, query, _ := strings.Cut(beforeFragment, "?")
	if u.User != nil {
		authority, _, _ := strings.Cut(main[len(u.Scheme)+3:], "/")
		at := strings.LastIndexByte(authority, '@')
		if at >= 0 {
			userinfo := authority[:at]
			colon := strings.IndexByte(userinfo, ':')
			base := offset + len(u.Scheme) + 3
			if colon >= 0 && colon+1 < at {
				emit("PASSWORD", "url_credential", base+colon+1, base+at)
			}
		}
	}
	pos := offset + len(main) + 1
	for part := range strings.SplitSeq(query, "&") {
		name, value, ok := strings.Cut(part, "=")
		start := pos + len(name) + 1
		pos += len(part) + 1
		if !ok || value == "" || strings.IndexByte(part, ';') >= 0 {
			continue
		}
		field, err := url.QueryUnescape(name)
		if err != nil {
			continue
		}
		if kind := credentialSchema(field); kind != "" {
			switch strings.ToLower(field) {
			case "password", "passwd", "pwd", "passphrase":
				kind = "PASSWORD"
			case "token", "access_token", "refresh_token", "id_token":
				kind = "TOKEN"
			}
			decoded, err := url.QueryUnescape(value)
			if err == nil && (acceptSeed == nil || !strings.EqualFold(field, "seed") || acceptSeed(decoded)) {
				emit(kind, "url_credential", start, start+len(value))
			}
		}
	}
}

// Structural recognition only: no assertion about signature authenticity.
func parsedJWT(raw string) bool {
	h, rest, ok := strings.Cut(raw, ".")
	p, s, complete := strings.Cut(rest, ".")
	if !ok || !complete || s == "" || strings.IndexByte(s, '.') >= 0 {
		return false
	}
	if strings.IndexByte(raw, '\r') >= 0 || strings.IndexByte(raw, '\n') >= 0 {
		return false
	}
	enc := base64.RawURLEncoding.Strict()
	header, err := enc.DecodeString(h)
	if err != nil || !utf8.Valid(header) {
		return false
	}
	var fields map[string]json.RawMessage
	var alg string
	if json.Unmarshal(header, &fields) != nil || json.Unmarshal(fields["alg"], &alg) != nil || strings.TrimSpace(alg) == "" || alg == "none" {
		return false
	}
	payload, err := enc.DecodeString(p)
	var claims map[string]json.RawMessage
	if err != nil || !utf8.Valid(payload) || json.Unmarshal(payload, &claims) != nil || claims == nil {
		return false
	}
	_, err = enc.DecodeString(s)
	return err == nil
}

func parsedPrivateKey(raw, label string) bool {
	block, rest := encodingpem.Decode([]byte(raw))
	if block == nil || len(rest) != 0 || block.Type != label {
		return false
	}
	var err error
	switch label {
	case "PRIVATE KEY":
		_, err = x509.ParsePKCS8PrivateKey(block.Bytes)
	case "RSA PRIVATE KEY":
		_, err = x509.ParsePKCS1PrivateKey(block.Bytes)
	case "EC PRIVATE KEY":
		_, err = x509.ParseECPrivateKey(block.Bytes)
	default:
		return false
	}
	return err == nil
}

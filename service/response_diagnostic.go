package service

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/atopos31/llmio/models"
	"github.com/tidwall/gjson"
)

const (
	responseHistoryTTL      = 10 * time.Minute
	responseHistoryLimit    = 1024
	responseDiagnosticLimit = 2 << 20
)

type sessionOrigins struct {
	custom   map[string]string
	fallback bool
}

func (o *sessionOrigins) record(name, source string, fallback bool) {
	for _, key := range sessionHeaderKeys {
		if !strings.EqualFold(name, key) {
			continue
		}
		if o.custom == nil {
			o.custom = make(map[string]string)
		}

		o.custom[key] = source
		o.fallback = o.fallback || fallback
		return
	}
}

func (o sessionOrigins) describe(header http.Header, d *models.ResponsesDiagnostic) fingerprint {
	d.SessionSource = "none"
	d.RandomFallback = o.fallback
	var values []string
	for _, key := range sessionHeaderKeys {
		for _, value := range header.Values(key) {
			value = strings.TrimSpace(value)
			if value == "" {
				continue
			}
			values = append(values, key, value)
			source := o.custom[key]
			if source == "" {
				source = "header"
			}
			if !d.SessionHeaderPresent {
				d.SessionSource = source
			} else if source != d.SessionSource {
				d.SessionSource = "mixed"
			}
			d.SessionHeaderPresent = true
		}
	}
	if len(values) == 0 {
		return fingerprint{}
	}
	return fingerprintOf(values...)
}

type fingerprint [sha256.Size]byte

var diagnosticSecret = sync.OnceValue(func() []byte {
	key := make([]byte, 32)
	rand.Read(key)
	return key
})

func fingerprintOf(values ...string) fingerprint {
	h := hmac.New(sha256.New, diagnosticSecret())
	var size [8]byte
	for _, s := range values {
		binary.BigEndian.PutUint64(size[:], uint64(len(s)))
		h.Write(size[:])
		h.Write(stringToBytes(s))
	}
	return fingerprint(h.Sum(nil))
}

func compareFingerprints(before, after fingerprint) string {
	if before != after {
		return "different"
	}
	if before == (fingerprint{}) {
		return "absent"
	}
	return "same"
}

func promptKey(body gjson.Result) (fingerprint, *bool) {
	key := body.Get("prompt_cache_key")
	if key.Type == gjson.Null {
		return fingerprint{}, new(false)
	}
	if key.Type != gjson.String || strings.TrimSpace(key.Str) == "" {
		return fingerprint{}, nil
	}
	return fingerprintOf(key.Str), new(true)
}

func responseField(body gjson.Result, key string) fingerprint {
	field := body.Get(key)
	if field.Type == gjson.Null {
		return fingerprint{}
	}
	return fingerprintOf(field.Raw)
}

type inputSignature struct {
	digest fingerprint
	items  int
}

func signInput(input gjson.Result, limit int) inputSignature {
	if input.Type == gjson.String {
		return inputSignature{fingerprintOf(input.Raw), 1}
	}
	if !input.IsArray() {
		return inputSignature{}
	}
	h := hmac.New(sha256.New, diagnosticSecret())
	count := 0
	input.ForEach(func(_, item gjson.Result) bool {
		if count == limit {
			return false
		}
		if count >= 5000 || (!item.IsObject() && item.Type != gjson.String) {
			count = -1
			return false
		}
		h.Write(stringToBytes(item.Raw))
		h.Write([]byte{0})
		count++
		return true
	})
	if count < 0 {
		return inputSignature{}
	}
	return inputSignature{fingerprint(h.Sum(nil)), count}
}

func (sig inputSignature) compare(next inputSignature, input gjson.Result) string {
	if sig.digest == (fingerprint{}) || next.digest == (fingerprint{}) {
		return "unknown"
	}
	if sig == next {
		return "same"
	}
	if sig.items < next.items && sig == signInput(input, sig.items) {
		return "append"
	}
	return "different"
}

type responseSnapshot struct {
	key, header, tools, instructions, reasoning fingerprint
	keyInvalid, skipped                         bool
	input                                       inputSignature
	sent                                        time.Time
}

type responseHistoryEntry struct {
	responseSnapshot
	expiry *time.Timer
}

type responseHistory struct {
	mu      sync.Mutex
	entries map[fingerprint]*responseHistoryEntry
}

var outboundHistory = responseHistory{entries: make(map[fingerprint]*responseHistoryEntry)}

func (h *responseHistory) exchange(scope fingerprint, next responseSnapshot) (responseSnapshot, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	var prev responseSnapshot
	if current := h.entries[scope]; current != nil {
		if !next.sent.After(current.sent) {
			return prev, false
		}
		prev = current.responseSnapshot
		current.expiry.Stop()
	} else if len(h.entries) >= responseHistoryLimit {
		for k, entry := range h.entries {
			entry.expiry.Stop()
			delete(h.entries, k)
			break
		}
	}
	entry := &responseHistoryEntry{responseSnapshot: next}
	h.entries[scope] = entry
	entry.expiry = time.AfterFunc(time.Until(next.sent.Add(responseHistoryTTL)), func() {
		h.mu.Lock()
		defer h.mu.Unlock()
		if h.entries[scope] == entry {
			delete(h.entries, scope)
		}
	})
	return prev, !prev.skipped && !prev.sent.IsZero() && next.sent.Sub(prev.sent) < responseHistoryTTL
}

func (a *chatAttempt) responsesDiagnostic(source, headers http.Header, origins sessionOrigins, sent time.Time) *models.ResponsesDiagnostic {
	d := &models.ResponsesDiagnostic{}
	header := origins.describe(headers, d)
	session, sourceKind := explicitSession(source, a.SessionID)
	compare := a.log.AuthKeyID != 0 && strings.TrimSpace(session) != "" && time.Since(sent) < responseHistoryTTL
	var scope fingerprint
	if compare {
		scope = fingerprintOf(strconv.FormatUint(uint64(a.log.AuthKeyID), 10),
			strconv.FormatUint(uint64(a.id), 10), strconv.FormatUint(uint64(a.link.ProviderID), 10),
			a.Model, a.link.ProviderModel, sourceKind, session)
	}
	if len(a.raw) > responseDiagnosticLimit || len(a.body) > responseDiagnosticLimit || !gjson.ValidBytes(a.body) {
		if compare {
			outboundHistory.exchange(scope, responseSnapshot{sent: sent, skipped: true})
		}
		return d
	}
	body := gjson.Parse(bytesToString(a.body))
	in, present := promptKey(gjson.Parse(bytesToString(a.raw)))
	out, upstream := promptKey(body)
	d.KeyPresent, d.UpstreamKeyPresent = present, upstream
	if present != nil && upstream != nil {
		d.KeyChanged = new(in != out)
	}
	if !compare {
		return d
	}
	input := body.Get("input")
	next := responseSnapshot{
		key: out, keyInvalid: upstream == nil, header: header, sent: sent,
		tools: responseField(body, "tools"), instructions: responseField(body, "instructions"), reasoning: responseField(body, "reasoning"),
		input: signInput(input, -1),
	}
	prev, ok := outboundHistory.exchange(scope, next)
	if !ok {
		return d
	}
	d.PreviousKey = compareFingerprints(prev.key, next.key)
	if prev.keyInvalid || next.keyInvalid {
		d.PreviousKey = "unknown"
	}
	d.PreviousHeader = compareFingerprints(prev.header, next.header)
	d.Tools = compareFingerprints(prev.tools, next.tools)
	d.Instructions = compareFingerprints(prev.instructions, next.instructions)
	d.Reasoning = compareFingerprints(prev.reasoning, next.reasoning)
	d.History = prev.input.compare(next.input, input)
	return d
}

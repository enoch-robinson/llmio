package privacy

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/atopos31/llmio/consts"
)

// AuditSettings is independent of IO retention. A missing level is counts only.
type AuditSettings struct {
	OriginalHours int    `json:"original_hours,omitempty"`
	Level         string `json:"level,omitempty"`
	Days          int    `json:"days,omitempty"`
	Limit         int    `json:"limit,omitempty"`
	Context       int    `json:"context,omitempty"`
	Separate      bool   `json:"separate,omitempty"`
}

func (a *AuditSettings) normalize(days int) error {
	if a.Level != "" && a.Level != "counts" && a.Level != "details" && a.Level != "context" && a.Level != "original" {
		return errors.New("invalid privacy audit level")
	}
	if a.OriginalHours < 0 || a.OriginalHours > 168 {
		return errors.New("invalid original retention")
	}
	if a.OriginalHours == 0 {
		a.OriginalHours = 24
	}
	if a.Days < 0 || a.Days > 365 || a.Limit < 0 || a.Limit > 100 || a.Context < 0 || a.Context > 80 {
		return errors.New("invalid privacy audit limits")
	}
	if a.Days == 0 {
		a.Days = 7
	}
	a.Days = min(days, a.Days)
	if a.Limit == 0 {
		a.Limit = 32
	}
	if a.Context == 0 {
		a.Context = 24
	}
	return nil
}

func (a AuditSettings) enabled() bool {
	return a.Level == "details" || a.Level == "context" || a.Level == "original"
}

type auditHit struct {
	Score           int      `json:"score,omitempty"`
	Evidence        []string `json:"evidence,omitempty"`
	why             evidence
	FieldIndex      int    `json:"field_index"` // keep distinct fields separate even when their names are hidden
	DetectorVersion string `json:"detector_version"`
	MatchBasis      string `json:"match_basis,omitempty"`
	ContextType     string `json:"context_type,omitempty"`
	Role            string `json:"role,omitempty"`
	Kind            string `json:"kind"`
	Rule            string `json:"rule"`
	Policy          string `json:"policy"`
	Action          string `json:"action"`
	Path            string `json:"path"`
	Offset          int    `json:"offset"`
	Value           int    `json:"value"`
	Preview         string `json:"preview"`
	Context         string `json:"context,omitempty"`
	Count           int    `json:"count"`
}

// OriginalMatch never enters the public audit projection.
type OriginalMatch struct {
	Before    string `json:"before"`
	Match     string `json:"match"`
	After     string `json:"after"`
	Truncated bool   `json:"truncated,omitempty"`
}

type auditTrail struct {
	originals     []OriginalMatch
	originalBytes int
	hits          []auditHit
	// Never persist fingerprints or correlate values across requests.
	values map[[32]byte]int
}

// TakeOriginals transfers only bounded snippets to the encryption step.
func (p *Plan) TakeOriginals() ([]OriginalMatch, time.Duration) {
	if p.trail == nil || len(p.trail.originals) == 0 {
		return nil, 0
	}
	items := p.trail.originals
	p.trail.originals = nil
	return items, time.Duration(p.audit.OriginalHours) * time.Hour
}

func (p *Plan) AuditDetails(now time.Time) (json.RawMessage, *time.Time) {
	if p.trail == nil {
		return nil, nil
	}
	data, _ := json.Marshal(p.trail.hits)
	return data, new(now.AddDate(0, 0, p.audit.Days))
}

// Only protocol field names and actual array positions may enter the audit.
// User-controlled keys can themselves be credentials.
func auditChild(parent, key string, index bool) string {
	if len(parent) > 200 {
		return parent
	}
	if !index {
		switch key {
		case "inlineData", "inline_data", "image_url", "source", "image_id", "file_id", "fileData", "file_data", "previous_response_id", "cachedContent", "cached_content", "conversation", "encrypted_content", "encryptedContent", "encrypted_reasoning", "audio", "input_audio", "video", "video_url", "file_url", "file_uri", "fileUri", "input_file", "audio_url", "image", "container_id", "prompt_id", "vector_store_ids", "remote_url", "messages", "content", "system", "text", "input", "output", "prompt", "role", "tools", "tool_calls", "function", "arguments", "parameters", "instructions", "parts", "contents", "name", "description", "data", "metadata", "password", "api_key", "authorization", "token", "email", "url", "model", "result", "tool_result", "type", "db_password", "secret", "value":
		default:
			key = "*"
		}
	}
	return parent + "/" + key
}

// Never retain raw prefixes/suffixes, even for short or custom matches.
func maskedShape(value string) string {
	switch {
	case strings.Contains(value, "@"):
		return "•••@•••"
	case strings.HasPrefix(value, "sk-"):
		return "sk-•••"
	case strings.HasPrefix(value, "/home/"):
		return "/home/•••"
	case strings.HasPrefix(value, "/Users/"):
		return "/Users/•••"
	case strings.HasPrefix(value, "s3://"):
		return "s3://•••"
	case strings.Count(value, ".") == 3:
		return "•••.•••.•••.•••"
	}
	return "•••"
}

// Reduce context to a structural sketch, never a substring of the request.
// Even adjacent values the detectors missed must remain private.
var contextTokens = regexp.MustCompile(`[\pL\pN_-]+|[[:space:]]+|.`)

func sketch(text string) string {
	var b strings.Builder
	masked := false
	for _, v := range contextTokens.FindAllString(text, -1) {
		token := strings.ToLower(v)
		switch token {
		case "password", "passwd", "api_key", "authorization", "bearer", "token", "secret", "db_password", "email", "url", "密码", "密碼", ":", "=", "{", "}", "[", "]", ",", "/", "@", ".":
		default:
			if strings.TrimSpace(token) == "" {
				token = " "
			} else {
				token = "•••"
			}
		}
		if !masked || token != "•••" {
			b.WriteString(token)
		}
		masked = token == "•••"
	}
	return b.String()
}

func (s *scanner) auditMatch(policy *compiled, text, kind string, start, end int, why evidence) {
	p := s.plan
	cfg := p.audit
	if p.trail == nil {
		p.trail = &auditTrail{values: make(map[[32]byte]int)}
	}
	a := p.trail
	value := text[start:end]
	hash := sha256.Sum256([]byte(value))
	id := a.values[hash]
	if id == 0 && len(a.hits) >= cfg.Limit {
		return
	}
	path := s.auditPath
	offset := start + s.segmentStart
	for _, block := range s.blocks {
		if offset >= block.start && offset < block.end {
			path += "/" + strconv.Itoa(block.index) + "/text"
			offset -= block.start
			if end+s.segmentStart > block.end {
				path += "…"
			}
			break
		}
	}
	if s.auditKey {
		path += "/@key"
	}
	if path == "" {
		path = "/"
	}
	if id != 0 && !cfg.Separate {
		for i, h := range a.hits {
			if h.FieldIndex == s.auditField && h.Value == id && h.Kind == kind && h.Path == path && h.Policy == policy.Name && h.Rule == s.auditRule && h.why == why {
				a.hits[i].Count++
				return
			}
		}
	}
	if len(a.hits) >= cfg.Limit {
		return
	}
	if id == 0 {
		id = len(a.values) + 1
		a.values[hash] = id
	}
	action := policy.Actions[kind].Action
	if policy.Mode == "observe" {
		action = "observe"
	} else if action == "" {
		action = "mask"
	}
	h := auditHit{
		why: why, Score: why.score(), Evidence: why.reasons(),
		FieldIndex: s.auditField, Role: s.auditRole, Kind: kind, Rule: s.auditRule, Policy: policy.Name, Action: action,
		DetectorVersion: consts.Version, MatchBasis: auditBasis(s.auditRule, kind, value),
		ContextType: auditContextType(s.auditRule, s.auditRole, text, start),
		Path:        path, Offset: offset, Value: id, Preview: maskedShape(value), Count: 1,
	}
	if cfg.Level == "context" || cfg.Level == "original" {
		l, r := start, end
		for range cfg.Context {
			_, n := utf8.DecodeLastRuneInString(text[:l])
			l -= n
			_, n = utf8.DecodeRuneInString(text[r:])
			r += n
		}
		h.Context = sketch(text[l:start]) + "[" + kind + "]" + sketch(text[end:r])
		if cfg.Level == "original" && len(a.originals) == len(a.hits) {
			// Keep a prefix of the detail list so the index always identifies the same hit.
			// Clone substrings: the scanner can be viewing an entire pooled request buffer.
			size := min(len(value), 4096)
			for size < len(value) && size > 0 && !utf8.RuneStart(value[size]) {
				size--
			}
			a.originalBytes += start - l + size + r - end
			if a.originalBytes <= 32<<10 {
				a.originals = append(a.originals, OriginalMatch{
					Before: strings.Clone(text[l:start]), Match: strings.Clone(value[:size]),
					After: strings.Clone(text[end:r]), Truncated: size < len(value),
				})
			}
		}
	}
	a.hits = append(a.hits, h)
}

func (s *scanner) tracking() bool {
	return !s.projection && !s.recheck && !s.knownOnly && s.plan.Engine != nil && s.plan.audit.enabled()
}

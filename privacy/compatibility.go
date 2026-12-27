package privacy

import (
	"mime"
	"slices"
	"strings"

	"github.com/tidwall/gjson"
)

// InspectionIssue contains only fixed codes, configured policy names and
// sanitized paths. Never copy request keys or values into the diagnostics.
type InspectionIssue struct {
	Reason   string `json:"reason"`
	Path     string `json:"path"`
	Decision string `json:"decision"`
	Policy   string `json:"policy,omitempty"`
	Stage    string `json:"stage"`
}

var optionalChecks = []string{"image", "attachment", "reference", "encrypted", "arguments"}

// All enforcing policies must agree. Exceptions apply to individual fields,
// never to the request or a failure in a detector, a limit or a block rule.
func (s *scanner) gap(reason string) error {
	if s.stage == displayScan {
		return Opaque
	}
	p := s.plan
	if s.knownOnly {
		return nil
	}
	issue := InspectionIssue{Reason: reason, Decision: "partial"}
	if !p.Enforce {
		issue.Decision = "observe"
	}
	for _, rule := range p.policies {
		if rule.Mode == "enforce" && !slices.Contains(rule.AllowUnchecked, reason) {
			issue.Decision = "reject"
			issue.Policy = rule.Name
			break
		}
	}
	s.noteIssue(issue)
	if issue.Decision == "reject" {
		return Opaque
	}
	// All accepted gaps in a policy share the same domain set. Keep one
	// constraint per set, including across preflight and outbound rechecks.
	for _, rule := range p.policies {
		if rule.Mode != "enforce" || len(rule.UncheckedDomains) == 0 {
			continue
		}
		if !slices.ContainsFunc(p.constraints, func(d []string) bool {
			return slices.Equal(d, rule.UncheckedDomains)
		}) {
			p.constraints = append(p.constraints, rule.UncheckedDomains)
		}
	}
	p.Partial = true
	p.Store = false
	return nil
}

func (s *scanner) noteIssue(issue InspectionIssue) {
	if s.stage == displayScan {
		return
	}
	p := s.plan
	issue.Path = s.auditPath
	if issue.Path == "" {
		issue.Path = "/"
	}
	issue.Stage = "input"
	if s.stage == forwardScan {
		issue.Stage = "recheck"
	}
	if slices.Contains(p.Issues, issue) {
		return
	}
	if len(p.Issues) < 8 {
		p.Issues = append(p.Issues, issue)
	} else if issue.Decision == "reject" {
		p.Issues[7] = issue
	} else if issue.Decision == "observe" && issue.Reason != "image" {
		// Audit views omit observed images; keep other gaps visible at the limit.
		for i, prior := range slices.Backward(p.Issues) {
			if prior.Decision == "observe" && prior.Reason == "image" {
				p.Issues[i] = issue
				break
			}
		}
	}
}

func (s *scanner) reject(reason string) error {
	s.noteIssue(InspectionIssue{Reason: reason, Decision: "reject"})
	return Opaque
}

func opaqueBlock(kind string) string {
	switch kind {
	case "redacted_thinking", "refusal_encrypted":
		return "encrypted"
	case "input_file", "file", "audio", "input_audio", "document", "video", "input_video":
		return "attachment"
	}
	return ""
}

// Parse only the data URI header. Payload validation belongs to the decoder;
// even an empty or corrupt payload must retain the applicable inspection policy.
func parseDataURI(text string) (image, ok bool) {
	text = strings.TrimLeft(text, " \r\n\t")
	const scheme = "data:"
	if len(text) < len(scheme) || !strings.EqualFold(text[:len(scheme)], scheme) {
		return false, false
	}
	header, _, found := strings.Cut(text[len(scheme):], ",")
	if !found {
		return false, false
	}
	const flag = ";base64"
	if n := len(header) - len(flag); n >= 0 && strings.EqualFold(header[n:], flag) {
		header = header[:n]
	}
	if header == "" {
		return false, true
	}
	// ParseMediaType also accepts bare dispositions and trailing semicolons.
	media, _, _ := strings.Cut(header, ";")
	if strings.HasSuffix(strings.TrimSpace(header), ";") {
		return false, false
	}
	if media == "" {
		header = "text/plain" + header
	} else if !strings.Contains(media, "/") || strings.TrimSpace(media) != media {
		return false, false
	}
	kind, _, err := mime.ParseMediaType(header)
	if err != nil {
		return false, false
	}
	return strings.HasPrefix(kind, "image/"), true
}

func imageDataURI(text string) bool {
	image, _ := parseDataURI(text)
	return image
}

func (s *scanner) classifyField(key string, v gjson.Result) (embedded bool, gap string) {
	switch key {
	case "arguments":
		if v.Str != "" && !gjson.Valid(v.Str) {
			return false, "arguments"
		}
		fallthrough
	case "partial_json", "output", "content":
		text := strings.TrimSpace(v.Str)
		if strings.HasPrefix(text, "{") || strings.HasPrefix(text, "[") {
			return key == "arguments" || gjson.Valid(v.Str), ""
		}
	}
	return false, s.opaqueField(key, v)
}

// A tool's ordinary url parameter is inspectable text. Only a media locator
// references content that cannot be inspected from the request itself.
func (s *scanner) opaqueField(key string, v gjson.Result) string {
	if v.Type == gjson.Null {
		return ""
	}
	switch key {
	case "conversation", "previous_response_id", "cachedContent", "cached_content", "container_id", "vector_store_ids", "prompt_id":
		return "reference"
	case "encrypted_content", "encrypted_reasoning", "encryptedContent":
		return "encrypted"
	case "file_id", "fileUri", "file_uri", "fileData", "file_data", "audio", "input_audio", "video", "video_url", "input_file", "file_url", "audio_url", "remote_url":
		return "attachment"
	case "image_id":
		return "image"
	}
	if v.Type != gjson.String || v.Str == "" {
		return ""
	}

	if key == "data" && s.container != "" && s.container != "image" {
		return s.container
	}
	image, uri := parseDataURI(v.Str)
	if image {
		return ""
	}
	if key == "image_url" || key == "url" && s.container == "image" {
		return "image"
	}
	if key == "url" && s.container == "attachment" {
		return "attachment"
	}
	if uri {
		return "attachment"
	}
	return ""
}

package privacy

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
	"unsafe"

	"github.com/tidwall/gjson"
)

const Prefix = "[[lp1:"
const maxTagScan = 84
const maxBody = 32 << 20

type secret struct {
	Value, Kind string
	exact       credentialSet
}
type Plan struct {
	preview                   *previewTrace
	Profile                   ScanProfile
	Issues                    []InspectionIssue
	trail                     *auditTrail
	conditional               []*compiled
	RouteDuration             time.Duration
	ProviderID, AssociationID uint
	scoped                    bool
	propagate                 map[string]string // decoded aliases and field exceptions, for same-value masking
	bounded                   map[string]bool   // true only when all masking sources require word boundaries
	*Engine
	Key                                         uint
	Enforce, Store, RestoreText, OCR            bool
	policies                                    []*compiled
	constraints                                 [][]string
	Counts                                      map[string]int
	Route                                       string
	Masked, Warned, Restored, Missing, Attempts int
	Partial                                     bool
	DomainUsed                                  string
	Trace                                       string
	salt                                        [32]byte
	values                                      map[string]secret
	known                                       map[string]string
	sensitive                                   map[string]bool
	displayValues                               map[string]bool // committed log findings, never used by request scans
	sensitiveBytes, work                        int
	active                                      map[string]secret
	size                                        int
	pixels                                      int
	safeImages                                  map[string]bool
}
type patch struct {
	start, end int
	value      []byte
}

func apply(raw []byte, edits []patch) ([]byte, error) {
	if len(edits) == 0 {
		return raw, nil
	}
	size := len(raw)
	for _, m := range edits {
		size += len(m.value) - (m.end - m.start)
	}
	if size > maxBody || size < 0 {
		return nil, Limit
	}
	out := make([]byte, 0, size)
	pos := 0
	for _, m := range edits {
		if m.start < pos || m.end > len(raw) {
			return nil, Invalid
		}
		out = append(out, raw[pos:m.start]...)
		out = append(out, m.value...)
		pos = m.end
	}
	return append(out, raw[pos:]...), nil
}

// The view never outlives the immutable request bytes. Values retained for
// response processing are separately cloned, including dictionary keys.
func view(b []byte) string { return unsafe.String(unsafe.SliceData(b), len(b)) }
func (s *scanner) tag(m match, v string) (string, error) {
	kind := m.kind
	p := s.plan
	tag := "[REDACTED]"
	if !s.projection && !s.recheck {
		if p.propagate[v] == "MIXED" {
			kind, m.exact = "MIXED", 0
		}
		if p.values == nil {
			rand.Read(p.salt[:])
			p.values = make(map[string]secret)
			p.known = make(map[string]string)
		}
		if existing := p.known[v]; existing != "" {
			tag = existing
			prev := p.values[tag]
			v = prev.Value
			if prev.Kind != kind || (!s.knownOnly && prev.exact != m.exact) {
				if prev.Kind != kind {
					prev.Kind = "MIXED"
				}
				// Propagating a known value is not a new classification.
				if !s.knownOnly {
					prev.exact = prev.exact.combine(m.exact)
				}
				p.values[tag] = prev
			}
		} else {
			exact := m.exact
			// A value assembled by overlapping propagation matches is not a
			// single recognized credential class.
			if s.knownOnly && p.known[v] == "" && p.propagate[v] == "" {
				kind = "MIXED"
				exact = 0
			}
			p.size += len(v)
			if p.size > 1<<20 || len(p.values) >= 4096 {
				return "", Limit
			}
			// Reuse only within this scan. Reset retains the per-request
			// key, but discards all bytes of the previous message.
			if s.tagMAC == nil {
				s.tagMAC = hmac.New(sha256.New, p.salt[:])
			} else {
				s.tagMAC.Reset()
			}
			mac := s.tagMAC
			mac.Write([]byte(kind))
			mac.Write([]byte{0})
			mac.Write([]byte(v))
			// Encode directly into a stack buffer, avoiding the intermediate
			// byte slice and string allocated by EncodeToString.
			var encoded [22]byte
			base64.RawURLEncoding.Encode(encoded[:], mac.Sum(nil)[:16])
			tag = Prefix + kind + ":" + string(encoded[:]) + "]]"
			if _, exists := p.values[tag]; exists {
				return "", Unavailable
			}
			v = strings.Clone(v)
			p.values[tag] = secret{Value: v, Kind: kind, exact: exact}
			p.known[v] = tag
		}
		// An overlap can create a new literal on the propagation pass. It
		// must not become an unbounded substring on subsequent fields.
		if !s.knownOnly || m.focused {
			p.recordCopyScope(v, m.focused)
		}
		p.Masked++
		if p.preview != nil {
			origin := "parsed"
			if s.knownOnly {
				origin = "copy"
			}
			p.preview.change(s.auditPath, kind, origin)
		}
	}
	return tag, nil
}
func merged(h []match) []match {
	return mergeHits(h, nil, "")
}

func mergeHits(h []match, s *scanner, text string) []match {
	slices.SortFunc(h, func(a, b match) int {
		if a.start == b.start {
			return b.end - a.end
		}
		return a.start - b.start
	})
	ms := h[:0]
	for i := 0; i < len(h); {
		m := h[i]
		m.exact = credentialClass(m.kind)
		i++
		for i < len(h) && h[i].start < m.end {
			if m.start != h[i].start || m.end != h[i].end {
				// An expanded field can cover several independently masked
				// protocol payloads. Keep those copies without tool grants.
				if s != nil && !s.knownOnly && !m.focused && h[i].focused && h[i].end <= m.end {
					s.plan.rememberMixed(text[h[i].start:h[i].end], true)
				}
				m.exact = 0
			} else if m.kind != h[i].kind && m.exact != 0 {
				m.exact = m.exact.combine(credentialClass(h[i].kind))
			}
			if m.kind != h[i].kind {
				m.kind = "MIXED"
			}
			if s != nil && s.knownOnly {
				// A synthesized copy cannot widen either component. An
				// independently masked expanded value keeps its own scope.
				m.focused = m.focused || h[i].focused
			} else {
				m.focused = m.focused && h[i].focused
			}
			m.end = max(m.end, h[i].end)
			i++
		}

		ms = append(ms, m)
	}
	return ms
}
func sortPatches(edits []patch) error {
	slices.SortFunc(edits, func(a, b patch) int { return a.start - b.start })
	for i := 1; i < len(edits); i++ {
		if edits[i].start < edits[i-1].end {
			return Opaque
		}
	}
	return nil
}
func (s *scanner) replace(text string) (string, error) {
	h := s.hits
	s.hits = nil
	if len(h) == 0 {
		return text, nil
	}
	var out strings.Builder
	pos := 0
	for _, m := range mergeHits(h, s, text) {
		out.WriteString(text[pos:m.start])
		tag, err := s.tag(m, text[m.start:m.end])
		if err != nil {
			return "", err
		}
		out.WriteString(tag)
		pos = m.end
	}
	out.WriteString(text[pos:])
	return out.String(), nil
}

// Preserve offsets in the original string, even after skipping an existing
// marker. Joined content uses these offsets for field scope and redistribution.
func (s *scanner) scanText(text, key string) error {
	s.auditField++
	s.auditKey = key == "@key"
	// Reuse only a proven negative, within this one walk and at the same
	// candidate budget. Never skip propagation or path-dependent exceptions.
	if !s.knownOnly && len(text) >= 512 && s.count == s.cleanCount && key == s.cleanKey && s.cleanText == text {
		if s.ctx.Err() != nil {
			return Unavailable
		}
		if !s.projection {
			s.plan.Profile.Local++
		}
		return nil
	}
	before := s.count
	err := s.scanField(text, key)
	if err == nil && !s.knownOnly && len(text) >= 512 && before == s.count && s.cacheableRules() {
		s.cleanText, s.cleanKey, s.cleanCount = text, key, before
	}
	return err
}

// Scan an unmasked segment and translate matches back to the input offsets.
func (s *scanner) detectSegment(text, key string, start, end int) error {
	n := len(s.hits)
	s.segmentStart = start
	err := s.detect(text[start:end], key)
	s.segmentStart = 0
	for i := n; i < len(s.hits); i++ {
		s.hits[i].start += start
		s.hits[i].end += start
	}
	return err
}

func (s *scanner) scanField(text, key string) error {
	// A table can span earlier replacements. Read its columns before
	// splitting the text at markers for the ordinary scalar rules.
	if s.projection && !s.knownOnly && strings.Contains(text, "\n") && strings.ContainsAny(text, ",;\t") {
		for _, p := range s.plan.policies {
			if err := s.tableColumns(p, text); err != nil {
				return err
			}
		}
	}
	if !(s.knownOnly || s.recheck || s.projection) || !strings.Contains(text, Prefix) {
		return s.detect(text, key)
	}
	// Splitting a quoted literal at a marker invalidates the enclosing
	// program. Validate markers first, then exclude their bytes from the
	// parser's findings, not from its input. Literal propagation and log
	// projection still operate on the gaps between markers.
	whole := s.recheck && !s.knownOnly
	if whole {
		defer func() { s.markers = s.markers[:0] }()
	}
	pos := 0
	for {
		a := strings.Index(text[pos:], Prefix)
		if a < 0 {
			break
		}
		a += pos
		b := strings.Index(text[a:], "]]")
		if b < 0 {
			break
		}
		b += a + 2
		if !whole {
			if err := s.detectSegment(text, key, pos, a); err != nil {
				return err
			}
		}
		if s.projection {
			s.count++
			if s.count > 4096 {
				return Limit
			}
			s.hits = append(s.hits, match{start: a, end: b, kind: "REDACTED"})
		} else if _, ok := s.plan.values[text[a:b]]; !ok {
			return Opaque
		} else if whole {
			if len(s.markers) >= 4096 {
				return Limit
			}
			s.markers = append(s.markers, match{start: a, end: b})
		}
		pos = b
	}
	if whole {
		return s.detect(text, key)
	}
	return s.detectSegment(text, key, pos, len(text))
}

func (s *scanner) text(text, key string, immutable bool) (string, error) {
	if err := s.scanText(text, key); err != nil {
		return "", err
	}
	if immutable && len(s.hits) > 0 {
		return "", s.reject("immutable")
	}
	return s.replace(text)
}

// Inspect is called before route resolution. Only an exact marker emitted by
// this pass can acquire a reverse mapping. Later, configuration-supplied data
// is redacted irreversibly.
func (p *Plan) Inspect(ctx context.Context, raw []byte) ([]byte, error) {
	return p.inspect(ctx, raw, nil)
}
func (p *Plan) inspect(ctx context.Context, raw []byte, prepared *Body) ([]byte, error) {
	// The fast index has no paths. Preview needs them on both walks.
	if p.preview == nil {
		if b, ok, err := p.simple(ctx, raw, prepared); ok {
			return b, err
		}
	}
	s := scanner{ctx: ctx, plan: p}
	out, err := s.document(raw, 0)
	if err != nil {
		return nil, err
	}
	if len(p.known) > 0 || len(p.propagate) > 0 {
		s.knownOnly = true
		out, err = s.document(out, 0)
	}
	return out, err
}

// SnapshotPreflight returns a one-shot reset for the next provider. Recheck
// can narrow grants and add aliases, but never adds reversible tags. Keep
// audit findings, display redactions, storage vetoes and scan budgets cumulative.
func (p *Plan) SnapshotPreflight() func() {
	route, constraints := p.Route, slices.Clip(p.constraints)
	values, propagate := maps.Clone(p.values), maps.Clone(p.propagate)
	bounded, safeImages := maps.Clone(p.bounded), maps.Clone(p.safeImages)
	return func() {
		p.Route, p.constraints = route, constraints
		p.values, p.propagate = values, propagate
		p.bounded, p.safeImages = bounded, safeImages
		p.active, p.DomainUsed = nil, ""
	}
}

func (p *Plan) Recheck(ctx context.Context, raw []byte, domain string, association uint, model string) ([]byte, error) {
	return p.recheck(ctx, raw, domain, association, model, false)
}

// RecheckConvertedChat retains the structured checks that applied to flattened
// Chat tool results. Native Responses blocks do not have those semantics.
func (p *Plan) RecheckConvertedChat(ctx context.Context, raw []byte, domain string, association uint, model string) ([]byte, error) {
	return p.recheck(ctx, raw, domain, association, model, true)
}

func (p *Plan) recheck(ctx context.Context, raw []byte, domain string, association uint, model string, convertedChat bool) ([]byte, error) {
	s := scanner{ctx: ctx, plan: p, recheck: true, convertedChat: convertedChat}
	before := p.Route
	b, err := s.document(raw, 0)
	if err != nil {
		return nil, err
	}
	// A translator or extra_body can repeat a context-dependent secret in
	// an otherwise innocuous field. Never grant such copies reverse authority.
	if len(p.known) > 0 || len(p.propagate) > 0 {
		s.knownOnly = true
		b, err = s.document(b, 0)
		if err != nil {
			return nil, err
		}
	}
	if !p.Permits(domain, association) || before != p.Route && p.Route != model {
		return nil, Unavailable
	}
	return b, nil
}

// Display-only rules get their own budget and dictionary. Request findings
// can flow into the display, never back into a later forwarding check.
func (p *Plan) displayScanner(ctx context.Context) *scanner {
	// preview.record only adds display_only categories for projection hits.
	display := &Plan{Engine: p.Engine, policies: p.policies, sensitive: maps.Clone(p.sensitive), sensitiveBytes: p.sensitiveBytes, preview: p.preview}
	s := &scanner{ctx: ctx, plan: display, projection: true}
	for value := range p.displayValues {
		s.rememberSensitive(value)
		if s.err != nil {
			break
		}
	}
	return s
}

func (p *Plan) Projection(ctx context.Context, b []byte) ([]byte, error) {
	out, err := p.project(ctx, b)
	if p.preview != nil && err != nil && ctx.Err() == nil {
		// PreviewDocument treats an unavailable display as metadata only.
		return nil, Opaque
	}
	return out, err
}

func (p *Plan) project(ctx context.Context, b []byte) ([]byte, error) {
	if p.Partial {
		return nil, Unavailable
	}
	s := p.displayScanner(ctx)
	if s.err != nil {
		return nil, s.err
	}
	out, err := s.document(b, 0)
	if err != nil || len(s.plan.sensitive) == 0 {
		return out, err
	}
	s.knownOnly = true
	out, err = s.document(out, 0)
	if err == nil {
		// Publish only after both passes succeed. A later response can
		// repeat a display-only value without its original context.
		p.displayValues = s.plan.sensitive
	}
	return out, err
}
func (p *Plan) union(target string) *Plan {
	dest := p.Engine.MatchRequest(p.Key, target)
	if dest == nil {
		return nil
	}
	src := p.policies
	next := Plan{Profile: p.Profile, Engine: p.Engine, Key: p.Key, Trace: p.Trace, Route: p.Route, policies: slices.Clone(src), Enforce: p.Enforce || dest.Enforce, Store: p.Store, OCR: p.OCR, RestoreText: p.RestoreText}

	if p.preview != nil {
		next.preview = new(previewTrace)
	}
	for _, policy := range dest.policies {
		if !slices.Contains(src, policy) {
			next.policies = append(next.policies, policy)
		}
	}
	next.conditional = slices.Clone(p.conditional)
	for _, rule := range dest.conditional {
		if !slices.Contains(p.conditional, rule) {
			next.conditional = append(next.conditional, rule)
		}
	}
	next.scoped = p.scoped || dest.scoped
	next.Store = next.Store && dest.Store
	next.OCR = next.OCR && dest.OCR
	next.RestoreText = next.RestoreText && dest.RestoreText

	return &next
}

// A plain sample is one scalar. As in Inspect, propagate only through the
// gaps between verified request markers, before building the display view.
func (p *Plan) inspectPreviewText(ctx context.Context, text string) error {
	s := scanner{ctx: ctx, plan: p}
	out, err := s.text(text, "", false)
	if err == nil && (len(p.known) > 0 || len(p.propagate) > 0) {
		s.knownOnly = true
		_, err = s.text(out, "", false)
	}
	return err
}

func (p *Plan) Preview(ctx context.Context, text string) (string, error) {
	p.preview = new(previewTrace)
	if err := p.inspectPreviewText(ctx, text); err != nil {
		return "", err
	}
	if p.Route != "" {
		if next := p.union(p.Route); next != nil {
			err := next.inspectPreviewText(ctx, text)
			*p = *next
			if err != nil {
				return "", err
			}
		}
	}
	if p.Partial {
		return "", nil
	}
	safe := p.displayScanner(ctx)
	out, err := safe.text(text, "", false)
	if err == nil {
		safe.knownOnly = true
		out, err = safe.text(out, "", false)
	}
	if err != nil && ctx.Err() == nil {
		p.Store = false
		return "", nil
	}
	return out, err
}
func (p *Plan) Activate(sent []byte) {
	p.Attempts++
	p.active = nil
	if len(p.values) == 0 {
		return
	}
	p.active = make(map[string]secret, len(p.values))
	for len(sent) > 0 {
		i := bytes.Index(sent, []byte(Prefix))
		if i < 0 {
			break
		}
		sent = sent[i:]
		j := bytes.Index(sent[:min(len(sent), maxTagScan)], []byte("]]"))
		if j > 0 {
			tag := view(sent[:j+2])
			if v, ok := p.values[tag]; ok {
				p.active[strings.Clone(tag)] = v
			}
		}
		sent = sent[len(Prefix):]
	}
}
func (p *Plan) Restricted() bool { return len(p.constraints) > 0 }
func (p *Plan) HasMapping() bool { return p != nil && len(p.active) > 0 }

func (s *scanner) document(raw []byte, depth int) ([]byte, error) {
	if len(raw) > maxBody {
		return nil, Limit
	}
	if depth > 8 || !utf8.Valid(raw) || !gjson.ValidBytes(raw) {
		return nil, Invalid
	}
	root := gjson.Parse(view(raw))
	if !root.IsObject() && (!root.IsArray() || depth == 0 && !s.projection) {
		return nil, Invalid
	}
	var edits []patch
	err := s.walk(root, "", false, depth, 0, &edits)
	if err != nil {
		return nil, err
	}
	return apply(raw, edits)
}
func dataURI(text string) bool {
	_, ok := parseDataURI(text)
	return ok
}

func (s *scanner) walk(v gjson.Result, key string, sealed bool, nested, depth int, edits *[]patch) error {
	if depth > 128 {
		return Limit
	}
	// URL parameters are inspectable, but may carry opaque query values.
	// Keep the existing metadata-only fallback for retained IO.
	if s.projection && key == "url" && v.Type == gjson.String && v.Str != "" {
		return Opaque
	}
	if reason := s.opaqueField(key, v); reason != "" {
		if err := s.gap(reason); err != nil {
			return err
		}
		// Non-JSON arguments can still be scanned as text. Traverse containers
		// so an opaque reference never exempts sibling text or nested block rules.
		if v.Type != gjson.JSON && reason != "arguments" {
			return nil
		}
	}
	if v.Type == gjson.JSON {
		obj := v.IsObject()
		// Get scans the whole object for absent fields, including every
		// descendant string. On long objects, prove absence with byte
		// searches. JSON can encode ASCII key letters as Unicode escapes.
		plainKeys := obj && len(v.Raw) >= 512 && !strings.Contains(v.Raw, `\u`)
		if obj && s.tracking() && (key == "messages" || key == "contents" || key == "input") {
			previous := s.auditRole
			defer func() { s.auditRole = previous }()
			switch role := v.Get("role").Str; role {
			case "user", "assistant", "model", "system", "developer", "tool", "function":
				s.auditRole = role
			}
		}
		if obj {
			var kind string
			if !plainKeys || strings.Contains(v.Raw, `"type"`) {
				kind = v.Get("type").Str
			}
			parent := s.container
			defer func() { s.container = parent }()
			if reason := opaqueBlock(kind); reason != "" {
				if err := s.gap(reason); err != nil {
					return err
				}
				s.container = reason
			} else if key == "inlineData" || key == "inline_data" {
				s.container = "attachment"
				if strings.HasPrefix(v.Get("mimeType").Str, "image/") || strings.HasPrefix(v.Get("mime_type").Str, "image/") {
					s.container = "image"
				}
			} else if key == "image_url" || kind == "image" || kind == "image_url" || kind == "input_image" || kind == "output_image" {
				s.container = "image"
			} else if key != "source" && key != "input_audio" && key != "video_url" && key != "fileData" {
				s.container = ""
			}
			if kind == "thinking" || kind == "reasoning" {
				sealed = true
			}
			if (!plainKeys || strings.Contains(v.Raw, `"thought`)) &&
				(v.Get("thought").Bool() || v.Get("thoughtSignature").Exists() || v.Get("thought_signature").Exists()) {
				sealed = true
			}
		}
		if s.projection && sealed {
			return Opaque
		}
		var seen [12]string
		var extra map[string]bool
		n := 0
		var err error
		// Chat tool results with cache breakpoints stay split into input_text
		// blocks after conversion. Scan the outbound output as one logical span
		// without moving the breakpoints or joining across non-text blocks.
		// Only the converter's input[i].output can be a formerly flattened tool
		// result. A breakpoint in a native request is not a conversion signal.
		markedOutput := s.convertedChat && nested == 0 && depth == 3 && key == "output" && strings.Contains(v.Raw, `"prompt_cache_breakpoint"`)
		if v.IsArray() && (key == "content" || key == "parts" || key == "input" || key == "system" || markedOutput) {
			if handled, e := s.joinText(v, sealed, markedOutput, nested, depth, edits); handled || e != nil {
				return e
			}
		}
		v.ForEach(func(k, x gjson.Result) bool {
			name := key
			if obj {
				name = k.Str
				if depth == 0 && nested == 0 && name != "model" && strings.EqualFold(name, "model") {
					err = Invalid
					return false
				}
				if slices.Contains(seen[:min(n, len(seen))], name) || extra[name] {
					err = Invalid
					return false
				}
				if n < len(seen) {
					seen[n] = name
				} else {
					if extra == nil {
						extra = map[string]bool{}
					}
					extra[name] = true
				}
				n++
				if n > 8192 || len(name) > 4096 {
					err = Limit
					return false
				}
				if _, err = s.text(name, "@key", true); err != nil {
					return false
				}
			}
			pathKey := name
			if !obj && !s.projection {
				pathKey = k.String()
			}
			err = s.child(pathKey, x, name, !obj, sealed, nested, depth+1, edits)
			return err == nil
		})
		return err
	}
	if v.Type == gjson.Number {
		_, err := s.text(v.Raw, key, true)
		return err
	}
	if v.Type != gjson.String || v.Str == "" {
		return nil
	}
	text := v.Str
	if strings.Contains(text, "\uFFFD") && strings.Contains(v.Raw, `\u`) {
		return Invalid
	}
	immutable := sealed
	var out string
	var err error
	switch key {
	case "model", "id", "call_id", "name", "type", "role", "tool_call_id", "tool_use_id", "enum", "required", "signature", "thoughtSignature", "thought_signature", "finish_reason":
		immutable = true
	}
	switch {
	case imageDataURI(text) || key == "data":
		if s.projection {
			out = "[IMAGE]"
		} else if s.knownOnly {
			out = text
		} else if !s.plan.Enforce || !s.plan.OCR {
			if key == "data" && s.container == "" && !imageDataURI(text) {
				return s.gap("unknown_data")
			}
			return s.gap("image")
		} else if sealed {
			return s.reject("immutable")
		} else {
			out, err = s.image(text)
			if err == Opaque {
				return s.reject("image_decode")
			}
		}
	case (key == "arguments" || key == "partial_json" || key == "output" || key == "content") && (strings.HasPrefix(strings.TrimSpace(text), "{") || strings.HasPrefix(strings.TrimSpace(text), "[")) && gjson.Valid(text):
		if sealed {
			_, err = s.text(text, key, true)
			return err
		}
		var b []byte
		b, err = s.document([]byte(text), nested+1)
		if err == nil {
			out = string(b)
		}
	default:
		if !immutable && s.plan.scoped {
			s.scalarBytes = len(text)
		}
		out, err = s.text(text, key, immutable)
		s.scalarBytes = 0
	}
	if err != nil {
		return err
	}
	if out != text {
		b, _ := json.Marshal(out)
		*edits = append(*edits, patch{v.Index, v.Index + len(v.Raw), b})
	}
	return nil
}

// Only adjacent text in the same logical message can form a sensitive
// span. Keep unrelated blocks, and the non-matching parts of each block,
// at their original positions.
func (s *scanner) joinText(v gjson.Result, sealed, toolOutput bool, nested, depth int, edits *[]patch) (bool, error) {
	var items []gjson.Result
	var run int
	joined := false
	marked := false
	plainText := func(x gjson.Result) bool {
		if x.Type != gjson.JSON || !x.IsObject() || x.Get("text").Type != gjson.String {
			return false
		}
		switch x.Get("type").Str {
		case "", "text", "input_text", "output_text":
		default:
			return false
		}
		return !x.Get("thoughtSignature").Exists() && !x.Get("thought_signature").Exists() && !x.Get("thought").Bool() && !x.Get("role").Exists()
	}
	var err error
	v.ForEach(func(_, x gjson.Result) bool {
		if toolOutput {
			// Only marked text-only arrays replaced a flattened Chat string.
			// Mixed results must use the normal walker with the output key
			// intact so individual JSON strings still get inspected.
			if !plainText(x) {
				marked = false
				return false
			}
			marked = marked || x.Get("prompt_cache_breakpoint").Exists()
		}
		if len(items) >= 8192 {
			err = Limit
			return false
		}
		if plainText(x) {
			run++
			joined = joined || run > 1
		} else {
			run = 0
		}
		items = append(items, x)
		return true
	})
	if err != nil || toolOutput && !marked {
		return false, err
	}
	// Text-only tool results used to be a single output string. Preserve its
	// nested JSON checks even for a single marked block. A rewritten JSON
	// document cannot safely be split back at the original cache boundaries.
	if toolOutput && !sealed {
		var b strings.Builder
		for _, item := range items {
			b.WriteString(item.Get("text").Str)
		}
		text := strings.TrimSpace(b.String())
		if (strings.HasPrefix(text, "{") || strings.HasPrefix(text, "[")) && gjson.Valid(text) {
			checked, e := s.document([]byte(text), nested+1)
			if e != nil {
				return true, e
			}
			if view(checked) != text {
				return true, s.reject("immutable")
			}
		}
	}
	if !joined {
		return false, nil
	}
	for i := 0; i < len(items); {
		j := i
		for j < len(items) && plainText(items[j]) {
			j++
		}
		if j-i < 2 {
			if err := s.child(strconv.Itoa(i), items[i], "", true, sealed, nested, depth+1, edits); err != nil {
				return true, err
			}
			i++
			continue
		}
		var b strings.Builder
		for n, x := range items[i:j] {
			start := b.Len()
			b.WriteString(x.Get("text").Str)
			if s.plan.scoped && !s.projection && !sealed {
				s.blocks = append(s.blocks, textField{start, b.Len(), n + i})
			}
		}
		text := b.String()
		if (s.plan.Enforce || s.projection) && dataURI(text) {
			return true, Opaque
		}
		if err := s.scanText(text, "text"); err != nil {
			return true, err
		}
		s.blocks = nil
		spans := mergeHits(s.hits, s, text)
		s.hits = nil
		if sealed && len(spans) != 0 {
			return true, s.reject("immutable")
		}
		offset := 0
		for n, x := range items[i:j] {
			seen := map[string]bool{}
			x.ForEach(func(k, val gjson.Result) bool {
				if seen[k.Str] {
					err = Invalid
					return false
				}
				seen[k.Str] = true
				if _, err = s.text(k.Str, "@key", true); err != nil {
					return false
				}
				if k.Str != "text" {
					auditParent := s.auditPath
					if !s.projection && (!s.knownOnly || s.plan.preview != nil) {
						s.auditPath = auditChild(auditParent, strconv.Itoa(n+i), true)
					}
					parent := s.path
					if s.plan.scoped {
						s.path = pointerChild(parent, strconv.Itoa(n+i))
					}
					err = s.child(k.Str, val, k.Str, false, sealed, nested, depth+2, edits)
					s.path = parent
					s.auditPath = auditParent
					return err == nil
				}
				end := offset + len(val.Str)
				var buf strings.Builder
				pos := offset
				changed := false
				for len(spans) > 0 && spans[0].start < end {
					m := spans[0]
					changed = true
					if m.start >= offset {
						buf.WriteString(val.Str[pos-offset : m.start-offset])

						tag, e := s.tag(m, text[m.start:m.end])
						if e != nil {
							err = e
							return false
						}
						buf.WriteString(tag)
					}
					pos = min(end, m.end)
					if m.end > end {
						break
					}
					spans = spans[1:]
				}
				if changed {
					buf.WriteString(val.Str[pos-offset:])
					enc, _ := json.Marshal(buf.String())
					*edits = append(*edits, patch{val.Index, val.Index + len(val.Raw), enc})
				}
				offset = end
				return true
			})
			if err != nil {
				return true, err
			}
		}
		i = j
	}
	return true, nil
}

// Re-evaluate the original caller bytes under the union of source and
// destination policies. A second redirect is never followed.
func (p *Plan) Include(ctx context.Context, target string, raw []byte, out *[]byte) error {
	next := p.union(target)
	if next == nil {
		return nil
	}
	b, err := next.Inspect(ctx, raw)
	if err != nil {
		p.Profile = next.Profile
		p.Issues = next.Issues
		return err
	}
	if next.Route != target {
		return Unavailable
	}
	*p = *next
	*out = b
	return nil
}

// ReleaseInput drops all references used only on the outbound leg. The
// successful attempt's active dictionary remains available to the client.
func (p *Plan) ReleaseInput() {
	p.safeImages = nil
	p.propagate = nil
	p.bounded = nil
	p.known = nil
	p.values = nil
	clear(p.salt[:])
}

// An ambiguous model must not route around a model-specific binding when
// the preprocessor and upstream disagree on first vs last duplicate keys.
func UnambiguousModel(raw []byte, model string) bool {
	if !gjson.ValidBytes(raw) || !utf8.Valid(raw) {
		return false
	}
	root := gjson.Parse(view(raw))
	if !root.IsObject() {
		return false
	}
	count := 0
	root.ForEach(func(k, v gjson.Result) bool {
		if strings.EqualFold(k.Str, "model") {
			if k.Str != "model" || v.Type != gjson.String || v.Str != model {
				count = -1
				return false
			}
			count++
		}
		return count < 2
	})
	return count == 1
}

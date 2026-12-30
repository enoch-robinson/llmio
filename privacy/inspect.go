package privacy

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"maps"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
	"unsafe"

	"github.com/tidwall/gjson"
)

const Prefix = "[[lp1:"
const maxTagScan = 84

// MaxBodyBytes bounds inspected documents and protected HTTP bodies.
const MaxBodyBytes = 32 << 20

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
	scoped, hasExceptions     bool
	focused, expanded         bool
	personal, infrastructure  bool

	*Engine
	Key                                         uint
	Enforce, RestoreText, OCR                   bool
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
	copyIndex
	work       int
	active     map[string]secret
	size       int
	pixels     int
	safeImages map[string]bool
}
type patch struct {
	start, end int
	value      string
}

func apply(raw []byte, edits []patch) ([]byte, error) {
	if len(edits) == 0 {
		return raw, nil
	}
	return patchBytes(view(raw), edits)
}

func applyText(raw string, edits []patch) (string, error) {
	if len(edits) == 0 {
		return raw, nil
	}
	out, err := patchBytes(raw, edits)
	return view(out), err
}

func patchBytes(raw string, edits []patch) ([]byte, error) {
	size := len(raw)
	for _, m := range edits {
		size += len(m.value) - (m.end - m.start)
	}
	if size > MaxBodyBytes || size < 0 {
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

// The backing bytes must remain immutable while a view is in use. Values
// retained from request buffers are separately cloned, including dictionary keys.
func view(b []byte) string { return unsafe.String(unsafe.SliceData(b), len(b)) }

func (s *scanner) tag(m match, v string) (string, error) {
	if s.stage != inputScan {
		return "[REDACTED]", nil
	}
	p := s.plan
	rule := p.copies[v]
	tag := rule.tag
	// Neither an alias marked mixed nor a new value assembled entirely
	// from overlapping copies can acquire a single-category tool grant.
	if rule.alias == "MIXED" || s.knownOnly && tag == "" && rule.alias == "" {
		m.kind, m.exact = "MIXED", 0
	}
	if tag != "" {
		prev := p.values[tag]
		v = prev.Value
		if prev.Kind != m.kind || !s.knownOnly && prev.exact != m.exact {
			prev.Kind = mergeKind(prev.Kind, m.kind)
			// Propagation can restrict a grant but supplies no new evidence.
			if !s.knownOnly {
				prev.exact = prev.exact.combine(m.exact)
			}
			p.values[tag] = prev
		}
	} else {
		if p.values == nil {
			rand.Read(p.salt[:])
			p.values = make(map[string]secret)
		}
		p.size += len(v)
		if p.size > maxValueBytes || len(p.values) >= maxScanHits {
			return "", Limit
		}
		tag = s.newTag(m.kind, v)
		if _, exists := p.values[tag]; exists {
			return "", Unavailable
		}
		v = strings.Clone(v)
		p.values[tag] = secret{Value: v, Kind: m.kind, exact: m.exact}
	}
	// An overlap can create a new literal on the propagation pass. It
	// must not become an unbounded substring on subsequent fields.
	prior := rule.scope
	if !s.knownOnly || m.focused {
		rule.include(m.focused)
	}
	if rule.tag != tag || rule.scope != prior {
		rule.tag = tag
		p.setCopy(v, rule)
	}
	p.Masked++
	if p.preview != nil {
		origin := "parsed"
		if s.knownOnly {
			origin = "copy"
		}
		p.preview.change(s.auditPath, m.kind, origin)
	}
	return tag, nil
}

func (s *scanner) newTag(kind, value string) string {
	// Reuse only within this scan. Reset retains the per-request key,
	// but discards all bytes of the previous message.
	if s.tagMAC == nil {
		s.tagMAC = hmac.New(sha256.New, s.plan.salt[:])
	} else {
		s.tagMAC.Reset()
	}
	mac := s.tagMAC
	mac.Write([]byte(kind))
	mac.Write([]byte{0})
	mac.Write([]byte(value))
	var encoded [22]byte
	base64.RawURLEncoding.Encode(encoded[:], mac.Sum(nil)[:16])
	return Prefix + kind + ":" + string(encoded[:]) + "]]"
}

// Detach the result: a joined span can remain pending while the walker
// inspects other fields of the same block. Adjacent spans stay separate.
func (s *scanner) takeSpans(text string) []match {
	h := s.hits
	s.hits = nil
	slices.SortFunc(h, func(a, b match) int {
		if a.start == b.start {
			return b.end - a.end
		}
		return a.start - b.start
	})
	spans := h[:0]
	for _, hit := range h {
		if len(spans) == 0 || hit.start >= spans[len(spans)-1].end {
			hit.exact = credentialClass(hit.kind)
			spans = append(spans, hit)
			continue
		}
		m := &spans[len(spans)-1]
		if m.start != hit.start || m.end != hit.end {
			// Expanded fields can cover independently masked protocol
			// payloads. Keep those copies without tool grants.
			if !s.knownOnly && !m.focused && hit.focused && hit.end <= m.end {
				s.plan.rememberMixed(text[hit.start:hit.end], true)
			}
			m.exact = 0
		} else if m.kind != hit.kind {
			m.exact = m.exact.combine(credentialClass(hit.kind))
		}
		m.kind = mergeKind(m.kind, hit.kind)
		if s.knownOnly {
			// A synthesized copy cannot widen either component.
			m.focused = m.focused || hit.focused
		} else {
			// Any direct expanded mask requires expanded propagation.
			m.focused = m.focused && hit.focused
		}
		m.end = max(m.end, hit.end)
	}
	return spans
}

// A cross-block match emits its tag only where it starts. Keep the span
// pending until the last block it covers, including empty blocks in between.
func (s *scanner) replacePart(text string, start, end int, spans *[]match) (string, error) {
	if len(*spans) == 0 || (*spans)[0].start >= end {
		return text[start:end], nil
	}
	var out strings.Builder
	pos := start
	for len(*spans) > 0 && (*spans)[0].start < end {
		m := (*spans)[0]
		if m.start >= start {
			out.WriteString(text[pos:m.start])
			tag, err := s.tag(m, text[m.start:m.end])
			if err != nil {
				return "", err
			}
			out.WriteString(tag)
		}
		if m.end > end {
			return out.String(), nil
		}
		pos = m.end
		*spans = (*spans)[1:]
	}
	out.WriteString(text[pos:end])
	return out.String(), nil
}

func stringPatch(v gjson.Result, text string) patch {
	encoded, _ := json.Marshal(text)
	return patch{v.Index, v.Index + len(v.Raw), view(encoded)}
}

// Preserve offsets in the original string, even after skipping an existing
// marker. Joined content uses these offsets for field scope and redistribution.
func (s *scanner) scanText(text, key string) error {
	s.auditField++
	s.auditKey = key == "@key"
	if s.knownOnly || len(text) < 512 {
		return s.scanField(text, key)
	}
	// Reuse only a proven negative, within this one walk and at the same
	// candidate budget. Never skip propagation or path-dependent exceptions.
	current := cleanScalar{text, key, s.count}
	if s.clean == current {
		if s.ctx.Err() != nil {
			return Unavailable
		}
		s.plan.Profile.Local++
		return nil
	}
	err := s.scanField(text, key)
	if err == nil && current.count == s.count && !s.plan.hasExceptions {
		s.clean = current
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
	if (s.stage == inputScan && !s.knownOnly) || !strings.Contains(text, Prefix) {
		return s.detect(text, key)
	}
	// Splitting a quoted literal at a marker invalidates the enclosing
	// program. Validate markers first, then exclude their bytes from the
	// parser's findings. Literal propagation operates on the gaps between markers.
	whole := s.stage == forwardScan && !s.knownOnly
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
		if _, ok := s.plan.values[text[a:b]]; !ok {
			return Opaque
		} else if whole {
			if len(s.markers) >= maxScanHits {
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

func (s *scanner) checkImmutable(text, key string) error {
	if err := s.scanText(text, key); err != nil {
		return err
	}
	if len(s.hits) > 0 {
		return s.reject("immutable")
	}
	return nil
}

// Inspect is called before route resolution. Only an exact marker emitted by
// this pass can acquire a reverse mapping. Later, configuration-supplied data
// is redacted irreversibly.
func (p *Plan) Inspect(ctx context.Context, raw []byte) ([]byte, error) {
	s := scanner{ctx: ctx, plan: p}
	return s.transform(raw)
}

func (s *scanner) beginCopies() bool {
	if s.knownOnly {
		return false
	}
	s.knownOnly = len(s.plan.copies) > 0
	return s.knownOnly
}

func (s *scanner) transform(raw []byte) ([]byte, error) {
	for {
		edits, err := s.documentEdits(view(raw), 0)
		if err != nil {
			return nil, err
		}
		// Bound the propagation pass up front. Individual searches also
		// charge cumulative work, including overlaps and forwarding retries.
		if s.stage == inputScan && !s.knownOnly && len(s.plan.values) > maxScanWork/len(raw) {
			return nil, Limit
		}
		raw, err = apply(raw, edits)
		if err != nil || !s.beginCopies() {
			return raw, err
		}
	}
}

// SnapshotPreflight returns a one-shot reset for the next provider. Recheck
// can narrow grants and add aliases, but never adds reversible tags. Keep
// audit findings and scan budgets cumulative.
func (p *Plan) SnapshotPreflight() func() {
	route, constraints := p.Route, slices.Clip(p.constraints)
	values, safeImages := maps.Clone(p.values), maps.Clone(p.safeImages)
	index := p.copyIndex
	index.copies = maps.Clone(index.copies)
	return func() {
		p.Route, p.constraints = route, constraints
		p.values, p.copyIndex, p.safeImages = values, index, safeImages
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
	s := scanner{ctx: ctx, plan: p, stage: forwardScan, convertedChat: convertedChat}
	before := p.Route
	// A translator or extra_body can repeat a context-dependent secret in
	// an otherwise innocuous field. Never grant such copies reverse authority.
	b, err := s.transform(raw)
	if err != nil {
		return nil, err
	}
	if !p.Permits(domain, association) || before != p.Route && p.Route != model {
		return nil, Unavailable
	}
	return b, nil
}

func (p *Plan) union(target string) *Plan {
	matched := p.Engine.MatchRequest(p.Key, target)
	if matched == nil {
		return nil
	}
	dest := p.Engine.newPlan(p.Key)
	dest.Profile, dest.Trace, dest.Route = p.Profile, p.Trace, p.Route
	dest.policies = make([]*compiled, 0, len(p.policies)+len(matched.policies))
	for _, rule := range p.policies {
		dest.addPolicy(rule)
	}
	for _, rule := range matched.policies {
		if !slices.Contains(p.policies, rule) {
			dest.addPolicy(rule)
		}
	}
	dest.conditional = slices.Clone(p.conditional)
	for _, rule := range matched.conditional {
		if !slices.Contains(p.conditional, rule) {
			dest.conditional = append(dest.conditional, rule)
		}
	}
	if p.preview != nil {
		dest.preview = new(previewTrace)
	}
	return dest
}

// A plain sample is one scalar. As in Inspect, propagate only through the
// gaps between verified request markers.
func (s *scanner) sample(text string) error {
	for {
		if err := s.scanText(text, ""); err != nil {
			return err
		}
		spans := s.takeSpans(text)
		var err error
		text, err = s.replacePart(text, 0, len(text), &spans)
		if err != nil || !s.beginCopies() {
			return err
		}
	}
}

func (p *Plan) Preview(ctx context.Context, text string) error {
	p.preview = new(previewTrace)
	s := scanner{ctx: ctx, plan: p}
	if err := s.sample(text); err != nil {
		return err
	}
	if p.Route != "" {
		if next := p.union(p.Route); next != nil {
			s = scanner{ctx: ctx, plan: next}
			err := s.sample(text)
			*p = *next
			return err
		}
	}
	return nil
}
func nextTag(text string) (int, string) {
	for pos := 0; pos < len(text); {
		i := strings.Index(text[pos:], Prefix)
		if i < 0 {
			break
		}
		start := pos + i
		window := text[start:min(len(text), start+maxTagScan)]
		if end := strings.Index(window, "]]"); end >= 0 {
			return start, window[:end+2]
		}
		pos = start + len(Prefix)
	}
	return 0, ""
}

func (p *Plan) Activate(sent []byte) {
	p.Attempts++
	p.active = nil
	if len(p.values) == 0 {
		return
	}
	p.active = make(map[string]secret, len(p.values))
	text := view(sent)
	for {
		start, tag := nextTag(text)
		if tag == "" {
			return
		}
		if v, ok := p.values[tag]; ok {
			p.active[strings.Clone(tag)] = v
			if len(p.active) == len(p.values) {
				return
			}
		}
		text = text[start+len(Prefix):]
	}
}
func (p *Plan) Restricted() bool { return len(p.constraints) > 0 }
func (p *Plan) HasMapping() bool { return p != nil && len(p.active) > 0 }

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
	p.copyIndex = copyIndex{}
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

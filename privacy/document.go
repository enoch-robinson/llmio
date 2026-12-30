package privacy

import (
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/tidwall/gjson"
)

// 嵌套 JSON 的偏移量仅在本层有效。每层独立收集改写，扫描阶段、授权、
// 审计路径和预算沿用调用方的 scanner。
type document struct {
	*scanner
	nested int
	edits  []patch
}

func (s *scanner) documentEdits(raw string, depth int) ([]patch, error) {
	if len(raw) > MaxBodyBytes {
		return nil, Limit
	}
	if depth > 8 || !utf8.ValidString(raw) || depth == 0 && !gjson.Valid(raw) {
		return nil, Invalid
	}
	root := gjson.Parse(raw)
	if !root.IsObject() && (!root.IsArray() || depth == 0) {
		return nil, Invalid
	}
	d := document{scanner: s, nested: depth}
	err := d.walk(root, "", false, 0)
	return d.edits, err
}

func (d *document) nestedDocument(validJSON string) (string, error) {
	edits, err := d.documentEdits(validJSON, d.nested+1)
	if err != nil {
		return "", err
	}
	return applyText(validJSON, edits)
}

func dataURI(text string) bool {
	_, ok := parseDataURI(text)
	return ok
}

func (d *document) child(key string, v gjson.Result, name string, index, sealed bool, depth int) error {
	parent, auditParent := d.enterPath(key, index)
	err := d.walk(v, name, sealed, depth)
	d.path, d.auditPath = parent, auditParent
	return err
}

func (d *document) walk(v gjson.Result, key string, sealed bool, depth int) error {
	if depth > 128 {
		return Limit
	}
	embedded, reason := d.classifyField(key, v)
	if reason != "" {
		if err := d.gap(reason); err != nil {
			return err
		}
		// Non-JSON arguments can still be scanned as text. Traverse containers
		// so an opaque reference never exempts sibling text or nested block rules.
		if v.Type != gjson.JSON && reason != "arguments" {
			return nil
		}
	}
	switch v.Type {
	case gjson.JSON:
		if v.IsObject() {
			return d.walkObject(v, key, sealed, depth)
		}
		return d.walkArray(v, key, sealed, depth)
	case gjson.Number:
		return d.checkImmutable(v.Raw, key)
	case gjson.String:
		if v.Str != "" {
			return d.walkString(v, key, sealed, embedded)
		}
	}
	return nil
}

func (d *document) walkObject(v gjson.Result, key string, sealed bool, depth int) error {
	parent, role := d.container, d.auditRole
	defer func() { d.container, d.auditRole = parent, role }()
	if d.tracking() && (key == "messages" || key == "contents" || key == "input") {
		switch role := v.Get("role").Str; role {
		case "user", "assistant", "model", "system", "developer", "tool", "function":
			d.auditRole = role
		}
	}
	// Avoid full Get scans for absent keys in long objects. Unicode escapes
	// can spell ASCII keys, so only use byte searches on unescaped keys.
	plainKeys := len(v.Raw) >= 512 && !strings.Contains(v.Raw, `\u`)
	var kind string
	if !plainKeys || strings.Contains(v.Raw, `"type"`) {
		kind = v.Get("type").Str
	}
	if reason := opaqueBlock(kind); reason != "" {
		if err := d.gap(reason); err != nil {
			return err
		}
		d.container = reason
	} else if key == "inlineData" || key == "inline_data" {
		d.container = "attachment"
		if strings.HasPrefix(v.Get("mimeType").Str, "image/") || strings.HasPrefix(v.Get("mime_type").Str, "image/") {
			d.container = "image"
		}
	} else if key == "image_url" || kind == "image" || kind == "image_url" || kind == "input_image" || kind == "output_image" {
		d.container = "image"
	} else if key != "source" && key != "input_audio" && key != "video_url" && key != "fileData" {
		d.container = ""
	}
	if kind == "thinking" || kind == "reasoning" || (!plainKeys || strings.Contains(v.Raw, `"thought`)) &&
		(v.Get("thought").Bool() || v.Get("thoughtSignature").Exists() || v.Get("thought_signature").Exists()) {
		sealed = true
	}
	var seen [12]string
	var extra map[string]bool
	n := 0
	var err error
	v.ForEach(func(k, x gjson.Result) bool {
		name := k.Str
		if depth == 0 && d.nested == 0 && name != "model" && strings.EqualFold(name, "model") {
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
		if err = d.checkImmutable(name, "@key"); err == nil {
			err = d.child(name, x, name, false, sealed, depth+1)
		}
		return err == nil
	})
	return err
}

func (d *document) walkArray(v gjson.Result, key string, sealed bool, depth int) error {
	// Only converted Chat input[i].output can represent a formerly flattened
	// tool result. A breakpoint in native Responses is not a conversion signal.
	markedOutput := d.convertedChat && d.nested == 0 && depth == 3 && key == "output" && strings.Contains(v.Raw, `"prompt_cache_breakpoint"`)
	if key == "content" || key == "parts" || key == "input" || key == "system" || markedOutput {
		if handled, err := d.joinText(v, sealed, markedOutput, depth); handled || err != nil {
			return err
		}
	}
	var err error
	v.ForEach(func(k, x gjson.Result) bool {
		err = d.child(k.String(), x, key, true, sealed, depth+1)
		return err == nil
	})
	return err
}

func (d *document) walkString(v gjson.Result, key string, sealed, embedded bool) error {
	s := d.scanner
	text := v.Str
	if strings.Contains(text, "\uFFFD") && strings.Contains(v.Raw, `\u`) {
		return Invalid
	}

	var out string
	var err error
	switch {
	case imageDataURI(text) || key == "data":
		if s.knownOnly {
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
	case sealed || immutableField(key):
		return s.checkImmutable(text, key)
	case embedded:
		out, err = d.nestedDocument(text)
	default:
		s.scalarBytes = len(text)
		err = s.scanText(text, key)
		s.scalarBytes = 0
		if err != nil || len(s.hits) == 0 {
			return err
		}
		return d.editScalar(v, s.takeSpans(text))
	}
	if err != nil {
		return err
	}
	if out != text {
		d.edits = append(d.edits, stringPatch(v, out))
	}
	return nil
}

func (d *document) editScalar(v gjson.Result, spans []match) error {
	text := v.Str
	if len(v.Raw) != len(text)+2 {
		out, err := d.replacePart(text, 0, len(text), &spans)
		if err == nil && out != text {
			d.edits = append(d.edits, stringPatch(v, out))
		}
		return err
	}
	// Without escapes the decoded offsets are wire offsets. Tags contain
	// only JSON-safe ASCII, so untouched bytes need no re-encoding.
	base := v.Index + 1
	for _, m := range spans {
		tag, err := d.tag(m, text[m.start:m.end])
		if err != nil {
			return err
		}
		d.edits = append(d.edits, patch{base + m.start, base + m.end, tag})
	}
	return nil
}

// Only adjacent text in the same logical message can form a sensitive
// span. Keep unrelated blocks, and the non-matching parts of each block,
// at their original positions.
func (d *document) joinText(v gjson.Result, sealed, toolOutput bool, depth int) (bool, error) {
	s := d.scanner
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
		plain := plainText(x)
		if toolOutput {
			// Only marked text-only arrays replaced a flattened Chat string.
			// Mixed results must use the normal walker with the output key
			// intact so individual JSON strings still get inspected.
			if !plain {
				marked = false
				return false
			}
			marked = marked || x.Get("prompt_cache_breakpoint").Exists()
		}
		if len(items) >= 8192 {
			err = Limit
			return false
		}
		if plain {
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
			checked, e := d.nestedDocument(text)
			if e != nil {
				return true, e
			}
			if checked != text {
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
			if err := d.child(strconv.Itoa(i), items[i], "", true, sealed, depth+1); err != nil {
				return true, err
			}
			i++
			continue
		}
		if err := d.walkJoined(items[i:j], i, sealed, depth); err != nil {
			return true, err
		}
		i = j
	}
	return true, nil
}

// Match once across the run, then apply each span at its original block
// offset. Other keys in a text block still require ordinary inspection.
func (d *document) walkJoined(items []gjson.Result, first int, sealed bool, depth int) error {
	s := d.scanner
	var b strings.Builder
	for n, x := range items {
		start := b.Len()
		b.WriteString(x.Get("text").Str)
		if s.analysis != nil || !sealed && (s.plan.scoped || s.tracking()) {
			s.blocks = append(s.blocks, textField{start, b.Len(), n + first})
		}
	}
	text := b.String()
	if s.plan.Enforce && dataURI(text) {
		return Opaque
	}
	if err := s.scanText(text, "text"); err != nil {
		return err
	}
	s.blocks = nil
	spans := s.takeSpans(text)
	if sealed && len(spans) != 0 {
		return s.reject("immutable")
	}
	var err error
	offset := 0
	for n, x := range items {
		seen := map[string]bool{}
		x.ForEach(func(k, val gjson.Result) bool {
			if seen[k.Str] {
				err = Invalid
				return false
			}
			seen[k.Str] = true
			if err = s.checkImmutable(k.Str, "@key"); err != nil {
				return false
			}
			if k.Str != "text" {
				parent, auditParent := s.enterPath(strconv.Itoa(n+first), true)
				err = d.child(k.Str, val, k.Str, false, sealed, depth+2)
				s.path, s.auditPath = parent, auditParent
				return err == nil
			}
			end := offset + len(val.Str)
			if len(spans) > 0 && spans[0].start < end {
				out, e := s.replacePart(text, offset, end, &spans)
				if e != nil {
					err = e
					return false
				}
				d.edits = append(d.edits, stringPatch(val, out))
			}
			offset = end
			return true
		})
		if err != nil {
			return err
		}
	}
	return nil
}

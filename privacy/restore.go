package privacy

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/tidwall/gjson"
)

// Restore only exact tokens in visible response fields. Never treat the
// entire JSON encoding (or a signature, identifier, usage field) as prose.
func (p *Plan) expand(text string) (string, error) {
	if !p.RestoreText || !strings.Contains(text, Prefix) {
		return text, nil
	}
	var b strings.Builder
	for {
		i := strings.Index(text, Prefix)
		if i < 0 {
			break
		}
		b.WriteString(text[:i])
		text = text[i:]
		j := strings.Index(text[:min(len(text), maxTagScan)], "]]")
		if j < 0 {
			b.WriteString(Prefix)
			text = text[len(Prefix):]
			continue
		}
		j += 2
		if v, ok := p.active[text[:j]]; ok {
			if b.Len()+len(v.Value) > maxBody {
				return "", Limit
			}
			b.WriteString(v.Value)
			p.Restored++
			text = text[j:]
			continue
		}
		// Preserve unknown text without letting an unfinished lookalike
		// swallow a complete active tag nested before its first "]]".
		if next := strings.Index(text[len(Prefix):j], Prefix); next >= 0 {
			next += len(Prefix)
			b.WriteString(text[:next])
			text = text[next:]
			continue
		}
		b.WriteString(text[:j])
		p.Missing++
		text = text[j:]
	}
	b.WriteString(text)
	if b.Len() > maxBody {
		return "", Limit
	}
	return b.String(), nil
}
func (p *Plan) Restore(body []byte) ([]byte, error) {
	if !p.HasMapping() {
		if !utf8.Valid(body) || !gjson.ValidBytes(body) || !gjson.Parse(view(body)).IsObject() || gjson.GetBytes(body, "type").Str == "error" || gjson.GetBytes(body, "type").Str == "response.failed" {
			return nil, BadResponse
		}
		return body, nil
	}
	r := restorer{plan: p}
	return r.json(body, nil)
}

type restorer struct {
	plan  *Plan
	edits []patch
	err   error
	size  int
}

func (r *restorer) set(v gjson.Result, s string) {
	if r.err != nil || s == v.Str {
		return
	}
	r.size += len(s)
	if r.size > maxBody {
		r.err = Limit
		return
	}
	b, _ := json.Marshal(s)
	r.edits = append(r.edits, patch{v.Index, v.Index + len(v.Raw), b})
}
func (r *restorer) text(v gjson.Result, stream *Stream, lane string, terminal bool) {
	if v.Type != gjson.String || r.err != nil {
		return
	}
	text := v.Str
	if stream != nil {
		text = stream.join(lane, text, terminal)
	}
	var out string
	out, r.err = r.plan.expand(text)
	r.set(v, out)
}
func (r *restorer) tool(name, path string, v gjson.Result, level int) {
	if r.err != nil {
		return
	}
	if level > 128 {
		r.err = BadResponse
		return
	}
	switch v.Type {
	case gjson.String:
		if s, ok := r.plan.active[v.Str]; ok && r.plan.AllowsTool(name, path, s.Kind) {
			r.set(v, s.Value)
			r.plan.Restored++
		}
	case gjson.JSON:
		seen := map[string]bool{}
		v.ForEach(func(k, x gjson.Result) bool {
			key := k.String()
			if seen[key] {
				r.err = BadResponse
				return false
			}
			seen[key] = true
			key = strings.ReplaceAll(strings.ReplaceAll(key, "~", "~0"), "/", "~1")
			r.tool(name, path+"/"+key, x, level+1)
			return r.err == nil
		})
	}
}
func (r *restorer) args(v gjson.Result, name string, s *Stream, lane string) {
	if r.err != nil || !r.plan.toolsEnabled() {
		return
	}
	if v.Type == gjson.JSON {
		r.tool(name, "", v, 0)
		return
	}
	if s != nil && name != "" {
		if s.names[lane] != "" && s.names[lane] != name || len(name) > 256 {
			r.err = BadResponse
			return
		}
		s.names[lane] = strings.Clone(name)
	}
	if v.Type != gjson.String || v.Str == "" {
		return
	}
	raw := v.Str
	if s != nil {
		name = s.names[lane]
		buf := s.args[lane]
		if buf == nil && !s.closed[lane] {
			buf = &strings.Builder{}
			s.args[lane] = buf
		}
		s.bytes += len(raw)
		if s.bytes > 2<<20 || len(s.args) > 128 {
			r.err = Limit
			return
		}
		if s.closed[lane] {
			if strings.Trim(raw, " \t\r\n") != "" {
				r.err = BadResponse
			}
			return
		}
		buf.WriteString(raw)
		raw = buf.String()
		if !strings.HasSuffix(strings.TrimSpace(raw), "}") || !gjson.Valid(raw) {
			r.set(v, "")
			return
		}
		delete(s.args, lane)
		if s.closed == nil {
			s.closed = make(map[string]bool)
		}
		if len(s.closed) >= 128 {
			r.err = Limit
			return
		}
		s.closed[lane] = true
	}
	if len(raw) > 2<<20 || !gjson.Valid(raw) || !gjson.Parse(raw).IsObject() {
		r.err = BadResponse
		return
	}
	nested := restorer{plan: r.plan}
	nested.tool(name, "", gjson.Parse(raw), 0)
	if nested.err != nil {
		r.err = nested.err
		return
	}
	b, err := apply([]byte(raw), nested.edits)
	if err != nil {
		r.err = err
		return
	}
	r.set(v, string(b))
}
func (p *Plan) toolsEnabled() bool {
	for _, rule := range p.policies {
		if len(rule.Tools) == 0 {
			return false
		}
	}
	return true
}
func idx(x gjson.Result) string { return strconv.FormatInt(x.Int(), 10) }
func (r *restorer) block(v gjson.Result, lane string, stream *Stream) {
	switch v.Get("type").Str {
	case "text", "output_text", "text_delta":
		r.text(v.Get("text"), stream, lane, false)
	case "refusal":
		r.text(v.Get("refusal"), stream, lane, false)
	case "tool_use":
		if stream != nil {
			if len(v.Get("name").Str) > 256 || stream.names[lane] != "" {
				r.err = BadResponse
				return
			}
			stream.names[lane] = strings.Clone(v.Get("name").Str)
		}
		r.args(v.Get("input"), v.Get("name").Str, nil, lane)
	case "function_call":
		r.args(v.Get("arguments"), v.Get("name").Str, nil, lane)
	case "message":
		v.Get("content").ForEach(func(i, b gjson.Result) bool { r.block(b, lane+"/"+idx(i), nil); return true })
	}
}
func (r *restorer) json(raw []byte, s *Stream) ([]byte, error) {
	if len(raw) > maxBody || !gjson.ValidBytes(raw) {
		return nil, BadResponse
	}
	root := gjson.Parse(view(raw))
	if !root.IsObject() || !utf8.Valid(raw) {
		return nil, BadResponse
	}
	if r.plan.toolsEnabled() && (!uniqueKeys(root, 0) || s != nil && !s.tools.accept(root, "", false)) {
		return nil, BadResponse
	}
	if root.Get("error").Type != gjson.Null || root.Get("type").Str == "error" || root.Get("type").Str == "response.failed" || root.Get("status").Str == "failed" || root.Get("response.error").Type != gjson.Null {
		return nil, BadResponse
	}
	if s != nil && strings.HasPrefix(root.Get("type").Str, "response.") {
		if err := s.bindItem(root); err != nil {
			return nil, err
		}
	}
	root.Get("choices").ForEach(func(i, ch gjson.Result) bool {
		index := ch.Get("index")
		if !index.Exists() {
			index = i
		}
		lane := "c" + idx(index)
		d := ch.Get("delta")
		if !d.Exists() {
			d = ch.Get("message")
		}
		terminal := s != nil && ch.Get("finish_reason").Type != gjson.Null
		r.text(d.Get("content"), s, lane, terminal)
		r.text(d.Get("refusal"), s, lane+"r", terminal)
		if terminal && r.err == nil {
			r.err = s.flushLane(lane)
			if r.err == nil {
				r.err = s.flushLane(lane + "r")
			}
		}
		d.Get("tool_calls").ForEach(func(k, t gjson.Result) bool {
			f := t.Get("function")
			index := t.Get("index")
			if !index.Exists() {
				index = k
			}
			r.args(f.Get("arguments"), f.Get("name").Str, s, lane+"t"+idx(index))
			return true
		})
		f := d.Get("function_call")
		if f.Exists() {
			r.args(f.Get("arguments"), f.Get("name").Str, s, lane+"f")
		}
		return true
	})
	lane := "b" + idx(root.Get("index"))
	switch root.Get("type").Str {
	case "content_block_stop":
		if s != nil {
			if s.args[lane] != nil {
				return nil, BadResponse
			}
			r.err = s.flushLane(lane)
		}
	case "message_stop", "response.completed":
		if s != nil {
			if len(s.args) > 0 {
				return nil, BadResponse
			}
			r.err = s.flushTails()
		}
	case "content_block_start":
		r.block(root.Get("content_block"), lane, s)
	case "content_block_delta":
		d := root.Get("delta")
		if d.Get("type").Str == "input_json_delta" {
			r.args(d.Get("partial_json"), "", s, lane)
		} else {
			r.block(d, lane, s)
		}
	case "response.output_text.delta", "response.refusal.delta":
		l := "r" + idx(root.Get("output_index")) + ":" + idx(root.Get("content_index"))
		if root.Get("type").Str == "response.refusal.delta" {
			l += "r"
		}
		r.text(root.Get("delta"), s, l, false)
	case "response.output_text.done", "response.refusal.done":
		l := "r" + idx(root.Get("output_index")) + ":" + idx(root.Get("content_index"))
		field := "text"
		if root.Get("type").Str == "response.refusal.done" {
			l += "r"
			field = "refusal"
		}
		if s != nil {
			r.err = s.flushLane(l)
		}
		r.text(root.Get(field), nil, "", false)
	case "response.output_item.added":
		if s != nil {
			if len(root.Get("item.name").Str) > 256 {
				return nil, Limit
			}
			key := "f" + idx(root.Get("output_index"))
			if _, exists := s.names[key]; exists {
				return nil, BadResponse
			}
			s.names[key] = strings.Clone(root.Get("item.name").Str)
		}
	case "response.function_call_arguments.delta":
		r.args(root.Get("delta"), "", s, "f"+idx(root.Get("output_index")))
	case "response.function_call_arguments.done":
		name := root.Get("name").Str
		if s != nil {
			key := "f" + idx(root.Get("output_index"))
			if prev := s.names[key]; prev != "" {
				if name != "" && name != prev {
					return nil, BadResponse
				}
				name = prev
			}
			if s.args[key] != nil {
				return nil, BadResponse
			}
		}
		args := root.Get("arguments")
		if r.plan.toolsEnabled() && (args.Type != gjson.String || args.Str == "") {
			return nil, BadResponse
		}
		r.args(args, name, nil, "")
	case "response.content_part.done":
		r.block(root.Get("part"), "", nil)
	case "response.output_item.done":
		r.block(root.Get("item"), "", nil)
	}
	for _, k := range []string{"content", "output", "response.output"} {
		root.Get(k).ForEach(func(i, v gjson.Result) bool { r.block(v, idx(i), nil); return true })
	}
	root.Get("answers").ForEach(func(_, v gjson.Result) bool {
		for _, k := range []string{"text", "refusal", "explanation"} {
			r.text(v.Get(k), nil, "", false)
		}
		return true
	})
	root.Get("candidates").ForEach(func(i, c gjson.Result) bool {
		n := c.Get("index")
		if !n.Exists() {
			n = i
		}
		terminal := s != nil && c.Get("finishReason").Str != ""
		c.Get("content.parts").ForEach(func(j, part gjson.Result) bool {
			if part.Get("thought").Bool() || part.Get("thoughtSignature").Exists() {
				return true
			}
			lane := "g" + idx(n) + ":" + idx(j)
			r.text(part.Get("text"), s, lane, terminal)
			r.args(part.Get("functionCall.args"), part.Get("functionCall.name").Str, nil, "")
			return true
		})
		if terminal && r.err == nil {
			if r.err = s.flushLanes("g" + idx(n) + ":"); r.err != nil {
				return false
			}
		}
		return true
	})
	if r.err != nil {
		return nil, r.err
	}
	if s != nil && (len(s.names) > 128 || len(s.tails) > 128) {
		return nil, Limit
	}
	slices.SortFunc(r.edits, func(a, b patch) int { return a.start - b.start })
	return apply(raw, r.edits)
}

// Stream is fed from the forwarding goroutine, not the log consumer. It
// never assumes a correspondence between TCP reads, events or model deltas.
type Stream struct {
	plan                *Plan
	dst                 io.Writer
	line, frame         []byte
	tails, names, items map[string]string
	tools               toolBindings
	done, pendingCR     bool
	args                map[string]*strings.Builder
	closed              map[string]bool
	bytes               int
	events              int
}

func (p *Plan) Stream(w io.Writer) *Stream {
	return &Stream{plan: p, dst: w, tails: map[string]string{}, names: map[string]string{}, args: map[string]*strings.Builder{}}
}
func (s *Stream) join(lane, text string, terminal bool) string {
	if prior := s.tails[lane]; prior != "" {
		text = prior + text
		delete(s.tails, lane)
	}
	if terminal || !strings.Contains(text, "[") {
		return text
	}
	start := max(0, len(text)-maxTagScan-len(Prefix))
	for i := len(text) - 1; i >= start; i-- {
		if text[i] != '[' {
			continue
		}
		candidate := text[i:]
		if strings.HasPrefix(Prefix, candidate) || strings.HasPrefix(candidate, Prefix) && !strings.Contains(candidate, "]]") {
			// Prefer "[[" over the shorter "[" suffix.
			if i > 0 && candidate == "[" && text[i-1] == '[' {
				i--
			}
			s.tails[lane] = strings.Clone(text[i:])
			return text[:i]
		}
	}
	return text
}

// Bind a Responses item to its output slot before using a previous fragment's
// name or text. A reused index is not proof of the same tool call.
func (s *Stream) bindItem(root gjson.Result) error {
	id := root.Get("item_id").Str
	if item := root.Get("item.id").Str; item != "" {
		if id != "" && id != item {
			return BadResponse
		}
		id = item
	}
	if id == "" {
		return nil
	}
	if len(id) > 256 {
		return Limit
	}
	index := idx(root.Get("output_index"))
	if s.items == nil {
		s.items = make(map[string]string)
	}
	if prev, ok := s.items[index]; ok {
		if prev != id {
			return BadResponse
		}
	} else {
		if len(s.items) >= 128 {
			return Limit
		}
		s.items[index] = strings.Clone(id)
	}
	return nil
}

// A literal trailing "[" is indistinguishable from a marker until the lane
// ends. Emit only the pending text before the corresponding terminal event;
// never replay usage, finish reasons, or tool calls from the previous frame.
func (s *Stream) flushLane(lane string) error {
	tail := s.tails[lane]
	if tail == "" {
		return nil
	}
	delete(s.tails, lane)
	quoted, _ := json.Marshal(tail)
	var frame string
	switch lane[0] {
	case 'c':
		field := "content"
		if strings.HasSuffix(lane, "r") {
			field = "refusal"
		}
		frame = fmt.Sprintf(`data: {"choices":[{"index":%s,"delta":{"%s":%s}}]}`, strings.TrimSuffix(lane[1:], "r"), field, quoted)
	case 'b':
		frame = fmt.Sprintf("event: content_block_delta\ndata: "+`{"type":"content_block_delta","index":%s,"delta":{"type":"text_delta","text":%s}}`, lane[1:], quoted)
	case 'r':
		output, content, _ := strings.Cut(lane[1:], ":")
		kind := "response.output_text.delta"
		if strings.HasSuffix(content, "r") {
			kind = "response.refusal.delta"
			content = strings.TrimSuffix(content, "r")
		}
		id, _ := json.Marshal(s.items[output])
		frame = fmt.Sprintf("event: %s\ndata: "+`{"type":"%s","output_index":%s,"content_index":%s,"item_id":%s,"delta":%s}`, kind, kind, output, content, id, quoted)
	case 'g':
		candidate, part, _ := strings.Cut(lane[1:], ":")
		n, err := strconv.Atoi(part)
		if err != nil || n < 0 || n >= 128 {
			return Limit
		}
		frame = fmt.Sprintf(`data: {"candidates":[{"index":%s,"content":{"parts":[%s{"text":%s}]}}]}`, candidate, strings.Repeat(`{"text":""},`, n), quoted)
	default:
		return BadResponse
	}
	_, err := io.WriteString(s.dst, frame+"\n\n")
	return err
}

func (s *Stream) flushLanes(prefix string) error {
	lanes := make([]string, 0, len(s.tails))
	for lane := range s.tails {
		if strings.HasPrefix(lane, prefix) {
			lanes = append(lanes, lane)
		}
	}
	slices.Sort(lanes)
	for _, lane := range lanes {
		if err := s.flushLane(lane); err != nil {
			return err
		}
	}
	return nil
}

func (s *Stream) flushTails() error { return s.flushLanes("") }
func (s *Stream) endLine() error {
	blank := bytes.Equal(s.line, []byte("\n")) || bytes.Equal(s.line, []byte("\r")) || bytes.Equal(s.line, []byte("\r\n"))
	s.frame = append(s.frame, s.line...)
	s.line = s.line[:0]
	if blank {
		if err := s.emit(); err != nil {
			return err
		}
		s.frame = s.frame[:0]
	}
	return nil
}
func (s *Stream) Write(data []byte) (int, error) {
	n := len(data)
	for len(data) > 0 {
		if s.pendingCR {
			s.pendingCR = false
			if data[0] == '\n' {
				if len(s.frame)+len(s.line) >= 1<<20 {
					return 0, Limit
				}
				s.line = append(s.line, '\n')
				data = data[1:]
			}
			if err := s.endLine(); err != nil {
				return 0, err
			}
			continue
		}
		i := bytes.IndexAny(data, "\r\n")
		if i < 0 {
			if len(s.frame)+len(s.line)+len(data)-1 >= 1<<20 {
				return 0, Limit
			}
			s.line = append(s.line, data...)
			break
		}
		k := i + 1
		if data[i] == '\r' {
			if i+1 < len(data) && data[i+1] == '\n' {
				k++
			} else if i+1 == len(data) {
				s.pendingCR = true
			}
		}
		if len(s.frame)+len(s.line)+k-1 >= 1<<20 {
			return 0, Limit
		}
		s.line = append(s.line, data[:k]...)
		data = data[k:]
		if s.pendingCR {
			break
		}
		if err := s.endLine(); err != nil {
			return 0, err
		}
	}
	return n, nil
}
func (s *Stream) emit() error {
	var data, other []byte
	var multi bool
	frame := s.frame
	for len(frame) > 0 {
		i := bytes.IndexAny(frame, "\r\n")
		line := frame
		if i < 0 {
			frame = nil
		} else {
			line = frame[:i]
			if frame[i] == '\r' && i+1 < len(frame) && frame[i+1] == '\n' {
				frame = frame[i+2:]
			} else {
				frame = frame[i+1:]
			}
		}
		if b, ok := bytes.CutPrefix(line, []byte("data:")); ok {
			if data != nil {
				if !multi {
					data = bytes.Clone(data)
					multi = true
				}
				data = append(data, '\n')
			}
			b = bytes.TrimPrefix(b, []byte(" "))
			if multi {
				data = append(data, b...)
			} else {
				data = b
			}
		} else if len(line) > 0 {
			if v, ok := bytes.CutPrefix(line, []byte("event:")); ok && (bytes.Equal(bytes.TrimSpace(v), []byte("error")) || bytes.Equal(bytes.TrimSpace(v), []byte("response.failed"))) {
				return BadResponse
			}
			other = append(append(other, line...), '\n')
		}
	}
	if s.done && len(data) > 0 {
		return BadResponse
	}
	if len(data) == 0 || bytes.Equal(data, []byte("[DONE]")) {
		if len(data) > 0 {
			if s.events == 0 || len(s.args) > 0 {
				return BadResponse
			}
			if err := s.flushTails(); err != nil {
				return err
			}
			s.done = true
		}
		_, err := s.dst.Write(s.frame)
		return err
	}
	s.events++
	// Skip field traversal if no text lane can start or finish a token.
	// Escape sequences, errors and tool deltas always take the full path.
	if len(s.tails) == 0 && len(s.args) == 0 && (!s.plan.HasMapping() || !s.plan.toolsEnabled()) &&
		bytes.IndexByte(data, '\\') < 0 && !bytes.Contains(data, []byte("error")) && !bytes.Contains(data, []byte("failed")) &&
		(!s.plan.HasMapping() || !bytes.Contains(data, []byte(`["`)) && !bytes.Contains(data, []byte("[["))) && utf8.Valid(data) && gjson.ValidBytes(data) && len(bytes.TrimSpace(data)) > 0 && bytes.TrimSpace(data)[0] == '{' {
		_, err := s.dst.Write(s.frame)
		return err
	}
	r := restorer{plan: s.plan}
	out, err := r.json(data, s)
	if err != nil {
		return err
	}
	if len(r.edits) == 0 {
		_, err = s.dst.Write(s.frame)
		return err
	}
	// Each line of a rewritten SSE payload needs its own field prefix.
	if multi {
		out = bytes.ReplaceAll(out, []byte("\n"), []byte("\ndata: "))
	}
	b := append(other, "data: "...)
	b = append(b, out...)
	b = append(b, '\n', '\n')
	_, err = s.dst.Write(b)
	return err
}
func (s *Stream) Finish() error {
	if s.pendingCR {
		s.pendingCR = false
		if err := s.endLine(); err != nil {
			return err
		}
	}
	if s.events == 0 || len(s.line) > 0 || len(s.frame) > 0 || len(s.args) > 0 {
		return BadResponse
	}
	return s.flushTails()
}

// JSON consumers disagree about duplicate fields (notably tool names).
// Check the entire envelope before applying any tool permission.
func uniqueKeys(v gjson.Result, depth int) bool {
	if depth > 128 {
		return false
	}
	if v.Type != gjson.JSON {
		return true
	}
	object := v.IsObject()
	seen := make(map[string]bool)
	valid := true
	v.ForEach(func(k, x gjson.Result) bool {
		if object {
			if seen[k.Str] || len(seen) >= 8192 {
				valid = false
				return false
			}
			seen[k.Str] = true
		}
		valid = uniqueKeys(x, depth+1)
		return valid
	})
	return valid
}

package privacy

import (
	"strconv"
	"strings"

	"github.com/tidwall/gjson"
)

type document struct {
	*analyzer
	nested int
}

func (d document) walk(v gjson.Result, key, path string, depth int, media bool) error {
	if d.ctx.Err() != nil {
		return Unavailable
	}
	if depth > 128 {
		return Limit
	}
	if v.Type == gjson.Null {
		return nil
	}
	switch key {
	case "conversation", "previous_response_id", "cachedContent", "cached_content", "container_id", "vector_store_ids", "prompt_id", "encrypted_content", "encrypted_reasoning", "encryptedContent", "file_id", "fileUri", "file_uri", "fileData", "file_data", "audio", "input_audio", "video", "video_url", "input_file", "file_url", "audio_url", "remote_url", "image_id", "image_url", "inlineData", "inline_data":
		d.result.Partial = true
		if v.Type != gjson.JSON {
			return nil
		}
		media = true
	}
	switch v.Type {
	case gjson.JSON:
		if v.IsObject() {
			return d.object(v, path, depth, media, false)
		}
		return d.array(v, key, path, depth, media)
	case gjson.Number:
		return d.scan(v.Raw, key, path, nil)
	case gjson.String:
		text := v.Str
		if text == "" {
			return nil
		}
		if strings.Contains(text, "\uFFFD") && strings.Contains(v.Raw, `\u`) {
			return Invalid
		}
		if _, uri := parseDataURI(text); uri || key == "data" || media && key == "url" {
			d.result.Partial = true
			return nil
		}
		switch key {
		case "arguments", "partial_json", "output", "content":
			trimmed := strings.TrimSpace(text)
			if strings.HasPrefix(trimmed, "{") || strings.HasPrefix(trimmed, "[") {
				if gjson.Valid(text) {
					if d.nested >= 8 {
						return Invalid
					}
					d.nested++
					return d.walk(gjson.Parse(text), "", path, 0, false)
				}
				if key == "partial_json" {
					d.result.Partial = true
				}
			}
			if key == "arguments" && !gjson.Valid(text) {
				d.result.Partial = true
			}
		}
		return d.scan(text, key, path, nil)
	}
	return nil
}

func (d document) object(v gjson.Result, path string, depth int, media, joined bool) error {
	switch v.Get("type").Str {
	case "redacted_thinking", "refusal_encrypted", "input_file", "file", "audio", "input_audio", "document", "video", "input_video", "image", "image_url", "input_image", "output_image":
		media = true
		d.result.Partial = true
	}
	seen := make(map[string]bool)
	var err error
	v.ForEach(func(k, x gjson.Result) bool {
		name := k.Str
		if len(seen) >= 8192 || len(name) > 4096 {
			err = Limit
			return false
		}
		if seen[name] || depth == 0 && d.nested == 0 && name != "model" && strings.EqualFold(name, "model") {
			err = Invalid
			return false
		}
		seen[name] = true
		if err = d.scan(name, "", path+"/@key", nil); err != nil {
			return false
		}
		if joined && name == "text" {
			return true
		}
		err = d.walk(x, name, childPath(path, name, false), depth+1, media && (name == "source" || name == "url"))
		return err == nil
	})
	return err
}

func plainText(v gjson.Result) bool {
	if !v.IsObject() || v.Get("text").Type != gjson.String {
		return false
	}
	switch v.Get("type").Str {
	case "", "text", "input_text", "output_text":
	default:
		return false
	}
	return !v.Get("thoughtSignature").Exists() && !v.Get("thought_signature").Exists() && !v.Get("thought").Bool() && !v.Get("role").Exists()
}

func (d document) array(v gjson.Result, key, path string, depth int, media bool) error {
	join := key == "content" || key == "parts" || key == "input" || key == "system"
	var run []gjson.Result
	var index int
	var err error
	flush := func() error {
		first := index - len(run)
		if len(run) > 1 {
			if depth+2 > 128 {
				return Limit
			}
			var text strings.Builder
			blocks := make([]textBlock, 0, len(run))
			for i, x := range run {
				start := text.Len()
				t := x.Get("text")
				if strings.Contains(t.Str, "\uFFFD") && strings.Contains(t.Raw, `\u`) {
					return Invalid
				}
				text.WriteString(t.Str)
				blocks = append(blocks, textBlock{start, text.Len(), first + i})
			}
			if _, uri := parseDataURI(text.String()); uri {
				d.result.Partial = true
			} else if err := d.scan(text.String(), "text", path, blocks); err != nil {
				return err
			}
			for i, x := range run {
				if err := d.object(x, childPath(path, strconv.Itoa(first+i), true), depth+1, media, true); err != nil {
					return err
				}
			}
		} else if len(run) == 1 {
			return d.walk(run[0], key, childPath(path, strconv.Itoa(first), true), depth+1, media)
		}
		return nil
	}
	v.ForEach(func(_, x gjson.Result) bool {
		if join && index >= 8192 {
			err = Limit
			return false
		}
		if join && plainText(x) {
			run = append(run, x)
		} else {
			if len(run) > 0 {
				if err = flush(); err != nil {
					return false
				}
				run = run[:0]
			}
			err = d.walk(x, key, childPath(path, strconv.Itoa(index), true), depth+1, media)
		}
		index++
		return err == nil
	})
	if err != nil {
		return err
	}
	return flush()
}

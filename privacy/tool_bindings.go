package privacy

import (
	"strconv"
	"strings"

	"github.com/tidwall/gjson"
)

// A bridge can erase a changed call ID or turn an unknown block into tool
// index zero. Check the original lanes before translation, then independently
// bind the client lanes at the point where restoration is authorized.
type toolLane struct {
	id, name string
	closed   bool
}

type toolBindings map[string]toolLane

// ToolResponseGuard returns a per-attempt check for the unconverted upstream
// response. Calls without an authorized mapping need no additional traversal.
func (p *Plan) ToolResponseGuard(stream bool) func(gjson.Result, string) bool {
	if !p.HasMapping() || !p.toolsEnabled() {
		return nil
	}
	var lanes toolBindings
	return func(root gjson.Result, event string) bool {
		return uniqueKeys(root, 0) && (!stream || lanes.accept(root, event, true))
	}
}

// Never coerce a missing, fractional or overflowing index to another lane.
func toolIndex(index gjson.Result) bool {
	if index.Type != gjson.Number {
		return false
	}
	_, err := strconv.ParseUint(index.Raw, 10, 31)
	return err == nil
}

func (b *toolBindings) start(lane, id, name string) bool {
	if len(*b) >= 128 || len(id) > 256 || name == "" || len(name) > 256 {
		return false
	}
	if *b == nil {
		*b = make(toolBindings)
	}
	(*b)[lane] = toolLane{id: strings.Clone(id), name: strings.Clone(name)}
	return true
}

func choiceDelta(choice gjson.Result) gjson.Result {
	if delta := choice.Get("delta"); delta.Exists() {
		return delta
	}
	return choice.Get("message")
}

func (b *toolBindings) accept(root gjson.Result, event string, bridged bool) bool {
	kind := root.Get("type").Str
	if kind == "" {
		kind = event
	}
	switch kind {
	case "content_block_start", "content_block_delta", "content_block_stop":
		index := root.Get("index")
		lane := "b" + index.Raw
		call, bound := (*b)[lane]
		switch kind {
		case "content_block_start":
			if bound {
				return false
			}
			block := root.Get("content_block")
			if block.Get("type").Str == "tool_use" {
				return toolIndex(index) && b.start(lane, block.Get("id").Str, block.Get("name").Str)
			}
		case "content_block_delta":
			if root.Get("delta.type").Str == "input_json_delta" {
				return toolIndex(index) && bound && !call.closed
			}
		case "content_block_stop":
			if bound {
				call.closed = true
				(*b)[lane] = call
			}
		}
	}
	valid := true
	root.Get("choices").ForEach(func(_, choice gjson.Result) bool {
		choiceDelta(choice).Get("tool_calls").ForEach(func(_, call gjson.Result) bool {
			ci, ti := choice.Get("index"), call.Get("index")
			// Messages has only one choice: two OpenAI choices sharing a
			// call index must never collapse onto the same translated block.
			if !toolIndex(ci) || !toolIndex(ti) || bridged && ci.Raw != "0" {
				valid = false
				return false
			}
			key := "c" + ci.Raw + "t" + ti.Raw
			id, name := call.Get("id"), call.Get("function.name")
			if prev, bound := (*b)[key]; bound {
				valid = (!id.Exists() || id.Str == prev.id) && (!name.Exists() || name.Str == prev.name)
			} else {
				valid = b.start(key, id.Str, name.Str)
			}
			return valid
		})
		return valid
	})
	return valid
}

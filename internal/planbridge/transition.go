package planbridge

import (
	"cmp"
	"encoding/json"
)

func terminalName(name string) bool {
	switch name {
	case "response.completed", "response.incomplete", "response.failed", "error":
		return true
	}
	return false
}

type descriptor struct {
	Code  string `json:"code"`
	Param string `json:"param"`
	Type  string `json:"type"`
}

type terminalFields struct {
	Tier    json.RawMessage   `json:"service_tier"`
	Error   *descriptor       `json:"error"`
	Usage   json.RawMessage   `json:"usage"`
	Details incompleteDetails `json:"incomplete_details"`
}

type eventHeader struct {
	descriptor
	terminalFields
	Response *responseHeader `json:"response"`
}

type responseHeader struct {
	terminalFields
	Status string      `json:"status"`
	Output outputShape `json:"output"`
}

type outputShape struct {
	array   bool
	invalid bool
}

func (o *outputShape) UnmarshalJSON(raw []byte) error {
	o.array = raw[0] == '['
	o.invalid = !o.array && raw[0] != 'n'
	return nil
}

type terminalKind uint8

const (
	notTerminal terminalKind = iota
	invalidTerminal
	terminalUnverified
	terminalCompleted
	terminalIncomplete
	terminalFailed
)

func hasUsageCounters(raw json.RawMessage, allowCacheOnly bool) bool {
	var counters struct {
		Input  *int64 `json:"input_tokens"`
		Output *int64 `json:"output_tokens"`
		Total  *int64 `json:"total_tokens"`
	}
	if len(raw) == 0 || json.Unmarshal(raw, &counters) != nil {
		return false
	}
	seen := false
	for _, n := range []*int64{counters.Input, counters.Output, counters.Total} {
		if n != nil {
			if *n < 0 {
				return false
			}
			seen = true // Explicit zero is a valid counter.
		}
	}
	if seen || !allowCacheOnly {
		return seen
	}
	u := decodeUsage(raw)
	if u == nil || u.InputTokensDetails == nil {
		return false
	}
	d := u.InputTokensDetails
	return d.CachedTokens != nil || d.CacheWriteTokens != nil || d.CacheWriteTokensDetails != nil
}

// terminal 只描述上游事件。回调、输出模式和完成时机由 adapter 处理。
type terminal struct {
	kind                terminalKind
	tier                string
	usage               json.RawMessage
	code, param, reason string
}

func (ev *eventHeader) classify(name string, err error) terminal {
	if !terminalName(name) && !terminalName(ev.Type) {
		return terminal{kind: notTerminal}
	}
	r := cmp.Or(ev.Response, &responseHeader{})
	valid := err == nil && (ev.Type == "" || ev.Type == name)
	// A broken optional field must not downgrade a failure to passthrough.
	// Conversely a bare event label isn't proof of successful inference.
	failed := name == "error" || name == "response.failed" || ev.Type == "error" || ev.Type == "response.failed" ||
		r.Status == "failed" || r.Error != nil || ev.Error != nil
	rawUsage := r.Usage
	if !rawPresent(rawUsage) {
		rawUsage = ev.Usage
	}
	hasResult := r.Status == "completed" || r.Status == "incomplete" ||
		r.Status == "" && (r.Output.array || r.Details.Reason != "")
	if !hasUsageCounters(rawUsage, failed || hasResult) {
		rawUsage = nil
	} else if r.Status == "" {
		hasResult = true
	}
	if !failed && (!valid || !hasResult) {
		return terminal{kind: invalidTerminal}
	}
	t := terminal{usage: rawUsage}
	if valid && !r.Output.invalid {
		tier := r.Tier
		if !rawPresent(tier) {
			tier = ev.Tier
		}
		if rawPresent(tier) {
			value, _ := rawString(tier)
			t.tier = normalizeTier(value)
		}
	}
	switch {
	case failed:
		t.kind = terminalFailed
		nested := cmp.Or(r.Error, &descriptor{})
		top := cmp.Or(ev.Error, &descriptor{})
		t.code = cmp.Or(nested.Code, top.Code, ev.Code, nested.Type, top.Type)
		t.param = cmp.Or(nested.Param, top.Param, ev.Param)
	case name == "response.incomplete" || r.Status == "incomplete":
		t.kind = terminalIncomplete
		t.reason = cmp.Or(r.Details.Reason, ev.Details.Reason)
	case r.Output.invalid:
		t.kind = terminalUnverified
	default:
		t.kind = terminalCompleted
	}
	return t
}

func (a *adapter) transition(name string, ev *eventHeader, err error) terminalKind {
	t := ev.classify(name, err)
	if t.kind == notTerminal || t.kind == invalidTerminal {
		return t.kind
	}
	a.tier = t.tier
	// Meter before downstream aggregation loses event-level fields or hides
	// missing counters. Chat streams meter their final usage in emitUsage.
	var usage *responseUsage
	meter := a.mode != chatStream && a.observer.OnUsage != nil
	if t.usage != nil && (t.kind == terminalFailed || meter) {
		usage = decodeUsage(t.usage)
		if meter && usage != nil {
			a.observer.OnUsage(*aggregateUsageFrom(usage))
		}
	}
	switch t.kind {
	case terminalFailed:
		if a.observer.OnFailure != nil {
			a.observer.OnFailure(t.code, t.param)
		}
		a.reportTerminal(terminalFailed)
		if a.mode == passthrough {
			a.emitFailure(name, t.code, usage)
		} else {
			a.usage = usage
			a.fail("upstream response failed", t.code)
		}
	case terminalIncomplete:
		if a.observer.OnIncomplete != nil {
			a.observer.OnIncomplete(t.reason)
		}
	}
	return t.kind
}

// Success must survive the mode-specific decoder before it becomes evidence.
func (a *adapter) reportTerminal(kind terminalKind) {
	if kind == terminalCompleted && a.observer.OnCompleted != nil {
		a.observer.OnCompleted()
	}
	if a.tier != "" && a.observer.OnTier != nil {
		a.observer.OnTier(a.tier)
	}
}

func (ev *sseEvent) decodeHeader() (*eventHeader, error) {
	var header eventHeader
	err := json.Unmarshal(ev.data, &header)
	return &header, err
}

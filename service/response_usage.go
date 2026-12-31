package service

import (
	"encoding/json"
	"math"
	"strconv"

	"github.com/atopos31/llmio/internal/planbridge"
	"github.com/tidwall/gjson"
)

type responsesMeter struct {
	usage        planbridge.ResponseTokenUsage
	terminal     string
	hasInput     bool
	hasOutput    bool
	cacheInvalid bool
}

func responseCounter(value gjson.Result) (int64, bool) {
	if value.Type != gjson.Number {
		return 0, false
	}
	n, err := strconv.ParseInt(value.Raw, 10, 64)
	if err != nil || n < 0 {
		return 0, false
	}
	return n, true
}

func (m *responsesMeter) update(snapshot gjson.Result) {
	if !snapshot.IsObject() {
		return
	}
	var next planbridge.ResponseTokenUsage
	var hasInput, hasOutput, hasTotal bool
	next.InputTokens, hasInput = responseCounter(snapshot.Get("input_tokens"))
	next.OutputTokens, hasOutput = responseCounter(snapshot.Get("output_tokens"))
	next.TotalTokens, hasTotal = responseCounter(snapshot.Get("total_tokens"))
	if details := snapshot.Get("input_tokens_details"); details.IsObject() {
		if err := json.Unmarshal([]byte(details.Raw), &next.InputTokensDetails); err != nil {
			next.InputTokensDetails = nil
		}
	}
	if !hasInput {
		next.InputTokens = m.usage.InputTokens
	}
	if !hasOutput {
		next.OutputTokens = m.usage.OutputTokens
	}
	if next.InputTokens > math.MaxInt64-next.OutputTokens {
		return
	}
	m.hasInput = m.hasInput || hasInput
	m.hasOutput = m.hasOutput || hasOutput
	sum := next.InputTokens + next.OutputTokens
	if !hasTotal || next.TotalTokens < sum {
		next.TotalTokens = 0
		recompute := m.hasInput && m.hasOutput && (hasInput || hasOutput)
		if !recompute && m.usage.TotalTokens >= sum {
			next.TotalTokens = m.usage.TotalTokens
		}
	}
	var prevRead, prevWrite *int64
	if hasInput && hasOutput {
		m.usage = next
		m.cacheInvalid = false
	} else {

		if prev := m.usage.InputTokensDetails; prev != nil {
			prevRead, prevWrite = prev.CachedTokens, prev.CacheWriteTokens
		}
		m.usage.InputTokens, m.usage.OutputTokens, m.usage.TotalTokens = next.InputTokens, next.OutputTokens, next.TotalTokens
		m.usage.MergeCacheCounters(next)
	}
	d := m.usage.InputTokensDetails
	if d == nil {
		return
	}
	if m.conflicts(d.CachedTokens, d.CacheWriteTokens) {
		if m.conflicts(prevRead, prevWrite) {
			prevRead = nil
		}
		m.cacheInvalid = true
		d.CachedTokens = prevRead
		if m.conflicts(prevRead, d.CacheWriteTokens) {
			d.CacheWriteTokens = prevWrite
		}
	}
	if d.CachedTokens != nil {
		m.cacheInvalid = false
	} else if snapshot.Get("input_tokens_details.cached_tokens").Type != gjson.Null {
		m.cacheInvalid = true
	}
}

func (m *responsesMeter) conflicts(read, write *int64) bool {
	if read == nil || !m.hasInput && m.usage.TotalTokens == 0 {
		return false
	}
	limit := m.usage.InputTokens
	if m.usage.TotalTokens > 0 {
		bound := m.usage.TotalTokens - m.usage.OutputTokens
		if !m.hasInput || bound < limit {
			limit = bound
		}
	}
	return *read > limit || (write != nil && *write > limit-*read)
}

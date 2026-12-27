package modelmeta

import (
	"cmp"
	"slices"

	"github.com/atopos31/llmio/models"
)

// LookupDiscovery 从已有内存快照中查找与当前上游+模型强匹配的条目。
//
// 与 Suggest 的关键区别：
//   - 绝不调用 Manager.Catalog：不会发起下载，也不会为过期缓存启动后台刷新；
//     只读取此刻缓存里已经存在的快照。
//   - 只接受可信的明确上游+模型命中：跳过按协议类型兜底的渠道、弱别名
//     （尾名/去后缀/去日期/点横线等）以及跨渠道同名；类型兜底不能作为
//     公开能力声明的依据。
//   - 按策略里来源顺序取第一个强命中作为主条目。后续低优先源只有在也
//     强命中时才用于补缺：只补主条目未知（nil / 空）的能力字段，不覆盖
//     已有值（含明确 false），也不合并任何价格字段。
func (m *Manager) LookupDiscovery(q Query, policy models.ModelAutofillPolicy) (Entry, bool) {
	if !policy.Enabled {
		return Entry{}, false
	}
	baseURL := baseURLFromConfig(q.ProviderConfig)
	var merged Entry
	var found, reasoningLocked bool
	for _, cat := range m.snapshots(eligibleSources(policy, hostOf(baseURL))) {
		refs := alignProviders(cat, q.ProviderType, baseURL)
		hit := cat.match(refs, q.ProviderModel, policy.AllowDeprecated, true)
		if hit.entry == nil {
			continue
		}
		entry := *hit.entry
		locked := applyOfficialReasoning(&entry, q.ProviderType)
		if !found {
			merged = entry
			found = true
		} else {
			merged.fillMissing(entry, reasoningLocked)
		}
		reasoningLocked = reasoningLocked || locked
	}
	return cloneEntry(merged), found
}

func (e *Entry) fillMissing(src Entry, reasoningLocked bool) {
	e.ToolCall = cmp.Or(e.ToolCall, src.ToolCall)
	e.StructuredOutput = cmp.Or(e.StructuredOutput, src.StructuredOutput)
	e.Image = cmp.Or(e.Image, src.Image)
	e.PDF = cmp.Or(e.PDF, src.PDF)
	e.ContextLimit = cmp.Or(e.ContextLimit, src.ContextLimit)
	e.OutputLimit = cmp.Or(e.OutputLimit, src.OutputLimit)
	if reasoningLocked {
		return
	}
	e.Reasoning = cmp.Or(e.Reasoning, src.Reasoning)
	e.DefaultReasoningEffort = cmp.Or(e.DefaultReasoningEffort, src.DefaultReasoningEffort)
	if len(e.ReasoningEfforts) == 0 && len(src.ReasoningEfforts) > 0 {
		e.ReasoningEfforts = src.ReasoningEfforts
	}
}

func (m *Manager) snapshots(names []string) []*Catalog {
	m.mu.Lock()
	defer m.mu.Unlock()
	snapshots := make([]*Catalog, 0, len(names))
	for _, name := range names {
		if state := m.sources[name]; state != nil && state.cat != nil {
			snapshots = append(snapshots, state.cat)
		}
	}
	return snapshots
}

func cloneValue[T any](p *T) *T {
	if p == nil {
		return nil
	}
	return new(*p)
}

func cloneEntry(e Entry) Entry {
	e.ToolCall = cloneValue(e.ToolCall)
	e.StructuredOutput = cloneValue(e.StructuredOutput)
	e.Image = cloneValue(e.Image)
	e.Reasoning = cloneValue(e.Reasoning)
	e.PDF = cloneValue(e.PDF)
	e.ReasoningEfforts = slices.Clone(e.ReasoningEfforts)
	e.InputPrice = cloneValue(e.InputPrice)
	e.CacheReadPrice = cloneValue(e.CacheReadPrice)
	e.OutputPrice = cloneValue(e.OutputPrice)
	return e
}

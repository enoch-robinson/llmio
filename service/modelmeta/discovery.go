package modelmeta

import (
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
	policy = normalizePolicy(policy)
	baseURL := baseURLFromConfig(q.ProviderConfig)
	baseHost := hostOf(baseURL)

	type cachedSnapshot struct {
		name string
		cat  *Catalog
	}
	// 只在取快照时持有锁；实际匹配在锁外进行，避免慢查询阻塞刷新/其他请求。
	m.mu.Lock()
	snapshots := make([]cachedSnapshot, 0, len(policy.Sources))
	for _, name := range policy.Sources {
		if cat := m.cache[name]; cat != nil {
			snapshots = append(snapshots, cachedSnapshot{name: name, cat: cat})
		}
	}
	m.mu.Unlock()

	var merged Entry
	found := false
	reasoningLocked := false
	for _, snapshot := range snapshots {
		if !sourceEligibleForHost(snapshot.name, baseHost) {
			continue
		}
		refs := alignProviders(snapshot.cat, q.ProviderType, baseURL)
		if len(refs) == 0 {
			continue
		}
		entry, ok := lookupTrustedDiscoveryEntry(snapshot.cat, refs, q.ProviderModel, policy.AllowDeprecated)
		if !ok {
			continue
		}
		entryLocked := applyOfficialReasoning(&entry, q.ProviderType)
		if !found {
			merged = cloneEntry(entry)
			found = true
			reasoningLocked = entryLocked
			continue
		}
		if reasoningLocked {
			// 已按协议约束，后续来源只能补其他字段。
			entry.Reasoning, entry.ReasoningEfforts, entry.DefaultReasoningEffort = nil, nil, ""
		}
		fillMissingEntry(&merged, entry)
		if entryLocked {
			reasoningLocked = true
		}
	}
	return merged, found
}

// lookupTrustedDiscoveryEntry 只接受 base_url/host_alias 对齐的明确上游，
// 且模型命中不能是弱别名、去版本、后缀归一化或跨渠道同名。
func lookupTrustedDiscoveryEntry(cat *Catalog, refs []providerRef, model string, allowDeprecated bool) (Entry, bool) {
	for _, ref := range refs {
		if ref.Rule == ProviderRuleTypeFallback {
			continue
		}
		idx, rule, weakAlias, ok := cat.lookupInProviderDetailed(ref.ID, model)
		if !ok || rule == RuleCrossProvider {
			continue
		}
		modelWeak := isWeakModelRule(rule)
		if rule == RuleIDPrefix {
			modelWeak = weakAlias
		}
		if modelWeak {
			continue
		}
		entry := cat.entries[idx]
		if entry.Status == "deprecated" && !allowDeprecated {
			continue
		}
		return entry, true
	}
	return Entry{}, false
}

func cloneValue[T any](p *T) *T {
	if p == nil {
		return nil
	}
	return new(*p)
}

func cloneEntry(e Entry) Entry {
	out := e
	out.ToolCall = cloneValue(e.ToolCall)
	out.StructuredOutput = cloneValue(e.StructuredOutput)
	out.Image = cloneValue(e.Image)
	out.Reasoning = cloneValue(e.Reasoning)
	out.PDF = cloneValue(e.PDF)
	out.ReasoningEfforts = slices.Clone(e.ReasoningEfforts)
	out.InputPrice = cloneValue(e.InputPrice)
	out.CacheReadPrice = cloneValue(e.CacheReadPrice)
	out.OutputPrice = cloneValue(e.OutputPrice)
	return out
}

// fillMissingEntry 只补能力/上限类未知字段。身份字段、状态与价格组
// （InputPrice / CacheReadPrice / OutputPrice / Currency / PriceReferenceOnly）
// 一律保持主条目的值，不从低优先源合并。
func fillMissingEntry(dst *Entry, src Entry) {
	fillBool := func(d **bool, s *bool) {
		if *d == nil && s != nil {
			*d = new(*s)
		}
	}
	fillBool(&dst.ToolCall, src.ToolCall)
	fillBool(&dst.StructuredOutput, src.StructuredOutput)
	fillBool(&dst.Image, src.Image)
	fillBool(&dst.Reasoning, src.Reasoning)
	fillBool(&dst.PDF, src.PDF)
	if len(dst.ReasoningEfforts) == 0 && len(src.ReasoningEfforts) > 0 {
		dst.ReasoningEfforts = slices.Clone(src.ReasoningEfforts)
	}
	if dst.DefaultReasoningEffort == "" && src.DefaultReasoningEffort != "" {
		dst.DefaultReasoningEffort = src.DefaultReasoningEffort
	}
	if dst.ContextLimit == 0 && src.ContextLimit != 0 {
		dst.ContextLimit = src.ContextLimit
	}
	if dst.OutputLimit == 0 && src.OutputLimit != 0 {
		dst.OutputLimit = src.OutputLimit
	}
}

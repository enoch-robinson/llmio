package modelmeta

import (
	"slices"
	"strings"

	"github.com/atopos31/llmio/consts"
)

// SourceOfficial 是人工核实过的官方模型元数据来源。
// 它只给出已确认的公开能力，不包含价格或任何上游私有字段。
const SourceOfficial = "official"

// officialReasoning 是一个已核实官方模型的推理等级事实。
//
// 各协议列表分开保存且只填已确认的协议：Astra 只确认普通 Chat 的低到
// xhigh（不含 max）与 Responses；Terra/Luna 只确认 Responses（额外含 none），
// 不推断 Chat 档位；Claude 只在原生 Messages 上生效。列表本身已按升序写好，
// 使用时不再重复规范化或扩展。
type officialReasoning struct {
	vendor        string
	defaultEffort string
	chat          []string
	responses     []string
	messages      []string
}

var officialReasonings = map[string]officialReasoning{
	"gpt-6-3-astra": {
		vendor:        "openai",
		defaultEffort: "medium",
		chat:          []string{"low", "medium", "high", "xhigh"},
		responses:     []string{"low", "medium", "high", "xhigh", "max"},
	},
	"gpt-6-1-terra": {
		vendor:        "openai",
		defaultEffort: "medium",
		responses:     []string{"none", "low", "medium", "high", "xhigh", "max"},
	},
	"gpt-6-luna": {
		vendor:        "openai",
		defaultEffort: "medium",
		responses:     []string{"none", "low", "medium", "high", "xhigh", "max"},
	},
	"claude-opus-5-6": {
		vendor:        "anthropic",
		defaultEffort: "medium",
		messages:      []string{"low", "medium", "high", "xhigh", "max"},
	},
	"claude-sonnet-5-6": {
		vendor:        "anthropic",
		defaultEffort: "medium",
		messages:      []string{"low", "medium", "high", "xhigh", "max"},
	},
	"claude-opus-4-6": {
		vendor:        "anthropic",
		defaultEffort: "high",
		messages:      []string{"low", "medium", "high", "max"},
	},
	"claude-sonnet-4-6": {
		vendor:        "anthropic",
		defaultEffort: "high",
		messages:      []string{"low", "medium", "high", "max"},
	},
}

var officialEffortOrder = []string{"none", "minimal", "low", "medium", "high", "xhigh", "max"}

// normalizeOfficialName 只做大小写与点/短横线等价，不做日期、后缀或相似度
// 猜测：官方例外本身是精确模型表，允许的仅是同一 id 的常见写法差异。
func normalizeOfficialName(name string) string {
	name = strings.TrimSpace(strings.ToLower(name))
	name = strings.TrimPrefix(name, "models/")
	return strings.ReplaceAll(name, ".", "-")
}

func officialSpecForModel(model string) (officialReasoning, bool) {
	name := normalizeOfficialName(model)
	if spec, ok := officialReasonings[name]; ok {
		return spec, true
	}
	if i := strings.Index(name, "/"); i > 0 {
		prefix, rest := name[:i], name[i+1:]
		if spec, ok := officialReasonings[rest]; ok && spec.vendor == prefix {
			return spec, true
		}
	}
	return officialReasoning{}, false
}

// officialCatalogEntryMatches 只接受指定官方厂商的精确模型 ID，可带该厂商的
// openai/ 或 anthropic/ 前缀；其他渠道的同名项不参与官方预览合并。
func officialCatalogEntryMatches(entry Entry, spec officialReasoning, model string) bool {
	if entry.Provider != spec.vendor {
		return false
	}
	entryName := normalizeOfficialName(entry.Model)
	entryName = strings.TrimPrefix(entryName, spec.vendor+"/")
	target := normalizeOfficialName(model)
	target = strings.TrimPrefix(target, spec.vendor+"/")
	return entryName == target
}

// officialNameReasoning 给“仅按逻辑模型名”的管理端预览返回已确认协议的
// 保守交集：没有任何上游/协议信息时，只展示拿到明确代表集的等级，不把未
// 确认的协议档位补进来。冲突或未知不猜。
func officialNameReasoning(name string) ([]string, string, bool) {
	spec, ok := officialSpecForModel(name)
	if !ok {
		return nil, "", false
	}
	var sets [][]string
	if len(spec.chat) > 0 {
		sets = append(sets, spec.chat)
	}
	if len(spec.responses) > 0 {
		sets = append(sets, spec.responses)
	}
	if len(spec.messages) > 0 {
		sets = append(sets, spec.messages)
	}
	if len(sets) == 0 {
		return nil, "", false
	}
	common := append([]string(nil), sets[0]...)
	for _, set := range sets[1:] {
		common = slices.DeleteFunc(common, func(level string) bool { return !slices.Contains(set, level) })
	}
	if len(common) == 0 {
		return nil, "", false
	}
	defaultEffort := spec.defaultEffort
	if defaultEffort != "" && !slices.Contains(common, defaultEffort) {
		defaultEffort = ""
	}
	return common, defaultEffort, true
}

// verifiedOfficialReasoning 只在可靠实际上游匹配（已核对的上游 id + 原生协议）
// 时补齐官方核实的推理等级。只接受已确认的协议：OpenAI 普通 Chat 与
// Responses；Terra/Luna 仅 Responses，不推断 Chat 或决策协议；Claude 只限
// 原生 Messages。
func verifiedOfficialReasoning(provider, providerType, model string) ([]string, string, bool) {
	spec, ok := officialSpecForModel(model)
	if !ok || spec.vendor != provider {
		return nil, "", false
	}
	var levels []string
	switch providerType {
	case consts.StyleOpenAI:
		levels = spec.chat
	case consts.StyleOpenAIRes:
		levels = spec.responses
	case consts.StyleAnthropic:
		levels = spec.messages
	}
	// 命中型号但协议未核实，空集合也要约束通用目录。
	defaultEffort := spec.defaultEffort
	if defaultEffort != "" && !slices.Contains(levels, defaultEffort) {
		defaultEffort = ""
	}
	return levels, defaultEffort, true
}

// intersectOfficialEfforts 取目录等级与已核实协议范围的交集。allowed 保持
// 官方固定顺序；目录里不在 allowed 内的等级不能突破协议范围。
func intersectOfficialEfforts(catalog, allowed []string) []string {
	if len(catalog) == 0 || len(allowed) == 0 {
		return nil
	}
	present := make(map[string]bool, len(catalog))
	for _, level := range catalog {
		present[level] = true
	}
	out := make([]string, 0, len(allowed))
	for _, level := range allowed {
		if present[level] {
			out = append(out, level)
		}
	}
	return out
}

// canonicalOfficialEfforts 仅用于目录条目间的顺序归一化与比较；官方已核实
// 列表按固定顺序写死，不经过这里。
func canonicalOfficialEfforts(in []string) []string {
	if len(in) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(in))
	for _, level := range in {
		seen[level] = true
	}
	out := make([]string, 0, len(seen))
	for _, level := range officialEffortOrder {
		if seen[level] {
			out = append(out, level)
		}
	}
	return out
}

// applyOfficialReasoning 把核实过的推理等级补到一条可信匹配条目上。
// 调用方必须已经确认上游主机/协议是可靠的实际上游匹配。
//
// 只补缺或在已核实协议范围内收窄：目录明确 reasoning=false 保持 false 且不
// 带等级；目录提供等级时与官方协议范围取交集，绝不扩大到协议之外；交集为空
// 时清空等级并返回 locked=true，阻止后续来源再补出不相交的等级。返回 true
// 表示推理字段已被约束，调用方合并后续来源时不得再填这些字段。
func applyOfficialReasoning(entry *Entry, providerType string) bool {
	if entry == nil {
		return false
	}
	efforts, defaultEffort, ok := verifiedOfficialReasoning(entry.Provider, providerType, entry.Model)
	if !ok {
		return false
	}
	if len(efforts) == 0 || (entry.Reasoning != nil && !*entry.Reasoning) {
		entry.ReasoningEfforts = nil
		entry.DefaultReasoningEffort = ""
		return true
	}
	if len(entry.ReasoningEfforts) > 0 {
		intersected := intersectOfficialEfforts(entry.ReasoningEfforts, efforts)
		entry.ReasoningEfforts = intersected
		if len(intersected) == 0 {
			entry.DefaultReasoningEffort = ""
			return true
		}
		if entry.Reasoning == nil {
			entry.Reasoning = new(true)
		}
		if entry.DefaultReasoningEffort != "" && !slices.Contains(intersected, entry.DefaultReasoningEffort) {
			entry.DefaultReasoningEffort = ""
		}
		return true
	}
	entry.Reasoning = new(true)
	entry.ReasoningEfforts = slices.Clone(efforts)
	if entry.DefaultReasoningEffort == "" {
		entry.DefaultReasoningEffort = defaultEffort
	} else if !slices.Contains(entry.ReasoningEfforts, entry.DefaultReasoningEffort) {
		entry.DefaultReasoningEffort = ""
	}
	return true
}

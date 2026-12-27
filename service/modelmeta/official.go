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

var (
	terraLuna = officialReasoning{
		vendor:        "openai",
		defaultEffort: "medium",
		responses:     []string{"none", "low", "medium", "high", "xhigh", "max"},
	}
	claude56 = officialReasoning{
		vendor:        "anthropic",
		defaultEffort: "medium",
		messages:      []string{"low", "medium", "high", "xhigh", "max"},
	}
	claude46 = officialReasoning{
		vendor:        "anthropic",
		defaultEffort: "high",
		messages:      []string{"low", "medium", "high", "max"},
	}
)

var officialReasonings = map[string]officialReasoning{
	"gpt-6-3-astra": {
		vendor:        "openai",
		defaultEffort: "medium",
		chat:          []string{"low", "medium", "high", "xhigh"},
		responses:     []string{"low", "medium", "high", "xhigh", "max"},
	},
	"gpt-6-1-terra":     terraLuna,
	"gpt-6-luna":        terraLuna,
	"claude-opus-5-6":   claude56,
	"claude-sonnet-5-6": claude56,
	"claude-opus-4-6":   claude46,
	"claude-sonnet-4-6": claude46,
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

func (spec officialReasoning) commonEfforts() []string {
	var common []string
	for _, levels := range [][]string{spec.chat, spec.responses, spec.messages} {
		if len(levels) == 0 {
			continue
		}
		if common == nil {
			common = slices.Clone(levels)
		} else {
			common = intersectOfficialEfforts(levels, common)
		}
	}
	return common
}

// intersectOfficialEfforts 取目录等级与已核实协议范围的交集。allowed 保持
// 官方固定顺序；目录里不在 allowed 内的等级不能突破协议范围。
func intersectOfficialEfforts(catalog, allowed []string) []string {
	if len(catalog) == 0 || len(allowed) == 0 {
		return nil
	}
	out := make([]string, 0, len(allowed))
	for _, level := range allowed {
		if slices.Contains(catalog, level) {
			out = append(out, level)
		}
	}
	return out
}

func canonicalOfficialEfforts(in []string) []string {
	return intersectOfficialEfforts(in, officialEffortOrder)
}

// applyOfficialReasoning 把核实过的推理等级补到一条可信匹配条目上。
// 调用方必须已经确认上游主机/协议是可靠的实际上游匹配。
//
// 只补缺或在已核实协议范围内收窄：目录明确 reasoning=false 保持 false 且不
// 带等级；目录提供等级时与官方协议范围取交集，绝不扩大到协议之外；交集为空
// 时清空等级并返回 locked=true，阻止后续来源再补出不相交的等级。返回 true
// 表示推理字段已被约束，调用方合并后续来源时不得再填这些字段。
func applyOfficialReasoning(entry *Entry, providerType string) bool {
	spec, ok := officialSpecForModel(entry.Model)
	if !ok || spec.vendor != entry.Provider {
		return false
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
	switch {
	case len(levels) == 0 || (entry.Reasoning != nil && !*entry.Reasoning):
		entry.ReasoningEfforts = nil
	case len(entry.ReasoningEfforts) > 0:
		entry.ReasoningEfforts = intersectOfficialEfforts(entry.ReasoningEfforts, levels)
	default:
		entry.ReasoningEfforts = slices.Clone(levels)
		if entry.DefaultReasoningEffort == "" {
			entry.DefaultReasoningEffort = spec.defaultEffort
		}
	}
	if len(entry.ReasoningEfforts) > 0 {
		entry.Reasoning = new(true)
	}
	if !slices.Contains(entry.ReasoningEfforts, entry.DefaultReasoningEffort) {
		entry.DefaultReasoningEffort = ""
	}
	return true
}

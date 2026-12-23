package modelmeta

import (
	"context"
	"errors"
	"slices"
	"strings"

	"github.com/atopos31/llmio/models"
)

// 仅按名称解析额外出现的原因。前三个沿用建议查询的 reason 取值，
// conflict / disabled 只在这个管理端预览路径出现。
const (
	ReasonNameConflict = "conflict"
	ReasonDisabled     = "disabled"
)

// NameMetadata 是管理端按逻辑模型名预览到的公开元数据。
//
// 字段集合刻意只包含 ModelDiscovery 中可自动推断的公开项：不含显示名、
// 说明、价格、内部备注、上游 id 或采购信息。nil / 0 / 空表示未知，前端
// 不应把它们当成明确否定。
type NameMetadata struct {
	Preparing bool   `json:"preparing,omitempty"`
	Matched   bool   `json:"matched"`
	Reason    string `json:"reason,omitempty"`

	Source string `json:"source,omitempty"`
	Model  string `json:"model,omitempty"`

	ContextLimit           int      `json:"context_limit,omitempty"`
	OutputLimit            int      `json:"output_limit,omitempty"`
	Reasoning              *bool    `json:"reasoning,omitempty"`
	SupportsPDFInput       *bool    `json:"supports_pdf_input,omitempty"`
	ReasoningEfforts       []string `json:"reasoning_efforts,omitempty"`
	DefaultReasoningEffort string   `json:"default_reasoning_effort,omitempty"`
}

// ResolveByName 按逻辑模型名精确解析公开元数据。
//
// 复用已启用的**通用目录**（models.dev / litellm）缓存与后台拉取：目录请求
// 只访问固定公共地址，绝不会把逻辑模型名作为查询参数发给第三方。只在各自
// 官方主机上使用的渠道目录（vercel / huggingface）没有主机信息，因此跳过。
// 已核实官方例外优先返回；目录中同名条目必须精确同名且公开字段完全一致，
// 有冲突或未知时返回未命中而不是任选一条。
func (m *Manager) ResolveByName(ctx context.Context, name string, policy models.ModelAutofillPolicy) NameMetadata {
	name = strings.TrimSpace(name)
	if name == "" {
		return NameMetadata{Matched: false, Reason: ReasonNoModelMatch}
	}
	if !policy.Enabled {
		return NameMetadata{Matched: false, Reason: ReasonDisabled}
	}
	spec, official := officialSpecForModel(name)
	policy = normalizePolicy(policy)
	var matches []resolveMatch
	unavailable := false
	deprecatedSeen := false

	for _, sourceName := range policy.Sources {
		// 没有渠道主机时，渠道专属官方目录不适用；也不因名称解析触发它们。
		if !sourceEligibleForHost(sourceName, "") {
			continue
		}
		cat, err := m.Catalog(ctx, sourceName)
		if err != nil {
			if errors.Is(err, ErrCatalogPreparing) {
				unavailable = true
			}
			continue
		}
		if cat == nil {
			continue
		}
		for _, entry := range cat.entries {
			// 按名称精确匹配，不做大小写、日期、后缀或相似度归一化。
			if official {
				if !officialCatalogEntryMatches(entry, spec, name) {
					continue
				}
			} else if entry.Model != name {
				continue
			}
			if entry.Status == "deprecated" && !policy.AllowDeprecated {
				deprecatedSeen = true
				continue
			}
			matches = append(matches, resolveMatch{source: cat.Source, entry: entry})
		}
	}

	if official && (len(matches) > 0 || !deprecatedSeen) {
		out := resolveOfficialByName(name, matches)
		out.Preparing = unavailable
		return out
	}
	if len(matches) > 0 {
		first := matches[0]
		for _, other := range matches[1:] {
			if !samePublicMetadata(first.entry, other.entry) {
				return NameMetadata{Reason: ReasonNameConflict, Preparing: unavailable}
			}
		}
		out := nameMetadataFromEntry(first.source, first.entry)
		out.Preparing = unavailable
		return out
	}
	switch {
	case deprecatedSeen:
		return NameMetadata{Reason: ReasonDeprecatedModel, Preparing: unavailable}
	case unavailable:
		return NameMetadata{Matched: false, Reason: ReasonCatalogUnavailable}
	default:
		return NameMetadata{Matched: false, Reason: ReasonNoModelMatch}
	}
}

type resolveMatch struct {
	source string
	entry  Entry
}

// resolveOfficialByName 在已启用的通用目录里优先取**同厂商精确 ID** 的安全
// 字段（上下文、输出上限、PDF 等），再用已核实官方规则补齐推理等级；目录
// 缺失或同厂商结果冲突时仍保留官方推理信息。其他渠道的同名模型不参与合并，
// 避免把别家限制当成官方模型的限制。
func resolveOfficialByName(name string, matches []resolveMatch) NameMetadata {
	efforts, defaultEffort, hasOfficial := officialNameReasoning(name)
	out := NameMetadata{Matched: true, Source: SourceOfficial, Model: name}
	if hasOfficial {
		out.Reasoning = new(true)
		out.ReasoningEfforts = append([]string(nil), efforts...)
		out.DefaultReasoningEffort = defaultEffort
	}

	if len(matches) > 0 {
		first := matches[0]
		consistent := true
		for _, other := range matches[1:] {
			if !samePublicMetadata(first.entry, other.entry) {
				consistent = false
				break
			}
		}
		if consistent {
			entry := first.entry
			out.Source = first.source
			out.Model = entry.Model
			out.ContextLimit = entry.ContextLimit
			out.OutputLimit = entry.OutputLimit
			out.SupportsPDFInput = cloneValue(entry.PDF)
			if entry.DefaultReasoningEffort != "" {
				out.DefaultReasoningEffort = entry.DefaultReasoningEffort
			}
		}
	}
	// 其他字段冲突时，仍须保留各来源对推理等级的限制。
	for _, match := range matches {
		entry := match.entry
		if entry.Reasoning != nil && !*entry.Reasoning {
			out.Reasoning = new(false)
			out.ReasoningEfforts = nil
			break
		}
		if len(entry.ReasoningEfforts) > 0 {
			out.ReasoningEfforts = intersectOfficialEfforts(entry.ReasoningEfforts, out.ReasoningEfforts)
		}
		if entry.DefaultReasoningEffort != "" && entry.DefaultReasoningEffort != out.DefaultReasoningEffort {
			out.DefaultReasoningEffort = ""
		}
	}
	if !slices.Contains(out.ReasoningEfforts, out.DefaultReasoningEffort) {
		out.DefaultReasoningEffort = ""
	}
	return out
}

func nameMetadataFromEntry(source string, entry Entry) NameMetadata {
	out := NameMetadata{
		Matched:                true,
		Source:                 source,
		Model:                  entry.Model,
		ContextLimit:           entry.ContextLimit,
		OutputLimit:            entry.OutputLimit,
		Reasoning:              cloneValue(entry.Reasoning),
		SupportsPDFInput:       cloneValue(entry.PDF),
		ReasoningEfforts:       canonicalOfficialEfforts(entry.ReasoningEfforts),
		DefaultReasoningEffort: entry.DefaultReasoningEffort,
	}
	if out.Reasoning != nil && !*out.Reasoning {
		out.ReasoningEfforts = nil
	} else if len(out.ReasoningEfforts) > 0 {
		out.Reasoning = new(true)
	}
	if out.DefaultReasoningEffort != "" && !slices.Contains(out.ReasoningEfforts, out.DefaultReasoningEffort) {
		out.DefaultReasoningEffort = ""
	}
	return out
}

// samePublicMetadata 只比较会展示给管理端预览的公开能力，不比较价格、
// provider、来源或状态——那些字段不属于这个响应契约。
func samePublicMetadata(a, b Entry) bool {
	if a.ContextLimit != b.ContextLimit || a.OutputLimit != b.OutputLimit {
		return false
	}
	if !equalBoolPtr(a.Reasoning, b.Reasoning) || !equalBoolPtr(a.PDF, b.PDF) {
		return false
	}
	if a.DefaultReasoningEffort != b.DefaultReasoningEffort {
		return false
	}
	return slices.Equal(canonicalOfficialEfforts(a.ReasoningEfforts), canonicalOfficialEfforts(b.ReasoningEfforts))
}

func equalBoolPtr(a, b *bool) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}

package modelmeta

import (
	"context"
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
	var matches []*Entry
	var source string
	var unavailable, deprecatedSeen, conflict bool
	for read := range m.catalogs(policy, "") {
		if read.cat == nil {
			unavailable = true
			continue
		}
		for i := range read.cat.entries {
			entry := &read.cat.entries[i]
			if official {
				if !officialCatalogEntryMatches(*entry, spec, name) {
					continue
				}
			} else if entry.Model != name {
				continue
			}
			if entry.blocked(policy.AllowDeprecated) {
				deprecatedSeen = true
				continue
			}
			if len(matches) == 0 {
				source = read.cat.Source
			} else if !conflict && !samePublicMetadata(*matches[0], *entry) {
				conflict = true
			}
			matches = append(matches, entry)
		}
	}

	var out NameMetadata
	switch {
	case len(matches) == 0 && deprecatedSeen:
		out.Reason = ReasonDeprecatedModel
	case official:
		out.Matched = true
		out.Source = SourceOfficial
		out.Model = name
		if len(matches) != 0 && !conflict {
			out = nameMetadataFromEntry(source, *matches[0])
		}
		out.applyOfficial(spec, matches)
	case conflict:
		out.Reason = ReasonNameConflict
	case len(matches) != 0:
		out = nameMetadataFromEntry(source, *matches[0])
		if out.Reasoning != nil && !*out.Reasoning {
			out.ReasoningEfforts = nil
		} else if len(out.ReasoningEfforts) > 0 {
			out.Reasoning = new(true)
		}
	case unavailable:
		return NameMetadata{Reason: ReasonCatalogUnavailable}
	default:
		out.Reason = ReasonNoModelMatch
	}
	if !slices.Contains(out.ReasoningEfforts, out.DefaultReasoningEffort) {
		out.DefaultReasoningEffort = ""
	}
	out.Preparing = unavailable
	return out
}

func (out *NameMetadata) applyOfficial(spec officialReasoning, matches []*Entry) {
	out.Reasoning = new(true)
	out.ReasoningEfforts = spec.commonEfforts()
	if out.DefaultReasoningEffort == "" {
		out.DefaultReasoningEffort = spec.defaultEffort
	}
	// 其他字段冲突时，仍须保留各来源对推理等级的限制。
	for _, entry := range matches {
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
}

func nameMetadataFromEntry(source string, entry Entry) NameMetadata {
	return NameMetadata{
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
}

// samePublicMetadata 只比较会展示给管理端预览的公开能力，不比较价格、
// provider、来源或状态——那些字段不属于这个响应契约。
func samePublicMetadata(a, b Entry) bool {
	if a.ContextLimit != b.ContextLimit || a.OutputLimit != b.OutputLimit {
		return false
	}
	if !equalPtr(a.Reasoning, b.Reasoning) || !equalPtr(a.PDF, b.PDF) {
		return false
	}
	if a.DefaultReasoningEffort != b.DefaultReasoningEffort {
		return false
	}
	return slices.Equal(canonicalOfficialEfforts(a.ReasoningEfforts), canonicalOfficialEfforts(b.ReasoningEfforts))
}

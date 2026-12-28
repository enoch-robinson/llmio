package modelmeta

import (
	"cmp"
	"net/url"
	"strings"
)

// 模型 id 归一化的规则名，也就是响应里的 match_rule。
const (
	RuleExact         = "exact"
	RuleCase          = "case"
	RuleModelsPrefix  = "models_prefix"
	RuleSuffixStrip   = "suffix_strip"
	RuleDateStrip     = "date_strip"
	RuleDotDash       = "dot_dash"
	RuleIDPrefix      = "id_prefix"
	RuleCrossProvider = "cross_provider"
)

// 上游对齐的规则名，也就是响应里的 provider_match_rule。
const (
	// ProviderRuleBaseURL 是按 base_url 精确命中 models.dev 的 api 字段。
	ProviderRuleBaseURL = "base_url"
	// ProviderRuleHostAlias 是按主机名命中（含手工别名表）。
	ProviderRuleHostAlias = "host_alias"
	// ProviderRuleTypeFallback 是按 llmio 的协议类型兜底。最容易误配——
	// 任何 OpenAI 兼容上游都会被判成 openai——所以它只在模型 id 也命中时
	// 才被采用（§3.3 第 3 条）。
	ProviderRuleTypeFallback = "type_fallback"
)

// 归一化只认得这两个后缀。计划里点名的是 :free / :batch；
// 其余带冒号的形态（如 :thinking）在源里是**另一个模型**，不是同一个模型的
// 变体，去掉冒号会把它们混成一谈。
var knownSuffixes = []string{":free", ":batch"}

// normalizeForm 是一步归一化的结果。
type normalizeForm struct {
	value string
	rule  string
}

// normalizeForms 返回按代价递增的归一化形态：第一步是原样，其后每一步都在
// 前一步的结果上再动一刀，且**不重复记录没有产生变化的步**。
//
// 不重复记录是刻意的：查询已经是小写时报 case 就是在编一个没发生过的变换。
// 报出来的 rule 因此是"第一个真正造成差异的步"。
func normalizeForms(model string) []normalizeForm {
	forms := []normalizeForm{{value: model, rule: RuleExact}}
	current := model

	appendStep := func(next, rule string) {
		if next == "" || next == current {
			return
		}
		current = next
		forms = append(forms, normalizeForm{value: next, rule: rule})
	}

	appendStep(lowerID(model), RuleCase)
	appendStep(strings.TrimPrefix(current, "models/"), RuleModelsPrefix)
	appendStep(trimKnownSuffix(current), RuleSuffixStrip)
	appendStep(trimDateSuffix(current), RuleDateStrip)
	appendStep(swapDotDash(current), RuleDotDash)
	return forms
}

func lowerID(s string) string { return strings.ToLower(s) }

// trimKnownSuffix 去掉结尾的 :free / :batch。大小写不敏感，
// 因为它在不同源里的写法并不统一。
func trimKnownSuffix(s string) string {
	return s[:len(s)-len(billingSuffix(s))]
}

// trimDateSuffix 去掉结尾的 -YYYYMMDD。
//
// 只看"最后一节是 8 个数字"，不校验它是不是一个真实日期：源里出现过的形态
// 就是 -20250929 这种，多一层日历校验只会多一处可能与源不一致的地方。
func trimDateSuffix(s string) string {
	i := strings.LastIndex(s, "-")
	if i <= 0 {
		return s
	}
	tail := s[i+1:]
	if len(tail) != 8 {
		return s
	}
	for _, r := range tail {
		if r < '0' || r > '9' {
			return s
		}
	}
	return s[:i]
}

// swapDotDash 把点号换成短横线。
//
// 只做一个方向。反方向（短横线换点号）没有确定答案——`claude-opus-4-5` 里的
// 三个短横线哪个该变成点？而实测到的差异是单向的：OpenRouter 那一系用点号
// （anthropic/claude-opus-4.5），Anthropic 官方用短横线（claude-opus-4-5）。
func swapDotDash(s string) string { return strings.ReplaceAll(s, ".", "-") }

// pathTail 取路径尾名：`zai/glm-5` -> `glm-5`。没有斜杠时原样返回。
func pathTail(s string) string {
	return s[strings.LastIndex(s, "/")+1:]
}

// canonicalID 是"完整归一化"：把能确定应用的变换全部应用一遍。它只用于
// 跨上游候选的比对——那里要求"同名"，所以两边都得压到同一个形状，而且
// **不做任何相似度**（§3.4.3：候选必须同名才呈现，不同名就是猜测）。
func canonicalID(s string) string {
	v := trimKnownSuffix(lowerID(strings.TrimPrefix(s, "models/")))
	return swapDotDash(trimDateSuffix(v))
}

// normalizeURL 把 base_url 压成 `host[:port]/path` 的形状用于精确比对。
// 缺协议时补 https，末尾斜杠去掉——这两处差异在用户手填的配置里太常见，
// 为它判"没对齐"不值当。
func normalizeURL(raw string) string {
	host, path, ok := splitURL(raw)
	if !ok {
		return ""
	}
	return host + path
}

// hostOf 只取主机名（不含端口），用于按主机对齐。
func hostOf(raw string) string {
	host, _, ok := splitURL(raw)
	if !ok {
		return ""
	}
	if i := strings.LastIndex(host, ":"); i >= 0 {
		host = host[:i]
	}
	return host
}

func splitURL(raw string) (host, path string, ok bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", "", false
	}
	if !strings.Contains(s, "://") {
		s = "https://" + s
	}
	u, err := url.Parse(s)
	if err != nil || u.Host == "" {
		return "", "", false
	}
	return strings.ToLower(u.Host), strings.TrimRight(u.Path, "/"), true
}

// providerRef 是一个候选上游。
type providerRef struct {
	ID   string
	Rule string
}

// alignProviders 按可信度递减的顺序给出候选上游（§3.3）。
//
// 顺序即优先级：调用方**依次**在候选里找模型，第一个命中的就是结论。
// 类型兜底排在最后，而且它天然只在模型 id 也命中时才被选中——
// 因为它也是靠"在这个上游里找到了这个模型"才成立的。
func alignProviders(cat *Catalog, providerType, baseURL string) []providerRef {
	var refs []providerRef
	seen := make(map[string]bool, 4)
	add := func(id, rule string) {
		if id == "" || seen[id] {
			return
		}
		seen[id] = true
		refs = append(refs, providerRef{ID: id, Rule: rule})
	}

	host := hostOf(baseURL)
	add(cat.providerByURL[normalizeURL(baseURL)], ProviderRuleBaseURL)
	add(cat.providerByHost[host], ProviderRuleHostAlias)
	alias, _ := hostAliasFor(host)
	add(alias.forSource(cat.Source), ProviderRuleHostAlias)
	id, _ := typeFallbackFor(cat.Source, providerType)
	add(id, ProviderRuleTypeFallback)
	return refs
}

type providerMatch struct {
	entry   *Entry
	ref     providerRef
	rule    string
	weak    bool
	blocked bool
}

func (e Entry) blocked(allowDeprecated bool) bool {
	return e.Status == "deprecated" && !allowDeprecated
}

func (c *Catalog) match(refs []providerRef, model string, allowDeprecated, trustedOnly bool) providerMatch {
	for _, ref := range refs {
		hit := c.lookup(ref.ID, model)
		if hit.rule == "" {
			continue
		}
		entry := &c.entries[hit.idx]
		weak := ref.Rule == ProviderRuleTypeFallback || hit.weak
		blocked := entry.blocked(allowDeprecated)
		if trustedOnly && (weak || blocked) {
			continue
		}
		return providerMatch{entry, ref, hit.rule, weak, blocked}
	}
	return providerMatch{}
}

func (c *Catalog) lookup(provider, model string) indexHit {
	if hit, ok := c.exact[provider][model]; ok {
		hit.rule = RuleExact
		return hit
	}
	if c.fullIDOnly {
		return indexHit{}
	}
	for _, form := range normalizeForms(model) {
		hit, ok := c.lower[provider][form.value]
		if !ok || hit.idx < 0 {
			continue
		}
		rule := form.rule
		hit.weak = hit.weak || rule == RuleSuffixStrip || rule == RuleDateStrip || rule == RuleDotDash
		if rule == RuleExact {
			rule = RuleCase
		}
		hit.rule = cmp.Or(hit.rule, rule)
		return hit
	}
	return indexHit{}
}

// crossProviderCandidates 按尾名、完整名查同名候选，每个上游只取第一条。
func (c *Catalog) crossProviderCandidates(model string, exclude map[string]bool) []int {
	tail := canonicalID(pathTail(model))
	keys := []string{tail}
	if full := canonicalID(model); full != tail {
		keys = append(keys, full)
	}

	out := make([]int, 0, 8)
	seenProvider := make(map[string]bool, 8)
	for _, key := range keys {
		for _, i := range c.byModel[key] {
			p := c.entries[i].Provider
			if exclude[p] || seenProvider[p] {
				continue
			}
			seenProvider[p] = true
			out = append(out, i)
		}
	}
	return out
}

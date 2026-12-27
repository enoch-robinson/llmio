import type {
  AgentSnapshotComparison, AgentSnapshotData, AgentSnapshotIssue, AgentSnapshotKeyData,
  AgentSnapshotProviderGroup, ProviderSummary, SnapshotRange, SnapshotTranslate,
} from "@/lib/agent-snapshot"
import { FILTER_FIELDS } from "@/lib/analytics"
import type { AgentSnapshotContributions, ContributionDelta, FailedContributionDelta } from "@/lib/contributions"
import { formatCost } from "@/lib/format"
import { boundedMarkdown } from "@/lib/log-diagnostic-values"

export const AGENT_SNAPSHOT_MAX_CHARS = 8000

export function issueText(issue: AgentSnapshotIssue, data: AgentSnapshotData, t: SnapshotTranslate) {
  const key = `agentSnapshot.issueCodes.${issue}`
  if (issue === "failures") return t(key, { value: data.keyData.failed })
  if (issue === "providersOmitted") {
    return t(key, { value: data.providerGroupsOmitted + data.previous.providerGroupsOmitted })
  }
  return t(key)
}

type Fields = Record<string, string | number>
const counts = ["total", "finished", "success", "failed", "running"] as const
const previousFields = ["total", "finished", "failed", "successRate", "totalTokens", "cost", "firstChunkP95"] as const

function snapshotText(t: SnapshotTranslate, mode: "screen" | "markdown") {
  const screen = mode === "screen"
  const unknown = t("agentSnapshot.unknown")
  const rate = (n: number | null) => n === null ? unknown : `${n.toFixed(1)}%`
  const signed = (n: number | null, digits: number, suffix = "") =>
    n === null ? unknown : `${n > 0 ? "+" : ""}${n.toFixed(digits)}${suffix}`
  const label = (field: string) => t(`agentSnapshot.metrics.${field}`)
  const provider = (index: number) => t("agentSnapshot.providerAnonymous", { index })
  const pairs = (fields: Fields, prefix = "agentSnapshot.metrics", sep = "=") =>
    Object.entries(fields).map(([key, value]) => `${t(`${prefix}.${key}`)}${screen ? " " : sep}${value}`)
      .join(screen ? " · " : ", ")

  function values(k: AgentSnapshotKeyData) {
    const cost = k.mixedCurrency ? t("agentSnapshot.mixedCurrencyNoCost")
      : k.cost === null || k.currency === null ? unknown : `${formatCost(k.cost, k.currency)} (${k.currency})`
    return {
      total: k.total, finished: k.finished, success: k.success, failed: k.failed, running: k.running,
      successRate: rate(k.successRate), cacheHitRate: rate(k.cacheHitRate), totalTokens: k.totalTokens,
      promptTokens: k.promptTokens, completionTokens: k.completionTokens, cachedTokens: k.cachedTokens,
      totalRetries: k.totalRetries, avgRetries: k.avgRetries ?? unknown, errorCategories: k.errorCategoryCount, cost,
      firstChunkP50: k.firstChunkMs.p50 ?? unknown, firstChunkP95: k.firstChunkMs.p95 ?? unknown,
      tpsAvg: k.tps.avg ?? unknown, proxyP95: k.proxyMs.p95 ?? unknown,
    }
  }

  function comparison(d: AgentSnapshotComparison) {
    const change = (delta: number, pct: number | null) => {
      const percent = signed(pct, 1, "%")
      return `${signed(delta, 0)} ${screen ? `/ ${percent}` : `(${percent})`}`
    }
    return {
      total: change(d.totalDelta, d.totalPct),
      successRate: signed(d.successRateDelta, 1),
      totalTokens: change(d.totalTokensDelta, d.totalTokensPct),
      firstChunkP95: signed(d.firstChunkP95Delta, 2),
      cost: signed(d.costDelta, 4),
    }
  }

  function providerText(g: AgentSnapshotProviderGroup) {
    const fields = pairs({
      total: g.total, finished: g.finished, failed: g.failed, successRate: rate(g.successRate),
      totalTokens: g.totalTokens, firstChunkP95: g.p95FirstChunkMs ?? unknown,
      totalRetries: g.retries, avgTps: g.avgTps ?? unknown,
    })
    return provider(g.aliasIndex) + (screen ? " · " : ": ") + fields
  }

  function contributions(c: AgentSnapshotContributions) {
    const prefix = "analytics:contributions"
    return (["failed", "tokens", "cost"] as const).map((kind) => {
      const metric = c[kind]
      const label = t(`${prefix}.metrics.${kind}`)
      const reason = metric.reason === null ? null : t(`${prefix}.reasons.${metric.reason}`)
      const delta = (value: number | null) => kind === "cost"
        ? signed(value, 4, c.currency ? ` ${c.currency}` : "") : signed(value, 0)
      const item = (entry: ContributionDelta | FailedContributionDelta) => {
        const text = `${provider(entry.aliasIndex)} ${delta(entry.delta)}`
        if (kind !== "failed" || !("traffic" in entry)) return text
        if (screen && entry.traffic === null && entry.rate === null) return text
        const breakdown = pairs({
          traffic: signed(entry.traffic, 2), rateEffect: signed(entry.rate, 2), rateDelta: signed(entry.rateDelta, 1, "pp"),
        }, prefix)
        return `${text} (${breakdown})`
      }
      const parts = [
        { label: t(`${prefix}.increase`), items: metric.increases.map(item) },
        { label: t(`${prefix}.decrease`), items: metric.decreases.map(item) },
      ].filter((part) => part.items.length)
      if (metric.otherDelta !== null && metric.otherDelta !== 0) {
        parts.push({ label: t(`${prefix}.other`), items: [delta(metric.otherDelta)] })
      }
      return { kind, label, reason, total: delta(metric.totalDelta), parts }
    })
  }
  return { unknown, label, values, comparison, providerText, contributions, pairs }
}

export function screenMetrics(data: AgentSnapshotData, t: SnapshotTranslate) {
  const text = snapshotText(t, "screen")
  const current = text.values(data.keyData)
  const fields = [
    ...counts, "successRate", "totalTokens", "cacheHitRate", "totalRetries", "avgRetries", "cost", "firstChunkP95", "tpsAvg",
  ] as const
  const metrics = fields.map((key) => ({ label: text.label(key), value: current[key] }))
  const prev = data.previous
  const prior = prev.keyData && text.values(prev.keyData)
  const changes: Fields = prev.comparison ? text.comparison(prev.comparison) : {}
  const previous = prior && previousFields.map((key) => {
    const names = { total: "total", successRate: "successRate", totalTokens: "tokens", cost: "cost", firstChunkP95: "p95FirstChunk" }
    const label = key === "finished" || key === "failed" ? text.label(key) : t(`agentSnapshot.previous.${names[key]}`)
    return `${label} ${prior[key]}${changes[key] === undefined ? "" : ` (${changes[key]})`}`
  })
  return { metrics, previous, providerText: text.providerText, contributions: text.contributions, unknown: text.unknown }
}

export function renderAgentSnapshotMarkdown(data: AgentSnapshotData, t: SnapshotTranslate = (key) => key) {
  const { unknown, values, pairs, comparison, providerText, contributions } = snapshotText(t, "markdown")
  const title = (key: string) => `## ${t(`agentSnapshot.${key}`)}`
  const line = (key: string, value: string) => `- ${t(`agentSnapshot.${key}`)}: ${value}`
  const yesNo = (value: boolean) => t(value ? "agentSnapshot.yes" : "agentSnapshot.no")
  const iso = (ms: number) => new Date(ms).toISOString()
  const range = (r: SnapshotRange | null) => r ? `${iso(r.from)} -> ${iso(r.to)}` : unknown
  const providers = (period: ProviderSummary, indent = "") => {
    const rows = period.providerGroups.map(providerText)
    if (!rows.length) rows.push(t("agentSnapshot.providersEmpty"))
    const count = period.providerGroupsOmitted
    if (count > 0) rows.push(t("agentSnapshot.providerOmitted", { count }))
    return rows.map((row) => `${indent}- ${row}`)
  }
  const k = values(data.keyData)
  const metrics = (fields: readonly (keyof typeof k)[], source = k, sep = ": ") =>
    pairs(Object.fromEntries(fields.map((key) => [key, source[key]])), "agentSnapshot.metrics", sep)
  const filter = Object.fromEntries([...FILTER_FIELDS, "total" as const].map((key) => [key, data.filter[key]]))
  const prev = data.previous
  const truncation = [
    t("agentSnapshot.statsTruncated") + ": " + yesNo(data.statsTruncated),
    t("agentSnapshot.outputTruncated") + ": " + yesNo(data.outputTruncated),
  ]
  const lines = [
    `# ${t("agentSnapshot.title")}`, t("agentSnapshot.task"), "",
    line("snapshotTime", data.generatedAt === null ? unknown : iso(data.generatedAt)),
    line("range", range(data.range)),
    line("view", t(`agentSnapshot.views.${data.view}`)),
    line("filterCounts", pairs(filter, "agentSnapshot.dimensions")),
    line("truncated", yesNo(data.truncated) + " (" + truncation.join(", ") + ")"),
    "", title("keyData"),
    `- ${metrics(counts, k, "=")}`,
    `- ${metrics(["successRate", "cacheHitRate", "totalTokens", "promptTokens", "completionTokens", "cachedTokens"])}`,
    `- ${metrics(["totalRetries", "avgRetries", "errorCategories", "cost"])}`,
    `- ${metrics(["firstChunkP50", "firstChunkP95", "tpsAvg", "proxyP95"])}`,
    "", title("providers"), ...providers(data),
    "", title("previous.title"),
    line("previous.status", t(`agentSnapshot.previous.statusLabels.${prev.status}`)),
    line("range", range(prev.range)),
  ]
  if (prev.status === "ready" && prev.keyData) {
    lines.push(
      line("truncated", yesNo(prev.truncated)),
      line("previous.previousLabel", metrics(previousFields, values(prev.keyData), "=")),
      `- ${t("agentSnapshot.previous.providers")}:`, ...providers(prev, "  "),
    )
    if (prev.comparison) lines.push(line("previous.comparison", pairs(comparison(prev.comparison))))
  }
  const c = data.contributions
  if (prev.status === "ready" && c) {
    lines.push("", `## ${t("analytics:contributions.title")}`)
    for (const { label, total, reason, parts } of contributions(c)) {
      const changes = parts.map((part) => `${part.label}: ${part.items.join(", ")}`).join(" · ")
      lines.push(reason !== null ? `- ${label}: ${reason}`
        : `- ${label} (${t("analytics:contributions.totalDelta")} ${total}): ${changes || t("analytics:contributions.noChange")}`)
    }
    if (c.failedSplitReason !== null) lines.push(`- ${t("analytics:contributions.missingDenominator")}`)
    lines.push(`- ${t("analytics:contributions.note", { omitted: c.omittedProviders, unmatched: c.unmatchedProviders })}`)
  }
  lines.push("", title("definitions"))
  for (const key of data.definitions) lines.push(`- ${t(`agentSnapshot.definitionItems.${key}`)}`)
  lines.push("", title("issues"))
  for (const issue of data.issues) lines.push(`- ${issueText(issue, data, t)}`)
  if (!data.issues.length) lines.push(`- ${t("agentSnapshot.noIssues")}`)
  return boundedMarkdown(lines, AGENT_SNAPSHOT_MAX_CHARS, () => t("agentSnapshot.truncated"))
}

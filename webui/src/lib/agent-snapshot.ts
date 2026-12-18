import type { GroupStat, StatsQuery, StatsResult } from "@/lib/api"
import { buildStatsQuery, VIEWS, type AnalyticsFilter, type AnalyticsView } from "@/lib/analytics"
import { canonicalFilterKey } from "@/lib/analytics-snapshot"
import {
  buildContributions,
  type AgentSnapshotContributions,
  type ContributionDelta,
  type ContributionMetric,
  type FailedContributionDelta,
} from "@/lib/contributions"
import { formatCost } from "@/lib/format"

export const AGENT_SNAPSHOT_MAX_CHARS = 8000
export const AGENT_SNAPSHOT_MAX_PROVIDERS = 5
export const SNAPSHOT_DEFINITIONS = ["successRate", "cacheHitRate", "cost", "latency", "safety"] as const

export type SnapshotRange = { from: number; to: number }
export type SnapshotStatus = "not_requested" | "loading" | "ready" | "failed" | "canceled"
export type AgentSnapshotView = AnalyticsView | "other"
export type AgentSnapshotDefinition = (typeof SNAPSHOT_DEFINITIONS)[number]
export type SnapshotLatency = Record<"p50" | "p90" | "p95" | "p99" | "avg" | "max", number | null>
export type AgentSnapshotIssue =
  | "truncated" | "invalidRange" | "noData" | "failures" | "successRateUnknown"
  | "cacheHitRateUnknown" | "latencyUnknown" | "mixedCurrency" | "providersOmitted"
  | "previousFailed" | "previousCanceled" | "previousTruncated"
export type SnapshotTranslate = (key: string, options?: Record<string, unknown>) => string
export interface AgentSnapshotFilterCounts {
  provider: number; model: number; key: number; name: number; ua: number; status: number; total: number
}
export interface AgentSnapshotKeyData {
  total: number; finished: number; success: number; failed: number; running: number
  successRate: number | null; promptTokens: number; completionTokens: number; totalTokens: number
  cachedTokens: number; cacheHitRate: number | null; totalRetries: number; avgRetries: number | null
  errorCategoryCount: number; mixedCurrency: boolean; currency: string | null; cost: number | null
  firstChunkMs: SnapshotLatency; tps: SnapshotLatency; proxyMs: SnapshotLatency
}
export interface AgentSnapshotProviderGroup {
  id: string; aliasIndex: number; rank: number
  total: number; finished: number; success: number; failed: number; successRate: number | null
  totalTokens: number; cacheHitRate: number | null; retries: number; avgTps: number | null
  p95FirstChunkMs: number | null; cost: number | null
}
export interface AgentSnapshotComparison {
  totalDelta: number; totalPct: number | null; failedDelta: number; successRateDelta: number | null
  totalTokensDelta: number; totalTokensPct: number | null
  firstChunkP95Delta: number | null; costDelta: number | null
}
export interface AgentSnapshotPrevious {
  status: SnapshotStatus; truncated: boolean; range: SnapshotRange | null
  keyData: AgentSnapshotKeyData | null; providerCount: number; providerGroupsOmitted: number
  providerGroups: AgentSnapshotProviderGroup[]; comparison: AgentSnapshotComparison | null
}
export interface AgentSnapshotData {
  generatedAt: number | null; range: SnapshotRange | null; view: AgentSnapshotView
  statsTruncated: boolean; outputTruncated: boolean; truncated: boolean
  filter: AgentSnapshotFilterCounts; keyData: AgentSnapshotKeyData
  providerCount: number; providerGroupsOmitted: number; providerGroups: AgentSnapshotProviderGroup[]
  issues: AgentSnapshotIssue[]; previous: AgentSnapshotPrevious; contributions?: AgentSnapshotContributions
  definitions: AgentSnapshotDefinition[]
}
// 上期只保留摘要所需字段，避免把原始错误、UA、密钥和所有分组常驻在组件内。
type PeriodStats = Pick<StatsResult, "kpi" | "range" | "truncated" | "latency" | "byProvider"> & {
  errors: { length: number }
  providerCount?: number
}
export function periodStats(stats: StatsResult): PeriodStats {
  const { kpi, range, truncated, latency, errors, byProvider } = stats
  const providers = collectProviderGroups(byProvider)
  return {
    kpi, range, truncated, latency, errors: { length: errors?.length ?? 0 },
    providerCount: providers.count,
    byProvider: providers.groups,
  }
}
export interface AgentSnapshotPreviousInput {
  status: SnapshotStatus; stats?: PeriodStats; range?: SnapshotRange | null
}
export interface BuildAgentSnapshotInput {
  stats: StatsResult; filter: AnalyticsFilter; view: string; previous?: AgentSnapshotPreviousInput
}

const DIMENSIONS = ["provider", "model", "key", "name", "ua", "status"] as const
const LATENCY_KEYS = ["p50", "p90", "p95", "p99", "avg", "max"] as const
const CURRENCIES = new Set("USD CNY EUR GBP JPY HKD TWD KRW SGD AUD CAD CHF INR".split(" "))
type RangeInput = Partial<SnapshotRange> | null | undefined

const finite = (value: unknown): number | null =>
  typeof value === "number" && Number.isFinite(value) ? value : null
const count = (value: unknown): number => Math.max(0, Math.floor(finite(value) ?? 0))
const round = (value: number, digits: number): number => {
  const factor = 10 ** digits
  const result = Math.round(value * factor) / factor
  return Number.isFinite(result) ? result : 0
}
const rate = (part: number, denominator: number): number | null =>
  denominator > 0 ? round((part / denominator) * 100, 1) : null

function safeCurrency(value: unknown): string | null {
  if (typeof value !== "string") return null
  const upper = value.trim().toUpperCase()
  return CURRENCIES.has(upper) ? upper : null
}

export function safeView(value: unknown): AgentSnapshotView {
  return typeof value === "string" && (VIEWS as readonly string[]).includes(value)
    ? (value as (typeof VIEWS)[number]) : "other"
}

/** Contract: stats.range is Unix milliseconds; never guess units by magnitude. */
export function safeRange(range: RangeInput): SnapshotRange | null {
  const from = finite(range?.from)
  const to = finite(range?.to)
  return from === null || to === null || from < 0 || to <= from ? null : { from, to }
}

export function previousRange(range: RangeInput): SnapshotRange | null {
  const current = safeRange(range)
  if (!current) return null
  const from = current.from - (current.to - current.from)
  return from < 0 ? null : { from, to: current.from }
}

/** Query Unix seconds: avoids the backend treating low millisecond values as seconds. */
export function buildPreviousPeriodQuery(
  range: RangeInput,
  filter: AnalyticsFilter
): StatsQuery | null {
  const previous = previousRange(range)
  if (!previous) return null
  const from = Math.floor(previous.from / 1000)
  const to = Math.floor(previous.to / 1000)
  return to <= from ? null : buildStatsQuery({ from, to, granularity: "auto", filter })
}

export function previousPeriodKey(range: RangeInput, filter: AnalyticsFilter): string {
  const current = safeRange(range)
  return `${current ? `${current.from}:${current.to}` : "invalid"}|${canonicalFilterKey(filter)}`
}

export function filterDimensionCounts(
  filter: AnalyticsFilter | null | undefined
): AgentSnapshotFilterCounts {
  const length = (value: unknown) => (Array.isArray(value) ? value.length : 0)
  const provider = length(filter?.provider)
  const model = length(filter?.model)
  const key = length(filter?.key)
  const name = length(filter?.name)
  const ua = length(filter?.ua)
  const status = length(filter?.status)
  return { provider, model, key, name, ua, status, total: provider + model + key + name + ua + status }
}

function safeLatency(source: unknown, hasSamples: boolean, scale: number): SnapshotLatency {
  const record = (source ?? {}) as Record<string, unknown>
  const result = {} as SnapshotLatency
  for (const key of LATENCY_KEYS) {
    const value = hasSamples ? finite(record[key]) : null
    result[key] = value === null ? null : round(value * scale, 3)
  }
  return result
}

/** KPI firstChunk latency is in seconds; provider group latencies are already ms. */
export function buildKeyData(stats: PeriodStats): AgentSnapshotKeyData {
  const kpi = stats.kpi
  const total = count(kpi.total)
  const success = count(kpi.success)
  const failed = count(kpi.failed)
  const promptTokens = count(kpi.promptTokens)
  const cachedTokens = count(kpi.cachedTokens)
  const totalRetries = count(kpi.totalRetries)
  const mixedCurrency = kpi.mixedCurrency === true
  const currency = mixedCurrency ? null : safeCurrency(kpi.currency)
  const rawCost = finite(kpi.cost)
  const hasSamples = success > 0
  return {
    total, finished: success + failed, success, failed, running: count(kpi.running),
    successRate: rate(success, success + failed), promptTokens,
    completionTokens: count(kpi.completionTokens), totalTokens: count(kpi.totalTokens),
    cachedTokens, cacheHitRate: rate(cachedTokens, promptTokens), totalRetries,
    avgRetries: total > 0 ? round(totalRetries / total, 3) : null,
    errorCategoryCount: count(stats.errors?.length),
    mixedCurrency, currency,
    cost: !mixedCurrency && currency !== null && rawCost !== null ? round(rawCost, 6) : null,
    firstChunkMs: safeLatency(stats.latency?.firstChunk, hasSamples, 1000),
    tps: safeLatency(stats.latency?.tps, hasSamples, 1),
    proxyMs: safeLatency(stats.latency?.proxyMs, hasSamples, 1),
  }
}

const providerName = (group: GroupStat): string =>
  typeof group?.name === "string" ? group.name : ""

/** 网关自身失败没有上游 provider；空值或 "-" 不能被当作某家匿名供应商。 */
const isGatewayProvider = (name: string): boolean => {
  const trimmed = name.trim()
  return trimmed === "" || trimmed === "-"
}

/** 排除网关失败后，一次遍历统计命名供应商数并只保留前 5 个，避免复制全量分组。 */
function collectProviderGroups(groups: GroupStat[] | undefined): { groups: GroupStat[]; count: number } {
  const top: GroupStat[] = []
  let count = 0
  if (!Array.isArray(groups)) return { groups: top, count }
  for (const group of groups) {
    if (isGatewayProvider(providerName(group))) continue
    count += 1
    if (top.length < AGENT_SNAPSHOT_MAX_PROVIDERS) top.push(group)
  }
  return { groups: top, count }
}

function buildAliases(statsList: (PeriodStats | undefined)[]): Map<string, number> {
  const names = new Set<string>()
  for (const stats of statsList) {
    for (const group of collectProviderGroups(stats?.byProvider).groups) {
      names.add(providerName(group))
    }
  }
  return new Map(
    [...names].sort((a, b) => (a === b ? 0 : a < b ? -1 : 1))
      .map((name, index) => [name, index + 1])
  )
}

function safeProviderGroups(
  stats: PeriodStats,
  key: Pick<AgentSnapshotKeyData, "mixedCurrency" | "currency">,
  aliases: Map<string, number>
) {
  // groupAcc.result 已按请求数降序排列，不再复制、排序全部分组。
  const providers = collectProviderGroups(stats.byProvider)
  const total = Math.max(providers.count, count(stats.providerCount ?? providers.count))
  const groups = providers.groups.map((group, index): AgentSnapshotProviderGroup => {
    const total = count(group.total)
    const success = count(group.success)
    const failed = count(group.error)
    const aliasIndex = aliases.get(providerName(group)) ?? index + 1
    const rawCost = finite(group.cost)
    return {
      id: `provider_${aliasIndex}`, aliasIndex, rank: index + 1,
      total, finished: success + failed, success, failed,
      successRate: rate(success, success + failed), totalTokens: count(group.totalTokens),
      cacheHitRate: rate(count(group.cached), count(group.prompt)),
      retries: count(group.retries),
      avgTps: success > 0 ? round(finite(group.avgTps) ?? 0, 2) : null,
      p95FirstChunkMs: success > 0 ? round(finite(group.p95FirstChunkMs) ?? 0, 2) : null,
      cost: !key.mixedCurrency && key.currency !== null && rawCost !== null ? round(rawCost, 6) : null,
    }
  })
  return { groups, count: total, omitted: Math.max(0, total - groups.length) }
}

function compareKeyData(current: AgentSnapshotKeyData, previous: AgentSnapshotKeyData): AgentSnapshotComparison {
  const pct = (cur: number, prev: number) =>
    prev > 0 ? round(((cur - prev) / prev) * 100, 1) : null
  const costComparable =
    !current.mixedCurrency && !previous.mixedCurrency &&
    current.currency !== null && previous.currency !== null &&
    current.currency === previous.currency && current.cost !== null && previous.cost !== null
  const curP95 = current.firstChunkMs.p95
  const prevP95 = previous.firstChunkMs.p95
  return {
    totalDelta: current.total - previous.total,
    totalPct: pct(current.total, previous.total),
    failedDelta: current.failed - previous.failed,
    successRateDelta:
      current.successRate !== null && previous.successRate !== null
        ? round(current.successRate - previous.successRate, 1) : null,
    totalTokensDelta: current.totalTokens - previous.totalTokens,
    totalTokensPct: pct(current.totalTokens, previous.totalTokens),
    firstChunkP95Delta:
      curP95 !== null && prevP95 !== null ? round(curP95 - prevP95, 2) : null,
    costDelta: costComparable ? round((current.cost as number) - (previous.cost as number), 6) : null,
  }
}

function buildPrevious(
  current: AgentSnapshotKeyData,
  stats: StatsResult,
  input: AgentSnapshotPreviousInput | undefined,
  aliases: Map<string, number>
): AgentSnapshotPrevious {
  if (input?.status === "ready" && input.stats) {
    const keyData = buildKeyData(input.stats)
    const providers = safeProviderGroups(input.stats, keyData, aliases)
    return {
      status: "ready", truncated: input.stats.truncated === true,
      range: safeRange(input.stats.range) ?? safeRange(input.range) ?? previousRange(stats.range),
      keyData, providerCount: providers.count, providerGroupsOmitted: providers.omitted,
      providerGroups: providers.groups,
      comparison: stats.truncated || input.stats.truncated ? null : compareKeyData(current, keyData),
    }
  }
  const status = !input || input.status === "not_requested"
    ? "not_requested" : input.status === "ready" ? "failed" : input.status
  return {
    status, truncated: false,
    range: status === "not_requested" ? null : (safeRange(input?.range) ?? previousRange(stats.range)),
    keyData: null, providerCount: 0, providerGroupsOmitted: 0, providerGroups: [], comparison: null,
  }
}

export function buildAgentSnapshot(input: BuildAgentSnapshotInput): AgentSnapshotData {
  const { stats, filter, view } = input
  const keyData = buildKeyData(stats)
  const range = safeRange(stats.range)
  const previousStats = input.previous?.status === "ready" ? input.previous.stats : undefined
  const aliases = buildAliases([stats, previousStats])
  const providers = safeProviderGroups(stats, keyData, aliases)
  const previous = buildPrevious(keyData, stats, input.previous, aliases)
  const omitted = providers.omitted + previous.providerGroupsOmitted
  const statsTruncated = stats.truncated === true
  const outputTruncated = omitted > 0
  const generatedAt = finite(stats.generatedAt)
  const generatedMs = generatedAt !== null && generatedAt >= 0 ? generatedAt : null
  const issues: AgentSnapshotIssue[] = []
  if (statsTruncated) issues.push("truncated")
  if (!range) issues.push("invalidRange")
  if (keyData.total === 0) issues.push("noData")
  if (keyData.failed > 0) issues.push("failures")
  if (keyData.successRate === null) issues.push("successRateUnknown")
  if (keyData.cacheHitRate === null) issues.push("cacheHitRateUnknown")
  if (keyData.success === 0) issues.push("latencyUnknown")
  if (keyData.mixedCurrency) issues.push("mixedCurrency")
  if (omitted > 0) issues.push("providersOmitted")
  if (previous.status === "failed") issues.push("previousFailed")
  if (previous.status === "canceled") issues.push("previousCanceled")
  if (previous.status === "ready" && previous.truncated) issues.push("previousTruncated")
  const statusFilter = Array.isArray(filter?.status) ? filter.status : []
  const canSplitFailures =
    statusFilter.length === 0 || (statusFilter.includes("success") && statusFilter.includes("error"))
  const contributions = buildContributions({
    statsTruncated, keyData, providerGroups: providers.groups,
    providerGroupsOmitted: providers.omitted, previous, canSplitFailures,
  })
  return {
    generatedAt: generatedMs, range, view: safeView(view), statsTruncated, outputTruncated,
    truncated: statsTruncated || previous.truncated || outputTruncated, filter: filterDimensionCounts(filter), keyData,
    providerCount: providers.count, providerGroupsOmitted: providers.omitted,
    providerGroups: providers.groups, issues, previous, contributions, definitions: [...SNAPSHOT_DEFINITIONS],
  }
}

export function issueText(
  issue: AgentSnapshotIssue, data: AgentSnapshotData, t: SnapshotTranslate
): string {
  if (issue === "failures") {
    return t("agentSnapshot.issueCodes.failures", { value: data.keyData.failed })
  }
  if (issue === "providersOmitted") {
    return t("agentSnapshot.issueCodes.providersOmitted", {
      value: data.providerGroupsOmitted + data.previous.providerGroupsOmitted,
    })
  }
  return t(`agentSnapshot.issueCodes.${issue}`)
}

const rateText = (value: number | null, t: SnapshotTranslate) =>
  value === null ? t("agentSnapshot.unknown") : `${value.toFixed(1)}%`
const numText = (value: number | null, t: SnapshotTranslate) =>
  value === null ? t("agentSnapshot.unknown") : String(value)
const signedText = (value: number | null, digits: number, t: SnapshotTranslate) =>
  value === null
    ? t("agentSnapshot.unknown")
    : `${value > 0 ? "+" : ""}${value.toFixed(digits)}`
const costText = (key: AgentSnapshotKeyData, t: SnapshotTranslate) =>
  key.mixedCurrency ? t("agentSnapshot.mixedCurrencyNoCost")
  : key.cost === null || key.currency === null ? t("agentSnapshot.unknown")
  : `${formatCost(key.cost, key.currency)} (${key.currency})`
const rangeText = (range: SnapshotRange | null, t: SnapshotTranslate) =>
  range
    ? `${new Date(range.from).toISOString()} -> ${new Date(range.to).toISOString()}`
    : t("agentSnapshot.unknown")
const kv = (pairs: [string, string | number][], sep = "=") =>
  pairs.map(([key, value]) => `${key}${sep}${value}`).join(", ")

function providerLine(group: AgentSnapshotProviderGroup, t: SnapshotTranslate): string {
  const label = t("agentSnapshot.providerAnonymous", { index: group.aliasIndex })
  return `- ${label}: ${kv([
    [t("agentSnapshot.metrics.total"), group.total],
    [t("agentSnapshot.metrics.finished"), group.finished],
    [t("agentSnapshot.metrics.failed"), group.failed],
    [t("agentSnapshot.metrics.successRate"), rateText(group.successRate, t)],
    [t("agentSnapshot.metrics.totalTokens"), group.totalTokens],
    [t("agentSnapshot.metrics.firstChunkP95"), numText(group.p95FirstChunkMs, t)],
    [t("agentSnapshot.metrics.totalRetries"), group.retries],
    [t("agentSnapshot.metrics.avgTps"), numText(group.avgTps, t)],
  ])}`
}

function contributionItemText(
  item: ContributionDelta | FailedContributionDelta,
  kind: "failed" | "tokens" | "cost",
  currency: string | null,
  t: SnapshotTranslate
): string {
  const label = t("agentSnapshot.providerAnonymous", { index: item.aliasIndex })
  const delta = kind === "cost"
    ? `${signedText(item.delta, 4, t)}${currency ? ` ${currency}` : ""}`
    : signedText(item.delta, 0, t)
  if (kind !== "failed") return `${label} ${delta}`
  const failed = item as FailedContributionDelta
  const effect = (value: number | null, digits: number, suffix = "") =>
    value === null ? t("agentSnapshot.unknown") : `${signedText(value, digits, t)}${suffix}`
  return `${label} ${delta} (${kv([
    [t("analytics:contributions.traffic"), effect(failed.traffic, 2)],
    [t("analytics:contributions.rateEffect"), effect(failed.rate, 2)],
    [t("analytics:contributions.rateDelta"), effect(failed.rateDelta, 1, "pp")],
  ])})`
}

function contributionLine(
  kind: "failed" | "tokens" | "cost",
  metric: ContributionMetric<ContributionDelta> | ContributionMetric<FailedContributionDelta>,
  currency: string | null,
  t: SnapshotTranslate
): string | null {
  if (metric.reason !== null) return null
  const label = t(`analytics:contributions.metrics.${kind}`)
  const total = kind === "cost"
    ? `${signedText(metric.totalDelta, 4, t)}${currency ? ` ${currency}` : ""}`
    : signedText(metric.totalDelta, 0, t)
  const items = (list: ContributionDelta[]) =>
    list.map((item) => contributionItemText(item, kind, currency, t)).join(", ")
  const parts: string[] = []
  if (metric.increases.length) {
    parts.push(`${t("analytics:contributions.increase")}: ${items(metric.increases)}`)
  }
  if (metric.decreases.length) {
    parts.push(`${t("analytics:contributions.decrease")}: ${items(metric.decreases)}`)
  }
  if (metric.otherDelta !== null && metric.otherDelta !== 0) {
    const other = kind === "cost"
      ? `${signedText(metric.otherDelta, 4, t)}${currency ? ` ${currency}` : ""}`
      : signedText(metric.otherDelta, 0, t)
    parts.push(`${t("analytics:contributions.other")}: ${other}`)
  }
  if (parts.length === 0) parts.push(t("analytics:contributions.noChange"))
  return `- ${label} (${t("analytics:contributions.totalDelta")} ${total}): ${parts.join(" · ")}`
}

function contributionMarkdownLines(data: AgentSnapshotData, t: SnapshotTranslate): string[] {
  if (data.previous.status !== "ready" || !data.contributions) return []
  const c = data.contributions
  const lines = ["", `## ${t("analytics:contributions.title")}`]
  for (const kind of ["failed", "tokens", "cost"] as const) {
    const metric = kind === "failed" ? c.failed : kind === "tokens" ? c.tokens : c.cost
    if (metric.reason !== null) {
      lines.push(`- ${t(`analytics:contributions.metrics.${kind}`)}: ${
        t(`analytics:contributions.reasons.${metric.reason}`)
      }`)
      continue
    }
    const line = contributionLine(kind, metric, c.currency, t)
    if (line) lines.push(line)
  }
  if (c.failedSplitReason !== null) {
    lines.push(`- ${t("analytics:contributions.missingDenominator")}`)
  }
  lines.push(`- ${t("analytics:contributions.note", {
    omitted: c.omittedProviders, unmatched: c.unmatchedProviders,
  })}`)
  return lines
}

export function renderAgentSnapshotMarkdown(
  data: AgentSnapshotData,
  t: SnapshotTranslate = (key) => key
): string {
  const k = data.keyData
  const prev = data.previous
  const yesNo = (value: boolean) => t(value ? "agentSnapshot.yes" : "agentSnapshot.no")
  const percent = (value: number | null) =>
    value === null ? t("agentSnapshot.unknown") : `${signedText(value, 1, t)}%`
  const lines = [
    `# ${t("agentSnapshot.title")}`,
    t("agentSnapshot.task"),
    "",
    `- ${t("agentSnapshot.snapshotTime")}: ${
      data.generatedAt === null ? t("agentSnapshot.unknown")
        : new Date(data.generatedAt).toISOString()
    }`,
    `- ${t("agentSnapshot.range")}: ${rangeText(data.range, t)}`,
    `- ${t("agentSnapshot.view")}: ${t(`agentSnapshot.views.${data.view}`)}`,
    `- ${t("agentSnapshot.filterCounts")}: ${kv([
      ...DIMENSIONS.map((dim): [string, number] => [t(`agentSnapshot.dimensions.${dim}`), data.filter[dim]]),
      [t("agentSnapshot.dimensions.total"), data.filter.total],
    ])}`,
    `- ${t("agentSnapshot.truncated")}: ${yesNo(data.truncated)} (${t(
      "agentSnapshot.statsTruncated"
    )}: ${yesNo(data.statsTruncated)}, ${t("agentSnapshot.outputTruncated")}: ${yesNo(data.outputTruncated)})`,
    "",
    `## ${t("agentSnapshot.keyData")}`,
    `- ${kv([
      [t("agentSnapshot.metrics.total"), k.total],
      [t("agentSnapshot.metrics.finished"), k.finished],
      [t("agentSnapshot.metrics.success"), k.success],
      [t("agentSnapshot.metrics.failed"), k.failed],
      [t("agentSnapshot.metrics.running"), k.running],
    ])}`,
    `- ${kv([
      [t("agentSnapshot.metrics.successRate"), rateText(k.successRate, t)],
      [t("agentSnapshot.metrics.cacheHitRate"), rateText(k.cacheHitRate, t)],
      [t("agentSnapshot.metrics.totalTokens"), k.totalTokens],
      [t("agentSnapshot.metrics.promptTokens"), k.promptTokens],
      [t("agentSnapshot.metrics.completionTokens"), k.completionTokens],
      [t("agentSnapshot.metrics.cachedTokens"), k.cachedTokens],
    ], ": ")}`,
    `- ${kv([
      [t("agentSnapshot.metrics.totalRetries"), k.totalRetries],
      [t("agentSnapshot.metrics.avgRetries"), numText(k.avgRetries, t)],
      [t("agentSnapshot.metrics.errorCategories"), k.errorCategoryCount],
      [t("agentSnapshot.metrics.cost"), costText(k, t)],
    ], ": ")}`,
    `- ${kv([
      [t("agentSnapshot.metrics.firstChunkP50"), numText(k.firstChunkMs.p50, t)],
      [t("agentSnapshot.metrics.firstChunkP95"), numText(k.firstChunkMs.p95, t)],
      [t("agentSnapshot.metrics.tpsAvg"), numText(k.tps.avg, t)],
      [t("agentSnapshot.metrics.proxyP95"), numText(k.proxyMs.p95, t)],
    ], ": ")}`,
    "",
    `## ${t("agentSnapshot.providers")}`,
    ...(data.providerGroups.length
      ? data.providerGroups.map((group) => providerLine(group, t))
      : [`- ${t("agentSnapshot.providersEmpty")}`]),
    ...(data.providerGroupsOmitted > 0
      ? [`- ${t("agentSnapshot.providerOmitted", { count: data.providerGroupsOmitted })}`] : []),
    "",
    `## ${t("agentSnapshot.previous.title")}`,
    `- ${t("agentSnapshot.previous.status")}: ${t(
      `agentSnapshot.previous.statusLabels.${prev.status}`
    )}`,
    `- ${t("agentSnapshot.range")}: ${rangeText(prev.range, t)}`,
    ...(prev.status === "ready" && prev.keyData
      ? [
          `- ${t("agentSnapshot.truncated")}: ${yesNo(prev.truncated)}`,
          `- ${t("agentSnapshot.previous.previousLabel")}: ${kv([
            [t("agentSnapshot.metrics.total"), prev.keyData.total],
            [t("agentSnapshot.metrics.finished"), prev.keyData.finished],
            [t("agentSnapshot.metrics.failed"), prev.keyData.failed],
            [t("agentSnapshot.metrics.successRate"), rateText(prev.keyData.successRate, t)],
            [t("agentSnapshot.metrics.totalTokens"), prev.keyData.totalTokens],
            [t("agentSnapshot.metrics.cost"), costText(prev.keyData, t)],
            [t("agentSnapshot.metrics.firstChunkP95"), numText(prev.keyData.firstChunkMs.p95, t)],
          ])}`,
          `- ${t("agentSnapshot.previous.providers")}:`,
          ...(prev.providerGroups.length
            ? prev.providerGroups.map((group) => `  ${providerLine(group, t)}`)
            : [`  - ${t("agentSnapshot.providersEmpty")}`]),
          ...(prev.providerGroupsOmitted > 0
            ? [`  - ${t("agentSnapshot.providerOmitted", { count: prev.providerGroupsOmitted })}`] : []),
          ...(prev.comparison ? [
            `- ${t("agentSnapshot.previous.comparison")}: ${kv([
              [t("agentSnapshot.metrics.total"),
                `${signedText(prev.comparison.totalDelta, 0, t)} (${percent(prev.comparison.totalPct)})`],
              [t("agentSnapshot.metrics.successRate"), signedText(prev.comparison.successRateDelta, 1, t)],
              [t("agentSnapshot.metrics.totalTokens"),
                `${signedText(prev.comparison.totalTokensDelta, 0, t)} (${percent(prev.comparison.totalTokensPct)})`],
              [t("agentSnapshot.metrics.firstChunkP95"), signedText(prev.comparison.firstChunkP95Delta, 2, t)],
              [t("agentSnapshot.metrics.cost"), signedText(prev.comparison.costDelta, 4, t)],
            ])}`,
          ] : []),
        ]
      : []),
    ...contributionMarkdownLines(data, t),
    "",
    `## ${t("agentSnapshot.definitions")}`,
    ...data.definitions.map((definition) => `- ${t(`agentSnapshot.definitionItems.${definition}`)}`),
    "",
    `## ${t("agentSnapshot.issues")}`,
    ...(data.issues.length
      ? data.issues.map((issue) => `- ${issueText(issue, data, t)}`)
      : [`- ${t("agentSnapshot.noIssues")}`]),
  ]
  const markdown = lines.join("\n")
  if (markdown.length <= AGENT_SNAPSHOT_MAX_CHARS) return markdown
  const marker = `\n... ${t("agentSnapshot.truncated")}`
  return `${markdown.slice(0, AGENT_SNAPSHOT_MAX_CHARS - marker.length)}${marker}`
}

export function renderAgentSnapshotJson(data: AgentSnapshotData): string {
  return JSON.stringify(data)
}

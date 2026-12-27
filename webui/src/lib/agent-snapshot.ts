import type { GroupStat, StatsQuery, StatsResult } from "@/lib/api"
import { buildStatsQuery, FILTER_FIELDS, VIEWS, type AnalyticsFilter, type AnalyticsView } from "@/lib/analytics"
import { canonicalFilterKey } from "@/lib/analytics-snapshot"
import {
  buildContributions,
  type AgentSnapshotContributions,
} from "@/lib/contributions"
import { count, CURRENCY_CODES, finite } from "@/lib/log-diagnostic-values"
export { AGENT_SNAPSHOT_MAX_CHARS, issueText, renderAgentSnapshotMarkdown } from "@/lib/agent-snapshot-text"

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
export type AgentSnapshotFilterCounts = Record<keyof AnalyticsFilter | "total", number>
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
export interface ProviderSummary {
  providerCount: number
  providerGroupsOmitted: number
  providerGroups: AgentSnapshotProviderGroup[]
}
export interface AgentSnapshotPrevious extends ProviderSummary {
  status: SnapshotStatus; truncated: boolean; range: SnapshotRange | null
  keyData: AgentSnapshotKeyData | null; comparison: AgentSnapshotComparison | null
}
export interface AgentSnapshotData extends ProviderSummary {
  generatedAt: number | null; range: SnapshotRange | null; view: AgentSnapshotView
  statsTruncated: boolean; outputTruncated: boolean; truncated: boolean
  filter: AgentSnapshotFilterCounts; keyData: AgentSnapshotKeyData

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

export const LATENCY_KEYS = ["p50", "p90", "p95", "p99", "avg", "max"] as const
const CURRENCIES = new Set(CURRENCY_CODES.split(" "))
type RangeInput = Partial<SnapshotRange> | null | undefined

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

export function filterDimensionCounts(filter: AnalyticsFilter | null | undefined): AgentSnapshotFilterCounts {
  const counts = {} as AgentSnapshotFilterCounts
  let total = 0
  for (const key of FILTER_FIELDS) {
    const values = filter?.[key]
    counts[key] = Array.isArray(values) ? values.length : 0
    total += counts[key]
  }
  return { ...counts, total }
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

/** 排除网关失败后，一次遍历统计命名供应商数并只保留前 5 个，避免复制全量分组。 */
function collectProviderGroups(groups: GroupStat[] | undefined): { groups: GroupStat[]; count: number } {
  const top: GroupStat[] = []
  let count = 0
  if (!Array.isArray(groups)) return { groups: top, count }
  for (const group of groups) {
    const name = typeof group?.name === "string" ? group.name.trim() : ""
    if (!name || name === "-") continue
    count += 1
    if (top.length < AGENT_SNAPSHOT_MAX_PROVIDERS) top.push(group)
  }
  return { groups: top, count }
}

function providerSummary(stats: PeriodStats) {
  const { groups, count: named } = collectProviderGroups(stats.byProvider)
  const providerCount = Math.max(named, count(stats.providerCount))
  return { providerCount, providerGroupsOmitted: providerCount - groups.length, groups }
}

function safeProviderGroups(
  summary: ReturnType<typeof providerSummary>,
  key: AgentSnapshotKeyData,
  aliases: Map<string, number>
) {
  const { providerCount, providerGroupsOmitted, groups } = summary
  const providerGroups = groups.map((group, index): AgentSnapshotProviderGroup => {
    const total = count(group.total)
    const success = count(group.success)
    const failed = count(group.error)
    const aliasIndex = aliases.get(group.name) ?? index + 1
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
  return { providerCount, providerGroupsOmitted, providerGroups }
}

export function costComparison(a: AgentSnapshotKeyData, b: AgentSnapshotKeyData) {
  if (a.mixedCurrency || b.mixedCurrency) return "mixed"
  if (a.currency === null || b.currency === null) return "unavailable"
  if (a.currency !== b.currency) return "differentCurrency"
  return a.cost === null || b.cost === null ? "unavailable" : "comparable"
}

export function compareKeyData(current: AgentSnapshotKeyData, previous: AgentSnapshotKeyData): AgentSnapshotComparison {
  const delta = (a: number | null, b: number | null, digits: number) =>
    a === null || b === null ? null : round(a - b, digits)
  const pct = (cur: number, prev: number) =>
    prev > 0 ? round(((cur - prev) / prev) * 100, 1) : null
  return {
    totalDelta: current.total - previous.total,
    totalPct: pct(current.total, previous.total),
    failedDelta: current.failed - previous.failed,
    successRateDelta: delta(current.successRate, previous.successRate, 1),
    totalTokensDelta: current.totalTokens - previous.totalTokens,
    totalTokensPct: pct(current.totalTokens, previous.totalTokens),
    firstChunkP95Delta: delta(current.firstChunkMs.p95, previous.firstChunkMs.p95, 2),
    costDelta: costComparison(current, previous) === "comparable" ? delta(current.cost, previous.cost, 6) : null,
  }
}

export function buildAgentSnapshot({ stats, filter, view, previous: input }: BuildAgentSnapshotInput): AgentSnapshotData {
  const range = safeRange(stats.range)
  const keyData = buildKeyData(stats)
  const prior = input?.status === "ready" ? input.stats : undefined
  const current = providerSummary(stats)
  const before = prior && providerSummary(prior)
  const names = new Set([...current.groups, ...(before?.groups ?? [])].map((group) => group.name))
  const aliases = new Map([...names].sort().map((name, index) => [name, index + 1]))
  const providers = safeProviderGroups(current, keyData, aliases)
  const priorKey = prior ? buildKeyData(prior) : null
  const status = input?.status === "ready" && !prior ? "failed" : input?.status ?? "not_requested"
  const previous: AgentSnapshotPrevious = {
    status,
    truncated: prior?.truncated === true,
    range: status === "not_requested" ? null : safeRange(prior?.range) ?? safeRange(input?.range) ?? previousRange(range),
    keyData: priorKey,
    ...(before && priorKey ? safeProviderGroups(before, priorKey, aliases)
      : { providerCount: 0, providerGroupsOmitted: 0, providerGroups: [] }),
    comparison: priorKey && !stats.truncated && !prior?.truncated ? compareKeyData(keyData, priorKey) : null,
  }
  const omitted = providers.providerGroupsOmitted + previous.providerGroupsOmitted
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
  const contributions = buildContributions({ statsTruncated, keyData, ...providers, previous, canSplitFailures })
  return {
    generatedAt: generatedMs, range, view: safeView(view), statsTruncated, outputTruncated,
    truncated: statsTruncated || previous.truncated || outputTruncated, filter: filterDimensionCounts(filter), keyData,
    ...providers, issues, previous, contributions, definitions: [...SNAPSHOT_DEFINITIONS],
  }
}

export function renderAgentSnapshotJson(data: AgentSnapshotData): string {
  return JSON.stringify(data)
}

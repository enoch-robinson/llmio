import type { ChatIO, ChatLog } from "@/lib/api"
import { cacheFields, cacheMetadata, type CacheMetadata } from "@/lib/log-cache"
import { cacheRate } from "@/lib/logs-columns"
import {
  commonPrefixEntries,
  describePrefix,
  toEntries,
  type PromptStructure,
} from "@/lib/compare"
import { boundedMarkdown, count, finite, requestCounts, round, timestampOf } from "@/lib/log-diagnostic-values"

/**
 * 日志诊断 Markdown（脱敏白名单）。
 *
 * 只从日志与请求结构里取非标识数值、已知状态和结构计数。名称、原文、凭据、
 * 错误文本、URL、trace/session 以及原始 ID 一律不进入输出对象，因此渲染层
 * 即使误加一个字段也无从泄露——它们从未被复制进来。
 */

export const LOG_DIAGNOSTIC_MAX_CHARS = 8000

export type DiagnosticTranslate = (key: string, options?: Record<string, unknown>) => string

export type DiagnosticStatus = "success" | "error" | "running" | "unknown"
export type DiagnosticKind = "tool" | "system" | "message"

export type DiagnosticLogMetrics = {
  status: DiagnosticStatus
  hasIO: boolean
  backup: boolean
  bridged: boolean
  retry: number
  sizeBytes: number
  promptTokens: number
  completionTokens: number
  totalTokens: number
  cachedTokens: number | null
  cache: CacheMetadata
  cacheHitRate: number | null
  proxyMs: number | null
  firstChunkMs: number | null
  completionMs: number | null
  tps: number | null
}

export type DiagnosticDelta = Pick<DiagnosticLogMetrics,
  "proxyMs" | "firstChunkMs" | "completionMs" | "cacheHitRate" | "tps" | "retry"
> & { totalTokens: number | null }

export type DiagnosticIssue =
  | { code: "statusError" }
  | { code: "statusRunning" }
  | { code: "missingIO" }
  | { code: "cacheMiss" }
  | { code: "cacheUnknown" }
  | { code: "backupUsed" }
  | { code: "bridged" }
  | { code: "peerUnavailable" }
  | { code: "retries"; value: number }
  | { code: "insufficientIO"; valid: number; total: number }
  | { code: "missingIOCount"; value: number }
  | { code: "loadFailedCount"; value: number }
  | { code: "noSharedPrefix" }
  | { code: "failedRequests"; value: number }
  | { code: "totalRetries"; value: number }
  | { code: "cacheMissCount"; value: number }
  | { code: "cacheUnknownCount"; value: number }

export type LogDiagnostic = {
  kind: "log"
  sample: DiagnosticLogMetrics
  peer: DiagnosticLogMetrics | null
  peerStatus: "available" | "unavailable" | "not_applicable"
  comparison: DiagnosticDelta | null
  issues: DiagnosticIssue[]
}

export type DiagnosticStructureCounts = {
  tools: number
  system: number
  messages: number
  total: number
}

export type DiagnosticDivergence =
  | { state: "unavailable" }
  | { state: "insufficient" }
  | { state: "contained" }
  | { state: "diverges"; at: number; kind: DiagnosticKind }

export type DiagnosticRequest = {
  alias: string
  log: DiagnosticLogMetrics | null
  failed: boolean
  structure: DiagnosticStructureCounts | null
  divergence: DiagnosticDivergence
}

export type DiagnosticPrefix = {
  validIO: number
  total: number
  missingIO: number
  loadFailed: number
  /** 有效 IO 不足两条时为 null：不推断公共前缀。 */
  entryCount: number | null
  tools: number | null
  system: number | null
  messages: number | null
}

export type CompareDiagnostic = {
  kind: "compare"
  metadataOnly: boolean
  prefix: DiagnosticPrefix
  requests: DiagnosticRequest[]
  issues: DiagnosticIssue[]
}

export type CompareDiagnosticInput = {
  log: ChatLog | null
  io: ChatIO | null
  structure: PromptStructure
  failed?: boolean
}

const EMPTY_STRUCTURE: PromptStructure = { tools: [], system: null, messages: [] }

const nonNegative = (value: unknown, digits: number): number | null => {
  const n = finite(value)
  return n === null || n < 0 ? null : round(n, digits)
}

const nsToMs = (value: unknown): number | null => {
  const n = nonNegative(value, 0)
  return n === null ? null : round(n / 1_000_000, 2)
}

const safeStatus = (value: unknown): DiagnosticStatus =>
  value === "success" || value === "error" || value === "running" ? value : "unknown"

/** 只读白名单字段；其它列（名称、供应商、模型、trace、session、错误原文等）不复制。 */
export function sanitizeLogMetadata(log: ChatLog): DiagnosticLogMetrics {
  const status = safeStatus(log.Status)
  const promptTokens = count(log.prompt_tokens)
  const cache = cacheMetadata(log)
  const cachedTokens = typeof cache.read === "number" ? cache.read : null
  const rate = cacheRate(log, cache)
  // 失败/在途（以及未知状态）行没有完成流式输出时，首包/输出耗时与 TPS
  // 会以默认 0 落库；0 不代表观测到 0，标成未知以免与成功样本算出假负差值。
  // 有非零值的有效耗时仍按原值保留。
  const unobservedZero = (value: number | null): number | null =>
    status !== "success" && value === 0 ? null : value
  return {
    status,
    hasIO: log.ChatIO === true,
    backup: log.Backup === true,
    bridged: !!log.upstream_style && log.upstream_style !== log.Style,
    retry: count(log.Retry),
    sizeBytes: count(log.Size),
    promptTokens,
    completionTokens: count(log.completion_tokens),
    totalTokens: count(log.total_tokens),
    cachedTokens,
    cache,
    cacheHitRate: rate === null ? null : round(rate, 1),
    proxyMs: nsToMs(log.ProxyTime),
    firstChunkMs: unobservedZero(nsToMs(log.FirstChunkTime)),
    completionMs: unobservedZero(nsToMs(log.ChunkTime)),
    tps: unobservedZero(nonNegative(log.Tps, 2)),
  }
}

/**
 * 失败样本的成功元数据对照：同请求名、同模型，取最近一条成功样本。
 * 只读调用方传入的当前页 peers，不发起任何网络请求。
 */
export function selectSuccessPeer(log: ChatLog, peers?: readonly ChatLog[] | null): ChatLog | null {
  if (!log || log.Status !== "error" || !Array.isArray(peers) || peers.length === 0) return null
  if (typeof log.Name !== "string" || typeof log.ProviderModel !== "string") return null
  if (log.Name.trim() === "" || log.ProviderModel.trim() === "") return null
  // 线性查找最近成功样本，不为一次对照复制/排序整页 peers。
  let best: ChatLog | null = null
  let bestTime = -Infinity
  for (const peer of peers) {
    if (!peer || peer.ID === log.ID || peer.Status !== "success") continue
    if (peer.Name !== log.Name || peer.ProviderModel !== log.ProviderModel) continue
    const time = timestampOf(peer) ?? 0
    if (!best || time > bestTime || (time === bestTime && peer.ID > best.ID)) {
      best = peer
      bestTime = time
    }
  }
  return best
}

const cacheMiss = (log: DiagnosticLogMetrics) => log.promptTokens > 0 && log.cachedTokens === 0

function issueList(log: DiagnosticLogMetrics): DiagnosticIssue[] {
  const issues: DiagnosticIssue[] = []
  if (log.status === "error") issues.push({ code: "statusError" })
  if (log.status === "running") issues.push({ code: "statusRunning" })
  if (!log.hasIO) issues.push({ code: "missingIO" })
  if (log.retry > 0) issues.push({ code: "retries", value: log.retry })
  if (cacheMiss(log)) issues.push({ code: "cacheMiss" })
  if (log.promptTokens === 0) issues.push({ code: "cacheUnknown" })
  if (log.backup) issues.push({ code: "backupUsed" })
  if (log.bridged) issues.push({ code: "bridged" })
  return issues
}

const delta = (sample: number | null, peer: number | null, digits: number): number | null =>
  sample === null || peer === null ? null : round(sample - peer, digits)

function compareMetrics(sample: DiagnosticLogMetrics, peer: DiagnosticLogMetrics): DiagnosticDelta {
  return {
    proxyMs: delta(sample.proxyMs, peer.proxyMs, 2),
    firstChunkMs: delta(sample.firstChunkMs, peer.firstChunkMs, 2),
    completionMs: delta(sample.completionMs, peer.completionMs, 2),
    totalTokens: delta(sample.totalTokens, peer.totalTokens, 0),
    cacheHitRate: delta(sample.cacheHitRate, peer.cacheHitRate, 1),
    tps: delta(sample.tps, peer.tps, 2),
    retry: round(sample.retry - peer.retry, 0),
  }
}

export function buildLogDiagnostic(
  log: ChatLog,
  peers?: readonly ChatLog[] | null
): LogDiagnostic {
  const sample = sanitizeLogMetadata(log)
  const matched = selectSuccessPeer(log, peers)
  const peer = matched ? sanitizeLogMetadata(matched) : null
  const peerStatus =
    sample.status !== "error" ? "not_applicable" : peer ? "available" : "unavailable"
  const issues = issueList(sample)
  if (peerStatus === "unavailable") issues.push({ code: "peerUnavailable" })
  return {
    kind: "log",
    sample,
    peer,
    peerStatus,
    comparison: peer ? compareMetrics(sample, peer) : null,
    issues,
  }
}

function divergence(entries: ReturnType<typeof toEntries>, prefixLen: number | null): DiagnosticDivergence {
  if (!entries.length) return { state: "unavailable" }
  if (prefixLen === null) return { state: "insufficient" }
  const entry = entries[prefixLen]
  return entry ? { state: "diverges", at: prefixLen + 1, kind: entry.kind } : { state: "contained" }
}

export function buildCompareDiagnostic(items: readonly CompareDiagnosticInput[], metadataOnly = false): CompareDiagnostic {
  const rows = items.map((item) => {
    const structure = item.structure ?? EMPTY_STRUCTURE
    const entries = metadataOnly || item.io === null ? [] : toEntries(structure)
    return { item, structure, entries }
  })
  const valid = rows.filter(({ entries }) => entries.length)
  const entryCount = valid.length < 2 ? null : commonPrefixEntries(valid.map((row) => row.structure))
  const breakdown = entryCount === null
    ? { tools: null, system: null, messages: null }
    : describePrefix(valid[0].entries.slice(0, entryCount))
  const requests = rows.map(({ item, structure, entries }, index): DiagnosticRequest => ({
    alias: "request_" + (index + 1),
    log: item.log ? sanitizeLogMetadata(item.log) : null,
    failed: item.failed === true,
    structure: entries.length ? {
      tools: structure.tools.length,
      system: structure.system ? 1 : 0,
      messages: structure.messages.length,
      total: entries.length,
    } : null,
    divergence: divergence(entries, entryCount),
  }))

  const total = requests.length
  const validIO = valid.length
  const missingIO = total - validIO
  const loadFailed = requests.filter((row) => row.failed).length
  const logs = requests.map((row) => row.log).filter((log) => log !== null)
  const { retries } = requestCounts(items.map((item) => item.log))
  const issues: DiagnosticIssue[] = []
  const add = (code: Extract<DiagnosticIssue, { value: number }>["code"], value: number) => {
    if (value > 0) issues.push({ code, value })
  }
  if (!metadataOnly) {
    if (entryCount === null) issues.push({ code: "insufficientIO", valid: validIO, total })
    add("missingIOCount", missingIO)
  }
  add("loadFailedCount", loadFailed)
  if (entryCount === 0) issues.push({ code: "noSharedPrefix" })
  add("failedRequests", logs.filter((log) => log.status === "error").length)
  add("totalRetries", retries)
  add("cacheMissCount", logs.filter(cacheMiss).length)
  add("cacheUnknownCount", logs.filter((log) => log.promptTokens === 0).length)
  return {
    kind: "compare",
    metadataOnly,
    prefix: { validIO, total, missingIO, loadFailed, entryCount, ...breakdown },
    requests,
    issues,
  }
}

function labelLine(t: DiagnosticTranslate, labels: Record<string, string | number>) {
  const fields = Object.entries(labels).map(([key, value]) => t("diagnostic.labels." + key) + ": " + value)
  return "- " + fields.join(" · ")
}

function metricLines(m: DiagnosticLogMetrics, t: DiagnosticTranslate) {
  const unknown = t("diagnostic.values.unknown")
  const bool = (value: boolean) => t(value ? "diagnostic.values.yes" : "diagnostic.values.no")
  const ms = (value: number | null) => value === null ? unknown : t("diagnostic.values.ms", { value: String(value) })
  return [
    labelLine(t, { status: t("diagnostic.status." + m.status), io: bool(m.hasIO), retry: m.retry }),
    labelLine(t, {
      backup: bool(m.backup), bridged: bool(m.bridged), size: t("diagnostic.values.bytes", { value: m.sizeBytes }),
    }),
    labelLine(t, {
      promptTokens: m.promptTokens,
      cachedTokens: m.cache.read === "invalid" ? t("logs:cache.invalid")
        : m.cachedTokens ?? (m.promptTokens > 0 ? t("logs:table.cache_unreported") : unknown),
      completionTokens: m.completionTokens, totalTokens: m.totalTokens,
    }),
    ...cacheFields(m.cache, t).map(([label, value]) => `- ${label}: ${value}`),
    labelLine(t, {
      cacheRate: m.cacheHitRate === null ? unknown : t("diagnostic.values.percent", { value: m.cacheHitRate.toFixed(1) }),
      proxy: ms(m.proxyMs), firstChunk: ms(m.firstChunkMs), chunk: ms(m.completionMs), tps: m.tps ?? unknown,
    }),
  ]
}

function issueLine(issue: DiagnosticIssue, t: DiagnosticTranslate) {
  if (issue.code === "cacheMiss") return t("logs:cache.zeroRead")
  const key = "diagnostic.issues." + issue.code
  if (issue.code === "insufficientIO") return t(key, { valid: issue.valid, total: issue.total })
  return "value" in issue ? t(key, { value: issue.value }) : t(key)
}

function finish(lines: string[], issues: DiagnosticIssue[], t: DiagnosticTranslate) {
  lines.push("", "## " + t("diagnostic.sections.issues"))
  if (!issues.length) lines.push("- " + t("diagnostic.issues.none"))
  for (const issue of issues) lines.push("- " + issueLine(issue, t))
  return boundedMarkdown(lines, LOG_DIAGNOSTIC_MAX_CHARS, () => t("diagnostic.truncated"))
}

function divergenceText(divergence: DiagnosticDivergence, t: DiagnosticTranslate): string {
  if (divergence.state !== "diverges") return t("diagnostic.values." + divergence.state)
  return t("diagnostic.values.diverges", {
    n: divergence.at,
    kind: t(`diagnostic.kinds.${divergence.kind}`),
  })
}

function deltaText(d: DiagnosticDelta, t: DiagnosticTranslate) {
  const unknown = t("diagnostic.values.unknown")
  const signed = (value: number | null, digits = 2) =>
    value === null ? unknown : (value > 0 ? "+" : "") + round(value, digits)
  return t("diagnostic.peer.deltaLine", {
    proxy: signed(d.proxyMs), firstChunk: signed(d.firstChunkMs), chunk: signed(d.completionMs),
    tokens: signed(d.totalTokens, 0),
    cacheRate: d.cacheHitRate === null ? unknown : t("diagnostic.values.pp", { value: signed(d.cacheHitRate, 1) }),
    tps: signed(d.tps), retry: signed(d.retry, 0),
  })
}

export function renderLogDiagnosticMarkdown(
  data: LogDiagnostic,
  t: DiagnosticTranslate = (key) => key
): string {
  const lines = [
    `# ${t("diagnostic.title")}`,
    t("diagnostic.task"),
    t("diagnostic.safety"),
    "",
    `## ${t("diagnostic.sections.sample")}`,
    ...metricLines(data.sample, t),
    `- ${t("diagnostic.limitations.metadataOnly")}`,
  ]

  if (data.peerStatus !== "not_applicable") {
    lines.push("", `## ${t("diagnostic.sections.peer")}`)
    if (data.peer && data.comparison) {
      lines.push(
        `- ${t("diagnostic.peer.available")}`,
        `- ${t("diagnostic.labels.peerSample")}`,
        ...metricLines(data.peer, t).map((line) => `  ${line}`),
        labelLine(t, { delta: deltaText(data.comparison, t) })
      )
    } else {
      lines.push(`- ${t("diagnostic.limitations.peerUnavailable")}`)
    }
  }
  return finish(lines, data.issues, t)
}

function prefixLines(p: DiagnosticPrefix, t: DiagnosticTranslate) {
  const lines = [
    `## ${t("diagnostic.sections.prefix")}`,
    labelLine(t, { requests: p.total, validIO: p.validIO, missingIO: p.missingIO, loadFailed: p.loadFailed }),
  ]
  if (p.entryCount === null) {
    lines.push(`- ${t("diagnostic.limitations.insufficientIO")}`)
  } else {
    lines.push(
      `- ${t("diagnostic.labels.prefixLength")}: ${p.entryCount}`,
      `- ${t("diagnostic.labels.prefixComposition", {
        tools: p.tools ?? 0,
        system: p.system ?? 0,
        messages: p.messages ?? 0,
      })}`
    )
    if (p.entryCount === 0) lines.push(`- ${t("diagnostic.prefix.none")}`)
  }
  return lines
}

export function renderCompareDiagnosticMarkdown(
  data: CompareDiagnostic,
  t: DiagnosticTranslate = (key) => key
): string {
  const p = data.prefix
  const lines = [
    `# ${t("diagnostic.compareTitle")}`,
    t("diagnostic.task"),
    t("diagnostic.safety"),
    "",
  ]
  if (data.metadataOnly) {
    lines.push(t("diagnostic.limitations.noIORead"), labelLine(t, { requests: p.total, loadFailed: p.loadFailed }))
  } else {
    lines.push(...prefixLines(p, t))
  }
  if (data.requests.some(request => request.log?.cache.responses)) lines.push(t("continuity.outboundScope"))

  lines.push("", `## ${t("diagnostic.sections.requests")}`)
  for (const request of data.requests) {
    lines.push(`### ${request.alias}`)
    if (request.failed) lines.push(labelLine(t, { loadFailed: t("diagnostic.values.yes") }))
    if (request.log) lines.push(...metricLines(request.log, t))
    else lines.push(labelLine(t, { status: t("diagnostic.values.missing") }))
    if (data.metadataOnly) continue
    const s = request.structure
    const structure = s
      ? t("diagnostic.labels.structureValue", { tools: s.tools, system: s.system, messages: s.messages })
      : t("diagnostic.values.unavailable")
    lines.push(labelLine(t, { structure }), labelLine(t, { divergence: divergenceText(request.divergence, t) }))
  }
  return finish(lines, data.issues, t)
}

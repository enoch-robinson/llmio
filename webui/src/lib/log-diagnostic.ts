import type { ChatIO, ChatLog } from "@/lib/api"
import {
  cacheHitRate,
  commonPrefixEntries,
  describePrefix,
  divergenceOf,
  toEntries,
  type PromptStructure,
} from "@/lib/compare"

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
  cacheHitRate: number | null
  proxyMs: number | null
  firstChunkMs: number | null
  completionMs: number | null
  tps: number | null
}

export type DiagnosticDelta = {
  proxyMs: number | null
  firstChunkMs: number | null
  completionMs: number | null
  totalTokens: number | null
  cacheHitRate: number | null
  tps: number | null
  retry: number
}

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

const finite = (value: unknown): number | null =>
  typeof value === "number" && Number.isFinite(value) ? value : null

const count = (value: unknown): number => Math.max(0, Math.floor(finite(value) ?? 0))

const round = (value: number, digits: number): number => {
  const factor = 10 ** digits
  const result = Math.round(value * factor) / factor
  return result === 0 ? 0 : result
}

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
  const cachedTokens = log.prompt_tokens_details?.cache_unreported
    ? null
    : count(log.prompt_tokens_details?.cached_tokens)
  const rate = cachedTokens === null ? null : cacheHitRate(promptTokens, cachedTokens)
  const firstChunkMs = nsToMs(log.FirstChunkTime)
  const completionMs = nsToMs(log.ChunkTime)
  const tps = nonNegative(log.Tps, 2)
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
    cacheHitRate: rate === null ? null : round(rate, 1),
    proxyMs: nsToMs(log.ProxyTime),
    firstChunkMs: unobservedZero(firstChunkMs),
    completionMs: unobservedZero(completionMs),
    tps: unobservedZero(tps),
  }
}

function createdTime(log: ChatLog): number {
  const parsed = Date.parse(log.CreatedAt)
  return Number.isFinite(parsed) ? parsed : 0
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
    if (
      !peer ||
      peer.ID === log.ID ||
      peer.Status !== "success" ||
      peer.Name !== log.Name ||
      peer.ProviderModel !== log.ProviderModel
    ) {
      continue
    }
    const time = createdTime(peer)
    if (!best || time > bestTime || (time === bestTime && peer.ID > best.ID)) {
      best = peer
      bestTime = time
    }
  }
  return best
}

function issueList(log: DiagnosticLogMetrics): DiagnosticIssue[] {
  const issues: DiagnosticIssue[] = []
  if (log.status === "error") issues.push({ code: "statusError" })
  if (log.status === "running") issues.push({ code: "statusRunning" })
  if (!log.hasIO) issues.push({ code: "missingIO" })
  if (log.retry > 0) issues.push({ code: "retries", value: log.retry })
  if (log.promptTokens > 0 && log.cachedTokens === 0) issues.push({ code: "cacheMiss" })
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

function structureCounts(structure: PromptStructure): DiagnosticStructureCounts {
  const total = toEntries(structure).length
  return {
    tools: structure.tools.length,
    system: structure.system ? 1 : 0,
    messages: structure.messages.length,
    total,
  }
}

function compareTotalRetries(items: readonly CompareDiagnosticInput[]): number {
  const perRequest = new Map<string, number>()
  items.forEach((item, index) => {
    const log = item.log
    if (!log) return
    const authKeyId = log.AuthKeyID
    const traceId = typeof log.TraceID === "string" ? log.TraceID : ""
    const key =
      typeof authKeyId === "number" &&
      Number.isSafeInteger(authKeyId) &&
      authKeyId >= 0 &&
      traceId.trim() !== ""
        ? JSON.stringify([authKeyId, traceId])
        : `row:${index}`
    const retry = count(log.Retry)
    const previous = perRequest.get(key)
    perRequest.set(key, previous === undefined ? retry : Math.max(previous, retry))
  })
  return [...perRequest.values()].reduce((sum, value) => sum + value, 0)
}

export function buildCompareDiagnostic(
  items: readonly CompareDiagnosticInput[]
): CompareDiagnostic {
  const rows = items.map((item) => {
    const structure = item.structure ?? EMPTY_STRUCTURE
    const entries = toEntries(structure)
    const validIO = item.io !== null && entries.length > 0
    return { item, structure, entries, validIO }
  })

  const valid = rows.filter((row) => row.validIO)
  const enough = valid.length >= 2
  const prefixLen = enough
    ? commonPrefixEntries(valid.map((row) => row.structure))
    : null
  const prefixEntries =
    prefixLen !== null && valid[0] ? toEntries(valid[0].structure).slice(0, prefixLen) : []
  const breakdown = prefixLen !== null ? describePrefix(prefixEntries) : null

  const requests: DiagnosticRequest[] = rows.map((row, index) => {
    const log = row.item.log ? sanitizeLogMetadata(row.item.log) : null
    let divergence: DiagnosticDivergence
    if (!row.validIO) divergence = { state: "unavailable" }
    else if (prefixLen === null) divergence = { state: "insufficient" }
    else {
      const d = divergenceOf(row.structure, prefixLen)
      divergence =
        d.divergesAt === null || !d.entry
          ? { state: "contained" }
          : { state: "diverges", at: d.divergesAt + 1, kind: d.entry.kind }
    }
    return {
      alias: `request_${index + 1}`,
      log,
      failed: row.item.failed === true,
      structure: row.validIO ? structureCounts(row.structure) : null,
      divergence,
    }
  })

  const missingIO = requests.filter((request) => request.structure === null).length
  const loadFailed = requests.filter((request) => request.failed).length
  const failedRequests = requests.filter((request) => request.log?.status === "error").length
  const totalRetries = compareTotalRetries(items)
  const cacheMissCount = requests.filter(
    (request) =>
      !!request.log && request.log.promptTokens > 0 && request.log.cachedTokens === 0
  ).length
  const cacheUnknownCount = requests.filter(
    (request) => !!request.log && request.log.promptTokens === 0
  ).length

  const issues: DiagnosticIssue[] = []
  if (!enough) {
    issues.push({ code: "insufficientIO", valid: valid.length, total: requests.length })
  }
  if (missingIO > 0) issues.push({ code: "missingIOCount", value: missingIO })
  if (loadFailed > 0) issues.push({ code: "loadFailedCount", value: loadFailed })
  if (enough && prefixLen === 0) issues.push({ code: "noSharedPrefix" })
  if (failedRequests > 0) issues.push({ code: "failedRequests", value: failedRequests })
  if (totalRetries > 0) issues.push({ code: "totalRetries", value: totalRetries })
  if (cacheMissCount > 0) issues.push({ code: "cacheMissCount", value: cacheMissCount })
  if (cacheUnknownCount > 0) {
    issues.push({ code: "cacheUnknownCount", value: cacheUnknownCount })
  }

  return {
    kind: "compare",
    prefix: {
      validIO: valid.length,
      total: requests.length,
      missingIO,
      loadFailed,
      entryCount: prefixLen,
      tools: breakdown ? breakdown.tools : null,
      system: breakdown ? breakdown.system : null,
      messages: breakdown ? breakdown.messages : null,
    },
    requests,
    issues,
  }
}

const unknownText = (t: DiagnosticTranslate): string => t("diagnostic.values.unknown")

const numberText = (value: number | null, t: DiagnosticTranslate, digits?: number): string =>
  value === null ? unknownText(t) : String(digits === undefined ? value : round(value, digits))

const signedText = (value: number | null, t: DiagnosticTranslate, digits: number): string =>
  value === null ? unknownText(t) : `${value > 0 ? "+" : ""}${round(value, digits)}`

const boolText = (value: boolean, t: DiagnosticTranslate): string =>
  t(value ? "diagnostic.values.yes" : "diagnostic.values.no")

const percentText = (value: number | null, t: DiagnosticTranslate): string =>
  value === null
    ? unknownText(t)
    : t("diagnostic.values.percent", { value: value.toFixed(1) })

const ppText = (value: number | null, t: DiagnosticTranslate): string =>
  value === null ? unknownText(t) : t("diagnostic.values.pp", { value: signedText(value, t, 1) })

const msText = (value: number | null, t: DiagnosticTranslate): string =>
  value === null ? unknownText(t) : t("diagnostic.values.ms", { value: numberText(value, t) })

const bytesText = (value: number, t: DiagnosticTranslate): string =>
  t("diagnostic.values.bytes", { value })

const yesNoUnknown = (value: boolean, t: DiagnosticTranslate): string => boolText(value, t)

function metricLines(metric: DiagnosticLogMetrics, t: DiagnosticTranslate): string[] {
  return [
    `- ${t("diagnostic.labels.status")}: ${t(`diagnostic.status.${metric.status}`)} · ${
      t("diagnostic.labels.io")
    }: ${boolText(metric.hasIO, t)} · ${t("diagnostic.labels.retry")}: ${metric.retry}`,
    `- ${t("diagnostic.labels.backup")}: ${boolText(metric.backup, t)} · ${
      t("diagnostic.labels.bridged")
    }: ${boolText(metric.bridged, t)} · ${t("diagnostic.labels.size")}: ${bytesText(metric.sizeBytes, t)}`,
    `- ${t("diagnostic.labels.promptTokens")}: ${metric.promptTokens} · ${
      t("diagnostic.labels.cachedTokens")
    }: ${numberText(metric.cachedTokens, t)} · ${t("diagnostic.labels.completionTokens")}: ${
      metric.completionTokens
    } · ${t("diagnostic.labels.totalTokens")}: ${metric.totalTokens}`,
    `- ${t("diagnostic.labels.cacheRate")}: ${percentText(metric.cacheHitRate, t)} · ${
      t("diagnostic.labels.proxy")
    }: ${msText(metric.proxyMs, t)} · ${t("diagnostic.labels.firstChunk")}: ${
      msText(metric.firstChunkMs, t)
    } · ${t("diagnostic.labels.chunk")}: ${msText(metric.completionMs, t)} · ${
      t("diagnostic.labels.tps")
    }: ${numberText(metric.tps, t)}`,
  ]
}

function issueLine(issue: DiagnosticIssue, t: DiagnosticTranslate): string {
  switch (issue.code) {
    case "statusError":
      return t("diagnostic.issues.statusError")
    case "statusRunning":
      return t("diagnostic.issues.statusRunning")
    case "missingIO":
      return t("diagnostic.issues.missingIO")
    case "cacheMiss":
      return t("diagnostic.issues.cacheMiss")
    case "cacheUnknown":
      return t("diagnostic.issues.cacheUnknown")
    case "backupUsed":
      return t("diagnostic.issues.backupUsed")
    case "bridged":
      return t("diagnostic.issues.bridged")
    case "peerUnavailable":
      return t("diagnostic.issues.peerUnavailable")
    case "retries":
      return t("diagnostic.issues.retries", { value: issue.value })
    case "insufficientIO":
      return t("diagnostic.issues.insufficientIO", { valid: issue.valid, total: issue.total })
    case "missingIOCount":
      return t("diagnostic.issues.missingIOCount", { value: issue.value })
    case "loadFailedCount":
      return t("diagnostic.issues.loadFailedCount", { value: issue.value })
    case "noSharedPrefix":
      return t("diagnostic.issues.noSharedPrefix")
    case "failedRequests":
      return t("diagnostic.issues.failedRequests", { value: issue.value })
    case "totalRetries":
      return t("diagnostic.issues.totalRetries", { value: issue.value })
    case "cacheMissCount":
      return t("diagnostic.issues.cacheMissCount", { value: issue.value })
    case "cacheUnknownCount":
      return t("diagnostic.issues.cacheUnknownCount", { value: issue.value })
  }
}

function issueLines(issues: DiagnosticIssue[], t: DiagnosticTranslate): string[] {
  return issues.length === 0
    ? [`- ${t("diagnostic.issues.none")}`]
    : issues.map((issue) => `- ${issueLine(issue, t)}`)
}

function finish(lines: string[], t: DiagnosticTranslate): string {
  const markdown = lines.join("\n")
  if (markdown.length <= LOG_DIAGNOSTIC_MAX_CHARS) return markdown
  const marker = `\n... ${t("diagnostic.truncated")}`
  return `${markdown.slice(0, LOG_DIAGNOSTIC_MAX_CHARS - marker.length)}${marker}`
}

function divergenceText(divergence: DiagnosticDivergence, t: DiagnosticTranslate): string {
  if (divergence.state === "unavailable") return t("diagnostic.values.unavailable")
  if (divergence.state === "insufficient") return t("diagnostic.values.insufficient")
  if (divergence.state === "contained") return t("diagnostic.values.contained")
  return t("diagnostic.values.diverges", {
    n: divergence.at,
    kind: t(`diagnostic.kinds.${divergence.kind}`),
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
        `- ${t("diagnostic.labels.delta")}: ${t("diagnostic.peer.deltaLine", {
          proxy: signedText(data.comparison.proxyMs, t, 2),
          firstChunk: signedText(data.comparison.firstChunkMs, t, 2),
          chunk: signedText(data.comparison.completionMs, t, 2),
          tokens: signedText(data.comparison.totalTokens, t, 0),
          cacheRate: ppText(data.comparison.cacheHitRate, t),
          tps: signedText(data.comparison.tps, t, 2),
          retry: signedText(data.comparison.retry, t, 0),
        })}`
      )
    } else {
      lines.push(`- ${t("diagnostic.limitations.peerUnavailable")}`)
    }
  }

  lines.push("", `## ${t("diagnostic.sections.issues")}`, ...issueLines(data.issues, t))
  return finish(lines, t)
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
    `## ${t("diagnostic.sections.prefix")}`,
    `- ${t("diagnostic.labels.requests")}: ${p.total} · ${t("diagnostic.labels.validIO")}: ${
      p.validIO
    } · ${t("diagnostic.labels.missingIO")}: ${p.missingIO} · ${
      t("diagnostic.labels.loadFailed")
    }: ${p.loadFailed}`,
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

  lines.push("", `## ${t("diagnostic.sections.requests")}`)
  for (const request of data.requests) {
    lines.push(`### ${request.alias}`)
    if (request.failed) {
      lines.push(`- ${t("diagnostic.labels.loadFailed")}: ${yesNoUnknown(true, t)}`)
    }
    if (request.log) {
      lines.push(...metricLines(request.log, t))
    } else {
      lines.push(`- ${t("diagnostic.labels.status")}: ${t("diagnostic.values.missing")}`)
    }
    if (request.structure) {
      const s = request.structure
      lines.push(
        `- ${t("diagnostic.labels.structure")}: ${t("diagnostic.labels.structureValue", {
          tools: s.tools,
          system: s.system,
          messages: s.messages,
        })}`
      )
    } else {
      lines.push(`- ${t("diagnostic.labels.structure")}: ${t("diagnostic.values.unavailable")}`)
    }
    lines.push(`- ${t("diagnostic.labels.divergence")}: ${divergenceText(request.divergence, t)}`)
  }

  lines.push("", `## ${t("diagnostic.sections.issues")}`, ...issueLines(data.issues, t))
  return finish(lines, t)
}

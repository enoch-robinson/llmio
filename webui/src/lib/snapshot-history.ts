import type {
  AgentSnapshotData, AgentSnapshotFilterCounts, AgentSnapshotKeyData, AgentSnapshotView, SnapshotRange,
} from "@/lib/agent-snapshot"
export const SNAPSHOT_HISTORY_VERSION = 1
export const SNAPSHOT_HISTORY_MAX_BYTES = 32 * 1024
const FORMAT = "llmio.agent-snapshot-history", MAX_TIME = 8_640_000_000_000_000, MAX_METRIC = 1e15
const VIEWS = new Set<AgentSnapshotView>(["trend", "breakdown", "latency", "errors", "models", "other"])
const CURRENCIES = new Set("USD CNY EUR GBP JPY HKD TWD KRW SGD AUD CAD CHF INR".split(" "))
const FILTER_KEYS = ["provider", "model", "key", "name", "ua", "status", "total"] as const
const COUNT_KEYS = ["total", "finished", "success", "failed", "running", "promptTokens", "completionTokens", "totalTokens", "cachedTokens", "totalRetries", "errorCategoryCount"] as const
const KEY_KEYS = [...COUNT_KEYS, "successRate", "cacheHitRate", "avgRetries", "mixedCurrency", "currency", "cost", "firstChunkMs", "tps", "proxyMs"] as const
const LATENCY_KEYS = ["p50", "p90", "p95", "p99", "avg", "max"] as const
const SNAPSHOT_KEYS = ["generatedAt", "range", "view", "filter", "statsTruncated", "outputTruncated", "truncated", "keyData"] as const
export type SnapshotHistoryError = "tooLarge" | "invalidJson" | "unsupportedVersion" | "invalidSchema"
export type SnapshotHistoryCostStatus = "comparable" | "mixed" | "differentCurrency" | "unavailable"
export interface SnapshotHistorySnapshot {
  generatedAt: number | null; range: SnapshotRange | null; view: AgentSnapshotView
  filter: AgentSnapshotFilterCounts; statsTruncated: boolean; outputTruncated: boolean
  truncated: boolean; keyData: AgentSnapshotKeyData
}
export interface SnapshotHistoryFile {
  format: typeof FORMAT; version: typeof SNAPSHOT_HISTORY_VERSION; snapshot: SnapshotHistorySnapshot
}
export type SnapshotHistoryParseResult =
  | { ok: true; snapshot: SnapshotHistorySnapshot } | { ok: false; error: SnapshotHistoryError }
export interface SnapshotHistoryComparison {
  sameWindow: boolean; truncated: boolean; totalsComparable: boolean; costStatus: SnapshotHistoryCostStatus
  deltas: {
    total: number | null; failed: number | null; successRate: number | null
    totalTokens: number | null; firstChunkP95: number | null; cost: number | null
  }
}
type Latency = AgentSnapshotKeyData["firstChunkMs"]; type Rec = Record<string, unknown>
const isRecord = (value: unknown): value is Rec =>
  typeof value === "object" && value !== null && !Array.isArray(value)
const exactKeys = (value: Rec, keys: readonly string[]) =>
  Object.keys(value).length === keys.length && keys.every((key) => Object.hasOwn(value, key))
const isTime = (value: unknown): value is number =>
  typeof value === "number" && Number.isSafeInteger(value) && value >= 0 && value <= MAX_TIME
const isCount = (value: unknown): value is number =>
  typeof value === "number" && Number.isSafeInteger(value) && value >= 0
const isMetric = (value: unknown): value is number =>
  typeof value === "number" && Number.isFinite(value) && value >= 0 && value <= MAX_METRIC
const copyLatency = (value: Latency): Latency => ({
  p50: value.p50, p90: value.p90, p95: value.p95, p99: value.p99, avg: value.avg, max: value.max,
})
const safeCurrency = (value: unknown): string | null =>
  typeof value === "string" && CURRENCIES.has(value) ? value : null
const round = (value: number, digits: number) => Math.round(value * 10 ** digits) / 10 ** digits
/** Whitelisted export: time, filter counts, truncation, aggregates and restricted currency only. */
export function buildSnapshotHistory(data: AgentSnapshotData): SnapshotHistoryFile {
  const k = data.keyData, f = data.filter, mixedCurrency = k.mixedCurrency === true
  const currency = mixedCurrency ? null : safeCurrency(k.currency)
  const cost = !mixedCurrency && currency !== null && k.cost !== null && isMetric(k.cost) ? k.cost : null
  // 持久化的是本期聚合快照：不含上期对照与长尾分组，截断只反映本期扫描。
  const statsTruncated = data.statsTruncated === true
  return {
    format: FORMAT, version: SNAPSHOT_HISTORY_VERSION,
    snapshot: {
      generatedAt: isTime(data.generatedAt) ? data.generatedAt : null,
      range: data.range ? { from: data.range.from, to: data.range.to } : null,
      view: VIEWS.has(data.view) ? data.view : "other",
      filter: { provider: f.provider, model: f.model, key: f.key, name: f.name, ua: f.ua, status: f.status, total: f.total },
      statsTruncated, outputTruncated: false, truncated: statsTruncated,
      keyData: {
        total: k.total, finished: k.finished, success: k.success, failed: k.failed, running: k.running,
        successRate: k.successRate, promptTokens: k.promptTokens, completionTokens: k.completionTokens,
        totalTokens: k.totalTokens, cachedTokens: k.cachedTokens, cacheHitRate: k.cacheHitRate,
        totalRetries: k.totalRetries, avgRetries: k.avgRetries, errorCategoryCount: k.errorCategoryCount,
        mixedCurrency, currency, cost, firstChunkMs: copyLatency(k.firstChunkMs), tps: copyLatency(k.tps),
        proxyMs: copyLatency(k.proxyMs),
      },
    },
  }
}
export function serializeSnapshotHistory(data: AgentSnapshotData): string {
  return `${JSON.stringify(buildSnapshotHistory(data), null, 2)}\n`
}
function parseLatency(value: unknown): Latency | null {
  if (!isRecord(value) || !exactKeys(value, LATENCY_KEYS)) return null
  if (!LATENCY_KEYS.every((key) => value[key] === null || isMetric(value[key]))) return null
  const out = {} as Latency
  for (const key of LATENCY_KEYS) out[key] = value[key] as number | null
  return out
}
function parseSnapshot(raw: unknown): SnapshotHistorySnapshot | null {
  if (!isRecord(raw) || !exactKeys(raw, SNAPSHOT_KEYS)) return null
  const { generatedAt, range, view, filter, statsTruncated, outputTruncated, truncated, keyData } = raw
  if (generatedAt !== null && !isTime(generatedAt)) return null
  let safeRange: SnapshotRange | null = null
  if (range !== null) {
    if (!isRecord(range) || !exactKeys(range, ["from", "to"]) || !isTime(range.from) || !isTime(range.to) || range.to <= range.from) return null
    safeRange = { from: range.from, to: range.to }
  }
  if (typeof view !== "string" || !VIEWS.has(view as AgentSnapshotView)) return null
  if (!isRecord(filter) || !exactKeys(filter, FILTER_KEYS)) return null
  const counts = FILTER_KEYS.map((key) => filter[key])
  if (!counts.every(isCount)) return null
  const [provider, model, key, name, ua, status, total] = counts as number[]
  if (total !== provider + model + key + name + ua + status) return null
  if (typeof statsTruncated !== "boolean" || typeof outputTruncated !== "boolean" || typeof truncated !== "boolean") return null
  if (truncated !== (statsTruncated || outputTruncated)) return null
  if (!isRecord(keyData) || !exactKeys(keyData, KEY_KEYS) || !COUNT_KEYS.every((field) => isCount(keyData[field]))) return null
  const kTotal = keyData.total as number, kSuccess = keyData.success as number, kFailed = keyData.failed as number
  if (keyData.finished !== kSuccess + kFailed || kFailed > kTotal || (keyData.finished as number) > kTotal || (keyData.running as number) > kTotal) return null
  const rate = (v: unknown) => v === null || (typeof v === "number" && Number.isFinite(v) && v >= 0 && v <= 100)
  if (!rate(keyData.successRate) || !rate(keyData.cacheHitRate)) return null
  if (keyData.avgRetries !== null && !isMetric(keyData.avgRetries)) return null
  if (typeof keyData.mixedCurrency !== "boolean") return null
  const currency = keyData.currency === null ? null : safeCurrency(keyData.currency)
  if ((keyData.currency !== null && currency === null) || (keyData.cost !== null && !isMetric(keyData.cost))) return null
  if ((keyData.mixedCurrency && (currency !== null || keyData.cost !== null)) || (keyData.cost !== null && currency === null)) return null
  const firstChunkMs = parseLatency(keyData.firstChunkMs), tps = parseLatency(keyData.tps), proxyMs = parseLatency(keyData.proxyMs)
  if (!firstChunkMs || !tps || !proxyMs) return null
  return {
    generatedAt: generatedAt as number | null, range: safeRange, view: view as AgentSnapshotView,
    filter: { provider, model, key, name, ua, status, total }, statsTruncated, outputTruncated, truncated,
    keyData: {
      ...(keyData as unknown as AgentSnapshotKeyData), currency, cost: keyData.cost as number | null,
      firstChunkMs, tps, proxyMs,
    },
  }
}
export function parseSnapshotHistory(text: string): SnapshotHistoryParseResult {
  if (new TextEncoder().encode(text).byteLength > SNAPSHOT_HISTORY_MAX_BYTES) return { ok: false, error: "tooLarge" }
  let raw: unknown
  try {
    raw = JSON.parse(text)
  } catch {
    return { ok: false, error: "invalidJson" }
  }
  if (!isRecord(raw) || !exactKeys(raw, ["format", "version", "snapshot"])) return { ok: false, error: "invalidSchema" }
  if (raw.format !== FORMAT || !isCount(raw.version) || raw.version < 1) return { ok: false, error: "invalidSchema" }
  if (raw.version !== SNAPSHOT_HISTORY_VERSION) return { ok: false, error: "unsupportedVersion" }
  const snapshot = parseSnapshot(raw.snapshot)
  return snapshot ? { ok: true, snapshot } : { ok: false, error: "invalidSchema" }
}
export function compareSnapshotHistory(data: AgentSnapshotData, history: SnapshotHistorySnapshot): SnapshotHistoryComparison {
  const current = buildSnapshotHistory(data).snapshot
  const duration = (range: SnapshotRange | null) => range ? range.to - range.from : null
  const curDuration = duration(current.range), historyDuration = duration(history.range)
  const sameWindow = curDuration !== null && historyDuration !== null && curDuration === historyDuration
  const truncated = current.statsTruncated || history.statsTruncated
  const totalsComparable = sameWindow && !truncated
  const ck = current.keyData, hk = history.keyData
  const delta = (cur: number | null, prev: number | null, digits: number) =>
    totalsComparable && cur !== null && prev !== null ? round(cur - prev, digits) : null
  let costStatus: SnapshotHistoryCostStatus = "unavailable"
  if (ck.mixedCurrency || hk.mixedCurrency) costStatus = "mixed"
  else if (ck.currency !== null && hk.currency !== null && ck.currency !== hk.currency) costStatus = "differentCurrency"
  else if (ck.currency !== null && hk.currency !== null && ck.cost !== null && hk.cost !== null) costStatus = "comparable"
  return {
    sameWindow, truncated, totalsComparable, costStatus,
    deltas: {
      total: totalsComparable ? ck.total - hk.total : null,
      failed: totalsComparable ? ck.failed - hk.failed : null,
      successRate: delta(ck.successRate, hk.successRate, 1),
      totalTokens: totalsComparable ? ck.totalTokens - hk.totalTokens : null,
      firstChunkP95: delta(ck.firstChunkMs.p95, hk.firstChunkMs.p95, 2),
      cost: totalsComparable && costStatus === "comparable" ? round(ck.cost as number - (hk.cost as number), 6) : null,
    },
  }
}

import type { ChatLog } from "@/lib/api"
import { formatCost } from "@/lib/format"
import { computeCost } from "@/lib/logs-columns"

/**
 * 会话洞察（当前页样本）。
 *
 * 只说当前页已加载日志能证明的事：
 * - 只有非空 SessionID 且 AuthKeyID 是明确数值（含 0）的行参与分组；
 *   同一 SessionID 在不同 AuthKeyID 下是不同组，绝不跨 key 合并。
 * - TraceID 非空时按 TraceID 去重请求，空 TraceID 按行计；
 *   同一 TraceID 的重试取最大 Retry，再对各请求求和。
 * - 成功 Token 与成本只统计 Status === "success" 的行；成本复用 computeCost，
 *   出现混币或未知币种时不给合计。
 * - 上下文增长线索只看成功项按 CreatedAt 升序的首末 prompt_tokens，
 *   成功样本不足两条时留空（null），不推断趋势。
 * - 不读取 IO、不发起请求；输出对象不含 session/key/trace/名称/原文/错误/URL。
 */

export const KNOWN_CURRENCIES = new Set(
  "USD CNY EUR GBP JPY HKD TWD KRW SGD AUD CAD CHF INR".split(" ")
)

export type SessionInsightsTranslate = (
  key: string,
  options?: Record<string, unknown>
) => string

export type SessionContextGrowth = {
  firstPromptTokens: number
  lastPromptTokens: number
  delta: number
}

export type SessionCostStatus = "available" | "mixed" | "unknown"

export type SessionGroupSummary = {
  /** 匿名别名：按最新日志时间倒序分配 session_1、session_2… */
  alias: string
  /** 仅界面用于定位日志行，不进入复制摘要。 */
  latestLogId: number
  firstAt: number | null
  lastAt: number | null
  attempts: number
  requests: number
  failedAttempts: number
  retries: number
  successCount: number
  successTokens: {
    input: number
    output: number
    cached: number
  }
  costStatus: SessionCostStatus
  cost: { value: number; currency: string } | null
  contextGrowth: SessionContextGrowth | null
}

export type SessionInsightsData = {
  groups: SessionGroupSummary[]
  ignored: number
}

const finite = (value: unknown): number | null =>
  typeof value === "number" && Number.isFinite(value) ? value : null

const count = (value: unknown): number => Math.max(0, Math.floor(finite(value) ?? 0))

const round = (value: number, digits: number): number => {
  const factor = 10 ** digits
  const result = Math.round(value * factor) / factor
  return result === 0 ? 0 : result
}

function timestampOf(log: ChatLog): number | null {
  const parsed = Date.parse(log.CreatedAt)
  return Number.isFinite(parsed) ? parsed : null
}

function groupKey(log: ChatLog): string | null {
  const sessionId = typeof log.SessionID === "string" ? log.SessionID : ""
  // 只用 trim 判断是否纯空白；实际分组键保留原始字符串，不合并不同 ID。
  if (sessionId.trim() === "") return null
  // undefined/null/字符串/负数/小数/超安全整数都不是明确有效值；0 有效。
  const authKeyId = log.AuthKeyID
  if (
    typeof authKeyId !== "number" ||
    !Number.isSafeInteger(authKeyId) ||
    authKeyId < 0
  ) {
    return null
  }
  return JSON.stringify([sessionId, authKeyId])
}

function hasTokenUsage(log: ChatLog): boolean {
  const cached = count(log.prompt_tokens_details?.cached_tokens)
  return (
    count(log.prompt_tokens) > 0 ||
    count(log.completion_tokens) > 0 ||
    cached > 0
  )
}

function hasAnyPricing(log: ChatLog): boolean {
  const prices = [log.input_price, log.cache_read_price, log.output_price]
  return prices.some((price) => (finite(price) ?? 0) !== 0)
}

function summarizeCost(
  successLogs: ChatLog[]
): { status: SessionCostStatus; cost: { value: number; currency: string } | null } {
  if (successLogs.length === 0) return { status: "unknown", cost: null }
  const currencies = new Set<string>()
  let total = 0
  let known = true
  let unpricedUsage = false
  for (const log of successLogs) {
    const currency =
      typeof log.currency === "string" ? log.currency.trim().toUpperCase() : ""
    if (!KNOWN_CURRENCIES.has(currency)) {
      known = false
      continue
    }
    // 有用量但三档单价全为 0，很可能是价格未配置：不能把合计写成确定的 0。
    if (hasTokenUsage(log) && !hasAnyPricing(log)) unpricedUsage = true
    const value = computeCost(log)
    if (!Number.isFinite(value)) {
      known = false
      continue
    }
    currencies.add(currency)
    total += value
  }
  if (!known || currencies.size === 0 || unpricedUsage) {
    return { status: "unknown", cost: null }
  }
  if (currencies.size > 1) return { status: "mixed", cost: null }
  return {
    status: "available",
    cost: { value: round(total, 6), currency: [...currencies][0] },
  }
}

function contextGrowth(successLogs: ChatLog[]): SessionContextGrowth | null {
  if (successLogs.length < 2) return null
  const ordered = successLogs
    .map((log, index) => ({
      log,
      time: timestampOf(log) ?? -Infinity,
      index,
    }))
    .sort((a, b) => {
      if (a.time !== b.time) return a.time - b.time
      if (a.log.ID !== b.log.ID) return a.log.ID - b.log.ID
      return a.index - b.index
    })
  const first = count(ordered[0].log.prompt_tokens)
  const last = count(ordered[ordered.length - 1].log.prompt_tokens)
  // 首或末成功项输入 Token 为 0 时可能是 usage 缺失，不能把 0 -> 2000 当作增长。
  if (first === 0 || last === 0) return null
  return { firstPromptTokens: first, lastPromptTokens: last, delta: last - first }
}

function summarizeGroup(logs: ChatLog[]): Omit<SessionGroupSummary, "alias"> {
  const attempts = logs.length
  const failedAttempts = logs.filter((log) => log.Status === "error").length
  const successLogs = logs.filter((log) => log.Status === "success")

  const requestRetries = new Map<string, number>()
  logs.forEach((log, index) => {
    const traceId = typeof log.TraceID === "string" ? log.TraceID : ""
    // 纯空白视为空 TraceID（按行）；非空 TraceID 保留原值作为去重键。
    const requestKey = traceId.trim() === "" ? `row:${index}` : `trace:${traceId}`
    const retry = count(log.Retry)
    const previous = requestRetries.get(requestKey)
    requestRetries.set(requestKey, previous === undefined ? retry : Math.max(previous, retry))
  })
  const retries = [...requestRetries.values()].reduce((sum, value) => sum + value, 0)

  const successTokens = successLogs.reduce(
    (sum, log) => ({
      input: sum.input + count(log.prompt_tokens),
      output: sum.output + count(log.completion_tokens),
      cached: sum.cached + count(log.prompt_tokens_details?.cached_tokens),
    }),
    { input: 0, output: 0, cached: 0 }
  )

  const times = logs
    .map(timestampOf)
    .filter((time): time is number => time !== null)
  const firstAt = times.length > 0 ? Math.min(...times) : null
  const lastAt = times.length > 0 ? Math.max(...times) : null

  let latest = logs[0]
  let latestTime = timestampOf(latest) ?? -Infinity
  for (const log of logs.slice(1)) {
    const time = timestampOf(log) ?? -Infinity
    if (time > latestTime || (time === latestTime && log.ID > latest.ID)) {
      latest = log
      latestTime = time
    }
  }

  const { status: costStatus, cost } = summarizeCost(successLogs)
  return {
    latestLogId: latest.ID,
    firstAt,
    lastAt,
    attempts,
    requests: requestRetries.size,
    failedAttempts,
    retries,
    successCount: successLogs.length,
    successTokens,
    costStatus,
    cost,
    contextGrowth: contextGrowth(successLogs),
  }
}

export function buildSessionInsights(logs: readonly ChatLog[]): SessionInsightsData {
  const buckets = new Map<string, ChatLog[]>()
  let ignored = 0
  for (const log of logs) {
    if (!log) {
      ignored++
      continue
    }
    const key = groupKey(log)
    if (key === null) {
      ignored++
      continue
    }
    const bucket = buckets.get(key)
    if (bucket) bucket.push(log)
    else buckets.set(key, [log])
  }

  const groups = [...buckets.values()]
    .map(summarizeGroup)
    .sort((a, b) => (b.lastAt ?? -Infinity) - (a.lastAt ?? -Infinity) || b.latestLogId - a.latestLogId)
    .map((group, index): SessionGroupSummary => ({ ...group, alias: `session_${index + 1}` }))
  return { groups, ignored }
}

export function sessionCostText(
  group: SessionGroupSummary,
  t: SessionInsightsTranslate
): string {
  if (group.costStatus === "available" && group.cost) {
    return `${formatCost(group.cost.value, group.cost.currency)} (${group.cost.currency})`
  }
  return t(
    group.costStatus === "mixed"
      ? "sessionInsights.costUnavailableMixed"
      : "sessionInsights.costUnavailableUnknown"
  )
}

export function sessionGrowthText(
  group: SessionGroupSummary,
  t: SessionInsightsTranslate
): string {
  if (!group.contextGrowth) return t("sessionInsights.contextInsufficient")
  return t("sessionInsights.contextGrowthValue", {
    first: group.contextGrowth.firstPromptTokens,
    last: group.contextGrowth.lastPromptTokens,
    delta:
      group.contextGrowth.delta > 0
        ? `+${group.contextGrowth.delta}`
        : group.contextGrowth.delta,
  })
}

export function renderSessionSummaryMarkdown(
  group: SessionGroupSummary,
  t: SessionInsightsTranslate = (key) => key
): string {
  const range =
    group.firstAt === null || group.lastAt === null
      ? t("sessionInsights.unknown")
      : `${new Date(group.firstAt).toISOString()} – ${new Date(group.lastAt).toISOString()}`

  return [
    `# ${t("sessionInsights.summaryTitle", { alias: group.alias })}`,
    `- ${t("sessionInsights.summaryNote")}`,
    `- ${t("sessionInsights.range")}: ${range}`,
    `- ${t("sessionInsights.attempts")}: ${group.attempts}`,
    `- ${t("sessionInsights.requests")}: ${group.requests}`,
    `- ${t("sessionInsights.failedAttempts")}: ${group.failedAttempts}`,
    `- ${t("sessionInsights.retries")}: ${group.retries}`,
    `- ${t("sessionInsights.successTokens")}: ${t("sessionInsights.tokensValue", {
      input: group.successTokens.input,
      output: group.successTokens.output,
      cached: group.successTokens.cached,
    })}`,
    `- ${t("sessionInsights.cost")}: ${sessionCostText(group, t)}`,
    `- ${t("sessionInsights.contextGrowth")}: ${sessionGrowthText(group, t)}`,
  ].join("\n")
}

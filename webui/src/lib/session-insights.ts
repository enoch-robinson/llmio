import type { ChatLog } from "@/lib/api"
import { formatCost } from "@/lib/format"
import { computeCost } from "@/lib/logs-columns"
import { count, CURRENCY_CODES, finite, requestCounts, round, scopedId, timestampOf } from "@/lib/log-diagnostic-values"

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

export const KNOWN_CURRENCIES = new Set(CURRENCY_CODES.split(" "))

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

function summarizeCost(logs: ChatLog[]): Pick<SessionGroupSummary, "costStatus" | "cost"> {
  const unknown = { costStatus: "unknown", cost: null } as const
  const currencies = new Set<string>()
  let total = 0
  for (const log of logs) {
    const currency = typeof log.currency === "string" ? log.currency.trim().toUpperCase() : ""
    if (!KNOWN_CURRENCIES.has(currency)) return unknown
    const usage = [log.prompt_tokens, log.completion_tokens, log.prompt_tokens_details?.cached_tokens]
    const prices = [log.input_price, log.cache_read_price, log.output_price]
    // 有用量但三档单价全为 0，很可能是价格未配置：不能把合计写成确定的 0。
    if (usage.some((v) => count(v) > 0) && prices.every((v) => (finite(v) ?? 0) === 0)) return unknown
    const value = computeCost(log)
    if (!Number.isFinite(value)) return unknown
    currencies.add(currency)
    total += value
  }
  if (!currencies.size) return unknown
  if (currencies.size > 1) return { costStatus: "mixed", cost: null }
  return { costStatus: "available", cost: { value: round(total, 6), currency: [...currencies][0] } }
}

function chronological(a: ChatLog, b: ChatLog) {
  return (timestampOf(a) ?? -Infinity) - (timestampOf(b) ?? -Infinity) || a.ID - b.ID
}

function contextGrowth(successLogs: ChatLog[]): SessionContextGrowth | null {
  if (successLogs.length < 2) return null
  const ordered = [...successLogs].sort(chronological)
  const first = count(ordered[0].prompt_tokens)
  const last = count(ordered[ordered.length - 1].prompt_tokens)
  // 首或末成功项输入 Token 为 0 时可能是 usage 缺失，不能把 0 -> 2000 当作增长。
  if (first === 0 || last === 0) return null
  return { firstPromptTokens: first, lastPromptTokens: last, delta: last - first }
}

function summarizeGroup(logs: ChatLog[]): Omit<SessionGroupSummary, "alias"> {
  const successLogs = logs.filter((log) => log.Status === "success")
  const successTokens = { input: 0, output: 0, cached: 0 }
  for (const log of successLogs) {
    successTokens.input += count(log.prompt_tokens)
    successTokens.output += count(log.completion_tokens)
    successTokens.cached += count(log.prompt_tokens_details?.cached_tokens)
  }
  const times = logs.map(timestampOf).filter((time) => time !== null)
  const latest = logs.reduce((a, b) => chronological(a, b) < 0 ? b : a)
  const { requests, retries } = requestCounts(logs)
  return {
    latestLogId: latest.ID,
    firstAt: times.length ? Math.min(...times) : null,
    lastAt: timestampOf(latest),
    attempts: logs.length,
    requests,
    failedAttempts: logs.filter((log) => log.Status === "error").length,
    retries,
    successCount: successLogs.length,
    successTokens,
    ...summarizeCost(successLogs),
    contextGrowth: contextGrowth(successLogs),
  }
}

export function buildSessionInsights(logs: readonly ChatLog[]): SessionInsightsData {
  const buckets = new Map<string, ChatLog[]>()
  let ignored = 0
  for (const log of logs) {
    const key = log ? scopedId(log.AuthKeyID, log.SessionID) : null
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
  return t(group.costStatus === "mixed" ? "sessionInsights.costUnavailableMixed" : "sessionInsights.costUnavailableUnknown")
}

export function sessionGrowthText(
  group: SessionGroupSummary,
  t: SessionInsightsTranslate
): string {
  if (!group.contextGrowth) return t("sessionInsights.contextInsufficient")
  const { firstPromptTokens: first, lastPromptTokens: last, delta } = group.contextGrowth
  return t("sessionInsights.contextGrowthValue", {
    first, last, delta: delta > 0 ? "+" + delta : delta,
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

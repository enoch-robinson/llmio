import type { ChatLog } from "@/lib/api"

export const CURRENCY_CODES = "USD CNY EUR GBP JPY HKD TWD KRW SGD AUD CAD CHF INR"
export const finite = (value: unknown) => typeof value === "number" && Number.isFinite(value) ? value : null
export const count = (value: unknown) => Math.max(0, Math.floor(finite(value) ?? 0))
export const timestampOf = (log: ChatLog) => finite(Date.parse(log.CreatedAt))

export function round(value: number, digits: number) {
  const factor = 10 ** digits
  const result = Math.round(value * factor) / factor
  return result === 0 ? 0 : result
}

export function scopedId(key: unknown, id: unknown) {
  if (typeof key !== "number" || !Number.isSafeInteger(key) || key < 0) return null
  return typeof id === "string" && id.trim() !== "" ? JSON.stringify([key, id]) : null
}

export function requestCounts(logs: readonly (ChatLog | null)[]) {
  const attempts = new Map<string | number, number>()
  logs.forEach((log, index) => {
    if (!log) return
    const key = scopedId(log.AuthKeyID, log.TraceID) ?? index
    attempts.set(key, Math.max(attempts.get(key) ?? 0, count(log.Retry)))
  })
  const retries = [...attempts.values()].reduce((sum, value) => sum + value, 0)
  return { requests: attempts.size, retries }
}

export function boundedMarkdown(lines: string[], limit: number, truncated: () => string) {
  const markdown = lines.join("\n")
  if (markdown.length <= limit) return markdown
  const marker = `\n... ${truncated()}`
  return markdown.slice(0, limit - marker.length) + marker
}

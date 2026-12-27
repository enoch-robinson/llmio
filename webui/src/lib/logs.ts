import type { ChatLog } from "@/lib/api"

// requestName 是客户端请求名，providerModel 是转发给上游的模型 ID。
export const LOGS_MULTI_KEYS = [
  "providerName",
  "requestName",
  "providerModel",
  "status",
  "style",
  "authKey",
] as const

export type LogsMultiKey = (typeof LOGS_MULTI_KEYS)[number]
export type LogsMultiFilter = Record<LogsMultiKey, string[]>

export function parseMulti(raw: string | null | undefined): string[] {
  const parts = (raw ?? "")
    .split(",")
    .map((s) => s.trim())
    .filter(Boolean)
  return [...new Set(parts)]
}

export function joinMulti(values: string[]): string {
  return values.join(",")
}

export function readMultiFilter(get: (key: string) => string | null): LogsMultiFilter {
  const out = {} as LogsMultiFilter
  for (const key of LOGS_MULTI_KEYS) out[key] = parseMulti(get(key))
  return out
}

export function applyMultiFilter(params: URLSearchParams, key: LogsMultiKey, values: string[]): URLSearchParams {
  const csv = joinMulti(values)
  if (csv) params.set(key, csv)
  else params.delete(key)
  params.delete("page")
  return params
}

export function activeMultiCount(filter: LogsMultiFilter): number {
  return LOGS_MULTI_KEYS.reduce((n, key) => n + filter[key].length, 0)
}

// 失败请求也可能记录了请求体。列表和详情使用相同判据。
export function canViewChatIO(log: ChatLog): boolean {
  return !!log.ChatIO && (log.Status === "success" || log.Status === "error")
}

export { toggleValue as toggleMulti } from "@/lib/utils"

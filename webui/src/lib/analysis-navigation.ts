import { VIEWS, type AnalyticsFilter, type AnalyticsView } from "@/lib/analytics"

export interface AnalysisRange {
  from: number
  to: number
}

export interface AnalysisNavigationState {
  /** Exact loaded stats range in Unix milliseconds. */
  range: AnalysisRange
  filter: AnalyticsFilter
  view: AnalyticsView
  granularity: string
}

export interface AnalysisRouteState {
  analysis: AnalysisNavigationState
}

const FILTER_KEYS = ["provider", "model", "key", "name", "ua", "status"] as const
const STATE_KEYS = ["range", "filter", "view", "granularity"] as const
const MAX_TIME = 8_640_000_000_000_000

const isRecord = (value: unknown): value is Record<string, unknown> =>
  typeof value === "object" && value !== null && !Array.isArray(value)
const exactKeys = (value: Record<string, unknown>, keys: readonly string[]) =>
  Object.keys(value).length === keys.length && keys.every((key) => Object.hasOwn(value, key))

function readRange(value: unknown): AnalysisRange | null {
  if (!isRecord(value) || !exactKeys(value, ["from", "to"])) return null
  const { from, to } = value
  if (
    typeof from !== "number" || !Number.isSafeInteger(from) || from < 0 || from > MAX_TIME ||
    typeof to !== "number" || !Number.isSafeInteger(to) || to < 0 || to > MAX_TIME || from >= to
  ) return null
  return { from, to }
}

function readFilter(value: unknown): AnalyticsFilter | null {
  if (!isRecord(value) || !exactKeys(value, FILTER_KEYS)) return null
  const out = {} as AnalyticsFilter
  for (const key of FILTER_KEYS) {
    const list = value[key]
    if (!Array.isArray(list) || !list.every((item) => typeof item === "string")) return null
    out[key] = [...list]
  }
  return out
}

/** Reads the inner analysis contract from React Router state; rejects anything malformed. */
export function readAnalysisState(state: unknown): AnalysisNavigationState | null {
  if (!isRecord(state) || !exactKeys(state, ["analysis"])) return null
  const raw = state.analysis
  if (!isRecord(raw) || !exactKeys(raw, STATE_KEYS)) return null
  const range = readRange(raw.range)
  const filter = readFilter(raw.filter)
  const { view, granularity } = raw
  if (!range || !filter) return null
  if (typeof view !== "string" || !(VIEWS as readonly string[]).includes(view)) return null
  if (
    typeof granularity !== "string" || granularity.length === 0 || granularity.length > 32 ||
    !/^[A-Za-z0-9_-]+$/.test(granularity)
  ) return null
  return { range, filter, view: view as AnalyticsView, granularity }
}

/**
 * Logs destination filter for the current analytics view.
 * Errors view must query only error status; an existing status filter that excludes
 * error cannot be silently rewritten, so it returns null instead.
 */
export function logsFilterForView(
  filter: AnalyticsFilter, view: AnalyticsView
): AnalyticsFilter | null {
  const copy: AnalyticsFilter = {
    provider: [...filter.provider], model: [...filter.model], key: [...filter.key],
    name: [...filter.name], ua: [...filter.ua], status: [...filter.status],
  }
  if (view !== "errors") return copy
  if (filter.status.length > 0 && !filter.status.includes("error")) return null
  return { ...copy, status: ["error"] }
}

/** Milliseconds -> local datetime-local value, preserving seconds (unlike minute-only toLocalInput). */
export function toLocalInputSeconds(ms: number): string {
  if (!Number.isFinite(ms)) return ""
  const d = new Date(ms)
  if (Number.isNaN(d.getTime())) return ""
  const pad = (n: number) => String(n).padStart(2, "0")
  return `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())}T${pad(d.getHours())}:${pad(d.getMinutes())}:${pad(d.getSeconds())}`
}

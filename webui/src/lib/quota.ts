import type { StatusKey } from "@/lib/palette"

export type Unit = "%" | "CNY" | "USD" | "tokens" | "CREDITS" | "次" | ""
export type UnitKind = "percent" | "money" | "amount" | "unknown"
export type Window = "5h" | "day" | "week" | "month" | "total" | ""
export type QuotaStatus = "ok" | "warning" | "exhausted" | "unknown"
export type QuotaSourceType = "builtin" | "http" | "script"

export interface QuotaItem {
  id: string
  label: string
  used: number | null
  total: number | null
  remaining: number | null
  percent: number | null
  unit: Unit
  window: Window
  resetAt?: string
  expireAt?: string
  status: QuotaStatus
  format?: string
  extra?: Record<string, unknown>
  text: string
}

export interface QuotaSource {
  id: string
  name: string
  enabled: boolean
  type: QuotaSourceType
  note?: string
  warningAt?: number
  timeout?: number
  builtin?: string
  baseUrl?: string
  apiKey?: string
  path?: string
  method?: string
  query?: unknown
  headers?: Record<string, unknown>
  itemsPath?: string
  map?: Record<string, unknown>
  url?: string
  body?: unknown
  auth?: { type: string; header?: string; user?: string; token?: string }
  constants?: Record<string, unknown>
  scriptSource?: string
  env?: Record<string, string>
  allowFetch?: boolean
}

type SourceIdentity = Pick<QuotaSource, "id" | "name" | "enabled" | "type" | "note">

interface QuotaResult {
  ok: boolean
  items: QuotaItem[] | null
  status: QuotaStatus
  error?: string
  warning?: string
}

export interface QuotaSourceResult extends SourceIdentity, QuotaResult {
  latencyMs: number
  updatedAt: number
  cached: boolean
}

export interface QuotaTestResult extends QuotaResult {
  rawValue?: unknown
  durationMs: number
}

export interface QuotaWorstItem extends Pick<QuotaItem, "id" | "label" | "status" | "percent"> {
  sourceId: string
  sourceName: string
}

export interface QuotaSummary {
  totalSources: number
  okSources: number
  failSources: number
  totalItems: number
  worst: QuotaWorstItem | null
}

export interface QuotaRunResult {
  generatedAt: number
  refreshInterval: number
  warningAt: number
  sources: QuotaSourceResult[]
  summary: QuotaSummary
}

export interface QuotaConfig {
  refreshInterval: number
  warningAt: number
  sources: QuotaSource[]
}

export interface QuotaBuiltinInfo {
  id: string
  label: string
  doc: string
  defaultBaseUrl?: string
  defaultPath?: string
  verified: boolean
  generic?: boolean
  needsLogin?: boolean
  envKeys?: string[]
}

export interface QuotaConfigResponse {
  config: QuotaConfig
  builtins: QuotaBuiltinInfo[]
  configPath: string
  writeEnabled: boolean
  defaultRefresh: number
  defaultWarning: number
}

export function editableSource(result: SourceIdentity, config: QuotaSource | undefined): QuotaSource {
  if (config) return { ...config }
  const { id, name, enabled, type, note } = result
  return { id, name, enabled, type, note }
}

export type QuotaCardEntry =
  | { kind: "result"; result: QuotaSourceResult }
  | { kind: "disabled"; source: QuotaSource }

export function quotaCardEntries(
  results: QuotaSourceResult[],
  config: QuotaConfig | undefined
): QuotaCardEntry[] {
  const cards: QuotaCardEntry[] = results.map((result) => ({ kind: "result", result }))
  const ran = new Set(results.map((result) => result.id))
  for (const source of config?.sources ?? []) {
    if (!source.enabled && !ran.has(source.id)) cards.push({ kind: "disabled", source })
  }
  return cards
}

function cardSource(entry: QuotaCardEntry) {
  return entry.kind === "result" ? entry.result : entry.source
}

export function cardEntryId(entry: QuotaCardEntry): string {
  return cardSource(entry).id
}

export function cardEntryName(entry: QuotaCardEntry): string {
  return cardSource(entry).name
}

export function kvToText(v: Record<string, unknown> | undefined): string {
  return Object.entries(v ?? {})
    .map(([key, value]) => `${key}=${String(value ?? "")}`)
    .join("\n")
}

export function jsonToText(v: unknown): string {
  return v == null ? "" : JSON.stringify(v)
}

export function queryToText(v: unknown): string {
  if (typeof v !== "object" || v === null) return ""
  const params = new URLSearchParams()
  for (const [key, value] of Object.entries(v)) {
    if (value != null) params.append(key, String(value))
  }
  return params.toString()
}

const KIND_BY_UNIT: Record<Unit, UnitKind> = {
  "%": "percent",
  CNY: "money",
  USD: "money",
  tokens: "amount",
  CREDITS: "amount",
  次: "amount",
  "": "unknown",
}

export function unitKindOf(unit: Unit): UnitKind {
  return KIND_BY_UNIT[unit] ?? "unknown"
}

const WINDOWS = new Map<Window, string>([
  ["5h", "5 小时"],
  ["day", "每日"],
  ["week", "每周"],
  ["month", "每月"],
  ["total", "总额"],
])

export function windowLabel(w: Window): string {
  return WINDOWS.get(w) ?? ""
}

export type ResetHint =
  | { kind: "due" }
  | { kind: "in"; unit: "minute" | "hour" | "day"; value: number }

export function resetHint(resetAt: string | undefined, now: number): ResetHint | null {
  const at = Date.parse(resetAt ?? "")
  if (Number.isNaN(at)) return null
  const delta = at - now
  if (delta <= 0) return { kind: "due" }

  const minutes = Math.ceil(delta / 60_000)
  if (minutes < 60) return { kind: "in", unit: "minute", value: minutes }
  const hours = Math.ceil(delta / 3_600_000)
  if (hours < 24) return { kind: "in", unit: "hour", value: hours }
  return { kind: "in", unit: "day", value: Math.ceil(delta / 86_400_000) }
}

export const FORMAT_TOKENS = [
  { token: "{remaining}", key: "remaining" },
  { token: "{used}", key: "used" },
  { token: "{total}", key: "total" },
  { token: "{percent}", key: "percent" },
  { token: "{unit}", key: "unit" },
  { token: "{label}", key: "label" },
  { token: "{window}", key: "window" },
] as const

function trimZero(n: number): string {
  return n.toFixed(2).replace(/0+$/, "").replace(/\.$/, "")
}

export function formatNum(v: number | null, unit: Unit, digits: number): string {
  if (v === null || !Number.isFinite(v)) return ""
  if (digits >= 0) return v.toFixed(digits)
  const kind = unitKindOf(unit)
  if (kind === "money") return v.toFixed(2)
  if (kind === "percent") return v.toFixed(1)
  if (Math.abs(v) >= 1e8) return trimZero(v / 1e8) + "亿"
  if (Math.abs(v) >= 1e4) return trimZero(v / 1e4) + "万"
  return Number.isInteger(v) ? String(v) : trimZero(v)
}

export function defaultFormat({ used, total, remaining, unit }: Pick<
  QuotaItem, "used" | "total" | "remaining" | "unit"
>): string {
  const kind = unitKindOf(unit)
  if (kind === "percent") return "{remaining}%"
  const suffix = unit === "" ? "" : " {unit}"
  if (used !== null && total !== null) return "{remaining} / {total}" + suffix
  if (remaining === null && used === null) return total === null ? "{remaining}" : "{total}" + suffix
  const amount = remaining === null ? "{used}" : "{remaining}"
  return kind === "money" ? amount + suffix : amount
}

export function renderItemText(item: QuotaItem, formatOverride?: string): string {
  const format = formatOverride || item.format || defaultFormat(item)
  return format.replace(/\{([^}]*)(\}|$)/g, (raw, token: string, close: string) => {
    if (!close) return raw
    const [name] = token.split(":", 1)
    const suffix = token.slice(name.length + 1)
    const n = Number.parseInt(suffix, 10)
    const digits = n >= 0 && String(n) === suffix ? n : -1
    switch (name) {
      case "used":
      case "total":
      case "remaining":
        return formatNum(item[name], item.unit, digits)
      case "percent":
        return item.percent === null ? "" : item.percent.toFixed(digits < 0 ? 1 : digits)
      case "unit":
      case "label":
        return item[name]
      case "window":
        return windowLabel(item.window)
      default:
        return raw
    }
  }).trim()
}

export type QuotaChartStyle = "progress" | "ring" | "bar" | "text"

export const CHART_STYLES: { value: QuotaChartStyle; labelKey: string }[] = [
  { value: "progress", labelKey: "chartStyle.progress" },
  { value: "ring", labelKey: "chartStyle.ring" },
  { value: "bar", labelKey: "chartStyle.bar" },
  { value: "text", labelKey: "chartStyle.text" },
]

export interface QuotaOverride {
  name?: string
  note?: string
  label?: string
  format?: string
  chartStyle?: QuotaChartStyle
  hidden?: boolean
}

export type QuotaOverridePatch = {
  [K in keyof QuotaOverride]?: QuotaOverride[K] | null
}

export interface QuotaViewPrefs {
  chartStyle: QuotaChartStyle
  showMeta: boolean
  overrides: Record<string, QuotaOverride>
  version: number
}

export const QUOTA_VIEW_STORAGE_KEY = "llmio-quota-view-v1"
export const QUOTA_VIEW_VERSION = 2
export const DEFAULT_QUOTA_VIEW: QuotaViewPrefs = {
  chartStyle: "progress",
  showMeta: true,
  overrides: {},
  version: QUOTA_VIEW_VERSION,
}

export function loadQuotaView(raw: string | null): QuotaViewPrefs {
  try {
    const parsed = JSON.parse(raw || "{}") as Partial<QuotaViewPrefs>
    const style = CHART_STYLES.find(({ value }) => value === parsed.chartStyle)
    return {
      chartStyle: style?.value ?? DEFAULT_QUOTA_VIEW.chartStyle,
      showMeta: parsed.showMeta !== false,
      overrides: normalizeOverrides(parsed.overrides, parsed.version !== QUOTA_VIEW_VERSION),
      version: QUOTA_VIEW_VERSION,
    }
  } catch {
    return { ...DEFAULT_QUOTA_VIEW, overrides: {} }
  }
}

function normalizeOverrides(input: unknown, promoteLegacy: boolean) {
  const out: QuotaViewPrefs["overrides"] = {}
  if (!input || typeof input !== "object") return out
  for (const [key, value] of Object.entries(input)) {
    if (!value || typeof value !== "object" || !Object.keys(value).length) continue
    const patch: QuotaOverride = value
    if (promoteLegacy && key.includes("::") && patch.chartStyle) {
      const [sourceId] = key.split("::")
      if (!out[sourceId]?.chartStyle) {
        out[sourceId] = { ...out[sourceId], chartStyle: patch.chartStyle }
      }
    }
    out[key] = { ...out[key], ...patch }
  }
  return out
}

export function saveQuotaView(prefs: QuotaViewPrefs): string {
  return JSON.stringify(prefs)
}

export function applyOverride(
  prefs: QuotaViewPrefs,
  key: string,
  patch: QuotaOverridePatch
): QuotaViewPrefs {
  const overrides = { ...prefs.overrides }
  const next = { ...overrides[key] }
  for (const [field, value] of Object.entries(patch)) {
    if (value == null || value === "" || value === false) delete next[field as keyof QuotaOverride]
    else Object.assign(next, { [field]: value })
  }
  if (Object.keys(next).length) overrides[key] = next
  else delete overrides[key]
  return { ...prefs, overrides }
}

function filterOverrides(prefs: QuotaViewPrefs, keep: (key: string) => boolean) {
  const overrides: QuotaViewPrefs["overrides"] = {}
  for (const [key, value] of Object.entries(prefs.overrides)) {
    if (keep(key)) overrides[key] = value
  }
  return { ...prefs, overrides }
}

export function pruneOverrides(prefs: QuotaViewPrefs, validIds: string[]): QuotaViewPrefs {
  const keep = new Set(validIds)
  return filterOverrides(prefs, (key) => keep.has(key.split("::")[0]))
}

export function clearSourceOverrides(prefs: QuotaViewPrefs, sourceId: string): QuotaViewPrefs {
  return filterOverrides(prefs, (key) => key !== sourceId && !key.startsWith(`${sourceId}::`))
}

export function itemOverrideKey(sourceId: string, itemId: string): string {
  return `${sourceId}::${itemId}`
}

export function styleOf(prefs: QuotaViewPrefs, sourceId: string): QuotaChartStyle {
  return prefs.overrides[sourceId]?.chartStyle || prefs.chartStyle
}

export function itemStyleOf(
  prefs: QuotaViewPrefs,
  sourceId: string,
  itemId: string
): QuotaChartStyle | undefined {
  return prefs.overrides[itemOverrideKey(sourceId, itemId)]?.chartStyle
}

export function ringLayout(prefs: QuotaViewPrefs, sourceId: string, items: QuotaItem[]) {
  const style = (item: QuotaItem) => itemStyleOf(prefs, sourceId, item.id)
  const rings = items.filter((item) => style(item) === "ring")
  if (rings.length) return { rings, rest: items.filter((item) => style(item) !== "ring") }
  const fallback = tightestItem(items.filter((item) => style(item) === undefined))
  if (!fallback) return { rings, rest: items }
  return { rings: [fallback], rest: items.filter((item) => item.id !== fallback.id) }
}

const STATES = {
  ok: { rank: 0, tone: "good", ink: "text-status-good-ink" },
  unknown: { rank: 1, tone: "muted", ink: "text-muted-foreground" },
  warning: { rank: 2, tone: "warning", ink: "text-status-warning-ink" },
  exhausted: { rank: 3, tone: "critical", ink: "text-status-critical-ink" },
} as const

function stateOf(status: QuotaStatus) {
  return Object.hasOwn(STATES, status) ? STATES[status] : STATES.unknown
}

export function statusForQuota(status: QuotaStatus): StatusKey | "muted" {
  return stateOf(status).tone
}

export function quotaStatusTone(status: QuotaStatus): string {
  return stateOf(status).ink
}

export function statusRank(status: QuotaStatus): number {
  return stateOf(status).rank
}

export function itemsOf(source: Pick<QuotaResult, "items"> | null | undefined): QuotaItem[] {
  return source?.items ?? []
}

export function tightestItem(items: QuotaItem[]): QuotaItem | null {
  const ranked = items.filter(
    (item): item is QuotaItem & { percent: number } => item.percent !== null
  )
  if (!ranked.length) return null
  return ranked.reduce((best, item) => {
    const diff = statusRank(item.status) - statusRank(best.status)
    return (diff || item.percent - best.percent) > 0 ? item : best
  })
}

export function round1(value: number): number {
  return Math.round(value * 10) / 10
}

export function worstLabel(worst: QuotaWorstItem | null): string | null {
  if (!worst) return null
  const pct = worst.percent === null ? "" : ` ${round1(worst.percent)}%`
  return `${worst.sourceName} · ${worst.label}${pct}`
}

export function sourceTypeKey(type: QuotaSourceType): string {
  return type === "builtin" || type === "http" ? `type.${type}` : "type.script"
}

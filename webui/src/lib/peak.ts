export interface PeakPeriod {
  name: string
  start: string
  end: string
  multiplier: number
  days?: number[]
  workday?: boolean
}

export interface PeakTerms {
  enabled: boolean
  /** 数组顺序即计费优先级，首个命中者胜出。 */
  periods: PeakPeriod[]
}

export interface PeakCalendar {
  timezone: string
  /** 0=周日，空表示周一至周五。 */
  weekdays?: number[]
  dateOverrides: Record<string, string>
  /** Unix 秒，0/缺省表示从未同步。 */
  holidaySyncedAt?: number
  holidaySource?: string
}

/** 服务端已按全局日历判定的 [start, end)，单位为 Unix 毫秒。 */
export interface SchedulePoint {
  start: number
  end: number
  period: string
  multiplier: number
  workday: boolean
}

export interface PreviewResult {
  timezone: string
  points: SchedulePoint[]
}

export interface PeakHolidaySyncResult {
  year: number
  count: number
  source: string
  syncedAt: number
  calendar: PeakCalendar
}

export type DateOverrideKind = "work" | "rest"
export type WorkdayFilter = "any" | DateOverrideKind
export const PREVIEW_DAY_OPTIONS = [1, 3, 7, 14, 31]
export const WEEKDAY_DISPLAY_ORDER = [1, 2, 3, 4, 5, 6, 0] as const

export function weekdayKey(day: number): string {
  return `weekday.${day}`
}

const MINUTES_PER_DAY = 24 * 60

export function parseClock(raw: string): number | null {
  const parts = /^(\d{1,2})\s*:\s*(\d{1,2})$/.exec((raw ?? "").trim())
  if (!parts) return null
  const minutes = Number(parts[2])
  const total = Number(parts[1]) * 60 + minutes
  return minutes < 60 && total <= MINUTES_PER_DAY ? total : null
}

export function formatClock(minutes: number): string {
  const pad = (n: number) => String(n).padStart(2, "0")
  return `${pad(Math.floor(minutes / 60))}:${pad(minutes % 60)}`
}

export function normalizeClock(raw: string): string | null {
  const minutes = parseClock(raw)
  return minutes === null ? null : formatClock(minutes)
}

export function compareClock(a: string, b: string): number | null {
  const left = parseClock(a)
  const right = parseClock(b)
  return left === null || right === null ? null : left - right
}

export function isOvernight(start: string, end: string): boolean {
  return (compareClock(start, end) ?? 0) > 0
}

export function windowLength(start: string, end: string): number | null {
  const delta = compareClock(end, start)
  if (delta === null) return null
  return delta > 0 ? delta : delta + MINUTES_PER_DAY
}

function parseWindow({ start, end, days, workday }: Omit<PeakPeriod, "name" | "multiplier">) {
  return { start: parseClock(start), end: parseClock(end), days, workday }
}

type ClockWindow = ReturnType<typeof parseWindow>

function contains(minutes: number, { start, end }: ClockWindow): boolean {
  if (start === null || end === null) return false
  if (start === end) return true
  return start < end ? minutes >= start && minutes < end : minutes >= start || minutes < end
}

export function clockContains(minutes: number, start: string, end: string): boolean {
  return contains(minutes, parseWindow({ start, end }))
}

function overlaps(a: ClockWindow, b: ClockWindow): boolean {
  if (a.start === null || b.start === null) return false
  return contains(b.start, a) || contains(a.start, b)
}

export function clocksOverlap(aStart: string, aEnd: string, bStart: string, bEnd: string): boolean {
  return overlaps(parseWindow({ start: aStart, end: aEnd }), parseWindow({ start: bStart, end: bEnd }))
}

function conflict(a: ClockWindow, b: ClockWindow): boolean {
  if (a.workday !== undefined && b.workday !== undefined && a.workday !== b.workday) return false
  const { days } = b
  if (a.days?.length && days?.length && !a.days.some(day => days.includes(day))) return false
  return overlaps(a, b)
}

export function periodsConflict(a: PeakPeriod, b: PeakPeriod): boolean {
  return conflict(parseWindow(a), parseWindow(b))
}

export function periodStartMinutes(p: PeakPeriod): number {
  return parseClock(p.start) ?? Number.MAX_SAFE_INTEGER
}

/** 仅对提示排序，不重排条款，也不拦截保存。 */
export function findPeriodConflicts(periods: PeakPeriod[]): Array<[number, number]> {
  const windows = periods.map(parseWindow)
  const pairs: Array<[number, number]> = []
  for (let i = 0; i < windows.length; i++) {
    for (let j = i + 1; j < windows.length; j++) {
      if (conflict(windows[i], windows[j])) pairs.push([i, j])
    }
  }
  const byStart = (i: number, j: number) => windows[i].start! - windows[j].start!
  return pairs.sort(([a, b], [c, d]) => byStart(a, c) || byStart(b, d))
}

export type PeakIssueKey =
  | "err_start_invalid"
  | "err_end_invalid"
  | "err_same_clock"
  | "err_days_range"
  | "err_weekday_range"
  | "err_timezone"
  | "err_override_date"
  | "err_override_value"
  | "err_multiplier"

export interface PeakIssue {
  key: PeakIssueKey
  index?: number
  name?: string
  value?: string
}

function invalidDay(day: number) {
  return !Number.isInteger(day) || day < 0 || day > 6
}

export function parseMultiplier(raw: string): number | null {
  const text = (raw ?? "").trim()
  if (!/^-?\d+(\.\d+)?$/.test(text)) return null
  const value = Number(text)
  return value >= 0 ? value : null
}

export function formatMultiplier(m: number): string {
  return `×${Number(m.toFixed(4))}`
}

export interface PeakPeriodForm extends Pick<PeakPeriod, "name" | "start" | "end"> {
  /** 保留空输入，不能让它在提交时被当作免费。 */
  multiplier: string
  days: number[]
  workday: WorkdayFilter
}

export interface PeakTermsForm {
  enabled: boolean
  periods: PeakPeriodForm[]
}

export function defaultTermsForm(): PeakTermsForm {
  return {
    enabled: false,
    periods: [
      { name: "峰时·上午", start: "09:00", end: "12:00", multiplier: "2", days: [], workday: "work" },
      { name: "峰时·下午", start: "14:00", end: "18:00", multiplier: "2", days: [], workday: "work" },
      { name: "谷时", start: "00:00", end: "24:00", multiplier: "1", days: [], workday: "any" },
    ],
  }
}

export function termsToForm(terms: PeakTerms): PeakTermsForm {
  return {
    enabled: terms.enabled,
    periods: (terms.periods ?? []).map(p => ({
      name: p.name ?? "",
      start: normalizeClock(p.start) ?? p.start ?? "",
      end: normalizeClock(p.end) ?? p.end ?? "",
      multiplier: String(p.multiplier ?? 1),
      days: [...(p.days ?? [])],
      workday: p.workday === undefined ? "any" : p.workday ? "work" : "rest",
    })),
  }
}

function sortedDays(days: number[]) {
  return [...days].sort((a, b) => a - b)
}

export function termsFormToPayload(form: PeakTermsForm): PeakTerms {
  return {
    enabled: form.enabled,
    periods: form.periods.map(p => {
      const period: PeakPeriod = {
        name: p.name.trim(),
        start: normalizeClock(p.start) ?? p.start.trim(),
        end: normalizeClock(p.end) ?? p.end.trim(),
        multiplier: parseMultiplier(p.multiplier) ?? 1,
      }
      if (p.days.length) period.days = sortedDays(p.days)
      if (p.workday !== "any") period.workday = p.workday === "work"
      return period
    }),
  }
}

export function validateTermsForm(form: PeakTermsForm): PeakIssue[] {
  const issues: PeakIssue[] = []
  form.periods.forEach((p, i) => {
    const row = { index: i + 1, name: p.name.trim() }
    const start = parseClock(p.start)
    const end = parseClock(p.end)
    if (start === null) issues.push({ key: "err_start_invalid", ...row, value: p.start })
    if (end === null) issues.push({ key: "err_end_invalid", ...row, value: p.end })
    if (start !== null && start === end) issues.push({ key: "err_same_clock", ...row })
    if (p.days.some(invalidDay)) issues.push({ key: "err_days_range", ...row })
    if (parseMultiplier(p.multiplier) === null) {
      issues.push({ key: "err_multiplier", ...row, value: p.multiplier })
    }
  })
  return issues
}

export interface HolidayRow {
  date: string
  kind: string
}

export interface PeakCalendarForm extends Pick<PeakCalendar, "timezone" | "holidaySyncedAt" | "holidaySource"> {
  weekdays: number[]
  holidays: HolidayRow[]
}

export function holidayRowsFromOverrides(overrides: Record<string, string>): HolidayRow[] {
  return Object.entries(overrides)
    .map(([date, kind]) => ({ date, kind }))
    .sort((a, b) => a.date.localeCompare(b.date))
}

export function overridesFromHolidayRows(rows: HolidayRow[]): Record<string, string> {
  const out: Record<string, string> = {}
  for (const row of rows) {
    const date = row.date.trim()
    if (date) out[date] = row.kind
  }
  return out
}

export function calendarToForm(cal: PeakCalendar): PeakCalendarForm {
  return {
    timezone: cal.timezone ?? "",
    weekdays: [...(cal.weekdays ?? [])],
    holidays: holidayRowsFromOverrides(cal.dateOverrides ?? {}),
    holidaySyncedAt: cal.holidaySyncedAt,
    holidaySource: cal.holidaySource,
  }
}

export function calendarFormToPayload(form: PeakCalendarForm): PeakCalendar {
  const out: PeakCalendar = {
    timezone: form.timezone.trim(),
    dateOverrides: overridesFromHolidayRows(form.holidays),
  }
  if (form.weekdays.length) out.weekdays = sortedDays(form.weekdays)
  if (form.holidaySyncedAt) out.holidaySyncedAt = form.holidaySyncedAt
  if (form.holidaySource) out.holidaySource = form.holidaySource
  return out
}

export function isValidTimezone(tz: string): boolean {
  const timeZone = (tz ?? "").trim()
  if (!timeZone) return true
  try {
    new Intl.DateTimeFormat("en-US", { timeZone })
    return true
  } catch {
    return false
  }
}

export function isCalendarDate(raw: string): boolean {
  if (!/^\d{4}-\d{2}-\d{2}$/.test(raw)) return false
  const [y, m, d] = raw.split("-").map(Number)
  const t = new Date(Date.UTC(y, m - 1, d))
  return t.getUTCFullYear() === y && t.getUTCMonth() === m - 1 && t.getUTCDate() === d
}

export function validateCalendarForm(form: PeakCalendarForm): PeakIssue[] {
  const issues: PeakIssue[] = []
  if (form.weekdays.some(invalidDay)) issues.push({ key: "err_weekday_range" })
  if (!isValidTimezone(form.timezone)) issues.push({ key: "err_timezone", value: form.timezone })
  for (const row of form.holidays) {
    const date = row.date.trim()
    if (!isCalendarDate(date)) {
      issues.push({ key: "err_override_date", value: row.date })
    } else if (row.kind !== "work" && row.kind !== "rest") {
      issues.push({ key: "err_override_value", value: `${date}=${row.kind}` })
    }
  }
  return issues
}

export function formatSchedulePoint(point: SchedulePoint, timezone: string): string {
  const base: Intl.DateTimeFormatOptions = {
    month: "2-digit",
    day: "2-digit",
    hour: "2-digit",
    minute: "2-digit",
    hourCycle: "h23",
  }
  let fmt: Intl.DateTimeFormat
  try {
    fmt = new Intl.DateTimeFormat("en-US", { ...base, timeZone: timezone })
  } catch {
    fmt = new Intl.DateTimeFormat("en-US", base)
  }
  function instant(ms: number) {
    const parts = fmt.formatToParts(new Date(ms))
    const get = (type: Intl.DateTimeFormatPartTypes) => parts.find(p => p.type === type)!.value
    return `${get("month")}-${get("day")} ${get("hour")}:${get("minute")}`
  }
  return `${instant(point.start)} → ${instant(point.end)}`
}

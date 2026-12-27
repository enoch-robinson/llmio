import type { PeakCalendar, PeakHolidaySyncResult } from "./peak"

export const defaultCalendar: PeakCalendar = {
  timezone: "Asia/Shanghai",
  weekdays: [1, 2, 3, 4, 5],
  dateOverrides: {},
}

export function holidaySync(workday = "2026-10-08"): PeakHolidaySyncResult {
  const source = "bundled:holidays/2026.json"
  const syncedAt = 1759271400
  return {
    year: 2026,
    count: 2,
    source,
    syncedAt,
    calendar: {
      ...defaultCalendar,
      dateOverrides: { "2026-10-01": "rest", [workday]: "work" },
      holidaySyncedAt: syncedAt,
      holidaySource: source,
    },
  }
}

export const syncFailure = "Failed to sync holidays: no holiday data for 2026: remote failed"
export const saveFailure = 'invalid date override key "2026-9-1": expected YYYY-MM-DD'

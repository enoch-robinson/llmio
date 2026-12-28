// @vitest-environment node

import { describe, expect, it } from "vitest"
import * as peak from "@/lib/peak"
import { defaultCalendar, holidaySync } from "@/lib/peak-test-fixtures"

const missing = undefined as unknown as string

describe("时刻与跨日窗口", () => {
  it.each([
    ["08:30", 510, "08:30"],
    ["00:00", 0, "00:00"],
    ["24:00", 1440, "24:00"],
    ["8:5", 485, "08:05"],
    [" 08:30 ", 510, "08:30"],
    [" 8 : 5 ", 485, "08:05"],
  ] as const)("%s 解析、格式化和归一", (text, minutes, normalized) => {
    expect(peak.parseClock(text)).toBe(minutes)
    expect(peak.formatClock(minutes)).toBe(normalized)
    expect(peak.normalizeClock(text)).toBe(normalized)
  })

  it.each(["24:30", "25:00", "12:60", "abc:00", "1e1:00", "08:30:00", "08", "", missing])(
    "拒绝非法时刻 %j", text => {
      expect(peak.parseClock(text)).toBeNull()
      expect(peak.normalizeClock(text)).toBeNull()
    }
  )

  it.each([
    ["08:00", "09:00", -60, false, 60],
    ["09:00", "08:00", 60, true, 1380],
    ["08:30", "12:00", -210, false, 210],
    ["22:00", "06:00", 960, true, 480],
    ["06:00", "22:00", -960, false, 960],
    ["08:00", "08:00", 0, false, 1440],
    ["00:00", "24:00", -1440, false, 1440],
    ["24:00", "00:00", 1440, true, 0],
    ["08:00", "坏", null, false, null],
    ["坏", "08:00", null, false, null],
  ] as const)("%s → %s 的顺序、跨日与时长", (start, end, diff, overnight, length) => {
    expect(peak.compareClock(start, end)).toBe(diff)
    expect(peak.isOvernight(start, end)).toBe(overnight)
    expect(peak.windowLength(start, end)).toBe(length)
  })

  it.each([
    ["08:00", "20:00", [480, 1199], [479, 1200]],
    ["22:00", "06:00", [1320, 300], [360, 800]],
    ["08:00", "08:00", [0], []],
    ["坏", "08:00", [], [800]],
    ["08:00", "坏", [], [800]],
  ] as const)("半开窗口 [%s, %s)", (start, end, inside, outside) => {
    for (const m of inside) expect(peak.clockContains(m, start, end)).toBe(true)
    for (const m of outside) expect(peak.clockContains(m, start, end)).toBe(false)
  })

  it.each([
    ["08:00", "20:00", "20:00", "22:00", false],
    ["08:00", "20:00", "19:00", "22:00", true],
    ["08:00", "20:00", "12:00", "13:00", true],
    ["22:00", "06:00", "05:00", "23:00", true],
    ["22:00", "06:00", "07:00", "21:00", false],
    ["坏", "06:00", "05:00", "23:00", false],
    ["08:00", "坏", "07:00", "09:00", true],
  ] as const)("%s–%s 与 %s–%s 重叠判断对称", (a, b, c, d, expected) => {
    expect(peak.clocksOverlap(a, b, c, d)).toBe(expected)
    expect(peak.clocksOverlap(c, d, a, b)).toBe(expected)
  })
})

function period(name: string, start: string, end: string, multiplier = 1): peak.PeakPeriod {
  return { name, start, end, multiplier }
}

describe("冲突只提示，不改变计费优先级", () => {
  const a = period("A", "08:00", "10:00")
  const b = { ...a, name: "B" }

  it.each<[Partial<peak.PeakPeriod>, Partial<peak.PeakPeriod>, boolean]>([
    [{}, { days: [1] }, true],
    [{ days: [1] }, { days: [2] }, false],
    [{ days: [1] }, { days: [1, 2] }, true],
    [{ days: [] }, { days: [2] }, true],
    [{ days: undefined }, { days: [2] }, true],
    [{ workday: true }, { workday: false }, false],
    [{ workday: true }, { workday: true }, true],
    [{ workday: undefined }, { workday: false }, true],
    [{ workday: true }, { workday: undefined }, true],
  ])("日期限制 %j 与 %j", (left, right, expected) => {
    const first = { ...a, ...left }
    const second = { ...b, ...right }
    expect(peak.periodsConflict(first, second)).toBe(expected)
    expect(peak.periodsConflict(second, first)).toBe(expected)
    expect(peak.findPeriodConflicts([first, second])).toEqual(expected ? [[0, 1]] : [])
  })

  it("依次按两个窗口的起点排序提示，保留原下标", () => {
    const periods = [
      period("晚高峰", "21:00", "23:30", 2),
      period("标准", "08:00", "10:00"),
      period("夜间", "22:00", "23:00", 0.5),
      period("早间", "08:30", "09:30", 0.8),
      period("白天", "08:00", "12:00"),
    ]
    const original = structuredClone(periods)
    expect(peak.findPeriodConflicts(periods)).toEqual([[1, 4], [1, 3], [3, 4], [0, 2]])
    expect(periods).toEqual(original)
    expect(peak.periodStartMinutes({ ...a, name: "坏", start: "坏" })).toBe(Number.MAX_SAFE_INTEGER)
    expect(peak.periodStartMinutes({ ...a, name: "好" })).toBe(480)
  })

  it("相接的三段不冲突", () => {
    expect(peak.findPeriodConflicts([
      period("A", "00:00", "08:00"),
      period("B", "08:00", "16:00"),
      period("C", "16:00", "00:00"),
    ])).toEqual([])
  })
})

const night: peak.PeakPeriodForm = {
  name: "夜间",
  start: "00:30",
  end: "08:30",
  multiplier: "0.25",
  days: [],
  workday: "any",
}

function draft(...rows: Partial<peak.PeakPeriodForm>[]): peak.PeakTermsForm {
  return { enabled: true, periods: rows.map(row => ({ ...night, ...row })) }
}

describe("条款校验", () => {
  const validate = (...rows: Partial<peak.PeakPeriodForm>[]) => peak.validateTermsForm(draft(...rows))

  it("正常、空列表、零乘数和重叠都合法", () => {
    expect(validate(
      { name: "标准时段", start: "08:30", end: "00:30", multiplier: "1" },
      { name: "夜间优惠" },
    )).toEqual([])
    expect(validate()).toEqual([])
    expect(validate({ multiplier: "0" })).toEqual([])
    expect(validate(
      { name: "特例", start: "08:00", end: "10:00", multiplier: "0.5" },
      { name: "一般", start: "08:00", end: "10:00", multiplier: "1" },
    )).toEqual([])
  })

  it.each([
    ["start", "25:00", "err_start_invalid"],
    ["end", "8点半", "err_end_invalid"],
  ])("非法 %s 点名时段和原值", (field, value, key) => {
    const name = "夜间优惠"
    expect(validate({ name, [field]: value })).toEqual([{ key, index: 1, name, value }])
  })

  it("起止相同即使停用也要拒绝", () => {
    const same = { start: "08:00", end: "08:00" }
    expect(validate({ ...same, name: "全天" })).toEqual([{ key: "err_same_clock", index: 1, name: "全天" }])
    expect(peak.validateTermsForm({ ...draft(same), enabled: false })).toEqual([
      { key: "err_same_clock", index: 1, name: "夜间" },
    ])
  })

  it.each([[7, "夜间"], [1.5, "半格"], [-1, "越界"]] as const)("星期 %s 越界", (day, name) => {
    expect(validate({ name, days: [day] })).toEqual([{ key: "err_days_range", index: 1, name }])
  })

  it.each(["", "半价", "-1"])("拒绝乘数 %j", value => {
    expect(validate({ multiplier: value })).toEqual([{ key: "err_multiplier", index: 1, name: "夜间", value }])
  })

  it("一次列出所有问题，序号从 1 开始", () => {
    expect(validate(
      { name: "甲", start: "坏", end: "09:00" },
      { name: "乙", start: "10:00", end: "10:00" },
    )).toEqual([
      { key: "err_start_invalid", index: 1, name: "甲", value: "坏" },
      { key: "err_same_clock", index: 2, name: "乙" },
    ])
  })
})

describe("条款与草稿", () => {
  it("模板独立且默认关闭，工作日峰时优先于谷时兜底", () => {
    const form = peak.defaultTermsForm()
    expect(form.enabled).toBe(false)
    expect(peak.validateTermsForm(form)).toEqual([])
    expect(peak.termsFormToPayload(form).periods).toStrictEqual([
      { ...period("峰时·上午", "09:00", "12:00", 2), workday: true },
      { ...period("峰时·下午", "14:00", "18:00", 2), workday: true },
      period("谷时", "00:00", "24:00"),
    ])
    expect(peak.defaultTermsForm()).not.toBe(form)
  })

  it("回填深拷贝，保留休息日条件与星期", () => {
    const terms = {
      enabled: true,
      periods: [
        period("标准时段", "08:30", "00:30"),
        { ...period("夜间优惠", "00:30", "08:30", 0.25), days: [1, 2], workday: false },
      ],
    }
    const form = peak.termsToForm(terms)
    expect(form).toStrictEqual(draft(
      { name: "标准时段", start: "08:30", end: "00:30", multiplier: "1" },
      { name: "夜间优惠", days: [1, 2], workday: "rest" },
    ))
    form.periods[1].days.push(6)
    form.periods[0].name = "改了"
    expect(terms.periods[1].days).toEqual([1, 2])
    expect(terms.periods[0].name).toBe("标准时段")
  })

  it("回填归一时刻，缺字段用默认值，非法时刻保留原文", () => {
    const terms = { enabled: true, periods: [period("夜间", "8:30", "0:00", 0.25)] }
    expect(peak.termsToForm(terms)).toStrictEqual(draft({ start: "08:30", end: "00:00" }))
    expect(peak.termsToForm({ enabled: false } as peak.PeakTerms)).toStrictEqual({ enabled: false, periods: [] })
    const broken = {
      enabled: false,
      periods: [
        { end: "12:00", workday: true },
        { ...period("坏的", " 25:00 ", "26:00", 2), days: [3], workday: false },
        { name: "缺尾", start: "08:00", multiplier: 1, days: [] },
      ],
    } as unknown as peak.PeakTerms
    expect(peak.termsToForm(broken).periods).toStrictEqual([
      { name: "", start: "", end: "12:00", multiplier: "1", days: [], workday: "work" },
      { name: "坏的", start: " 25:00 ", end: "26:00", multiplier: "2", days: [3], workday: "rest" },
      { name: "缺尾", start: "08:00", end: "", multiplier: "1", days: [], workday: "any" },
    ])
  })

  it("提交保留空列表和 24:00，省略空星期和不限条件", () => {
    const allDay = draft({ name: " 全天 ", start: "0:00", end: "24:00", multiplier: "1" })
    expect(peak.termsFormToPayload(allDay).periods).toStrictEqual([period("全天", "00:00", "24:00")])
    expect(peak.termsFormToPayload(draft())).toStrictEqual({ enabled: true, periods: [] })
    expect(peak.termsFormToPayload(draft({ workday: "any" })).periods[0].workday).toBeUndefined()
    expect(peak.termsFormToPayload(draft({ workday: "rest" })).periods[0].workday).toBe(false)
  })

  it("跨日照发、星期升序，坏时刻只去空白，坏乘数回落基础价", () => {
    const form = draft(
      { start: "22:00", end: "06:00", days: [5, 0], workday: "work" },
      { name: "坏的", start: " 25:00 ", end: "坏", multiplier: "免", workday: "rest" },
    )
    expect(peak.termsFormToPayload(form).periods).toStrictEqual([
      { ...period("夜间", "22:00", "06:00", 0.25), days: [0, 5], workday: true },
      { ...period("坏的", "25:00", "坏"), workday: false },
    ])
    expect(form.periods[0].days).toEqual([5, 0])
  })
})

const rest = { date: "2026-10-01", kind: "rest" }
const work = { date: "2026-10-10", kind: "work" }
const overrides = { "2026-10-01": "rest", "2026-10-10": "work" }
const calendar = { timezone: "Asia/Shanghai", weekdays: [1, 2, 3, 4, 5], holidays: [rest] }

describe("日历校验", () => {
  function validate(changes: Partial<peak.PeakCalendarForm>) {
    return peak.validateCalendarForm({ ...calendar, ...changes })
  }

  it("默认、跟随服务器、UTC 和同步覆盖都合法", () => {
    expect(validate({})).toEqual([])
    expect(validate({ timezone: "" })).toEqual([])
    expect(validate({ timezone: "UTC" })).toEqual([])
    expect(validate({ holidays: [rest, work] })).toEqual([])
  })

  it("工作日越界或非整数", () => {
    for (const weekdays of [[0, 7], [1.5]]) {
      expect(validate({ weekdays })).toEqual([{ key: "err_weekday_range" }])
    }
  })

  it.each([["2026/10/01", "rest"], ["2026-02-30", "rest"], ["坏", "坏"]])(
    "日期 %s 不合法时不重复报类型错误", (date, kind) => {
      expect(validate({ holidays: [{ date, kind }] })).toEqual([{ key: "err_override_date", value: date }])
    }
  )

  it("分别定位时区、覆盖类型，按字段与行顺序列出全部问题", () => {
    const timezone = "Not/AZone"
    const invalid = { ...rest, kind: "holiday" }
    const zoneError = { key: "err_timezone", value: timezone }
    const kindError = { key: "err_override_value", value: "2026-10-01=holiday" }
    expect(validate({ timezone })).toEqual([zoneError])
    expect(validate({ holidays: [invalid] })).toEqual([kindError])
    expect(validate({ timezone, weekdays: [9], holidays: [invalid, { date: "坏", kind: "rest" }] })).toEqual([
      { key: "err_weekday_range" },
      zoneError,
      kindError,
      { key: "err_override_date", value: "坏" },
    ])
  })
})

describe("日历与草稿", () => {
  it("独立回填日期行、工作日和同步元数据", () => {
    const metadata = { holidaySyncedAt: 1759271400, holidaySource: "remote:https://example.com/2026.json" }
    const config = { ...defaultCalendar, dateOverrides: { "2026-10-01": "rest" }, ...metadata }
    const form = peak.calendarToForm(config)
    expect(form).toStrictEqual({ ...calendar, ...metadata })
    form.weekdays.push(6)
    expect(config.weekdays).toEqual([1, 2, 3, 4, 5])
  })

  it.each(["UTC", ""])("旧配置缺字段：时区 %j", timezone => {
    const config = timezone ? { timezone } : {}
    expect(peak.calendarToForm(config as peak.PeakCalendar)).toStrictEqual({
      timezone,
      weekdays: [],
      holidays: [],
      holidaySyncedAt: undefined,
      holidaySource: undefined,
    })
  })

  it("整份提交保留同步元数据与空覆盖，省略空星期", () => {
    const { calendar: synced } = holidaySync()
    const form = { ...peak.calendarToForm(synced), timezone: " Asia/Shanghai ", weekdays: [], holidays: [] }
    expect(peak.calendarFormToPayload(form)).toStrictEqual({
      timezone: "Asia/Shanghai",
      dateOverrides: {},
      holidaySyncedAt: 1759271400,
      holidaySource: "bundled:holidays/2026.json",
    })
  })

  it("星期升序，没同步过不提交元数据", () => {
    const form = { timezone: "UTC", weekdays: [3, 1], holidays: [rest, work] }
    expect(peak.calendarFormToPayload(form)).toStrictEqual({ timezone: "UTC", weekdays: [1, 3], dateOverrides: overrides })
  })

  it("按日期排序，忽略空日期，重复日期以后者为准", () => {
    const dates = { "2026-10-08": "work", "2026-01-01": "rest", "2026-05-01": "rest" }
    expect(peak.holidayRowsFromOverrides(dates)).toEqual([
      { date: "2026-01-01", kind: "rest" },
      { date: "2026-05-01", kind: "rest" },
      { date: "2026-10-08", kind: "work" },
    ])
    expect(peak.overridesFromHolidayRows([
      { date: "", kind: "rest" },
      rest,
      { date: " 2026-10-01 ", kind: "work" },
    ])).toEqual({ "2026-10-01": "work" })
    expect(peak.overridesFromHolidayRows(peak.holidayRowsFromOverrides(overrides))).toEqual(overrides)
  })
})

describe("预览呈现", () => {
  it("按服务端时区渲染，午夜显示 00:00", () => {
    const point = {
      start: Date.UTC(2026, 9, 1, 0, 30),
      end: Date.UTC(2026, 9, 1, 1),
      period: "标准时段",
      multiplier: 1,
      workday: true,
    }
    expect(peak.formatSchedulePoint(point, "Asia/Shanghai")).toBe("10-01 08:30 → 10-01 09:00")
    expect(peak.formatSchedulePoint(point, "UTC")).toBe("10-01 00:30 → 10-01 01:00")
    const midnight = {
      start: Date.UTC(2026, 9, 1, 16),
      end: Date.UTC(2026, 9, 1, 16, 30),
      period: "夜间优惠",
      multiplier: 0.25,
      workday: true,
    }
    expect(peak.formatSchedulePoint(midnight, "Asia/Shanghai")).toBe("10-02 00:00 → 10-02 00:30")
  })

  it("时区写错时退回本地时区", () => {
    const point = { start: 0, end: 60000, period: "", multiplier: 1, workday: false }
    expect(peak.formatSchedulePoint(point, "Not/AZone")).toMatch(/^\d{2}-\d{2} \d{2}:\d{2} → \d{2}-\d{2} \d{2}:\d{2}$/)
  })

  it("乘数展示去掉浮点噪声", () => {
    expect(peak.formatMultiplier(1)).toBe("×1")
    expect(peak.formatMultiplier(0.25)).toBe("×0.25")
    expect(peak.formatMultiplier(0.30000000000000004)).toBe("×0.3")
  })

  it("辅助常量与后端边界一致", () => {
    expect(peak.PREVIEW_DAY_OPTIONS.every(d => d >= 1 && d <= 31)).toBe(true)
    expect(peak.WEEKDAY_DISPLAY_ORDER).toEqual([1, 2, 3, 4, 5, 6, 0])
    expect(peak.weekdayKey(0)).toBe("weekday.0")
    expect(peak.isCalendarDate("2026-10-01")).toBe(true)
    expect(peak.isCalendarDate("2026-10-1")).toBe(false)
    expect(peak.isValidTimezone(" ")).toBe(true)
    expect(peak.parseMultiplier(missing)).toBeNull()
    expect(peak.isValidTimezone(missing)).toBe(true)
  })
})

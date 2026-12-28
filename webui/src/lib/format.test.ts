// @vitest-environment node

import { expect, it } from "vitest"
import {
  bucketLabelFormatter,
  compactNumber,
  currencySymbol,
  formatBytes,
  formatClock,
  formatClockSeconds,
  formatCost,
  formatDateTime,
  formatDurationMs,
  formatDurationNs,
  formatFull,
  formatNumber,
  formatPercent,
  formatSeconds,
  formatTps,
  inferBucketMs,
} from "./format"

function checkNumbers(format: (n: number) => string, examples: [number, string][]) {
  it.each(examples)(`${format.name}(%s) → %s`, (input, expected) => {
    expect(format(input)).toBe(expected)
  })
}

checkNumbers(compactNumber, [
  [0, "0"],
  [999, "999"],
  [9999, "9,999"],
  [10_000, "10K"],
  [12_900, "12.9K"],
  [20_000, "20K"],
  [1_000_000, "1M"],
  [12_900_000, "12.9M"],
  [1_500_000_000, "1.5B"],
  [-12_900, "-12.9K"],
  [-999, "-999"],
  [NaN, "0"],
  [Infinity, "0"],
])

checkNumbers(formatNumber, [
  [1234, "1,234"],
  [1234.6, "1,235"],
  [0, "0"],
  [NaN, "0"],
])

checkNumbers(formatDurationMs, [
  [0.5, "500µs"],
  [1, "1ms"],
  [250, "250ms"],
  [999.4, "999.4ms"],
  [1000, "1s"],
  [1500, "1.5s"],
  [-1500, "-1.5s"],
  [1_000_000_000, "1000000s"],
  [0, "0ms"],
  [NaN, "0ms"],
])

checkNumbers(formatDurationNs, [
  [500, "500ns"],
  [1000, "1µs"],
  [250_000, "250µs"],
  [1_000_000, "1ms"],
  [1_500_000, "1.5ms"],
  [1_000_000_000, "1s"],
  [2_500_000_000, "2.5s"],
  [0, "0ms"],
  [NaN, "0ms"],
])

checkNumbers(formatSeconds, [
  [0.5, "0.5s"],
  [45, "45s"],
  [60, "1m0s"],
  [80, "1m20s"],
  [125, "2m5s"],
  [0, "0s"],
  [NaN, "0s"],
])

checkNumbers(formatBytes, [
  [0, "0 B"],
  [512, "512 B"],
  [1023, "1023 B"],
  [1024, "1 KB"],
  [1536, "1.5 KB"],
  [2048, "2 KB"],
  [1024 ** 2, "1 MB"],
  [1024 ** 2 * 2.5, "2.5 MB"],
  [1024 ** 3, "1 GB"],
  [NaN, "0 B"],
])

checkNumbers(formatTps, [
  [40, "40.0"],
  [40.26, "40.3"],
  [0.04, "0.0"],
  [0, "0.0"],
  [NaN, "0.0"],
  [Infinity, "0.0"],
])

checkNumbers(formatPercent, [
  [50, "50.0%"],
  [99.56, "99.6%"],
  [99.55, "99.5%"], // IEEE 754 下实际值略小于 99.55
  [0, "0.0%"],
  [NaN, "0%"],
])

it("指定百分比小数位", () => {
  expect(formatPercent(33.3333, 2)).toBe("33.33%")
  expect(formatPercent(33.3333, 0)).toBe("33%")
})

it.each([
  [3.7, "CNY", "¥", "¥3.7000"],
  [0.123456, "USD", "$", "$0.1235"],
  [1.5, "EUR", "", "1.5000 EUR"],
  [1.5, "", "", "1.5000"],
  [0.00001, "CNY", "¥", "¥0.0000"],
  [0.0012, "CNY", "¥", "¥0.0012"],
  [NaN, "CNY", "¥", "—"],
] as const)("成本 %s %s", (value, currency, symbol, formatted) => {
  expect(currencySymbol(currency)).toBe(symbol)
  expect(formatCost(value, currency)).toBe(formatted)
})

const hour = 3_600_000
const at = (day: number, h = 0, minute = 0) => new Date(2026, 8, day, h, minute).getTime()
const series = (...times: number[]) => times.map((ts) => ({ ts }))

it("本地时钟与日期补零", () => {
  const ts = at(29, 9, 5)
  expect(formatClock(ts)).toBe("09:05")
  expect(formatDateTime(ts)).toBe("09-29 09:05")
  expect(formatClockSeconds(ts)).toBe("09:05:00")
  expect(formatClockSeconds(ts + 3000)).toBe("09:05:03")
  expect(formatFull(ts + 3000)).toBe("2026-09-29 09:05:03")
})

it("根据相邻时间推断桶宽，空序列与单点默认按小时显示", () => {
  const ts = at(29, 9, 5)
  expect(inferBucketMs(series(ts, ts + hour / 2))).toBe(hour / 2)
  for (const points of [[], series(ts)]) {
    expect(inferBucketMs(points)).toBe(hour)
    expect(bucketLabelFormatter(points)(ts)).toBe("09:05")
  }
})

it("日内显示时刻，跨日和跨年补日期，日级以上只显示日期", () => {
  const ts = at(29, 14, 30)
  expect(bucketLabelFormatter(series(at(29, 8), at(29, 9)))(ts)).toBe("14:30")
  const hours = Array.from({ length: 73 }, (_, i) => ({ ts: at(29, i) }))
  const label = bucketLabelFormatter(hours)
  expect(label(ts)).toBe("09-29 14:30")
  expect(label(at(31, 2))).toBe("10-01 02:00")
  expect(label(hours[0].ts)).not.toBe(label(hours[48].ts))
  const midnight = series(at(29, 23, 30), at(30), at(30, 0, 30))
  expect(bucketLabelFormatter(midnight)(at(30, 0, 30))).toBe("09-30 00:30")
  const jan = new Date(2027, 0, 1, 1).getTime()
  expect(bucketLabelFormatter(series(jan - 2 * hour, jan))(jan)).toBe("01-01 01:00")
  expect(bucketLabelFormatter(series(at(29), at(30)))(ts)).toBe("9/29")
  expect(bucketLabelFormatter([], 7 * 24 * hour)(new Date(2026, 11, 1).getTime())).toBe("12/1")
})

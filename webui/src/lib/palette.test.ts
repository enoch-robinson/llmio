// @vitest-environment node

import { expect, it } from "vitest"
import { SERIES_COUNT, STATUS, seriesVar } from "./palette"

it.each([
  [0, 1],
  [1, 2],
  [2.7, 3],
  [SERIES_COUNT - 1, 8],
  [8, 8],
  [99, 8],
  [-1, 1],
  [NaN, 1],
  [Infinity, 1],
  [-Infinity, 1],
])("系列索引 %s 使用色槽 %s", (index, slot) => {
  expect(seriesVar(index)).toBe(`var(--series-${slot})`)
})

it.each(["good", "warning", "serious", "critical"] as const)("%s 使用配对的状态色", (key) => {
  expect(STATUS[key]).toEqual({ fill: `var(--status-${key})`, ink: `var(--status-${key}-ink)` })
})

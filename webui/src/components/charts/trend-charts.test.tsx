import { cloneElement, type ReactElement } from "react"
import { fireEvent, render } from "@testing-library/react"
import { expect, it, vi } from "vitest"

import { CostTrendChart, RequestTrendChart, TokenTrendChart } from "./trend-charts"

vi.mock("react-i18next", () => ({ useTranslation: () => ({ t: (key: string) => key }) }))
vi.mock("recharts", async (importOriginal) => {
  const actual = await importOriginal<typeof import("recharts")>()
  return {
    ...actual,
    ResponsiveContainer: ({ children }: { children: ReactElement<{ width: number; height: number }> }) =>
      cloneElement(children, { width: 360, height: 220 }),
  }
})

const point = {
  ts: new Date(2026, 8, 30, 14, 5).getTime(),
  total: 12, success: 9, error: 3, running: 0,
  tokens: 120, prompt: 100, cached: 40, completion: 20,
  cost: 0.00256, avgTps: 0, avgFirstChunkMs: 0,
}

function hoverFirstBucket(chart: ReactElement) {
  const { container } = render(chart)
  const plot = container.querySelector(".recharts-wrapper")!
  fireEvent.mouseEnter(plot, { clientX: 60, clientY: 80 })
  const tooltip = plot.querySelector(".recharts-tooltip-wrapper")
  expect(tooltip).toHaveTextContent("14:05")
  return { tooltip, legend: plot.querySelector(".recharts-legend-wrapper") }
}

it("keeps request legend order and zero-valued buckets in the tooltip", () => {
  const { tooltip, legend } = hoverFirstBucket(<RequestTrendChart data={[point]} />)
  expect(legend).toHaveTextContent("trend.successtrend.errortrend.running")
  expect(tooltip).toHaveTextContent("trend.success9trend.error3trend.running0")
})

it("splits cached input out of the prompt exactly once", () => {
  const { tooltip, legend } = hoverFirstBucket(<TokenTrendChart data={[point]} />)
  expect(legend).toHaveTextContent("trend.inputtrend.cachedtrend.output")
  expect(tooltip).toHaveTextContent("trend.input60trend.cached40trend.output20")
})

it.each([["USD", "$0.0200"], ["CNY", "¥0.0000"], ["JPY", "4.0000 JPY"]])(
  "plots only %s in a mixed bucket, never the legacy sum",
  (currency, amount) => {
    const data = [{ ...point, cost: 4.02, costByCurrency: { USD: 0.02, JPY: 4 } }]
    const { tooltip } = hoverFirstBucket(<CostTrendChart data={data} currency={currency} byCurrency />)
    expect(tooltip).toHaveTextContent(`14:05cost${amount}`)
    expect(data[0].cost).toBe(4.02)
  }
)

it("keeps the raw cost series name, currency and four decimal places without a legend", () => {
  const { tooltip, legend } = hoverFirstBucket(<CostTrendChart data={[point]} currency="USD" />)
  expect(legend).toBeNull()
  expect(tooltip).toHaveTextContent("14:05cost$0.0026")
})

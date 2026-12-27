import { render, screen, within } from "@testing-library/react"
import { userEvent } from "@testing-library/user-event"
import { MemoryRouter } from "react-router-dom"
import { beforeEach, describe, expect, it, vi } from "vitest"

import {
  BreakdownView,
  LatencyView,
  ModelsView,
} from "@/routes/analytics-views"
import { DEFAULT_MODEL_SORT, EMPTY_FILTER } from "@/lib/analytics"
import type { GroupStat, StatsResult } from "@/lib/api"
import { group, statsFixture as fixture } from "./analytics-test-fixtures"

function renderView(view: React.ReactElement) {
  return render(view, { wrapper: MemoryRouter })
}

function renderModels(stats: StatsResult, sort = DEFAULT_MODEL_SORT, onSort = vi.fn()) {
  return renderView(
    <ModelsView
      stats={stats}
      sort={sort}
      onSort={onSort}
      dimension="model"
      onDimension={vi.fn()}
    />
  )
}

function tableRows(): HTMLElement[] {
  const table = screen.getByRole("table")
  return within(table).getAllByRole("row").slice(1)
}

function cells(row: HTMLElement): string[] {
  return within(row)
    .getAllByRole("cell")
    .map((c) => c.textContent ?? "")
}

function rowOf(rows: HTMLElement[], name: string): HTMLElement {
  const row = rows.find((r) => r.textContent?.includes(name))
  if (!row) throw new Error(`row not found: ${name}`)
  return row
}

function checkPerformanceCells() {
  const rows = tableRows()

  function checkRow(name: string, expected: string[]) {
    const values = cells(rowOf(rows, name))
    expect(values.slice(2, 7)).toEqual(expected)
    return values
  }

  const failed = checkRow("仅失败", ["0.0%", "—", "—", "—", "—"])
  const running = checkRow("仅在途", ["—", "—", "—", "—", "—"])
  const ok = checkRow("正常", ["100.0%", "50.0", "60.0", "1.2s", "3s"])
  return { failed, running, ok }
}

beforeEach(async () => {
  const i18n = (await import("@/i18n")).default
  await i18n.changeLanguage("zh-CN")
})

function noSuccess(name: string, over: Partial<GroupStat>): GroupStat {
  return group(name, {
    total: 2,
    success: 0,
    error: 0,
    successRate: 0,
    avgTps: 0,
    maxTps: 0,
    avgFirstChunkMs: 0,
    p95FirstChunkMs: 0,
    retries: 0,
    ...over,
  })
}

function success(over: Partial<GroupStat> = {}): GroupStat {
  return group("正常", {
    total: 1,
    success: 1,
    error: 0,
    successRate: 100,
    avgTps: 50,
    maxTps: 60,
    retries: 0,
    cost: 0.5,
    ...over,
  })
}

describe("下钻视图 · 缺失读数", () => {
  it("无分母成功率与无成功样本的首包/TPS/代理耗时显示 —", () => {
    const emptyUsage = {
      completion: 0,
      totalTokens: 0,
      cached: 0,
      cacheHitRate: 0,
      avgProxyMs: 0,
      cost: 0,
    }
    const stats = fixture({
      byModel: [
        noSuccess("仅失败", { ...emptyUsage, error: 2, prompt: 100 }),
        noSuccess("仅在途", { ...emptyUsage, running: 2, prompt: 0 }),
        success({ prompt: 100, cached: 25 }),
      ],
    })
    renderView(
      <BreakdownView
        stats={stats}
        dimension="model"
        onDimension={vi.fn()}
        filter={EMPTY_FILTER}
        onToggleValue={vi.fn()}
      />
    )

    const { failed, running, ok } = checkPerformanceCells()
    expect(failed.slice(7)).toEqual(["0.0%", "0", "0", "—"])
    expect(running.slice(7)).toEqual(["—", "0", "0", "—"])
    expect(ok.slice(7)).toEqual(["25.0%", "1,500", "0", "1.5s"])
  })
})

describe("模型性能视图 · 缺失读数与混币", () => {
  function mixedStats(byModel: GroupStat[]) {
    return fixture({
      kpi: { currency: "CNY", mixedCurrency: true },
      byModel,
    })
  }

  it("混币时成本列显示 —，无分母成功率与无成功样本首包等显示 —", () => {
    const stats = mixedStats([
      noSuccess("仅失败", { error: 2, cost: 0.5 }),
      noSuccess("仅在途", { total: 1, running: 1, cost: 0.3 }),
      success(),
    ])
    renderModels(stats)

    const { failed, running, ok } = checkPerformanceCells()
    for (const values of [failed, running, ok]) {
      expect(values.slice(7)).toEqual(["0", "—", "1,500"])
    }

    expect(screen.queryByText("$0.5000")).not.toBeInTheDocument()
    expect(screen.queryByText("¥0.5000")).not.toBeInTheDocument()
  })

  it("单币种时成本列仍按币种格式化", () => {
    renderModels(fixture())
    const row = cells(rowOf(tableRows(), "gpt-test"))
    expect(row[8]).toBe("$0.1200")
  })

  it("混币时禁用成本排序，停在成本排序时回落默认排序", async () => {
    const stats = mixedStats([
      group("低成本大流量", { total: 10, cost: 0.01 }),
      group("高成本小流量", { total: 1, cost: 99 }),
    ])
    const onSort = vi.fn()
    const user = userEvent.setup()
    renderModels(stats, { key: "cost", dir: "desc" }, onSort)

    // 默认排序是请求数降序：低成本大流量的 total=10 应排在 total=1 之前，
    // 而不是沿用成本排序把高成本行排到最前
    const rows = tableRows()
    expect(rows[0].textContent).toContain("低成本大流量")
    expect(rows[1].textContent).toContain("高成本小流量")

    expect(screen.getByRole("columnheader", { name: "请求" })).toHaveAttribute(
      "aria-sort",
      "descending"
    )
    const costHead = screen.getByRole("columnheader", { name: "成本" })
    expect(costHead).toHaveAttribute("aria-sort", "none")
    const costButton = within(costHead).getByRole("button")
    expect(costButton).toBeDisabled()
    await user.click(costButton)
    expect(onSort).not.toHaveBeenCalled()
  })
})

describe("延迟视图", () => {
  it("首包分布按秒、榜单按毫秒换算，并保留成功请求的别名与详情路径", () => {
    const row = {
      id: 7,
      createdAt: 1_759_981_800_000,
      model: "gpt-test",
      requestName: "alias",
      provider: "prov-a",
      keyName: "admin",
      tps: 88,
      firstChunkMs: 1250,
      completionTokens: 500,
      promptTokens: 1000,
      retry: 0,
    }
    const stats = fixture({ topTps: [row], slowest: [{ ...row, id: 8 }] })
    stats.latency.firstChunk.histogram = { edges: [0, 0.5, 1], counts: [1, 2, 6], total: 9 }
    renderView(<LatencyView stats={stats} />)
    expect(screen.getByText("4s")).toBeInTheDocument()
    const [top, slow] = screen.getAllByRole("link")
    expect(top).toHaveAttribute("href", "/logs/7/chat-io")
    expect(top).toHaveTextContent("gpt-test（alias） · prov-a")
    expect(top).toHaveTextContent("88.0")
    expect(slow).toHaveAttribute("href", "/logs/8/chat-io")
    expect(slow).toHaveTextContent("1.3s")
  })

  it("首包分位、TPS 与代理耗时都显示 —", () => {
    const empty = { p50: 0, p90: 0, p95: 0, p99: 0, avg: 0, max: 0 }
    const stats = fixture({
      kpi: { success: 0, failed: 2, finished: 2, successRate: 0 },
      latency: { firstChunk: empty, tps: empty, proxyMs: empty },
    })
    renderView(<LatencyView stats={stats} />)

    expect(screen.getAllByText("—").length).toBeGreaterThanOrEqual(12)
    expect(screen.queryByText("0s")).not.toBeInTheDocument()
  })
})

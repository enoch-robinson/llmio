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

function group(name: string, over: Partial<GroupStat> = {}): GroupStat {
  return {
    name,
    total: 10,
    success: 9,
    error: 1,
    running: 0,
    successRate: 90,
    prompt: 1000,
    completion: 500,
    totalTokens: 1500,
    cached: 250,
    cacheHitRate: 25,
    avgTps: 40,
    maxTps: 88,
    avgFirstChunkMs: 1200,
    p95FirstChunkMs: 3000,
    avgProxyMs: 1500,
    retries: 2,
    cost: 0.12,
    ...over,
  }
}

function fixture(over: Partial<StatsResult> = {}): StatsResult {
  return {
    generatedAt: 1_760_000_000_000,
    bucketMs: 30 * 60 * 1000,
    truncated: false,
    range: { from: 1_759_900_000, to: 1_760_000_000 },
    kpi: {
      total: 10,
      success: 9,
      failed: 1,
      running: 0,
      finished: 10,
      successRate: 90,
      promptTokens: 1000,
      completionTokens: 500,
      totalTokens: 1500,
      cachedTokens: 250,
      cacheHitRate: 25,
      cost: 0.12,
      currency: "USD",
      totalRetries: 2,
      avgRetries: 0.2,
    },
    trend: [],
    byModel: [group("gpt-test")],
    byProvider: [],
    byModelProvider: [],
    byProviderModel: [],
    byKey: [],
    byName: [],
    byUa: [],
    errors: [],
    errorTrend: [],
    latency: {
      firstChunk: { p50: 1, p90: 2, p95: 3, p99: 4, avg: 1.5, max: 5 },
      tps: { p50: 40, p90: 60, p95: 70, p99: 88, avg: 42, max: 88 },
      proxyMs: { p50: 1400, p90: 1800, p95: 2000, p99: 2400, avg: 1500, max: 2500 },
    },
    topTps: [],
    slowest: [],
    recentErrors: [],
    ...over,
  }
}

function renderBreakdown(stats: StatsResult) {
  return render(
    <MemoryRouter>
      <BreakdownView
        stats={stats}
        dimension="model"
        onDimension={() => {}}
        filter={EMPTY_FILTER}
        onToggleValue={() => {}}
      />
    </MemoryRouter>
  )
}

function renderModels(stats: StatsResult) {
  return render(
    <MemoryRouter>
      <ModelsView
        stats={stats}
        sort={DEFAULT_MODEL_SORT}
        onSort={() => {}}
        dimension="model"
        onDimension={() => {}}
      />
    </MemoryRouter>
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

beforeEach(async () => {
  const i18n = (await import("@/i18n")).default
  await i18n.changeLanguage("zh-CN")
})

describe("下钻视图 · 缺失读数", () => {
  it("无分母成功率与无成功样本的首包/TPS/代理耗时显示 —", () => {
    const stats = fixture({
      byModel: [
        group("仅失败", {
          total: 2,
          success: 0,
          error: 2,
          running: 0,
          successRate: 0,
          prompt: 100,
          completion: 0,
          totalTokens: 0,
          cached: 0,
          cacheHitRate: 0,
          avgTps: 0,
          maxTps: 0,
          avgFirstChunkMs: 0,
          p95FirstChunkMs: 0,
          avgProxyMs: 0,
          retries: 0,
          cost: 0,
        }),
        group("仅在途", {
          total: 2,
          success: 0,
          error: 0,
          running: 2,
          successRate: 0,
          prompt: 0,
          completion: 0,
          totalTokens: 0,
          cached: 0,
          cacheHitRate: 0,
          avgTps: 0,
          maxTps: 0,
          avgFirstChunkMs: 0,
          p95FirstChunkMs: 0,
          avgProxyMs: 0,
          retries: 0,
          cost: 0,
        }),
        group("正常", {
          total: 1,
          success: 1,
          error: 0,
          successRate: 100,
          prompt: 100,
          cached: 25,
          cacheHitRate: 25,
          avgTps: 50,
          maxTps: 60,
          avgFirstChunkMs: 1200,
          p95FirstChunkMs: 3000,
          avgProxyMs: 1500,
          retries: 0,
          cost: 0.5,
        }),
      ],
    })
    renderBreakdown(stats)

    const rows = tableRows()

    const failed = cells(rowOf(rows, "仅失败"))
    expect(failed[2]).toBe("0.0%")
    expect(failed[3]).toBe("—")
    expect(failed[4]).toBe("—")
    expect(failed[5]).toBe("—")
    expect(failed[6]).toBe("—")
    expect(failed[7]).toBe("0.0%")
    expect(failed[10]).toBe("—")

    const running = cells(rowOf(rows, "仅在途"))
    expect(running[2]).toBe("—")
    expect(running[3]).toBe("—")
    expect(running[4]).toBe("—")
    expect(running[5]).toBe("—")
    expect(running[6]).toBe("—")
    expect(running[7]).toBe("—")
    expect(running[10]).toBe("—")

    const ok = cells(rowOf(rows, "正常"))
    expect(ok[2]).toBe("100.0%")
    expect(ok[3]).toBe("50.0")
    expect(ok[4]).toBe("60.0")
    expect(ok[5]).toBe("1.2s")
    expect(ok[6]).toBe("3s")
    expect(ok[7]).toBe("25.0%")
    expect(ok[10]).toBe("1.5s")
  })
})

describe("模型性能视图 · 缺失读数与混币", () => {
  it("混币时成本列显示 —，无分母成功率与无成功样本首包等显示 —", () => {
    const base = fixture()
    const stats = fixture({
      kpi: { ...base.kpi, currency: "CNY", mixedCurrency: true },
      byModel: [
        group("仅失败", {
          total: 2,
          success: 0,
          error: 2,
          running: 0,
          successRate: 0,
          avgTps: 0,
          maxTps: 0,
          avgFirstChunkMs: 0,
          p95FirstChunkMs: 0,
          retries: 0,
          cost: 0.5,
        }),
        group("仅在途", {
          total: 1,
          success: 0,
          error: 0,
          running: 1,
          successRate: 0,
          avgTps: 0,
          maxTps: 0,
          avgFirstChunkMs: 0,
          p95FirstChunkMs: 0,
          retries: 0,
          cost: 0.3,
        }),
        group("正常", {
          total: 1,
          success: 1,
          error: 0,
          successRate: 100,
          avgTps: 50,
          maxTps: 60,
          avgFirstChunkMs: 1200,
          p95FirstChunkMs: 3000,
          retries: 0,
          cost: 0.5,
        }),
      ],
    })
    renderModels(stats)

    const rows = tableRows()

    const failed = cells(rowOf(rows, "仅失败"))
    expect(failed[2]).toBe("0.0%")
    expect(failed[3]).toBe("—")
    expect(failed[4]).toBe("—")
    expect(failed[5]).toBe("—")
    expect(failed[6]).toBe("—")
    expect(failed[8]).toBe("—")

    const running = cells(rowOf(rows, "仅在途"))
    expect(running[2]).toBe("—")
    expect(running[3]).toBe("—")
    expect(running[5]).toBe("—")
    expect(running[8]).toBe("—")

    const ok = cells(rowOf(rows, "正常"))
    expect(ok[2]).toBe("100.0%")
    expect(ok[3]).toBe("50.0")
    expect(ok[8]).toBe("—")

    expect(screen.queryByText("$0.5000")).not.toBeInTheDocument()
    expect(screen.queryByText("¥0.5000")).not.toBeInTheDocument()
  })

  it("单币种时成本列仍按币种格式化", () => {
    renderModels(fixture())
    const row = cells(rowOf(tableRows(), "gpt-test"))
    expect(row[8]).toBe("$0.1200")
  })

  it("混币时禁用成本排序，停在成本排序时回落默认排序", async () => {
    const base = fixture()
    const stats = fixture({
      kpi: { ...base.kpi, currency: "CNY", mixedCurrency: true },
      byModel: [
        group("低成本大流量", { total: 10, cost: 0.01 }),
        group("高成本小流量", { total: 1, cost: 99 }),
      ],
    })
    const onSort = vi.fn()
    const user = userEvent.setup()
    render(
      <MemoryRouter>
        <ModelsView
          stats={stats}
          sort={{ key: "cost", dir: "desc" }}
          onSort={onSort}
          dimension="model"
          onDimension={() => {}}
        />
      </MemoryRouter>
    )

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

describe("延迟视图 · 无成功样本", () => {
  it("首包分位、TPS 与代理耗时都显示 —", () => {
    const base = fixture()
    const stats = fixture({
      kpi: { ...base.kpi, success: 0, failed: 2, finished: 2, successRate: 0 },
      latency: {
        firstChunk: { p50: 0, p90: 0, p95: 0, p99: 0, avg: 0, max: 0 },
        tps: { p50: 0, p90: 0, p95: 0, p99: 0, avg: 0, max: 0 },
        proxyMs: { p50: 0, p90: 0, p95: 0, p99: 0, avg: 0, max: 0 },
      },
    })
    render(
      <MemoryRouter>
        <LatencyView stats={stats} />
      </MemoryRouter>
    )

    expect(screen.getAllByText("—").length).toBeGreaterThanOrEqual(12)
    expect(screen.queryByText("0s")).not.toBeInTheDocument()
  })
})

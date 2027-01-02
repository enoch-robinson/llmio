import { act, render, screen, waitFor } from "@testing-library/react"
import { userEvent } from "@testing-library/user-event"
import { MemoryRouter, useLocation } from "react-router-dom"
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest"

import HomePage from "@/routes/home"
import * as api from "@/lib/api"
import type { ErrorGroup, StatsLogRow, StatsResult } from "@/lib/api"
import { advanceTime, deferred, deferNextInAct } from "@/test/async"
import { group, statsFixture, type StatsOverrides } from "./analytics-test-fixtures"
import { log } from "./logs-test-fixtures"
import { UI_PREFS_STORAGE_KEY } from "@/lib/prefs"
import { getQuickstartModels } from "@/lib/quickstart"

vi.mock("@/lib/api", () => ({
  getStats: vi.fn(),
  getLogById: vi.fn(),
  getLogs: vi.fn(),
  getModelsWithCounts: vi.fn(),
  getAuthKeysList: vi.fn(),
}))

vi.mock("@/lib/quickstart", () => ({ getQuickstartModels: vi.fn() }))

const mocked = vi.mocked(api)

function stats({ kpi, ...over }: StatsOverrides = {}): StatsResult {
  return statsFixture({
    kpi: { currency: "CNY", ...kpi },
    trend: [
      { ...group("deepseek-chat"), ts: 1_699_000_000_000, tokens: 1500, cost: 0.05 },
    ],
    latency: {
      firstChunk: latency([900, 1200, 3000]),
      tps: latency([40]),
      proxyMs: latency([1500]),
    },
    ...over,
  })
}

function latency(list: number[]) {
  const last = list[list.length - 1] ?? 0
  return { p50: list[0] ?? 0, p90: last, p95: last, p99: last, avg: last, max: last, list }
}

/** 错误类别。样本是后端的 Truncate 截断后的片段，正文比它长。 */
function errorGroup(over: Partial<ErrorGroup> = {}): ErrorGroup {
  return {
    type: "上游 5xx",
    code: "5xx",
    count: 3,
    providers: [{ name: "openai", count: 3 }],
    models: [{ name: "claude-sonnet-4", count: 3 }],
    samples: [{ id: 21, createdAt: 1_700_000_000_000, error: "upstream unavailable" }],
    ...over,
  }
}

/** 排行榜一行。`requestName` 与 `model` 是同一个东西的两个名字，可分别给。 */
function leaderRow(over: Partial<StatsLogRow> = {}): StatsLogRow {
  return {
    id: 7,
    createdAt: 1_700_000_000_000,
    model: "claude-sonnet-4",
    requestName: "claude-code",
    provider: "openai",
    keyName: "dev-key",
    tps: 88.5,
    firstChunkMs: 3200,
    completionTokens: 512,
    promptTokens: 128,
    error: "upstream unavailable: connection reset by peer",
    retry: 0,
    ...over,
  }
}

const failedLog = log({
  ID: 21,
  CreatedAt: "2026-10-15T10:00:00+08:00",
  Name: "claude-code",
  TraceID: "trace-err",
  ProviderModel: "claude-sonnet-4",
  ProviderName: "openai",
  Status: "error",
  UserAgent: "claude-cli/2.1",
  Error: "upstream unavailable: connection reset by peer",
  Retry: 2,
  FirstChunkTime: 0,
  ChunkTime: 2_000_000_000,
  Tps: 0,
  ChatIO: false,
  Size: 0,
  prompt_tokens: 0,
  completion_tokens: 0,
  total_tokens: 0,
  prompt_tokens_details: { cached_tokens: 0 },
})

const EMPTY = "该时间范围内没有请求"
const GUIDE = "发送第一个请求"
const noHistory = { total: 0, inflight_total: 0, data: [], page: 1, page_size: 1, pages: 0 }

function emptyStats(liveInFlight = 0) {
  return stats({
    liveInFlight,
    kpi: { total: 0, success: 0, failed: 0, finished: 0 },
    trend: [],
  })
}

function modelsWithCounts(...counts: number[]) {
  return counts.map((association_count, index) => ({
    ID: index + 1, Name: `model-${index}`, Remark: "", MaxRetry: 0, TimeOut: 0, Strategy: "", association_count,
  }))
}

function renderPage({ reactStrictMode = false } = {}) {
  return render(
    <MemoryRouter>
      <HomePage />
    </MemoryRouter>,
    { reactStrictMode }
  )
}

function LocationProbe() {
  const location = useLocation()
  return (
    <output
      data-testid="location-probe"
      data-path={location.pathname}
      data-state={JSON.stringify(location.state ?? null)}
    />
  )
}

const rangeButton = (name: string) => screen.getByRole("radio", { name })
let user: ReturnType<typeof userEvent.setup>

beforeEach(async () => {
  vi.resetAllMocks()
  user = userEvent.setup()
  localStorage.removeItem(UI_PREFS_STORAGE_KEY)
  mocked.getStats.mockResolvedValue(stats())
  mocked.getLogs.mockResolvedValue(noHistory)
  mocked.getModelsWithCounts.mockResolvedValue([])
  mocked.getAuthKeysList.mockResolvedValue([])
  const i18n = (await import("@/i18n")).default
  await i18n.changeLanguage("zh-CN")
})

describe("总览页 · 加载", () => {
  it("切换范围保留空状态和更新时间，慢请求标明仍在显示的范围", async () => {
    const empty = emptyStats()
    mocked.getLogs.mockResolvedValue({ ...noHistory, total: 1 })
    mocked.getStats.mockResolvedValueOnce(empty)
    renderPage()
    const message = await screen.findByText(EMPTY)
    const time = screen.getByText(/^更新于 /)
    const finish = deferNextInAct(mocked.getStats).resolve
    await user.click(rangeButton("近 7 天"))
    expect(screen.getByText(EMPTY)).toBe(message)
    expect(screen.getByText(/^更新于 /)).toBe(time)
    expect(screen.queryByText("正在加载系统概览")).not.toBeInTheDocument()
    const icon = screen.getByRole("button", { name: "刷新概览" }).querySelector("svg")
    expect(icon).not.toHaveClass("animate-spin")
    await waitFor(() => expect(icon).toHaveClass("animate-spin"))
    expect(screen.getByText("显示：近 24 小时")).toBeVisible()
    await finish(empty)
    expect(screen.getByText(EMPTY)).toBe(message)
    expect(screen.queryByText("显示：近 24 小时")).not.toBeInTheDocument()
    expect(icon).not.toHaveClass("animate-spin")
    expect(mocked.getLogs).toHaveBeenCalledExactlyOnceWith(1, 1)
    expect(mocked.getModelsWithCounts).not.toHaveBeenCalled()
  })

  it("连续切换保留已显示的统计，迟到的旧统计不能覆盖最新结果", async () => {
    renderPage()
    const requests = await screen.findByText("请求数")
    const finish = deferNextInAct(mocked.getStats).resolve
    mocked.getStats.mockResolvedValue(stats({ liveInFlight: 4 }))
    await user.click(rangeButton("今天"))
    expect(screen.getByText("请求数")).toBe(requests)
    expect(screen.getByText("显示：近 24 小时")).toBeVisible()
    await user.click(rangeButton("近 7 天"))
    expect(screen.queryByText("显示：近 24 小时")).not.toBeInTheDocument()

    await finish(stats({ liveInFlight: 99, kpi: { total: 999 } }))
    expect(screen.getByText("请求数").nextElementSibling).toHaveTextContent("10")
    expect(screen.getByText("在途请求").nextElementSibling).toHaveTextContent("4")
    expect(screen.getByRole("button", { name: "刷新概览" })).toBeEnabled()
  })

  it("请求未落地时说正在加载，不说这里没有请求", () => {
    mocked.getStats.mockReturnValue(new Promise(() => {}))
    renderPage()

    expect(screen.getByRole("status")).toHaveTextContent("正在加载系统概览")
    expect(screen.queryByText(EMPTY)).not.toBeInTheDocument()
  })
})

describe("总览页 · 空", () => {
  it("没有落库记录时也显示实时在途数，不把在途算进历史", async () => {
    mocked.getStats.mockResolvedValue(emptyStats(17))
    renderPage()

    expect(await screen.findByText("在途请求")).toBeInTheDocument()
    expect(screen.getByText("17")).toBeInTheDocument()
    expect(screen.queryByText(EMPTY)).not.toBeInTheDocument()
    expect(screen.queryByText("请求数")).not.toBeInTheDocument()
    expect(mocked.getLogs).not.toHaveBeenCalled()
  })

  it("已有统计时切到空窗口再切回，不探测历史或配置", async () => {
    renderPage()
    await screen.findByText("请求数")
    mocked.getStats.mockResolvedValue(emptyStats())
    await user.click(rangeButton("今天"))
    expect(await screen.findByText(EMPTY)).toBeVisible()
    await user.click(rangeButton("近 24 小时"))
    expect(screen.getByText("换一个时间范围，或确认网关是否已有流量")).toBeVisible()
    expect(mocked.getLogs).not.toHaveBeenCalled()
    expect(mocked.getModelsWithCounts).not.toHaveBeenCalled()
    expect(mocked.getAuthKeysList).not.toHaveBeenCalled()
  })

  it.each(["查询失败", "有在途请求"])("全局历史%s时保留范围空态", async (reason) => {
    mocked.getStats.mockResolvedValue(emptyStats())
    if (reason === "查询失败") mocked.getLogs.mockRejectedValue(new Error("offline"))
    else mocked.getLogs.mockResolvedValue({ ...noHistory, inflight_total: 1 })
    renderPage()
    expect(await screen.findByText(EMPTY)).toBeVisible()
    expect(screen.queryByText(GUIDE)).not.toBeInTheDocument()
    expect(mocked.getModelsWithCounts).not.toHaveBeenCalled()
  })
})

describe("总览页 · 首次使用", () => {
  beforeEach(() => {
    mocked.getStats.mockResolvedValue(emptyStats())
  })

  it("无模型时提示先确认提供商，五个步骤均可直接跳转，刷新不重复探测", async () => {
    renderPage({ reactStrictMode: true })
    const first = await screen.findByRole("link", { current: "step", name: /提供商管理.*下一步/ })
    expect(screen.getAllByRole("link").map((link) => link.getAttribute("href"))).toEqual([
      "/providers", "/models", "/auth-keys", "/quickstart", "/logs",
    ])
    first.focus()
    await user.tab()
    expect(screen.getByRole("link", { name: /模型管理/ })).toHaveFocus()
    mocked.getStats.mockClear()
    await user.click(screen.getByRole("button", { name: "刷新概览" }))
    expect(mocked.getStats).toHaveBeenCalledTimes(1)
    expect(mocked.getLogs).toHaveBeenCalledExactlyOnceWith(1, 1)
    expect(mocked.getModelsWithCounts).toHaveBeenCalledTimes(1)
    expect(mocked.getAuthKeysList).not.toHaveBeenCalled()
  })

  it.each([
    { counts: [0, 0], keys: [], next: /添加上游关联/ },
    { counts: [0, 2], keys: [], next: /密钥管理/ },
    {
      counts: [1, 0],
      keys: [{ id: 7, name: "private-name" }, { id: 8, name: "private-name-2" }],
      next: /快速开发.*可见模型.*授权.*关联/,
    },
  ])("关联数 $counts 时只建议下一步，不推断请求结果", async ({ counts, keys, next }) => {
    mocked.getModelsWithCounts.mockResolvedValue(modelsWithCounts(...counts))
    mocked.getAuthKeysList.mockResolvedValue(keys)
    renderPage()
    expect(await screen.findByRole("link", { current: "step" })).toHaveAccessibleName(next)
    expect(mocked.getModelsWithCounts).toHaveBeenCalledTimes(1)
    if (counts.some((count) => count > 0)) {
      expect(mocked.getAuthKeysList).toHaveBeenCalledExactlyOnceWith({ usable: true })
    } else {
      expect(mocked.getAuthKeysList).not.toHaveBeenCalled()
    }
    expect(getQuickstartModels).not.toHaveBeenCalled()
    expect(screen.queryByText(/private-name|运行示例|已完成|^调用成功$|^调用失败$/)).not.toBeInTheDocument()
  })

  it.each(["getModelsWithCounts", "getAuthKeysList"] as const)("%s 失败时保留静态指引，不虚报进度", async (method) => {
    mocked.getModelsWithCounts.mockResolvedValue(modelsWithCounts(1))
    mocked[method].mockRejectedValue(new Error("offline"))
    renderPage()
    expect(await screen.findByRole("heading", { name: GUIDE })).toBeVisible()
    expect(mocked[method]).toHaveBeenCalledTimes(1)
    expect(screen.getByRole("link", { name: /快速开发/ })).toHaveAttribute("href", "/quickstart")
    expect(screen.queryByRole("link", { current: "step" })).not.toBeInTheDocument()
  })

  it("切换范围后迟到的历史结果不触发配置查询", async () => {
    const history = deferred<api.LogsResponse>()
    mocked.getLogs.mockReturnValue(history.promise)
    renderPage()
    await screen.findByText(EMPTY)
    await user.click(rangeButton("近 7 天"))
    await act(async () => history.resolve(noHistory))
    expect(screen.getByText(EMPTY)).toBeVisible()
    expect(mocked.getModelsWithCounts).not.toHaveBeenCalled()
  })
})

describe("总览页 · 错误", () => {
  it("取数失败给出原文与重试，而不是说这里没有请求", async () => {
    mocked.getStats.mockRejectedValue(new Error("聚合服务不可用"))
    renderPage()

    expect(await screen.findByText("读取统计失败")).toBeInTheDocument()
    expect(screen.getByText("聚合服务不可用")).toBeInTheDocument()
    expect(screen.queryByText(EMPTY)).not.toBeInTheDocument()
    expect(mocked.getLogs).not.toHaveBeenCalled()
  })

  it("重试后按取到的数据重新渲染", async () => {
    mocked.getStats.mockRejectedValueOnce(new Error("聚合服务不可用"))
    renderPage()

    await screen.findByText("读取统计失败")
    mocked.getStats.mockClear()
    await user.click(screen.getByRole("button", { name: "重试" }))

    await waitFor(() => expect(mocked.getStats).toHaveBeenCalledTimes(1))
    expect(await screen.findByText("请求数")).toBeInTheDocument()
    expect(screen.queryByText("读取统计失败")).not.toBeInTheDocument()
  })

  it("已有数据时刷新失败不清屏，但说清下面是上一次的结果", async () => {
    renderPage()

    expect(await screen.findByText("请求数")).toBeInTheDocument()

    mocked.getStats.mockRejectedValue(new Error("聚合服务不可用"))
    await user.click(rangeButton("近 7 天"))

    expect(await screen.findByText("这次没取到，下面是上一次的结果")).toBeInTheDocument()
    expect(screen.getByText("聚合服务不可用")).toBeInTheDocument()

    expect(screen.getByText("请求数")).toBeInTheDocument()
  })
})

describe("总览页 · 有数据", () => {
  it("给出主视觉在途数、KPI 与两张趋势图", async () => {
    renderPage()

    expect(await screen.findByText("请求数")).toBeInTheDocument()
    expect(screen.getByText("在途请求")).toBeInTheDocument()
    expect(screen.getByText("成功率")).toBeInTheDocument()
    expect(screen.getByText("请求趋势")).toBeInTheDocument()
    for (const label of ["P50", "P90", "P95", "P99"]) {
      expect(screen.getByText(label)).toBeInTheDocument()
    }
    expect(screen.queryByText(EMPTY)).not.toBeInTheDocument()
  })

  it("截断时明确告知数字可能不完整", async () => {
    mocked.getStats.mockResolvedValue(stats({ truncated: true }))
    renderPage()

    expect(await screen.findByText(/统计可能不完整/)).toBeInTheDocument()
  })

  it("混币时直接展示各币种的成本和趋势，不展示兼容字段中的合计", async () => {
    const costByCurrency = { USD: 0.02, CNY: 0.1 }
    mocked.getStats.mockResolvedValue(stats({
      kpi: { mixedCurrency: true, costByCurrency },
      trend: stats().trend.map((p) => ({ ...p, costByCurrency })),
    }))
    renderPage()

    expect(await screen.findByText("成本趋势")).toBeInTheDocument()
    expect(screen.getByText("¥0.1000")).toBeInTheDocument()
    expect(screen.getByText("$0.0200")).toBeInTheDocument()
    expect(screen.queryByText(/¥0\.1200|不可合计/)).not.toBeInTheDocument()
    expect(screen.getByRole("radio", { name: "CNY" })).toBeChecked()
  })

  it("刷新保留选中币种，切换时间后只在当前币种不可用时回退", async () => {
    const mixed = (costByCurrency: Record<string, number>) => stats({
      kpi: { mixedCurrency: true, costByCurrency },
      trend: stats().trend.map((p) => ({ ...p, costByCurrency })),
    })
    mocked.getStats.mockResolvedValueOnce(mixed({ CNY: 1, USD: 2 }))
      .mockResolvedValueOnce(mixed({ USD: 3, CNY: 1 }))
      .mockResolvedValueOnce(mixed({ JPY: 4, EUR: 1 }))
    renderPage()
    await user.click(await screen.findByRole("radio", { name: "USD" }))
    await user.click(screen.getByRole("button", { name: "刷新概览" }))
    expect(await screen.findByText("$3.0000")).toBeVisible()
    expect(screen.getByRole("radio", { name: "USD" })).toBeChecked()
    await user.click(rangeButton("近 7 天"))
    expect(await screen.findByRole("radio", { name: "EUR" })).toBeChecked()
  })

  it("四种币种可展开完整金额并从下拉菜单切换趋势", async () => {
    const costByCurrency = { CNY: 1, EUR: 2, JPY: 0, USD: 3 }
    mocked.getStats.mockResolvedValue(stats({
      kpi: { mixedCurrency: true, costByCurrency },
      trend: stats().trend.map((p) => ({ ...p, costByCurrency })),
    }))
    renderPage()
    await user.click(await screen.findByRole("button", { name: "另有 2 种币种" }))
    expect(screen.getByText("0.0000 JPY")).toBeVisible()
    expect(screen.getByText("$3.0000")).toBeVisible()
    const picker = screen.getByRole("combobox", { name: "成本趋势币种" })
    await user.click(picker)
    await user.click(await screen.findByRole("option", { name: "USD" }))
    expect(picker).toHaveTextContent("USD")
    expect(screen.getByText(/按请求时的价格快照累计 · \$3\.0000/)).toBeVisible()
  })

  it("缺少币种的费用不混入已知币种，仍可查看已知币种趋势", async () => {
    const costByCurrency = { CNY: 0.05 }
    mocked.getStats.mockResolvedValue(stats({
      kpi: { mixedCurrency: true, costByCurrency, unassignedCostCount: 1 },
      trend: stats().trend.map((p) => ({ ...p, costByCurrency })),
    }))
    renderPage()
    expect(await screen.findByText("成本趋势")).toBeVisible()
    expect(screen.getByText("¥0.0500")).toBeVisible()
    expect(screen.getByText(/1 条请求缺少币种/)).toBeVisible()
    expect(screen.queryByText("¥0.1200")).not.toBeInTheDocument()
    expect(screen.queryByRole("radiogroup", { name: "成本趋势币种" })).not.toBeInTheDocument()
  })

  it("旧服务未提供分币种数据时不显示混币合计", async () => {
    mocked.getStats.mockResolvedValue(stats({ kpi: { mixedCurrency: true } }))
    renderPage()

    expect(await screen.findByText("请求数")).toBeInTheDocument()
    expect(screen.queryByText("成本趋势")).not.toBeInTheDocument()
    expect(screen.queryByText("成本")).not.toBeInTheDocument()
    expect(screen.queryByText("¥0.1200")).not.toBeInTheDocument()
    expect(screen.getByText(/未提供分币种成本/)).toBeInTheDocument()
  })

  it.each([
    { scenario: "全部在途，没有分母", running: 3, failed: 0, rate: "—" },
    { scenario: "全部失败", running: 0, failed: 2, rate: "0.0%" },
  ])("$scenario 时成功率为 $rate，无成功样本的首包和 TPS 显示 —", async ({ running, failed, rate }) => {
    const tokens = running ? {
      promptTokens: 0,
      completionTokens: 0,
      totalTokens: 0,
      cachedTokens: 0,
      cacheHitRate: 0,
    } : {}
    mocked.getStats.mockResolvedValue(stats({
      kpi: {
        ...tokens,
        total: running + failed,
        success: 0,
        failed,
        running,
        finished: failed,
        successRate: 0,
      },
      latency: { firstChunk: latency([]), tps: latency([]), proxyMs: latency([]) },
    }))
    renderPage()

    expect(await screen.findByText("请求数")).toBeInTheDocument()
    expect(screen.getByText("成功率").nextElementSibling).toHaveTextContent(rate)
    if (running) expect(screen.getByText("缓存命中率").nextElementSibling).toHaveTextContent("—")
    for (const label of ["首包 P50", "平均 TPS", "P50"]) {
      expect(screen.getByText(label).nextElementSibling).toHaveTextContent("—")
    }
  })
})

function storedPrefs() {
  return JSON.parse(localStorage.getItem(UI_PREFS_STORAGE_KEY) ?? "{}")
}

async function startPolling(homeRange?: string) {
  localStorage.setItem(UI_PREFS_STORAGE_KEY, JSON.stringify({ homeRange, refresh: { home: 10 } }))
  vi.useFakeTimers()
  vi.setSystemTime(new Date(2026, 9, 16, 9, 5, 3))
  renderPage()
  await act(async () => {})
}

async function poll() {
  await advanceTime(10_000)
  await act(async () => {})
}

afterEach(() => { vi.useRealTimers() })

describe("总览页 · 刷新反馈", () => {
  it("首次加载和自动刷新都显示精确到秒的更新时间", async () => {
    await startPolling()
    expect(screen.getByText("更新于 09:05:03")).toBeInTheDocument()
    await poll()
    expect(mocked.getStats).toHaveBeenCalledTimes(2)
    expect(screen.getByText("更新于 09:05:13")).toBeInTheDocument()
  })

  it("取数在飞时刷新图标转起来，落地后停下", async () => {
    const finish = deferNextInAct(mocked.getStats).resolve
    renderPage()

    const button = screen.getByRole("button", { name: "刷新概览" })
    await waitFor(() => expect(button).toBeDisabled())
    expect(button.querySelector("svg")).toHaveClass("animate-spin")
    expect(screen.queryByText(/^更新于 /)).not.toBeInTheDocument()
    const clockSlot = button.nextElementSibling
    expect(clockSlot).toHaveClass("h-9", "tabular-nums")

    await finish(stats())

    expect(button).toBeEnabled()
    expect(button.querySelector("svg")).not.toHaveClass("animate-spin")
    expect(clockSlot).toContainElement(screen.getByText(/^更新于 /))
  })
})

describe("总览页 · 自动刷新与偏好", () => {
  it("存档里的时间范围与刷新档位被沿用，静默刷新不闪骨架", async () => {
    await startPolling("last_30d")
    expect(rangeButton("近 30 天")).toHaveAttribute("aria-checked", "true")
    expect(screen.getByText("请求数")).toBeInTheDocument()
    expect(mocked.getStats).toHaveBeenCalledTimes(1)

    await poll()
    expect(mocked.getStats).toHaveBeenCalledTimes(2)
    expect(screen.getByText("请求数")).toBeInTheDocument()
    expect(screen.queryByText("正在加载系统概览")).not.toBeInTheDocument()

    mocked.getStats.mockRejectedValue(new Error("聚合服务不可用"))
    await poll()
    expect(mocked.getStats).toHaveBeenCalledTimes(3)
    expect(screen.queryByText("读取统计失败")).not.toBeInTheDocument()
    expect(screen.getByText("请求数")).toBeInTheDocument()
  })

  it("改了时间范围会落 localStorage，重新挂载后仍在", async () => {
    const first = renderPage()
    expect(await screen.findByText("请求数")).toBeInTheDocument()

    await user.click(rangeButton("近 7 天"))
    expect(storedPrefs().homeRange).toBe("last_7d")

    // 重新挂载 = 用户刷新了页面
    first.unmount()
    renderPage()
    expect(rangeButton("近 7 天")).toHaveAttribute("aria-checked", "true")
  })

  it("改了刷新档位会落 localStorage", async () => {
    renderPage()
    expect(await screen.findByText("请求数")).toBeInTheDocument()

    await user.click(screen.getByRole("combobox", { name: "自动刷新" }))
    await user.click(screen.getByRole("option", { name: "每 30 秒" }))

    expect(storedPrefs().refresh.home).toBe(30)
  })
})

describe("总览页 · 详情抽屉", () => {
  const samples = { errors: [errorGroup()] }
  const sampleName = /upstream unavailable/
  const recent = { recentErrors: [leaderRow({ id: 21 })] }

  async function openRow(data: Partial<StatsResult>, title: string, name: RegExp) {
    mocked.getStats.mockResolvedValue(stats(data))
    renderPage()
    await screen.findByText(title)
    await user.click(screen.getByRole("button", { name }))
  }

  it.each([
    { title: "最近失败", data: recent, name: /claude-code/ },
    { title: "错误分析", data: samples, name: sampleName },
  ])("$title 按 ID 打开详情并显示错误原文，不链接到无内容的 chat-io", async ({ data, title, name }) => {
    mocked.getLogById.mockResolvedValue(failedLog)
    await openRow(data, title, name)

    expect(mocked.getLogById).toHaveBeenCalledWith(21)
    expect(await screen.findByText("日志详情: 21")).toBeInTheDocument()
    expect(screen.getByText("upstream unavailable: connection reset by peer")).toBeInTheDocument()
    expect(screen.getByRole("button", { name: "在日志页查看" })).toBeInTheDocument()
    expect(screen.queryByText("查看请求内容")).not.toBeInTheDocument()
    expect(document.querySelector('a[href^="/logs/"]')).toBeNull()
  })

  it.each([
    { title: "TPS 榜首", data: { topTps: [leaderRow()] } },
    { title: "最慢首包", data: { slowest: [leaderRow()] } },
  ])("$title 点开同一条日志的抽屉", async ({ title, data }) => {
    mocked.getLogById.mockResolvedValue(failedLog)
    await openRow(data, title, /claude-code/)
    expect(mocked.getLogById).toHaveBeenCalledWith(7)
  })

  it.each([
    { row: leaderRow(), name: /claude-code/, label: "claude-code（claude-sonnet-4） · openai" },
    { row: leaderRow({ requestName: undefined, model: "gpt-4o" }), name: /gpt-4o/, label: "gpt-4o · openai" },
  ])("优先显示别名，避免重复：$label", async ({ row, name, label }) => {
    mocked.getStats.mockResolvedValue(stats({ topTps: [row] }))
    renderPage()
    await screen.findByText("TPS 榜首")
    expect(screen.getByRole("button", { name })).toHaveTextContent(label)
  })

  it("样本对应的日志已被清理时，说明不存在，而不是留一块空详情", async () => {
    mocked.getLogById.mockResolvedValue(null)
    await openRow(samples, "错误分析", sampleName)
    expect(await screen.findByText("这条记录不存在，或已被清理。")).toBeInTheDocument()
    expect(screen.queryByText("错误信息")).not.toBeInTheDocument()
  })

  it("取这条日志失败时给原文与哪一步失败了", async () => {
    mocked.getLogById.mockRejectedValue(new Error("数据库不可用"))
    await openRow(samples, "错误分析", sampleName)
    expect(await screen.findByText("读取这条记录失败。")).toBeInTheDocument()
    expect(screen.getByText("数据库不可用")).toBeInTheDocument()
  })

  it("没有样本的类别不给点开入口", async () => {
    mocked.getStats.mockResolvedValue(stats({ errors: [errorGroup({ samples: [] })] }))
    renderPage()

    await screen.findByText("上游 5xx")
    expect(screen.queryByRole("button", { name: /upstream/ })).not.toBeInTheDocument()
    expect(mocked.getLogById).not.toHaveBeenCalled()
  })

  it("查看全部错误带已加载精确毫秒窗口、空筛选与错误视图进入分析", async () => {
    const range = { from: 1_760_001_234_567, to: 1_760_004_765_432 }
    mocked.getStats.mockResolvedValue(stats({ range, errors: [errorGroup()] }))
    render(
      <MemoryRouter initialEntries={["/"]}>
        <HomePage />
        <LocationProbe />
      </MemoryRouter>
    )

    const link = await screen.findByRole("link", { name: "查看全部错误" })
    expect(link).toHaveAttribute("href", "/analytics")
    await user.click(link)

    const probe = screen.getByTestId("location-probe")
    expect(probe).toHaveAttribute("data-path", "/analytics")
    expect(JSON.parse(probe.getAttribute("data-state") ?? "null")).toEqual({
      analysis: {
        range,
        filter: { provider: [], model: [], key: [], name: [], ua: [], status: [] },
        view: "errors",
        granularity: "auto",
      },
    })
  })
})

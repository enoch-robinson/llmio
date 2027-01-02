import { act, fireEvent, render, screen, waitFor, within } from "@testing-library/react"
import { userEvent } from "@testing-library/user-event"
import { MemoryRouter, Route, Routes, useLocation, useNavigate } from "react-router-dom"
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest"

import AnalyticsPage from "@/routes/analytics"
import { getChatgptStatus, type ChatgptStatus } from "@/routes/providers/chatgpt-api"
import {
  getAuthKeysList,
  getStats,
  getStatsGranularities,
  type StatsQuery,
  type StatsResult,
  type TrendPoint,
} from "@/lib/api"
import { advanceTime, deferNext } from "@/test/async"
import { group, jointGroup, statsFixture, type StatsOverrides } from "./analytics-test-fixtures"
import {
  ANALYTICS_CACHE_TTL_MS,
  canRenderSnapshot,
  TtlLruCache,
} from "@/lib/analytics-snapshot"
import { toLocalInputSeconds, type AnalysisRouteState } from "@/lib/analysis-navigation"

vi.mock("@/lib/api", () => ({
  getStats: vi.fn(),
  getStatsGranularities: vi.fn(),
  getAuthKeysList: vi.fn(),
}))

vi.mock("@/routes/providers/chatgpt-api", () => ({
  getChatgptStatus: vi.fn(),
}))

// 交接组件由自己的测试覆盖；这里只需要断言页面在什么条件下把它挂上来、
// 传进去的 stats/filter/view 是否是当前快照。
vi.mock("@/components/agent-snapshot", () => ({
  AgentSnapshot: ({
    stats,
    filter,
    view,
  }: {
    stats: { kpi: { total: number } }
    filter: unknown
    view: string
  }) => (
    <div
      data-testid="agent-snapshot"
      data-total={stats.kpi.total}
      data-filter={JSON.stringify(filter)}
      data-view={view}
    />
  ),
}))
vi.mock("@/components/snapshot-history", () => ({
  SnapshotHistory: ({ data }: { data: { keyData: { total: number } } }) => (
    <div data-testid="snapshot-history" data-total={data.keyData.total} />
  ),
}))

const mocked = {
  getStats: vi.mocked(getStats),
  getStatsGranularities: vi.mocked(getStatsGranularities),
  getAuthKeysList: vi.mocked(getAuthKeysList),
  getChatgptStatus: vi.mocked(getChatgptStatus),
}

function point(ts: number, total: number, error: number, cost: number): TrendPoint {
  return {
    ts, total, error, cost,
    success: total - error,
    running: 0,
    tokens: total * 150,
    prompt: total * 100,
    completion: total * 50,
    cached: total * 25,
    avgTps: total ? 40 : 0,
    avgFirstChunkMs: total ? 1200 : 0,
  }
}

function fixture(over: StatsOverrides = {}): StatsResult {
  const start = 1_759_980_000_000
  const end = 1_759_981_800_000
  return statsFixture({
    trend: [point(start, 6, 0, 0.08), point(end, 4, 1, 0.04)],
    byProvider: [group("prov-a"), group("prov-b")],
    byKey: [group("admin"), group("dev-key")],
    byName: [group("dev")],
    byUa: [group("curl/8.0")],
    errors: [
      {
        type: "限流",
        code: "rate_limit",
        count: 1,
        providers: [{ name: "prov-b", count: 1 }],
        models: [{ name: "gpt-test", count: 1 }],
        samples: [{ id: 42, createdAt: end, error: "429 too many requests" }],
      },
    ],
    errorTrend: [point(start, 0, 0, 0), { ...point(end, 0, 0, 0), total: 1, error: 1 }],
    ...over,
  })
}

function withTotal(total: number) {
  return fixture({ kpi: { total } })
}

function invalidateRange() {
  fireEvent.change(screen.getByLabelText("结束时间"), { target: { value: "2000-01-01T00:00" } })
}

function radio(group: string, name: string) {
  return within(screen.getByRole("radiogroup", { name: group })).getByRole("radio", { name })
}

function chooseRange(name: string) {
  return user.click(radio("时间范围", name))
}

function chooseView(name: string) {
  return user.click(radio("视图", name))
}

function headerButton(name: string) {
  return within(screen.getByRole("banner")).getByRole("button", { name })
}

async function selectFilter(name: string, value: string) {
  await user.click(headerButton(name))
  await user.click(await screen.findByRole("checkbox", { name: value }))
}

async function openTrend() {
  renderPage()
  await screen.findByText("请求趋势")
}

function expectRequests(count: number) {
  return waitFor(() => expect(mocked.getStats).toHaveBeenCalledTimes(count))
}

async function modelDrillButton() {
  await chooseView("下钻")
  return within(screen.getByRole("table")).findByRole("button", { name: "gpt-test" })
}

async function drillModel() {
  await user.click(await modelDrillButton())
}

async function expectCachedDrill() {
  await openTrend()
  expect(mocked.getStats).toHaveBeenCalledTimes(1)
  mocked.getStats.mockResolvedValueOnce(fixture({ byProvider: [group("prov-a")] }))
  await drillModel()
  await expectRequests(2)
  expect(queries().filter((q) => q.model === "gpt-test")).toHaveLength(1)
  expect(queries().filter((q) => q.model === undefined)).toHaveLength(1)
}

function renderPage() {
  return render(<AnalyticsPage />, { wrapper: MemoryRouter })
}

function LocationProbe() {
  const location = useLocation()
  const navigate = useNavigate()
  return (
    <>
      <output
        data-testid="location-probe"
        data-path={location.pathname}
        data-state={JSON.stringify(location.state ?? null)}
      />
      {location.pathname === "/logs" && <button type="button" onClick={() => navigate(-1)}>back</button>}
    </>
  )
}

/**
 * 已发出的所有查询串。
 *
 * 按集合而不是"最后一次"断言：筛选生效时页面并行发两个请求（带筛选的与
 * 不带筛选的），完成顺序不保证，取"最后一次"会随版本漂移。
 */
function queries(): StatsQuery[] {
  return mocked.getStats.mock.calls.map((c) => c[0] ?? {})
}

/**
 * 表体各行的文本，用来断言先后次序（首行是表头，故从头切掉）。
 *
 * 放在模块层而不是某个 describe 里：模型维度与「请求名 × 提供商」两处都要
 * 靠它读行序，而这两处的关系恰恰是"换个维度行序怎么变"——断言工具必须是
 * 同一把，否则两边的"第几行"可能各说各的。
 */
function bodyRows(): string[] {
  const table = screen.getByRole("table")
  return within(table)
    .getAllByRole("row")
    .slice(1)
    .map((r) => r.textContent ?? "")
}

function expectRows(names: string[]) {
  const rows = bodyRows()
  expect(rows).toHaveLength(names.length)
  names.forEach((name, index) => expect(rows[index]).toContain(name))
  return rows
}

async function openSnapshot(total: number) {
  mocked.getStats.mockResolvedValueOnce(withTotal(total))
  const view = renderPage()
  await expectSnapshotTotal(total)
  return view
}

async function expectSnapshotTotal(total: number) {
  await waitFor(() =>
    expect(screen.getByTestId("agent-snapshot")).toHaveAttribute("data-total", String(total))
  )
}

async function flush() {
  await act(async () => {
    for (let i = 0; i < 6; i += 1) await Promise.resolve()
  })
}

let user: ReturnType<typeof userEvent.setup>

beforeEach(async () => {
  user = userEvent.setup({ delay: null })
  vi.clearAllMocks()
  mocked.getStats.mockResolvedValue(fixture())
  mocked.getStatsGranularities.mockResolvedValue(["5m", "1h", "1d"])
  mocked.getAuthKeysList.mockResolvedValue([{ id: 3, name: "dev-key" }])
  mocked.getChatgptStatus.mockResolvedValue({ connected: false } as ChatgptStatus)
  const i18n = (await import("@/i18n")).default
  await i18n.changeLanguage("zh-CN")
})

afterEach(() => {
  vi.useRealTimers()
})

describe("分析页 · 加载", () => {
  it("请求未落地时不宣称「没有数据」，并声明正在加载", async () => {
    mocked.getStats.mockReturnValue(new Promise(() => {}))
    renderPage()

    expect(screen.getByRole("status")).toHaveTextContent("加载中")
    expect(screen.queryByText("所选范围内没有请求")).not.toBeInTheDocument()
  })
})

describe("分析页 · ChatGPT 网关入口", () => {
  it("仅已连接时展示入口并指向 ChatGPT 网关用量页", async () => {
    mocked.getChatgptStatus.mockResolvedValue({ connected: true } as ChatgptStatus)
    renderPage()

    const link = await screen.findByRole("link", { name: "ChatGPT 网关用量" })
    expect(link).toHaveAttribute("href", "/analytics/chatgpt")
  })

  it("未连接或查询失败时不展示入口，也不影响分析页", async () => {
    mocked.getChatgptStatus.mockRejectedValue(new Error("status 不可用"))
    renderPage()

    expect(await screen.findByText("请求趋势")).toBeInTheDocument()
    await waitFor(() => expect(mocked.getChatgptStatus).toHaveBeenCalled())
    expect(screen.queryByRole("link", { name: "ChatGPT 网关用量" })).not.toBeInTheDocument()
    expect(screen.queryByText("数据加载失败")).not.toBeInTheDocument()
  })
})

describe("分析页 · 空", () => {
  it("切片为空时给出去向而不是空白页", async () => {
    mocked.getStats.mockResolvedValue(fixture({ kpi: { total: 0, success: 0, failed: 0 } }))
    renderPage()

    expect(await screen.findByText("所选范围内没有请求")).toBeInTheDocument()
    expect(screen.getByText("换个时间范围，或清除筛选条件")).toBeInTheDocument()
    // 没有数据就不该出现视图切换器——切了也无内容可看
    expect(screen.queryByRole("radiogroup", { name: "视图" })).not.toBeInTheDocument()
    // 原有无数据禁用 Agent 导出的约定不变，但本地历史快照仍独立可用于对比
    expect(screen.queryByTestId("agent-snapshot")).not.toBeInTheDocument()
    expect(screen.getByTestId("snapshot-history")).toHaveAttribute("data-total", "0")
  })

  it("空态下的历史快照入口仍受失败与非法范围守卫约束", async () => {
    mocked.getStats.mockRejectedValueOnce(new Error("网络不可达"))
    renderPage()
    await screen.findByText("数据加载失败")
    expect(screen.queryByTestId("snapshot-history")).not.toBeInTheDocument()

    mocked.getStats.mockResolvedValue(fixture({ kpi: { total: 0, success: 0, failed: 0 } }))
    await user.click(screen.getByRole("button", { name: "重试" }))
    await screen.findByText("所选范围内没有请求")
    expect(screen.getByTestId("snapshot-history")).toBeInTheDocument()

    await chooseRange("自定义")
    invalidateRange()
    expect(await screen.findByText("起始必须早于结束")).toBeInTheDocument()
    expect(screen.queryByTestId("snapshot-history")).not.toBeInTheDocument()
  })
})

describe("分析页 · 错误", () => {
  it("给出错误原文并可重试", async () => {
    mocked.getStats.mockRejectedValueOnce(new Error("网络不可达"))
    renderPage()

    expect(await screen.findByText("数据加载失败")).toBeInTheDocument()
    expect(screen.getByText("网络不可达")).toBeInTheDocument()

    mocked.getStats.mockResolvedValue(fixture())
    mocked.getStats.mockClear()
    await user.click(screen.getByRole("button", { name: "重试" }))

    await expectRequests(1)
    expect(await screen.findByText("请求趋势")).toBeInTheDocument()
  })
})

describe("分析页 · 有数据", () => {
  it("默认给出趋势读数与两个视图入口", async () => {
    renderPage()

    expect(await screen.findByText("请求趋势")).toBeInTheDocument()
    expect(screen.getByText(/共 10 次，成功 9 · 失败 1 · 在途 0/)).toBeInTheDocument()
    expect(screen.getByText("Token 趋势")).toBeInTheDocument()
  })

  it("成本趋势面板带快照计价说明与合计", async () => {
    renderPage()

    expect(await screen.findByText("成本趋势")).toBeInTheDocument()
    expect(screen.getByText(/按请求时的价格快照累计/)).toBeInTheDocument()
    // KPI cost=0.12 USD → formatCost 四位小数（note 是整段文本，用子串匹配）
    expect(screen.getByText(/\$0\.1200/)).toBeInTheDocument()
  })

  it("输入 Token 为 0 时缓存命中率显示不适用占位，而不是 0%", async () => {
    mocked.getStats.mockResolvedValue(fixture({ kpi: { promptTokens: 0, cachedTokens: 0, cacheHitRate: 0 } }))
    renderPage()

    expect(await screen.findByText("Token 趋势")).toBeInTheDocument()
    const note = screen.getByText(/输入 0 · 输出/)
    expect(note).toHaveTextContent("· —")
    expect(note).not.toHaveTextContent("0.0%")
  })

  it("成本按币种汇总，切换趋势不重新筛选请求", async () => {
    mocked.getStats.mockResolvedValue(fixture({
      kpi: { mixedCurrency: true, costByCurrency: { USD: 0.04, CNY: 0.08 } },
      trend: fixture().trend.map((p, i) => ({ ...p, costByCurrency: { [i ? "USD" : "CNY"]: p.cost } })),
    }))
    renderPage()

    expect(await screen.findByText("成本趋势")).toBeInTheDocument()
    expect(screen.getByText("¥0.0800")).toBeInTheDocument()
    expect(screen.getByText("$0.0400")).toBeInTheDocument()
    expect(screen.queryByText(/\$0\.1200|不可合计/)).not.toBeInTheDocument()
    const requests = mocked.getStats.mock.calls.length
    await user.click(radio("成本趋势币种", "USD"))
    expect(radio("成本趋势币种", "USD")).toBeChecked()
    expect(screen.getByText("$0.0400")).toHaveAttribute("aria-current", "true")
    expect(screen.getByText(/共 10 次，成功 9/)).toBeInTheDocument()
    expect(mocked.getStats).toHaveBeenCalledTimes(requests)
  })

  it("旧服务缺少分币种数据时不显示混币合计", async () => {
    mocked.getStats.mockResolvedValue(fixture({ kpi: { mixedCurrency: true } }))
    renderPage()

    expect(await screen.findByText("请求趋势")).toBeInTheDocument()
    expect(screen.getByText("Token 趋势")).toBeInTheDocument()
    expect(screen.queryByText("成本趋势")).not.toBeInTheDocument()
    expect(screen.queryByText(/按请求时的价格快照累计/)).not.toBeInTheDocument()
    expect(screen.queryByText(/\$0\.1200/)).not.toBeInTheDocument()
    expect(screen.getByText(/未提供分币种成本/)).toBeInTheDocument()
  })

  it("截断时明确告知数字可能不完整", async () => {
    mocked.getStats.mockResolvedValue(fixture({ truncated: true }))
    renderPage()

    expect(await screen.findByText(/掃描已達上限|扫描已达上限/)).toBeInTheDocument()
  })

  it("下钻表带 Token 列：精确千分位，悬浮给出输入/输出构成", async () => {
    await openTrend()
    await chooseView("下钻")
    // fixture 的 group() 默认 totalTokens=1500、prompt=1000、completion=500
    const cell = await screen.findByTitle("输入 1,000 / 输出 500")
    expect(cell).toHaveTextContent("1,500")
  })

  it("下钻：点名称即按该值筛选，再次点击取消", async () => {
    await openTrend()
    const cell = await modelDrillButton()

    await user.click(cell)
    expect(cell).toHaveAttribute("aria-pressed", "true")
    await waitFor(() => expect(queries().some((q) => q.model === "gpt-test")).toBe(true))

    // 只看"取消之后"新发出的请求：不清空就一定会看到刚才那次带筛选的调用
    mocked.getStats.mockClear()
    await user.click(cell)
    expect(cell).toHaveAttribute("aria-pressed", "false")
    await waitFor(() => expect(mocked.getStats).toHaveBeenCalled())
    expect(queries().every((q) => q.model === undefined)).toBe(true)
  })

  it("筛选生效时沿用未加筛选切片的完整选项", async () => {
    await expectCachedDrill()
    await user.click(headerButton("提供商"))
    expect(await screen.findByRole("checkbox", { name: "prov-b" })).toBeInTheDocument()
  })

  it("自定义范围：切过来时预填当前预设的窗口，改了就按新窗口取数", async () => {
    await openTrend()
    await chooseRange("自定义")
    const header = within(screen.getByRole("banner"))
    const from = header.getByLabelText("起始时间") as HTMLInputElement
    const to = header.getByLabelText("结束时间") as HTMLInputElement
    // 预填的是"近 24 小时"：两个端点都被截到分钟，差值仍是整 86400 秒
    expect(new Date(to.value).getTime() - new Date(from.value).getTime()).toBe(24 * 3600 * 1000)

    mocked.getStats.mockClear()
    fireEvent.change(from, { target: { value: "2026-09-28T08:00" } })
    fireEvent.change(to, { target: { value: "2026-09-29T08:00" } })

    await waitFor(() => expect(mocked.getStats).toHaveBeenCalled())
    const expected = String(Math.floor(new Date("2026-09-28T08:00").getTime() / 1000))
    expect(queries().every((q) => q.from === expected)).toBe(true)
  })

  it.each([true, false])("密钥筛选只传 id（粒度可用：%s）", async (hasGranularities) => {
    if (!hasGranularities) mocked.getStatsGranularities.mockRejectedValue(new Error("gran 失败"))
    await openTrend()
    if (!hasGranularities) expect(screen.queryByLabelText("分桶粒度")).not.toBeInTheDocument()
    await selectFilter("密钥", "dev-key")

    await waitFor(() => expect(queries().some((q) => q.key_id === "3")).toBe(true))
    expect(queries().every((q) => (q as { key?: string }).key === undefined)).toBe(true)
  })
})

async function openModels(dimension?: string) {
  await openTrend()
  await chooseView("模型性能")
  if (dimension) await user.click(radio("行按什么维度摆", dimension))
}

describe("分析页 · 模型性能", () => {
  /** 三个模型：有快有慢，还有一个没有成功样本（avgTps 为 0）。 */
  async function openRankedModels() {
    const byModel = [
      group("fast", { total: 3, successRate: 100, avgTps: 50, cost: 0.5, totalTokens: 2000 }),
      group("slow", { total: 2, successRate: 50, avgTps: 10, cost: 0.25, totalTokens: 1000 }),
      group("nosample", { total: 1, success: 0, successRate: 0, avgTps: 0, cost: 0, totalTokens: 0 }),
    ]
    mocked.getStats.mockResolvedValue(fixture({ byModel }))
    await openModels()
  }

  it("默认按请求数降序，且数字沿用本页的格式化口径", async () => {
    await openRankedModels()

    const rows = expectRows(["fast", "slow", "nosample"])
    // TPS 一位小数、成功率一位小数、成本带币种符号、Token 千分位
    expect(rows[0]).toContain("50.0")
    expect(rows[0]).toContain("100.0%")
    expect(rows[0]).toContain("$0.5000")
    expect(rows[0]).toContain("2,000")
    // 当前排序列在无障碍树上给出方向，不是只画一个箭头
    expect(screen.getByRole("columnheader", { name: /请求/ })).toHaveAttribute(
      "aria-sort",
      "descending"
    )
  })

  it("点表头排序：同列换方向，没有样本的模型两个方向都不排到最前", async () => {
    await openRankedModels()

    const tpsHead = screen.getByRole("columnheader", { name: /平均 TPS/ })
    expect(tpsHead).toHaveAttribute("aria-sort", "none")

    await user.click(within(tpsHead).getByRole("button"))
    expect(tpsHead).toHaveAttribute("aria-sort", "descending")
    expectRows(["fast", "slow", "nosample"])

    // 再点一次 → 升序：慢的被排到前面，但 avgTps 为 0 的 nosample 仍在最后
    await user.click(within(tpsHead).getByRole("button"))
    expect(tpsHead).toHaveAttribute("aria-sort", "ascending")
    expectRows(["slow", "fast", "nosample"])
  })

  it.each([
    { dimension: "模型", byModel: [] },
    { dimension: "请求名 × 提供商", byModel: [group("alpha")] },
  ])("$dimension 为空时保留切换器并区分空态和失败", async ({ dimension, byModel }) => {
    mocked.getStats.mockResolvedValue(fixture({ byModel }))
    await openModels(dimension)
    expect(await screen.findByText("所选范围内没有模型数据")).toBeInTheDocument()
    expect(screen.queryByText("数据加载失败")).not.toBeInTheDocument()
    expect(radio("行按什么维度摆", "模型")).toBeInTheDocument()
    expect(radio("行按什么维度摆", "请求名 × 提供商")).toBeInTheDocument()
  })
})

describe("分析页 · 模型性能联合维度", () => {
  function jointFixture(): StatsResult {
    return fixture({
      byModel: [group("alpha", { total: 8 }), group("beta", { total: 4 })],
      byProvider: [group("fast-up", { total: 7 }), group("slow-up", { total: 5 })],
      byModelProvider: [
        jointGroup("alpha", "slow-up", { total: 5, avgTps: 8, cost: 1.25 }),
        jointGroup("alpha", "fast-up", { total: 3, avgTps: 60, cost: 0.5 }),
        jointGroup("beta", "fast-up", { total: 4, avgTps: 30, cost: 0.75 }),
      ],
      byProviderModel: [
        jointGroup("gpt-4o", "prov-a", { total: 6, cost: 1.2, avgTps: 8 }),
        jointGroup("gpt-4o", "prov-b", { total: 2, cost: 0.4, avgTps: 30 }),
        jointGroup("claude-sonnet", "prov-a", { total: 4, cost: 0.8, avgTps: 60 }),
      ],
    })
  }

  it.each([
    {
      dimension: "请求名 × 提供商",
      column: "提供商",
      rows: ["alpha", "slow-up", "fast-up", "beta", "fast-up"],
      cost: "$0.5000",
    },
    {
      dimension: "提供商 × 模型",
      column: "模型",
      rows: ["prov-a", "gpt-4o", "claude-sonnet", "prov-b", "gpt-4o"],
      cost: "$0.8000",
    },
  ])("$dimension 按首分量归组，切换排序只影响组内行序", async ({ dimension, column, rows, cost }) => {
    mocked.getStats.mockResolvedValue(jointFixture())
    await openModels(dimension)
    expectRows(rows)
    expect(screen.getByRole("columnheader", { name: column })).toBeInTheDocument()
    expect(screen.getByRole("rowheader", { name: rows[0] })).toBeInTheDocument()
    expect(screen.getByRole("rowheader", { name: rows[3] })).toBeInTheDocument()
    const tpsHead = screen.getByRole("columnheader", { name: /平均 TPS/ })
    await user.click(within(tpsHead).getByRole("button"))
    expect(tpsHead).toHaveAttribute("aria-sort", "descending")
    const sorted = expectRows([rows[0], rows[2], rows[1], rows[3], rows[4]])
    expect(sorted[1]).toContain(cost)
  })

  it("切到提供商维度看的是另一份边际，首列表头跟着换", async () => {
    mocked.getStats.mockResolvedValue(jointFixture())
    await openModels("提供商")

    expect(screen.getByRole("columnheader", { name: "提供商" })).toBeInTheDocument()
    const rows = bodyRows()
    expect(rows).toHaveLength(2)
    expect(rows[0]).toContain("fast-up")
    expect(screen.queryByRole("rowheader")).not.toBeInTheDocument()
  })

  it("首列表头是模型（行那一侧），提供商维度平铺不受影响", async () => {
    mocked.getStats.mockResolvedValue(
      fixture({ byProviderModel: [jointGroup("m1", "prov-a", { total: 3 })] })
    )
    await openModels("提供商 × 模型")

    expect(screen.getByRole("columnheader", { name: "模型" })).toBeInTheDocument()
    expect(screen.getByRole("rowheader", { name: "prov-a" })).toBeInTheDocument()

    // 切回提供商边际维度：仍是平铺行，没有组头
    await user.click(radio("行按什么维度摆", "提供商"))
    expect(bodyRows().length).toBeGreaterThanOrEqual(1)
    expect(screen.queryByRole("rowheader")).not.toBeInTheDocument()
  })
})

/**
 * 取数的生命周期。
 *
 * 分析页在慢库上一次要几十秒，所以"哪个结果落到页面上"必须由**最后一次用户
 * 意图**决定，而不是"最后一个回来的响应"。
 */
describe("分析页 · 取数生命周期", () => {
  it("无关重渲染不会重复取数", async () => {
    const { rerender } = renderPage()
    await expectRequests(1)

    vi.useFakeTimers()
    rerender(<AnalyticsPage />)
    await advanceTime(30)
    expect(mocked.getStats).toHaveBeenCalledTimes(1)
    expect(mocked.getChatgptStatus).toHaveBeenCalledTimes(1)
    expect(mocked.getStatsGranularities).toHaveBeenCalledTimes(1)
    expect(mocked.getAuthKeysList).toHaveBeenCalledTimes(1)
  })

  it("换范围时取消上一笔，旧响应不会盖掉新结果", async () => {
    const releaseFirst = deferNext(mocked.getStats).resolve
    renderPage()

    await expectRequests(1)
    const firstSignal = mocked.getStats.mock.calls[0][1] as AbortSignal | undefined
    expect(firstSignal?.aborted).toBe(false)

    await chooseRange("近 7 天")
    await waitFor(() => expect(mocked.getStats.mock.calls.length).toBeGreaterThan(1))

    // 新的取数一开始，上一笔就被掐掉——旧结果不再有机会覆盖新结果
    expect(firstSignal?.aborted).toBe(true)

    // 被掐掉的那一笔即便晚到也无效：页面不该因此变成错误态，也不该显示它的数字
    releaseFirst(withTotal(999))
    await waitFor(() => expect(screen.queryByText("数据加载失败")).not.toBeInTheDocument())
    expect(screen.queryByText("999")).not.toBeInTheDocument()
  })
})

/**
 * 取消 ≠ 空。
 *
 * 数据没取回来时说"所选范围内没有请求"，会把人引去改时间范围/清筛选——
 * 而真正该做的是重新加载。这条断言守的就是这个区别。
 */
describe("分析页 · 取消取数", () => {
  it("首屏取消后给出重新加载的出口，而不是宣称没有数据", async () => {
    mocked.getStats.mockReturnValue(new Promise(() => {}))
    vi.useFakeTimers()
    renderPage()

    expect(screen.getByRole("status")).toHaveTextContent("加载中")
    // "取消"要慢过 2 秒才出现（见 busyDelayMs），用假时钟拨过去
    await advanceTime(2000)
    fireEvent.click(screen.getByRole("button", { name: "取消" }))

    expect(screen.getByText("已取消加载")).toBeInTheDocument()
    expect(screen.queryByText("所选范围内没有请求")).not.toBeInTheDocument()

    mocked.getStats.mockResolvedValue(fixture())
    fireEvent.click(screen.getByRole("button", { name: "重试" }))
    await flush()
    expect(screen.getByText("请求趋势")).toBeInTheDocument()
  })
})

/**
 * 多数取数几百毫秒就回来。立刻显示"长时加载"再立刻收回，只会让页面闪一下、
 * 看着像出了故障——所以那一组信息（已用时间 / 取消 / 进度条）延迟 2 秒出现。
 */
describe("分析页 · 短加载不闪", () => {
  it("慢过 2 秒才显示已用时间与取消", async () => {
    mocked.getStats.mockReturnValue(new Promise(() => {}))
    vi.useFakeTimers()
    renderPage()

    // 骨架立刻在（否则页面是空的），但长时加载那组信息还不能出现
    expect(screen.getByRole("status")).toHaveTextContent("加载中")
    expect(screen.queryByText(/正在统计/)).not.toBeInTheDocument()
    expect(screen.queryByRole("button", { name: "取消" })).not.toBeInTheDocument()

    await advanceTime(1999)
    expect(screen.queryByText(/正在统计/)).not.toBeInTheDocument()
    expect(screen.queryByRole("button", { name: "取消" })).not.toBeInTheDocument()

    await advanceTime(1)
    expect(screen.getByText(/正在统计/)).toBeInTheDocument()
    expect(screen.getByRole("button", { name: "取消" })).toBeInTheDocument()
  })
})

describe("分析页 · 快照身份与 Agent 交接", () => {
  it("成功加载后按当前 stats/filter/view 渲染；切换视图不重新取数", async () => {
    renderPage()
    const snap = await screen.findByTestId("agent-snapshot")
    expect(snap).toHaveAttribute("data-total", "10")
    expect(JSON.parse(snap.getAttribute("data-filter")!)).toEqual({
      provider: [],
      model: [],
      key: [],
      name: [],
      ua: [],
      status: [],
    })
    expect(snap).toHaveAttribute("data-view", "trend")

    await chooseView("下钻")
    await waitFor(() =>
      expect(screen.getByTestId("agent-snapshot")).toHaveAttribute("data-view", "breakdown")
    )
    expect(mocked.getStats).toHaveBeenCalledTimes(1)
  })

  it("切换窗口刷新中隐藏快照，成功后随新结果与新身份出现", async () => {
    await openSnapshot(111)
    const release = deferNext(mocked.getStats).resolve

    await chooseRange("近 30 天")
    await expectRequests(2)
    expect(screen.queryByTestId("agent-snapshot")).not.toBeInTheDocument()
    // 旧图仍在刷新语义下可见，但不能被交接组件当成新窗口的快照
    expect(screen.getByText(/共 111 次/)).toBeInTheDocument()

    release(withTotal(222))
    await expectSnapshotTotal(222)
    expect(screen.getByText(/共 222 次/)).toBeInTheDocument()
  })

  it("缓存命中先出旧图时仍在刷新，不把缓存当成当前快照", async () => {
    await openSnapshot(111)
    expect(screen.getByText(/共 111 次/)).toBeInTheDocument()

    mocked.getStats.mockResolvedValueOnce(withTotal(222))
    await chooseRange("近 30 天")
    expect(await screen.findByText(/共 222 次/)).toBeInTheDocument()
    await expectSnapshotTotal(222)

    mocked.getStats.mockReturnValue(new Promise(() => {}))
    await chooseRange("近 24 小时")
    await expectRequests(3)
    expect(await screen.findByText(/共 111 次/)).toBeInTheDocument()
    await waitFor(() =>
      expect(screen.queryByTestId("agent-snapshot")).not.toBeInTheDocument()
    )
  })

  it("自定义范围非法时不渲染快照、不发请求且保留旧图", async () => {
    await openSnapshot(10)
    expect(screen.getByText("请求趋势")).toBeInTheDocument()
    await chooseRange("自定义")
    // 预填范围合法，会取一次数并让快照属于自定义窗口
    expect(await screen.findByTestId("agent-snapshot")).toBeInTheDocument()

    mocked.getStats.mockClear()
    invalidateRange()
    expect(await screen.findByText("起始必须早于结束")).toBeInTheDocument()
    expect(mocked.getStats).not.toHaveBeenCalled()
    expect(screen.getByText("请求趋势")).toBeInTheDocument()
    expect(screen.queryByTestId("agent-snapshot")).not.toBeInTheDocument()
  })

  it("进入非法范围会取消在途请求，旧响应晚到也不会让快照复活", async () => {
    renderPage()
    expect(await screen.findByTestId("agent-snapshot")).toBeInTheDocument()
    const release = deferNext(mocked.getStats).resolve
    await chooseRange("近 7 天")
    await expectRequests(2)
    const pendingSignal = mocked.getStats.mock.calls[1][1] as AbortSignal

    mocked.getStats.mockImplementationOnce(() => new Promise<StatsResult>(() => {}))
    await chooseRange("自定义")
    invalidateRange()
    expect(pendingSignal.aborted).toBe(true)

    release(withTotal(999))
    await waitFor(() =>
      expect(screen.queryByTestId("agent-snapshot")).not.toBeInTheDocument()
    )
    expect(screen.queryByText(/999/)).not.toBeInTheDocument()
  })

  it("刷新失败且仍是同一条件时保留旧图、注明过期并可重试", async () => {
    await openSnapshot(111)

    mocked.getStats.mockRejectedValueOnce(new Error("连接中断"))
    await user.click(headerButton("刷新"))

    expect(await screen.findByText(/可能已过期/)).toHaveTextContent("连接中断")
    expect(screen.getByText(/共 111 次/)).toBeInTheDocument()
    expect(screen.queryByText("数据加载失败")).not.toBeInTheDocument()
    expect(screen.queryByTestId("agent-snapshot")).not.toBeInTheDocument()
    // 旧图仍可继续查看
    expect(radio("视图", "下钻")).toBeInTheDocument()

    mocked.getStats.mockResolvedValueOnce(withTotal(222))
    await user.click(screen.getByRole("button", { name: "重试" }))
    expect(await screen.findByText(/共 222 次/)).toBeInTheDocument()
    await expectSnapshotTotal(222)
    expect(screen.queryByText(/可能已过期/)).not.toBeInTheDocument()
  })

  it("换了条件后失败不拿旧图充当当前结果，显示错误态且不渲染快照", async () => {
    await openSnapshot(111)

    mocked.getStats.mockRejectedValueOnce(new Error("窗口失败"))
    await chooseRange("近 7 天")
    expect(await screen.findByText("数据加载失败")).toBeInTheDocument()
    expect(screen.getByText("窗口失败")).toBeInTheDocument()
    expect(screen.queryByTestId("agent-snapshot")).not.toBeInTheDocument()
    expect(screen.queryByText(/共 111 次/)).not.toBeInTheDocument()
  })

  it("取消刷新后不渲染快照，旧图仍保留", async () => {
    await openSnapshot(111)

    mocked.getStats.mockReturnValue(new Promise(() => {}))
    vi.useFakeTimers()
    fireEvent.click(headerButton("刷新"))
    await advanceTime(2000)
    fireEvent.click(screen.getByRole("button", { name: "取消" }))
    expect(screen.getByText(/共 111 次/)).toBeInTheDocument()
    expect(screen.queryByTestId("agent-snapshot")).not.toBeInTheDocument()
    expect(screen.queryByText(/可能已过期/)).not.toBeInTheDocument()
  })
})

describe("分析页 · 请求预算与缓存", () => {
  it("同一窗口连续筛选复用 universe；换窗口与手动刷新会更新", async () => {
    await expectCachedDrill()

    await selectFilter("提供商", "prov-a")
    await expectRequests(3)
    expect(queries().filter((q) => q.model === undefined)).toHaveLength(1)

    await chooseRange("近 7 天")
    await expectRequests(5)
    expect(queries().filter((q) => q.model === undefined)).toHaveLength(2)

    await user.click(headerButton("刷新"))
    await expectRequests(7)
    expect(queries().filter((q) => q.model === undefined)).toHaveLength(3)
  })

  it("同窗口 universe 超过缓存 TTL 后不复用旧数据", async () => {
    let clock = 1_700_000_000_000
    const nowSpy = vi.spyOn(Date, "now").mockImplementation(() => clock)
    try {
      mocked.getStats.mockResolvedValue(fixture())
      renderPage()
      expect(await screen.findByTestId("agent-snapshot")).toHaveAttribute("data-total", "10")

      clock += ANALYTICS_CACHE_TTL_MS + 1
      await drillModel()
      await expectRequests(3)
      expect(queries().filter((q) => q.model === "gpt-test")).toHaveLength(1)
      expect(queries().filter((q) => q.model === undefined)).toHaveLength(2)
    } finally {
      nowSpy.mockRestore()
    }
  })

  it("选项切片请求失败只降级，不遮挡主数据也不进入错误态", async () => {
    await openSnapshot(111)
    mocked.getStats.mockResolvedValueOnce(withTotal(222))

    await drillModel()
    await expectSnapshotTotal(222)

    mocked.getStats.mockImplementation((q) =>
      q?.model === "gpt-test"
        ? Promise.resolve(withTotal(333))
        : Promise.reject(new Error("选项请求失败"))
    )
    await chooseRange("近 7 天")
    await expectRequests(4)
    await expectSnapshotTotal(333)
    await chooseView("趋势")
    expect(await screen.findByText(/共 333 次/)).toBeInTheDocument()
    expect(screen.queryByText("数据加载失败")).not.toBeInTheDocument()
    expect(screen.queryByText(/可能已过期/)).not.toBeInTheDocument()
  })

  it("密钥请求失败时，分桶仍只提供自动和服务端返回的档位", async () => {
    mocked.getAuthKeysList.mockRejectedValue(new Error("keys 失败"))
    mocked.getStatsGranularities.mockResolvedValue(["15m"])
    renderPage()

    await user.click(await screen.findByLabelText("分桶粒度"))
    expect(screen.getAllByRole("option").map(option => option.textContent)).toEqual(["自动", "15m"])
  })

  it("粒度与密钥选项请求失败只降级，不遮挡主数据", async () => {
    mocked.getStatsGranularities.mockRejectedValue(new Error("gran 失败"))
    mocked.getAuthKeysList.mockRejectedValue(new Error("keys 失败"))
    renderPage()

    expect(await screen.findByText("请求趋势")).toBeInTheDocument()
    expect(screen.queryByText("数据加载失败")).not.toBeInTheDocument()
    expect(screen.getByTestId("agent-snapshot")).toBeInTheDocument()
    expect(screen.queryByLabelText("分桶粒度")).not.toBeInTheDocument()
  })
})

describe("分析页 · 缓存边界", () => {
  it("TtlLruCache 有条目上限，按最近最少使用淘汰", () => {
    const cache = new TtlLruCache<number>(2, 1000)
    cache.set("a", 1, 0)
    cache.set("b", 2, 0)
    expect(cache.get("a", 10)?.value).toBe(1) // a 变为最近使用
    cache.set("c", 3, 20)
    expect(cache.size).toBe(2)
    expect(cache.get("b", 20)).toBeNull()
    expect(cache.get("a", 20)?.value).toBe(1)
    expect(cache.get("c", 20)?.value).toBe(3)
  })

  it("TtlLruCache 丢弃过期条目，不返回过期值", () => {
    const cache = new TtlLruCache<number>(3, 1000)
    cache.set("x", 1, 0)
    expect(cache.get("x", 999)?.value).toBe(1)
    expect(cache.get("x", 1000)).toBeNull()
    expect(cache.size).toBe(0)
  })

  it("快照渲染判定覆盖无效范围、刷新/失败/取消/无数据与身份错配", () => {
    const ok = {
      queryKey: "q",
      loadedQueryKey: "q",
      phase: "idle" as const,
      error: null,
      canceled: false,
      hasData: true,
    }
    expect(canRenderSnapshot(ok)).toBe(true)
    expect(canRenderSnapshot({ ...ok, queryKey: null })).toBe(false)
    expect(canRenderSnapshot({ ...ok, loadedQueryKey: null })).toBe(false)
    expect(canRenderSnapshot({ ...ok, loadedQueryKey: "other" })).toBe(false)
    expect(canRenderSnapshot({ ...ok, phase: "loading" })).toBe(false)
    expect(canRenderSnapshot({ ...ok, phase: "refreshing" })).toBe(false)
    expect(canRenderSnapshot({ ...ok, error: "boom" })).toBe(false)
    expect(canRenderSnapshot({ ...ok, canceled: true })).toBe(false)
    expect(canRenderSnapshot({ ...ok, hasData: false })).toBe(false)
  })
})

describe("分析页 · 慢选项请求", () => {
  async function startSlowUniverse() {
    const view = await openSnapshot(111)
    mocked.getStats.mockResolvedValueOnce(withTotal(222))

    // 用状态筛选保证主数据带筛选，而选项切片仍是不带筛选的请求
    await selectFilter("状态", "成功")
    await expectSnapshotTotal(222)

    mocked.getStats.mockResolvedValueOnce(withTotal(333))
    const universe = deferNext(mocked.getStats)
    await chooseRange("近 7 天")
    await expectSnapshotTotal(333)
    expect(mocked.getStats).toHaveBeenCalledTimes(4)
    const [options, signal] = mocked.getStats.mock.calls[3]
    expect(queries()[2].status).toBe("success")
    expect(options?.status).toBeUndefined()
    expect(signal?.aborted).toBe(false)
    return { view, release: universe.resolve, signal }
  }

  it("慢选项不阻塞主数据，迟到结果只补全同一快照的选项", async () => {
    const slow = await startSlowUniverse()
    // 选项请求还没回来，主视图与交接快照已经可用
    expect(screen.getByText(/共 333 次/)).toBeInTheDocument()
    expect(screen.getByTestId("agent-snapshot")).toHaveAttribute("data-total", "333")

    slow.release(fixture({ byProvider: [group("late-provider")] }))
    await user.click(headerButton("提供商"))
    expect(await screen.findByRole("checkbox", { name: "late-provider" })).toBeInTheDocument()
    expect(screen.getByTestId("agent-snapshot")).toHaveAttribute("data-total", "333")
  })

  it("慢选项未归时切换查询会取消它，晚到结果不污染新快照", async () => {
    const slow = await startSlowUniverse()
    await chooseRange("近 30 天")
    await waitFor(() => expect(slow.signal?.aborted).toBe(true))

    slow.release(fixture({ byProvider: [group("stale-provider")] }))
    await user.click(headerButton("提供商"))
    expect(await screen.findByRole("checkbox", { name: "prov-a" })).toBeInTheDocument()
    expect(screen.queryByRole("checkbox", { name: "stale-provider" })).not.toBeInTheDocument()
  })

  it("慢选项未归时卸载页面会取消它，迟到结果不再落屏", async () => {
    const slow = await startSlowUniverse()
    slow.view.unmount()
    expect(slow.signal?.aborted).toBe(true)
    await act(async () => slow.release(fixture({ byProvider: [group("late-provider")] })))
  })
})

describe("分析页 · 空闲缓存清理", () => {
  async function renderTimedSnapshot() {
    mocked.getStats.mockResolvedValueOnce(withTotal(111))
    const view = renderPage()
    await flush()
    expect(screen.getByTestId("agent-snapshot")).toHaveAttribute("data-total", "111")
    return view
  }

  it("空闲超过 TTL 后清空缓存，不轮询且不会命中旧缓存", async () => {
    vi.useFakeTimers()
    const view = await renderTimedSnapshot()

    mocked.getStats.mockResolvedValueOnce(withTotal(222))
    fireEvent.click(radio("时间范围", "近 30 天"))
    await flush()
    expect(screen.getByTestId("agent-snapshot")).toHaveAttribute("data-total", "222")

    // 取数结束后只留一个空闲清理 timer；到 TTL 触发后归零，不会轮询
    expect(vi.getTimerCount()).toBe(1)
    await advanceTime(ANALYTICS_CACHE_TTL_MS)
    expect(vi.getTimerCount()).toBe(0)
    await advanceTime(ANALYTICS_CACHE_TTL_MS * 3)
    expect(vi.getTimerCount()).toBe(0)
    expect(mocked.getStats).toHaveBeenCalledTimes(2)

    // 缓存已清：切回 24h 时不能立即拿旧 111 上屏
    mocked.getStats.mockReturnValue(new Promise(() => {}))
    fireEvent.click(radio("时间范围", "近 24 小时"))
    await flush()
    expect(mocked.getStats).toHaveBeenCalledTimes(3)
    expect(screen.getByText(/共 222 次/)).toBeInTheDocument()
    expect(screen.queryByText(/共 111 次/)).not.toBeInTheDocument()
    expect(screen.queryByTestId("agent-snapshot")).not.toBeInTheDocument()
    view.unmount()
  })

  it("卸载页面时清除空闲清理 timer", async () => {
    vi.useFakeTimers()
    const view = await renderTimedSnapshot()
    expect(vi.getTimerCount()).toBe(1)
    view.unmount()
    expect(vi.getTimerCount()).toBe(0)
  })
})

describe("分析页 · 路由状态与日志交接", () => {
  const statsRange = { from: 1_760_123_456_789, to: 1_760_127_000_000 }
  const FILTER = {
    provider: ["prov-a"], model: ["gpt-test"], key: ["3"], name: ["dev"],
    ua: ["curl/8.0"], status: ["error"],
  }
  function renderWithLogs(state?: AnalysisRouteState) {
    return render(
      <MemoryRouter initialEntries={[{ pathname: "/analytics", state }]}>
        <LocationProbe />
        <Routes>
          <Route path="/analytics" element={<AnalyticsPage />} />
          <Route path="/logs" element={null} />
        </Routes>
      </MemoryRouter>
    )
  }

  function routeState(path: string) {
    const probe = screen.getByTestId("location-probe")
    expect(probe).toHaveAttribute("data-path", path)
    return JSON.parse(probe.getAttribute("data-state") ?? "null")
  }

  it("从路由状态初始化固定范围、筛选与视图，并保留自定义输入的秒", async () => {
    const from = new Date(2026, 8, 28, 8, 0, 5).getTime()
    const to = new Date(2026, 8, 28, 9, 7, 9).getTime()
    const state: AnalysisRouteState = {
      analysis: { range: { from, to }, filter: FILTER, view: "errors", granularity: "1h" },
    }
    mocked.getStats.mockResolvedValue(fixture({ range: { from, to } }))
    renderWithLogs(state)

    expect(await screen.findByText("失败分类")).toBeInTheDocument()
    const header = within(screen.getByRole("banner"))
    const fromInput = header.getByLabelText("起始时间") as HTMLInputElement
    const toInput = header.getByLabelText("结束时间") as HTMLInputElement
    expect(fromInput).toHaveAttribute("step", "1")
    expect(toInput).toHaveAttribute("step", "1")
    expect(fromInput.value.startsWith("2026-09-28T08:00:05")).toBe(true)
    expect(toLocalInputSeconds(from)).toBe("2026-09-28T08:00:05")
    expect(toInput.value.startsWith("2026-09-28T09:07:09")).toBe(true)
    expect(toLocalInputSeconds(to)).toBe("2026-09-28T09:07:09")

    const expectedFrom = String(Math.floor(from / 1000))
    const expectedTo = String(Math.floor(to / 1000))
    await waitFor(() => expect(mocked.getStats).toHaveBeenCalled())
    expect(queries().every((q) => q.from === expectedFrom && q.to === expectedTo))
      .toBe(true)
    expect(queries().every((q) => q.granularity === "1h")).toBe(true)
    expect(queries().some((q) =>
      q.provider === "prov-a" && q.model === "gpt-test" && q.key_id === "3" &&
      q.name === "dev" && q.ua === "curl/8.0" && q.status === "error"
    )).toBe(true)
  })

  it("查看对应日志按 stats.range 毫秒与全部筛选生成路由状态", async () => {
    const state: AnalysisRouteState = {
      analysis: {
        range: { from: 1_760_000_000_123, to: 1_760_003_600_456 },
        filter: FILTER,
        view: "trend",
        granularity: "auto",
      },
    }
    mocked.getStats.mockResolvedValue(fixture({ range: statsRange }))
    renderWithLogs(state)

    await user.click(await screen.findByRole("button", { name: "查看对应日志" }))
    expect(routeState("/logs")).toEqual({
      analysis: { range: statsRange, filter: FILTER, view: "trend", granularity: "auto" },
    })
  })

  it.each([
    { status: [], path: "/logs" },
    { status: ["success"], path: "/analytics" },
  ])("错误视图状态筛选 $status 点击日志后保留原筛选，位于 $path", async ({ status, path }) => {
    const range = { from: 1_760_000_000_000, to: 1_760_000_100_000 }
    const filter = { provider: ["prov-a"], model: [], key: [], name: [], ua: [], status }
    mocked.getStats.mockResolvedValue(fixture({ range }))
    renderWithLogs({ analysis: { range, filter, view: "errors", granularity: "auto" } })
    const button = await screen.findByRole("button", { name: "查看对应日志" })
    if (path === "/logs") {
      expect(button).toBeEnabled()
    } else {
      expect(button).toBeDisabled()
      expect(screen.getByText("当前状态筛选不含错误，无法转到错误日志")).toBeInTheDocument()
    }
    await user.click(button)
    expect(routeState(path).analysis.filter).toEqual(filter)
  })

  it("去日志后浏览器后退恢复当时筛选视图，同步 history state 不触发重复取数", async () => {
    mocked.getStats.mockResolvedValue(fixture({ range: statsRange }))
    renderWithLogs()

    expect(await screen.findByTestId("agent-snapshot")).toBeInTheDocument()
    expect(mocked.getStats).toHaveBeenCalledTimes(1)

    await selectFilter("提供商", "prov-a")
    await expectRequests(2)

    await chooseView("错误")
    expect(await screen.findByText("失败分类")).toBeInTheDocument()
    await flush()
    expect(mocked.getStats).toHaveBeenCalledTimes(2)

    await user.click(await screen.findByRole("button", { name: "查看对应日志" }))
    expect(routeState("/logs").analysis).toEqual({
      range: statsRange,
      filter: { provider: ["prov-a"], model: [], key: [], name: [], ua: [], status: [] },
      view: "errors",
      granularity: "auto",
    })

    await user.click(screen.getByRole("button", { name: "back" }))
    expect(await screen.findByTestId("agent-snapshot")).toBeInTheDocument()
    await waitFor(() =>
      expect(radio("视图", "错误")).toHaveAttribute("aria-checked", "true")
    )
    expect(await screen.findByText("失败分类")).toBeInTheDocument()
    await expectRequests(4)
    const expectedFrom = String(Math.floor(statsRange.from / 1000))
    const expectedTo = String(Math.floor(statsRange.to / 1000))
    await waitFor(() => expect(queries().some((q) =>
      q.provider === "prov-a" && q.from === expectedFrom && q.to === expectedTo
    )).toBe(true))
    await flush()
    expect(mocked.getStats).toHaveBeenCalledTimes(4)
  })
})

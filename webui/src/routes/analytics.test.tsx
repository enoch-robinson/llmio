import { act, fireEvent, render, screen, waitFor, within } from "@testing-library/react"
import { userEvent } from "@testing-library/user-event"
import { MemoryRouter, Route, Routes, useLocation, useNavigate } from "react-router-dom"
import { beforeEach, describe, expect, it, vi } from "vitest"

import AnalyticsPage from "@/routes/analytics"
import { getChatgptQuota } from "@/routes/providers/chatgpt-api"
import {
  getAuthKeysList,
  getStats,
  getStatsGranularities,
  type GroupStat,
  type StatsResult,
} from "@/lib/api"
import type { StatsQuery } from "@/lib/api"
import {
  ANALYTICS_CACHE_TTL_MS,
  canRenderSnapshot,
  TtlLruCache,
} from "@/lib/analytics-snapshot"
import { toLocalInputSeconds } from "@/lib/analysis-navigation"

// 页面的三个数据来源全部来自这一个模块，在这里切断即断开了页面的全部 IO。
// api.ts 的其余导出（类型与别的端点）保持真实——类型在运行时不存在，
// 而别的端点是别的页面的依赖，与本页无关。
vi.mock("@/lib/api", () => ({
  getStats: vi.fn(),
  getStatsGranularities: vi.fn(),
  getAuthKeysList: vi.fn(),
}))

vi.mock("@/routes/providers/chatgpt-api", () => ({
  getChatgptQuota: vi.fn(),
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
  getChatgptQuota: vi.mocked(getChatgptQuota),
}

/**
 * 分析页的四态测试（方案 §5.2 的 C 层）。
 *
 * 断言的是**页面在什么条件下说什么话**，而不是排版：加载时不能说"没有数据"、
 * 失败时要给出原文而不是"加载失败"四个字、筛选之后选项不能跟着缩水。
 * 这些是这一页对外承诺的语义，用四个状态各钉一遍。
 */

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
    trend: [
      { ts: 1_759_980_000_000, total: 6, success: 6, error: 0, running: 0, tokens: 900, prompt: 600, completion: 300, cached: 150, cost: 0.08, avgTps: 40, avgFirstChunkMs: 1200 },
      { ts: 1_759_981_800_000, total: 4, success: 3, error: 1, running: 0, tokens: 600, prompt: 400, completion: 200, cached: 100, cost: 0.04, avgTps: 40, avgFirstChunkMs: 1200 },
    ],
    byModel: [group("gpt-test")],
    // 联合维度默认留空：它的形状与 byModel 不同（行名是「请求名 · 提供商」），
    // 与其在这里编一份可能被误当成真数据的，不如让要它的用例自己给
    byModelProvider: [],
    byProviderModel: [],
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
        samples: [{ id: 42, createdAt: 1_759_981_800_000, error: "429 too many requests" }],
      },
    ],
    errorTrend: [
      { ts: 1_759_980_000_000, total: 0, success: 0, error: 0, running: 0, tokens: 0, prompt: 0, completion: 0, cached: 0, cost: 0, avgTps: 0, avgFirstChunkMs: 0 },
      { ts: 1_759_981_800_000, total: 1, success: 0, error: 1, running: 0, tokens: 0, prompt: 0, completion: 0, cached: 0, cost: 0, avgTps: 0, avgFirstChunkMs: 0 },
    ],
    latency: {
      firstChunk: {
        p50: 1,
        p90: 2,
        p95: 3,
        p99: 4,
        avg: 1.5,
        max: 5,
        histogram: {
          edges: [0, 0.5, 1, 2, 3, 5, 8, 10, 15, 20, 30, 60],
          counts: [1, 1, 1, 1, 1, 0, 0, 0, 0, 0, 0, 0],
          total: 5,
        },
      },
      tps: { p50: 40, p90: 60, p95: 70, p99: 88, avg: 42, max: 88 },
      proxyMs: { p50: 1400, p90: 1800, p95: 2000, p99: 2400, avg: 1500, max: 2500 },
    },
    topTps: [
      { id: 7, createdAt: 1_759_981_800_000, model: "gpt-test", provider: "prov-a", keyName: "admin", tps: 88, firstChunkMs: 900, completionTokens: 500, promptTokens: 1000, retry: 0 },
    ],
    slowest: [
      { id: 8, createdAt: 1_759_981_800_000, model: "gpt-test", provider: "prov-b", keyName: "admin", tps: 20, firstChunkMs: 5000, completionTokens: 100, promptTokens: 100, retry: 1 },
    ],
    recentErrors: [
      { id: 42, createdAt: 1_759_981_800_000, model: "gpt-test", provider: "prov-b", keyName: "admin", tps: 0, firstChunkMs: 0, completionTokens: 0, promptTokens: 0, error: "429 too many requests", retry: 0 },
    ],
    ...over,
  }
}

function renderPage() {
  return render(
    <MemoryRouter>
      <AnalyticsPage />
    </MemoryRouter>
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

function LogsProbe() {
  const location = useLocation()
  const navigate = useNavigate()
  return (
    <div>
      <output
        data-testid="logs-probe"
        data-state={JSON.stringify(location.state ?? null)}
      />
      <button type="button" onClick={() => navigate(-1)}>back</button>
    </div>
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

async function flush() {
  await act(async () => {
    for (let i = 0; i < 6; i += 1) await Promise.resolve()
  })
}

beforeEach(async () => {
  vi.clearAllMocks()
  mocked.getStats.mockResolvedValue(fixture())
  mocked.getStatsGranularities.mockResolvedValue(["5m", "1h", "1d"])
  mocked.getAuthKeysList.mockResolvedValue([{ id: 3, name: "dev-key" }])
  mocked.getChatgptQuota.mockResolvedValue({ authorized_at: null, quota: { windows: [] } })
  const i18n = (await import("@/i18n")).default
  await i18n.changeLanguage("zh-CN")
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
    mocked.getChatgptQuota.mockResolvedValue({
      authorized_at: "2026-12-22T04:00:00Z",
      quota: { windows: [] },
    })
    renderPage()

    const link = await screen.findByRole("link", { name: "ChatGPT 网关用量" })
    expect(link).toHaveAttribute("href", "/analytics/chatgpt")
  })

  it("未连接或查询失败时不展示入口，也不影响分析页", async () => {
    mocked.getChatgptQuota.mockRejectedValue(new Error("quota 不可用"))
    renderPage()

    expect(await screen.findByText("请求趋势")).toBeInTheDocument()
    await waitFor(() => expect(mocked.getChatgptQuota).toHaveBeenCalled())
    expect(screen.queryByRole("link", { name: "ChatGPT 网关用量" })).not.toBeInTheDocument()
    expect(screen.queryByText("数据加载失败")).not.toBeInTheDocument()
  })
})

describe("分析页 · 空", () => {
  it("切片为空时给出去向而不是空白页", async () => {
    mocked.getStats.mockResolvedValue(
      fixture({ kpi: { ...fixture().kpi, total: 0, success: 0, failed: 0 } })
    )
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
    const user = userEvent.setup({ delay: null })
    renderPage()
    await screen.findByText("数据加载失败")
    expect(screen.queryByTestId("snapshot-history")).not.toBeInTheDocument()

    mocked.getStats.mockResolvedValue(
      fixture({ kpi: { ...fixture().kpi, total: 0, success: 0, failed: 0 } })
    )
    await user.click(screen.getByRole("button", { name: "重试" }))
    await screen.findByText("所选范围内没有请求")
    expect(screen.getByTestId("snapshot-history")).toBeInTheDocument()

    await user.click(screen.getByRole("radio", { name: "自定义" }))
    fireEvent.change(screen.getByLabelText("结束时间"), { target: { value: "2000-01-01T00:00:00" } })
    expect(await screen.findByText("起始必须早于结束")).toBeInTheDocument()
    expect(screen.queryByTestId("snapshot-history")).not.toBeInTheDocument()
  })
})

describe("分析页 · 错误", () => {
  it("给出错误原文并可重试", async () => {
    mocked.getStats.mockRejectedValueOnce(new Error("网络不可达"))
    const user = userEvent.setup({ delay: null })
    renderPage()

    expect(await screen.findByText("数据加载失败")).toBeInTheDocument()
    expect(screen.getByText("网络不可达")).toBeInTheDocument()

    mocked.getStats.mockResolvedValue(fixture())
    mocked.getStats.mockClear()
    await user.click(screen.getByRole("button", { name: "重试" }))

    await waitFor(() => expect(mocked.getStats).toHaveBeenCalledTimes(1))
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
    mocked.getStats.mockResolvedValue(
      fixture({
        kpi: {
          ...fixture().kpi,
          promptTokens: 0,
          cachedTokens: 0,
          cacheHitRate: 0,
        },
      })
    )
    renderPage()

    expect(await screen.findByText("Token 趋势")).toBeInTheDocument()
    const note = screen.getByText(/输入 0 · 输出/)
    expect(note).toHaveTextContent("· —")
    expect(note).not.toHaveTextContent("0.0%")
  })

  it("混币时隐藏成本趋势图与金额，改为不可合计提示", async () => {
    mocked.getStats.mockResolvedValue(
      fixture({ kpi: { ...fixture().kpi, mixedCurrency: true } })
    )
    renderPage()

    expect(await screen.findByText("请求趋势")).toBeInTheDocument()
    expect(screen.getByText("Token 趋势")).toBeInTheDocument()
    expect(screen.queryByText("成本趋势")).not.toBeInTheDocument()
    expect(screen.queryByText(/按请求时的价格快照累计/)).not.toBeInTheDocument()
    expect(screen.queryByText(/\$0\.1200/)).not.toBeInTheDocument()
    expect(
      screen.getByText("成本包含多个币种，不可合计；请筛选为单一币种后查看")
    ).toBeInTheDocument()
  })

  it("截断时明确告知数字可能不完整", async () => {
    mocked.getStats.mockResolvedValue(fixture({ truncated: true }))
    renderPage()

    expect(await screen.findByText(/掃描已達上限|扫描已达上限/)).toBeInTheDocument()
  })

  it("下钻表带 Token 列：精确千分位，悬浮给出输入/输出构成", async () => {
    const user = userEvent.setup({ delay: null })
    renderPage()
    await screen.findByText("请求趋势")

    await user.click(screen.getByRole("radio", { name: "下钻" }))
    // fixture 的 group() 默认 totalTokens=1500、prompt=1000、completion=500
    const cell = await screen.findByTitle("输入 1,000 / 输出 500")
    expect(cell).toHaveTextContent("1,500")
  })

  it("下钻：点名称即按该值筛选，再次点击取消", async () => {
    const user = userEvent.setup({ delay: null })
    renderPage()
    await screen.findByText("请求趋势")

    await user.click(screen.getByRole("radio", { name: "下钻" }))
    const cell = await screen.findByRole("button", { name: "gpt-test" })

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

  it("筛选生效时另取一份未加筛选的切片，选项才不会自我缩水", async () => {
    mocked.getStats.mockResolvedValue(fixture())
    const user = userEvent.setup({ delay: null })
    renderPage()
    await screen.findByText("请求趋势")
    // 无筛选时只发一次请求
    expect(mocked.getStats).toHaveBeenCalledTimes(1)

    await user.click(screen.getByRole("radio", { name: "下钻" }))
    await user.click(await screen.findByRole("button", { name: "gpt-test" }))

    // 首屏无筛选的结果本身就是同窗口的 universe，可直接复用：只多取一次带筛选的切片
    await waitFor(() => expect(mocked.getStats).toHaveBeenCalledTimes(2))
    expect(queries().filter((q) => q.model === "gpt-test")).toHaveLength(1)
    expect(queries().filter((q) => q.model === undefined)).toHaveLength(1)
  })

  it("自定义范围：切过来时预填当前预设的窗口，改了就按新窗口取数", async () => {
    const user = userEvent.setup({ delay: null })
    renderPage()
    await screen.findByText("请求趋势")

    await user.click(screen.getByRole("radio", { name: "自定义" }))
    const from = screen.getByLabelText("起始时间") as HTMLInputElement
    const to = screen.getByLabelText("结束时间") as HTMLInputElement
    // 预填的是"近 24 小时"：两个端点都被截到分钟，差值仍是整 86400 秒
    expect(new Date(to.value).getTime() - new Date(from.value).getTime()).toBe(24 * 3600 * 1000)

    mocked.getStats.mockClear()
    fireEvent.change(from, { target: { value: "2026-09-28T08:00" } })
    fireEvent.change(to, { target: { value: "2026-09-29T08:00" } })

    await waitFor(() => expect(mocked.getStats).toHaveBeenCalled())
    const expected = String(Math.floor(new Date("2026-09-28T08:00").getTime() / 1000))
    expect(queries().every((q) => q.from === expected)).toBe(true)
  })

  it("自定义范围非法时不发请求，也不把已有视图清空", async () => {
    const user = userEvent.setup({ delay: null })
    renderPage()
    await screen.findByText("请求趋势")

    await user.click(screen.getByRole("radio", { name: "自定义" }))
    mocked.getStats.mockClear()
    // 把结束时间改到起始之前
    fireEvent.change(screen.getByLabelText("结束时间"), { target: { value: "2000-01-01T00:00" } })

    expect(await screen.findByText("起始必须早于结束")).toBeInTheDocument()
    expect(mocked.getStats).not.toHaveBeenCalled()
    // 正在编辑的半截输入不该把已有内容打成空白
    expect(screen.getByText("请求趋势")).toBeInTheDocument()
  })

  it("密钥筛选传 id 而不传展示名", async () => {
    const user = userEvent.setup({ delay: null })
    renderPage()
    await screen.findByText("请求趋势")

    await user.click(screen.getByRole("button", { name: "密钥" }))
    await user.click(await screen.findByRole("checkbox", { name: "dev-key" }))

    await waitFor(() => expect(queries().some((q) => q.key_id === "3")).toBe(true))
    expect(queries().every((q) => (q as { key?: string }).key === undefined)).toBe(true)
  })
})

describe("分析页 · 模型性能", () => {
  /** 三个模型：有快有慢，还有一个没有成功样本（avgTps 为 0）。 */
  function modelFixture(): StatsResult {
    return fixture({
      byModel: [
        group("fast", {
          total: 3,
          successRate: 100,
          avgTps: 50,
          maxTps: 80,
          avgFirstChunkMs: 800,
          p95FirstChunkMs: 1500,
          retries: 0,
          cost: 0.5,
          totalTokens: 2000,
        }),
        group("slow", {
          total: 2,
          successRate: 50,
          avgTps: 10,
          maxTps: 20,
          avgFirstChunkMs: 4000,
          p95FirstChunkMs: 6000,
          retries: 3,
          cost: 0.25,
          totalTokens: 1000,
        }),
        group("nosample", {
          total: 1,
          successRate: 0,
          avgTps: 0,
          maxTps: 0,
          avgFirstChunkMs: 0,
          p95FirstChunkMs: 0,
          retries: 0,
          cost: 0,
          totalTokens: 0,
        }),
      ],
    })
  }

  async function openModels() {
    const user = userEvent.setup({ delay: null })
    renderPage()
    await screen.findByText("请求趋势")
    await user.click(screen.getByRole("radio", { name: "模型性能" }))
    return user
  }

  it("默认按请求数降序，且数字沿用本页的格式化口径", async () => {
    mocked.getStats.mockResolvedValue(modelFixture())
    await openModels()

    const rows = bodyRows()
    expect(rows).toHaveLength(3)
    expect(rows[0]).toContain("fast")
    expect(rows[1]).toContain("slow")
    expect(rows[2]).toContain("nosample")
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
    mocked.getStats.mockResolvedValue(modelFixture())
    const user = await openModels()

    const tpsHead = screen.getByRole("columnheader", { name: /平均 TPS/ })
    expect(tpsHead).toHaveAttribute("aria-sort", "none")

    await user.click(within(tpsHead).getByRole("button"))
    expect(tpsHead).toHaveAttribute("aria-sort", "descending")
    expect(bodyRows()[0]).toContain("fast")

    // 再点一次 → 升序：慢的被排到前面，但 avgTps 为 0 的 nosample 仍在最后
    await user.click(within(tpsHead).getByRole("button"))
    expect(tpsHead).toHaveAttribute("aria-sort", "ascending")
    const rows = bodyRows()
    expect(rows[0]).toContain("slow")
    expect(rows[2]).toContain("nosample")
  })

  it("byModel 为空时说的是窗口内没有模型数据，而不是加载失败", async () => {
    mocked.getStats.mockResolvedValue(fixture({ byModel: [] }))
    await openModels()

    expect(await screen.findByText("所选范围内没有模型数据")).toBeInTheDocument()
    expect(screen.queryByText("数据加载失败")).not.toBeInTheDocument()
  })
})

describe("分析页 · 在同一请求名的各家提供商之间比", () => {
  /** 一行「请求名 · 提供商」。分量字段由服务端另填，展示要按它归组。
   *  JSON 契约里第一个分量仍叫 model，见 groupByRequestName 的说明。 */
  function j(requestName: string, provider: string, over: Partial<GroupStat> = {}): GroupStat {
    return group(`${requestName} · ${provider}`, { model: requestName, provider, ...over })
  }

  /**
   * alpha 走两家提供商（一快一慢），beta 只走一家。
   *
   * 合计：alpha 8 条、beta 4 条——两组的分量都不如 beta 的单行大，
   * 于是"组顺序按合计现算"与"按分量算"会给出不同的答案。
   */
  function jointFixture(): StatsResult {
    return fixture({
      byModel: [group("alpha", { total: 8 }), group("beta", { total: 4 })],
      byProvider: [group("fast-up", { total: 7 }), group("slow-up", { total: 5 })],
      byModelProvider: [
        j("alpha", "slow-up", { total: 5, avgTps: 8, cost: 1.25 }),
        j("alpha", "fast-up", { total: 3, avgTps: 60, cost: 0.5 }),
        j("beta", "fast-up", { total: 4, avgTps: 30, cost: 0.75 }),
      ],
    })
  }

  async function openDimension(name: string) {
    const user = userEvent.setup({ delay: null })
    renderPage()
    await screen.findByText("请求趋势")
    await user.click(screen.getByRole("radio", { name: "模型性能" }))
    await user.click(screen.getByRole("radio", { name }))
    return user
  }

  it("同一请求名的各家提供商挨在一起，请求名升成组头", async () => {
    mocked.getStats.mockResolvedValue(jointFixture())
    await openDimension("请求名 × 提供商")

    const rows = bodyRows()
    // 组头一行 + 该请求名的各行。alpha 的两家之间不再夹着 beta 的行
    expect(rows).toHaveLength(5)
    expect(rows[0]).toContain("alpha")
    expect(rows[1]).toContain("slow-up")
    expect(rows[2]).toContain("fast-up")
    expect(rows[3]).toContain("beta")
    expect(rows[4]).toContain("fast-up")
    // 组头是行组的表头：读屏时底下每行才会被读成"属于 alpha"
    expect(screen.getByRole("rowheader", { name: "alpha" })).toBeInTheDocument()
  })

  it("组内按列排序，但组的先后始终按请求数——第一名的请求名不换人", async () => {
    mocked.getStats.mockResolvedValue(jointFixture())
    const user = await openDimension("请求名 × 提供商")

    // 默认按请求数降序：alpha 合计 8 > beta 4，两组都不受分量影响
    expect(bodyRows()[0]).toContain("alpha")
    expect(bodyRows()[3]).toContain("beta")

    // 切到 TPS 降序：alpha 组内翻成快的在前（服务端给的是请求数序），
    // 但 alpha 这一组仍排在第一——排序键动不了组的先后
    const tpsHead = screen.getByRole("columnheader", { name: /平均 TPS/ })
    await user.click(within(tpsHead).getByRole("button"))
    expect(tpsHead).toHaveAttribute("aria-sort", "descending")

    const rows = bodyRows()
    expect(rows[0]).toContain("alpha")
    expect(rows[1]).toContain("fast-up")
    expect(rows[2]).toContain("slow-up")
    expect(rows[3]).toContain("beta")
    // 行名与读数仍是本页口径，不是原始字段
    expect(rows[1]).toContain("$0.5000")
  })

  it("切到提供商维度看的是另一份边际，首列表头跟着换", async () => {
    mocked.getStats.mockResolvedValue(jointFixture())
    await openDimension("提供商")

    expect(screen.getByRole("columnheader", { name: "提供商" })).toBeInTheDocument()
    const rows = bodyRows()
    expect(rows).toHaveLength(2)
    expect(rows[0]).toContain("fast-up")
    // 提供商维度下没有组头，行名就是提供商本身
    expect(screen.queryByRole("rowheader")).not.toBeInTheDocument()
  })

  it("该维度没有数据时，切换器留着，说的是没有数据而不是加载失败", async () => {
    // byModel 有数据、联合维度没有：旧接口或还没落地的服务端就是这样
    mocked.getStats.mockResolvedValue(fixture({ byModel: [group("alpha")] }))
    await openDimension("请求名 × 提供商")

    expect(await screen.findByText("所选范围内没有模型数据")).toBeInTheDocument()
    expect(screen.queryByText("数据加载失败")).not.toBeInTheDocument()
    // 切换器不能跟着消失，否则切进来就出不去了
    expect(screen.getByRole("radio", { name: "模型" })).toBeInTheDocument()
    expect(screen.getByRole("radio", { name: "请求名 × 提供商" })).toBeInTheDocument()
  })
})

describe("分析页 · 提供商×模型联合用量", () => {
  /** 一行「上游模型 · 提供商」。分量字段按内容装：model=上游模型，provider=提供商。 */
  function pm(model: string, provider: string, over: Partial<GroupStat> = {}): GroupStat {
    return group(`${model} · ${provider}`, { model, provider, ...over })
  }

  async function openProviderModel() {
    const user = userEvent.setup({ delay: null })
    renderPage()
    await screen.findByText("请求趋势")
    await user.click(screen.getByRole("radio", { name: "模型性能" }))
    await user.click(screen.getByRole("radio", { name: "提供商 × 模型" }))
    return user
  }

  it("同一提供商的各个上游模型挨在一起，提供商名升成组头", async () => {
    // prov-a 跑两个模型、prov-b 只跑一个：「A × B」的 A 当组头、B 当行
    mocked.getStats.mockResolvedValue(
      fixture({
        byProviderModel: [
          pm("gpt-4o", "prov-a", { total: 6, cost: 1.2 }),
          pm("gpt-4o", "prov-b", { total: 2, cost: 0.4 }),
          pm("claude-sonnet", "prov-a", { total: 4, cost: 0.8 }),
        ],
      })
    )
    await openProviderModel()

    const rows = bodyRows()
    // 组头 prov-a + 它的两个模型 + 组头 prov-b + 它的一个模型
    expect(rows).toHaveLength(5)
    expect(rows[0]).toContain("prov-a")
    expect(rows[1]).toContain("gpt-4o")
    expect(rows[2]).toContain("claude-sonnet")
    expect(rows[3]).toContain("prov-b")
    expect(rows[4]).toContain("gpt-4o")
    expect(screen.getByRole("rowheader", { name: "prov-a" })).toBeInTheDocument()
  })

  it("首列表头是模型（行那一侧），提供商维度平铺不受影响", async () => {
    mocked.getStats.mockResolvedValue(
      fixture({ byProviderModel: [pm("m1", "prov-a", { total: 3 })] })
    )
    const user = await openProviderModel()

    // 组头升去了分组行，首列装的是模型名
    expect(screen.getByRole("columnheader", { name: "模型" })).toBeInTheDocument()
    expect(screen.getByRole("rowheader", { name: "prov-a" })).toBeInTheDocument()

    // 切回提供商边际维度：仍是平铺行，没有组头
    await user.click(screen.getByRole("radio", { name: "提供商" }))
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
    await waitFor(() => expect(mocked.getStats).toHaveBeenCalledTimes(1))

    rerender(
      <MemoryRouter>
        <AnalyticsPage />
      </MemoryRouter>
    )
    // 给"依赖身份不稳导致的第二次取数"留出触发窗口
    await new Promise((resolve) => setTimeout(resolve, 30))
    expect(mocked.getStats).toHaveBeenCalledTimes(1)
  })

  it("换范围时取消上一笔，旧响应不会盖掉新结果", async () => {
    let releaseFirst: (value: StatsResult) => void = () => {}
    mocked.getStats.mockImplementationOnce(
      () =>
        new Promise<StatsResult>((resolve) => {
          releaseFirst = resolve
        })
    )
    const user = userEvent.setup({ delay: null })
    renderPage()

    await waitFor(() => expect(mocked.getStats).toHaveBeenCalledTimes(1))
    const firstSignal = mocked.getStats.mock.calls[0][1] as AbortSignal | undefined
    expect(firstSignal?.aborted).toBe(false)

    await user.click(screen.getByRole("radio", { name: "近 7 天" }))
    await waitFor(() => expect(mocked.getStats.mock.calls.length).toBeGreaterThan(1))

    // 新的取数一开始，上一笔就被掐掉——旧结果不再有机会覆盖新结果
    expect(firstSignal?.aborted).toBe(true)

    // 被掐掉的那一笔即便晚到也无效：页面不该因此变成错误态，也不该显示它的数字
    releaseFirst(fixture({ kpi: { ...fixture().kpi, total: 999 } }))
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
    try {
      renderPage()

      expect(screen.getByRole("status")).toHaveTextContent("加载中")
      // "取消"要慢过 2 秒才出现（见 busyDelayMs），用假时钟拨过去
      await act(async () => {
        await vi.advanceTimersByTimeAsync(2000)
      })
      fireEvent.click(screen.getByRole("button", { name: "取消" }))

      expect(screen.getByText("已取消加载")).toBeInTheDocument()
      expect(screen.queryByText("所选范围内没有请求")).not.toBeInTheDocument()

      mocked.getStats.mockResolvedValue(fixture())
      fireEvent.click(screen.getByRole("button", { name: "重试" }))
      await flush()
      expect(screen.getByText("请求趋势")).toBeInTheDocument()
    } finally {
      vi.useRealTimers()
    }
  })
})

describe("分析页 · 结果缓存", () => {
  it("切回刚看过的范围时先用缓存出图，不等请求", async () => {
    const user = userEvent.setup({ delay: null })
    const withTotal = (n: number) => fixture({ kpi: { ...fixture().kpi, total: n } })

    mocked.getStats.mockResolvedValueOnce(withTotal(111))
    renderPage()
    expect(await screen.findByText(/共 111 次/)).toBeInTheDocument()

    mocked.getStats.mockResolvedValueOnce(withTotal(222))
    await user.click(screen.getByRole("radio", { name: "近 30 天" }))
    expect(await screen.findByText(/共 222 次/)).toBeInTheDocument()

    // 第三次请求永远不返回：能出 111 就只可能来自缓存
    mocked.getStats.mockReturnValue(new Promise(() => {}))
    await user.click(screen.getByRole("radio", { name: "近 24 小时" }))
    expect(await screen.findByText(/共 111 次/)).toBeInTheDocument()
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
    try {
      renderPage()

      // 骨架立刻在（否则页面是空的），但长时加载那组信息还不能出现
      expect(screen.getByRole("status")).toHaveTextContent("加载中")
      expect(screen.queryByText(/正在统计/)).not.toBeInTheDocument()
      expect(screen.queryByRole("button", { name: "取消" })).not.toBeInTheDocument()

      await act(async () => {
        await vi.advanceTimersByTimeAsync(1999)
      })
      expect(screen.queryByText(/正在统计/)).not.toBeInTheDocument()
      expect(screen.queryByRole("button", { name: "取消" })).not.toBeInTheDocument()

      await act(async () => {
        await vi.advanceTimersByTimeAsync(1)
      })
      expect(screen.getByText(/正在统计/)).toBeInTheDocument()
      expect(screen.getByRole("button", { name: "取消" })).toBeInTheDocument()
    } finally {
      vi.useRealTimers()
    }
  })
})

describe("分析页 · 快照身份与 Agent 交接", () => {
  const withTotal = (n: number) => fixture({ kpi: { ...fixture().kpi, total: n } })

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

    const user = userEvent.setup({ delay: null })
    await user.click(screen.getByRole("radio", { name: "下钻" }))
    await waitFor(() =>
      expect(screen.getByTestId("agent-snapshot")).toHaveAttribute("data-view", "breakdown")
    )
    expect(mocked.getStats).toHaveBeenCalledTimes(1)
  })

  it("切换窗口刷新中隐藏快照，成功后随新结果与新身份出现", async () => {
    mocked.getStats.mockResolvedValueOnce(withTotal(111))
    let release: (value: StatsResult) => void = () => {}
    mocked.getStats.mockImplementationOnce(
      () =>
        new Promise<StatsResult>((resolve) => {
          release = resolve
        })
    )
    const user = userEvent.setup({ delay: null })
    renderPage()
    expect(await screen.findByTestId("agent-snapshot")).toHaveAttribute("data-total", "111")

    await user.click(screen.getByRole("radio", { name: "近 30 天" }))
    await waitFor(() => expect(mocked.getStats).toHaveBeenCalledTimes(2))
    expect(screen.queryByTestId("agent-snapshot")).not.toBeInTheDocument()
    // 旧图仍在刷新语义下可见，但不能被交接组件当成新窗口的快照
    expect(screen.getByText(/共 111 次/)).toBeInTheDocument()

    release(withTotal(222))
    await waitFor(() =>
      expect(screen.getByTestId("agent-snapshot")).toHaveAttribute("data-total", "222")
    )
    expect(screen.getByText(/共 222 次/)).toBeInTheDocument()
  })

  it("缓存命中先出旧图时仍在刷新，不把缓存当成当前快照", async () => {
    mocked.getStats.mockResolvedValueOnce(withTotal(111))
    renderPage()
    expect(await screen.findByTestId("agent-snapshot")).toHaveAttribute("data-total", "111")

    mocked.getStats.mockResolvedValueOnce(withTotal(222))
    const user = userEvent.setup({ delay: null })
    await user.click(screen.getByRole("radio", { name: "近 30 天" }))
    expect(await screen.findByText(/共 222 次/)).toBeInTheDocument()
    await waitFor(() =>
      expect(screen.getByTestId("agent-snapshot")).toHaveAttribute("data-total", "222")
    )

    mocked.getStats.mockReturnValue(new Promise(() => {}))
    await user.click(screen.getByRole("radio", { name: "近 24 小时" }))
    expect(await screen.findByText(/共 111 次/)).toBeInTheDocument()
    await waitFor(() =>
      expect(screen.queryByTestId("agent-snapshot")).not.toBeInTheDocument()
    )
  })

  it("自定义范围非法时不渲染快照、不发请求且保留旧图", async () => {
    renderPage()
    expect(await screen.findByTestId("agent-snapshot")).toBeInTheDocument()
    const user = userEvent.setup({ delay: null })
    await user.click(screen.getByRole("radio", { name: "自定义" }))
    // 预填范围合法，会取一次数并让快照属于自定义窗口
    expect(await screen.findByTestId("agent-snapshot")).toBeInTheDocument()

    mocked.getStats.mockClear()
    fireEvent.change(screen.getByLabelText("结束时间"), {
      target: { value: "2000-01-01T00:00" },
    })
    expect(await screen.findByText("起始必须早于结束")).toBeInTheDocument()
    expect(mocked.getStats).not.toHaveBeenCalled()
    expect(screen.getByText("请求趋势")).toBeInTheDocument()
    expect(screen.queryByTestId("agent-snapshot")).not.toBeInTheDocument()
  })

  it("进入非法范围会取消在途请求，旧响应晚到也不会让快照复活", async () => {
    renderPage()
    expect(await screen.findByTestId("agent-snapshot")).toBeInTheDocument()
    let release: (value: StatsResult) => void = () => {}
    mocked.getStats.mockImplementationOnce(
      () =>
        new Promise<StatsResult>((resolve) => {
          release = resolve
        })
    )
    const user = userEvent.setup({ delay: null })
    await user.click(screen.getByRole("radio", { name: "近 7 天" }))
    await waitFor(() => expect(mocked.getStats).toHaveBeenCalledTimes(2))
    const pendingSignal = mocked.getStats.mock.calls[1][1] as AbortSignal

    mocked.getStats.mockImplementationOnce(() => new Promise<StatsResult>(() => {}))
    await user.click(screen.getByRole("radio", { name: "自定义" }))
    fireEvent.change(screen.getByLabelText("结束时间"), {
      target: { value: "2000-01-01T00:00" },
    })
    expect(pendingSignal.aborted).toBe(true)

    release(withTotal(999))
    await waitFor(() =>
      expect(screen.queryByTestId("agent-snapshot")).not.toBeInTheDocument()
    )
    expect(screen.queryByText(/999/)).not.toBeInTheDocument()
  })

  it("刷新失败且仍是同一条件时保留旧图、注明过期并可重试", async () => {
    mocked.getStats.mockResolvedValueOnce(withTotal(111))
    renderPage()
    expect(await screen.findByTestId("agent-snapshot")).toHaveAttribute("data-total", "111")

    mocked.getStats.mockRejectedValueOnce(new Error("连接中断"))
    const user = userEvent.setup({ delay: null })
    await user.click(screen.getByRole("button", { name: "刷新" }))

    expect(await screen.findByText(/可能已过期/)).toHaveTextContent("连接中断")
    expect(screen.getByText(/共 111 次/)).toBeInTheDocument()
    expect(screen.queryByText("数据加载失败")).not.toBeInTheDocument()
    expect(screen.queryByTestId("agent-snapshot")).not.toBeInTheDocument()
    // 旧图仍可继续查看
    expect(screen.getByRole("radio", { name: "下钻" })).toBeInTheDocument()

    mocked.getStats.mockResolvedValueOnce(withTotal(222))
    await user.click(screen.getByRole("button", { name: "重试" }))
    expect(await screen.findByText(/共 222 次/)).toBeInTheDocument()
    await waitFor(() =>
      expect(screen.getByTestId("agent-snapshot")).toHaveAttribute("data-total", "222")
    )
    expect(screen.queryByText(/可能已过期/)).not.toBeInTheDocument()
  })

  it("换了条件后失败不拿旧图充当当前结果，显示错误态且不渲染快照", async () => {
    mocked.getStats.mockResolvedValueOnce(withTotal(111))
    renderPage()
    expect(await screen.findByTestId("agent-snapshot")).toBeInTheDocument()

    mocked.getStats.mockRejectedValueOnce(new Error("窗口失败"))
    const user = userEvent.setup({ delay: null })
    await user.click(screen.getByRole("radio", { name: "近 7 天" }))
    expect(await screen.findByText("数据加载失败")).toBeInTheDocument()
    expect(screen.getByText("窗口失败")).toBeInTheDocument()
    expect(screen.queryByTestId("agent-snapshot")).not.toBeInTheDocument()
    expect(screen.queryByText(/共 111 次/)).not.toBeInTheDocument()
  })

  it("取消刷新后不渲染快照，旧图仍保留", async () => {
    mocked.getStats.mockResolvedValueOnce(withTotal(111))
    renderPage()
    expect(await screen.findByTestId("agent-snapshot")).toHaveAttribute("data-total", "111")

    mocked.getStats.mockReturnValue(new Promise(() => {}))
    vi.useFakeTimers()
    try {
      fireEvent.click(screen.getByRole("button", { name: "刷新" }))
      await act(async () => {
        await vi.advanceTimersByTimeAsync(2000)
      })
      fireEvent.click(screen.getByRole("button", { name: "取消" }))
      expect(screen.getByText(/共 111 次/)).toBeInTheDocument()
      expect(screen.queryByTestId("agent-snapshot")).not.toBeInTheDocument()
      expect(screen.queryByText(/可能已过期/)).not.toBeInTheDocument()
    } finally {
      vi.useRealTimers()
    }
  })
})

describe("分析页 · 请求预算与缓存", () => {
  const withTotal = (n: number) => fixture({ kpi: { ...fixture().kpi, total: n } })

  it("同一窗口连续筛选复用 universe；换窗口与手动刷新会更新", async () => {
    mocked.getStats.mockResolvedValue(fixture())
    const user = userEvent.setup({ delay: null })
    renderPage()
    await screen.findByText("请求趋势")
    expect(mocked.getStats).toHaveBeenCalledTimes(1)

    await user.click(screen.getByRole("radio", { name: "下钻" }))
    await user.click(await screen.findByRole("button", { name: "gpt-test" }))
    await waitFor(() => expect(mocked.getStats).toHaveBeenCalledTimes(2))
    expect(queries().filter((q) => q.model === "gpt-test")).toHaveLength(1)
    expect(queries().filter((q) => q.model === undefined)).toHaveLength(1)

    await user.click(screen.getByRole("button", { name: "提供商" }))
    await user.click(await screen.findByRole("checkbox", { name: "prov-a" }))
    await waitFor(() => expect(mocked.getStats).toHaveBeenCalledTimes(3))
    expect(queries().filter((q) => q.model === undefined)).toHaveLength(1)

    await user.click(screen.getByRole("radio", { name: "近 7 天" }))
    await waitFor(() => expect(mocked.getStats).toHaveBeenCalledTimes(5))
    expect(queries().filter((q) => q.model === undefined)).toHaveLength(2)

    await user.click(screen.getByRole("button", { name: "刷新" }))
    await waitFor(() => expect(mocked.getStats).toHaveBeenCalledTimes(7))
    expect(queries().filter((q) => q.model === undefined)).toHaveLength(3)
  })

  it("同窗口 universe 超过缓存 TTL 后不复用旧数据", async () => {
    let clock = 1_700_000_000_000
    const nowSpy = vi.spyOn(Date, "now").mockImplementation(() => clock)
    try {
      mocked.getStats.mockResolvedValue(fixture())
      const user = userEvent.setup({ delay: null })
      renderPage()
      expect(await screen.findByTestId("agent-snapshot")).toHaveAttribute("data-total", "10")

      clock += ANALYTICS_CACHE_TTL_MS + 1
      await user.click(screen.getByRole("radio", { name: "下钻" }))
      await user.click(await screen.findByRole("button", { name: "gpt-test" }))
      await waitFor(() => expect(mocked.getStats).toHaveBeenCalledTimes(3))
      expect(queries().filter((q) => q.model === "gpt-test")).toHaveLength(1)
      expect(queries().filter((q) => q.model === undefined)).toHaveLength(2)
    } finally {
      nowSpy.mockRestore()
    }
  })

  it("选项切片请求失败只降级，不遮挡主数据也不进入错误态", async () => {
    mocked.getStats.mockResolvedValueOnce(withTotal(111))
    mocked.getStats.mockResolvedValueOnce(withTotal(222))
    const user = userEvent.setup({ delay: null })
    renderPage()
    expect(await screen.findByTestId("agent-snapshot")).toHaveAttribute("data-total", "111")

    await user.click(screen.getByRole("radio", { name: "下钻" }))
    await user.click(await screen.findByRole("button", { name: "gpt-test" }))
    await waitFor(() =>
      expect(screen.getByTestId("agent-snapshot")).toHaveAttribute("data-total", "222")
    )

    mocked.getStats.mockImplementation((q) =>
      q?.model === "gpt-test"
        ? Promise.resolve(withTotal(333))
        : Promise.reject(new Error("选项请求失败"))
    )
    await user.click(screen.getByRole("radio", { name: "近 7 天" }))
    await waitFor(() => expect(mocked.getStats).toHaveBeenCalledTimes(4))
    await waitFor(() =>
      expect(screen.getByTestId("agent-snapshot")).toHaveAttribute("data-total", "333")
    )
    await user.click(screen.getByRole("radio", { name: "趋势" }))
    expect(await screen.findByText(/共 333 次/)).toBeInTheDocument()
    expect(screen.queryByText("数据加载失败")).not.toBeInTheDocument()
    expect(screen.queryByText(/可能已过期/)).not.toBeInTheDocument()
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
  const withTotal = (n: number) => fixture({ kpi: { ...fixture().kpi, total: n } })

  async function startSlowUniverse() {
    mocked.getStats.mockResolvedValueOnce(withTotal(111))
    mocked.getStats.mockResolvedValueOnce(withTotal(222))
    const user = userEvent.setup({ delay: null })
    const view = renderPage()
    expect(await screen.findByTestId("agent-snapshot")).toHaveAttribute("data-total", "111")

    // 用状态筛选保证主数据带筛选，而选项切片仍是不带筛选的请求
    await user.click(screen.getByRole("button", { name: "状态" }))
    await user.click(await screen.findByRole("checkbox", { name: "成功" }))
    await waitFor(() =>
      expect(screen.getByTestId("agent-snapshot")).toHaveAttribute("data-total", "222")
    )

    let releaseUniverse: (value: StatsResult) => void = () => {}
    let universeSignal: AbortSignal | undefined
    mocked.getStats.mockImplementation((q, signal) => {
      if (q?.status === "success") return Promise.resolve(withTotal(333))
      universeSignal = signal
      return new Promise<StatsResult>((resolve) => {
        releaseUniverse = resolve
      })
    })
    await user.click(screen.getByRole("radio", { name: "近 7 天" }))
    await waitFor(() =>
      expect(screen.getByTestId("agent-snapshot")).toHaveAttribute("data-total", "333")
    )
    const firstRelease = releaseUniverse
    const firstSignal = universeSignal
    return {
      user,
      view,
      release: firstRelease,
      signal: () => firstSignal,
    }
  }

  it("慢选项不阻塞主数据，迟到结果只补全同一快照的选项", async () => {
    const slow = await startSlowUniverse()
    expect(mocked.getStats).toHaveBeenCalledTimes(4)
    expect(slow.signal()?.aborted).toBe(false)
    // 选项请求还没回来，主视图与交接快照已经可用
    expect(screen.getByText(/共 333 次/)).toBeInTheDocument()
    expect(screen.getByTestId("agent-snapshot")).toHaveAttribute("data-total", "333")

    slow.release(fixture({ byProvider: [group("late-provider")] }))
    await slow.user.click(screen.getByRole("button", { name: "提供商" }))
    expect(await screen.findByRole("checkbox", { name: "late-provider" })).toBeInTheDocument()
    expect(screen.getByTestId("agent-snapshot")).toHaveAttribute("data-total", "333")
  })

  it("慢选项未归时切换查询会取消它，晚到结果不污染新快照", async () => {
    const slow = await startSlowUniverse()
    const oldSignal = slow.signal()
    expect(oldSignal?.aborted).toBe(false)

    await slow.user.click(screen.getByRole("radio", { name: "近 30 天" }))
    await waitFor(() => expect(oldSignal?.aborted).toBe(true))

    slow.release(fixture({ byProvider: [group("stale-provider")] }))
    await slow.user.click(screen.getByRole("button", { name: "提供商" }))
    expect(await screen.findByRole("checkbox", { name: "prov-a" })).toBeInTheDocument()
    expect(screen.queryByRole("checkbox", { name: "stale-provider" })).not.toBeInTheDocument()
  })

  it("慢选项未归时卸载页面会取消它，迟到结果不再落屏", async () => {
    const slow = await startSlowUniverse()
    const oldSignal = slow.signal()
    expect(oldSignal?.aborted).toBe(false)

    slow.view.unmount()
    expect(oldSignal?.aborted).toBe(true)
    slow.release(fixture({ byProvider: [group("late-provider")] }))
    await new Promise((resolve) => setTimeout(resolve, 20))
  })
})

describe("分析页 · 空闲缓存清理", () => {
  const withTotal = (n: number) => fixture({ kpi: { ...fixture().kpi, total: n } })

  it("空闲超过 TTL 后清空缓存，不轮询且不会命中旧缓存", async () => {
    vi.useFakeTimers()
    try {
      mocked.getStats.mockResolvedValueOnce(withTotal(111))
      const view = renderPage()
      await flush()
      expect(screen.getByTestId("agent-snapshot")).toHaveAttribute("data-total", "111")

      mocked.getStats.mockResolvedValueOnce(withTotal(222))
      fireEvent.click(screen.getByRole("radio", { name: "近 30 天" }))
      await flush()
      expect(screen.getByTestId("agent-snapshot")).toHaveAttribute("data-total", "222")

      // 取数结束后只留一个空闲清理 timer；到 TTL 触发后归零，不会轮询
      expect(vi.getTimerCount()).toBe(1)
      await act(async () => {
        vi.advanceTimersByTime(ANALYTICS_CACHE_TTL_MS)
      })
      expect(vi.getTimerCount()).toBe(0)
      await act(async () => {
        vi.advanceTimersByTime(ANALYTICS_CACHE_TTL_MS * 3)
      })
      expect(vi.getTimerCount()).toBe(0)
      expect(mocked.getStats).toHaveBeenCalledTimes(2)

      // 缓存已清：切回 24h 时不能立即拿旧 111 上屏
      mocked.getStats.mockReturnValue(new Promise(() => {}))
      fireEvent.click(screen.getByRole("radio", { name: "近 24 小时" }))
      await flush()
      expect(mocked.getStats).toHaveBeenCalledTimes(3)
      expect(screen.getByText(/共 222 次/)).toBeInTheDocument()
      expect(screen.queryByText(/共 111 次/)).not.toBeInTheDocument()
      expect(screen.queryByTestId("agent-snapshot")).not.toBeInTheDocument()
      view.unmount()
    } finally {
      vi.useRealTimers()
    }
  })

  it("卸载页面时清除空闲清理 timer", async () => {
    vi.useFakeTimers()
    try {
      mocked.getStats.mockResolvedValueOnce(withTotal(111))
      const view = renderPage()
      await flush()
      expect(screen.getByTestId("agent-snapshot")).toHaveAttribute("data-total", "111")
      expect(vi.getTimerCount()).toBe(1)
      view.unmount()
      expect(vi.getTimerCount()).toBe(0)
    } finally {
      vi.useRealTimers()
    }
  })
})

describe("分析页 · 路由状态与日志交接", () => {
  const FILTER = {
    provider: ["prov-a"], model: ["gpt-test"], key: ["3"], name: ["dev"],
    ua: ["curl/8.0"], status: ["error"],
  }
  const EMPTY = { provider: [], model: [], key: [], name: [], ua: [], status: [] }

  it("从路由状态初始化固定范围、筛选与视图，并保留自定义输入的秒", async () => {
    const from = new Date(2026, 8, 28, 8, 0, 5).getTime()
    const to = new Date(2026, 8, 28, 9, 7, 9).getTime()
    const state = {
      analysis: { range: { from, to }, filter: FILTER, view: "errors", granularity: "1h" },
    }
    mocked.getStats.mockResolvedValue(fixture({ range: { from, to } }))
    render(
      <MemoryRouter initialEntries={[{ pathname: "/analytics", state }]}>
        <AnalyticsPage />
      </MemoryRouter>
    )

    expect(await screen.findByText("失败分类")).toBeInTheDocument()
    const fromInput = screen.getByLabelText("起始时间") as HTMLInputElement
    const toInput = screen.getByLabelText("结束时间") as HTMLInputElement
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
    const statsRange = { from: 1_760_123_456_789, to: 1_760_127_000_000 }
    const state = {
      analysis: {
        range: { from: 1_760_000_000_123, to: 1_760_003_600_456 },
        filter: { ...FILTER, status: ["error"] },
        view: "trend",
        granularity: "auto",
      },
    }
    mocked.getStats.mockResolvedValue(fixture({ range: statsRange }))
    const user = userEvent.setup({ delay: null })
    render(
      <MemoryRouter initialEntries={[{ pathname: "/analytics", state }]}>
        <Routes>
          <Route path="/analytics" element={<AnalyticsPage />} />
          <Route path="/logs" element={<LogsProbe />} />
        </Routes>
      </MemoryRouter>
    )

    await user.click(await screen.findByRole("button", { name: "查看对应日志" }))
    const logs = await screen.findByTestId("logs-probe")
    expect(JSON.parse(logs.getAttribute("data-state") ?? "null")).toEqual({
      analysis: {
        range: statsRange,
        filter: { ...FILTER, status: ["error"] },
        view: "trend",
        granularity: "auto",
      },
    })
  })

  it("错误视图冲突时阻止跳转，跳转始终传原筛选", async () => {
    const range = { from: 1_760_000_000_000, to: 1_760_000_100_000 }
    mocked.getStats.mockResolvedValue(fixture({ range }))
    const allowed = render(
      <MemoryRouter initialEntries={[{
        pathname: "/analytics",
        state: {
          analysis: {
            range, filter: { ...EMPTY, provider: ["prov-a"] }, view: "errors", granularity: "auto",
          },
        },
      }]}>
        <AnalyticsPage />
        <LocationProbe />
      </MemoryRouter>
    )
    const user = userEvent.setup({ delay: null })
    const allowedButton = await screen.findByRole("button", { name: "查看对应日志" })
    await waitFor(() => expect(allowedButton).toBeEnabled())
    await user.click(allowedButton)
    const allowedProbe = screen.getByTestId("location-probe")
    expect(allowedProbe).toHaveAttribute("data-path", "/logs")
    const allowedState = JSON.parse(allowedProbe.getAttribute("data-state") ?? "null")
    expect(allowedState.analysis.filter).toEqual({
      provider: ["prov-a"], model: [], key: [], name: [], ua: [], status: [],
    })
    allowed.unmount()

    mocked.getStats.mockClear()
    render(
      <MemoryRouter initialEntries={[{
        pathname: "/analytics",
        state: {
          analysis: {
            range, filter: { ...EMPTY, provider: ["prov-a"], status: ["success"] },
            view: "errors", granularity: "auto",
          },
        },
      }]}>
        <AnalyticsPage />
        <LocationProbe />
      </MemoryRouter>
    )
    const blockedButton = await screen.findByRole("button", { name: "查看对应日志" })
    await waitFor(() => expect(blockedButton).toBeDisabled())
    expect(screen.getByText("当前状态筛选不含错误，无法转到错误日志")).toBeInTheDocument()
    await user.click(blockedButton)
    const blockedProbe = screen.getByTestId("location-probe")
    expect(blockedProbe).toHaveAttribute("data-path", "/analytics")
    expect(JSON.parse(blockedProbe.getAttribute("data-state") ?? "null").analysis.filter.status)
      .toEqual(["success"])
  })

  it("去日志后浏览器后退恢复当时筛选视图，同步 history state 不触发重复取数", async () => {
    const statsRange = { from: 1_760_123_456_789, to: 1_760_127_000_000 }
    mocked.getStats.mockResolvedValue(fixture({ range: statsRange }))
    const user = userEvent.setup({ delay: null })
    render(
      <MemoryRouter initialEntries={["/analytics"]}>
        <Routes>
          <Route path="/analytics" element={<AnalyticsPage />} />
          <Route path="/logs" element={<LogsProbe />} />
        </Routes>
      </MemoryRouter>
    )

    expect(await screen.findByTestId("agent-snapshot")).toBeInTheDocument()
    expect(mocked.getStats).toHaveBeenCalledTimes(1)

    await user.click(screen.getByRole("button", { name: "提供商" }))
    await user.click(await screen.findByRole("checkbox", { name: "prov-a" }))
    await waitFor(() => expect(mocked.getStats).toHaveBeenCalledTimes(2))

    await user.click(screen.getByRole("radio", { name: "错误" }))
    expect(await screen.findByText("失败分类")).toBeInTheDocument()
    await new Promise((resolve) => setTimeout(resolve, 20))
    expect(mocked.getStats).toHaveBeenCalledTimes(2)

    await user.click(await screen.findByRole("button", { name: "查看对应日志" }))
    const logs = await screen.findByTestId("logs-probe")
    const logState = JSON.parse(logs.getAttribute("data-state") ?? "null")
    expect(logState.analysis).toEqual({
      range: statsRange,
      filter: { provider: ["prov-a"], model: [], key: [], name: [], ua: [], status: [] },
      view: "errors",
      granularity: "auto",
    })

    await user.click(screen.getByRole("button", { name: "back" }))
    expect(await screen.findByTestId("agent-snapshot")).toBeInTheDocument()
    await waitFor(() =>
      expect(screen.getByRole("radio", { name: "错误" })).toHaveAttribute("aria-checked", "true")
    )
    expect(await screen.findByText("失败分类")).toBeInTheDocument()
    await waitFor(() => expect(mocked.getStats).toHaveBeenCalledTimes(4))
    const expectedFrom = String(Math.floor(statsRange.from / 1000))
    const expectedTo = String(Math.floor(statsRange.to / 1000))
    await waitFor(() => expect(queries().some((q) =>
      q.provider === "prov-a" && q.from === expectedFrom && q.to === expectedTo
    )).toBe(true))
    await new Promise((resolve) => setTimeout(resolve, 20))
    expect(mocked.getStats).toHaveBeenCalledTimes(4)
  })
})

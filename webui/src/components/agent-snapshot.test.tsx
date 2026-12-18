import { render, screen, waitFor } from "@testing-library/react"
import { userEvent } from "@testing-library/user-event"
import { beforeEach, describe, expect, it, vi } from "vitest"

import { AgentSnapshot } from "@/components/agent-snapshot"
import { getStats, type GroupStat, type StatsResult } from "@/lib/api"
import type { AnalyticsFilter } from "@/lib/analytics"
import { copyToClipboard } from "@/lib/utils"

vi.mock("@/lib/api", () => ({ getStats: vi.fn() }))
vi.mock("@/components/snapshot-history", () => ({
  SnapshotHistory: () => <div data-testid="snapshot-history" />,
}))
vi.mock("@/lib/utils", async (importOriginal) => {
  const actual = await importOriginal<typeof import("@/lib/utils")>()
  return { ...actual, copyToClipboard: vi.fn() }
})

const mockedGetStats = vi.mocked(getStats)
const mockedCopy = vi.mocked(copyToClipboard)
const RANGE = { from: 1_759_996_400_000, to: 1_760_000_000_000 }
const PREV_RANGE = { from: 1_759_992_800_000, to: 1_759_996_400_000 }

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
    p95FirstChunkMs: 1500,
    avgProxyMs: 1500,
    retries: 2,
    cost: 0.12,
    ...over,
  }
}

function fixture(over: Partial<StatsResult> = {}): StatsResult {
  return {
    generatedAt: RANGE.to,
    bucketMs: 30 * 60 * 1000,
    truncated: false,
    range: RANGE,
    kpi: {
      total: 10, success: 9, failed: 1, running: 0, finished: 10, successRate: 90,
      promptTokens: 1000, completionTokens: 500, totalTokens: 1500, cachedTokens: 250,
      cacheHitRate: 25, cost: 0.12, currency: "USD", totalRetries: 2, avgRetries: 0.2,
    },
    trend: [],
    byModel: [group("SECRET_MODEL")],
    byModelProvider: [],
    byProviderModel: [],
    byProvider: [
      group("SECRET_PROVIDER_ALPHA", { total: 10, totalTokens: 1500 }),
      group("SECRET_PROVIDER_BETA", { total: 5, totalTokens: 500 }),
    ],
    byKey: [group("SECRET_KEY")],
    byName: [group("SECRET_NAME")],
    byUa: [group("SECRET_UA")],
    errors: [{
      type: "SECRET_ERROR_TYPE", code: "SECRET_ERROR_CODE", count: 1,
      providers: [{ name: "SECRET_ERROR_PROVIDER", count: 1 }],
      models: [{ name: "SECRET_ERROR_MODEL", count: 1 }],
      samples: [{ id: 1, createdAt: RANGE.from, error: "SECRET_RAW_ERROR" }],
    }],
    errorTrend: [],
    latency: {
      firstChunk: { p50: 1.5, p90: 2, p95: 3, p99: 4, avg: 1.5, max: 5 },
      tps: { p50: 40, p90: 60, p95: 70, p99: 88, avg: 42, max: 88 },
      proxyMs: { p50: 1400, p90: 1800, p95: 2000, p99: 2400, avg: 1500, max: 2500 },
    },
    topTps: [{
      id: 1, createdAt: RANGE.from, model: "SECRET_TOP_MODEL", provider: "SECRET_TOP_PROVIDER",
      keyName: "SECRET_TOP_KEY", tps: 88, firstChunkMs: 900, completionTokens: 500,
      promptTokens: 1000, retry: 0,
    }],
    slowest: [],
    recentErrors: [{
      id: 2, createdAt: RANGE.from, model: "SECRET_RECENT_MODEL", provider: "SECRET_RECENT_PROVIDER",
      keyName: "SECRET_RECENT_KEY", tps: 0, firstChunkMs: 0, completionTokens: 0,
      promptTokens: 0, error: "SECRET_RECENT_ERROR", retry: 0,
    }],
    ...over,
  }
}

const filter: AnalyticsFilter = {
  provider: ["SECRET_FILTER_PROVIDER"],
  model: ["SECRET_FILTER_MODEL"],
  key: ["SECRET_FILTER_KEY"],
  name: [],
  ua: [],
  status: ["error"],
}

const SECRETS = [
  "SECRET_PROVIDER_ALPHA", "SECRET_PROVIDER_BETA", "SECRET_MODEL", "SECRET_KEY", "SECRET_NAME",
  "SECRET_UA", "SECRET_ERROR_TYPE", "SECRET_ERROR_CODE", "SECRET_ERROR_PROVIDER",
  "SECRET_ERROR_MODEL", "SECRET_RAW_ERROR", "SECRET_TOP_MODEL", "SECRET_TOP_PROVIDER",
  "SECRET_TOP_KEY", "SECRET_RECENT_MODEL", "SECRET_RECENT_PROVIDER", "SECRET_RECENT_KEY",
  "SECRET_RECENT_ERROR", "SECRET_FILTER_PROVIDER", "SECRET_FILTER_MODEL", "SECRET_FILTER_KEY",
  "SECRET_VIEW",
]

beforeEach(async () => {
  mockedGetStats.mockReset()
  mockedCopy.mockReset().mockResolvedValue(undefined)
  const i18n = (await import("@/i18n")).default
  await i18n.changeLanguage("zh-CN")
})

async function openDetails(user: ReturnType<typeof userEvent.setup>) {
  await user.click(screen.getByRole("button", { name: "详情" }))
}

describe("AgentSnapshot", () => {
  it("renders a safe whitelisted snapshot without making any request", async () => {
    const user = userEvent.setup()
    render(<AgentSnapshot stats={fixture({ truncated: true })} filter={filter} view="SECRET_VIEW" />)

    expect(mockedGetStats).not.toHaveBeenCalled()
    const header = document.body.textContent ?? ""
    expect(header).toContain("Agent 快照")
    expect(header).toContain("已截断")
    for (const secret of SECRETS) expect(header).not.toContain(secret)

    await openDetails(user)
    const text = document.body.textContent ?? ""
    for (const label of [
      "筛选维度计数", "关键数据", "口径", "注意事项", "匿名供应商分组", "供应商 1", "供应商 2",
    ]) expect(text).toContain(label)
    expect(text).toContain("3000")
    for (const secret of SECRETS) expect(text).not.toContain(secret)

    await user.click(screen.getByRole("button", { name: "复制 Markdown" }))
    await waitFor(() => expect(mockedCopy).toHaveBeenCalledTimes(1))
    const markdown = mockedCopy.mock.calls[0][0]
    for (const label of ["# Agent 快照", "筛选维度计数", "关键数据", "口径", "注意事项", "供应商 1"]) {
      expect(markdown).toContain(label)
    }
    expect(markdown).toContain("首包 P95: 3000")
    expect(markdown).toContain("注意事项")
    expect(markdown).toContain("统计扫描已达上限，数字可能不完整。")
    expect(markdown).toContain("成功率 = 成功 /（成功 + 失败）")
    expect(markdown).toContain("延迟统一使用毫秒（ms）")
    expect(markdown).toContain("样本超过 1024 时可能为采样估计")
    expect(markdown).not.toContain("agentSnapshot.")
    expect(markdown.length).toBeLessThanOrEqual(8000)
    for (const secret of SECRETS) expect(markdown).not.toContain(secret)

    await user.click(screen.getByRole("button", { name: "预览" }))
    const preview = screen.getByLabelText("Markdown 预览")
    expect(preview).toHaveTextContent("# Agent 快照")
    expect(preview).toHaveTextContent("注意事项")
    expect(preview).toHaveTextContent("成功率 = 成功 /（成功 + 失败）")
    expect(preview.textContent).not.toContain("agentSnapshot.")

    await user.click(screen.getByRole("button", { name: "复制 JSON" }))
    await waitFor(() => expect(mockedCopy).toHaveBeenCalledTimes(2))
    const json = mockedCopy.mock.calls[1][0]
    expect(json.length).toBeLessThanOrEqual(8000)
    const parsed = JSON.parse(json)
    expect(parsed.view).toBe("other")
    expect(parsed.truncated).toBe(true)
    expect(parsed.filter).toMatchObject({ provider: 1, model: 1, key: 1 })
    expect(parsed.keyData.firstChunkMs.p95).toBe(3000)
    for (const secret of SECRETS) expect(json).not.toContain(secret)
  })

  it("shows unknown rates and omits total cost for mixed currencies", async () => {
    const stats = fixture({
      kpi: {
        ...fixture().kpi,
        total: 5, success: 0, failed: 0, finished: 0, running: 5, successRate: 0,
        promptTokens: 0, cachedTokens: 0, cacheHitRate: 0, cost: 987654.321, mixedCurrency: true,
      } as StatsResult["kpi"],
      byProvider: [group("SECRET_PROVIDER_ALPHA", { total: 5, success: 0, error: 0, prompt: 0, cached: 0 })],
    })
    const user = userEvent.setup()
    render(<AgentSnapshot stats={stats} filter={filter} view="trend" />)
    await openDetails(user)

    const text = document.body.textContent ?? ""
    expect(text).toContain("未知")
    expect(text).not.toContain("987654")
    expect(text).not.toContain("0.0%")
    expect(text).toContain("混币，不输出总价")
    expect(text).toContain("存在多种币种，已省略总价。")
    expect(text).toContain("没有已完成请求，成功率未知。")
    expect(text).toContain("没有输入 Token，缓存命中率未知。")

    await user.click(screen.getByRole("button", { name: "复制 JSON" }))
    await waitFor(() => expect(mockedCopy).toHaveBeenCalledTimes(1))
    const parsed = JSON.parse(mockedCopy.mock.calls[0][0])
    expect(parsed.keyData.mixedCurrency).toBe(true)
    expect(parsed.keyData.cost).toBeNull()
    expect(parsed.keyData.successRate).toBeNull()
    expect(parsed.keyData.cacheHitRate).toBeNull()
    expect(parsed.providerGroups[0].cost).toBeNull()
    expect(mockedCopy.mock.calls[0][0]).not.toContain("987654")
  })

  it("loads the previous equal-length period only on click and keeps aliases stable across rank swaps", async () => {
    const current = fixture({
      byProvider: [
        group("A", { total: 100, success: 90, error: 10, totalTokens: 1000 }),
        group("B", { total: 50, success: 50, error: 0, totalTokens: 500 }),
      ],
    })
    const previous = fixture({
      range: PREV_RANGE,
      truncated: true,
      byProvider: [
        group("B", { total: 200, success: 180, error: 20, totalTokens: 5000 }),
        group("A", { total: 10, success: 5, error: 5, totalTokens: 100 }),
      ],
    })
    mockedGetStats.mockResolvedValue(previous)
    const user = userEvent.setup()
    render(<AgentSnapshot stats={current} filter={filter} view="trend" />)
    expect(mockedGetStats).not.toHaveBeenCalled()

    await user.click(screen.getByRole("button", { name: "对比上一周期" }))
    await waitFor(() => expect(mockedGetStats).toHaveBeenCalledTimes(1))
    expect(mockedGetStats.mock.calls[0][0]).toMatchObject({
      from: "1759992800", to: "1759996400",
      provider: "SECRET_FILTER_PROVIDER", model: "SECRET_FILTER_MODEL", key_id: "SECRET_FILTER_KEY",
      status: "error",
    })
    expect(mockedGetStats.mock.calls[0][1]).toBeInstanceOf(AbortSignal)
    expect(await screen.findByText("上一周期数据已截断，对比数字可能不完整。")).toBeInTheDocument()

    await openDetails(user)
    const text = document.body.textContent ?? ""
    expect(text).toContain("上一周期匿名供应商分组")
    expect(text).toContain("供应商 1")
    for (const secret of SECRETS) expect(text).not.toContain(secret)

    await user.click(screen.getByRole("button", { name: "复制 JSON" }))
    await waitFor(() => expect(mockedCopy).toHaveBeenCalledTimes(1))
    const parsed = JSON.parse(mockedCopy.mock.calls[0][0])
    expect(parsed.previous.status).toBe("ready")
    expect(parsed.previous.truncated).toBe(true)
    const currentA = parsed.providerGroups.find((item: { total: number }) => item.total === 100)
    const previousA = parsed.previous.providerGroups.find((item: { total: number }) => item.total === 10)
    expect(currentA).toMatchObject({ finished: 100, failed: 10 })
    expect(previousA).toMatchObject({ finished: 10, failed: 5 })
    expect(currentA.id).toBe(previousA.id)
    const currentB = parsed.providerGroups.find((item: { total: number }) => item.total === 50)
    const previousB = parsed.previous.providerGroups.find((item: { total: number }) => item.total === 200)
    expect(currentB.id).toBe(previousB.id)
    expect(currentB.id).not.toBe(currentA.id)
    expect(mockedCopy.mock.calls[0][0]).not.toContain("SECRET_FILTER_PROVIDER")
  })

  it("renders collapsible anonymous contributions and snapshot history after previous load", async () => {
    const current = fixture({
      kpi: { ...fixture().kpi, total: 1000, success: 915, failed: 85 },
      byProvider: [
        group("SECRET_A", { total: 800, success: 720, error: 80, totalTokens: 8000, cost: 0.8 }),
        group("SECRET_B", { total: 200, success: 198, error: 2, totalTokens: 2000, cost: 0.2 }),
      ],
    })
    const previous = fixture({
      range: PREV_RANGE,
      kpi: { ...fixture().kpi, total: 1000, success: 972, failed: 28 },
      byProvider: [
        group("SECRET_B", { total: 800, success: 792, error: 8, totalTokens: 8000, cost: 0.8 }),
        group("SECRET_A", { total: 200, success: 180, error: 20, totalTokens: 2000, cost: 0.2 }),
      ],
    })
    mockedGetStats.mockResolvedValue(previous)
    const user = userEvent.setup()
    render(
      <AgentSnapshot
        stats={current}
        filter={{ ...filter, status: ["success", "error"] }}
        view="trend"
      />
    )

    await user.click(screen.getByRole("button", { name: "对比上一周期" }))
    await waitFor(() => expect(mockedGetStats).toHaveBeenCalledTimes(1))
    await waitFor(() => expect(screen.queryByText("尚未加载上一周期（不会自动发起请求）")).not.toBeInTheDocument())
    await openDetails(user)
    expect(screen.getByTestId("snapshot-history")).toBeInTheDocument()

    await user.click(screen.getByText("上一期增长贡献"))
    const text = document.body.textContent ?? ""
    for (const label of ["上一期增长贡献", "失败次数", "Token", "同币成本", "供应商 1", "流量", "失败率变化影响", "其他（差额）"]) {
      expect(text).toContain(label)
    }
    for (const secret of SECRETS) expect(text).not.toContain(secret)

    await user.click(screen.getByRole("button", { name: "复制 Markdown" }))
    await waitFor(() => expect(mockedCopy).toHaveBeenCalledTimes(1))
    const markdown = mockedCopy.mock.calls[0][0]
    expect(markdown).toContain("上一期增长贡献")
    expect(markdown).toContain("其他（差额）")
    expect(markdown).toContain("流量")
    expect(markdown).not.toContain("SECRET_")

    await user.click(screen.getByRole("button", { name: "复制 JSON" }))
    await waitFor(() => expect(mockedCopy).toHaveBeenCalledTimes(2))
    const parsed = JSON.parse(mockedCopy.mock.calls[1][0])
    expect(parsed.contributions.failed).toMatchObject({ reason: null, totalDelta: 57, otherDelta: 3 })
    expect(parsed.contributions.failed.increases[0]).toMatchObject({ aliasIndex: 1, delta: 60, traffic: 60, rate: 0 })
    expect(mockedCopy.mock.calls[1][0]).not.toContain("SECRET_")
  })

  it("notes missing failure denominators when the status filter is incomplete", async () => {
    const current = fixture({
      kpi: { ...fixture().kpi, total: 20, success: 0, failed: 20, finished: 20 },
      byProvider: [group("SECRET_A", { total: 20, success: 0, error: 20 })],
    })
    const previous = fixture({
      range: PREV_RANGE,
      kpi: { ...fixture().kpi, total: 10, success: 0, failed: 10, finished: 10 },
      byProvider: [group("SECRET_A", { total: 10, success: 0, error: 10 })],
    })
    mockedGetStats.mockResolvedValue(previous)
    const user = userEvent.setup()
    render(<AgentSnapshot stats={current} filter={filter} view="trend" />)

    await user.click(screen.getByRole("button", { name: "对比上一周期" }))
    await waitFor(() => expect(mockedGetStats).toHaveBeenCalledTimes(1))
    await waitFor(() => expect(screen.queryByText("尚未加载上一周期（不会自动发起请求）")).not.toBeInTheDocument())
    await openDetails(user)
    await user.click(screen.getByText("上一期增长贡献"))
    expect(document.body.textContent).toContain("分母缺失")

    await user.click(screen.getByRole("button", { name: "复制 JSON" }))
    await waitFor(() => expect(mockedCopy).toHaveBeenCalledTimes(1))
    const parsed = JSON.parse(mockedCopy.mock.calls[0][0])
    expect(parsed.contributions.failedSplitReason).toBe("status_filter")
    expect(parsed.contributions.failed.increases[0]).toMatchObject({
      aliasIndex: 1, delta: 10, traffic: null, rate: null, rateDelta: null,
    })
  })

  it("handles previous-period failure without leaking the raw error and retries", async () => {
    mockedGetStats
      .mockRejectedValueOnce(new Error("SECRET_RAW_FAILURE"))
      .mockResolvedValueOnce(fixture({ range: PREV_RANGE }))
    const user = userEvent.setup()
    render(<AgentSnapshot stats={fixture()} filter={filter} view="trend" />)

    await user.click(screen.getByRole("button", { name: "对比上一周期" }))
    expect(await screen.findByRole("alert")).toHaveTextContent("上一周期加载失败")
    expect(document.body.textContent).not.toContain("SECRET_RAW_FAILURE")

    await user.click(screen.getByRole("button", { name: "复制 JSON" }))
    await waitFor(() => expect(mockedCopy).toHaveBeenCalledTimes(1))
    expect(JSON.parse(mockedCopy.mock.calls[0][0]).previous.status).toBe("failed")
    expect(mockedCopy.mock.calls[0][0]).not.toContain("SECRET_RAW_FAILURE")

    await user.click(screen.getByRole("button", { name: "重试" }))
    await waitFor(() => expect(mockedGetStats).toHaveBeenCalledTimes(2))
    await openDetails(user)
    expect(await screen.findByText(/上一周期匿名供应商分组 · 共 2 组/)).toBeInTheDocument()
  })

  it("supports explicit cancel and ignores an in-flight result after cancel", async () => {
    let resolvePrevious: (value: StatsResult) => void = () => {}
    mockedGetStats.mockImplementationOnce(
      () => new Promise<StatsResult>((resolve) => { resolvePrevious = resolve })
    )
    const user = userEvent.setup()
    render(<AgentSnapshot stats={fixture()} filter={filter} view="trend" />)

    await user.click(screen.getByRole("button", { name: "对比上一周期" }))
    expect(await screen.findByRole("status")).toHaveTextContent("正在加载上一周期")
    const signal = mockedGetStats.mock.calls[0][1] as AbortSignal
    expect(signal.aborted).toBe(false)

    await user.click(screen.getByRole("button", { name: "取消" }))
    expect(signal.aborted).toBe(true)
    expect(screen.getByText("已取消加载上一周期")).toBeInTheDocument()

    resolvePrevious(fixture({ kpi: { ...fixture().kpi, total: 888888 } }))
    await waitFor(() => expect(document.body.textContent).not.toContain("888888"))
    await user.click(screen.getByRole("button", { name: "复制 JSON" }))
    await waitFor(() => expect(mockedCopy).toHaveBeenCalledTimes(1))
    const parsed = JSON.parse(mockedCopy.mock.calls[0][0])
    expect(parsed.previous.status).toBe("canceled")
    expect(parsed.previous.keyData).toBeNull()
  })

  it("labels notes and an empty notes state without claiming no issues", async () => {
    const stats = fixture({
      kpi: {
        ...fixture().kpi,
        total: 10, success: 10, failed: 0, finished: 10, successRate: 100,
        promptTokens: 1000, cachedTokens: 0, cacheHitRate: 0, totalRetries: 0, avgRetries: 0,
      },
      byProvider: [group("SECRET_PROVIDER_ALPHA", {
        total: 10, success: 10, error: 0, prompt: 1000, cached: 0, totalTokens: 1500,
      })],
    })
    const user = userEvent.setup()
    render(<AgentSnapshot stats={stats} filter={filter} view="trend" />)
    await openDetails(user)

    const text = document.body.textContent ?? ""
    expect(text).toContain("注意事项")
    expect(text).toContain("没有额外提示")
    expect(text).not.toContain("未发现问题")

    await user.click(screen.getByRole("button", { name: "复制 Markdown" }))
    await waitFor(() => expect(mockedCopy).toHaveBeenCalledTimes(1))
    const markdown = mockedCopy.mock.calls[0][0]
    expect(markdown).toContain("注意事项")
    expect(markdown).toContain("没有额外提示")
    expect(markdown).not.toContain("未发现问题")
    expect(markdown).not.toContain("agentSnapshot.")
  })

  it("discards a stale previous-period response when the filter changes", async () => {
    let resolvePrevious: (value: StatsResult) => void = () => {}
    mockedGetStats.mockImplementationOnce(
      () => new Promise<StatsResult>((resolve) => { resolvePrevious = resolve })
    )
    const user = userEvent.setup()
    const { rerender } = render(<AgentSnapshot stats={fixture()} filter={filter} view="trend" />)

    await user.click(screen.getByRole("button", { name: "对比上一周期" }))
    const signal = mockedGetStats.mock.calls[0][1] as AbortSignal
    expect(signal.aborted).toBe(false)

    rerender(
      <AgentSnapshot
        stats={fixture()}
        filter={{ ...filter, model: ["SECRET_OTHER_MODEL"] }}
        view="breakdown"
      />
    )
    await waitFor(() => expect(signal.aborted).toBe(true))
    resolvePrevious(fixture({ kpi: { ...fixture().kpi, total: 777777 } }))
    await waitFor(() => expect(document.body.textContent).not.toContain("777777"))
    expect(screen.getByText("尚未加载上一周期（不会自动发起请求）")).toBeInTheDocument()
    expect(screen.getByRole("button", { name: "对比上一周期" })).toBeEnabled()
  })
})

import { render, screen, waitFor } from "@testing-library/react"
import { userEvent } from "@testing-library/user-event"
import { beforeEach, describe, expect, it, vi } from "vitest"

import { AgentSnapshot, type AgentSnapshotProps } from "@/components/agent-snapshot"
import { getStats, type StatsResult } from "@/lib/api"
import {
  expectStableAliases, failuresOnly, fixture, group, PREV_RANGE, runningOnly, swappedRanks,
} from "@/lib/agent-snapshot-test-fixtures"
import { expectText } from "@/lib/log-diagnostic-test-fixtures"
import { copyToClipboard } from "@/lib/utils"

vi.mock("@/lib/api", () => ({ getStats: vi.fn() }))
vi.mock("@/components/snapshot-history", () => ({
  SnapshotHistory: () => <div data-testid="snapshot-history" />,
}))
vi.mock("@/lib/utils", async (importOriginal) => ({
  ...await importOriginal<typeof import("@/lib/utils")>(), copyToClipboard: vi.fn(),
}))

const mockedGetStats = vi.mocked(getStats)
const mockedCopy = vi.mocked(copyToClipboard)
const filter = {
  provider: ["SECRET_FILTER_PROVIDER"], model: ["SECRET_FILTER_MODEL"], key: ["SECRET_FILTER_KEY"],
  name: [], ua: [], status: ["error"],
}
const body = () => document.body.textContent ?? ""

beforeEach(async () => {
  mockedGetStats.mockReset()
  mockedCopy.mockReset().mockResolvedValue(undefined)
  const i18n = (await import("@/i18n")).default
  await i18n.changeLanguage("zh-CN")
})

function setup(stats = fixture(), props: Partial<AgentSnapshotProps> = {}) {
  const user = userEvent.setup()
  const { rerender } = render(<AgentSnapshot stats={stats} filter={filter} view="trend" {...props} />)
  const click = (name: string) => user.click(screen.getByRole("button", { name }))
  const copy = async (format: "Markdown" | "JSON") => {
    const before = mockedCopy.mock.calls.length
    await click(`复制 ${format}`)
    await waitFor(() => expect(mockedCopy).toHaveBeenCalledTimes(before + 1))
    const text = mockedCopy.mock.calls[before][0]
    expectText(text, [], ["agentSnapshot."])
    expect(text.length).toBeLessThanOrEqual(8000)
    return text
  }
  const compare = async () => {
    expect(mockedGetStats).not.toHaveBeenCalled()
    await click("对比上一周期")
    await waitFor(() => expect(mockedGetStats).toHaveBeenCalledTimes(1))
    expect(screen.queryByText("尚未加载上一周期（不会自动发起请求）")).not.toBeInTheDocument()
    return mockedGetStats.mock.calls[0][1] as AbortSignal
  }
  const contributions = async () => {
    await compare()
    await click("详情")
    expect(screen.getByTestId("snapshot-history")).toBeInTheDocument()
    await user.click(await screen.findByText("上一期增长贡献"))
  }
  return {
    click, compare, contributions, rerender,
    markdown: () => copy("Markdown"),
    json: async () => JSON.parse(await copy("JSON")),
  }
}

describe("AgentSnapshot", () => {
  it("renders a safe whitelisted snapshot without making any request", async () => {
    const ui = setup(fixture({ truncated: true }), { view: "SECRET_VIEW" })
    expect(mockedGetStats).not.toHaveBeenCalled()
    expectText(body(), ["Agent 快照", "已截断"])
    await ui.click("详情")
    const sections = ["筛选维度计数", "关键数据", "口径", "注意事项", "供应商 1"]
    expectText(body(), [...sections, "匿名供应商分组", "供应商 2", "3000"])
    const markdown = await ui.markdown()
    expectText(markdown, [
      "# Agent 快照", ...sections, "首包 P95: 3000", "统计扫描已达上限，数字可能不完整。",
      "成功率 = 成功 /（成功 + 失败）", "延迟统一使用毫秒（ms）", "样本超过 1024 时可能为采样估计",
    ])
    await ui.click("预览")
    expect(screen.getByLabelText("Markdown 预览").textContent).toBe(markdown)
    expect(await ui.json()).toMatchObject({
      view: "other", truncated: true, filter: { provider: 1, model: 1, key: 1 },
      keyData: { firstChunkMs: { p95: 3000 } },
    })
  })

  it("shows unknown rates and omits total cost for mixed currencies", async () => {
    const ui = setup(fixture({
      ...runningOnly, kpi: { ...runningOnly.kpi, cost: 987654.321, mixedCurrency: true },
    }))
    await ui.click("详情")
    expectText(body(), [
      "未知", "混币，不输出总价", "存在多种币种，已省略总价。",
      "没有已完成请求，成功率未知。", "没有输入 Token，缓存命中率未知。",
    ], ["987654", "0.0%"])
    const parsed = await ui.json()
    expect(parsed.keyData).toMatchObject({ mixedCurrency: true, cost: null, successRate: null, cacheHitRate: null })
    expect(parsed.providerGroups[0].cost).toBeNull()
    expect(mockedCopy.mock.calls[0][0]).not.toContain("987654")
  })

  it("loads only on click and keeps aliases stable across rank swaps", async () => {
    const { current, previous } = swappedRanks()
    mockedGetStats.mockResolvedValue(previous)
    const ui = setup(current)
    expect(await ui.compare()).toBeInstanceOf(AbortSignal)
    expect(mockedGetStats.mock.calls[0][0]).toMatchObject({
      from: "1759992800", to: "1759996400", status: "error",
      provider: "SECRET_FILTER_PROVIDER", model: "SECRET_FILTER_MODEL", key_id: "SECRET_FILTER_KEY",
    })
    expect(await screen.findByText("上一周期数据已截断，对比数字可能不完整。")).toBeInTheDocument()
    await ui.click("详情")
    expectText(body(), ["上一周期匿名供应商分组", "供应商 1"])
    const parsed = await ui.json()
    expect(parsed.previous).toMatchObject({ status: "ready", truncated: true })
    expectStableAliases(parsed)
  })

  it("renders collapsible anonymous contributions and snapshot history after previous load", async () => {
    const provider = (name: string, total: number, error: number) => group(name, {
      total, success: total - error, error, totalTokens: total * 10, cost: total / 1000,
    })
    mockedGetStats.mockResolvedValue(fixture({
      range: PREV_RANGE, kpi: { total: 1000, success: 972, failed: 28 },
      byProvider: [provider("SECRET_B", 800, 8), provider("SECRET_A", 200, 20)],
    }))
    const current = fixture({
      kpi: { total: 1000, success: 915, failed: 85 },
      byProvider: [provider("SECRET_A", 800, 80), provider("SECRET_B", 200, 2)],
    })
    const ui = setup(current, { filter: { ...filter, status: ["success", "error"] } })
    await ui.contributions()
    const labels = ["上一期增长贡献", "其他（差额）", "流量"]
    expectText(body(), [...labels, "失败次数", "Token", "同币成本", "供应商 1", "失败率变化影响"])
    expectText(await ui.markdown(), labels)
    const { failed } = (await ui.json()).contributions
    expect(failed).toMatchObject({ reason: null, totalDelta: 57, otherDelta: 3 })
    expect(failed.increases[0]).toMatchObject({ aliasIndex: 1, delta: 60, traffic: 60, rate: 0 })
  })

  it("notes missing failure denominators when the status filter is incomplete", async () => {
    mockedGetStats.mockResolvedValue(failuresOnly(10, PREV_RANGE))
    const ui = setup(failuresOnly(20))
    await ui.contributions()
    expect(body()).toContain("分母缺失")
    const { contributions } = await ui.json()
    expect(contributions.failedSplitReason).toBe("status_filter")
    expect(contributions.failed.increases[0]).toMatchObject({
      aliasIndex: 1, delta: 10, traffic: null, rate: null, rateDelta: null,
    })
  })

  it.each(["error", "wrong range"])("hides previous-period %s and retries", async (failure) => {
    if (failure === "error") mockedGetStats.mockRejectedValueOnce(new Error("SECRET_RAW_FAILURE"))
    else mockedGetStats.mockResolvedValueOnce(fixture())
    mockedGetStats.mockResolvedValueOnce(fixture({ range: PREV_RANGE }))
    const ui = setup()
    await ui.compare()
    expect(await screen.findByRole("alert")).toHaveTextContent("上一周期加载失败")
    expect(body()).not.toContain("SECRET_RAW_FAILURE")
    expect((await ui.json()).previous.status).toBe("failed")
    await ui.click("重试")
    await waitFor(() => expect(mockedGetStats).toHaveBeenCalledTimes(2))
    await ui.click("详情")
    expect(await screen.findByText(/上一周期匿名供应商分组 · 共 2 组/)).toBeInTheDocument()
  })

  it.each(["cancel", "filter change"])("discards late results after %s", async (action) => {
    let resolvePrevious!: (value: StatsResult) => void
    mockedGetStats.mockImplementationOnce(() => new Promise<StatsResult>((resolve) => { resolvePrevious = resolve }))
    const ui = setup()
    const signal = await ui.compare()
    expect(await screen.findByRole("status")).toHaveTextContent("正在加载上一周期")
    expect(signal.aborted).toBe(false)
    if (action === "cancel") {
      await ui.click("取消")
      expect(screen.getByText("已取消加载上一周期")).toBeInTheDocument()
    } else {
      const changed = { ...filter, model: ["SECRET_OTHER_MODEL"] }
      ui.rerender(<AgentSnapshot stats={fixture()} filter={changed} view="breakdown" />)
    }
    expect(signal.aborted).toBe(true)
    resolvePrevious(fixture({ range: PREV_RANGE, kpi: { total: 888888 } }))
    const status = action === "cancel" ? "canceled" : "not_requested"
    expect((await ui.json()).previous).toMatchObject({ status, keyData: null })
    expect(body()).not.toContain("888888")
    if (action === "filter change") {
      expect(screen.getByText("尚未加载上一周期（不会自动发起请求）")).toBeInTheDocument()
      expect(screen.getByRole("button", { name: "对比上一周期" })).toBeEnabled()
    }
  })

  it("labels an empty notes state without claiming no issues", async () => {
    const ui = setup(fixture({
      kpi: { success: 10, failed: 0, successRate: 100, cachedTokens: 0, cacheHitRate: 0, totalRetries: 0, avgRetries: 0 },
      byProvider: [group("SECRET_PROVIDER_ALPHA", { success: 10, error: 0, cached: 0 })],
    }))
    await ui.click("详情")
    for (const text of [body(), await ui.markdown()]) {
      expectText(text, ["注意事项", "没有额外提示"], ["未发现问题"])
    }
  })
})

import { render, screen, within } from "@testing-library/react"
import { userEvent } from "@testing-library/user-event"
import { MemoryRouter } from "react-router-dom"
import { beforeEach, describe, expect, it, vi } from "vitest"

import AnalyticsChatgptPage from "@/routes/analytics-chatgpt"
import {
  getChatgptUsage,
  type ChatgptUsage,
  type ChatgptUsagePeriod,
} from "@/routes/providers/chatgpt-api"

vi.mock("@/routes/providers/chatgpt-api", () => ({
  getChatgptUsage: vi.fn(),
}))

const getUsage = vi.mocked(getChatgptUsage)

function period(over: Partial<ChatgptUsagePeriod> = {}): ChatgptUsagePeriod {
  return {
    hours: 5,
    since: "2026-12-22T05:00:00Z",
    requests: 10,
    reported: 8,
    input: 1000,
    output: 500,
    cached: 250,
    models: [
      { name: "gpt-a", requests: 5, tokens: 1000 },
      { name: "gpt-b", requests: 3, tokens: 500 },
    ],
    ...over,
  }
}

function usage(over: Partial<ChatgptUsage> = {}): ChatgptUsage {
  return {
    authorized_at: "2026-12-22T04:00:00Z",
    as_of: "2026-12-22T10:00:00Z",
    periods: [period(), period({ hours: 168, input: 2000, output: 1000 })],
    ...over,
  }
}

function renderPage(periods?: ChatgptUsagePeriod[]) {
  if (periods) getUsage.mockResolvedValue(usage({ periods }))
  return render(
    <MemoryRouter initialEntries={["/analytics/chatgpt"]}>
      <AnalyticsChatgptPage />
    </MemoryRouter>
  )
}

function stat(label: string): HTMLElement {
  const dt = screen.getByText(label, { selector: "dt" })
  return dt.parentElement as HTMLElement
}

beforeEach(async () => {
  vi.clearAllMocks()
  getUsage.mockResolvedValue(usage())
  const i18n = (await import("@/i18n")).default
  await i18n.changeLanguage("zh-CN")
})

describe("ChatGPT 网关用量页", () => {
  it("加载中不显示空态，并有返回分析与更新入口", async () => {
    getUsage.mockReturnValue(new Promise(() => {}))
    renderPage()

    expect(screen.getByRole("status")).toHaveTextContent("加载网关用量")
    expect(screen.queryByText("该时段暂无网关用量")).not.toBeInTheDocument()
    expect(screen.getByRole("link", { name: "返回分析" })).toHaveAttribute("href", "/analytics")
    expect(screen.getByRole("button", { name: "更新" })).toBeInTheDocument()
    expect(screen.getByText("ChatGPT 网关用量")).toBeInTheDocument()
  })

  it("按输入 Token 计算覆盖率，区分已计量输入的命中率和全部输入的读取占比", async () => {
    renderPage([period({ cache_reported_input: 400 })])

    expect(await screen.findByText("用量概览")).toBeInTheDocument()
    expect(stat("总 Token")).toHaveTextContent("1,500")
    expect(stat("输入")).toHaveTextContent("1,000")
    expect(stat("输出")).toHaveTextContent("500")
    expect(stat("计量覆盖率")).toHaveTextContent("40.0%")
    expect(stat("计量覆盖率")).toHaveTextContent("已计量输入 400 / 全部输入 1,000")
    expect(stat("缓存命中率")).toHaveTextContent("62.5%")
    expect(stat("缓存命中率")).toHaveTextContent("读取 250 / 已计量输入 400")
    expect(stat("输入缓存占比")).toHaveTextContent("25.0%")
    expect(stat("输入缓存占比")).toHaveTextContent("读取 250 / 全部输入 1,000")
    expect(stat("已记录 / 请求")).toHaveTextContent("8 / 10")
    expect(screen.getByText(/\d.* – .*\d/)).toBeInTheDocument()
  })

  it("有输入但缓存读取全部未上报时，只有计量覆盖率为零", async () => {
    renderPage([period({ cache_reported_input: 0, cached: 0 })])
    await screen.findByText("用量概览")

    expect(stat("输入缓存占比")).toHaveTextContent("—")
    expect(stat("缓存命中率")).toHaveTextContent("—")
    expect(stat("计量覆盖率")).toHaveTextContent("0.0%")
    expect(screen.getByText(/没有有效的缓存读取上报/)).toBeInTheDocument()
  })

  it("明确上报零读取时显示零命中，只有输出时没有分母", async () => {
    const user = userEvent.setup()
    renderPage([
      period({ cache_reported_input: 1000, cached: 0 }),
      period({ hours: 168, input: 0, cache_reported_input: 0, cached: 0 }),
    ])
    await screen.findByText("用量概览")
    expect(stat("计量覆盖率")).toHaveTextContent("100.0%")
    expect(stat("缓存命中率")).toHaveTextContent("0.0%")
    expect(stat("输入缓存占比")).toHaveTextContent("0.0%")

    await user.click(screen.getByRole("radio", { name: "近 7 天" }))
    expect(stat("计量覆盖率")).toHaveTextContent("—")
    expect(stat("缓存命中率")).toHaveTextContent("—")
    expect(stat("输入缓存占比")).toHaveTextContent("—")
  })

  it.each([
    [250, "25.0%"],
    [0, "—"],
  ] as const)("旧接口读取为 %i 时不推算覆盖率或命中率", async (cached, share) => {
    renderPage([period({ cached })])
    await screen.findByText("用量概览")
    expect(stat("计量覆盖率")).toHaveTextContent("—")
    expect(stat("缓存命中率")).toHaveTextContent("—")
    expect(stat("输入缓存占比")).toHaveTextContent(share)
    expect(screen.getByText(/旧版接口/)).toBeInTheDocument()
  })

  it("切换 7 天沿用同一组读数", async () => {
    const user = userEvent.setup()
    renderPage()
    await screen.findByText("用量概览")
    expect(stat("总 Token")).toHaveTextContent("1,500")

    await user.click(screen.getByRole("radio", { name: "近 7 天" }))
    expect(stat("总 Token")).toHaveTextContent("3,000")
    expect(stat("输入")).toHaveTextContent("2,000")
    expect(stat("输出")).toHaveTextContent("1,000")
  })

  it("没有用量记录时显示占位而不是零，模型占比同样不写 0%", async () => {
    renderPage([
      period({
        reported: 0,
        input: 0,
        output: 0,
        cached: 0,
        requests: 10,
        models: [{ name: "未记录模型", requests: 10, tokens: 0 }],
      }),
    ])

    await screen.findByText("用量概览")
    expect(stat("总 Token")).toHaveTextContent("—")
    expect(stat("输入")).toHaveTextContent("—")
    expect(stat("输出")).toHaveTextContent("—")
    expect(stat("计量覆盖率")).toHaveTextContent("—")
    expect(stat("缓存命中率")).toHaveTextContent("—")
    expect(stat("输入缓存占比")).toHaveTextContent("—")
    expect(stat("已记录 / 请求")).toHaveTextContent("0 / 10")

    const row = screen.getByText("未记录模型").closest("li") as HTMLElement
    expect(within(row).getByText("10 次")).toBeInTheDocument()
    expect(within(row).getByText("占 Token —")).toBeInTheDocument()
    expect(row).not.toHaveTextContent("0.0%")
  })

  it("前五模型构成只列前五项并给出 Token 占比", async () => {
    renderPage([
      period({
        models: Array.from({ length: 6 }, (_, index) => ({
          name: `model-${index + 1}`,
          requests: 1,
          tokens: 100,
        })),
        input: 500,
        output: 100,
      }),
    ])

    expect(await screen.findByText("前五模型")).toBeInTheDocument()
    expect(screen.getByText("model-1")).toBeInTheDocument()
    expect(screen.getByText("model-5")).toBeInTheDocument()
    expect(screen.queryByText("model-6")).not.toBeInTheDocument()
    const row = screen.getByText("model-1").closest("li") as HTMLElement
    expect(within(row).getByText("占 Token 16.7%")).toBeInTheDocument()
  })

  it("该时段无数据时给出空态而不是加载失败", async () => {
    renderPage([])

    expect(await screen.findByText("该时段暂无网关用量")).toBeInTheDocument()
    expect(screen.queryByText("加载网关用量失败")).not.toBeInTheDocument()
  })

  it("更新失败时清除旧数据并展示错误原文，可重试恢复", async () => {
    const user = userEvent.setup()
    renderPage()
    expect(await screen.findByText("用量概览")).toBeInTheDocument()
    expect(screen.getByText("gpt-a")).toBeInTheDocument()

    getUsage.mockRejectedValueOnce(new Error("网关不可用"))
    await user.click(screen.getByRole("button", { name: "更新" }))

    expect(await screen.findByText("加载网关用量失败")).toBeInTheDocument()
    expect(screen.getByText("网关不可用")).toBeInTheDocument()
    expect(screen.queryByText("用量概览")).not.toBeInTheDocument()
    expect(screen.queryByText("gpt-a")).not.toBeInTheDocument()

    getUsage.mockResolvedValueOnce(usage())
    await user.click(screen.getByRole("button", { name: "重试" }))
    expect(await screen.findByText("用量概览")).toBeInTheDocument()
    expect(screen.getByText("gpt-a")).toBeInTheDocument()
  })
})

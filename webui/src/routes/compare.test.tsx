import { render, screen, waitFor } from "@testing-library/react"
import { userEvent } from "@testing-library/user-event"
import { Link, MemoryRouter } from "react-router-dom"
import { beforeEach, describe, expect, it, vi } from "vitest"

import { io, log } from "./logs-test-fixtures"
import ComparePage from "@/routes/compare"
import { getChatIO, getLogById } from "@/lib/api"
import { buildCompareDiagnostic, renderCompareDiagnosticMarkdown } from "@/lib/log-diagnostic"
import { copyToClipboard } from "@/lib/utils"
import { deferNextInAct } from "@/test/async"

vi.mock("@/lib/api", () => ({
  getLogById: vi.fn(),
  getChatIO: vi.fn(),
}))
vi.mock("@/lib/log-diagnostic", async (importOriginal) => {
  const actual = await importOriginal<typeof import("@/lib/log-diagnostic")>()
  return {
    ...actual,
    buildCompareDiagnostic: vi.fn(actual.buildCompareDiagnostic),
    renderCompareDiagnosticMarkdown: vi.fn(actual.renderCompareDiagnosticMarkdown),
  }
})
vi.mock("@/lib/utils", async (importOriginal) => {
  const actual = await importOriginal<typeof import("@/lib/utils")>()
  return { ...actual, copyToClipboard: vi.fn() }
})

const mocked = {
  getLogById: vi.mocked(getLogById),
  getChatIO: vi.mocked(getChatIO),
  copyToClipboard: vi.mocked(copyToClipboard),
}

/**
 * 对比页的四态测试（方案 §5.2 的 C 层）。
 *
 * 这一页与别的页不同：它没有页面级的取数失败可言。每条请求各取一次，
 * 用的是 `allSettled`——一条取不到不影响其余几条，失败以**原文**留在那张
 * 卡片里。因此这里钉的是两件事：加载态对读屏可读（骨架不声明 role="status"
 * 就与"没有可对比的请求"无从区分），以及失败确实带着原文出现在页面上，
 * 而不是被吞掉。
 */

function renderPage(ids = "1") {
  return render(
    <MemoryRouter initialEntries={[`/compare?ids=${ids}`]}>
      <ComparePage />
    </MemoryRouter>
  )
}

beforeEach(async () => {
  vi.clearAllMocks()
  mocked.getLogById.mockResolvedValue(log({ ID: 1 }))
  mocked.getChatIO.mockResolvedValue(io())
  mocked.copyToClipboard.mockReset().mockResolvedValue(undefined)
  const i18n = (await import("@/i18n")).default
  await i18n.changeLanguage("zh-CN")
})

describe("对比页 · 加载", () => {
  it("切换 ids 后，旧组迟到的数据和错误都不能覆盖新组", async () => {
    const user = userEvent.setup()
    const first = deferNextInAct(mocked.getLogById)
    const second = deferNextInAct(mocked.getLogById)
    mocked.getLogById.mockImplementation(async (id) => log({ ID: id }))
    render(
      <MemoryRouter initialEntries={["/compare?ids=1,2"]}>
        <Link to="?ids=3,4">切换对比</Link>
        <ComparePage />
      </MemoryRouter>
    )

    await user.click(screen.getByRole("link", { name: "切换对比" }))
    await screen.findByRole("link", { name: "#3" })
    await first.resolve(log({ ID: 1, Name: "旧模型" }))
    await second.reject(new Error("旧组超时"))

    expect(screen.getByRole("table")).toHaveTextContent(/#3.*#4/)
    expect(screen.queryAllByText("旧模型")).toHaveLength(0)
    expect(screen.queryByText(/旧组超时/)).not.toBeInTheDocument()
  })

  it("重新加载时禁用复制，成功后清除上次的逐条错误", async () => {
    const user = userEvent.setup()
    mocked.getChatIO.mockRejectedValueOnce(new Error("读取超时"))
    renderPage("1,2")
    await screen.findByText(/读取超时/)

    const pending = deferNextInAct(mocked.getChatIO)
    await user.click(screen.getByRole("button", { name: "重新加载" }))
    expect(screen.getByRole("status")).toHaveTextContent("加载中")
    expect(screen.getByRole("button", { name: "复制诊断" })).toBeDisabled()

    await pending.resolve(io())
    expect(screen.getByText("公共前缀条目数")).toBeInTheDocument()
    expect(screen.queryByText(/读取超时/)).not.toBeInTheDocument()
    expect(screen.getByRole("button", { name: "复制诊断" })).toBeEnabled()
  })

  it("按原顺序只读取前六个不同的有效 id", async () => {
    renderPage("2,0,2,1,3,4,5,6,7")

    await screen.findByText("请求对比（6 条）")
    const expected = [[2], [1], [3], [4], [5], [6]]
    expect(mocked.getLogById.mock.calls).toEqual(expected)
    expect(mocked.getChatIO.mock.calls).toEqual(expected)
  })

  it("请求未落地时声明正在加载，而不是一片空白", () => {
    mocked.getLogById.mockReturnValue(new Promise(() => {}))
    mocked.getChatIO.mockReturnValue(new Promise(() => {}))
    renderPage()

    expect(screen.getByRole("status")).toHaveTextContent("加载中")
  })
})

describe("对比页 · 有数据", () => {
  async function expectNoPrefixConclusion() {
    expect(await screen.findByText(/不足两条/)).toBeInTheDocument()
    expect(screen.queryByText("公共前缀条目数")).not.toBeInTheDocument()
    expect(screen.queryByText("完全包含公共前缀")).not.toBeInTheDocument()
  }

  it("给出缓存前缀结论与逐条分叉", async () => {
    renderPage("1,2")

    expect(await screen.findByText("缓存公共前缀")).toBeInTheDocument()
    expect(screen.getByText("公共前缀条目数")).toBeInTheDocument()
    expect(screen.getAllByText("完全包含公共前缀").length).toBeGreaterThan(0)
    expect(screen.queryByText(/不足两条/)).not.toBeInTheDocument()
    // 分叉表与条目清单各出现一次，因此数量断言而不是唯一匹配
    expect(screen.getAllByText("#1").length).toBeGreaterThan(0)
  })

  it("只有一条有效请求时不给公共前缀或分叉结论", async () => {
    renderPage("1")

    expect(await screen.findByText("缓存公共前缀")).toBeInTheDocument()
    await expectNoPrefixConclusion()
    expect(
      screen.queryByText("该请求完整包含公共前缀，没有分叉。")
    ).not.toBeInTheDocument()
    expect(screen.getAllByText("#1").length).toBeGreaterThan(0)
  })

  it("两条都缺少请求内容时不出结论，并修正缺失计数", async () => {
    mocked.getChatIO.mockResolvedValue(io({ Input: "" }))
    renderPage("1,2")

    await expectNoPrefixConclusion()
    expect(
      screen.getByText(/共 2 条请求，其中 2 条缺少请求内容记录/)
    ).toBeInTheDocument()
  })

  it("一条缺失一条有效时按实际缺失条数提示，且不出结论", async () => {
    mocked.getChatIO
      .mockResolvedValueOnce(io())
      .mockRejectedValueOnce(new Error("请求内容不可用"))
    renderPage("1,2")

    expect(
      await screen.findByText(/共 2 条请求，其中 1 条缺少请求内容记录/)
    ).toBeInTheDocument()
    await expectNoPrefixConclusion()
  })

  it("重复 id 只算一条有效样本，不据此给出前缀或分叉结论", async () => {
    renderPage("1,1")

    await expectNoPrefixConclusion()
    expect(screen.getByText("请求对比（1 条）")).toBeInTheDocument()
    expect(mocked.getLogById).toHaveBeenCalledTimes(1)
    expect(mocked.getChatIO).toHaveBeenCalledTimes(1)
  })
})

describe("对比页 · 逐条失败", () => {
  it("一条取不到时以原文留在页面上，其余几条照常显示", async () => {
    mocked.getLogById.mockRejectedValueOnce(new Error("网关超时"))
    renderPage("1,2")

    // 失败的那条：原文出现（不是"加载失败"四个字，也不是静默跳过）
    expect(await screen.findByText(/网关超时/)).toBeInTheDocument()
    // 没失败的那条：仍然画出来了（分叉表与条目清单里各出现一次）
    expect(screen.getAllByText("#2").length).toBeGreaterThan(0)
  })
})

describe("对比页 · 复制诊断", () => {
  async function copyDiagnostic(user: ReturnType<typeof userEvent.setup>) {
    await user.click(screen.getByRole("button", { name: "复制诊断" }))
    await waitFor(() => expect(mocked.copyToClipboard).toHaveBeenCalledTimes(1))
    return mocked.copyToClipboard.mock.calls[0][0]
  }

  it("一键复制脱敏 Markdown 诊断包，且不触发新的网络请求", async () => {
    const user = userEvent.setup()
    const sensitiveFields = {
      Name: "SECRET_NAME",
      ProviderName: "SECRET_PROVIDER",
      TraceID: "SECRET_TRACE",
      SessionID: "SECRET_SESSION",
      UserAgent: "SECRET_UA",
      key_name: "SECRET_KEY",
      Error: "",
    }
    mocked.getLogById
      .mockResolvedValueOnce(log({ ID: 424242, ...sensitiveFields }))
      .mockResolvedValueOnce(log({ ID: 555555, ...sensitiveFields }))
    renderPage("424242,555555")
    await screen.findByText("缓存公共前缀")

    const logCalls = mocked.getLogById.mock.calls.length
    const ioCalls = mocked.getChatIO.mock.calls.length
    expect(buildCompareDiagnostic).not.toHaveBeenCalled()
    expect(renderCompareDiagnosticMarkdown).not.toHaveBeenCalled()
    const markdown = await copyDiagnostic(user)

    expect(markdown).toContain("# 请求对比诊断")
    expect(markdown).toContain("公共前缀条目数")
    expect(markdown).toContain("request_1")
    expect(markdown).not.toContain("SECRET_NAME")
    expect(markdown).not.toContain("SECRET_PROVIDER")
    expect(markdown).not.toContain("SECRET_TRACE")
    expect(markdown).not.toContain("SECRET_SESSION")
    expect(markdown).not.toContain("SECRET_UA")
    expect(markdown).not.toContain("SECRET_KEY")
    expect(markdown).not.toContain("424242")
    expect(markdown).not.toContain("555555")
    expect(markdown).not.toContain("diagnostic.")
    expect(mocked.getLogById).toHaveBeenCalledTimes(logCalls)
    expect(mocked.getChatIO).toHaveBeenCalledTimes(ioCalls)
    expect(buildCompareDiagnostic).toHaveBeenCalledTimes(1)
    expect(renderCompareDiagnosticMarkdown).toHaveBeenCalledTimes(1)
  })

  it("只有一条有效 IO 时，复制的诊断不推断公共前缀或分叉", async () => {
    const user = userEvent.setup()
    mocked.getChatIO
      .mockResolvedValueOnce(io())
      .mockResolvedValueOnce(io({ Input: "" }))
    renderPage("1,2")
    await screen.findByText(/不足两条/)

    const markdown = await copyDiagnostic(user)

    expect(markdown).toContain("有效 IO 不足 2 条")
    expect(markdown).toContain("共有 1 条请求缺少有效 IO")
    expect(markdown).not.toContain("公共前缀条目数")
    expect(markdown).not.toContain("分叉位置: 第")
    expect(markdown).not.toContain("diagnostic.")
  })
})

import { act, fireEvent, render, screen, waitFor, within } from "@testing-library/react"
import { toast } from "sonner"
import { userEvent } from "@testing-library/user-event"
import { MemoryRouter, Route, Routes, useLocation } from "react-router-dom"
import { beforeEach, describe, expect, it, vi } from "vitest"

import { advanceTime, deferNextInAct } from "@/test/async"
import { log } from "./logs-test-fixtures"
import LogsPage from "@/routes/logs"
import {
  cleanLogs,
  getAuthKeysList,
  getLogs,
  getModelOptions,
  getObservedProviderModels,
  getProviderTemplates,
  getProviders,
  type ChatLog,
  type LogsResponse,
  type Model,
} from "@/lib/api"
import type { AnalysisNavigationState } from "@/lib/analysis-navigation"
import { DEFAULT_UI_PREFS, withRefreshSec, writeUiPrefs } from "@/lib/prefs"

vi.mock("@/lib/api", () => ({
  getLogs: vi.fn(),
  getProviders: vi.fn(),
  getModelOptions: vi.fn(),
  getObservedProviderModels: vi.fn(),
  getAuthKeysList: vi.fn(),
  getProviderTemplates: vi.fn(),
  cleanLogs: vi.fn(),
}))
vi.mock("@/components/session-insights", () => ({
  SessionInsights: ({ logs }: { logs: unknown[] }) => (
    <div data-testid="session-insights" data-count={logs.length} />
  ),
}))

const optionRequests = {
  getProviders: vi.mocked(getProviders),
  getModelOptions: vi.mocked(getModelOptions),
  getObservedProviderModels: vi.mocked(getObservedProviderModels),
  getAuthKeysList: vi.mocked(getAuthKeysList),
  getProviderTemplates: vi.mocked(getProviderTemplates),
}
const mocked = { ...optionRequests, getLogs: vi.mocked(getLogs) }

/**
 * 日志页的四态测试（方案 §5.2 的 C 层）。
 *
 * 这一页原先对取数失败只弹一条会自己消失的 toast，表体照旧显示"暂无请求
 * 日志"——与模型路由页、供应商页、密钥页是同一处缺陷。翻页失败更隐蔽：
 * 页码变了、行还是上一页的，而页面上没有任何东西说明这一点。
 */

function response(data: ChatLog[] = [log()]): LogsResponse {
  return { data, total: data.length, page: 1, page_size: 20, pages: data.length ? 1 : 0 }
}

const NO_DATA = "暂无请求日志"

function clickButton(name: string) {
  return user.click(screen.getByRole("button", { name }))
}

function renderPage(path = "/") {
  return render(
    <MemoryRouter initialEntries={[path]}>
      <LogsPage />
    </MemoryRouter>
  )
}

let user: ReturnType<typeof userEvent.setup>

beforeEach(async () => {
  user = userEvent.setup({ delay: null })
  vi.clearAllMocks()
  mocked.getLogs.mockReset().mockResolvedValue(response())
  for (const request of Object.values(optionRequests)) request.mockResolvedValue([])
  const i18n = (await import("@/i18n")).default
  await i18n.changeLanguage("zh-CN")
})

async function selectAndPage(rows: ChatLog[]) {
  mocked.getLogs.mockResolvedValueOnce({ ...response(), total: 21, pages: 2 })
    .mockResolvedValueOnce({ ...response(rows), total: 21, pages: 2 })
  renderPage()
  await user.click(await screen.findByRole("checkbox", { name: "选择 #42 用于对比" }))
  await clickButton("下一页")
}

it("列选择器按可用高度滚动，Escape 返回触发按钮", async () => {
  renderPage()
  const trigger = await screen.findByRole("button", { name: "列" })
  await user.click(trigger)
  const picker = await screen.findByRole("dialog")
  expect(picker).toHaveClass("max-h-(--radix-popover-content-available-height)", "overflow-y-auto")
  expect(within(picker).getAllByRole("checkbox").length).toBeGreaterThan(1)
  await user.keyboard("{Escape}")
  await waitFor(() => expect(trigger).toHaveFocus())
})

describe("日志页 · 全局清理", () => {
  it("拒绝非正整数字符串和不安全整数，不截断输入", async () => {
    renderPage()
    await user.click(await screen.findByRole("button", { name: "清理日志" }))
    const input = screen.getByPlaceholderText("输入保留条数")
    const confirm = screen.getByRole("button", { name: "确定清理" })
    for (const value of ["1e3", "1.2", "+1", "-1", "0", "01", " 2", "2x", "", "9007199254740992"]) {
      fireEvent.change(input, { target: { value } })
      expect(confirm, value).toBeDisabled()
    }
    expect(cleanLogs).not.toHaveBeenCalled()
    fireEvent.change(input, { target: { value: "9007199254740991" } })
    expect(confirm).toBeEnabled()
    await user.click(screen.getByRole("button", { name: "保留天数" }))
    fireEvent.change(input, { target: { value: "9007199254740991" } })
    expect(confirm).toBeDisabled()
  })

  it("清理后不再使用跨页缓存的已删除记录进行对比", async () => {
    vi.mocked(cleanLogs).mockResolvedValueOnce({ deleted_count: 20 })
    await selectAndPage([log({ ID: 1 })])
    await user.click(await screen.findByRole("checkbox", { name: "选择 #1 用于对比" }))
    await clickButton("清理日志")
    fireEvent.change(screen.getByPlaceholderText("输入保留条数"), { target: { value: "1" } })
    await clickButton("确定清理")
    await screen.findByText(/历史 1 条，第 1 \/ 1 页/)
    expect(screen.queryByText("已选 2/6 项")).not.toBeInTheDocument()
  })

  it("说明全局范围和保留值，失败保留输入，重试成功才关闭", async () => {
    vi.mocked(cleanLogs).mockRejectedValueOnce(new Error("busy")).mockResolvedValueOnce({ deleted_count: 4 })
    renderPage()
    await user.click(await screen.findByRole("button", { name: "清理日志" }))
    const dialog = screen.getByRole("dialog")
    expect(dialog).toHaveTextContent(/所有项目.*不受.*筛选.*IO.*不可撤销/)
    expect(dialog).toHaveTextContent("保留最近 1000 条")
    await clickButton("保留天数")
    const input = screen.getByPlaceholderText("输入保留天数")
    fireEvent.change(input, { target: { value: "17" } })
    expect(dialog).toHaveTextContent("保留最近 17 天")
    const confirm = screen.getByRole("button", { name: "确定清理" })
    await user.click(confirm)
    expect(cleanLogs).toHaveBeenCalledWith({ type: "days", value: 17 })
    expect(await screen.findByRole("alert")).toHaveTextContent(/清理失败.*重试/)
    expect(input).toHaveValue("17")
    await user.click(confirm)
    expect(cleanLogs).toHaveBeenCalledTimes(2)
    expect(dialog).not.toBeInTheDocument()
  })
})

describe("日志页 · 刷新和对比", () => {
  it("在途截断时展示完整计数与当前样本量，不影响历史分页", async () => {
    mocked.getLogs.mockResolvedValue({ ...response([log({ ID: 1, Status: "running" }), log()]),
      total: 25, pages: 2, inflight_total: 101 })
    renderPage()
    await screen.findAllByText("deepseek-chat")
    expect(screen.getByText(/历史 25 条，第 1 \/ 2 页/)).toBeInTheDocument()
    expect(screen.getByText(/在途 101 条.*仅展示最新 1 条.*缩小筛选/)).toBeInTheDocument()
  })

  it("详情随同 ID 更新，离页后显示最后一次快照", async () => {
    mocked.getLogs.mockResolvedValueOnce(response([log({ Status: "running" })]))
      .mockResolvedValueOnce(response([log({ Name: "completed" })]))
      .mockResolvedValueOnce(response([log({ ID: 99 })]))
    renderPage()
    const refresh = screen.getByRole("button", { name: "刷新" })
    await user.click(await screen.findByRole("button", { name: "日志详情: 42" }))
    const sheet = screen.getByRole("dialog")
    expect(sheet).toHaveAccessibleDescription(/在途/)
    fireEvent.click(refresh)
    await waitFor(() => expect(sheet).toHaveAccessibleDescription(/成功.*completed/))
    fireEvent.click(refresh)
    await waitFor(() => expect(sheet).toHaveAccessibleDescription(/completed.*快照/))
  })

  it("仅在途时仍展示行，历史为零且表头禁用未选中", async () => {
    mocked.getLogs.mockResolvedValue({ ...response([]), data: [log({ Status: "running" })] })
    renderPage()
    await screen.findByText("deepseek-chat")
    const header = within(screen.getAllByRole("row")[0]).getByRole("checkbox")
    expect(header).not.toBeChecked()
    expect(header).toBeDisabled()
    expect(screen.queryByText(NO_DATA)).not.toBeInTheDocument()
    expect(screen.getByText(/历史 0 条/)).toBeInTheDocument()
    expect(screen.getByText(/在途 1 条/)).toBeInTheDocument()
    expect(screen.queryByText(/1\s*\/\s*0/)).not.toBeInTheDocument()
  })

  it("跨页最多选六条，部分选中时表头只清除本页", async () => {
    const warning = vi.spyOn(toast, "warning")
    await selectAndPage(Array.from({ length: 7 }, (_, ID) => log({ ID: ID + 1 })))
    await screen.findByRole("checkbox", { name: "选择 #1 用于对比" })
    const header = within(screen.getAllByRole("row")[0]).getByRole("checkbox")
    await user.click(header)
    expect(screen.getByText("已选 6/6 项")).toBeInTheDocument()
    expect(warning).toHaveBeenCalledWith("最多对比 6 项")
    expect(header).toBePartiallyChecked()
    expect(header).toHaveAccessibleName(/清除本页/)
    await user.click(header)
    expect(screen.getByText("已选 1/6 项")).toBeInTheDocument()
    expect(screen.getByRole("button", { name: "移除 #42" })).toBeInTheDocument()
    warning.mockRestore()
  })
})

describe("日志页 · 加载", () => {
  it("请求未落地时说正在加载，不说没有日志", () => {
    mocked.getLogs.mockReturnValue(new Promise(() => {}))
    renderPage()

    expect(screen.getByRole("status")).toHaveTextContent("加载日志数据")
    expect(screen.getByRole("table")).toHaveClass("table-fixed")
    const paging = screen.getByRole("button", { name: "下一页" }).closest(".flex-col")
    expect(paging).toHaveClass("sm:items-end")
    expect(paging?.firstElementChild).toHaveClass("min-h-5")
    expect(screen.queryByText(NO_DATA)).not.toBeInTheDocument()
  })
})

describe("日志页 · 空", () => {
  it("确实没有日志时才说没有，且不给「清空筛选」（本来就没有筛选）", async () => {
    mocked.getLogs.mockResolvedValue(response([]))
    renderPage()

    expect(await screen.findByText(NO_DATA)).toBeInTheDocument()
    expect(screen.queryByText(/1\s*\/\s*0/)).not.toBeInTheDocument()
    expect(screen.queryByRole("button", { name: "清空筛选" })).not.toBeInTheDocument()
  })
})

describe("日志页 · 错误", () => {
  it("取数失败给出原文与重试，而不是说没有日志", async () => {
    mocked.getLogs.mockRejectedValue(new Error("数据库忙"))
    renderPage()

    expect(await screen.findByText("读取日志失败")).toBeInTheDocument()
    expect(screen.getByText("数据库忙")).toBeInTheDocument()
    // "暂无请求日志"是关于服务端事实的断言，不该由一次失败的请求替它说
    expect(screen.queryByText(NO_DATA)).not.toBeInTheDocument()
  })

  it("重试后就地恢复成表", async () => {
    mocked.getLogs.mockRejectedValueOnce(new Error("数据库忙"))
    renderPage()

    await screen.findByText("读取日志失败")
    mocked.getLogs.mockClear()
    await clickButton("重试")

    await waitFor(() => expect(mocked.getLogs).toHaveBeenCalledTimes(1))
    expect(await screen.findByText("deepseek-chat")).toBeInTheDocument()
    expect(screen.queryByText("读取日志失败")).not.toBeInTheDocument()
  })

  it("已有行时刷新失败不清屏，但说清下面是上一次的结果", async () => {
    renderPage()

    expect(await screen.findByText("deepseek-chat")).toBeInTheDocument()
    expect(screen.getByTestId("session-insights")).toHaveAttribute("data-count", "1")

    mocked.getLogs.mockRejectedValue(new Error("数据库忙"))
    await clickButton("刷新")

    expect(await screen.findByText("这次没取到，下面是上一次的结果")).toBeInTheDocument()
    expect(screen.getByRole("checkbox", { name: "选择 #42 用于对比" })).toBeDisabled()
    // 旧行仍在，但读者已经知道它不是这次取回来的
    expect(screen.getByText("deepseek-chat")).toBeInTheDocument()
    expect(screen.queryByText(NO_DATA)).not.toBeInTheDocument()
    expect(screen.getByTestId("session-insights")).toHaveAttribute("data-count", "0")
  })

  it("同一页连续刷新时，旧请求失败不覆盖最新的成功结果", async () => {
    const first = deferNextInAct(mocked.getLogs)
    renderPage()
    await clickButton("刷新")
    expect(await screen.findByText("deepseek-chat")).toBeVisible()
    await first.reject(new Error("旧请求失败"))
    expect(screen.queryByText("旧请求失败")).not.toBeInTheDocument()
    expect(screen.getByTestId("session-insights")).toHaveAttribute("data-count", "1")
    expect(screen.getByRole("checkbox", { name: "选择 #42 用于对比" })).toBeEnabled()
  })

  it("自动刷新失败时静默保留可用的原数据，下一轮成功后替换为新数据", async () => {
    writeUiPrefs(withRefreshSec(DEFAULT_UI_PREFS, "logs", 5))
    mocked.getLogs
      .mockResolvedValueOnce(response())
      .mockRejectedValueOnce(new Error("数据库忙"))
      .mockResolvedValueOnce(response([log({ ID: 99, Name: "recovered-model" })]))

    const errorToast = vi.spyOn(toast, "error")
    vi.useFakeTimers()
    try {
      const view = renderPage()
      await advanceTime(4_999)
      expect(mocked.getLogs).toHaveBeenCalledTimes(1)
      expect(screen.getByText("deepseek-chat")).toBeVisible()

      await advanceTime(1)
      expect(mocked.getLogs).toHaveBeenCalledTimes(2)
      expect(screen.getByText("deepseek-chat")).toBeVisible()
      expect(screen.getByRole("checkbox", { name: "选择 #42 用于对比" })).toBeEnabled()
      expect(screen.getByTestId("session-insights")).toHaveAttribute("data-count", "1")
      expect(screen.queryByText("这次没取到，下面是上一次的结果")).not.toBeInTheDocument()
      expect(screen.queryByText("读取日志失败")).not.toBeInTheDocument()
      expect(screen.queryByText("数据库忙")).not.toBeInTheDocument()
      expect(screen.queryByText(NO_DATA)).not.toBeInTheDocument()
      expect(screen.queryByRole("button", { name: "重试" })).not.toBeInTheDocument()
      expect(errorToast).not.toHaveBeenCalled()

      await advanceTime(5_000)
      expect(mocked.getLogs).toHaveBeenCalledTimes(3)
      expect(screen.getByText("recovered-model")).toBeVisible()
      expect(screen.getByRole("checkbox", { name: "选择 #99 用于对比" })).toBeEnabled()
      expect(screen.queryByText("deepseek-chat")).not.toBeInTheDocument()
      view.unmount()
    } finally {
      vi.useRealTimers()
      errorToast.mockRestore()
    }
  })
})

describe("日志页 · 有数据", () => {
  it("缓存列区分未上报、明确零命中、有命中和无输入", async () => {
    const missing = { cached_tokens: 0, cache_unreported: true }
    mocked.getLogs.mockResolvedValue(response([
      log({ ID: 1, prompt_tokens_details: missing }),
      log({ ID: 2, prompt_tokens_details: { cached_tokens: 0, cache_unreported: false } }),
      log({ ID: 3 }),
      log({ ID: 4, prompt_tokens: 0, prompt_tokens_details: missing }),
    ]))
    renderPage()
    const header = await screen.findByRole("columnheader", { name: "缓存" })
    const index = (header as HTMLTableCellElement).cellIndex
    await screen.findByText("25%（250）")
    const cells = screen.getAllByRole("row").slice(1).map(row => row.children[index].textContent)
    expect(cells).toEqual(["未上报", "0%（0）", "25%（250）", "—"])
  })

  it("在列表提示未确认终态，悬浮只展示已知的出站信息", async () => {
    mocked.getLogs.mockResolvedValue(response([log({ Style: "openai-res", prompt_tokens_details: {
      cached_tokens: 0, cache_invalid: true, cache_write_tokens: 0, stream_terminal: "unconfirmed",
      responses_diagnostic: { session_source: "custom", random_fallback: false },
    } })]))
    renderPage()
    expect(await screen.findByText(/未确认终态/)).toBeVisible()
    const cell = screen.getByTitle(/缓存读取: 异常 · 缓存写入: 0.*出站会话头来源: 自定义.*随机兜底: 否/)
    expect(cell).toHaveTextContent("异常")
    expect(cell.title).not.toContain("上次")
  })

  it("缓存列悬浮展示读写，不将缺失或异常计数视为零", async () => {
    mocked.getLogs.mockResolvedValue(response([
      log({ ID: 1, prompt_tokens_details: { cached_tokens: 250, cache_write_tokens: 0 } }),
      log({ ID: 2, prompt_tokens_details: { cache_write_tokens: 22 } }),
      log({ ID: 3, prompt_tokens_details: { cached_tokens: 1001, cache_write_tokens: -1 } }),
    ]))
    renderPage()
    expect(await screen.findByTitle("缓存读取: 250 · 缓存写入: 0")).toHaveTextContent("25%（250）")
    expect(screen.getByTitle("缓存读取: 未上报 · 缓存写入: 22")).toHaveTextContent("未上报")
    expect(screen.getByTitle("缓存读取: 异常 · 缓存写入: 异常")).toHaveTextContent("异常")
  })

  it("悬浮只展示已上报的 TTL，保留零值并标出矛盾", async () => {
    mocked.getLogs.mockResolvedValue(response([
      log({ ID: 1, prompt_tokens_details: { cached_tokens: 250, cache_write_tokens: 40,
        cache_write_tokens_details: { ttl_12h_tokens: 0 } } }),
      log({ ID: 2, prompt_tokens_details: { cached_tokens: 250, cache_write_tokens: 40,
        cache_write_tokens_details: { ttl_30m_tokens: 10, ttl_12h_tokens: 20 } } }),
    ]))
    renderPage()
    expect(await screen.findByTitle("缓存读取: 250 · 缓存写入: 40 · 12 小时写入: 0")).toHaveTextContent("25%（250）")
    expect(screen.getByTitle("缓存读取: 250 · 缓存写入: 异常 · 30 分钟写入: 异常 · 12 小时写入: 异常")).toBeVisible()
  })

  it("一行一条，给出模型、供应商与状态", async () => {
    renderPage()

    expect(await screen.findByText("deepseek-chat")).toBeInTheDocument()
    expect(screen.getByText("deepseek-chat-v3")).toBeInTheDocument()
    expect(screen.getByText("scnet")).toBeInTheDocument()
    expect(screen.getByText("成功")).toBeInTheDocument()
    expect(screen.queryByText(NO_DATA)).not.toBeInTheDocument()
  })
})

describe("日志页 · 多选筛选", () => {
  function expectFilters(filters: NonNullable<Parameters<typeof getLogs>[2]>) {
    return waitFor(() =>
      expect(mocked.getLogs).toHaveBeenLastCalledWith(1, 20, expect.objectContaining(filters), expect.any(AbortSignal))
    )
  }

  /** 两个可选的模型名。刻意不与任何行里的模型同名：按名字取控件时不会撞车。 */
  async function openRequestNames() {
    const defaults = { Remark: "", MaxRetry: 2, TimeOut: 30, Strategy: "lottery" } as const
    const models: Model[] = [
      { ...defaults, ID: 1, Name: "alpha-model" },
      { ...defaults, ID: 2, Name: "beta-model" },
    ]
    mocked.getModelOptions.mockResolvedValue(models)
    renderPage()
    await screen.findByText("deepseek-chat")
    await clickButton("请求名")
    return screen.findByRole("checkbox", { name: "alpha-model" })
  }

  it("同一维度上勾两个取值，请求里带上逗号拼接的那串", async () => {
    const alpha = await openRequestNames()
    await user.click(alpha)
    await user.click(screen.getByRole("checkbox", { name: "beta-model" }))

    // 两个取值一次带走，而不是"最后点的那一个"
    await expectFilters({ name: "alpha-model,beta-model" })
  })

  it("全部取消后这个维度不再发送（回到不过滤，而不是筛一个空值）", async () => {
    const alpha = await openRequestNames()
    await user.click(alpha)
    await expectFilters({ name: "alpha-model" })

    await user.click(alpha)
    await expectFilters({ name: undefined })
    // 一个维度都没筛，就不该摆出"清空筛选"
    expect(screen.queryByRole("button", { name: "清空筛选" })).not.toBeInTheDocument()
  })

  it("某个筛选项失败时可以单独重试，不影响日志与其他筛选项", async () => {
    mocked.getObservedProviderModels.mockRejectedValueOnce(new Error("offline")).mockResolvedValue(["remote-model"])
    renderPage()
    await screen.findByText("deepseek-chat")
    await clickButton("模型")
    expect(await screen.findByText("筛选选项加载失败")).toBeVisible()
    expect(screen.queryByText("没有可选值")).toBeNull()
    await clickButton("重试")
    expect(await screen.findByRole("checkbox", { name: "remote-model" })).toBeVisible()
    expect(mocked.getProviders).toHaveBeenCalledTimes(1)
    expect(mocked.getLogs).toHaveBeenCalledTimes(1)
  })

  it("模型下拉按上游模型名筛，走 provider_model 参数", async () => {
    // 这一支是「按模型下钻显示无数据」的复现路径：分组按上游模型名，
    // 筛选就必须按同一列。参数名错了后端静默丢弃，表现是"点什么都没反应"。
    mocked.getObservedProviderModels.mockResolvedValue(["deepseek-chat-v3", "deepseek-chat-v3.1"])
    renderPage()
    await screen.findByText("deepseek-chat")

    await clickButton("模型")
    await user.click(await screen.findByRole("checkbox", { name: "deepseek-chat-v3.1" }))

    await expectFilters({ providerModel: "deepseek-chat-v3.1", name: undefined })
  })

})

/**
 * 协议转换（OpenAI 客户端 ↔ Anthropic 上游）在日志页的呈现。
 *
 * 这一块的信息在别处都拿不到：客户端看到的响应与直连无异（转换对它透明），
 * 后端也只是把这些短码写进了日志行。界面若把它藏起来或漏读字段，一次"答案
 * 变了但没人知道为什么"的排查就断了线。
 */
describe("日志页 · 协议转换", () => {
  async function openDetail(fields: Partial<ChatLog>) {
    mocked.getLogs.mockResolvedValue(response([log(fields)]))
    renderPage()
    await user.click(await screen.findByRole("button", { name: "日志详情: 42" }))
  }

  it("客户端 openai、上游 anthropic：给出方向，并把每个改动码译成人话", async () => {
    await openDetail({
      Style: "openai",
      upstream_style: "anthropic",
      bridge_notes: "defaulted_max_tokens,dropped_seed",
    })

    expect(await screen.findByText("协议转换")).toBeInTheDocument()
    expect(screen.getByText("openai → anthropic")).toBeInTheDocument()
    // 短码本身留着（能拿去 grep 日志），旁边是它的释义
    expect(screen.getByText("defaulted_max_tokens")).toBeInTheDocument()
    expect(screen.getByText("请求没带最大输出长度，补了默认值（可能被截断）")).toBeInTheDocument()
    expect(screen.getByText("dropped_seed")).toBeInTheDocument()
    expect(screen.getByText("丢掉了 seed 参数")).toBeInTheDocument()
  })

  it("订阅日志区分请求档位、实际档位和降级", async () => {
    await openDetail({
      Style: "openai-res",
      upstream_style: "chatgpt-oauth",
      bridge_notes: "tier_request_fast,tier_actual_default,tier_downgraded",
    })
    expect(await screen.findByText("请求档位：Fast")).toBeVisible()
    expect(screen.getByText("实际档位：标准")).toBeVisible()
    expect(screen.getByText("请求 Fast，上游降级为标准档")).toBeVisible()
  })

  it("订阅部分完成时说明输出不完整及未执行的参数", async () => {
    await openDetail({
      Style: "openai-res",
      upstream_style: "chatgpt-oauth",
      Status: "error",
      Error: "[response_stream] response.incomplete: max_output_tokens",
      bridge_notes: "dropped_temperature,dropped_truncation",
    })
    expect(await screen.findByText("回复未完成，输出可能不完整")).toBeInTheDocument()
    expect(screen.getByText("订阅请求已移除 temperature，该设置未生效")).toBeInTheDocument()
    expect(screen.getByText("订阅请求已移除 truncation，该设置未生效")).toBeInTheDocument()
  })

  it("同协议直连：不摆出这一节（绝大多数日志都是这种，摆了就是噪声）", async () => {
    await openDetail({ Style: "openai", upstream_style: "openai" })

    // 详情确实开了——否则下面的断言就是"什么都没渲染"的假通过
    expect(await screen.findByText("基本信息")).toBeInTheDocument()
    expect(screen.queryByText("协议转换")).not.toBeInTheDocument()
  })

  it("转了但没丢东西：说清是逐字段对应的，而不是留一片空白让人猜", async () => {
    await openDetail({ Style: "anthropic", upstream_style: "openai" })

    expect(await screen.findByText("anthropic → openai")).toBeInTheDocument()
    expect(screen.getByText("逐字段一一对应，这次转换没有丢下什么")).toBeInTheDocument()
  })

  it("码表里没有的新码：显示原码与未知条目，而不是把 i18n 键路径漏到界面上", async () => {
    // 后端加了新码而三语词条还没跟上时会走到这里。i18next 认不出键时默认吐出
    // 键路径本身，"logs:bridge.notes.…" 直接给用户看是明显的缺陷
    await openDetail({
      Style: "openai",
      upstream_style: "anthropic",
      bridge_notes: "brand_new_note",
    })

    expect(await screen.findByText("brand_new_note")).toBeInTheDocument()
    expect(screen.getByText("未知条目")).toBeInTheDocument()
    expect(screen.queryByText(/logs:bridge\.notes/)).not.toBeInTheDocument()
  })
})

describe("日志页 · 分析下钻", () => {
  function analysisState(over: Partial<AnalysisNavigationState> = {}): AnalysisNavigationState {
    return {
      range: { from: 1_759_996_400_000, to: 1_760_000_000_000 },
      filter: {
        provider: ["scnet", "other"],
        model: ["deepseek-chat-v3"],
        key: ["7"],
        name: ["deepseek-chat"],
        ua: ["curl/8.0", "ua-2"],
        status: ["success", "error"],
      },
      view: "breakdown",
      granularity: "auto",
      ...over,
    }
  }

  function LocationEcho() {
    const location = useLocation()
    return (
      <div
        data-testid="location-echo"
        data-search={location.search}
        data-state={JSON.stringify(location.state ?? null)}
      />
    )
  }

  function renderWithAnalysis(analysis = analysisState()) {
    return render(
      <MemoryRouter initialEntries={[{ pathname: "/logs", state: { analysis } }]}>
        <Routes>
          <Route path="/logs" element={<><LogsPage /><LocationEcho /></>} />
          <Route path="/analytics" element={<LocationEcho />} />
        </Routes>
      </MemoryRouter>
    )
  }

  it("maps analysis range and filters into getLogs without writing them to the URL", async () => {
    const analysis = analysisState()
    renderWithAnalysis(analysis)

    expect(await screen.findByText("deepseek-chat")).toBeInTheDocument()
    expect(mocked.getLogs).toHaveBeenCalledWith(1, 20, {
      from: String(analysis.range.from),
      to: String(analysis.range.to),
      ua: "curl/8.0,ua-2",
      providerName: "scnet,other",
      providerModel: "deepseek-chat-v3",
      name: "deepseek-chat",
      authKeyId: "7",
      status: "success,error",
    }, expect.any(AbortSignal))
    expect(mocked.getLogs.mock.calls[0][2]?.ua).toBe("curl/8.0,ua-2")
    expect(mocked.getLogs.mock.calls[0][2]).not.toHaveProperty("ua_exact")
    expect(mocked.getLogs.mock.calls[0][3]).toBeInstanceOf(AbortSignal)
    const echo = screen.getByTestId("location-echo")
    expect(echo.dataset.search).toBe("")
    expect(echo.dataset.search).not.toContain("scnet")
    const region = screen.getByRole("region", { name: "来自分析下钻" })
    expect(region).toHaveTextContent("时间范围")
    expect(region).toHaveTextContent("提供商: scnet, other")
    expect(region).toHaveTextContent("请求名: deepseek-chat")
    expect(region).toHaveTextContent("User-Agent: curl/8.0, ua-2")
    expect(region.querySelector(".break-all")).toBeInTheDocument()
    expect(screen.queryByRole("button", { name: "请求名" })).not.toBeInTheDocument()
    expect(screen.queryByPlaceholderText("ID 搜索...")).not.toBeInTheDocument()
    expect(screen.queryByRole("button", { name: "清理日志" })).not.toBeInTheDocument()
    for (const fn of Object.values(optionRequests)) {
      expect(fn).not.toHaveBeenCalled()
    }
  })

  it("fixes status to error in the errors view without rewriting the received filter", async () => {
    const analysis = analysisState({
      view: "errors",
      filter: { ...analysisState().filter, status: ["success"] },
    })
    renderWithAnalysis(analysis)

    expect(await screen.findByText("deepseek-chat")).toBeInTheDocument()
    expect(mocked.getLogs).toHaveBeenLastCalledWith(
      1, 20, expect.objectContaining({ status: "error" }), expect.any(AbortSignal)
    )
    const region = screen.getByRole("region", { name: "来自分析下钻" })
    expect(region).toHaveTextContent("状态: success")
    expect(region).toHaveTextContent("错误视图：固定仅看失败请求")

    await clickButton("返回分析")
    await waitFor(() => {
      const state = JSON.parse(screen.getByTestId("location-echo").dataset.state ?? "null")
      expect(state.analysis.filter.status).toEqual(["success"])
      expect(state.analysis.view).toBe("errors")
    })
  })

  it("keeps analysis conditions across pagination and refresh", async () => {
    mocked.getLogs.mockResolvedValue({ ...response(), total: 2, pages: 2 })
    const analysis = analysisState()
    renderWithAnalysis(analysis)
    expect(await screen.findByText("deepseek-chat")).toBeInTheDocument()

    await clickButton("下一页")
    await waitFor(() => {
      const last = mocked.getLogs.mock.calls.at(-1)
      expect(last?.[0]).toBe(2)
      expect(last?.[2]).toMatchObject({
        from: String(analysis.range.from),
        to: String(analysis.range.to),
        providerName: "scnet,other",
        status: "success,error",
      })
    })
    const echo = screen.getByTestId("location-echo")
    expect(echo.dataset.search).toBe("?page=2")
    expect(JSON.parse(echo.dataset.state ?? "null").analysis).toMatchObject({
      view: "breakdown", granularity: "auto",
    })

    const callsBeforeRefresh = mocked.getLogs.mock.calls.length
    await clickButton("刷新")
    await waitFor(() => expect(mocked.getLogs.mock.calls.length).toBe(callsBeforeRefresh + 1))
    const refreshed = mocked.getLogs.mock.calls.at(-1)
    expect(refreshed?.[0]).toBe(2)
    expect(refreshed?.[2]).toMatchObject({ from: String(analysis.range.from) })
  })

  it("未选择 User-Agent 时，分析下钻不发送任何 UA 筛选参数", async () => {
    renderWithAnalysis(analysisState({ filter: { ...analysisState().filter, ua: [] } }))
    await screen.findByText("deepseek-chat")
    const filters = mocked.getLogs.mock.calls[0][2]
    expect(filters).not.toHaveProperty("ua")
    expect(filters).not.toHaveProperty("ua_exact")
  })

  it("passes analysis UA with literal comma and spaces as ua_exact without CSV", async () => {
    mocked.getLogs.mockResolvedValue({ ...response(), total: 21, pages: 2 })
    const analysis = analysisState({
      filter: {
        ...analysisState().filter,
        ua: ["Mozilla/5.0 (X11), Foo", "  padded  ", "curl/8.0"],
      },
    })
    renderWithAnalysis(analysis)

    expect(await screen.findByText("deepseek-chat")).toBeInTheDocument()
    const filters = mocked.getLogs.mock.calls[0][2]
    expect(filters?.ua).toBeUndefined()
    expect(filters?.ua_exact).toEqual(["Mozilla/5.0 (X11), Foo", "  padded  ", "curl/8.0"])
    expect(screen.getByRole("region", { name: "来自分析下钻" }))
      .toHaveTextContent(/Mozilla\/5\.0 \(X11\), Foo.*padded.*curl\/8\.0/)

    await clickButton("下一页")
    await waitFor(() => expect(mocked.getLogs.mock.calls.at(-1)?.[0]).toBe(2))
    expect(mocked.getLogs.mock.calls.at(-1)?.[2]).toMatchObject({
      ua_exact: ["Mozilla/5.0 (X11), Foo", "  padded  ", "curl/8.0"],
    })
    expect(mocked.getLogs.mock.calls.at(-1)?.[2]).not.toHaveProperty("ua")
  })

  it("forwards the request AbortSignal from getLogs and aborts the stale load", async () => {
    const pending = new Map<AbortSignal, (value: LogsResponse) => void>()
    mocked.getLogs.mockImplementation((_page, _size, _filters, signal) => {
      if (!signal) throw new Error("missing signal")
      return new Promise<LogsResponse>((resolve) => { pending.set(signal, resolve) })
    })
    renderWithAnalysis()
    await waitFor(() => expect(pending.size).toBe(1))
    const firstSignal = [...pending.keys()][0]
    expect(firstSignal.aborted).toBe(false)

    await clickButton("刷新")
    await waitFor(() => expect(pending.size).toBe(2))
    expect(firstSignal.aborted).toBe(true)
    const latestSignal = [...pending.keys()][1]
    expect(latestSignal.aborted).toBe(false)

    await act(async () => {
      pending.get(latestSignal)?.(response([log({ Name: "fresh-after-signal" })]))
    })
    expect(await screen.findByText("fresh-after-signal")).toBeInTheDocument()
  })

  it("returns to analytics with the analysis state and exits the scoped range", async () => {
    const analysis = analysisState()
    const first = renderWithAnalysis(analysis)
    expect(await screen.findByText("deepseek-chat")).toBeInTheDocument()

    await clickButton("返回分析")
    await waitFor(() => {
      const state = JSON.parse(screen.getByTestId("location-echo").dataset.state ?? "null")
      expect(state.analysis).toMatchObject({ view: "breakdown", granularity: "auto" })
    })
    first.unmount()

    renderWithAnalysis(analysis)
    expect(await screen.findByText("deepseek-chat")).toBeInTheDocument()
    await clickButton("退出范围")
    await waitFor(() => {
      const echo = screen.getByTestId("location-echo")
      expect(echo.dataset.state).toBe("null")
      const last = mocked.getLogs.mock.calls.at(-1)
      expect(last?.[2]).not.toHaveProperty("from")
      expect(last?.[2]).not.toHaveProperty("ua")
      expect(last?.[2]).not.toHaveProperty("ua_exact")
    })
    await waitFor(() => {
      for (const fn of Object.values(optionRequests)) {
        expect(fn).toHaveBeenCalledTimes(1)
      }
    })
    expect(screen.queryByRole("region", { name: "来自分析下钻" })).not.toBeInTheDocument()
    expect(screen.getByRole("button", { name: "清理日志" })).toBeInTheDocument()
  })

  it("discards stale responses and does not expose stale logs to SessionInsights", async () => {
    const pageResponse = (ID: number, Name: string) => ({
      ...response([log({ ID, Name })]),
      total: 3,
      pages: 3,
    })
    const pending = new Map<number, (value: LogsResponse) => void>()
    mocked.getLogs.mockImplementation((page = 1) => {
      if (page === 1) {
        return Promise.resolve(pageResponse(1, "page-one"))
      }
      return new Promise<LogsResponse>((resolve) => { pending.set(page, resolve) })
    })
    renderWithAnalysis()
    expect(await screen.findByText("page-one")).toBeInTheDocument()
    expect(screen.getByTestId("session-insights")).toHaveAttribute("data-count", "1")

    await clickButton("下一页")
    await waitFor(() => expect(pending.has(2)).toBe(true))
    expect(screen.getByTestId("session-insights")).toHaveAttribute("data-count", "0")

    await clickButton("下一页")
    await waitFor(() => expect(pending.has(3)).toBe(true))

    await act(async () => {
      pending.get(3)?.(pageResponse(3, "page-three"))
    })
    expect(await screen.findByText("page-three")).toBeInTheDocument()
    expect(screen.getByTestId("session-insights")).toHaveAttribute("data-count", "1")

    await act(async () => {
      pending.get(2)?.(pageResponse(2, "stale-page"))
    })
    expect(screen.queryByText("stale-page")).not.toBeInTheDocument()
    expect(screen.getByText("page-three")).toBeInTheDocument()
    expect(screen.getByTestId("session-insights")).toHaveAttribute("data-count", "1")
  })
})

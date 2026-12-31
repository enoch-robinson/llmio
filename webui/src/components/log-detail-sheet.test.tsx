import { render, screen, waitFor } from "@testing-library/react"
import { userEvent } from "@testing-library/user-event"
import { MemoryRouter } from "react-router-dom"
import { beforeEach, describe, expect, it, vi } from "vitest"

import { LogDetailSheet } from "@/components/log-detail-sheet"
import { getLogById, type ChatLog } from "@/lib/api"
import { buildLogDiagnostic, renderLogDiagnosticMarkdown } from "@/lib/log-diagnostic"
import { log as makeLog } from "@/routes/logs-test-fixtures"
import { copyToClipboard } from "@/lib/utils"
import { deferNextInAct } from "@/test/async"

vi.mock("@/lib/api", () => ({ getLogById: vi.fn() }))
vi.mock("@/lib/log-diagnostic", async (importOriginal) => {
  const actual = await importOriginal<typeof import("@/lib/log-diagnostic")>()
  return {
    ...actual,
    buildLogDiagnostic: vi.fn(actual.buildLogDiagnostic),
    renderLogDiagnosticMarkdown: vi.fn(actual.renderLogDiagnosticMarkdown),
  }
})
vi.mock("@/lib/utils", async (importOriginal) => {
  const actual = await importOriginal<typeof import("@/lib/utils")>()
  return { ...actual, copyToClipboard: vi.fn() }
})

const mocked = {
  getLogById: vi.mocked(getLogById),
  copyToClipboard: vi.mocked(copyToClipboard),
}

function log(over: Partial<ChatLog> = {}): ChatLog {
  return makeLog({
    ID: 424242,
    CreatedAt: "2026-10-02T10:00:00+08:00",
    Name: "SECRET_NAME",
    TraceID: "SECRET_TRACE",
    SessionID: "SECRET_SESSION",
    ProviderModel: "SECRET_MODEL",
    ProviderName: "SECRET_PROVIDER",
    UserAgent: "SECRET_UA",
    ChunkTime: 2_000_000_000,
    key_name: "SECRET_KEY",
    currency: "SECRET_CURRENCY",
    ...over,
  })
}

beforeEach(async () => {
  vi.clearAllMocks()
  mocked.getLogById.mockReset().mockResolvedValue(log())
  mocked.copyToClipboard.mockReset().mockResolvedValue(undefined)
  const i18n = (await import("@/i18n")).default
  await i18n.changeLanguage("zh-CN")
})

function renderSheet(props: { log?: ChatLog | null; logId?: number | null; peers?: ChatLog[] }) {
  const sheet = (next: typeof props) => (
    <MemoryRouter>
      <LogDetailSheet {...next} onClose={() => {}} />
    </MemoryRouter>
  )
  const view = render(sheet(props))
  return (next: typeof props) => view.rerender(sheet(next))
}

describe("LogDetailSheet · 按 ID 读取", () => {
  it("切换时隐藏上一条详情和复制操作，区分未找到和读取失败", async () => {
    const first = deferNextInAct(mocked.getLogById)
    const second = deferNextInAct(mocked.getLogById)
    const third = deferNextInAct(mocked.getLogById)
    const rerender = renderSheet({ logId: 1 })
    await first.resolve(log({ ID: 1 }))
    expect(screen.getByText("SECRET_TRACE")).toBeInTheDocument()

    rerender({ logId: 2 })
    expect(screen.getByText("日志详情: 2")).toBeInTheDocument()
    expect(screen.getByText("读取这条日志")).toBeInTheDocument()
    expect(screen.queryByText("SECRET_TRACE")).not.toBeInTheDocument()
    expect(screen.queryByRole("button", { name: "复制诊断" })).not.toBeInTheDocument()
    await second.resolve(null)
    expect(screen.getByText("这条记录不存在，或已被清理。")).toBeInTheDocument()

    rerender({ logId: 3 })
    await third.reject(new Error("offline"))
    expect(screen.getByText("读取这条记录失败。")).toBeInTheDocument()
    expect(screen.getByText("offline")).toBeInTheDocument()
    expect(screen.queryByText("读取这条日志")).not.toBeInTheDocument()
    expect(mocked.getLogById.mock.calls).toEqual([[1], [2], [3]])
  })

  it("没有错误消息的失败也不当作记录不存在", async () => {
    mocked.getLogById.mockRejectedValueOnce(new Error(""))
    renderSheet({ logId: 1 })
    await waitFor(() => expect(screen.queryByText("读取这条日志")).not.toBeInTheDocument())
    expect(screen.queryByText("这条记录不存在，或已被清理。")).not.toBeInTheDocument()
    expect(screen.getByText("读取这条记录失败。")).toBeInTheDocument()
  })

  it("切回整行时不再加载，迟到的结果不覆盖当前行", async () => {
    const stale = deferNextInAct(mocked.getLogById)
    const rerender = renderSheet({ logId: 1 })
    rerender({ log: log({ ID: 2, TraceID: "current" }) })
    await stale.resolve(log({ ID: 1 }))
    expect(screen.getByText("current")).toBeInTheDocument()
    expect(screen.queryByText("读取这条日志")).not.toBeInTheDocument()
    expect(mocked.getLogById).toHaveBeenCalledExactlyOnceWith(1)
  })
})

describe("LogDetailSheet · ChatGPT 订阅缓存", () => {
  const diagnostic = {
    session_policy: "affinity", key_present: true, upstream_key_present: true, key_changed: false,
    session_header_applied: true, cache_mode: "implicit", explicit_breakpoints: 0,
  } as const

  it.each([
    [100, { cached_tokens: 25 }, "25", "已命中", "25.0%"],
    [100, { cached_tokens: 0, cache_write_tokens: 20 }, "0", "本次未命中", "0.0%"],
    [100, { cached_tokens: 0, cache_unreported: true }, "未上报", null, "—"],
    [100, undefined, "未上报", null, "—"],
    [100, { cached_tokens: 0, cache_invalid: true }, "无效", null, "—"],
    [100, { cached_tokens: 101 }, "无效", null, "—"],
    [0, { cached_tokens: 0 }, "0", null, "—"],
    [0, undefined, "—", null, "—"],
  ] as const)("输入 %i，读取和命中率只依据有效计量：%j", (prompt, details, read, result, rate) => {
    renderSheet({ log: log({ upstream_style: "chatgpt-oauth", prompt_tokens: prompt, prompt_tokens_details: details }) })
    const reading = screen.getByText("缓存读取").nextElementSibling
    expect(reading?.textContent).toBe(read + (result ?? ""))
    expect(screen.getByText("缓存命中率").nextElementSibling?.textContent).toBe(rate)
    expect(screen.queryByText("自动会话关联")).not.toBeInTheDocument()
    if (!details) expect(screen.queryByRole("button", { name: "技术细节" })).not.toBeInTheDocument()
  })

  it("只有 TTL 时也可查看明细，不推断会话关联或读取量", async () => {
    const user = userEvent.setup()
    renderSheet({ log: log({ upstream_style: "chatgpt-oauth", prompt_tokens_details: {
      cache_write_tokens_details: { ttl_30m_tokens: 0 },
    } }) })
    expect(screen.getByText("缓存读取").nextElementSibling).toHaveTextContent("未上报")
    expect(screen.queryByText("自动会话关联")).not.toBeInTheDocument()
    await user.click(screen.getByRole("button", { name: "技术细节", expanded: false }))
    expect(screen.getByText("30 分钟写入").nextElementSibling).toHaveTextContent("0")
    expect(screen.getByText("12 小时写入").nextElementSibling).toHaveTextContent("未知")
  })

  it("自动会话关联与命中分开显示，键盘可展开诊断，切换日志后重新折叠", async () => {
    const user = userEvent.setup()
    const subscription = log({ upstream_style: "chatgpt-oauth", ChatIO: false, prompt_tokens_details: {
      cached_tokens: 0, cache_write_tokens: 37, stream_terminal: "completed",
      cache_write_tokens_details: { ttl_30m_tokens: 37, ttl_12h_tokens: 0 }, cache_diagnostic: diagnostic,
    } })
    const rerender = renderSheet({ log: subscription })
    expect(screen.getByText("自动会话关联").nextElementSibling).toHaveTextContent("已应用")
    expect(screen.getByText("本次未命中")).toBeVisible()
    const toggle = screen.getByRole("button", { name: "技术细节", expanded: false })
    expect(screen.queryByText("会话策略")).not.toBeInTheDocument()
    expect(screen.queryByText("30 分钟写入")).not.toBeInTheDocument()
    await user.click(screen.getByRole("button", { name: "复制诊断" }))
    expect(mocked.copyToClipboard.mock.calls[0][0]).toContain("12 小时写入: 0")
    toggle.focus()
    await user.keyboard("{Enter}")
    expect(toggle).toHaveAttribute("aria-expanded", "true")
    for (const [label, value] of [
      ["流式终态", "已完成"], ["缓存写入", "37"], ["30 分钟写入", "37"], ["12 小时写入", "0"],
      ["会话策略", "亲和"], ["本跳缓存键变化", "否"], ["已应用会话头", "是"], ["显式断点", "0"],
    ]) expect(screen.getByText(label).nextElementSibling).toHaveTextContent(value)
    await user.keyboard(" ")
    expect(toggle).toHaveAttribute("aria-expanded", "false")
    await user.click(toggle)
    rerender({ log: { ...subscription, ID: 2, prompt_tokens_details: {
      cached_tokens: 250, cache_diagnostic: { ...diagnostic, session_header_applied: false },
    } } })
    expect(screen.getByText("自动会话关联").nextElementSibling).toHaveTextContent("未应用")
    expect(screen.getByText("已命中")).toBeVisible()
    expect(screen.getByRole("button", { name: "技术细节", expanded: false })).toBeVisible()
    expect(mocked.getLogById).not.toHaveBeenCalled()
  })
})

describe("LogDetailSheet · 复制诊断", () => {
  it("详情和复制诊断保留缓存写入、TTL、布尔值和零断点，只陈述已知事实", async () => {
    const user = userEvent.setup()
    renderSheet({ log: log({ prompt_tokens_details: {
      cached_tokens: 0, cache_write_tokens: 37,
      cache_write_tokens_details: { ttl_30m_tokens: 37, ttl_12h_tokens: 0 },
      cache_diagnostic: {
        session_policy: "affinity", key_present: true, upstream_key_present: false, key_changed: true,
        session_header_applied: false, cache_mode: "explicit", explicit_breakpoints: 0, skip_reason: "protected",
      },
    } }) })
    await user.click(screen.getByRole("button", { name: "复制诊断" }))
    const markdown = mocked.copyToClipboard.mock.calls[0][0]
    for (const [label, value] of [
      ["缓存写入", "37"], ["30 分钟写入", "37"], ["12 小时写入", "0"], ["会话策略", "亲和"],
      ["存在缓存键", "是"], ["上游存在缓存键", "否"], ["本跳缓存键变化", "是"], ["已应用会话头", "否"], ["缓存模式", "显式"],
      ["显式断点", "0"], ["跳过原因", "受保护"],
    ]) {
      expect(screen.getByText(label).parentElement).toHaveTextContent(value)
      expect(markdown).toContain(`${label}: ${value}`)
    }
    expect(markdown).not.toMatch(/SECRET_|可能未生效/)
  })

  it.each([
    [{ cached_tokens: 25, cache_write_tokens: 10 }, "65", "25.0%"],
    [{ cached_tokens: 25, cache_write_tokens: 75 }, "0", "25.0%"],
    [{ cached_tokens: 0, cache_write_tokens: 0 }, "100", "0.0%"],
    [{ cached_tokens: 25 }, null, "25.0%"],
    [{ cache_write_tokens: 10 }, null, "—"],
    [{ cached_tokens: 25, cache_write_tokens: 76 }, null, "—"],
    [{ cached_tokens: 25, cache_write_tokens: 10, cache_write_tokens_details: { ttl_30m_tokens: 11 } }, null, "25.0%"],
  ] as const)("普通输入只取完整有效的读写，命中率独立校验：%j", (details, regular, rate) => {
    renderSheet({ log: log({ prompt_tokens: 100, prompt_tokens_details: details }) })
    expect(screen.getByText("缓存命中率").nextElementSibling).toHaveTextContent(rate)
    if (regular === null) expect(screen.queryByText("普通输入")).not.toBeInTheDocument()
    else expect(screen.getByText("普通输入").nextElementSibling?.textContent).toBe(regular)
  })

  it("只用日志展示本跳和上次出站诊断，保留独立的旧诊断，不将异常读数当零", async () => {
    const user = userEvent.setup()
    const responses = {
      key_present: false, upstream_key_present: true, key_changed: true, session_header_present: true,
      random_fallback: false, session_source: "mixed", previous_key: "different", previous_header: "absent",
      tools: "same", instructions: "unknown", reasoning: "different", history: "append", raw: "PRIVATE_KEY",
    } as const
    renderSheet({ log: log({ Style: "openai-res", ChatIO: false, prompt_tokens_details: {
      cached_tokens: 0, cache_invalid: true, cache_write_tokens: 0, stream_terminal: "unconfirmed",
      responses_diagnostic: responses,
      cache_diagnostic: { session_policy: "affinity", key_present: true, upstream_key_present: true,
        key_changed: false, session_header_applied: false, cache_mode: "implicit", explicit_breakpoints: 0 },
    } }) })
    await user.click(screen.getByRole("button", { name: "复制诊断" }))
    const markdown = mocked.copyToClipboard.mock.calls[0][0]
    for (const [label, value] of [
      ["流式终态", "未确认终态"], ["Responses 入站有缓存键", "否"], ["Responses 出站有缓存键", "是"],
      ["Responses 本跳缓存键变化", "是"], ["出站有会话头", "是"], ["出站会话头来源", "混合来源"], ["随机兜底", "否"],
      ["出站对比基准", "同一会话线索、调用方和线路的上一次出站请求"], ["缓存键与上次相比", "不同"],
      ["会话头与上次相比", "两次均无"], ["工具与上次相比", "相同"], ["指令与上次相比", "无法比较"],
      ["推理配置与上次相比", "不同"], ["输入历史与上次相比", "仅追加"], ["本跳缓存键变化", "否"],
    ]) {
      expect(screen.getByText(label).nextElementSibling).toHaveTextContent(value)
      expect(markdown).toContain(`${label}: ${value}`)
    }
    expect(screen.queryByText("自动会话关联")).not.toBeInTheDocument()
    expect(screen.queryByRole("button", { name: "技术细节" })).not.toBeInTheDocument()
    expect(screen.getByText("缓存读取").nextElementSibling).toHaveTextContent("异常")
    expect(screen.queryByText("普通输入")).not.toBeInTheDocument()
    expect(markdown).toContain("缓存 Token: 异常")
    expect(markdown).not.toMatch(/PRIVATE_|SECRET_|缓存读取为 0|缓存命中率: 0/)
    expect(document.body.innerHTML).not.toContain("PRIVATE_")
    expect(mocked.getLogById).not.toHaveBeenCalled()
  })

  it("未上报缓存时详情和复制诊断都不视为零命中", async () => {
    const user = userEvent.setup()
    renderSheet({ log: log({ prompt_tokens_details: { cached_tokens: 0, cache_unreported: true } }) })
    await user.click(screen.getByRole("button", { name: "复制诊断" }))
    await waitFor(() => expect(mocked.copyToClipboard).toHaveBeenCalledTimes(1))
    const markdown = mocked.copyToClipboard.mock.calls[0][0]
    expect.soft(markdown).toContain("缓存 Token: 未上报")
    expect.soft(markdown).toContain("缓存命中率: 未知")
    expect.soft(markdown).not.toContain("缓存命中为 0")
    expect(screen.getByText("未上报")).toBeInTheDocument()
  })

  it("失败样本使用当前页同请求名/模型的最近成功样本对照，且不泄露标识信息", async () => {
    const user = userEvent.setup()
    const failed = log({
      ID: 424242,
      Status: "error",
      Error: "SECRET_ERROR https://SECRET_URL",
      ChatIO: false,
      Retry: 2,
      prompt_tokens: 0,
      completion_tokens: 0,
      total_tokens: 0,
      prompt_tokens_details: { cached_tokens: 0 },
    })
    const older = log({
      ID: 666666,
      CreatedAt: "2026-09-01T10:00:00+08:00",
      ChatIO: true,
    })
    const recent = log({
      ID: 555555,
      CreatedAt: "2026-10-01T10:00:00+08:00",
      ChatIO: true,
      prompt_tokens: 2000,
      total_tokens: 3500,
    })
    const wrong = log({
      ID: 777777,
      CreatedAt: "2026-10-03T10:00:00+08:00",
      Name: "OTHER_NAME",
      ProviderModel: "OTHER_MODEL",
    })
    renderSheet({ log: failed, peers: [older, recent, wrong] })
    expect(buildLogDiagnostic).not.toHaveBeenCalled()
    expect(renderLogDiagnosticMarkdown).not.toHaveBeenCalled()

    await user.click(screen.getByRole("button", { name: "复制诊断" }))
    await waitFor(() => expect(mocked.copyToClipboard).toHaveBeenCalledTimes(1))
    const markdown = mocked.copyToClipboard.mock.calls[0][0]

    expect(markdown).toContain("# 请求诊断")
    expect(markdown).toContain("成功样本对照")
    expect(markdown).toContain("3500")
    expect(markdown).toContain("未记录请求 IO")
    expect(markdown).not.toContain("SECRET")
    expect(markdown).not.toContain("424242")
    expect(markdown).not.toContain("555555")
    expect(markdown).not.toContain("666666")
    expect(markdown).not.toContain("777777")
    expect(markdown).not.toContain("diagnostic.")
    expect(mocked.getLogById).not.toHaveBeenCalled()
    expect(buildLogDiagnostic).toHaveBeenCalledTimes(1)
    expect(renderLogDiagnosticMarkdown).toHaveBeenCalledTimes(1)
  })

  it("没有合适成功样本时明确限制，复制不会发起新请求", async () => {
    const user = userEvent.setup()
    const failed = log({
      ID: 424242,
      Status: "error",
      Error: "SECRET_ERROR",
      ChatIO: false,
    })
    mocked.getLogById.mockResolvedValue(failed)
    renderSheet({ logId: 424242 })
    await screen.findByRole("button", { name: "复制诊断" })
    expect(mocked.getLogById).toHaveBeenCalledTimes(1)

    await user.click(screen.getByRole("button", { name: "复制诊断" }))
    await waitFor(() => expect(mocked.copyToClipboard).toHaveBeenCalledTimes(1))
    const markdown = mocked.copyToClipboard.mock.calls[0][0]

    expect(markdown).toContain("当前页没有相同请求名/模型的可用成功样本")
    expect(markdown).toContain("未发起新的网络请求")
    expect(markdown).not.toContain("SECRET")
    expect(markdown).not.toContain("424242")
    expect(mocked.getLogById).toHaveBeenCalledTimes(1)
  })

  it("成功样本没有 IO 时仍可复制元数据诊断", async () => {
    const user = userEvent.setup()
    renderSheet({ log: log({ ID: 424242, ChatIO: false, prompt_tokens: 1200, total_tokens: 1800 }) })

    await user.click(screen.getByRole("button", { name: "复制诊断" }))
    await waitFor(() => expect(mocked.copyToClipboard).toHaveBeenCalledTimes(1))
    const markdown = mocked.copyToClipboard.mock.calls[0][0]

    expect(markdown).toContain("输入 Token: 1200")
    expect(markdown).toContain("Token 合计: 1800")
    expect(markdown).toContain("未记录请求 IO")
    expect(markdown).not.toContain("SECRET")
    expect(markdown).not.toContain("424242")
  })
})

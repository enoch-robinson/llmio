import { render, screen, waitFor } from "@testing-library/react"
import { userEvent } from "@testing-library/user-event"
import { beforeEach, describe, expect, it, vi } from "vitest"

import { SessionInsights } from "@/components/session-insights"
import type { ChatLog } from "@/lib/api"
import { buildSessionInsights } from "@/lib/session-insights"
import { copyToClipboard } from "@/lib/utils"

vi.mock("@/lib/session-insights", async (importOriginal) => {
  const actual = await importOriginal<typeof import("@/lib/session-insights")>()
  return { ...actual, buildSessionInsights: vi.fn(actual.buildSessionInsights) }
})
vi.mock("@/lib/utils", async (importOriginal) => {
  const actual = await importOriginal<typeof import("@/lib/utils")>()
  return { ...actual, copyToClipboard: vi.fn() }
})

const mockedCopy = vi.mocked(copyToClipboard)

function log(over: Partial<ChatLog> = {}): ChatLog {
  return {
    ID: 424242,
    CreatedAt: "2026-10-02T10:00:00+08:00",
    Name: "SECRET_NAME",
    TraceID: "SECRET_TRACE",
    SessionID: "SECRET_SESSION_A",
    AuthKeyID: 0,
    ProviderModel: "SECRET_MODEL",
    ProviderName: "SECRET_PROVIDER",
    Status: "success",
    Style: "openai",
    UserAgent: "SECRET_UA",
    Error: "",
    Retry: 0,
    ProxyTime: 1_000_000_000,
    FirstChunkTime: 200_000_000,
    ChunkTime: 2_000_000_000,
    Tps: 40,
    ChatIO: true,
    Size: 2048,
    prompt_tokens: 1000,
    completion_tokens: 500,
    total_tokens: 1500,
    prompt_tokens_details: { cached_tokens: 250 },
    key_name: "SECRET_KEY",
    input_price: 1_000_000,
    cache_read_price: 0,
    output_price: 2_000_000,
    currency: "CNY",
    ...over,
  }
}

beforeEach(async () => {
  vi.clearAllMocks()
  mockedCopy.mockReset().mockResolvedValue(undefined)
  const i18n = (await import("@/i18n")).default
  await i18n.changeLanguage("zh-CN")
})

describe("SessionInsights", () => {
  it("opens a scrollable dialog, separates AuthKeyIDs, locates groups by latest log number and copies an anonymous summary", async () => {
    const user = userEvent.setup()
    const fetchSpy = vi.spyOn(globalThis, "fetch").mockRejectedValue(new Error("no request expected"))
    const logs = [
      log({
        ID: 424242,
        CreatedAt: "2026-10-02T10:00:00+08:00",
        TraceID: "SECRET_TRACE",
        Status: "error",
        Error: "SECRET_ERROR https://SECRET_URL",
        Retry: 0,
      }),
      log({
        ID: 424243,
        CreatedAt: "2026-10-02T10:01:00+08:00",
        TraceID: "SECRET_TRACE",
        Retry: 1,
      }),
      log({
        ID: 555555,
        SessionID: "SECRET_SESSION_A",
        AuthKeyID: 987654,
        CreatedAt: "2026-10-02T11:00:00+08:00",
        TraceID: "SECRET_TRACE_2",
        key_name: "SECRET_KEY_2",
      }),
    ]
    const { rerender } = render(<SessionInsights logs={logs} />)
    expect(buildSessionInsights).not.toHaveBeenCalled()
    rerender(<SessionInsights logs={[...logs]} />)
    expect(buildSessionInsights).not.toHaveBeenCalled()

    await user.click(screen.getByRole("button", { name: "会话洞察" }))
    expect(buildSessionInsights).toHaveBeenCalledTimes(1)
    const dialog = screen.getByRole("dialog")
    expect(dialog).toHaveAttribute("data-session-insights")
    expect(dialog.className).toContain("overflow-y-auto")
    expect(screen.getByText("会话洞察", { selector: "[role='dialog'] *" })).toBeInTheDocument()
    expect(dialog.textContent).toContain("当前页样本")
    // 跨 AuthKeyID 不合并：两组，分别用最新日志编号定位
    expect(screen.getAllByRole("button", { name: "复制摘要" })).toHaveLength(2)
    expect(dialog.textContent).toContain("最新日志 #424243")
    expect(dialog.textContent).toContain("最新日志 #555555")
    expect(dialog.textContent).toContain("失败尝试")
    expect(dialog.textContent).toContain("上下文增长线索")

    const text = dialog.textContent ?? ""
    for (const secret of [
      "SECRET_SESSION_A",
      "SECRET_TRACE",
      "SECRET_NAME",
      "SECRET_MODEL",
      "SECRET_PROVIDER",
      "SECRET_KEY",
      "SECRET_ERROR",
      "SECRET_URL",
      "SECRET_UA",
      "987654",
    ]) {
      expect(text).not.toContain(secret)
    }
    expect(fetchSpy).not.toHaveBeenCalled()

    await user.click(screen.getAllByRole("button", { name: "复制摘要" })[0])
    await waitFor(() => expect(mockedCopy).toHaveBeenCalledTimes(1))
    const markdown = mockedCopy.mock.calls[0][0]
    expect(markdown).toContain("# 会话摘要 · session_1")
    expect(markdown).toContain("当前页样本，不等于完整任务")
    expect(markdown).toContain("尝试数: 1")
    expect(markdown).toContain("去重请求数: 1")
    for (const secret of [
      "SECRET_SESSION_A",
      "SECRET_TRACE",
      "SECRET_NAME",
      "SECRET_KEY",
      "SECRET_ERROR",
      "SECRET_URL",
      "987654",
      "424242",
      "424243",
      "555555",
    ]) {
      expect(markdown).not.toContain(secret)
    }
    expect(markdown).not.toContain("sessionInsights.")
    expect(buildSessionInsights).toHaveBeenCalledTimes(1)
    expect(fetchSpy).not.toHaveBeenCalled()
    fetchSpy.mockRestore()
  })

  it("explains the empty state when no log has both non-empty SessionID and explicit AuthKeyID", async () => {
    const user = userEvent.setup()
    render(
      <SessionInsights
        logs={[
          log({ ID: 1, SessionID: "", AuthKeyID: 0 }),
          log({ ID: 2, SessionID: "SECRET_SESSION_A", AuthKeyID: undefined }),
          log({ ID: 3, SessionID: "   ", AuthKeyID: 987654 }),
        ]}
      />
    )

    await user.click(screen.getByRole("button", { name: "会话洞察" }))
    expect(screen.getByRole("dialog").textContent).toContain(
      "当前页没有同时具备非空 SessionID 与明确 AuthKeyID 的日志"
    )
    expect(screen.queryByRole("button", { name: "复制摘要" })).not.toBeInTheDocument()
    expect(screen.getByRole("dialog").textContent).not.toContain("SECRET")
  })
})

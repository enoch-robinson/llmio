import { render, screen, waitFor } from "@testing-library/react"
import { userEvent } from "@testing-library/user-event"
import { MemoryRouter } from "react-router-dom"
import { beforeEach, describe, expect, it, vi } from "vitest"

import { LogDetailSheet } from "@/components/log-detail-sheet"
import { getLogById, type ChatLog } from "@/lib/api"
import { buildLogDiagnostic, renderLogDiagnosticMarkdown } from "@/lib/log-diagnostic"
import { copyToClipboard } from "@/lib/utils"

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
  return {
    ID: 424242,
    CreatedAt: "2026-10-02T10:00:00+08:00",
    Name: "SECRET_NAME",
    TraceID: "SECRET_TRACE",
    SessionID: "SECRET_SESSION",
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
    input_price: 0,
    cache_read_price: 0,
    output_price: 0,
    currency: "SECRET_CURRENCY",
    ...over,
  }
}

beforeEach(async () => {
  vi.clearAllMocks()
  mocked.getLogById.mockResolvedValue(log())
  mocked.copyToClipboard.mockReset().mockResolvedValue(undefined)
  const i18n = (await import("@/i18n")).default
  await i18n.changeLanguage("zh-CN")
})

function renderSheet(props: { log?: ChatLog | null; logId?: number | null; peers?: ChatLog[] }) {
  return render(
    <MemoryRouter>
      <LogDetailSheet {...props} onClose={() => {}} />
    </MemoryRouter>
  )
}

describe("LogDetailSheet · 复制诊断", () => {
  it("未上报缓存时详情和复制诊断都不视为零命中", async () => {
    const user = userEvent.setup()
    renderSheet({ log: log({ prompt_tokens_details: { cached_tokens: 0, cache_unreported: true } }) })
    await user.click(screen.getByRole("button", { name: "复制诊断" }))
    await waitFor(() => expect(mocked.copyToClipboard).toHaveBeenCalledTimes(1))
    const markdown = mocked.copyToClipboard.mock.calls[0][0]
    expect.soft(markdown).toContain("缓存 Token: 未知")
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

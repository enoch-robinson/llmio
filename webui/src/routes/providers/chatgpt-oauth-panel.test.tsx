import { act, fireEvent, render, screen, waitFor } from "@testing-library/react"
import { userEvent } from "@testing-library/user-event"
import { toast } from "sonner"
import { beforeEach, describe, expect, it, vi } from "vitest"

vi.mock("@/routes/providers/chatgpt-api", () => ({
  CHATGPT_OAUTH_PROVIDER_TYPE: "chatgpt-oauth",
  CHATGPT_USAGE_URL: "https://chatgpt.com/settings/usage",
  getChatgptStatus: vi.fn(),
  getFastStats: vi.fn(),
  testChatgptFast: vi.fn(),
  createChatgptPairing: vi.fn(),
  createChatgptLocalLogin: vi.fn(),
  cancelChatgptPairing: vi.fn(),
  refreshChatgpt: vi.fn(),
  syncChatgpt: vi.fn(),
  disconnectChatgpt: vi.fn(),
  fetchChatgptHelper: vi.fn(),
}))

vi.mock("@/lib/utils", async (importOriginal) => {
  const actual = await importOriginal<typeof import("@/lib/utils")>()
  return {
    ...actual,
    copyToClipboard: vi.fn().mockResolvedValue(undefined),
  }
})

vi.mock("sonner", () => ({
  toast: { success: vi.fn(), error: vi.fn() },
}))

import { copyToClipboard } from "@/lib/utils"
import { ChatGptOAuthPanel } from "@/routes/providers/chatgpt-oauth-panel"
import {
  cancelChatgptPairing,
  createChatgptLocalLogin,
  createChatgptPairing,
  disconnectChatgpt,
  fetchChatgptHelper,
  getChatgptStatus,
  getFastStats,
  testChatgptFast,
  refreshChatgpt,
  syncChatgpt,
  type ChatgptStatus,
} from "@/routes/providers/chatgpt-api"

const mocked = {
  getChatgptStatus: vi.mocked(getChatgptStatus),
  createChatgptPairing: vi.mocked(createChatgptPairing),
  createChatgptLocalLogin: vi.mocked(createChatgptLocalLogin),
  cancelChatgptPairing: vi.mocked(cancelChatgptPairing),
  refreshChatgpt: vi.mocked(refreshChatgpt),
  syncChatgpt: vi.mocked(syncChatgpt),
  disconnectChatgpt: vi.mocked(disconnectChatgpt),
  fetchChatgptHelper: vi.mocked(fetchChatgptHelper),
  copyToClipboard: vi.mocked(copyToClipboard),
}

type PanelStatus = ChatgptStatus & { synced_at?: string }

function status(over: Partial<PanelStatus> = {}): PanelStatus {
  return {
    enabled: true,
    connected: false,
    pairing: false,
    pairing_started: false,
    local_pending: false,
    syncing: false,
    provider_id: 0,
    email: "",
    authorized_at: "",
    expires_at: "",
    last_refresh: "",
    status: "disconnected",
    models: [],
    events: [],
    retry_at: "",
    key_mode: "auto",
    disabled_reason: "disabled",
    local_login: false,
    helpers: [],
    ...over,
  }
}

function deferred<T>() {
  let resolve!: (value: T) => void
  let reject!: (reason?: unknown) => void
  const promise = new Promise<T>((res, rej) => {
    resolve = res
    reject = rej
  })
  return { promise, resolve, reject }
}

beforeEach(async () => {
  vi.clearAllMocks()
  mocked.getChatgptStatus.mockResolvedValue(status())
  mocked.createChatgptPairing.mockResolvedValue({ code: "PAIR-1" })
  mocked.createChatgptLocalLogin.mockResolvedValue({
    url: "https://auth.openai.com/oauth/authorize?state=ok",
  })
  mocked.cancelChatgptPairing.mockResolvedValue(undefined)
  mocked.refreshChatgpt.mockResolvedValue(undefined)
  mocked.syncChatgpt.mockResolvedValue(undefined)
  mocked.disconnectChatgpt.mockResolvedValue(undefined)
  mocked.fetchChatgptHelper.mockResolvedValue(new Blob(["helper"]))
  mocked.copyToClipboard.mockResolvedValue(undefined)
  const i18n = (await import("@/i18n")).default
  await i18n.changeLanguage("zh-CN")
})

describe("ChatGPT OAuth 面板 · 状态", () => {
  it("只在确认额外消耗后测试，不重复发送，测试后刷新状态", async () => {
    const user = userEvent.setup()
    const pending = deferred<{ fast_status: "verified" }>()
    vi.mocked(testChatgptFast).mockReturnValue(pending.promise)
    const connected = status({ connected: true, status: "connected", authorized_at: "2026-12-22T09:00:00Z",
      fast_active: 1, fast_concurrency: 2, models: [{ id: "test", name: "Model", fast_status: "declared" }] })
    mocked.getChatgptStatus.mockResolvedValue(connected)
    render(<ChatGptOAuthPanel />)
    const button = await screen.findByRole("button", { name: "测试 Fast" })
    expect(screen.getByText("Fast 并发 1/2")).toBeVisible()
    expect(screen.getByText(/上游声明支持/)).toBeVisible()
    await user.click(button)
    expect(screen.getByText(/额外订阅额度/)).toBeVisible()
    await user.keyboard("{Escape}")
    expect(testChatgptFast).not.toHaveBeenCalled()
    await user.click(button)
    await user.click(screen.getByRole("button", { name: "确认发送测试请求" }))
    expect(testChatgptFast).toHaveBeenCalledWith("test", connected.authorized_at)
    expect(button).toBeDisabled()
    await user.click(button)
    expect(testChatgptFast).toHaveBeenCalledTimes(1)
    mocked.getChatgptStatus.mockResolvedValue({ ...connected, models: [{ id: "test", name: "Model", fast_status: "verified" }] })
    await act(async () => pending.resolve({ fast_status: "verified" }))
    expect(await screen.findByText("Fast: 已验证")).toBeVisible()
    expect(button).toBeEnabled()
  })

  it("Fast 测试失败后刷新账号退避状态，不再允许发送", async () => {
    const user = userEvent.setup()
    const connected = status({ connected: true, status: "connected", authorized_at: "2026-12-22T09:00:00Z",
      models: [{ id: "test", name: "Model" }] })
    mocked.getChatgptStatus.mockResolvedValue(connected)
    vi.mocked(testChatgptFast).mockRejectedValueOnce(new Error("Fast test unavailable"))
    render(<ChatGptOAuthPanel />)
    await user.click(await screen.findByRole("button", { name: "测试 Fast" }))
    mocked.getChatgptStatus.mockResolvedValue({ ...connected, status: "limited",
      retry_at: new Date(Date.now() + 60_000).toISOString() })
    await user.click(screen.getByRole("button", { name: "确认发送测试请求" }))
    expect(await screen.findByText("请求受限")).toBeVisible()
    expect(screen.queryByRole("button", { name: "测试 Fast" })).not.toBeInTheDocument()
    expect(testChatgptFast).toHaveBeenCalledTimes(1)
  })

  it("探测和状态刷新都失败时只允许重读，不使用过期的已连接状态", async () => {
    const user = userEvent.setup()
    const connected = status({ connected: true, status: "connected", authorized_at: "2026-12-22T09:00:00Z",
      models: [{ id: "test", name: "Model" }] })
    mocked.getChatgptStatus.mockResolvedValue(connected)
    const probe = deferred<{ fast_status: "verified" }>()
    const stale = deferred<typeof connected>()
    vi.mocked(testChatgptFast).mockReturnValueOnce(probe.promise)
    const { rerender } = render(<ChatGptOAuthPanel open />)
    await user.click(await screen.findByRole("button", { name: "测试 Fast" }))
    await user.click(screen.getByRole("button", { name: "确认发送测试请求" }))
    rerender(<ChatGptOAuthPanel open={false} />)
    mocked.getChatgptStatus.mockReturnValueOnce(stale.promise).mockRejectedValueOnce(new Error("offline"))
    rerender(<ChatGptOAuthPanel open />)
    await act(async () => probe.reject(new Error("Fast test unavailable")))
    expect(await screen.findByText("ChatGPT OAuth 状态加载失败")).toBeVisible()
    await act(async () => stale.resolve(connected))
    expect(screen.queryByRole("button", { name: "测试 Fast" })).not.toBeInTheDocument()
    await user.click(screen.getByRole("button", { name: /重试/ }))
    expect(await screen.findByRole("button", { name: "测试 Fast" })).toBeEnabled()
    expect(testChatgptFast).toHaveBeenCalledTimes(1)
  })

  it("统计绑定面板授权，过期后清除旧数据并刷新账号，新账号需重新展开", async () => {
    const user = userEvent.setup()
    const first = status({ connected: true, status: "connected", authorized_at: "2026-12-22T09:00:00Z" })
    const next = { ...first, authorized_at: "2026-12-23T10:00:00Z", email: "b***@example.com" }
    mocked.getChatgptStatus.mockResolvedValueOnce(first).mockResolvedValue(next)
    const stats = { requests: 10, fast_requests: 4, verified: 3, downgraded: 1, fast_tokens: 120,
      fast_first_ms: 0, standard_first_ms: 222, fast_tps: 12, standard_tps: 8 }
    vi.mocked(getFastStats).mockResolvedValueOnce(stats)
      .mockRejectedValueOnce(new Error("ChatGPT authorization changed"))
      .mockResolvedValueOnce({ ...stats, requests: 0 })
    render(<ChatGptOAuthPanel />)
    const button = await screen.findByRole("button", { name: "最近 24 小时统计" })
    await user.click(button)
    expect(await screen.findByText("4 / 10 (40%)")).toBeVisible()
    await user.click(button)
    await user.click(button)
    await waitFor(() => expect(mocked.getChatgptStatus).toHaveBeenCalledTimes(2))
    expect(await screen.findByText(next.email)).toBeVisible()
    expect(screen.queryByText("4 / 10 (40%)")).not.toBeInTheDocument()
    expect(vi.mocked(getFastStats).mock.calls).toEqual([[first.authorized_at], [first.authorized_at]])
    await user.click(screen.getByRole("button", { name: "最近 24 小时统计" }))
    expect(getFastStats).toHaveBeenLastCalledWith(next.authorized_at)
    expect(await screen.findByText("最近 24 小时没有可统计的档位记录。")).toBeVisible()
  })

  it("受限时不允许测试，统计展开才读取，空日志不显示误导百分比", async () => {
    const user = userEvent.setup()
    mocked.getChatgptStatus.mockResolvedValue(status({ connected: true, status: "restricted",
      authorized_at: "2026-12-22T09:00:00Z", models: [{ id: "test", name: "Model" }] }))
    const data = { requests: 10, fast_requests: 4, verified: 3, downgraded: 1, fast_tokens: 120,
      fast_first_ms: 0, standard_first_ms: 222, fast_tps: 12, standard_tps: 8 }
    vi.mocked(getFastStats).mockResolvedValueOnce({ ...data, requests: 0 }).mockResolvedValueOnce(data)
    render(<ChatGptOAuthPanel />)
    const button = await screen.findByRole("button", { name: "最近 24 小时统计" })
    expect(screen.queryByRole("button", { name: "测试 Fast" })).not.toBeInTheDocument()
    expect(getFastStats).not.toHaveBeenCalled()
    await user.click(button)
    expect(await screen.findByText("最近 24 小时没有可统计的档位记录。")).toBeVisible()
    expect(screen.queryByText(/%/)).not.toBeInTheDocument()
    await user.click(button)
    await user.click(button)
    expect(await screen.findByText("4 / 10 (40%)")).toBeVisible()
    expect(screen.getByText("3 (75%)")).toBeVisible()
    expect(screen.getByText("—")).toBeVisible()
    expect(screen.getByText("222")).toBeVisible()
    expect(testChatgptFast).not.toHaveBeenCalled()
  })

  it("未启用时按原因提示，不要求默认手填加密密钥", async () => {
    mocked.getChatgptStatus.mockResolvedValue(
      status({ enabled: false, status: "disabled", disabled_reason: "admin_required" })
    )

    render(<ChatGptOAuthPanel />)

    expect(await screen.findByText(/需要管理员 Token/)).toBeInTheDocument()
    expect(screen.getByText(/设置 TOKEN 后重启/)).toBeInTheDocument()
    expect(screen.queryByText(/LLMIO_CREDENTIAL_ENCRYPTION_KEY/)).not.toBeInTheDocument()
    expect(screen.queryByRole("button", { name: "连接 ChatGPT" })).not.toBeInTheDocument()
  })

  it("未连接时直接显示备份说明，切换展示自动/自定义加密模式与备份提示", async () => {
    const user = userEvent.setup()
    mocked.getChatgptStatus.mockResolvedValue(
      status({ status: "disconnected", key_mode: "auto" })
    )
    const { unmount } = render(<ChatGptOAuthPanel />)

    expect(await screen.findByText("未连接")).toBeInTheDocument()
    expect(screen.queryByRole("button", { name: "更多操作" })).not.toBeInTheDocument()
    expect(screen.queryByText(/自动加密/)).not.toBeInTheDocument()
    expect(screen.queryByText(/\.credential\.key/)).not.toBeInTheDocument()
    await user.click(screen.getByRole("button", { name: /备份说明/ }))
    expect(await screen.findByText(/自动加密/)).toBeInTheDocument()
    expect(screen.getByText(/\.credential\.key/)).toBeInTheDocument()
    expect(screen.getByText(/必须先恢复该文件，不能直接重新授权/)).toBeInTheDocument()
    await user.click(screen.getByRole("button", { name: /备份说明/ }))
    await waitFor(() => expect(screen.queryByText(/自动加密/)).not.toBeInTheDocument())
    unmount()

    mocked.getChatgptStatus.mockResolvedValue(
      status({ status: "disconnected", key_mode: "custom" })
    )
    render(<ChatGptOAuthPanel />)

    expect(await screen.findByText("未连接")).toBeInTheDocument()
    expect(screen.queryByText(/自定义加密/)).not.toBeInTheDocument()
    expect(screen.queryByText(/LLMIO_CREDENTIAL_ENCRYPTION_KEY/)).not.toBeInTheDocument()
    await user.click(screen.getByRole("button", { name: /备份说明/ }))
    expect((await screen.findAllByText(/自定义加密/)).length).toBeGreaterThan(0)
    expect(screen.getByText(/LLMIO_CREDENTIAL_ENCRYPTION_KEY/)).toBeInTheDocument()
    expect(screen.getByText(/必须先恢复原密钥/)).toBeInTheDocument()
  })

  it.each([
    ["disabled", "未启用"],
    ["disconnected", "未连接"],
    ["connected", "已连接"],
    ["reauthorize", "需要重新授权"],
    ["limited", "请求受限"],
    ["refresh_failed", "刷新失败"],
    ["sync_failed", "同步失败"],
    ["restricted", "账号受限"],
  ] as const)("显示状态 %s 的文案", async (statusValue, label) => {
    mocked.getChatgptStatus.mockResolvedValue(
      status({
        enabled: statusValue !== "disabled",
        connected: statusValue !== "disabled" && statusValue !== "disconnected",
        status: statusValue,
        provider_id: statusValue === "disconnected" || statusValue === "disabled" ? 0 : 11,
      })
    )

    render(<ChatGptOAuthPanel />)

    expect(await screen.findByText(label)).toBeInTheDocument()
  })

  it("状态读取失败时显示原文与重试入口", async () => {
    const user = userEvent.setup()
    mocked.getChatgptStatus.mockRejectedValueOnce(new Error("网关超时"))

    render(<ChatGptOAuthPanel />)

    expect(await screen.findByText("ChatGPT OAuth 状态加载失败")).toBeInTheDocument()
    expect(screen.getByText("网关超时")).toBeInTheDocument()

    mocked.getChatgptStatus.mockResolvedValue(status({ status: "disconnected" }))
    await user.click(screen.getByRole("button", { name: /重试/ }))

    expect(await screen.findByRole("button", { name: "连接 ChatGPT" })).toBeInTheDocument()
  })

  it("已连接时直接展示账号与模型，隐藏无关信息，操作收进更多操作菜单", async () => {
    const user = userEvent.setup()
    mocked.getChatgptStatus.mockResolvedValue(
      status({
        connected: true,
        provider_id: 42,
        email: "a***@example.com",
        authorized_at: "2026-12-22T09:00:00Z",
        expires_at: "2026-12-23T09:00:00Z",
        last_refresh: "2026-12-22T10:00:00Z",
        status: "connected",
        models: [{ id: "gpt-5", name: "GPT-5" }],
        events: [{ time: "2026-12-22T10:00:00Z", action: "authorized" }],
      })
    )

    render(<ChatGptOAuthPanel />)

    expect(await screen.findByText("已连接")).toBeInTheDocument()
    expect(screen.getByText("a***@example.com")).toBeInTheDocument()
    expect(screen.getByRole("button", { name: "快速创建模型与密钥" })).toBeInTheDocument()
    expect(screen.getByRole("button", { name: "同步模型" })).toBeInTheDocument()
    expect(screen.getByRole("button", { name: "更多操作" })).toBeInTheDocument()
    expect(screen.getByText("GPT-5")).toBeInTheDocument()
    expect(screen.queryByRole("button", { name: "详细信息" })).not.toBeInTheDocument()
    expect(screen.queryByRole("button", { name: "刷新凭据" })).not.toBeInTheDocument()
    expect(screen.queryByRole("button", { name: "备份说明" })).not.toBeInTheDocument()
    expect(screen.queryByRole("button", { name: "解除授权" })).not.toBeInTheDocument()
    const usageLink = screen.getByRole("link", { name: "官方用量" })
    expect(usageLink).toHaveAttribute("href", "https://chatgpt.com/settings/usage")
    expect(usageLink).toHaveAttribute("target", "_blank")
    expect(usageLink).toHaveAttribute("rel", "noopener noreferrer")
    expect(screen.getByRole("link", { name: "用量分析" })).toHaveAttribute(
      "href",
      "/analytics/chatgpt"
    )
    expect(screen.queryByRole("link", { name: /ChatGPT 设置/ })).not.toBeInTheDocument()
    expect(screen.queryByText(/AllowAll Key/)).not.toBeInTheDocument()
    expect(screen.queryByText("供应商 ID 42")).not.toBeInTheDocument()
    expect(screen.queryByText("最后授权时间")).not.toBeInTheDocument()
    expect(screen.queryByText("凭据过期时间")).not.toBeInTheDocument()
    expect(screen.queryByText("上次刷新")).not.toBeInTheDocument()
    expect(screen.queryByText("authorized")).not.toBeInTheDocument()
    expect(screen.queryByText("授权事件")).not.toBeInTheDocument()

    await user.click(screen.getByRole("button", { name: "更多操作" }))
    expect(await screen.findByRole("button", { name: "刷新凭据" })).toBeInTheDocument()
    expect(screen.getByRole("button", { name: "备份说明" })).toBeInTheDocument()
    expect(screen.getByRole("button", { name: "解除授权" })).toBeInTheDocument()

    await user.click(screen.getByRole("button", { name: "刷新凭据" }))
    await waitFor(() => expect(mocked.refreshChatgpt).toHaveBeenCalledTimes(1))
    expect(screen.queryByRole("button", { name: "解除授权" })).not.toBeInTheDocument()

    await waitFor(() =>
      expect(screen.getByRole("button", { name: "同步模型" })).toBeEnabled()
    )
    await user.click(screen.getByRole("button", { name: "同步模型" }))
    await waitFor(() => expect(mocked.syncChatgpt).toHaveBeenCalledTimes(1))
  })

  it("Go 零值时间不会显示成 0001 年，零值上次同步也不显示", async () => {
    mocked.getChatgptStatus.mockResolvedValue(
      status({
        connected: true,
        provider_id: 42,
        authorized_at: "0001-01-01T00:00:00Z",
        expires_at: "0001-01-01T00:00:00Z",
        last_refresh: "0001-01-01T00:00:00Z",
        synced_at: "0001-01-01T00:00:00Z",
        status: "connected",
        models: [{ id: "gpt-5", name: "GPT-5" }],
      })
    )

    render(<ChatGptOAuthPanel />)

    expect(await screen.findByText("已连接")).toBeInTheDocument()
    expect(screen.getByText("GPT-5")).toBeInTheDocument()
    expect(screen.queryByText(/0001/)).not.toBeInTheDocument()
    expect(screen.queryByText(/上次同步/)).not.toBeInTheDocument()
    expect(screen.queryByText("供应商 ID 42")).not.toBeInTheDocument()
  })

  it("账号模型直接展示标题与数量，上次同步仅在有值时显示", async () => {
    mocked.getChatgptStatus.mockResolvedValue(
      status({
        connected: true,
        provider_id: 42,
        status: "connected",
        synced_at: "2026-12-22T09:30:00Z",
        models: [
          { id: "gpt-5", name: "GPT-5" },
          { id: "gpt-6", name: "GPT-6" },
        ],
      })
    )

    const { unmount } = render(<ChatGptOAuthPanel />)

    expect(await screen.findByText("已连接")).toBeInTheDocument()
    const title = screen.getByText(/账号模型/)
    const modelsSection = title.closest("section") ?? title.parentElement!
    expect(modelsSection.textContent).toMatch(/(^|\D)2(\D|$)/)
    expect(screen.getByText("GPT-5")).toBeInTheDocument()
    expect(screen.getByText("GPT-6")).toBeInTheDocument()
    expect(screen.getByText(/上次同步：/)).toBeInTheDocument()
    unmount()

    mocked.getChatgptStatus.mockResolvedValue(
      status({
        connected: true,
        provider_id: 42,
        status: "connected",
        models: [{ id: "gpt-5", name: "GPT-5" }],
      })
    )

    render(<ChatGptOAuthPanel />)

    expect(await screen.findByText("已连接")).toBeInTheDocument()
    expect(screen.getByText("GPT-5")).toBeInTheDocument()
    expect(screen.queryByText(/上次同步/)).not.toBeInTheDocument()
  })

  it("仅限流且重试时间在未来时显示下次重试时间", async () => {
    const future = new Date(Date.now() + 10 * 60_000).toISOString()
    const past = new Date(Date.now() - 10 * 60_000).toISOString()

    mocked.getChatgptStatus.mockResolvedValueOnce(
      status({ connected: true, provider_id: 42, status: "limited", retry_at: future })
    )
    const { unmount } = render(<ChatGptOAuthPanel />)

    expect(await screen.findByText("请求受限")).toBeInTheDocument()
    expect(
      screen.getByText("ChatGPT 暂时限制了请求，请稍后重试。")
    ).toBeInTheDocument()
    expect(screen.getByText(/下次重试：/)).toBeInTheDocument()
    unmount()

    mocked.getChatgptStatus.mockResolvedValueOnce(
      status({ connected: true, provider_id: 42, status: "limited", retry_at: past })
    )
    const { unmount: unmountPast } = render(<ChatGptOAuthPanel />)

    expect(await screen.findByText("请求受限")).toBeInTheDocument()
    expect(screen.queryByText(/下次重试/)).not.toBeInTheDocument()
    unmountPast()

    mocked.getChatgptStatus.mockResolvedValueOnce(
      status({ connected: true, provider_id: 42, status: "connected", retry_at: future })
    )
    render(<ChatGptOAuthPanel />)

    expect(await screen.findByText("已连接")).toBeInTheDocument()
    expect(screen.queryByText(/下次重试/)).not.toBeInTheDocument()
  })

  it.each([
    ["exhausted", "已达用量上限", false],
    ["temporary", "订阅暂不可用", true],
  ] as const)("区分订阅暂停与临时退避：%s", async (state, label, retry) => {
    mocked.getChatgptStatus.mockResolvedValue(status({
      connected: true, provider_id: 42, status: state,
      retry_at: new Date(Date.now() + 60_000).toISOString(),
      events: [{ time: "2026-12-22T10:00:00Z", action: "upstream_sse", code: "subscription_sharing_usage_unavailable" }],
    }))
    render(<ChatGptOAuthPanel />)
    expect(await screen.findByText(label)).toBeInTheDocument()
    expect(Boolean(screen.queryByText(/下次重试/))).toBe(retry)
    expect(screen.getByText(/subscription_sharing_usage_unavailable/)).toBeInTheDocument()
    if (!retry) expect(screen.getByRole("button", { name: "同步模型" })).toBeEnabled()
  })

  it("刷新失败状态直接显示刷新凭据，不藏在更多操作里", async () => {
    mocked.getChatgptStatus.mockResolvedValue(
      status({ connected: true, provider_id: 42, status: "refresh_failed" })
    )

    render(<ChatGptOAuthPanel />)

    expect(await screen.findByText("刷新失败")).toBeInTheDocument()
    expect(screen.getByRole("button", { name: "刷新凭据" })).toBeVisible()
  })

  it("解除授权需要确认，并通知供应商列表刷新", async () => {
    const user = userEvent.setup()
    const onProvidersChanged = vi.fn()
    mocked.getChatgptStatus.mockResolvedValue(
      status({ connected: true, provider_id: 42, status: "connected" })
    )

    render(<ChatGptOAuthPanel onProvidersChanged={onProvidersChanged} />)

    await user.click(await screen.findByRole("button", { name: "更多操作" }))
    await user.click(await screen.findByRole("button", { name: "解除授权" }))
    expect(await screen.findByText("解除 ChatGPT OAuth 授权？")).toBeInTheDocument()

    mocked.getChatgptStatus.mockResolvedValue(status({ status: "disconnected" }))
    await user.click(screen.getByRole("button", { name: "确认解除" }))

    await waitFor(() => expect(mocked.disconnectChatgpt).toHaveBeenCalledTimes(1))
    await waitFor(() => expect(onProvidersChanged).toHaveBeenCalledTimes(1))
    expect(await screen.findByRole("button", { name: "连接 ChatGPT" })).toBeInTheDocument()
  })

  it("撤销失败（本地已清除但远程撤销返回 400）后仍重取实际状态", async () => {
    const user = userEvent.setup()
    const onProvidersChanged = vi.fn()
    mocked.getChatgptStatus.mockResolvedValueOnce(
      status({ connected: true, provider_id: 42, status: "connected" })
    )

    render(<ChatGptOAuthPanel onProvidersChanged={onProvidersChanged} />)

    await user.click(await screen.findByRole("button", { name: "更多操作" }))
    await user.click(await screen.findByRole("button", { name: "解除授权" }))
    mocked.disconnectChatgpt.mockRejectedValueOnce(
      new Error("local credentials cleared; revoke access in ChatGPT settings")
    )
    mocked.getChatgptStatus.mockResolvedValueOnce(status({ status: "disconnected" }))
    await user.click(screen.getByRole("button", { name: "确认解除" }))

    await waitFor(() => expect(mocked.getChatgptStatus).toHaveBeenCalledTimes(2))
    await waitFor(() => expect(onProvidersChanged).toHaveBeenCalledTimes(1))
    expect(await screen.findByRole("button", { name: "连接 ChatGPT" })).toBeInTheDocument()
    expect(toast.error).toHaveBeenCalledWith(
      "解除授权失败：local credentials cleared; revoke access in ChatGPT settings"
    )
  })

  it("刷新凭据失败后仍重取实际状态", async () => {
    const user = userEvent.setup()
    mocked.getChatgptStatus.mockResolvedValueOnce(
      status({ connected: true, provider_id: 42, status: "connected" })
    )

    render(<ChatGptOAuthPanel />)

    await user.click(await screen.findByRole("button", { name: "更多操作" }))
    await screen.findByRole("button", { name: "刷新凭据" })
    mocked.refreshChatgpt.mockRejectedValueOnce(new Error("refresh unavailable"))
    mocked.getChatgptStatus.mockResolvedValueOnce(
      status({ connected: true, provider_id: 42, status: "refresh_failed" })
    )
    await user.click(screen.getByRole("button", { name: "刷新凭据" }))

    await waitFor(() => expect(mocked.refreshChatgpt).toHaveBeenCalledTimes(1))
    await waitFor(() => expect(mocked.getChatgptStatus).toHaveBeenCalledTimes(2))
    expect(await screen.findByText("刷新失败")).toBeInTheDocument()
    expect(screen.getByText(/自动刷新凭据失败/)).toBeInTheDocument()
  })

  it("同步失败后仍重取实际状态并给出清晰提示", async () => {
    const user = userEvent.setup()
    mocked.getChatgptStatus.mockResolvedValueOnce(
      status({ connected: true, provider_id: 42, status: "connected" })
    )

    render(<ChatGptOAuthPanel />)

    await screen.findByRole("button", { name: "同步模型" })
    mocked.syncChatgpt.mockRejectedValueOnce(new Error("sync unavailable"))
    mocked.getChatgptStatus.mockResolvedValueOnce(
      status({ connected: true, provider_id: 42, status: "sync_failed" })
    )
    await user.click(screen.getByRole("button", { name: "同步模型" }))

    await waitFor(() => expect(mocked.syncChatgpt).toHaveBeenCalledTimes(1))
    await waitFor(() => expect(mocked.getChatgptStatus).toHaveBeenCalledTimes(2))
    expect(await screen.findByText("同步失败")).toBeInTheDocument()
    expect(screen.getByText(/模型列表未更新/)).toBeInTheDocument()
    expect(toast.error).toHaveBeenCalledWith("同步 ChatGPT 模型失败：sync unavailable")
  })

  it("账号资格或策略受限时不引导循环登录，并保留手动同步入口", async () => {
    const user = userEvent.setup()
    mocked.getChatgptStatus.mockResolvedValue(
      status({ connected: true, provider_id: 42, status: "restricted" })
    )

    render(<ChatGptOAuthPanel />)

    expect(await screen.findByText("账号受限")).toBeInTheDocument()
    expect(screen.getByText(/核对账号资格/)).toBeInTheDocument()
    expect(screen.queryByRole("button", { name: "重新授权" })).not.toBeInTheDocument()
    expect(screen.queryByRole("button", { name: "连接 ChatGPT" })).not.toBeInTheDocument()

    const sync = screen.getByRole("button", { name: "同步模型" })
    expect(sync).toBeEnabled()
    await user.click(sync)
    await waitFor(() => expect(mocked.syncChatgpt).toHaveBeenCalledTimes(1))
  })
})

describe("ChatGPT OAuth 面板 · 弹窗", () => {
  it("关闭弹窗后仍继续读取状态并完成配对轮询", async () => {
    vi.useFakeTimers()
    try {
      const onProvidersChanged = vi.fn()
      const onStatusChange = vi.fn()
      mocked.getChatgptStatus.mockResolvedValueOnce(status({ status: "disconnected" }))

      const { rerender } = render(
        <ChatGptOAuthPanel
          open
          onOpenChange={vi.fn()}
          onStatusChange={onStatusChange}
          onProvidersChanged={onProvidersChanged}
        />
      )
      await act(async () => {})
      const dialog = screen.getByRole("dialog", { name: "ChatGPT OAuth" })
      expect(dialog).toHaveAccessibleDescription("查看连接状态，管理 ChatGPT 账号授权。")
      expect(dialog).toHaveClass("grid-cols-1")
      expect(screen.getByRole("button", { name: "连接 ChatGPT" })).toBeInTheDocument()

      fireEvent.click(screen.getByRole("button", { name: "连接 ChatGPT" }))
      await act(async () => {})
      expect(screen.getByText("PAIR-1")).toBeInTheDocument()

      rerender(
        <ChatGptOAuthPanel
          open={false}
          onOpenChange={vi.fn()}
          onStatusChange={onStatusChange}
          onProvidersChanged={onProvidersChanged}
        />
      )
      await act(async () => {})
      expect(screen.queryByRole("dialog")).not.toBeInTheDocument()

      mocked.getChatgptStatus.mockResolvedValueOnce(
        status({
          connected: true,
          pairing: false,
          syncing: false,
          provider_id: 42,
          status: "connected",
          authorized_at: "2026-12-22T10:00:00Z",
          email: "a***@example.com",
        })
      )
      await act(async () => {
        await vi.advanceTimersByTimeAsync(2000)
      })
      await act(async () => {})

      expect(mocked.getChatgptStatus).toHaveBeenCalledTimes(2)
      expect(onProvidersChanged).toHaveBeenCalledTimes(1)
      expect(toast.success).toHaveBeenCalledWith("ChatGPT 账号已连接")
      expect(onStatusChange).toHaveBeenLastCalledWith(
        expect.objectContaining({ status: "connected", email: "a***@example.com" })
      )

      mocked.getChatgptStatus.mockResolvedValueOnce(
        status({
          connected: true,
          pairing: false,
          syncing: false,
          provider_id: 42,
          status: "connected",
          authorized_at: "2026-12-22T10:00:00Z",
          email: "a***@example.com",
        })
      )
      rerender(
        <ChatGptOAuthPanel
          open
          onOpenChange={vi.fn()}
          onStatusChange={onStatusChange}
          onProvidersChanged={onProvidersChanged}
        />
      )
      await act(async () => {})
      expect(mocked.getChatgptStatus).toHaveBeenCalledTimes(3)
      expect(screen.getByRole("dialog")).toBeInTheDocument()
      expect(screen.getByText("a***@example.com")).toBeInTheDocument()
    } finally {
      vi.useRealTimers()
    }
  })
})

describe("ChatGPT OAuth 面板 · 配对授权", () => {
  it("发起配对后展示配对码与运行命令，取消时调用 DELETE /pair", async () => {
    const user = userEvent.setup()

    render(<ChatGptOAuthPanel />)

    await user.click(await screen.findByRole("button", { name: "连接 ChatGPT" }))
    const code = await screen.findByText("PAIR-1")
    expect(code).toBeInTheDocument()
    expect(code).toHaveClass("break-all")
    expect(
      screen.getByText(`llmio-auth -server ${window.location.origin}`)
    ).toBeInTheDocument()

    await user.click(screen.getByRole("button", { name: "取消授权" }))

    await waitFor(() => expect(mocked.cancelChatgptPairing).toHaveBeenCalledTimes(1))
    await waitFor(() => expect(screen.queryByText("PAIR-1")).not.toBeInTheDocument())
  })

  it("已有连接重授权时，connected 仍为 true 也不误判成功，直到 authorized_at 变化且 pairing 结束", async () => {
    vi.useFakeTimers()
    try {
      const onProvidersChanged = vi.fn()
      const oldAuthorizedAt = "2026-01-01T00:00:00Z"
      mocked.getChatgptStatus.mockResolvedValueOnce(
        status({
          connected: true,
          provider_id: 42,
          status: "reauthorize",
          authorized_at: oldAuthorizedAt,
        })
      )

      render(<ChatGptOAuthPanel onProvidersChanged={onProvidersChanged} />)
      await act(async () => {})

      fireEvent.click(screen.getByRole("button", { name: "重新授权" }))
      await act(async () => {})
      expect(screen.getByText("PAIR-1")).toBeInTheDocument()

      // Still connected while reauthorizing: must keep waiting.
      mocked.getChatgptStatus.mockResolvedValueOnce(
        status({
          connected: true,
          pairing: true,
          provider_id: 42,
          status: "connected",
          authorized_at: oldAuthorizedAt,
        })
      )
      await act(async () => {
        await vi.advanceTimersByTimeAsync(2000)
      })
      await act(async () => {})
      expect(screen.getByText("PAIR-1")).toBeInTheDocument()
      expect(onProvidersChanged).not.toHaveBeenCalled()
      expect(toast.success).not.toHaveBeenCalledWith("ChatGPT 账号已连接")

      mocked.getChatgptStatus.mockResolvedValueOnce(
        status({
          connected: true,
          pairing: false,
          provider_id: 42,
          status: "connected",
          authorized_at: "2026-12-22T10:00:00Z",
          email: "a***@example.com",
          models: [{ id: "gpt-5", name: "GPT-5" }],
        })
      )
      await act(async () => {
        await vi.advanceTimersByTimeAsync(2000)
      })
      await act(async () => {})

      expect(screen.queryByText("PAIR-1")).not.toBeInTheDocument()
      expect(screen.getByText("a***@example.com")).toBeInTheDocument()
      expect(onProvidersChanged).toHaveBeenCalledTimes(1)
      expect(toast.success).toHaveBeenCalledWith("ChatGPT 账号已连接")
    } finally {
      vi.useRealTimers()
    }
  })

  it("配对结束但 authorized_at 未变化时不误报成功", async () => {
    vi.useFakeTimers()
    try {
      const onProvidersChanged = vi.fn()
      const oldAuthorizedAt = "2026-01-01T00:00:00Z"
      mocked.getChatgptStatus.mockResolvedValueOnce(
        status({
          connected: true,
          provider_id: 42,
          status: "reauthorize",
          authorized_at: oldAuthorizedAt,
        })
      )

      render(<ChatGptOAuthPanel onProvidersChanged={onProvidersChanged} />)
      await act(async () => {})

      fireEvent.click(screen.getByRole("button", { name: "重新授权" }))
      await act(async () => {})
      expect(screen.getByText("PAIR-1")).toBeInTheDocument()

      // Pairing expired or was cancelled elsewhere: connected stays true but
      // authorized_at did not change, so this must not count as success.
      mocked.getChatgptStatus.mockResolvedValueOnce(
        status({
          connected: true,
          pairing: false,
          provider_id: 42,
          status: "connected",
          authorized_at: oldAuthorizedAt,
          email: "a***@example.com",
        })
      )
      await act(async () => {
        await vi.advanceTimersByTimeAsync(2000)
      })
      await act(async () => {})

      expect(screen.queryByText("PAIR-1")).not.toBeInTheDocument()
      expect(onProvidersChanged).not.toHaveBeenCalled()
      expect(toast.success).not.toHaveBeenCalledWith("ChatGPT 账号已连接")
      expect(toast.error).toHaveBeenCalledWith(
        "授权未完成（已取消或已过期），请重新发起授权。"
      )
    } finally {
      vi.useRealTimers()
    }
  })

  it("助手领取配对码后隐藏一次性码并提示需要重新发起授权", async () => {
    vi.useFakeTimers()
    try {
      mocked.getChatgptStatus.mockResolvedValueOnce(status({ status: "disconnected" }))

      render(<ChatGptOAuthPanel />)
      await act(async () => {})

      fireEvent.click(screen.getByRole("button", { name: "连接 ChatGPT" }))
      await act(async () => {})
      expect(screen.getByText("PAIR-1")).toBeInTheDocument()

      mocked.getChatgptStatus.mockResolvedValueOnce(
        status({ pairing: true, pairing_started: true, status: "disconnected" })
      )
      await act(async () => {
        await vi.advanceTimersByTimeAsync(2000)
      })
      await act(async () => {})

      expect(screen.queryByText("PAIR-1")).not.toBeInTheDocument()
      expect(screen.queryByRole("button", { name: "复制配对码" })).not.toBeInTheDocument()
      expect(screen.getByText(/请重新发起授权/)).toBeInTheDocument()
      expect(screen.getByRole("button", { name: "取消授权" })).toBeInTheDocument()
    } finally {
      vi.useRealTimers()
    }
  })

  it("授权完成但同步未结束时继续轮询，直到同步结束", async () => {
    vi.useFakeTimers()
    try {
      const onProvidersChanged = vi.fn()
      const oldAuthorizedAt = "2026-01-01T00:00:00Z"
      mocked.getChatgptStatus.mockResolvedValueOnce(
        status({
          connected: true,
          provider_id: 42,
          status: "reauthorize",
          authorized_at: oldAuthorizedAt,
        })
      )

      render(<ChatGptOAuthPanel onProvidersChanged={onProvidersChanged} />)
      await act(async () => {})

      fireEvent.click(screen.getByRole("button", { name: "重新授权" }))
      await act(async () => {})
      expect(screen.getByText("PAIR-1")).toBeInTheDocument()

      mocked.getChatgptStatus.mockResolvedValueOnce(
        status({
          connected: true,
          pairing: false,
          syncing: true,
          provider_id: 42,
          status: "connected",
          authorized_at: "2026-12-22T10:00:00Z",
          email: "a***@example.com",
        })
      )
      await act(async () => {
        await vi.advanceTimersByTimeAsync(2000)
      })
      await act(async () => {})

      expect(screen.queryByText("PAIR-1")).not.toBeInTheDocument()
      expect(toast.success).toHaveBeenCalledWith("ChatGPT 账号已连接")
      expect(onProvidersChanged).toHaveBeenCalledTimes(1)
      expect(screen.getByText(/正在同步可用模型/)).toBeInTheDocument()

      mocked.getChatgptStatus.mockResolvedValueOnce(
        status({
          connected: true,
          pairing: false,
          syncing: false,
          provider_id: 42,
          status: "connected",
          authorized_at: "2026-12-22T10:00:00Z",
          email: "a***@example.com",
          models: [{ id: "gpt-5", name: "GPT-5" }],
        })
      )
      await act(async () => {
        await vi.advanceTimersByTimeAsync(2000)
      })
      await act(async () => {})
      expect(screen.getByText("GPT-5")).toBeInTheDocument()
      expect(mocked.getChatgptStatus).toHaveBeenCalledTimes(3)
      expect(toast.success).toHaveBeenCalledTimes(1)
    } finally {
      vi.useRealTimers()
    }
  })

  it("较早的轮询结果不会覆盖较新的状态", async () => {
    vi.useFakeTimers()
    try {
      mocked.getChatgptStatus.mockResolvedValueOnce(
        status({ connected: true, provider_id: 42, status: "connected", syncing: true })
      )

      render(<ChatGptOAuthPanel />)
      await act(async () => {})

      const stale = deferred<ChatgptStatus>()
      const newer = deferred<ChatgptStatus>()
      mocked.getChatgptStatus.mockReturnValueOnce(stale.promise)
      await act(async () => {
        await vi.advanceTimersByTimeAsync(2000)
      })

      mocked.getChatgptStatus.mockReturnValueOnce(newer.promise)
      await act(async () => {
        fireEvent.click(screen.getByRole("button", { name: "更多操作" }))
      })
      await act(async () => {})
      fireEvent.click(screen.getByRole("button", { name: "刷新凭据" }))
      await act(async () => {})
      expect(mocked.getChatgptStatus).toHaveBeenCalledTimes(3)

      await act(async () => {
        newer.resolve(
          status({
            connected: true,
            pairing: false,
            syncing: false,
            provider_id: 42,
            status: "connected",
            models: [{ id: "new-model", name: "New Model" }],
          })
        )
      })
      await act(async () => {})

      await act(async () => {
        stale.resolve(
          status({
            connected: true,
            pairing: false,
            syncing: true,
            provider_id: 42,
            status: "connected",
            models: [{ id: "old-model", name: "Old Model" }],
          })
        )
      })
      await act(async () => {})
      expect(screen.getByText("New Model")).toBeInTheDocument()
      expect(screen.queryByText("Old Model")).not.toBeInTheDocument()
      expect(screen.queryByText(/正在同步可用模型/)).not.toBeInTheDocument()
    } finally {
      vi.useRealTimers()
    }
  })

  it("一次轮询请求挂起不会让后续状态永久陈旧", async () => {
    vi.useFakeTimers()
    try {
      const onProvidersChanged = vi.fn()
      mocked.getChatgptStatus.mockResolvedValueOnce(status({ status: "disconnected" }))

      render(<ChatGptOAuthPanel onProvidersChanged={onProvidersChanged} />)
      await act(async () => {})

      fireEvent.click(screen.getByRole("button", { name: "连接 ChatGPT" }))
      await act(async () => {})
      expect(screen.getByText("PAIR-1")).toBeInTheDocument()

      const hanging = deferred<ChatgptStatus>()
      mocked.getChatgptStatus.mockReturnValueOnce(hanging.promise)
      await act(async () => {
        await vi.advanceTimersByTimeAsync(2000)
      })

      mocked.getChatgptStatus.mockResolvedValueOnce(
        status({
          connected: true,
          pairing: false,
          syncing: false,
          provider_id: 42,
          status: "connected",
          authorized_at: "2026-12-22T10:00:00Z",
          email: "a***@example.com",
        })
      )
      await act(async () => {
        await vi.advanceTimersByTimeAsync(2000)
      })
      await act(async () => {})

      expect(screen.queryByText("PAIR-1")).not.toBeInTheDocument()
      expect(screen.getByText("a***@example.com")).toBeInTheDocument()
      expect(toast.success).toHaveBeenCalledWith("ChatGPT 账号已连接")
      expect(mocked.getChatgptStatus).toHaveBeenCalledTimes(3)
    } finally {
      vi.useRealTimers()
    }
  })
})

describe("ChatGPT OAuth 面板 · 本机直接授权", () => {
  it("本机授权只打开校验过的官方地址，并在新标签页打开，可取消", async () => {
    vi.useFakeTimers()
    try {
      mocked.getChatgptStatus.mockResolvedValueOnce(
        status({ status: "disconnected", local_login: true })
      )
      render(<ChatGptOAuthPanel />)
      await act(async () => {})

      fireEvent.click(screen.getByRole("button", { name: "本机直接授权" }))
      await act(async () => {})

      expect(screen.queryByText("未连接")).not.toBeInTheDocument()
      expect(mocked.createChatgptLocalLogin).toHaveBeenCalledTimes(1)
      const link = screen.getByRole("link", { name: "在新标签页打开官方授权" })
      expect(link).toHaveAttribute(
        "href",
        "https://auth.openai.com/oauth/authorize?state=ok"
      )
      expect(link).toHaveAttribute("target", "_blank")
      expect(link).toHaveAttribute("rel", "noopener noreferrer")
      expect(screen.getByText("官方授权域名：auth.openai.com")).toBeInTheDocument()
      expect(screen.queryByText(/state=ok/)).not.toBeInTheDocument()
      expect(screen.queryByText(/oauth\/authorize/)).not.toBeInTheDocument()

      fireEvent.click(screen.getByRole("button", { name: "取消授权" }))
      await act(async () => {})
      expect(mocked.cancelChatgptPairing).toHaveBeenCalledTimes(1)
      expect(screen.queryByRole("link", { name: "在新标签页打开官方授权" })).not.toBeInTheDocument()
    } finally {
      vi.useRealTimers()
    }
  })

  it("拒绝非官方授权地址", async () => {
    vi.useFakeTimers()
    try {
      mocked.getChatgptStatus.mockResolvedValueOnce(
        status({ status: "disconnected", local_login: true })
      )
      mocked.createChatgptLocalLogin.mockResolvedValueOnce({
        url: "https://evil.example/oauth/authorize",
      })
      render(<ChatGptOAuthPanel />)
      await act(async () => {})

      fireEvent.click(screen.getByRole("button", { name: "本机直接授权" }))
      await act(async () => {})

      expect(toast.error).toHaveBeenCalledWith("服务端返回的授权地址无效，已拒绝打开。")
      expect(screen.queryByRole("link", { name: "在新标签页打开官方授权" })).not.toBeInTheDocument()
    } finally {
      vi.useRealTimers()
    }
  })

  it("轮询本机授权直到完成并通知供应商刷新", async () => {
    vi.useFakeTimers()
    try {
      const onProvidersChanged = vi.fn()
      mocked.getChatgptStatus.mockResolvedValueOnce(
        status({ status: "disconnected", local_login: true })
      )
      render(<ChatGptOAuthPanel onProvidersChanged={onProvidersChanged} />)
      await act(async () => {})

      fireEvent.click(screen.getByRole("button", { name: "本机直接授权" }))
      await act(async () => {})
      expect(screen.getByRole("link", { name: "在新标签页打开官方授权" })).toBeInTheDocument()

      mocked.getChatgptStatus.mockResolvedValueOnce(
        status({
          status: "disconnected",
          local_login: true,
          pairing: true,
          pairing_started: true,
          local_pending: true,
        })
      )
      await act(async () => {
        await vi.advanceTimersByTimeAsync(2000)
      })
      expect(screen.getByRole("link", { name: "在新标签页打开官方授权" })).toBeInTheDocument()

      mocked.getChatgptStatus.mockResolvedValueOnce(
        status({
          status: "connected",
          connected: true,
          provider_id: 42,
          authorized_at: "2026-12-22T10:00:00Z",
          email: "a***@example.com",
          local_login: true,
          pairing: false,
          local_pending: false,
        })
      )
      await act(async () => {
        await vi.advanceTimersByTimeAsync(2000)
      })
      await act(async () => {})

      expect(screen.queryByRole("link", { name: "在新标签页打开官方授权" })).not.toBeInTheDocument()
      expect(screen.getByText("a***@example.com")).toBeInTheDocument()
      expect(onProvidersChanged).toHaveBeenCalledTimes(1)
      expect(toast.success).toHaveBeenCalledWith("ChatGPT 账号已连接")
    } finally {
      vi.useRealTimers()
    }
  })

  it("本机模式只呈现本机入口与助手备选，进入助手授权后才展开下载", async () => {
    vi.useFakeTimers()
    try {
      mocked.getChatgptStatus.mockResolvedValueOnce(
        status({
          status: "disconnected",
          local_login: true,
          helpers: ["llmio-auth-linux-amd64"],
        })
      )
      render(<ChatGptOAuthPanel />)
      await act(async () => {})

      expect(screen.getByRole("button", { name: "本机直接授权" })).toBeInTheDocument()
      expect(screen.getByRole("button", { name: /命令行助手授权/ })).toBeInTheDocument()
      expect(screen.queryByRole("button", { name: "下载助手" })).not.toBeInTheDocument()

      fireEvent.click(screen.getByRole("button", { name: /命令行助手授权/ }))
      await act(async () => {})
      expect(screen.getByText("PAIR-1")).toBeInTheDocument()
      expect(screen.getByRole("button", { name: "下载助手" })).toBeInTheDocument()
      fireEvent.click(screen.getByRole("button", { name: "下载助手" }))
      await act(async () => {})
      expect(mocked.fetchChatgptHelper).toHaveBeenCalledWith("llmio-auth-linux-amd64")
    } finally {
      vi.useRealTimers()
    }
  })
})

describe("ChatGPT OAuth 面板 · 助手下载与平台命令", () => {
  it("按受控平台生成 macOS/Linux chmod 命令并下载对应文件", async () => {
    vi.useFakeTimers()
    const createObjectURL = vi.fn(() => "blob:helper")
    const revokeObjectURL = vi.fn()
    const originalCreate = URL.createObjectURL
    const originalRevoke = URL.revokeObjectURL
    Object.defineProperty(URL, "createObjectURL", { value: createObjectURL, configurable: true })
    Object.defineProperty(URL, "revokeObjectURL", { value: revokeObjectURL, configurable: true })
    const clickSpy = vi.spyOn(HTMLAnchorElement.prototype, "click").mockImplementation(() => {})
    try {
      mocked.getChatgptStatus.mockResolvedValueOnce(
        status({
          status: "disconnected",
          helpers: ["llmio-auth-linux-amd64", "../evil", "llmio-auth-linux-amd64.exe"],
        })
      )
      render(<ChatGptOAuthPanel />)
      await act(async () => {})
      fireEvent.click(screen.getByRole("button", { name: "连接 ChatGPT" }))
      await act(async () => {})

      expect(
        screen.getByText(
          `chmod +x ./llmio-auth-linux-amd64 && ./llmio-auth-linux-amd64 -server ${window.location.origin}`
        )
      ).toBeInTheDocument()
      fireEvent.click(screen.getByRole("button", { name: "下载助手" }))
      await act(async () => {})
      expect(mocked.fetchChatgptHelper).toHaveBeenCalledWith("llmio-auth-linux-amd64")
      expect(createObjectURL).toHaveBeenCalledWith(expect.any(Blob))
    } finally {
      clickSpy.mockRestore()
      Object.defineProperty(URL, "createObjectURL", { value: originalCreate, configurable: true })
      Object.defineProperty(URL, "revokeObjectURL", { value: originalRevoke, configurable: true })
      vi.useRealTimers()
    }
  })

  it("Windows 命令使用 PowerShell 的 .\\ 前缀", async () => {
    vi.useFakeTimers()
    const originalPlatform = navigator.platform
    Object.defineProperty(window.navigator, "platform", { value: "Win32", configurable: true })
    try {
      mocked.getChatgptStatus.mockResolvedValueOnce(
        status({
          status: "disconnected",
          helpers: ["llmio-auth-windows-amd64.exe"],
        })
      )
      render(<ChatGptOAuthPanel />)
      await act(async () => {})
      fireEvent.click(screen.getByRole("button", { name: "连接 ChatGPT" }))
      await act(async () => {})

      expect(
        screen.getByText(
          `.\\llmio-auth-windows-amd64.exe -server ${window.location.origin}`
        )
      ).toBeInTheDocument()
    } finally {
      Object.defineProperty(window.navigator, "platform", {
        value: originalPlatform,
        configurable: true,
      })
      vi.useRealTimers()
    }
  })

  it("服务端未提供对应版本时提示构建", async () => {
    vi.useFakeTimers()
    try {
      mocked.getChatgptStatus.mockResolvedValueOnce(
        status({ status: "disconnected", helpers: [] })
      )
      render(<ChatGptOAuthPanel />)
      await act(async () => {})
      fireEvent.click(screen.getByRole("button", { name: "连接 ChatGPT" }))
      await act(async () => {})

      expect(screen.getByText(/请从源码构建 llmio-auth/)).toBeInTheDocument()
      expect(screen.queryByRole("button", { name: "下载助手" })).not.toBeInTheDocument()
    } finally {
      vi.useRealTimers()
    }
  })
})

describe("ChatGPT OAuth 面板 · 快速配置入口", () => {
  it.each([
    ["disconnected", false],
    ["restricted", true],
    ["reauthorize", true],
  ] as const)("%s 状态即使有目录也不展示快速配置", async (statusValue, connected) => {
    mocked.getChatgptStatus.mockResolvedValue(
      status({
        connected,
        provider_id: 42,
        status: statusValue,
        authorized_at: "2026-12-22T09:00:00Z",
        models: [{ id: "gpt-5", name: "GPT-5" }],
      })
    )
    render(<ChatGptOAuthPanel />)

    await screen.findByText(
      statusValue === "disconnected"
        ? "未连接"
        : statusValue === "restricted"
          ? "账号受限"
          : "需要重新授权"
    )
    expect(
      screen.queryByRole("button", { name: "快速创建模型与密钥" })
    ).not.toBeInTheDocument()
  })
})

describe("ChatGPT OAuth 面板 · 配对步骤与倒计时", () => {
  it("配对步骤按下载助手、运行命令、输入配对码纵向排列，平台可切换，命令横滚不折词并显示复制反馈", async () => {
    const user = userEvent.setup()
    mocked.getChatgptStatus.mockResolvedValue(
      status({
        status: "disconnected",
        helpers: ["llmio-auth-linux-amd64", "llmio-auth-darwin-amd64"],
      })
    )
    render(<ChatGptOAuthPanel />)

    await user.click(await screen.findByRole("button", { name: "连接 ChatGPT" }))

    expect(screen.queryByText("未连接")).not.toBeInTheDocument()
    const steps = screen.getAllByText(/^[123]\. /)
    expect(steps.map((node) => node.textContent)).toEqual([
      "1. 下载命令行助手",
      "2. 运行命令",
      "3. 输入配对码",
    ])

    const linuxCommand = `chmod +x ./llmio-auth-linux-amd64 && ./llmio-auth-linux-amd64 -server ${window.location.origin}`
    const command = screen.getByText(linuxCommand)
    expect(command).toHaveClass("overflow-x-auto")
    expect(command).toHaveClass("whitespace-nowrap")
    expect(command).not.toHaveClass("break-all")

    await user.click(screen.getByRole("button", { name: "复制命令" }))
    await waitFor(() => expect(mocked.copyToClipboard).toHaveBeenCalledWith(linuxCommand))
    expect(
      await screen.findByRole("button", { name: "已复制" })
    ).toBeInTheDocument()

    await user.click(screen.getByRole("combobox", { name: "系统" }))
    await user.click(await screen.findByRole("option", { name: "macOS" }))
    const macCommand = `chmod +x ./llmio-auth-darwin-amd64 && ./llmio-auth-darwin-amd64 -server ${window.location.origin}`
    expect(await screen.findByText(macCommand)).toBeInTheDocument()

    await user.click(screen.getByRole("button", { name: "下载助手" }))
    await waitFor(() =>
      expect(mocked.fetchChatgptHelper).toHaveBeenCalledWith("llmio-auth-darwin-amd64")
    )
  })

  it("按 expires_at 倒计时，最后 60 秒提醒，到期做最终确认后保留过期重试", async () => {
    vi.useFakeTimers()
    try {
      vi.setSystemTime(new Date("2026-12-23T10:00:00Z"))
      mocked.getChatgptStatus.mockResolvedValueOnce(status({ status: "disconnected" }))
      mocked.getChatgptStatus.mockResolvedValue(
        status({ status: "disconnected", pairing: true })
      )
      mocked.createChatgptPairing.mockResolvedValueOnce({
        code: "PAIR-1",
        expires_at: "2026-12-23T10:01:05Z",
      })

      render(<ChatGptOAuthPanel />)
      await act(async () => {})
      fireEvent.click(screen.getByRole("button", { name: "连接 ChatGPT" }))
      await act(async () => {})

      expect(screen.getByText("配对码剩余有效时间：1:05")).toBeInTheDocument()

      await act(async () => {
        await vi.advanceTimersByTimeAsync(10_000)
      })
      expect(screen.getByText("配对码即将过期：0:55")).toBeInTheDocument()

      mocked.getChatgptStatus.mockClear()
      await act(async () => {
        await vi.advanceTimersByTimeAsync(60_000)
      })
      await act(async () => {})

      expect(mocked.getChatgptStatus).toHaveBeenCalled()
      expect(screen.getByText("配对码已过期")).toBeInTheDocument()
      expect(screen.queryByText("等待完成授权")).not.toBeInTheDocument()
      expect(screen.queryByText("授权成功后，页面会自动刷新。")).not.toBeInTheDocument()
      expect(screen.getByText("配对码已过期，请重新发起授权。")).toBeInTheDocument()

      mocked.createChatgptPairing.mockResolvedValueOnce({
        code: "PAIR-2",
        expires_at: new Date(Date.now() + 5 * 60_000).toISOString(),
      })
      fireEvent.click(screen.getByRole("button", { name: "重新发起授权" }))
      await act(async () => {})

      expect(screen.getByText("PAIR-2")).toBeInTheDocument()
      expect(screen.getByText("配对码剩余有效时间：5:00")).toBeInTheDocument()
    } finally {
      vi.useRealTimers()
    }
  })

  it("倒计时到零时的最终确认能接住临近到期的授权成功", async () => {
    vi.useFakeTimers()
    try {
      vi.setSystemTime(new Date("2026-12-23T10:00:00Z"))
      const oldAuthorizedAt = "2026-01-01T00:00:00Z"
      const onProvidersChanged = vi.fn()
      mocked.getChatgptStatus
        .mockResolvedValueOnce(
          status({
            connected: true,
            provider_id: 42,
            status: "reauthorize",
            authorized_at: oldAuthorizedAt,
          })
        )
        .mockResolvedValueOnce(
          status({
            connected: true,
            pairing: true,
            provider_id: 42,
            status: "connected",
            authorized_at: oldAuthorizedAt,
          })
        )
        .mockResolvedValueOnce(
          status({
            connected: true,
            pairing: false,
            provider_id: 42,
            status: "connected",
            authorized_at: "2026-12-23T10:00:03Z",
            email: "a***@example.com",
          })
        )
      mocked.createChatgptPairing.mockResolvedValueOnce({
        code: "PAIR-1",
        expires_at: "2026-12-23T10:00:03Z",
      })

      render(<ChatGptOAuthPanel onProvidersChanged={onProvidersChanged} />)
      await act(async () => {})
      fireEvent.click(screen.getByRole("button", { name: "重新授权" }))
      await act(async () => {})

      await act(async () => {
        await vi.advanceTimersByTimeAsync(2000)
      })
      expect(screen.getByText("PAIR-1")).toBeInTheDocument()
      expect(onProvidersChanged).not.toHaveBeenCalled()

      await act(async () => {
        await vi.advanceTimersByTimeAsync(1000)
      })
      await act(async () => {})

      expect(screen.queryByText("PAIR-1")).not.toBeInTheDocument()
      expect(screen.queryByText("配对码已过期")).not.toBeInTheDocument()
      expect(screen.getByText("a***@example.com")).toBeInTheDocument()
      expect(toast.success).toHaveBeenCalledWith("ChatGPT 账号已连接")
      expect(toast.error).not.toHaveBeenCalledWith(
        "授权未完成（已取消或已过期），请重新发起授权。"
      )
      expect(onProvidersChanged).toHaveBeenCalledTimes(1)
    } finally {
      vi.useRealTimers()
    }
  })

  it("领取配对码后不再显示倒计时或过期提示", async () => {
    vi.useFakeTimers()
    try {
      vi.setSystemTime(new Date("2026-12-23T10:00:00Z"))
      mocked.getChatgptStatus.mockResolvedValueOnce(status({ status: "disconnected" }))
      mocked.getChatgptStatus.mockResolvedValue(
        status({ status: "disconnected", pairing: true, pairing_started: true })
      )
      mocked.createChatgptPairing.mockResolvedValueOnce({
        code: "PAIR-1",
        expires_at: "2026-12-23T10:00:02Z",
      })

      render(<ChatGptOAuthPanel />)
      await act(async () => {})
      fireEvent.click(screen.getByRole("button", { name: "连接 ChatGPT" }))
      await act(async () => {})

      await act(async () => {
        await vi.advanceTimersByTimeAsync(2000)
      })
      expect(screen.queryByText("PAIR-1")).not.toBeInTheDocument()
      expect(screen.getByText(/请重新发起授权/)).toBeInTheDocument()

      await act(async () => {
        await vi.advanceTimersByTimeAsync(5000)
      })
      expect(screen.queryByText(/过期/)).not.toBeInTheDocument()
      expect(screen.queryByText(/剩余有效时间/)).not.toBeInTheDocument()
    } finally {
      vi.useRealTimers()
    }
  })

  it("未提供 expires_at 时不显示倒计时", async () => {
    const user = userEvent.setup()
    render(<ChatGptOAuthPanel />)

    await user.click(await screen.findByRole("button", { name: "连接 ChatGPT" }))
    expect(await screen.findByText("PAIR-1")).toBeInTheDocument()
    expect(screen.queryByText(/剩余有效时间/)).not.toBeInTheDocument()
    expect(screen.queryByText(/即将过期/)).not.toBeInTheDocument()
  })

  it("首次未连接时隐藏官方用量与用量分析入口", async () => {
    render(<ChatGptOAuthPanel />)

    expect(await screen.findByText("未连接")).toBeInTheDocument()
    expect(screen.queryByRole("link", { name: "官方用量" })).not.toBeInTheDocument()
    expect(screen.queryByRole("link", { name: "用量分析" })).not.toBeInTheDocument()
    expect(screen.getByRole("button", { name: "连接 ChatGPT" })).toBeInTheDocument()
  })

  it("重复轮询相同状态时不重复通知状态变更", async () => {
    vi.useFakeTimers()
    try {
      const onStatusChange = vi.fn()
      const active = status({
        connected: true,
        provider_id: 42,
        status: "connected",
        syncing: true,
      })
      const done = status({
        connected: true,
        provider_id: 42,
        status: "connected",
        syncing: false,
      })
      mocked.getChatgptStatus
        .mockResolvedValueOnce(active)
        .mockResolvedValueOnce(active)
        .mockResolvedValueOnce(active)
        .mockResolvedValueOnce(done)

      render(<ChatGptOAuthPanel onStatusChange={onStatusChange} />)
      await act(async () => {})
      expect(onStatusChange).toHaveBeenCalledTimes(1)

      await act(async () => {
        await vi.advanceTimersByTimeAsync(4000)
      })
      expect(mocked.getChatgptStatus).toHaveBeenCalledTimes(3)
      expect(onStatusChange).toHaveBeenCalledTimes(1)

      await act(async () => {
        await vi.advanceTimersByTimeAsync(2000)
      })
      expect(onStatusChange).toHaveBeenCalledTimes(2)
      expect(onStatusChange).toHaveBeenLastCalledWith(expect.objectContaining({ syncing: false }))
    } finally {
      vi.useRealTimers()
    }
  })
})

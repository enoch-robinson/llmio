import { act, fireEvent, render, screen, waitFor } from "@testing-library/react"
import { userEvent } from "@testing-library/user-event"
import { toast } from "sonner"
import { beforeEach, describe, expect, it, vi } from "vitest"

vi.mock("@/routes/providers/chatgpt-api", () => ({
  CHATGPT_OAUTH_PROVIDER_TYPE: "chatgpt-oauth",
  CHATGPT_USAGE_URL: "https://chatgpt.com/settings/usage",
  getChatgptStatus: vi.fn(),
  createChatgptPairing: vi.fn(),
  cancelChatgptPairing: vi.fn(),
  refreshChatgpt: vi.fn(),
  syncChatgpt: vi.fn(),
  disconnectChatgpt: vi.fn(),
}))

vi.mock("sonner", () => ({
  toast: { success: vi.fn(), error: vi.fn() },
}))

import { ChatGptOAuthPanel } from "@/routes/providers/chatgpt-oauth-panel"
import {
  cancelChatgptPairing,
  createChatgptPairing,
  disconnectChatgpt,
  getChatgptStatus,
  refreshChatgpt,
  syncChatgpt,
  type ChatgptStatus,
} from "@/routes/providers/chatgpt-api"

const mocked = {
  getChatgptStatus: vi.mocked(getChatgptStatus),
  createChatgptPairing: vi.mocked(createChatgptPairing),
  cancelChatgptPairing: vi.mocked(cancelChatgptPairing),
  refreshChatgpt: vi.mocked(refreshChatgpt),
  syncChatgpt: vi.mocked(syncChatgpt),
  disconnectChatgpt: vi.mocked(disconnectChatgpt),
}

function status(over: Partial<ChatgptStatus> = {}): ChatgptStatus {
  return {
    enabled: true,
    connected: false,
    pairing: false,
    pairing_started: false,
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
  mocked.cancelChatgptPairing.mockResolvedValue(undefined)
  mocked.refreshChatgpt.mockResolvedValue(undefined)
  mocked.syncChatgpt.mockResolvedValue(undefined)
  mocked.disconnectChatgpt.mockResolvedValue(undefined)
  const i18n = (await import("@/i18n")).default
  await i18n.changeLanguage("zh-CN")
})

describe("ChatGPT OAuth 面板 · 状态", () => {
  it("未启用时提示配置 TOKEN 与 LLMIO_CREDENTIAL_ENCRYPTION_KEY，不给连接入口", async () => {
    mocked.getChatgptStatus.mockResolvedValue(status({ enabled: false, status: "disabled" }))

    render(<ChatGptOAuthPanel />)

    expect(
      await screen.findByText(/TOKEN 和 LLMIO_CREDENTIAL_ENCRYPTION_KEY/)
    ).toBeInTheDocument()
    expect(screen.queryByRole("button", { name: "连接 ChatGPT 账号" })).not.toBeInTheDocument()
  })

  it.each([
    ["disabled", "未启用"],
    ["disconnected", "未连接"],
    ["connected", "已连接"],
    ["reauthorize", "需要重新授权"],
    ["limited", "额度受限"],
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

    expect(await screen.findByRole("button", { name: "连接 ChatGPT 账号" })).toBeInTheDocument()
  })

  it("已连接时展示账号、模型、事件、官方设置链接以及操作", async () => {
    const user = userEvent.setup()
    mocked.getChatgptStatus.mockResolvedValue(
      status({
        connected: true,
        provider_id: 42,
        email: "a***@example.com",
        authorized_at: "2026-12-22T09:00:00Z",
        status: "connected",
        models: [{ id: "gpt-5", name: "GPT-5" }],
        events: [{ time: "2026-12-22T10:00:00Z", action: "authorized" }],
      })
    )

    render(<ChatGptOAuthPanel />)

    expect(await screen.findByText("a***@example.com")).toBeInTheDocument()
    expect(screen.getByText("供应商 ID 42")).toBeInTheDocument()
    expect(screen.getByText("GPT-5")).toBeInTheDocument()
    expect(screen.getByText("authorized")).toBeInTheDocument()
    expect(screen.getByText(/Auth Key/)).toHaveTextContent(/管理员 Token 或 AllowAll Key/)
    const usage = screen.getByRole("link", { name: /ChatGPT 设置/ })
    expect(usage).toHaveAttribute("href", "https://chatgpt.com/settings/usage")

    await user.click(screen.getByRole("button", { name: "刷新凭据" }))
    await waitFor(() => expect(mocked.refreshChatgpt).toHaveBeenCalledTimes(1))

    await waitFor(() =>
      expect(screen.getByRole("button", { name: "同步模型" })).toBeEnabled()
    )
    await user.click(screen.getByRole("button", { name: "同步模型" }))
    await waitFor(() => expect(mocked.syncChatgpt).toHaveBeenCalledTimes(1))
  })

  it("Go 零值时间不会显示成 0001 年", async () => {
    mocked.getChatgptStatus.mockResolvedValue(
      status({
        connected: true,
        provider_id: 42,
        authorized_at: "0001-01-01T00:00:00Z",
        expires_at: "0001-01-01T00:00:00Z",
        last_refresh: "0001-01-01T00:00:00Z",
        status: "connected",
      })
    )

    render(<ChatGptOAuthPanel />)

    expect(await screen.findByText("已连接")).toBeInTheDocument()
    expect(screen.queryByText(/0001/)).not.toBeInTheDocument()
  })

  it("解除授权需要确认，并通知供应商列表刷新", async () => {
    const user = userEvent.setup()
    const onProvidersChanged = vi.fn()
    mocked.getChatgptStatus.mockResolvedValue(
      status({ connected: true, provider_id: 42, status: "connected" })
    )

    render(<ChatGptOAuthPanel onProvidersChanged={onProvidersChanged} />)

    await user.click(await screen.findByRole("button", { name: "解除授权" }))
    expect(await screen.findByText("解除 ChatGPT OAuth 授权？")).toBeInTheDocument()

    mocked.getChatgptStatus.mockResolvedValue(status({ status: "disconnected" }))
    await user.click(screen.getByRole("button", { name: "确认解除" }))

    await waitFor(() => expect(mocked.disconnectChatgpt).toHaveBeenCalledTimes(1))
    await waitFor(() => expect(onProvidersChanged).toHaveBeenCalledTimes(1))
    expect(await screen.findByRole("button", { name: "连接 ChatGPT 账号" })).toBeInTheDocument()
  })

  it("撤销失败（本地已清除但远程撤销返回 400）后仍重取实际状态", async () => {
    const user = userEvent.setup()
    const onProvidersChanged = vi.fn()
    mocked.getChatgptStatus.mockResolvedValueOnce(
      status({ connected: true, provider_id: 42, status: "connected" })
    )

    render(<ChatGptOAuthPanel onProvidersChanged={onProvidersChanged} />)

    await user.click(await screen.findByRole("button", { name: "解除授权" }))
    mocked.disconnectChatgpt.mockRejectedValueOnce(
      new Error("local credentials cleared; revoke access in ChatGPT settings")
    )
    mocked.getChatgptStatus.mockResolvedValueOnce(status({ status: "disconnected" }))
    await user.click(screen.getByRole("button", { name: "确认解除" }))

    await waitFor(() => expect(mocked.getChatgptStatus).toHaveBeenCalledTimes(2))
    await waitFor(() => expect(onProvidersChanged).toHaveBeenCalledTimes(1))
    expect(await screen.findByRole("button", { name: "连接 ChatGPT 账号" })).toBeInTheDocument()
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
    expect(screen.getByText(/授权已完成，但同步可用模型失败/)).toBeInTheDocument()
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
    expect(screen.queryByRole("button", { name: "连接 ChatGPT 账号" })).not.toBeInTheDocument()

    const sync = screen.getByRole("button", { name: "同步模型" })
    expect(sync).toBeEnabled()
    await user.click(sync)
    await waitFor(() => expect(mocked.syncChatgpt).toHaveBeenCalledTimes(1))
  })
})

describe("ChatGPT OAuth 面板 · 配对授权", () => {
  it("发起配对后展示配对码与运行命令，取消时调用 DELETE /pair", async () => {
    const user = userEvent.setup()

    render(<ChatGptOAuthPanel />)

    await user.click(await screen.findByRole("button", { name: "连接 ChatGPT 账号" }))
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

      fireEvent.click(screen.getByRole("button", { name: "连接 ChatGPT 账号" }))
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

      fireEvent.click(screen.getByRole("button", { name: "连接 ChatGPT 账号" }))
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

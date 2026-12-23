import type { ComponentProps } from "react"
import { render, screen, waitFor, within } from "@testing-library/react"
import { userEvent } from "@testing-library/user-event"
import { beforeEach, describe, expect, it, vi } from "vitest"

import { OpenCodeConfigDialog } from "@/components/opencode-config-dialog"
import { copyToClipboard } from "@/lib/utils"

vi.mock("@/lib/utils", async (importOriginal) => {
  const actual = await importOriginal<typeof import("@/lib/utils")>()
  return {
    ...actual,
    copyToClipboard: vi.fn().mockResolvedValue(undefined),
  }
})

function renderDialog(over: Partial<ComponentProps<typeof OpenCodeConfigDialog>> = {}) {
  const props: ComponentProps<typeof OpenCodeConfigDialog> = {
    open: true,
    onOpenChange: vi.fn(),
    keyName: "team-a",
    allowAll: false,
    keyModels: ["allowed-a", "allowed-b"],
    availableModels: {
      responses: ["allowed-a", "allowed-b", "other-model"],
      chat: ["allowed-a", "allowed-b", "other-model"],
    },
    ...over,
  }
  return render(<OpenCodeConfigDialog {...props} />)
}

function preview(): string {
  return screen.getByRole("dialog").querySelector("pre")?.textContent ?? ""
}

beforeEach(async () => {
  vi.clearAllMocks()
  const i18n = (await import("@/i18n")).default
  await i18n.changeLanguage("zh-CN")
})

describe("OpenCode 配置对话框", () => {
  it("只列出 Key 允许的逻辑模型，并在预览中引用环境变量", () => {
    renderDialog()

    expect(screen.getByRole("checkbox", { name: "allowed-a" })).toBeInTheDocument()
    expect(screen.getByRole("checkbox", { name: "allowed-b" })).toBeInTheDocument()
    expect(screen.queryByRole("checkbox", { name: "other-model" })).not.toBeInTheDocument()

    const text = preview()
    expect(text).toContain('"$schema": "https://opencode.ai/config.json"')
    expect(text).toContain('"env": [')
    expect(text).toContain('"LLMIO_API_KEY"')
    expect(text).toContain('"baseURL": "')
    expect(text).toContain('"allowed-a": {}')
    expect(text).toContain('"allowed-b": {}')
    expect(text).toContain('"model": "llmio/allowed-a"')
    expect(text).not.toContain("other-model")
  })

  it("切换协议会切换 OpenCode 运行时 package", async () => {
    const user = userEvent.setup()
    renderDialog()

    expect(preview()).toContain("@opencode/ai/providers/openai-compatible/responses")

    await user.click(screen.getByRole("radio", { name: "Chat Completions" }))

    await waitFor(() =>
      expect(preview()).not.toContain("/responses")
    )
  })

  it("取消勾选默认模型后，从剩余模型中选择默认模型", async () => {
    const user = userEvent.setup()
    renderDialog()

    await user.click(screen.getByRole("checkbox", { name: "allowed-a" }))

    await waitFor(() => expect(preview()).not.toContain('"allowed-a": {}'))
    expect(preview()).toContain('"allowed-b": {}')
    expect(preview()).toContain('"model": "llmio/allowed-b"')
  })

  it("拒绝 URL 内嵌凭证，并禁用复制和下载", async () => {
    const user = userEvent.setup()
    renderDialog()

    const input = screen.getByLabelText("访问地址")
    await user.clear(input)
    await user.type(input, "https://user:pass@gateway.example.com/v1")

    expect(await screen.findByRole("alert")).toHaveTextContent("访问地址不能包含用户名或密码")
    expect(input).toHaveAttribute("aria-invalid", "true")
    expect(screen.getByRole("dialog").querySelector("pre")).toBeNull()
    expect(screen.getByRole("button", { name: /复制配置/ })).toBeDisabled()
    expect(screen.getByRole("button", { name: /下载配置/ })).toBeDisabled()
  })

  it("复制和下载使用生成的配置文本", async () => {
    const user = userEvent.setup()
    const createObjectURL = vi.fn(() => "blob:opencode")
    const revokeObjectURL = vi.fn()
    const originalCreate = URL.createObjectURL
    const originalRevoke = URL.revokeObjectURL
    Object.defineProperty(URL, "createObjectURL", { value: createObjectURL, configurable: true })
    Object.defineProperty(URL, "revokeObjectURL", { value: revokeObjectURL, configurable: true })
    const clickSpy = vi.spyOn(HTMLAnchorElement.prototype, "click").mockImplementation(() => {})

    renderDialog()
    const expected = preview()

    await user.click(screen.getByRole("button", { name: /复制配置/ }))
    await waitFor(() =>
      expect(copyToClipboard).toHaveBeenCalledWith(expected)
    )

    await user.click(screen.getByRole("button", { name: /下载配置/ }))
    expect(createObjectURL).toHaveBeenCalledWith(expect.any(Blob))
    expect(clickSpy).toHaveBeenCalled()
    expect(revokeObjectURL).toHaveBeenCalledWith("blob:opencode")

    clickSpy.mockRestore()
    Object.defineProperty(URL, "createObjectURL", { value: originalCreate, configurable: true })
    Object.defineProperty(URL, "revokeObjectURL", { value: originalRevoke, configurable: true })
  })

  it("全部允许的 Key 可以选择所有可用模型", () => {
    renderDialog({ allowAll: true, keyModels: null })

    expect(screen.getByRole("checkbox", { name: "allowed-a" })).toBeInTheDocument()
    expect(screen.getByRole("checkbox", { name: "other-model" })).toBeInTheDocument()
    expect(within(screen.getByRole("dialog")).getAllByRole("checkbox")).toHaveLength(3)
  })

  it("按当前协议选用对应的模型发现结果，切换协议同步更新", async () => {
    const user = userEvent.setup()
    renderDialog({
      allowAll: true,
      keyModels: null,
      availableModels: {
        responses: ["responses-only", "shared"],
        chat: ["chat-only", "shared"],
      },
    })

    expect(screen.getByRole("checkbox", { name: "responses-only" })).toBeInTheDocument()
    expect(screen.getByRole("checkbox", { name: "shared" })).toBeInTheDocument()
    expect(screen.queryByRole("checkbox", { name: "chat-only" })).not.toBeInTheDocument()
    expect(preview()).toContain('"responses-only": {}')
    expect(preview()).toContain('"shared": {}')
    expect(preview()).not.toContain("chat-only")

    await user.click(screen.getByRole("radio", { name: "Chat Completions" }))

    expect(await screen.findByRole("checkbox", { name: "chat-only" })).toBeInTheDocument()
    expect(screen.queryByRole("checkbox", { name: "responses-only" })).not.toBeInTheDocument()
    // 共同模型保留选择；仅在旧选择完全失效时才回退到全部新候选
    await waitFor(() => expect(preview()).toContain('"shared": {}'))
    expect(preview()).not.toContain("responses-only")
  })

  it("设备白名单仍限制协议清单里出现的模型", () => {
    renderDialog({
      allowAll: false,
      keyModels: ["allowed-a"],
      availableModels: {
        responses: ["allowed-a", "other-model"],
        chat: ["allowed-a", "other-model"],
      },
    })

    expect(screen.getByRole("checkbox", { name: "allowed-a" })).toBeInTheDocument()
    expect(screen.queryByRole("checkbox", { name: "other-model" })).not.toBeInTheDocument()
  })

  it("所选协议没有可用模型时禁止导出", async () => {
    const user = userEvent.setup()
    renderDialog({
      allowAll: true,
      keyModels: null,
      availableModels: {
        responses: ["responses-only"],
        chat: [],
      },
    })
    expect(preview()).toContain('"responses-only": {}')

    await user.click(screen.getByRole("radio", { name: "Chat Completions" }))

    expect(await screen.findByText("当前 Key 没有可用的逻辑模型。")).toBeInTheDocument()
    expect(screen.getByRole("dialog").querySelector("pre")).toBeNull()
    expect(screen.getByRole("button", { name: /复制配置/ })).toBeDisabled()
    expect(screen.getByRole("button", { name: /下载配置/ })).toBeDisabled()
  })
})

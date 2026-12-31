import type { ComponentProps } from "react"
import { fireEvent, render, screen, waitFor, within } from "@testing-library/react"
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
      anthropic: [],
      native: { responses: ["allowed-a"], chat: ["allowed-b"], anthropic: [] },
    },
    ...over,
  }
  return render(<OpenCodeConfigDialog {...props} />)
}

function preview(): string {
  return screen.getByRole("dialog").querySelector("pre")?.textContent ?? ""
}

function protocol(name: string) {
  return screen.getByRole("checkbox", { name })
}

beforeEach(async () => {
  vi.clearAllMocks()
  const i18n = (await import("@/i18n")).default
  await i18n.changeLanguage("zh-CN")
})

describe("OpenCode 配置对话框", () => {
  it("下载合并副本只使用本地 Blob，不把原配置发往服务器", async () => {
    const user = userEvent.setup()
    renderDialog()
    const network = vi.spyOn(globalThis, "fetch")
    const xhr = vi.spyOn(XMLHttpRequest.prototype, "send")
    const create = vi.fn(() => "blob:opencode-test")
    let download = ""
    const click = vi.spyOn(HTMLAnchorElement.prototype, "click").mockImplementation(function (this: HTMLAnchorElement) {
      download = this.download
    })
    const NativeURL = URL
    vi.stubGlobal("URL", class extends NativeURL {
      static createObjectURL = create
      static revokeObjectURL = vi.fn()
    })
    try {
      await user.click(screen.getByText(/在本地合并已有配置/))
      const source = '{"model":"old/old","providers":{"old":{"apiKey":"fixture-private"}}}'
      const file = new File([source], "opencode.json")
      Object.defineProperty(file, "arrayBuffer", { value: async () => new TextEncoder().encode(source).buffer })
      await user.upload(screen.getByLabelText(/在本地合并已有配置/), file)
      await user.click(await screen.findByRole("button", { name: "确认并下载合并副本" }))
      expect(create).toHaveBeenCalledWith(expect.any(Blob))
      expect(download).toBe("opencode.merged.jsonc")
      expect(network).not.toHaveBeenCalled()
      expect(xhr).not.toHaveBeenCalled()
    } finally {
      vi.unstubAllGlobals()
      network.mockRestore()
      xhr.mockRestore()
      click.mockRestore()
    }
  })
  it("本地合并只预览新增项，改选协议后丢弃旧副本，同名时拒绝覆盖", async () => {
    const user = userEvent.setup()
    renderDialog()
    const select = async (source: string) => {
      await user.click(screen.getByText(/在本地合并已有配置/))
      const file = new File([source], "opencode.jsonc")
      Object.defineProperty(file, "arrayBuffer", { value: async () => new TextEncoder().encode(source).buffer })
      await user.upload(screen.getByLabelText(/在本地合并已有配置/), file)
    }
    await select('{"providers":{"existing":{"apiKey":"dummy-key"}}}')
    expect(await screen.findByText(/仅新增 providers.llmio-team-a/)).toBeVisible()
    expect(screen.queryByText(/dummy-key/)).toBeNull()
    await user.click(protocol("Chat Completions"))
    expect(screen.queryByText(/确认并下载/)).toBeNull()
    await select('{"providers":{"llmio-team-a-chat":{}}}')
    expect(await screen.findByRole("alert")).toHaveTextContent("已存在 llmio-team-a-chat")
    expect(screen.queryByText(/确认并下载/)).toBeNull()
  })

  it("默认使用 Key 名称和建议 ID，生成单个提供商片段且引用环境变量", () => {
    renderDialog()

    expect(screen.getByLabelText("提供商名称")).toHaveValue("team-a")
    expect(screen.getByLabelText("提供商 ID")).toHaveValue("llmio-team-a")

    const text = preview()
    expect(text).toContain('"llmio-team-a":')
    expect(text).toContain('"name": "team-a"')
    expect(text).toContain('"LLMIO_TEAM_A_API_KEY"')
    expect(text).toContain('"baseURL": "')
    expect(text).toContain('"format": "litellm"')
    expect(text).not.toContain("sk-")
    expect(screen.getByText(/不要覆盖同名的提供商 ID/)).toBeInTheDocument()
    expect(screen.getByText(/\/connect/)).toBeInTheDocument()
    expect(screen.getByText(/\/models/)).toBeInTheDocument()
  })

  it("只读列出 Key 允许的模型名和数量，可展开查看", async () => {
    const user = userEvent.setup()
    renderDialog({ availableModels: {
      responses: ["allowed-a", "allowed-b", "other-model"], chat: [],
      metadata: { chat: {}, responses: {
        "allowed-a": { context: 128000, output: 8192, tools: true, efforts: ["low", "high"], default_effort: "high" },
      } },
    } })

    expect(protocol("Responses")).toBeChecked()
    expect(protocol("Responses")).toBeDisabled()
    expect(protocol("Responses")).toHaveAccessibleDescription("可用模型 2")
    expect(screen.getByRole("switch", { name: "仅原生" })).not.toBeChecked()
    expect(screen.queryByText("allowed-a")).not.toBeInTheDocument()
    expect(screen.queryByText("other-model")).not.toBeInTheDocument()

    const toggle = screen.getByRole("button", { name: "2 个模型" })
    await user.click(toggle)

    expect(await screen.findByText("allowed-a")).toBeInTheDocument()
    expect(within(screen.getByRole("list")).queryByRole("checkbox")).toBeNull()
    expect(screen.getByText(/上下文 128000 · 输出 8192 · 工具调用 · low \/ high \(默认\)/)).toBeVisible()
    expect(screen.getByText("allowed-b")).toBeInTheDocument()
    expect(screen.queryByText("other-model")).not.toBeInTheDocument()
  })

  it("修改名称会更新建议 ID，手动修改 ID 后保持独立", async () => {
    const user = userEvent.setup()
    renderDialog()
    const name = screen.getByLabelText("提供商名称")
    const id = screen.getByLabelText("提供商 ID")

    await user.clear(name)
    await user.type(name, "Team B")
    expect(id).toHaveValue("llmio-team-b")

    await user.clear(id)
    await user.type(id, "llmio-custom")
    await user.type(name, " 2")
    expect(id).toHaveValue("llmio-custom")
  })

  it("切换协议会切换提供商片段适配器和发现路径", async () => {
    const user = userEvent.setup()
    renderDialog()
    const before = preview()

    await user.click(protocol("Chat Completions"))
    await user.click(protocol("Responses"))

    await waitFor(() => expect(preview()).not.toBe(before))
    expect(preview()).toContain("@opencode/ai/providers/openai-compatible")
    expect(preview()).not.toContain("/responses")
    expect(preview()).toContain("/discovery/chat/model/info")
  })

  it("多选默认仅原生，按协议预览各自的元数据，三协议同名只算一个重复模型", async () => {
    const user = userEvent.setup()
    const info = { context: 4000, output: 128, tools: false, efforts: [], default_effort: "" }
    renderDialog({
      keyModels: ["shared", "pair", "oauth", "converted", "claude"],
      availableModels: {
        responses: ["oauth", "shared", "pair", "converted"],
        chat: ["shared", "pair", "converted"],
        anthropic: ["shared", "claude", "converted"],
        metadata: { responses: {}, chat: {}, anthropic: { shared: info } },
        native: {
          responses: ["oauth", "shared", "pair", "blocked"],
          chat: ["shared", "pair", "blocked"],
          anthropic: ["shared", "claude", "claude", "blocked"],
          metadata: {
            responses: { shared: { ...info, context: 8000 } },
            chat: { shared: { ...info, context: 16000 } },
            anthropic: { shared: { ...info, context: 32000 } },
          },
        },
      },
    })
    const native = screen.getByRole("switch", { name: "仅原生" })
    expect(protocol("Responses")).toHaveAccessibleDescription("可用模型 4")
    await user.click(protocol("Chat Completions"))
    expect(native).toBeChecked()
    expect(protocol("Responses")).toHaveAccessibleDescription("可用模型 3")
    expect(protocol("Chat Completions")).toHaveAccessibleDescription("可用模型 2")
    expect(protocol("Anthropic")).toHaveAccessibleDescription("可用模型 2")
    await user.tab()
    expect(protocol("Anthropic")).toHaveFocus()
    await user.keyboard(" ")
    await user.click(screen.getByRole("button", { name: "去重后 4 个模型，其中 2 个支持多个协议" }))
    const responses = within(screen.getByRole("list", { name: "Responses" }))
    expect(responses.getByText("oauth")).toBeVisible()
    expect(responses.getByText(/上下文 8000/)).toBeVisible()
    expect(within(screen.getByRole("list", { name: "Chat Completions" })).getByText(/上下文 16000/)).toBeVisible()
    expect(within(screen.getByRole("list", { name: "Anthropic" })).getByText(/上下文 32000/)).toBeVisible()
    expect(screen.getAllByText("shared")).toHaveLength(3)
    expect(screen.getAllByText("claude")).toHaveLength(1)
    expect(screen.queryByText("blocked")).toBeNull()
    expect(screen.queryByText("converted")).toBeNull()
    const nativeText = preview()
    await user.click(native)
    expect(preview()).not.toBe(nativeText)
    expect(screen.getByRole("button", { name: "去重后 5 个模型，其中 3 个支持多个协议" })).toBeVisible()
    expect(screen.getByText(/上下文 4000/)).toBeVisible()
    expect(screen.queryByText(/上下文 32000/)).toBeNull()
    await user.click(protocol("Responses"))
    expect(native).not.toBeChecked()
    await user.click(protocol("Chat Completions"))
    await user.click(native)
    await user.click(protocol("Responses"))
    await user.click(protocol("Anthropic"))
    expect(native).toBeChecked()
  })

  it("多选保留代理路径，共用原环境变量；回到单选 Anthropic 后恢复原 ID 和转换目录", async () => {
    const user = userEvent.setup()
    renderDialog({ availableModels: {
      responses: ["allowed-a"], chat: [], anthropic: ["allowed-b"],
      native: { responses: ["allowed-a"], chat: [], anthropic: [] },
    } })
    fireEvent.change(screen.getByLabelText("访问地址"), { target: { value: "https://gateway.example/proxy/v1" } })
    await user.click(protocol("Anthropic"))
    const providers = JSON.parse(`{${preview()}}`)
    expect(providers).toEqual({
      "llmio-team-a-responses": expect.objectContaining({
        settings: { baseURL: "https://gateway.example/proxy/v1" },
        discovery: { format: "litellm", path: "/proxy/v1/discovery/responses/native/model/info" },
        env: ["LLMIO_TEAM_A_API_KEY"],
      }),
      "llmio-team-a-anthropic": expect.objectContaining({
        settings: { baseURL: "https://gateway.example/proxy/anthropic/v1" },
        discovery: { format: "litellm", path: "/proxy/anthropic/v1/discovery/native/model/info" },
        env: ["LLMIO_TEAM_A_API_KEY"],
      }),
    })
    await user.click(protocol("Responses"))
    expect(screen.getByRole("switch")).not.toBeChecked()
    expect(Object.keys(JSON.parse(`{${preview()}}`))).toEqual(["llmio-team-a"])
    expect(preview()).toContain("/proxy/anthropic/v1/discovery/model/info")
    await user.click(screen.getByRole("button", { name: "1 个模型" }))
    expect(screen.getByText("allowed-b")).toBeVisible()
  })

  it("拒绝无效 ID 和包含花括号的名称，并禁用复制", async () => {
    const user = userEvent.setup()
    renderDialog()
    const id = screen.getByLabelText("提供商 ID")

    await user.clear(id)
    await user.type(id, "OpenAI")
    expect(await screen.findByRole("alert")).toHaveTextContent("提供商 ID 必须是 llmio")
    expect(id).toHaveAttribute("aria-invalid", "true")
    expect(screen.getByRole("dialog").querySelector("pre")).toBeNull()
    expect(screen.getByRole("button", { name: /复制提供商片段/ })).toBeDisabled()

    await user.clear(id)
    await user.type(id, "llmio-ok")
    const name = screen.getByLabelText("提供商名称")
    await user.clear(name)
    fireEvent.change(name, { target: { value: "bad{env:KEY}" } })
    expect(await screen.findByRole("alert")).toHaveTextContent("提供商名称须为")
    expect(name).toHaveAttribute("aria-invalid", "true")
    expect(screen.getByRole("button", { name: /复制提供商片段/ })).toBeDisabled()
  })

  it("拒绝 URL 内嵌凭证，并禁用复制", async () => {
    const user = userEvent.setup()
    renderDialog()

    const input = screen.getByLabelText("访问地址")
    await user.clear(input)
    await user.type(input, "https://user:pass@gateway.example.com/v1")

    expect(await screen.findByRole("alert")).toHaveTextContent("访问地址不能包含用户名或密码")
    expect(input).toHaveAttribute("aria-invalid", "true")
    expect(screen.getByRole("dialog").querySelector("pre")).toBeNull()
    expect(screen.getByRole("button", { name: /复制提供商片段/ })).toBeDisabled()
  })

  it("复制提供商片段使用生成的片段文本", async () => {
    const user = userEvent.setup()
    renderDialog()
    const expected = preview()

    await user.click(screen.getByRole("button", { name: /复制提供商片段/ }))
    await waitFor(() => expect(copyToClipboard).toHaveBeenCalledWith(expected))
    expect(screen.queryByRole("button", { name: /下载/ })).not.toBeInTheDocument()
  })

  it("旧目录不冒充原生，关闭筛选后全部允许的 Key 可查看各协议模型", async () => {
    const user = userEvent.setup()
    renderDialog({
      allowAll: true,
      keyModels: null,
      availableModels: {
        responses: ["responses-only", "shared"],
        chat: ["chat-only", "shared"],
      },
    })

    const openToggle = async (name: string) => {
      const button = await screen.findByRole("button", { name })
      await user.click(button)
      return button
    }

    await openToggle("2 个模型")
    expect(screen.getByText("responses-only")).toBeInTheDocument()
    expect(screen.getByText("shared")).toBeInTheDocument()
    expect(screen.queryByText("chat-only")).not.toBeInTheDocument()

    await user.click(protocol("Chat Completions"))
    expect(screen.getByRole("status")).toHaveTextContent("网关未返回原生模型目录")
    expect(preview()).toBe("")
    expect(screen.getByRole("button", { name: "复制提供商片段" })).toBeDisabled()
    expect(screen.queryByText(/在本地合并已有配置/)).toBeNull()
    expect(screen.queryByText("shared")).toBeNull()
    expect(protocol("Responses")).not.toHaveAccessibleDescription()
    await user.click(screen.getByRole("switch"))
    expect(screen.getByRole("button", { name: "去重后 3 个模型，其中 1 个支持多个协议" })).toBeVisible()
    await user.click(protocol("Responses"))
    expect(await screen.findByRole("button", { name: "2 个模型" })).toBeInTheDocument()
    expect(await screen.findByText("chat-only")).toBeInTheDocument()
    expect(screen.queryByText("responses-only")).not.toBeInTheDocument()
    expect(preview()).toContain("/discovery/chat/model/info")
    await user.click(protocol("Anthropic"))
    expect(screen.getByRole("status")).toHaveTextContent("未返回 Anthropic")
    expect(preview()).toBe("")
    expect(screen.getByRole("button", { name: "复制提供商片段" })).toBeDisabled()
  })

  it("设备白名单仍限制协议清单里出现的模型", async () => {
    const user = userEvent.setup()
    renderDialog({
      allowAll: false,
      keyModels: ["allowed-a"],
      availableModels: {
        responses: ["allowed-a", "other-model"],
        chat: ["allowed-a", "other-model"],
      },
    })

    await user.click(screen.getByRole("button", { name: "1 个模型" }))
    expect(await screen.findByText("allowed-a")).toBeInTheDocument()
    expect(screen.queryByText("other-model")).not.toBeInTheDocument()
  })

  it("加载中显示状态，不说没有模型", () => {
    renderDialog({ modelsLoading: true, availableModels: { responses: [], chat: [] } })

    expect(screen.getByRole("status")).toHaveTextContent("正在加载模型列表")
    expect(screen.queryByText("当前 Key 没有可用的逻辑模型。")).not.toBeInTheDocument()
  })

  it("加载失败显示错误并可重试", async () => {
    const user = userEvent.setup()
    const retry = vi.fn()
    renderDialog({
      availableModels: { responses: [], chat: [] },
      modelsError: "模型服务不可用",
      onRetryModels: retry,
    })

    expect(screen.getByText("模型列表加载失败")).toBeInTheDocument()
    expect(screen.getByText("模型服务不可用")).toBeInTheDocument()
    await user.click(screen.getByRole("button", { name: /重试/ }))
    expect(retry).toHaveBeenCalledTimes(1)
  })

  it("只在另一协议有获准模型时提示切换，不代替用户选择", async () => {
    const user = userEvent.setup()
    renderDialog({ availableModels: { responses: ["other-model"], chat: ["allowed-a", "other-model"] } })

    expect(screen.getByText(/OpenCode 会自动发现模型/)).toBeVisible()
    expect(screen.getByText(/可切换到 Chat Completions/)).toBeVisible()
    expect(preview()).toContain("/discovery/responses/model/info")
    await user.click(protocol("Chat Completions"))
    await user.click(protocol("Responses"))
    expect(screen.queryByText(/可切换到/)).toBeNull()
    expect(screen.getByRole("button", { name: "1 个模型" })).toBeVisible()
    expect(preview()).toContain("/discovery/chat/model/info")
  })

  it("原生目录为空时不回退到转换目录，仍可复制原生发现配置", async () => {
    const user = userEvent.setup()
    renderDialog({ availableModels: {
      responses: ["allowed-a"], chat: ["allowed-b"], anthropic: [],
      native: { responses: [], chat: [], anthropic: [] },
    } })
    await user.click(protocol("Chat Completions"))
    expect(screen.getByRole("status")).toHaveTextContent("当前筛选下没有原生模型")
    expect(protocol("Chat Completions")).toHaveAccessibleDescription("可用模型 0")
    expect(preview()).toContain("/discovery/chat/native/model/info")
    await user.click(screen.getByRole("button", { name: /复制提供商片段/ }))
    expect(copyToClipboard).toHaveBeenCalledWith(preview())
  })

  it("空模型仍保留可复制的提供商片段", () => {
    renderDialog({ availableModels: { responses: [], chat: ["other-model"] } })

    expect(screen.getByText("当前 Key 没有可用的逻辑模型。")).toBeInTheDocument()
    expect(preview()).toContain('"llmio-team-a":')
    expect(screen.getByRole("button", { name: /复制提供商片段/ })).toBeEnabled()
  })
})

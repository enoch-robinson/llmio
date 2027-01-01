import { fireEvent, render, screen, waitFor, within } from "@testing-library/react"
import { userEvent } from "@testing-library/user-event"
import { beforeEach, describe, expect, it, vi } from "vitest"
import { getOpenCodeModels, type OpenCodeModels } from "@/lib/api"
import { deferNextInAct } from "@/test/async"
import { OpenCodeSetup } from "./OpenCodeSetup"
import { copyToClipboard } from "@/lib/utils"

vi.mock("@/lib/utils", async (importOriginal) => {
  const actual = await importOriginal<typeof import("@/lib/utils")>()
  return {
    ...actual,
    copyToClipboard: vi.fn().mockResolvedValue(undefined),
  }
})

vi.mock("@/lib/api", () => ({ getOpenCodeModels: vi.fn() }))
const load = vi.mocked(getOpenCodeModels)
const catalog = { responses: ["allowed-a", "allowed-b"], chat: ["allowed-a"], anthropic: [] }

function setup() {
  render(<OpenCodeSetup apiKey={{ id: 7, name: "team-a" }} />)
}

async function renderSetup(availableModels: OpenCodeModels = { ...catalog, native: catalog }) {
  load.mockResolvedValue(availableModels)
  setup()
  await waitFor(() => expect(screen.getByRole("button", { name: "刷新" })).toBeEnabled())
}

function preview() {
  return document.querySelector("pre")?.textContent ?? ""
}

async function enableMultiple(user: ReturnType<typeof userEvent.setup>) {
  await user.click(screen.getByRole("button", { name: "高级设置" }))
  await user.click(screen.getByRole("switch", { name: "多协议" }))
}

function protocol(name: string) {
  return screen.getByRole("checkbox", { name })
}

beforeEach(async () => {
  vi.clearAllMocks()
  const i18n = (await import("@/i18n")).default
  await i18n.changeLanguage("zh-CN")
})

describe("快速开发 · OpenCode", () => {
  it.each([
    '{"providers":{"llmio-team-a":{}}}',
    '{"providers":{"other":{"env":["LLMIO_TEAM_A_API_KEY"]}}}',
  ])("合并冲突可展开并聚焦提供商 ID，改名后重新选择文件：%s", async source => {
    const user = userEvent.setup()
    await renderSetup()
    await user.click(screen.getByRole("radio", { name: /合并/ }))
    const file = new File([source], "opencode.json")
    Object.defineProperty(file, "arrayBuffer", { value: async () => new TextEncoder().encode(source).buffer })
    const picker = () => screen.getByLabelText("选择已有 OpenCode 配置")
    await user.upload(picker(), file)
    expect(await screen.findByRole("alert")).toHaveTextContent("重新选择文件")
    expect(screen.queryByLabelText("提供商 ID")).toBeNull()
    await user.click(screen.getByRole("button", { name: "修改提供商 ID" }))
    const id = screen.getByLabelText("提供商 ID")
    expect(id).toHaveFocus()
    fireEvent.change(id, { target: { value: "llmio-dev" } })
    expect(screen.queryByRole("alert")).toBeNull()
    await user.upload(picker(), file)
    expect(await screen.findByText(/仅新增 providers.llmio-dev/)).toBeVisible()
  })

  it("只在修改地址时说明模型来源，错误紧跟输入框", async () => {
    const user = userEvent.setup()
    await renderSetup()
    await user.click(screen.getByText("高级设置"))
    const url = screen.getByRole("textbox", { name: /地址/ })
    expect(screen.queryByText(/模型列表来自/)).toBeNull()
    fireEvent.change(url, { target: { value: "https://custom.example/v1" } })
    expect(url).toHaveAccessibleDescription(/模型列表来自当前 LLMIO/)
    expect(load).toHaveBeenCalledExactlyOnceWith(7)
    fireEvent.change(url, { target: { value: "http://custom.example/v1" } })
    expect(url.nextElementSibling).toBe(screen.getByRole("alert"))
    expect(url).toHaveAccessibleDescription(/HTTPS/)
  })

  it("复制失败时展示可手动复制的片段而非完整文件", async () => {
    const user = userEvent.setup()
    await renderSetup()
    vi.mocked(copyToClipboard).mockRejectedValueOnce(new Error("denied"))
    await user.click(screen.getByRole("button", { name: /复制.*片段/ }))
    const fallback = await screen.findByRole("textbox", { name: "配置片段" })
    expect(fallback).toHaveValue(vi.mocked(copyToClipboard).mock.calls[0][0])
    expect(fallback).toHaveAttribute("readonly")
    expect(screen.getByText(/粘贴到 providers/)).toBeVisible()
  })

  it("新建及合并下载只使用本地 Blob，不把原配置发往服务器", async () => {
    const user = userEvent.setup()
    await renderSetup()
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
      await user.click(screen.getByRole("button", { name: "下载 opencode.json" }))
      expect(download).toBe("opencode.json")
      expect(create).toHaveBeenCalledWith(expect.any(Blob))
      await user.click(screen.getByText("合并配置"))
      const source = '{"model":"old/old","providers":{"old":{"apiKey":"fixture-private"}}}'
      const file = new File([source], "opencode.json")
      Object.defineProperty(file, "arrayBuffer", { value: async () => new TextEncoder().encode(source).buffer })
      const picker = screen.getByLabelText<HTMLInputElement>("选择已有 OpenCode 配置")
      await user.upload(picker, file)
      const downloadCopy = await screen.findByRole("button", { name: "确认并下载合并副本" })
      load.mockRejectedValueOnce(new Error("刷新超时"))
      await user.click(screen.getByRole("button", { name: "刷新" }))
      expect(await screen.findByRole("alert")).toHaveTextContent("刷新超时")
      expect(downloadCopy).toBeInTheDocument()
      expect(picker.files?.[0]).toBe(file)
      await user.click(downloadCopy)
      expect(picker.files).toHaveLength(0)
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
    await renderSetup()
    await enableMultiple(user)
    await user.click(screen.getByText("合并配置"))
    const select = async (source: string) => {
      const file = new File([source], "opencode.jsonc")
      Object.defineProperty(file, "arrayBuffer", { value: async () => new TextEncoder().encode(source).buffer })
      await user.upload(screen.getByLabelText(/选择已有 OpenCode 配置/), file)
    }
    await select('{"providers":{"existing":{"apiKey":"dummy-key"}}}')
    expect(await screen.findByText(/仅新增 providers.llmio-team-a/)).toBeVisible()
    expect(screen.queryByText(/dummy-key/)).toBeNull()
    await user.click(protocol("Chat Completions"))
    expect(screen.queryByText(/确认并下载/)).toBeNull()
    expect(screen.getByLabelText<HTMLInputElement>("选择已有 OpenCode 配置").files).toHaveLength(0)
    await select('{"providers":{"llmio-team-a-chat":{}}}')
    expect(await screen.findByRole("alert")).toHaveTextContent("已存在 llmio-team-a-chat")
    expect(screen.queryByText(/确认并下载/)).toBeNull()
  })

  it("默认使用 Key 名称和建议 ID，生成完整配置且引用环境变量", async () => {
    const user = userEvent.setup()
    await renderSetup()

    expect(screen.queryByLabelText("提供商名称")).toBeNull()
    await user.click(screen.getByText("高级设置"))
    expect(screen.getByLabelText("提供商名称")).toHaveValue("team-a")
    expect(screen.getByLabelText("提供商 ID")).toHaveValue("llmio-team-a")

    const text = preview()
    expect(text).toContain('"llmio-team-a":')
    expect(text).toContain('"name": "team-a"')
    expect(text).toContain('"LLMIO_TEAM_A_API_KEY"')
    expect(text).toContain('"baseURL": "')
    expect(text).toContain('"format": "litellm"')
    expect(text).not.toContain("sk-")
    expect(text).not.toContain("allowed-a")
    expect(Object.keys(JSON.parse(text))).toEqual(["providers"])
    await user.click(screen.getByRole("button", { name: "复制环境变量名" }))
    expect(copyToClipboard).toHaveBeenCalledWith("LLMIO_TEAM_A_API_KEY")
    expect(screen.getByText(/\/models/)).toBeInTheDocument()
  })

  it("只读列出 Key 允许的模型名和数量，可展开查看", async () => {
    const user = userEvent.setup()
    await renderSetup({
      responses: ["allowed-a", "allowed-b"], chat: [],
      metadata: { chat: {}, responses: {
        "allowed-a": { context: 128000, output: 8192, tools: true, efforts: ["low", "high"], default_effort: "high" },
      } },
    })

    await enableMultiple(user)
    expect(protocol("Responses")).toBeChecked()
    expect(protocol("Responses")).toBeDisabled()
    expect(protocol("Responses")).toHaveAccessibleDescription("可用模型 2")
    expect(screen.getByRole("switch", { name: "仅显示原生协议模型" })).not.toBeChecked()
    expect(screen.queryByText("allowed-a")).not.toBeInTheDocument()

    const toggle = screen.getByRole("button", { name: "2 个模型" })
    await user.click(toggle)

    expect(await screen.findByText("allowed-a")).toBeInTheDocument()
    expect(within(screen.getByRole("list", { name: "Responses" })).queryByRole("checkbox")).toBeNull()
    expect(screen.getByText(/上下文 128000 · 输出 8192 · 工具调用 · low \/ high \(默认\)/)).toBeVisible()
    expect(screen.getByText("allowed-b")).toBeInTheDocument()
  })

  it("修改名称会更新建议 ID，手动修改 ID 后保持独立", async () => {
    const user = userEvent.setup()
    await renderSetup()
    await user.click(screen.getByText("高级设置"))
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
    await renderSetup()
    const before = preview()

    await user.click(screen.getByRole("combobox", { name: "接入协议" }))
    await user.click(await screen.findByRole("option", { name: "Chat Completions" }))
    expect(load).toHaveBeenCalledExactlyOnceWith(7)

    await waitFor(() => expect(preview()).not.toBe(before))
    expect(preview()).toContain("@opencode/ai/providers/openai-compatible")
    expect(preview()).not.toContain("/responses")
    expect(preview()).toContain("/discovery/chat/model/info")
  })

  it("多选默认仅原生，按协议预览各自的元数据，三协议同名只算一个重复模型", async () => {
    const user = userEvent.setup()
    const info = { context: 4000, output: 128, tools: false, efforts: [], default_effort: "" }
    await renderSetup({
      responses: ["oauth", "shared", "pair", "converted"],
      chat: ["shared", "pair", "converted"],
      anthropic: ["shared", "claude", "converted"],
      metadata: { responses: {}, chat: {}, anthropic: { shared: info } },
      native: {
        responses: ["oauth", "shared", "pair"],
        chat: ["shared", "pair"],
        anthropic: ["shared", "claude", "claude"],
        metadata: {
          responses: { shared: { ...info, context: 8000 } },
          chat: { shared: { ...info, context: 16000 } },
          anthropic: { shared: { ...info, context: 32000 } },
        },
      },
    })
    await enableMultiple(user)
    const native = screen.getByRole("switch", { name: "仅显示原生协议模型" })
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
    await renderSetup({
      responses: ["allowed-a"], chat: [], anthropic: ["allowed-b"],
      native: { responses: ["allowed-a"], chat: [], anthropic: [] },
    })
    await enableMultiple(user)
    fireEvent.change(screen.getByLabelText("网关地址"), { target: { value: "https://gateway.example/proxy/v1" } })
    await user.click(protocol("Anthropic"))
    const providers = JSON.parse(preview()).providers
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
    expect(screen.getByRole("switch", { name: "仅显示原生协议模型" })).not.toBeChecked()
    expect(Object.keys(JSON.parse(preview()).providers)).toEqual(["llmio-team-a"])
    expect(preview()).toContain("/proxy/anthropic/v1/discovery/model/info")
    await user.click(screen.getByRole("button", { name: "1 个模型" }))
    expect(screen.getByText("allowed-b")).toBeVisible()
  })

  it("拒绝无效 ID 和包含花括号的名称，并禁用复制", async () => {
    const user = userEvent.setup()
    await renderSetup()
    await user.click(screen.getByText("高级设置"))
    const id = screen.getByLabelText("提供商 ID")

    await user.clear(id)
    await user.type(id, "OpenAI")
    expect(await screen.findByRole("alert")).toHaveTextContent("提供商 ID 必须是 llmio")
    expect(id.nextElementSibling).toBe(screen.getByRole("alert"))
    expect(id).toHaveAttribute("aria-invalid", "true")
    expect(document.querySelector("pre")).toBeNull()
    expect(screen.getByRole("button", { name: /复制配置片段/ })).toBeDisabled()

    await user.clear(id)
    await user.type(id, "llmio-ok")
    const name = screen.getByLabelText("提供商名称")
    await user.clear(name)
    fireEvent.change(name, { target: { value: "bad{env:KEY}" } })
    expect(await screen.findByRole("alert")).toHaveTextContent("提供商名称须为")
    expect(name.nextElementSibling).toBe(screen.getByRole("alert"))
    expect(name).toHaveAttribute("aria-invalid", "true")
    expect(screen.getByRole("button", { name: /复制配置片段/ })).toBeDisabled()
  })

  it("拒绝 URL 内嵌凭证，并禁用复制", async () => {
    const user = userEvent.setup()
    await renderSetup()

    const input = screen.getByLabelText("网关地址")
    await user.clear(input)
    await user.type(input, "https://user:pass@gateway.example.com/v1")

    expect(await screen.findByRole("alert")).toHaveTextContent("网关地址不能包含用户名或密码")
    expect(screen.getByRole("button", { name: /下载/ })).toBeDisabled()
    expect(input).toHaveAttribute("aria-invalid", "true")
    expect(document.querySelector("pre")).toBeNull()
    expect(screen.getByRole("button", { name: /复制配置片段/ })).toBeDisabled()
  })

  it("复制配置片段使用生成的片段文本", async () => {
    const user = userEvent.setup()
    await renderSetup()
    const expected = JSON.parse(preview()).providers

    await user.click(screen.getByRole("button", { name: /复制配置片段/ }))
    const snippet = vi.mocked(copyToClipboard).mock.calls[0][0]
    expect(JSON.parse("{" + snippet + "}")).toEqual(expected)
  })

  it("旧目录不冒充原生，关闭筛选后全部允许的 Key 可查看各协议模型", async () => {
    const user = userEvent.setup()
    await renderSetup({
      responses: ["responses-only", "shared"],
      chat: ["chat-only", "shared"],
    })

    const openToggle = async (name: string) => {
      const button = await screen.findByRole("button", { name })
      await user.click(button)
      return button
    }

    await enableMultiple(user)
    await openToggle("2 个模型")
    expect(screen.getByText("responses-only")).toBeInTheDocument()
    expect(screen.getByText("shared")).toBeInTheDocument()
    expect(screen.queryByText("chat-only")).not.toBeInTheDocument()

    await user.click(protocol("Chat Completions"))
    expect(screen.getByRole("status")).toHaveTextContent("网关未返回原生模型目录")
    expect(preview()).toBe("")
    expect(screen.getByRole("button", { name: "复制配置片段" })).toBeDisabled()
    expect(screen.getByRole("button", { name: "下载 opencode.json" })).toBeDisabled()
    expect(screen.queryByText("shared")).toBeNull()
    expect(protocol("Responses")).not.toHaveAccessibleDescription()
    await user.click(screen.getByRole("switch", { name: "仅显示原生协议模型" }))
    expect(screen.getByRole("button", { name: "去重后 3 个模型，其中 1 个支持多个协议" })).toBeVisible()
    await user.click(protocol("Responses"))
    expect(await screen.findByRole("button", { name: "2 个模型" })).toBeInTheDocument()
    expect(await screen.findByText("chat-only")).toBeInTheDocument()
    expect(screen.queryByText("responses-only")).not.toBeInTheDocument()
    expect(preview()).toContain("/discovery/chat/model/info")
    await user.click(protocol("Anthropic"))
    expect(screen.getByRole("status")).toHaveTextContent("未返回 Anthropic")
    expect(preview()).toBe("")
    expect(screen.getByRole("button", { name: "复制配置片段" })).toBeDisabled()
  })

  it("初始加载失败可重试，刷新时不丢失草稿和已展开的模型", async () => {
    const user = userEvent.setup()
    const first = deferNextInAct(load)
    load.mockResolvedValue(catalog)
    setup()
    expect(screen.getByRole("status")).toHaveTextContent("正在加载模型列表")
    expect(screen.queryByText(/没有可用/)).toBeNull()
    await first.reject(new Error("模型服务不可用"))
    expect(screen.getByRole("alert")).toHaveTextContent("模型服务不可用")
    expect(screen.getByRole("button", { name: "下载 opencode.json" })).toBeDisabled()
    await user.click(screen.getByRole("button", { name: "重试" }))
    await user.click(await screen.findByRole("button", { name: "2 个模型" }))
    await user.click(screen.getByText("高级设置"))
    await user.type(screen.getByLabelText("提供商名称"), "-draft")
    const refresh = deferNextInAct(load)
    const button = screen.getByRole("button", { name: "刷新" })
    await user.click(button)
    expect(button).toBeDisabled()
    expect(screen.getByRole("status")).toHaveTextContent("正在刷新")
    expect(screen.getByRole("button", { name: "复制配置片段" })).toBeEnabled()
    await refresh.reject(new Error(""))
    expect(preview()).toContain("llmio-team-a-draft")
    expect(screen.getByRole("button", { name: "下载 opencode.json" })).toBeEnabled()
    expect(screen.getByRole("button", { name: "复制配置片段" })).toBeEnabled()
    expect(screen.getByRole("alert")).toHaveTextContent("仍使用上次加载的模型列表")
    await user.click(screen.getByRole("button", { name: "重试" }))
    expect(await screen.findByText("allowed-a")).toBeVisible()
    expect(screen.getByLabelText("提供商名称")).toHaveValue("team-a-draft")
    expect(preview()).toContain("llmio-team-a-draft")
  })

  it("只在另一协议有获准模型时提示切换，不代替用户选择", async () => {
    const user = userEvent.setup()
    await renderSetup({ responses: [], chat: ["allowed-a"] })

    expect(screen.getByRole("button", { name: "下载配置模板" })).toBeEnabled()
    expect(screen.queryByText(/\/models/)).toBeNull()
    expect(screen.getByText(/切换到 Chat Completions/)).toBeVisible()
    expect(preview()).toContain("/discovery/responses/model/info")
    await user.click(screen.getByRole("button", { name: /切换到 Chat Completions/ }))
    expect(screen.queryByText(/切换到/)).toBeNull()
    expect(screen.getByRole("button", { name: "1 个模型" })).toBeVisible()
    expect(preview()).toContain("/discovery/chat/model/info")
  })

  it("原生目录为空时不回退到转换目录，仍可复制原生发现配置", async () => {
    const user = userEvent.setup()
    await renderSetup({
      responses: ["allowed-a"], chat: ["allowed-b"], anthropic: [],
      native: { responses: [], chat: [], anthropic: [] },
    })
    await enableMultiple(user)
    await user.click(protocol("Chat Completions"))
    expect(screen.getByRole("status")).toHaveTextContent("当前筛选下没有原生模型")
    expect(screen.getByRole("button", { name: "显示协议转换模型" })).toBeVisible()
    expect(protocol("Chat Completions")).toHaveAccessibleDescription("可用模型 0")
    expect(preview()).toContain("/discovery/chat/native/model/info")
    await user.click(screen.getByRole("button", { name: /复制配置片段/ }))
    expect(copyToClipboard).toHaveBeenCalledWith(expect.stringContaining("/chat/native/model/info"))
  })

  it("空模型仍保留可复制的提供商片段", async () => {
    await renderSetup({ responses: [], chat: [] })

    expect(screen.getByRole("link", { name: "管理模型" })).toHaveAttribute("href", "/models")
    expect(screen.getByRole("button", { name: "下载配置模板" })).toBeEnabled()
    expect(screen.queryByText(/自动发现模型|\/models/)).toBeNull()
    expect(preview()).toContain('"llmio-team-a":')
    expect(screen.getByRole("button", { name: /复制配置片段/ })).toBeEnabled()
  })
})

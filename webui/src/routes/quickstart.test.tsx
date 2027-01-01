import { act, fireEvent, render, screen, waitFor } from "@testing-library/react"
import { userEvent } from "@testing-library/user-event"
import { toast } from "sonner"
import { beforeEach, describe, expect, it, vi } from "vitest"
import { ThemeProvider } from "@/components/theme-provider"
import i18n from "@/i18n"
import * as api from "@/lib/api"
import type { QuickstartModelCatalog } from "@/lib/quickstart"
import { copyToClipboard } from "@/lib/utils"
import { advanceTime, deferNextInAct } from "@/test/async"
import Quickstart from "./quickstart"
import { CopyButton } from "./quickstart/CopyButton"

vi.mock("sonner", () => ({ toast: { error: vi.fn() } }))

vi.mock("@/lib/utils", async importOriginal => ({
  ...await importOriginal<typeof import("@/lib/utils")>(),
  copyToClipboard: vi.fn(),
}))

vi.mock("@/lib/api", () => ({
  getAuthKeysList: vi.fn(),
  getOpenCodeModels: vi.fn(),
  apiRequest: vi.fn(),
}))

const { getAuthKeysList, getOpenCodeModels, apiRequest } = vi.mocked(api)
const dev = { id: 7, name: "dev key" }
const keyB = { id: 8, name: "Key B" }
const pathA = "/models/quickstart/7"
const pathB = "/models/quickstart/8"

function catalog(chat = "chat-only"): QuickstartModelCatalog {
  return {
    "openai-completions": [chat],
    "openai-responses": ["responses-only"],
    "openai-decisions": ["ticket-review"],
    "anthropic-messages": ["claude-only"],
    "google-generative": ["gemini-only"],
  }
}

function renderPage() {
  const user = userEvent.setup()
  const { container } = render(<Quickstart />, { wrapper: ThemeProvider })
  const pre = () => container.querySelector("pre")
  const code = () => pre()?.textContent ?? ""
  const preview = () => Array.from(container.querySelectorAll("pre")).find(node => node.textContent?.includes('"env"'))
  const click = (name: string | RegExp) => user.click(screen.getByRole("button", { name }))
  const switchTab = (name: string) => user.click(screen.getByRole("tab", { name }))
  const selectLanguage = (name: string) => user.click(screen.getByRole("radio", { name }))
  async function select(name: string, option: string) {
    await user.click(screen.getByRole("combobox", { name }))
    await user.click(await screen.findByRole("option", { name: option }))
  }
  return { container, user, select, click, switchTab, selectLanguage, code, pre, preview }
}

beforeEach(async () => {
  vi.resetAllMocks()
  await i18n.changeLanguage("zh-CN")
  vi.mocked(copyToClipboard).mockResolvedValue(undefined)
  getAuthKeysList.mockResolvedValue([dev])
  getOpenCodeModels.mockResolvedValue({ responses: ["oc-response"], chat: ["oc-chat"] })
  apiRequest.mockResolvedValue(catalog())
})

describe("快速开发复制按钮", () => {
  it("无内容时禁用，成功后短暂显示已复制，失败时提示手动复制并报告结果", async () => {
    const onResult = vi.fn()
    const { rerender } = render(<CopyButton label="复制代码" onResult={onResult} />)
    const button = screen.getByRole("button", { name: "复制代码" })
    expect(button).toBeDisabled()
    rerender(<CopyButton label="复制代码" text="example" onResult={onResult} />)
    vi.useFakeTimers()
    try {
      await act(async () => { fireEvent.click(button) })
      expect(onResult).toHaveBeenCalledExactlyOnceWith(true)
      expect(button).toHaveTextContent("已复制")
      await advanceTime(2500)
      expect(button).toHaveTextContent("复制代码")
      vi.mocked(copyToClipboard).mockRejectedValueOnce(new Error("denied"))
      await act(async () => { fireEvent.click(button) })
      expect(onResult).toHaveBeenLastCalledWith(false)
      expect(toast.error).toHaveBeenCalledWith("复制失败，请手动选择并复制。")
      expect(button).toHaveTextContent("复制代码")
    } finally {
      vi.useRealTimers()
    }
  })

  it("内容改变后忽略上一份内容晚到的复制结果", async () => {
    const user = userEvent.setup()
    const pending = deferNextInAct<void>(vi.mocked(copyToClipboard))
    const onResult = vi.fn()
    const { rerender } = render(<CopyButton label="复制代码" text="first" onResult={onResult} />)
    await user.click(screen.getByRole("button", { name: "复制代码" }))
    rerender(<CopyButton label="复制代码" text="next" onResult={onResult} />)
    await pending.resolve()
    expect(screen.getByRole("button", { name: "复制代码" })).toBeEnabled()
    expect(onResult).not.toHaveBeenCalled()
  })
})

describe("开发者快速开始", () => {
  it("uses usable keys and protocol models without exposing a real key", async () => {
    const { container, user, code, select, selectLanguage } = renderPage()
    await waitFor(() => expect(code()).toContain("chat-only"))
    expect(screen.getByRole("tablist", { name: "接入方式" })).toBeVisible()
    expect(screen.getByRole("tab", { name: "API 示例", selected: true })).toBeVisible()
    expect(getAuthKeysList).toHaveBeenCalledExactlyOnceWith({ usable: true })
    expect(apiRequest).toHaveBeenCalledExactlyOnceWith(pathA)
    expect(code()).toContain("$LLMIO_API_KEY")
    expect(container.textContent).not.toContain("sk-")
    expect(container.textContent).not.toContain("gpt-4o-mini")

    for (const [format, model] of [
      ["OpenAI Responses", "responses-only"],
      ["Anthropic Messages", "claude-only"],
      ["Google Generative", "gemini-only"],
    ]) {
      await select("API 格式", format)
      await waitFor(() => expect(code()).toContain(model))
    }
    await user.click(screen.getByText("流式输出"))
    expect(screen.getByRole("switch", { name: "流式输出" })).toBeChecked()
    expect(code()).toContain("/gemini/v1beta/models/gemini-only:streamGenerateContent?alt=sse")
    await select("API 格式", "OpenAI Decisions")
    await waitFor(() => expect(code()).toContain('"model": "ticket-review"'))
    expect(code()).toContain("/openai/v1/decisions")
    expect(code()).not.toContain('"stream"')
    expect(screen.getByRole("switch")).toBeDisabled()

    await selectLanguage("TypeScript")
    expect(code()).toContain("client.decisions.create(")
    expect(code()).toContain("process.env.LLMIO_API_KEY")
    expect(code()).toContain("ticket-review")
    expect(code()).toContain("predicate")
    await selectLanguage("Python")
    expect(code()).toContain("client.decisions.create(")
    expect(code()).toContain('os.environ["LLMIO_API_KEY"]')
    expect(code()).not.toContain("sk-")
    expect(apiRequest).toHaveBeenCalledTimes(1)
    expect(getAuthKeysList).toHaveBeenCalledTimes(1)
    expect(getOpenCodeModels).not.toHaveBeenCalled()
  })

  it("接入参数先于调用示例，网关随格式更新，重复选择不能清空语言", async () => {
    const { select, selectLanguage, code } = renderPage()
    await waitFor(() => expect(code()).toContain("chat-only"))
    const gateway = screen.getByRole("textbox", { name: "网关地址" })
    expect(gateway).toHaveAttribute("readonly")
    expect(gateway).toHaveValue(`${window.location.origin}/openai/v1`)
    const example = screen.getByRole("heading", { name: "调用示例" })
    for (const control of [
      screen.getByRole("combobox", { name: "API 格式" }),
      screen.getByRole("combobox", { name: "模型" }),
      screen.getByRole("switch", { name: "流式输出" }),
      gateway,
    ]) expect(control).toAppearBefore(example)
    await select("API 格式", "Anthropic Messages")
    expect(gateway).toHaveValue(`${window.location.origin}/anthropic`)
    expect(screen.getByRole("radiogroup", { name: "示例语言" })).toBeVisible()
    await selectLanguage("Python")
    await selectLanguage("Python")
    expect(screen.getByRole("radio", { name: "Python" })).toBeChecked()
    expect(code()).toContain('os.environ["LLMIO_API_KEY"]')
  })

  it("长示例允许自动换行，复制时保留完整模型名和原始换行", async () => {
    const model = "long-".repeat(32) + "model"
    apiRequest.mockResolvedValueOnce(catalog(model))
    const { click, pre, code } = renderPage()
    await waitFor(() => expect(code()).toContain(model))
    expect(pre()?.querySelector("code")).toHaveStyle({ whiteSpace: "pre-wrap" })
    await click("复制代码")
    expect(copyToClipboard).toHaveBeenCalledExactlyOnceWith(code())
  })

  it("分别复制环境变量名、网关和当前代码，示例变化时清除复制反馈", async () => {
    const { click, selectLanguage, code } = renderPage()
    await waitFor(() => expect(code()).toContain("chat-only"))
    expect(screen.getByText("环境变量")).toBeVisible()
    expect(screen.getByText("LLMIO_API_KEY", { selector: "code" })).toBeVisible()
    expect(screen.getByText("运行前将此变量设为所选 API Key 的值。")).toBeVisible()
    const env = screen.getByRole("button", { name: "复制环境变量名" })
    await click("复制环境变量名")
    expect(copyToClipboard).toHaveBeenCalledExactlyOnceWith("LLMIO_API_KEY")
    expect(env).toHaveAccessibleName("已复制")
    await click("复制网关地址")
    expect(copyToClipboard).toHaveBeenLastCalledWith(`${window.location.origin}/openai/v1`)
    const copyCode = screen.getByRole("button", { name: "复制代码" })
    await click("复制代码")
    expect(copyToClipboard).toHaveBeenLastCalledWith(code())
    expect(copyCode).toHaveTextContent("已复制")
    await selectLanguage("TypeScript")
    expect(copyCode).toHaveTextContent("复制代码")
  })

  it("加载 Key 时可切到 OpenCode，加载完成后只请求 OpenCode 目录", async () => {
    const keys = deferNextInAct(getAuthKeysList)
    const { switchTab, preview } = renderPage()
    expect(screen.getByRole("status")).toHaveTextContent("正在加载 API Key")
    await switchTab("OpenCode")
    expect(screen.getByRole("tab", { name: "OpenCode", selected: true })).toBeVisible()
    expect(getOpenCodeModels).not.toHaveBeenCalled()
    await keys.resolve([dev])
    expect(await screen.findByText("1 个模型")).toBeVisible()
    expect(preview()).toHaveTextContent("/responses")
    expect(screen.queryByRole("combobox", { name: "API 格式" })).not.toBeInTheDocument()
    expect(getAuthKeysList).toHaveBeenCalledExactlyOnceWith({ usable: true })
    expect(getOpenCodeModels).toHaveBeenCalledExactlyOnceWith(dev.id)
    expect(apiRequest).not.toHaveBeenCalled()
  })

  it("两个 Tab 共用 Key，切换 Key 时丢弃旧 OpenCode 草稿和晚到的刷新结果", async () => {
    getAuthKeysList.mockResolvedValue([dev, keyB])
    const { switchTab, user, select, click, code, preview } = renderPage()
    await waitFor(() => expect(code()).toContain("chat-only"))
    await switchTab("OpenCode")
    expect(await screen.findByText("1 个模型")).toBeVisible()
    await click(/高级设置/)
    const provider = screen.getByRole("textbox", { name: "提供商 ID" })
    await user.type(provider, "-draft")
    expect(provider).toHaveDisplayValue(/-draft$/)

    const refresh = deferNextInAct(getOpenCodeModels)
    await click("刷新")
    await select("API Key", keyB.name)
    await waitFor(() => expect(getOpenCodeModels).toHaveBeenLastCalledWith(keyB.id))
    expect(await screen.findByText("1 个模型")).toBeVisible()
    expect(provider).not.toBeInTheDocument()
    expect(preview()).not.toHaveTextContent("-draft")
    await refresh.resolve({ responses: ["old-a", "old-b"], chat: [] })
    expect(screen.getByText("1 个模型")).toBeVisible()
    expect(getOpenCodeModels.mock.calls).toEqual([[dev.id], [dev.id], [keyB.id]])
    expect(apiRequest).toHaveBeenCalledExactlyOnceWith(pathA)

    apiRequest.mockResolvedValueOnce(catalog("model-b"))
    await switchTab("API 示例")
    await waitFor(() => expect(code()).toContain("model-b"))
    expect(screen.getByRole("combobox", { name: "API Key" })).toHaveTextContent(keyB.name)
    expect(screen.queryByRole("button", { name: "刷新" })).not.toBeInTheDocument()
    expect(apiRequest.mock.calls).toEqual([[pathA], [pathB]])
    expect(getOpenCodeModels).toHaveBeenCalledTimes(3)
    expect(getAuthKeysList).toHaveBeenCalledExactlyOnceWith({ usable: true })
  })

  it("没有可用 Key 时两个 Tab 都提供管理入口，不请求模型目录", async () => {
    getAuthKeysList.mockResolvedValue([])
    const { switchTab, container } = renderPage()
    expect(await screen.findByText("没有可用的 API Key")).toBeVisible()
    expect(screen.getByRole("link", { name: "管理 API Key" })).toHaveAttribute("href", "/auth-keys")
    await switchTab("OpenCode")
    expect(screen.getByRole("tab", { name: "OpenCode", selected: true })).toBeVisible()
    expect(screen.getByText("没有可用的 API Key")).toBeVisible()
    expect(screen.getByRole("link", { name: "管理 API Key" })).toHaveAttribute("href", "/auth-keys")
    expect(container.textContent).not.toContain("gpt-4o-mini")
    expect(getAuthKeysList).toHaveBeenCalledExactlyOnceWith({ usable: true })
    expect(apiRequest).not.toHaveBeenCalled()
    expect(getOpenCodeModels).not.toHaveBeenCalled()
  })

  it("当前格式没有可用模型", async () => {
    apiRequest.mockResolvedValue(Object.fromEntries(Object.keys(catalog()).map(format => [format, []])))
    const { container } = renderPage()
    expect(await screen.findByText("当前格式没有可用模型")).toBeVisible()
    expect(screen.getByRole("button", { name: "复制代码" })).toBeDisabled()
    expect(screen.getByRole("link", { name: "管理模型" })).toHaveAttribute("href", "/models")
    expect(container.textContent).not.toContain("gpt-4o-mini")
    expect(apiRequest).toHaveBeenCalledExactlyOnceWith(pathA)
    expect(getOpenCodeModels).not.toHaveBeenCalled()
  })

  it("切换 API Key 保留格式、语言和流式设置，但重置模型选择", async () => {
    getAuthKeysList.mockResolvedValue([dev, keyB])
    apiRequest.mockResolvedValue({ ...catalog(), "openai-responses": ["default-model", "picked-model"] })
    const { user, selectLanguage, select, code } = renderPage()
    await screen.findByRole("combobox", { name: "API 格式" })
    await select("API 格式", "OpenAI Responses")
    await select("模型", "picked-model")
    await selectLanguage("Python")
    await user.click(screen.getByRole("switch", { name: "流式输出" }))
    expect(code()).toContain("picked-model")
    await select("API Key", keyB.name)
    await waitFor(() => expect(code()).toContain("default-model"))
    expect(code()).toContain("client.responses.create(")
    expect(code()).toContain("stream=True")
    expect(apiRequest.mock.calls).toEqual([[pathA], [pathB]])
    expect(getOpenCodeModels).not.toHaveBeenCalled()
  })

  it("ignores a late response after switching keys", async () => {
    getAuthKeysList.mockResolvedValue([{ id: 7, name: "Key A" }, keyB])
    const first = deferNextInAct<QuickstartModelCatalog>(apiRequest)
    apiRequest.mockResolvedValueOnce(catalog("model-b"))
    const { container, select, pre } = renderPage()
    await screen.findByRole("combobox", { name: "API Key" })
    await waitFor(() => expect(apiRequest).toHaveBeenCalledWith(pathA))
    await select("API Key", "Key B")
    await waitFor(() => expect(pre()).toHaveTextContent("model-b"))
    await first.resolve(catalog("model-a"))
    expect(pre()).toHaveTextContent("model-b")
    expect(container.textContent).not.toContain("model-a")
    expect(container.textContent).not.toContain("sk-")
    expect(apiRequest).toHaveBeenNthCalledWith(1, pathA)
    expect(apiRequest).toHaveBeenNthCalledWith(2, pathB)
    expect(getAuthKeysList).toHaveBeenCalledTimes(1)
    expect(getOpenCodeModels).not.toHaveBeenCalled()
  })

  it.each([
    { title: "模型加载失败", error: "network down", key: keyB, model: "model-b" },
    { title: "API Key 加载失败", error: "keys down", key: dev, model: "chat-only" },
  ])("$title 后仅重试失败的请求", async ({ title, error, key, model }) => {
    const modelFailed = key === keyB
    getAuthKeysList.mockResolvedValue([key])
    apiRequest.mockResolvedValue(catalog(model))
    const failed = modelFailed ? apiRequest : getAuthKeysList
    failed.mockRejectedValueOnce(new Error(error))
    const { pre, click } = renderPage()
    expect(await screen.findByText(title)).toBeInTheDocument()
    expect(screen.getByText(error)).toBeInTheDocument()
    expect(pre()).toBeNull()
    if (!modelFailed) expect(apiRequest).not.toHaveBeenCalled()
    await click("重试")
    await waitFor(() => expect(pre()).toHaveTextContent(model))
    expect(getAuthKeysList).toHaveBeenCalledTimes(modelFailed ? 1 : 2)
    expect(apiRequest).toHaveBeenCalledTimes(modelFailed ? 2 : 1)
    expect(apiRequest).toHaveBeenNthCalledWith(1, modelFailed ? pathB : pathA)
    if (modelFailed) expect(apiRequest).toHaveBeenNthCalledWith(2, pathB)
  })
})

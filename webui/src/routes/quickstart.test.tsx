import { act, render, screen, waitFor } from "@testing-library/react"
import { userEvent } from "@testing-library/user-event"
import { beforeEach, describe, expect, it, vi } from "vitest"
import { ThemeProvider } from "@/components/theme-provider"
import i18n from "@/i18n"
import * as api from "@/lib/api"
import type { QuickstartModelCatalog } from "@/lib/quickstart"
import Quickstart from "./quickstart"

vi.mock("@/lib/api", () => ({ getAuthKeysList: vi.fn(), apiRequest: vi.fn() }))

const { getAuthKeysList, apiRequest } = vi.mocked(api)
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
  const click = (name: string) => user.click(screen.getByRole("button", { name }))
  async function select(name: string, option: string) {
    await user.click(screen.getByRole("combobox", { name }))
    await user.click(await screen.findByRole("option", { name: option }))
  }
  return { container, user, select, click, code, pre }
}

beforeEach(async () => {
  vi.resetAllMocks()
  await i18n.changeLanguage("zh-CN")
  getAuthKeysList.mockResolvedValue([dev])
  apiRequest.mockResolvedValue(catalog())
})

describe("开发者快速开始", () => {
  it("uses usable keys and protocol models without exposing a real key", async () => {
    const { container, user, code, select, click } = renderPage()
    await waitFor(() => expect(code()).toContain("chat-only"))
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
    await user.click(screen.getByRole("switch"))
    expect(code()).toContain("/gemini/v1beta/models/gemini-only:streamGenerateContent?alt=sse")
    await select("API 格式", "OpenAI Decisions")
    await waitFor(() => expect(code()).toContain('"model": "ticket-review"'))
    expect(code()).toContain("/openai/v1/decisions")
    expect(code()).not.toContain('"stream"')
    expect(screen.getByRole("switch")).toBeDisabled()

    await click("TypeScript")
    expect(code()).toContain("client.decisions.create(")
    expect(code()).toContain("process.env.LLMIO_API_KEY")
    expect(code()).toContain("ticket-review")
    expect(code()).toContain("predicate")
    await click("Python")
    expect(code()).toContain("client.decisions.create(")
    expect(code()).toContain('os.environ["LLMIO_API_KEY"]')
    expect(code()).not.toContain("sk-")
    expect(apiRequest).toHaveBeenCalledTimes(1)
    expect(getAuthKeysList).toHaveBeenCalledTimes(1)
  })

  it.each([
    { keys: [], title: "没有可用的 API Key", name: "管理 API Key", href: "/auth-keys" },
    { keys: [dev], title: "当前格式没有可用模型", name: "管理模型", href: "/models" },
  ])("$title", async ({ keys, title, name, href }) => {
    getAuthKeysList.mockResolvedValue(keys)
    apiRequest.mockResolvedValue(Object.fromEntries(Object.keys(catalog()).map(format => [format, []])))
    const { container } = renderPage()
    expect(await screen.findByText(title)).toBeInTheDocument()
    expect(screen.getByRole("link", { name })).toHaveAttribute("href", href)
    expect(container.textContent).not.toContain("gpt-4o-mini")
    if (keys.length) expect(apiRequest).toHaveBeenCalledExactlyOnceWith(pathA)
    else expect(apiRequest).not.toHaveBeenCalled()
  })

  it("ignores a late response after switching keys", async () => {
    getAuthKeysList.mockResolvedValue([{ id: 7, name: "Key A" }, keyB])
    let finish!: (data: QuickstartModelCatalog) => void
    apiRequest.mockReturnValueOnce(new Promise(resolve => { finish = resolve }))
    apiRequest.mockResolvedValueOnce(catalog("model-b"))
    const { container, select, pre } = renderPage()
    await screen.findByRole("combobox", { name: "API Key" })
    await waitFor(() => expect(apiRequest).toHaveBeenCalledWith(pathA))
    await select("API Key", "Key B")
    await waitFor(() => expect(pre()).toHaveTextContent("model-b"))
    await act(async () => finish(catalog("model-a")))
    expect(pre()).toHaveTextContent("model-b")
    expect(container.textContent).not.toContain("model-a")
    expect(container.textContent).not.toContain("sk-")
    expect(apiRequest).toHaveBeenNthCalledWith(1, pathA)
    expect(apiRequest).toHaveBeenNthCalledWith(2, pathB)
    expect(getAuthKeysList).toHaveBeenCalledTimes(1)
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

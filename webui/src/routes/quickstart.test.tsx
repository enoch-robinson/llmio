import { act, render, screen, waitFor } from "@testing-library/react"
import { userEvent } from "@testing-library/user-event"
import { beforeEach, describe, expect, it, vi } from "vitest"
import { ThemeProvider } from "@/components/theme-provider"
import i18n from "@/i18n"
import { apiRequest, getAuthKeysList, type AuthKeyItem } from "@/lib/api"
import type { QuickstartModelCatalog } from "@/lib/quickstart"
import Quickstart from "./quickstart"

vi.mock("@/lib/api", () => ({
  getAuthKeysList: vi.fn(),
  apiRequest: vi.fn(),
}))

const mocked = {
  getAuthKeysList: vi.mocked(getAuthKeysList),
  apiRequest: vi.mocked(apiRequest),
}

function keyItem(id: number, name: string): AuthKeyItem {
  return { id, name }
}

function catalog(over: Partial<QuickstartModelCatalog> = {}): QuickstartModelCatalog {
  return {
    "openai-completions": ["chat-only"],
    "openai-responses": ["responses-only"],
    "openai-decisions": ["ticket-review"],
    "anthropic-messages": ["claude-only"],
    "google-generative": ["gemini-only"],
    ...over,
  }
}

function renderPage() {
  return render(
    <ThemeProvider>
      <Quickstart />
    </ThemeProvider>
  )
}

beforeEach(async () => {
  vi.clearAllMocks()
  await i18n.changeLanguage("zh-CN")
})

describe("开发者快速开始", () => {
  it("uses the usable key list and key-scoped protocol models without exposing a real key", async () => {
    const user = userEvent.setup()
    mocked.getAuthKeysList.mockResolvedValue([keyItem(7, "dev key")])
    mocked.apiRequest.mockResolvedValue(catalog())
    const { container } = renderPage()
    const code = () => container.querySelector("pre")?.textContent ?? ""

    await waitFor(() => expect(code()).toContain("chat-only"))
    expect(mocked.getAuthKeysList).toHaveBeenCalledTimes(1)
    expect(mocked.getAuthKeysList).toHaveBeenCalledWith({ usable: true })
    expect(mocked.apiRequest).toHaveBeenCalledTimes(1)
    expect(mocked.apiRequest).toHaveBeenCalledWith("/models/quickstart/7")
    expect(code()).toContain("$LLMIO_API_KEY")
    expect(container.textContent).not.toContain("sk-")
    expect(container.textContent).not.toContain("gpt-4o-mini")

    await user.click(screen.getByRole("combobox", { name: "API 格式" }))
    await user.click(await screen.findByRole("option", { name: "OpenAI Responses" }))
    await waitFor(() => expect(code()).toContain("responses-only"))

    await user.click(screen.getByRole("combobox", { name: "API 格式" }))
    await user.click(await screen.findByRole("option", { name: "Anthropic Messages" }))
    await waitFor(() => expect(code()).toContain("claude-only"))

    await user.click(screen.getByRole("combobox", { name: "API 格式" }))
    await user.click(await screen.findByRole("option", { name: "Google Generative" }))
    await waitFor(() => expect(code()).toContain("gemini-only"))

    await user.click(screen.getByRole("switch"))
    expect(code()).toContain("/gemini/v1beta/models/gemini-only:streamGenerateContent?alt=sse")
    await user.click(screen.getByRole("combobox", { name: "API 格式" }))
    await user.click(await screen.findByRole("option", { name: "OpenAI Decisions" }))
    await waitFor(() => expect(code()).toContain('"model": "ticket-review"'))
    expect(code()).toContain("/openai/v1/decisions")
    expect(code()).not.toContain('"stream"')
    expect(screen.getByRole("switch")).toBeDisabled()

    await user.click(screen.getByRole("button", { name: "TypeScript" }))
    expect(code()).toContain("client.decisions.create(")
    expect(code()).toContain("process.env.LLMIO_API_KEY")
    expect(code()).toContain("ticket-review")
    expect(code()).toContain("predicate")

    await user.click(screen.getByRole("button", { name: "Python" }))
    expect(code()).toContain("client.decisions.create(")
    expect(code()).toContain('os.environ["LLMIO_API_KEY"]')
    expect(code()).not.toContain("sk-")

    expect(mocked.apiRequest).toHaveBeenCalledTimes(1)
    expect(mocked.getAuthKeysList).toHaveBeenCalledTimes(1)
  })

  it("shows a concise actionable empty state when no usable key exists", async () => {
    mocked.getAuthKeysList.mockResolvedValue([])
    const { container } = renderPage()

    expect(await screen.findByText("没有可用的 API Key")).toBeInTheDocument()
    expect(screen.getByRole("link", { name: "管理 API Key" })).toHaveAttribute("href", "/auth-keys")
    expect(mocked.apiRequest).not.toHaveBeenCalled()
    expect(container.textContent).not.toContain("gpt-4o-mini")
  })

  it("does not invent fallback models when the selected key has no servable model for a format", async () => {
    mocked.getAuthKeysList.mockResolvedValue([keyItem(7, "dev key")])
    mocked.apiRequest.mockResolvedValue({
      "openai-completions": [],
      "openai-responses": [],
      "openai-decisions": [],
      "anthropic-messages": [],
      "google-generative": [],
    })
    const { container } = renderPage()

    expect(await screen.findByText("当前格式没有可用模型")).toBeInTheDocument()
    expect(screen.getByRole("link", { name: "管理模型" })).toHaveAttribute("href", "/models")
    expect(container.textContent).not.toContain("gpt-4o-mini")
    expect(mocked.apiRequest).toHaveBeenCalledTimes(1)
    expect(mocked.apiRequest).toHaveBeenCalledWith("/models/quickstart/7")
  })

  it("ignores a late response from the previous key after switching keys", async () => {
    const user = userEvent.setup()
    mocked.getAuthKeysList.mockResolvedValue([keyItem(7, "Key A"), keyItem(8, "Key B")])
    let finishA!: (value: QuickstartModelCatalog) => void
    mocked.apiRequest
      .mockReturnValueOnce(new Promise<QuickstartModelCatalog>(resolve => { finishA = resolve }) as never)
      .mockResolvedValueOnce(catalog({ "openai-completions": ["model-b"] }))
    const { container } = renderPage()

    await screen.findByRole("combobox", { name: "API Key" })
    await waitFor(() => expect(mocked.apiRequest).toHaveBeenCalledWith("/models/quickstart/7"))
    await user.click(screen.getByRole("combobox", { name: "API Key" }))
    await user.click(await screen.findByRole("option", { name: "Key B" }))
    await waitFor(() => expect(container.querySelector("pre")).toHaveTextContent("model-b"))

    await act(async () => {
      finishA(catalog({ "openai-completions": ["model-a"] }))
      await Promise.resolve()
    })

    expect(container.querySelector("pre")).toHaveTextContent("model-b")
    expect(container.textContent).not.toContain("model-a")
    expect(container.textContent).not.toContain("sk-")
    expect(mocked.apiRequest).toHaveBeenNthCalledWith(1, "/models/quickstart/7")
    expect(mocked.apiRequest).toHaveBeenNthCalledWith(2, "/models/quickstart/8")
    expect(mocked.getAuthKeysList).toHaveBeenCalledTimes(1)
  })

  it("clears stale examples on model loading failure and recovers only after retry succeeds", async () => {
    const user = userEvent.setup()
    mocked.getAuthKeysList.mockResolvedValue([keyItem(8, "Key B")])
    mocked.apiRequest
      .mockRejectedValueOnce(new Error("network down"))
      .mockResolvedValueOnce(catalog({ "openai-completions": ["model-b"] }))
    const { container } = renderPage()

    expect(await screen.findByText("模型加载失败")).toBeInTheDocument()
    expect(screen.getByText("network down")).toBeInTheDocument()
    expect(container.querySelector("pre")).toBeNull()

    await user.click(screen.getByRole("button", { name: "重试" }))
    await waitFor(() => expect(container.querySelector("pre")).toHaveTextContent("model-b"))
    expect(mocked.apiRequest).toHaveBeenCalledTimes(2)
    expect(mocked.apiRequest).toHaveBeenNthCalledWith(1, "/models/quickstart/8")
    expect(mocked.apiRequest).toHaveBeenNthCalledWith(2, "/models/quickstart/8")
    expect(mocked.getAuthKeysList).toHaveBeenCalledTimes(1)
  })

  it("shows the key loading error and loads models after retrying keys", async () => {
    const user = userEvent.setup()
    mocked.getAuthKeysList
      .mockRejectedValueOnce(new Error("keys down"))
      .mockResolvedValueOnce([keyItem(7, "dev key")])
    mocked.apiRequest.mockResolvedValue(catalog())
    const { container } = renderPage()

    expect(await screen.findByText("API Key 加载失败")).toBeInTheDocument()
    expect(screen.getByText("keys down")).toBeInTheDocument()
    expect(mocked.apiRequest).not.toHaveBeenCalled()

    await user.click(screen.getByRole("button", { name: "重试" }))
    await waitFor(() => expect(container.querySelector("pre")).toHaveTextContent("chat-only"))
    expect(mocked.getAuthKeysList).toHaveBeenCalledTimes(2)
    expect(mocked.apiRequest).toHaveBeenCalledTimes(1)
    expect(mocked.apiRequest).toHaveBeenCalledWith("/models/quickstart/7")
  })
})

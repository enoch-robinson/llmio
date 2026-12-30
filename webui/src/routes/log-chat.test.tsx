import { act, render, screen } from "@testing-library/react"
import { userEvent } from "@testing-library/user-event"
import { Link, MemoryRouter, Route, Routes } from "react-router-dom"
import { beforeEach, expect, it, vi } from "vitest"
import { getChatIO } from "@/lib/api"
import { deferred } from "@/test/async"
import { apiRequest } from "@/lib/api/request"
import { copyToClipboard } from "@/lib/utils"
import LogChatPage from "./log-chat"
import { io } from "./logs-test-fixtures"

vi.mock("@/lib/api", () => ({ getChatIO: vi.fn() }))

vi.mock("@/lib/api/request", () => ({ apiRequest: vi.fn() }))
vi.mock("@/lib/utils", async importOriginal => ({
  ...await importOriginal<typeof import("@/lib/utils")>(), copyToClipboard: vi.fn(),
}))

beforeEach(async () => {
  vi.clearAllMocks()
  localStorage.setItem("authToken", "test")
  const i18n = (await import("@/i18n")).default
  await i18n.changeLanguage("zh-CN")
})

function renderPage(id = "1") {
  render(
    <MemoryRouter initialEntries={[`/logs/${id}/chat-io`]}>
      <Link to="/logs/2/chat-io">next</Link>
      <Link to="/logs/1/chat-io">previous</Link>
      <Routes>
        <Route path="/logs/:logId/chat-io" element={<LogChatPage />} />
      </Routes>
    </MemoryRouter>
  )
}

it("展开消息后可以在结构化内容和原始 JSON 之间切换", async () => {
  const user = userEvent.setup()
  vi.mocked(getChatIO).mockResolvedValueOnce(io())
  renderPage()
  const message = await screen.findByRole("button", { name: /你好/ })
  expect(screen.queryByText("你好", { selector: "pre" })).not.toBeInTheDocument()
  await user.click(message)
  expect(screen.getByText("你好", { selector: "pre" })).toBeVisible()
  await user.click(screen.getByRole("button", { name: "查看原始 JSON" }))
  expect(screen.getByText(/"messages"/, { selector: "pre" })).toBeVisible()
  await user.click(screen.getByRole("button", { name: "隐藏原始 JSON" }))
  expect(screen.getByRole("button", { name: /你好/ })).toBeVisible()
  expect(getChatIO).toHaveBeenCalledTimes(1)
})

it.each([true, false])("用量保留总数与嵌套的缓存、推理计数，流式：%s", async (stream) => {
  const user = userEvent.setup()
  const usage = {
    prompt_tokens: 100,
    prompt_tokens_details: {
      cached_tokens: 12, cache_write_tokens: 8,
      cache_write_tokens_details: { ttl_30m_tokens: 8, ttl_12h_tokens: 0 },
    },
    completion_tokens_details: { reasoning_tokens: 7 },
  }
  const body = JSON.stringify({ choices: [], usage })
  vi.mocked(getChatIO).mockResolvedValueOnce(io(stream ? { OfStringArray: [body] } : { OfString: body }))
  renderPage()
  await user.click(await screen.findByRole("button", { name: "用量" }))
  const table = screen.getByRole("table")
  expect(table).toHaveTextContent("prompt_tokens100")
  expect(table).toHaveTextContent("prompt_tokens_details.cached_tokens12")
  expect(table).toHaveTextContent("prompt_tokens_details.cache_write_tokens8")
  expect(table).toHaveTextContent("cache_write_tokens_details.ttl_30m_tokens8")
  expect(table).toHaveTextContent("cache_write_tokens_details.ttl_12h_tokens0")
  expect(table).toHaveTextContent("completion_tokens_details.reasoning_tokens7")
})

it("用量区分异常计数和零值，不展开诊断载荷或输出字符串", async () => {
  const user = userEvent.setup()
  const usage = {
    input_tokens: 100,
    input_tokens_details: {
      cached_tokens: 0, cache_write_tokens: "SECRET_COUNT",
      cache_write_tokens_details: { ttl_30m_tokens: -1, ttl_12h_tokens: false },
      cache_diagnostic: { session_policy: "SECRET_POLICY", SECRET_EXTRA: 42 },
    },
  }
  vi.mocked(getChatIO).mockResolvedValueOnce(io({ Style: "openai-res", OfString: JSON.stringify({ output: [], usage }) }))
  renderPage()
  await user.click(await screen.findByRole("button", { name: "用量" }))
  const table = screen.getByRole("table")
  expect(table).toHaveTextContent("input_tokens_details.cached_tokens0")
  expect(table).toHaveTextContent("cache_write_tokens异常")
  expect(table).toHaveTextContent("ttl_30m_tokens异常")
  expect(table).toHaveTextContent("ttl_12h_tokens异常")
  expect(table).not.toHaveTextContent(/SECRET_|cache_diagnostic/)
})

const finding = { kind: "EMAIL", rule: "email", path: "/messages/0/content", field_index: 0, offset: 4, count: 1 }
const analysis = { detector_version: "v1", partial: false, omitted: 0, findings: [finding] }
const button = (name: string) => screen.getByRole("button", { name })

it("未登录时不显示分析入口，也不探测服务", async () => {
  localStorage.removeItem("authToken")
  vi.mocked(getChatIO).mockResolvedValueOnce(io())
  renderPage()
  await screen.findByRole("button", { name: /你好/ })
  expect(screen.queryByText("隐私分析")).toBeNull()
  expect(apiRequest).not.toHaveBeenCalled()
})

it.each([io({ Input: "  " }), io({ LogId: 2 })])("没有对应日志的输入时不能分析", async data => {
  vi.mocked(getChatIO).mockResolvedValueOnce(data)
  renderPage()
  await screen.findByRole("heading")
  expect(screen.queryByText("隐私分析")).not.toBeInTheDocument()
  expect(apiRequest).not.toHaveBeenCalled()
})

it("按日志 ID 手动分析，重新分析只保留精确匹配，复制只含分析元数据和反馈", async () => {
  const user = userEvent.setup()
  vi.mocked(getChatIO).mockResolvedValueOnce(io({ ID: 88, Input: "PRIVATE_INPUT" }))
  const changed = { ...finding, count: 2 }
  vi.mocked(apiRequest).mockResolvedValueOnce({ ...analysis, findings: [finding, changed] })
    .mockResolvedValueOnce({ ...analysis, partial: true, omitted: 3, user: "PRIVATE_USER",
      findings: [{ ...changed, count: 3 }, { ...finding, value: "PRIVATE_VALUE" }] })
  renderPage()
  const start = await screen.findByRole("button", { name: "隐私分析" })
  expect(apiRequest).not.toHaveBeenCalled()
  await user.click(start)
  expect(apiRequest).toHaveBeenCalledWith("/privacy/analyze/1", expect.objectContaining({ method: "POST" }))
  expect(vi.mocked(apiRequest).mock.calls[0][1]?.body).toBeUndefined()
  await user.click(screen.getAllByRole("button", { name: "确认" })[0])
  await user.click(screen.getAllByRole("button", { name: "误报" })[1])
  await user.click(button("漏报"))
  await user.click(screen.getByRole("checkbox", { name: "API 密钥" }))
  await user.keyboard("{Escape}")
  await user.click(button("重新分析"))
  expect(await screen.findByText("部分结果")).toBeVisible()
  expect(screen.getByText("已省略 3 项")).toBeVisible()
  expect(screen.getAllByRole("button", { pressed: true })).toHaveLength(1)
  await user.click(button("复制给 Agent"))
  expect(JSON.parse(vi.mocked(copyToClipboard).mock.calls[0][0])).toEqual({
    schema_version: 1, detector_version: "v1", partial: true, omitted: 3, missed: ["API_KEY"],
    findings: [{ ...changed, count: 3, feedback: null }, { ...finding, feedback: "confirmed" }],
  })
})

it("A → B → A 忽略迟到的 IO 和分析，空结果可报漏报，失败不泄露错误内容", async () => {
  const user = userEvent.setup()
  const pendingIO = deferred<ReturnType<typeof io>>()
  const pendingAnalysis = deferred<typeof analysis>()
  vi.mocked(getChatIO).mockResolvedValueOnce(io()).mockReturnValueOnce(pendingIO.promise).mockResolvedValueOnce(io())
  vi.mocked(apiRequest).mockReturnValueOnce(pendingAnalysis.promise).mockRejectedValueOnce(new Error("API request failed: 403 PRIVATE_ERROR"))
    .mockResolvedValueOnce({ ...analysis, findings: [] })
  renderPage()
  await user.click(await screen.findByRole("button", { name: "隐私分析" }))
  await user.click(screen.getByText("next"))
  expect(screen.queryByText("隐私分析")).not.toBeInTheDocument()
  await user.click(screen.getByText("previous"))
  await user.click(await screen.findByRole("button", { name: "隐私分析" }))
  expect(await screen.findByRole("alert")).toHaveTextContent("分析失败")
  expect(screen.queryByText(/PRIVATE_ERROR/)).not.toBeInTheDocument()
  await user.click(button("隐私分析"))
  await act(async () => {
    pendingIO.resolve(io({ LogId: 2, Input: "" }))
    pendingAnalysis.resolve(analysis)
  })
  expect(screen.getByText("未命中")).toBeVisible()
  expect(button("漏报")).toBeEnabled()
})

it("无效 ID 不取数", async () => {
  renderPage("bad")
  expect(await screen.findByText("无效的日志 ID")).toBeVisible()
  expect(getChatIO).not.toHaveBeenCalled()
})

it.each([
  [new Error("chat io not found"), "未找到会话记录，IO 记录可能未启用。"],
  [new Error("读取失败"), "读取失败"],
  ["failed", "获取会话日志失败"],
])("区分会话内容读取失败：%s", async (error, message) => {
  vi.mocked(getChatIO).mockRejectedValueOnce(error)
  renderPage()
  expect(await screen.findByText(message)).toBeVisible()
  expect(screen.queryByText("请求输入")).not.toBeInTheDocument()
})

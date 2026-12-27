import { render, screen } from "@testing-library/react"
import { userEvent } from "@testing-library/user-event"
import { MemoryRouter, Route, Routes } from "react-router-dom"
import { beforeEach, expect, it, vi } from "vitest"
import { getChatIO } from "@/lib/api"
import LogChatPage from "./log-chat"
import { io } from "./logs-test-fixtures"

vi.mock("@/lib/api", () => ({ getChatIO: vi.fn() }))

beforeEach(async () => {
  vi.clearAllMocks()
  const i18n = (await import("@/i18n")).default
  await i18n.changeLanguage("zh-CN")
})

function renderPage(id = "1") {
  render(
    <MemoryRouter initialEntries={[`/logs/${id}/chat-io`]}>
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

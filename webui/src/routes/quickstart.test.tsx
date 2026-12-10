import { render, screen, waitFor } from "@testing-library/react"
import { userEvent } from "@testing-library/user-event"
import { expect, it, vi } from "vitest"
import { ThemeProvider } from "@/components/theme-provider"
import i18n from "@/i18n"
import Quickstart from "./quickstart"

vi.mock("@/lib/api", () => ({
  getAuthKeys: async () => ({ data: [] }),
  getModelOptions: async (...types: string[]) => [
    { Name: "ticket-review", type: "openai-decisions" },
    { Name: "chat-only", type: "openai" },
  ].filter(model => !types.length || types.includes(model.type)),
}))

it("generates non-streaming Decisions examples using the configured decision alias", async () => {
  await i18n.changeLanguage("zh-CN")
  const user = userEvent.setup()
  const { container } = render(<ThemeProvider><Quickstart /></ThemeProvider>)
  await waitFor(() => expect(container.querySelector("pre")).toHaveTextContent("chat-only"))
  await user.click(await screen.findByRole("switch"))
  await user.click(screen.getByRole("combobox", { name: "API 格式" }))
  await user.click(await screen.findByRole("option", { name: "OpenAI Decisions" }))

  const code = () => container.querySelector("pre")?.textContent
  await waitFor(() => expect(code()).toContain('"model": "ticket-review"'))
  expect(code()).toContain("/openai/v1/decisions")
  expect(code()).not.toContain('"stream"')
  expect(screen.getByRole("switch")).toBeDisabled()
  for (const label of ["TypeScript", "Python"]) {
    await user.click(screen.getByRole("button", { name: label }))
    expect(code()).toContain("client.decisions.create(")
    expect(code()).toContain("ticket-review")
    expect(code()).toContain("predicate")
  }
})

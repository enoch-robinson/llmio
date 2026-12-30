import { act, render, screen, waitFor, within } from "@testing-library/react"
import { userEvent } from "@testing-library/user-event"
import { MemoryRouter, Route, Routes } from "react-router-dom"
import { toast } from "sonner"
import { afterEach, beforeEach, expect, it, vi } from "vitest"
import { ThemeProvider } from "@/components/theme-provider"
import i18n from "@/i18n"
import type { GitHubRelease } from "@/lib/api"
import Layout from "./layout"

const mockedApi = vi.hoisted(() => ({
  getVersion: vi.fn<() => Promise<string>>(),
  checkLatestRelease: vi.fn(),
}))

vi.mock("@/lib/api", () => mockedApi)
vi.mock("sonner", () => ({ toast: vi.fn() }))

function release(over: Partial<GitHubRelease> = {}): GitHubRelease {
  return {
    tag_name: "v0.10.4-enoch.10",
    name: "v0.10.4-enoch.10",
    published_at: "2026-12-23T00:00:00Z",
    html_url: "https://github.com/enoch-robinson/llmio/releases/tag/v0.10.4-enoch.10",
    body: "notes",
    ...over,
  }
}

beforeEach(() => {
  vi.clearAllMocks()
  mockedApi.getVersion.mockResolvedValue("dev")
  mockedApi.checkLatestRelease.mockResolvedValue(null)
  localStorage.clear()
})

afterEach(() => { vi.restoreAllMocks() })

async function renderLayout(mobile: boolean) {
  await i18n.changeLanguage("en-US")
  const media = window.matchMedia
  vi.spyOn(window, "matchMedia").mockImplementation(query => (
    query.includes("max-width") ? { ...media(query), matches: mobile } : media(query)
  ))
  render(<MemoryRouter><ThemeProvider><Routes>
    <Route element={<Layout />}>
      <Route index element={<div>home</div>} />
    </Route>
  </Routes></ThemeProvider></MemoryRouter>)
  return userEvent.setup()
}

it("reflects the initial language and subsequent changes on the document", async () => {
  await waitFor(() => expect(document.documentElement.lang).toBe(i18n.resolvedLanguage))
  await i18n.changeLanguage("zh-TW")
  expect(document.documentElement.lang).toBe("zh-TW")
  await i18n.changeLanguage("en-US")
  expect(document.documentElement.lang).toBe("en-US")
})

it("names the desktop action once and updates it after collapse", async () => {
  const user = await renderLayout(false)
  const toggle = screen.getByRole("button", { name: "Collapse Menu" })
  await user.click(toggle)
  expect(toggle).toHaveAccessibleName("Expand Menu")
  expect(toggle).toHaveAttribute("title", "Expand Menu")
  expect(toggle).toHaveAttribute("aria-expanded", "false")
})

it("contains keyboard focus in mobile navigation and restores it on Escape", async () => {
  const user = await renderLayout(true)
  const trigger = screen.getByRole("button", { name: "Open navigation" })
  trigger.focus()
  await user.keyboard("{Enter}")
  const drawer = screen.getByRole("dialog", { name: "Primary navigation" })
  const close = within(drawer).getByRole("button", { name: "Close navigation" })
  expect(close).toHaveFocus()
  expect(screen.queryByRole("button", { name: "Logout" })).not.toBeInTheDocument()
  await user.tab({ shift: true })
  expect(drawer).toContainElement(document.activeElement as HTMLElement)
  await user.tab()
  expect(close).toHaveFocus()
  await user.keyboard("{Escape}")
  await waitFor(() => expect(trigger).toHaveFocus())
  expect(drawer).not.toBeInTheDocument()
})

it("keeps navigation open when Escape dismisses the language picker, then closes on the current link", async () => {
  const user = await renderLayout(true)
  const trigger = screen.getByRole("button", { name: "Open navigation" })
  await user.click(trigger)
  const drawer = screen.getByRole("dialog")
  const language = within(drawer).getByRole("combobox", { name: "Language" })
  await user.click(language)
  expect(screen.getByRole("listbox")).toBeInTheDocument()
  await user.keyboard("{Escape}")
  await waitFor(() => expect(language).toHaveFocus())
  await user.click(within(drawer).getByRole("link", { name: "Dashboard" }))
  await waitFor(() => expect(drawer).not.toBeInTheDocument())
})

it.each(["", new Error("版本不可用")])("版本为空或请求失败时沿用 dev：%s", async (result) => {
  if (result instanceof Error) mockedApi.getVersion.mockRejectedValueOnce(result)
  else mockedApi.getVersion.mockResolvedValueOnce(result)
  const user = await renderLayout(false)
  await user.click(screen.getByRole("button", { name: "Collapse Menu" }))

  expect(screen.getByRole("button", { name: "dev" })).toBeInTheDocument()
  expect(mockedApi.getVersion).toHaveBeenCalledTimes(1)
  expect(mockedApi.checkLatestRelease).not.toHaveBeenCalled()
})

it.each(["dev", "sha-0123456789ab"])(
  "版本 %s 不请求更新检查，也不显示新版本提示",
  async (version) => {
    mockedApi.getVersion.mockResolvedValue(version)
    await renderLayout(false)

    await waitFor(() => expect(mockedApi.getVersion).toHaveBeenCalledTimes(1))
    await act(async () => { await Promise.resolve() })

    expect(mockedApi.checkLatestRelease).not.toHaveBeenCalled()
    expect(toast).not.toHaveBeenCalled()
    expect(screen.queryByText(/New version/)).not.toBeInTheDocument()
  },
)

it("只有查到 Fork 仓库中真正更新的正式版本才提示", async () => {
  mockedApi.getVersion.mockResolvedValue("v0.10.4-enoch.9")
  mockedApi.checkLatestRelease.mockResolvedValue(release({ tag_name: "v0.10.4-enoch.10" }))
  const user = await renderLayout(false)

  await waitFor(() =>
    expect(mockedApi.checkLatestRelease).toHaveBeenCalledWith("enoch-robinson", "llmio"),
  )
  await waitFor(() =>
    expect(toast).toHaveBeenCalledWith(
      "New version v0.10.4-enoch.10 available",
      expect.objectContaining({ action: expect.anything() }),
    ),
  )

  await user.click(screen.getByRole("button", { name: /v0.10.4-enoch\.9/ }))
  expect(await screen.findByText("New Version Available: v0.10.4-enoch.10")).toBeInTheDocument()
  expect(mockedApi.getVersion).toHaveBeenCalledTimes(1)
  expect(mockedApi.checkLatestRelease).toHaveBeenCalledTimes(1)
})

it.each([
  ["v0.10.4-enoch.9", "v0.10.4-enoch.9"],
  ["v0.10.4-enoch.10", "v0.10.4-enoch.9"],
])("当前 %s、最新 %s 不视为有更新也不提示", async (current, latest) => {
  mockedApi.getVersion.mockResolvedValue(current)
  mockedApi.checkLatestRelease.mockResolvedValue(release({ tag_name: latest }))
  await renderLayout(false)

  await waitFor(() =>
    expect(mockedApi.checkLatestRelease).toHaveBeenCalledWith("enoch-robinson", "llmio"),
  )
  await act(async () => { await Promise.resolve() })

  expect(toast).not.toHaveBeenCalled()
  expect(screen.queryByText(/New version/)).not.toBeInTheDocument()
  expect(screen.queryByText(/New Version Available/)).not.toBeInTheDocument()
})

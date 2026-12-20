import { render, screen, waitFor, within } from "@testing-library/react"
import { userEvent } from "@testing-library/user-event"
import { MemoryRouter } from "react-router-dom"
import { afterEach, expect, it, vi } from "vitest"
import { ThemeProvider } from "@/components/theme-provider"
import i18n from "@/i18n"
import Layout from "./layout"

vi.mock("@/lib/api", () => ({ getVersion: async () => "dev" }))

afterEach(() => { vi.restoreAllMocks() })

async function renderLayout(mobile: boolean) {
  await i18n.changeLanguage("en-US")
  const media = window.matchMedia
  vi.spyOn(window, "matchMedia").mockImplementation(query => (
    query.includes("max-width") ? { ...media(query), matches: mobile } : media(query)
  ))
  render(<MemoryRouter><ThemeProvider><Layout /></ThemeProvider></MemoryRouter>)
  return userEvent.setup()
}

it("reflects the initial language and subsequent changes on the document", async () => {
  expect(document.documentElement.lang).toBe(i18n.resolvedLanguage)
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

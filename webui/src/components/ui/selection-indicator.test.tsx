import { render, screen, waitFor } from "@testing-library/react"
import { userEvent } from "@testing-library/user-event"
import { afterEach, expect, it, vi } from "vitest"
import { Tabs, TabsList, TabsTrigger } from "./tabs"
import { ToggleGroup, ToggleGroupItem } from "./toggle-group"

afterEach(() => vi.unstubAllGlobals())

it("tracks keyboard selection, but snaps across rows and when resizing", async () => {
  let resize = () => {}
  vi.stubGlobal("ResizeObserver", class {
    constructor(callback: () => void) { resize = callback }
    observe() {}
    disconnect() {}
  })
  const user = userEvent.setup()
  render(
    <Tabs defaultValue="a">
      <TabsList>
        {["a", "b", "c"].map(value => <TabsTrigger key={value} value={value}>{value}</TabsTrigger>)}
      </TabsList>
    </Tabs>
  )
  const list = screen.getByRole("tablist")
  const tabs = screen.getAllByRole("tab")
  const marker = list.querySelector<HTMLElement>('[data-slot="selection-indicator"]')!
  vi.spyOn(marker, "getBoundingClientRect").mockReturnValue(new DOMRect(0, 0, 132, 60))
  tabs.forEach((tab, i) => {
    vi.spyOn(tab, "getBoundingClientRect").mockReturnValue(
      new DOMRect(i === 1 ? 49.5 : 0, i === 2 ? 32 : 0, i === 1 ? 82.5 : 49.5, 28)
    )
  })
  resize()
  expect(list.dataset.indicator).toBe("static")
  tabs[0].focus()
  await user.keyboard("{ArrowRight}")
  await waitFor(() => expect(list.dataset.indicator).toBe("slide"))
  expect(tabs[1]).toHaveAttribute("aria-selected", "true")
  expect(marker.style.getPropertyValue("--indicator-inset")).toContain("37.5%")
  vi.mocked(tabs[1].getBoundingClientRect).mockReturnValue(new DOMRect(49.5, 0, 78, 28))
  resize()
  expect(list.dataset.indicator).toBe("static")
  await user.keyboard("{ArrowRight}")
  expect(tabs[2]).toHaveFocus()
  expect(list.dataset.indicator).toBe("static")
})

it("does not add a shared fill to multi-select controls", () => {
  const { container } = render(
    <ToggleGroup type="multiple" defaultValue={["a", "b"]}>
      <ToggleGroupItem value="a">a</ToggleGroupItem>
      <ToggleGroupItem value="b">b</ToggleGroupItem>
    </ToggleGroup>
  )
  expect(screen.getAllByRole("button", { pressed: true })).toHaveLength(2)
  expect(container.querySelector('[data-slot="selection-indicator"]')).toBeNull()
})

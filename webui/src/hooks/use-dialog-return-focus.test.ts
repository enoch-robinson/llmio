import { renderHook } from "@testing-library/react"
import { expect, it } from "vitest"
import { useDialogReturnFocus } from "./use-dialog-return-focus"

it("leaves focus restoration to Radix when the opener is not an HTML element", () => {
  const { result } = renderHook(useDialogReturnFocus)
  const svg = document.createElementNS("http://www.w3.org/2000/svg", "svg")
  svg.setAttribute("tabindex", "0")
  document.body.append(svg)
  try {
    svg.focus()
    expect(document.activeElement).toBe(svg)
    result.current.onOpenAutoFocus()
    svg.blur()
    const event = new Event("closeAutoFocus", { cancelable: true })
    result.current.onCloseAutoFocus(event)
    expect(event.defaultPrevented).toBe(false)
    expect(document.activeElement).toBe(document.body)
  } finally {
    svg.remove()
  }
})

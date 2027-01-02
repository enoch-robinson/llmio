import { useLayoutEffect, useRef } from "react"

// Radix owns the selection (including uncontrolled and keyboard changes).
// Read the final geometry only on selection/layout changes, never per frame.
export function SelectionIndicator() {
  const ref = useRef<HTMLSpanElement>(null)
  useLayoutEffect(() => {
    const marker = ref.current
    const list = marker?.parentElement
    if (!marker || !list || typeof ResizeObserver === "undefined") return

    let previous: HTMLElement | null = null
    let lastTop = 0
    let lastInset = ""
    const place = () => {
      const active = list.querySelector<HTMLElement>(
        ':scope > [data-state="on"], :scope > [data-state="active"], :scope > [role="radio"][aria-checked="true"]'
      )
      const item = active?.getBoundingClientRect()
      const box = marker.getBoundingClientRect()
      if (!active || !item?.width || !item.height || !box.width || !box.height) {
        previous = null
        delete list.dataset.indicator
        return
      }
      // Relative edges keep fractional grid tracks and scaled dialogs aligned.
      const y = item.top - box.top
      const edges = [
        y / box.height, (box.right - item.right) / box.width,
        (box.bottom - item.bottom) / box.height, (item.left - box.left) / box.width,
      ].map(ratio => `${ratio * 100}%`).join(" ")
      const style = getComputedStyle(active)
      const radius = style.borderTopLeftRadius
      const shape = style.getPropertyValue("corner-shape")
      const inset = `${edges} ${radius} ${shape}`
      if (active === previous && lastInset === inset) return
      // Never sweep over unrelated rows or animate the initial/resize layout.
      const slide = previous && previous !== active && Math.abs(y - lastTop) <= 1
      list.dataset.indicator = slide ? "slide" : "static"
      marker.style.setProperty("--indicator-inset", edges)
      marker.style.setProperty("--indicator-radius", radius)
      marker.style.setProperty("--indicator-shape", shape)
      lastInset = inset
      previous = active
      lastTop = y
    }

    const sizes = new ResizeObserver(place)
    const observeItems = () => {
      sizes.disconnect()
      sizes.observe(list)
      for (const item of list.children) if (item !== marker) sizes.observe(item)
      place()
    }
    const changes = new MutationObserver(records => {
      if (records.some(record => record.type === "childList")) observeItems()
      else place()
    })
    observeItems()
    changes.observe(list, {
      childList: true,
      subtree: true,
      attributeFilter: ["data-state", "aria-checked", "dir", "class"],
    })
    window.addEventListener("resize", place)
    return () => {
      window.removeEventListener("resize", place)
      changes.disconnect()
      sizes.disconnect()
      delete list.dataset.indicator
    }
  }, [])

  return <span ref={ref} aria-hidden="true" data-slot="selection-indicator" />
}

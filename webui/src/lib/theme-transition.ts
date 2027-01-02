export function createThemeTransition() {
  const root = document.documentElement
  let current: ViewTransition | undefined
  let lastChange = -Infinity

  function clear() {
    current = undefined
    delete root.dataset.themeTransition
    root.style.removeProperty("--theme-origin")
    root.style.removeProperty("--theme-radius")
  }

  function cancel() {
    if (!current) return
    current.skipTransition()
    clear()
  }

  function run(origin: HTMLElement | undefined, update: () => void) {
    const now = performance.now()
    const rapid = now - lastChange < 150
    lastChange = now
    cancel()
    if (
      !origin || rapid || document.hidden || !document.startViewTransition ||
      !window.matchMedia?.("(prefers-reduced-motion: no-preference) and (forced-colors: none)").matches ||
      !window.CSS?.supports?.("clip-path", "circle(0px at 0px 0px)")
    ) {
      update()
      return
    }

    const { left, top, width, height } = origin.getBoundingClientRect()
    const x = left + width / 2
    const y = top + height / 2
    const radius = Math.hypot(Math.max(x, innerWidth - x), Math.max(y, innerHeight - y))
    root.style.setProperty("--theme-origin", `${x}px ${y}px`)
    root.style.setProperty("--theme-radius", `${radius + 2}px`)
    root.dataset.themeTransition = ""

    try {
      const transition = document.startViewTransition(() => {
        if (current === transition) update()
      })
      current = transition
      void transition.ready.catch(() => undefined)
      void transition.finished.finally(() => {
        if (current === transition) clear()
      })
    } catch {
      clear()
      update()
    }
  }

  return { run, cancel }
}

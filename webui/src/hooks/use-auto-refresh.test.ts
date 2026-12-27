import { act, renderHook } from "@testing-library/react"
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest"

import { useAutoRefresh } from "./use-auto-refresh"

beforeEach(() => {
  vi.useFakeTimers()
  setHidden(false)
})

afterEach(() => {
  vi.useRealTimers()
  vi.restoreAllMocks()
})

/** 让 jsdom 的只读 document.hidden 变成可控值，并派发事件触发监听。 */
function setHidden(hidden: boolean) {
  Object.defineProperty(document, "hidden", { value: hidden, configurable: true })
  document.dispatchEvent(new Event("visibilitychange"))
}

function advance(ms: number) {
  act(() => { vi.advanceTimersByTime(ms) })
}

describe("useAutoRefresh", () => {
  it.each([0, -1, NaN, Infinity])("关闭档位 %s 不创建定时器，也不监听可见性", sec => {
    const tick = vi.fn()
    const listen = vi.spyOn(document, "addEventListener")
    renderHook(() => useAutoRefresh(sec, tick))
    expect(listen).not.toHaveBeenCalledWith("visibilitychange", expect.any(Function))
    expect(vi.getTimerCount()).toBe(0)
    advance(3600_000)
    setHidden(false)
    expect(tick).not.toHaveBeenCalled()
  })

  it("按档位周期反复触发，节奏稳定", () => {
    const tick = vi.fn()
    renderHook(() => useAutoRefresh(5, tick))

    advance(10_000)
    expect(tick).toHaveBeenCalledTimes(2)

    // 继续走 100 秒：每 5 秒一次，即 20 次，累计 22 次
    advance(100_000)
    expect(tick).toHaveBeenCalledTimes(22)

    // 不足一个间隔不再触发
    advance(2_500)
    expect(tick).toHaveBeenCalledTimes(22)
  })

  it.each([true, false])("初始隐藏=%s：隐藏期间暂停，回前台先补一次再重新排期", hidden => {
    setHidden(hidden)
    const tick = vi.fn()
    renderHook(() => useAutoRefresh(5, tick))
    if (!hidden) setHidden(true)
    expect(vi.getTimerCount()).toBe(0)
    advance(60_000)
    expect(tick).not.toHaveBeenCalled()

    setHidden(false)
    expect(tick).toHaveBeenCalledTimes(1)
    advance(5_000)
    expect(tick).toHaveBeenCalledTimes(2)
  })

  it("回调走 ref：组件重渲染不重置计时，也不拿到过期闭包", () => {
    const tick = vi.fn()
    const { result, rerender } = renderHook(
      ({ s }) => useAutoRefresh(5, () => tick(s)),
      { initialProps: { s: 1 } }
    )

    advance(2_500)
    rerender({ s: 2 })
    advance(2_500)
    expect(tick).toHaveBeenCalledTimes(1)
    expect(tick).toHaveBeenCalledWith(2)
    expect(result.current).toBeUndefined()
  })

  it("卸载后不再触发", () => {
    const tick = vi.fn()
    const { unmount } = renderHook(() => useAutoRefresh(5, tick))

    advance(6_000)
    expect(tick).toHaveBeenCalledTimes(1)

    unmount()
    setHidden(false)
    advance(60_000)
    expect(tick).toHaveBeenCalledTimes(1)
  })

  it("档位变化时重建计时器，立即开始按新周期走", () => {
    const tick = vi.fn()
    const { rerender } = renderHook(({ s }) => useAutoRefresh(s, tick), { initialProps: { s: 60 } })

    advance(60_000)
    expect(tick).toHaveBeenCalledTimes(1)

    rerender({ s: 5 })
    advance(5_000)
    expect(tick).toHaveBeenCalledTimes(2)
  })
})

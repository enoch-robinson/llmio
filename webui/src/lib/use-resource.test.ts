import { act, renderHook, waitFor } from "@testing-library/react"
import { expect, it, vi } from "vitest"
import { deferNextInAct } from "@/test/async"
import { useKeyedResource, useResource } from "./use-resource"

it("A → B → A 只接受最后一次的空结果，不上报迟到的错误", async () => {
  const load = vi.fn<(key: string) => Promise<string[]>>()
  const first = deferNextInAct(load)
  const second = deferNextInAct(load)
  load.mockResolvedValueOnce([])
  const report = vi.fn()
  const { result, rerender } = renderHook((key: string) => useKeyedResource(load, key, report), { initialProps: "A" })
  rerender("B")
  rerender("A")
  await waitFor(() => expect(result.current.data).toEqual([]))
  await first.resolve(["old A"])
  await second.reject(new Error("old B"))
  expect(result.current).toMatchObject({ data: [], loading: false, error: undefined })
  expect(report).not.toHaveBeenCalled()
})

it("重试只标记当前键，切键后不带旧错误或刷新状态", async () => {
  const load = vi.fn<(key: string, filter?: string) => Promise<string>>()
  const first = deferNextInAct(load)
  const retry = deferNextInAct(load)
  const next = deferNextInAct(load)
  const report = vi.fn()
  const { result, rerender } = renderHook((key: string) => useKeyedResource(load, key, report), {
    initialProps: "A",
  })
  expect(result.current).toMatchObject({ loading: true, refreshing: false })
  const reason = new Error("offline")
  await first.reject(reason)
  expect(report).toHaveBeenCalledExactlyOnceWith(reason)
  expect(result.current).toMatchObject({ loading: false, refreshing: false, error: "offline" })

  act(result.current.retry)
  expect(result.current).toMatchObject({ loading: true, refreshing: true, error: undefined })
  await retry.resolve("A")
  expect(result.current).toMatchObject({ loading: false, refreshing: false, data: "A" })

  rerender("B")
  expect(result.current).toMatchObject({ loading: true, refreshing: false, data: undefined, error: undefined })
  await next.resolve("B")
  expect(result.current.data).toBe("B")
  expect(load.mock.calls).toEqual([["A"], ["A"], ["B"]])
})

it.each([undefined, "loading", "always"] as const)("keep=%s 只按约定保留刷新数据，不传额外参数", async keep => {
  const load = vi.fn<(...types: string[]) => Promise<number>>()
  const first = deferNextInAct(load)
  const stale = deferNextInAct(load)
  const current = deferNextInAct(load)
  const { result } = renderHook(() => useResource(load, { keep }))
  await first.resolve(0)
  act(result.current.retry)
  expect(result.current).toMatchObject({ loading: true, refreshing: true, data: keep ? 0 : undefined })
  act(result.current.retry)
  await current.reject(new Error("failed"))
  await stale.resolve(42)
  expect(result.current).toMatchObject({
    loading: false,
    refreshing: false,
    data: keep === "always" ? 0 : undefined,
    error: "failed",
  })
  expect(load.mock.calls).toEqual([[], [], []])
})

it("禁用后清除保留值，忽略迟到失败，重新启用从首次加载开始", async () => {
  const load = vi.fn<() => Promise<string>>()
  const first = deferNextInAct(load)
  const stale = deferNextInAct(load)
  const next = deferNextInAct(load)
  const report = vi.fn()
  const { result, rerender } = renderHook(
    (enabled: boolean) => useResource(enabled ? load : undefined, { keep: "always", report }),
    { initialProps: true },
  )
  await first.resolve("old")
  act(result.current.retry)
  rerender(false)
  act(result.current.retry)
  await stale.reject(new Error("late"))
  expect(report).not.toHaveBeenCalled()
  expect(load).toHaveBeenCalledTimes(2)
  const pending = { data: undefined, error: undefined, loading: true, refreshing: false }
  expect(result.current).toMatchObject(pending)
  rerender(true)
  expect(result.current).toMatchObject(pending)
  await next.resolve("new")
  expect(result.current.data).toBe("new")
})

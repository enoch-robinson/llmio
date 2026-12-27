import { act, renderHook } from "@testing-library/react"
import { expect, it, vi } from "vitest"
import { deferred } from "@/test/async"
import { useEditor } from "./use-editor"

it("失败保留编辑对象并解锁，重试成功后关闭", async () => {
  const { result } = renderHook(useEditor<number>)
  const success = vi.fn(), failure = vi.fn()
  const error = new Error("offline")
  act(() => result.current.begin(1))
  await act(() => result.current.save(() => Promise.reject(error), success, failure))
  expect(failure).toHaveBeenCalledWith(error)
  expect(result.current).toMatchObject({ open: true, editing: 1, saving: false })
  await act(() => result.current.save(async () => 2, success, failure))
  expect(success).toHaveBeenCalledWith(2)
  expect(result.current.isOpen()).toBe(false)
})

it.each(["resolve", "reject"] as const)("同一轮只能提交一次，重新打开后忽略旧提交 %s", async finish => {
  const { result } = renderHook(useEditor)
  const pending = deferred<Error>()
  const write = vi.fn(() => pending.promise), notify = vi.fn()
  act(() => result.current.begin())
  const { save, isCurrent } = result.current
  expect(isCurrent()).toBe(true)
  const submit = () => save(write, notify, notify)
  act(() => { void submit(); void submit() })
  expect(result.current.saving).toBe(true)
  await act(() => result.current.save(write, notify, notify))
  act(() => { result.current.close(); result.current.begin() })
  expect(isCurrent()).toBe(false)
  await act(submit)
  await act(async () => pending[finish](new Error()))
  expect(write).toHaveBeenCalledTimes(1)
  expect(notify).not.toHaveBeenCalled()
  expect(result.current).toMatchObject({ open: true, editing: null, saving: false })
})

it("提交成功后打开下一条，卸载后不再通知", async () => {
  const { result, unmount } = renderHook(useEditor<number>)
  const { begin } = result.current
  const notify = vi.fn()
  act(() => begin())
  await act(() => result.current.save(async () => 2, begin, notify))
  expect(result.current.editing).toBe(2)
  await act(async () => {
    const saved = result.current.save(async () => 3, notify, notify)
    unmount()
    await saved
  })
  expect(notify).not.toHaveBeenCalled()
})

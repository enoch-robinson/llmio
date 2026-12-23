import { act, renderHook } from "@testing-library/react"
import { beforeEach, describe, expect, it, vi } from "vitest"

vi.mock("@/lib/api", () => ({
  testModelProvider: vi.fn(),
}))

vi.mock("@microsoft/fetch-event-source", () => ({
  fetchEventSource: vi.fn(),
}))

import {
  fetchEventSource,
  type EventSourceMessage,
} from "@microsoft/fetch-event-source"
import { testModelProvider } from "@/lib/api"
import { useModelProviderTesting } from "@/routes/model-providers/use-model-provider-testing"

const mocked = {
  testModelProvider: vi.mocked(testModelProvider),
  fetchEventSource: vi.mocked(fetchEventSource),
}

function deferred<T>() {
  let resolve!: (value: T) => void
  let reject!: (reason?: unknown) => void
  const promise = new Promise<T>((res, rej) => {
    resolve = res
    reject = rej
  })
  return { promise, resolve, reject }
}

beforeEach(() => {
  vi.clearAllMocks()
  localStorage.setItem("authToken", "token")
})

describe("useModelProviderTesting · 重新打开测试", () => {
  it("重新打开同一提供商时清除上一次已完成的结果", async () => {
    mocked.testModelProvider.mockResolvedValueOnce({ message: "ok" })
    const { result } = renderHook(() => useModelProviderTesting())

    act(() => result.current.openTestDialog(11))
    await act(async () => {
      await result.current.executeTest()
    })
    expect(result.current.testResults[11]).toEqual({
      loading: false,
      result: { message: "ok" },
    })

    act(() => result.current.closeTestDialog())
    act(() => result.current.openTestDialog(11))

    expect(result.current.testResults[11]).toBeUndefined()
  })

  it("关闭后重新打开时忽略旧的在途连通性请求", async () => {
    const pending = deferred<{ message: string }>()
    mocked.testModelProvider.mockReturnValueOnce(pending.promise)
    const { result } = renderHook(() => useModelProviderTesting())

    act(() => result.current.openTestDialog(11))
    act(() => {
      void result.current.executeTest()
    })
    expect(result.current.testResults[11]).toEqual({ loading: true, result: null })

    act(() => result.current.closeTestDialog())
    act(() => result.current.openTestDialog(11))
    expect(result.current.testResults[11]).toBeUndefined()

    await act(async () => {
      pending.resolve({ message: "old-result" })
      await Promise.resolve()
    })

    expect(result.current.testResults[11]).toBeUndefined()
  })

  it("旧会话的 React 测试事件与关闭回调不会污染新打开的对话框", async () => {
    let oldHandlers: Parameters<typeof fetchEventSource>[1] | undefined
    mocked.fetchEventSource.mockImplementationOnce((_url, options) => {
      oldHandlers = options
      return new Promise(() => {})
    })
    const { result } = renderHook(() => useModelProviderTesting())

    act(() => {
      result.current.openTestDialog(11)
      result.current.setTestType("react")
    })
    await act(async () => {
      void result.current.executeTest()
    })
    expect(oldHandlers).toBeDefined()
    const signal = oldHandlers!.signal as AbortSignal

    act(() => result.current.closeTestDialog())
    expect(signal.aborted).toBe(true)
    act(() => result.current.openTestDialog(11))
    act(() => result.current.setTestType("react"))

    act(() => {
      oldHandlers!.onmessage?.({
        event: "success",
        data: "stale-success",
        id: "",
        retry: 0,
      } as EventSourceMessage)
      oldHandlers!.onclose?.()
    })

    expect(result.current.reactTestResult).toEqual({
      loading: false,
      messages: "",
      success: null,
      error: null,
    })
  })
})

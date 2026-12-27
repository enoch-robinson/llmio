import { act, renderHook } from "@testing-library/react"
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest"
import type { FetchEventSourceInit } from "@microsoft/fetch-event-source"

const fetchEventSourceMock = vi.hoisted(() => vi.fn())

vi.mock("@microsoft/fetch-event-source", () => ({
  fetchEventSource: fetchEventSourceMock,
}))

vi.mock("@/lib/api", async (importOriginal) => {
  const actual = await importOriginal<typeof import("@/lib/api")>()
  return {
    ...actual,
    testModelProvider: vi.fn(),
  }
})

import i18n from "@/i18n"
import { testModelProvider } from "@/lib/api"
import { useModelProviderTesting } from "@/routes/model-providers/use-model-provider-testing"

const mocked = {
  testModelProvider: vi.mocked(testModelProvider),
}
let originalLocation: Location

function deferred<T>() {
  let resolve!: (value: T) => void
  let reject!: (reason?: unknown) => void
  const promise = new Promise<T>((res, rej) => {
    resolve = res
    reject = rej
  })
  return { promise, resolve, reject }
}

beforeEach(async () => {
  vi.clearAllMocks()
  fetchEventSourceMock.mockReset()
  originalLocation = window.location
  localStorage.setItem("authToken", "token")
  sessionStorage.clear()
  await i18n.changeLanguage("zh-CN")
})

afterEach(() => {
  vi.restoreAllMocks()
  Object.defineProperty(window, "location", {
    value: originalLocation,
    configurable: true,
    writable: true,
  })
})

function setupReactTest() {
  const { result } = renderHook(() => useModelProviderTesting())
  act(() => {
    result.current.openTestDialog(11)
    result.current.setTestType("react")
  })
  return result
}

type FetchEventSourceCall = [input: string, init: FetchEventSourceInit]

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
    let oldHandlers: FetchEventSourceInit | undefined
    fetchEventSourceMock.mockImplementationOnce((_url: string, options: FetchEventSourceInit) => {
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
      })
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

describe("useModelProviderTesting · SSE 测试", () => {
  it("SSE 请求携带专用头、禁止跟随重定向且不发送 Authorization", async () => {
    localStorage.setItem("authToken", "sse-token")
    fetchEventSourceMock.mockResolvedValue(undefined)
    const result = setupReactTest()

    await act(async () => {
      await result.current.executeTest()
    })

    expect(fetchEventSourceMock).toHaveBeenCalledTimes(1)
    const [url, init] = fetchEventSourceMock.mock.calls[0] as FetchEventSourceCall
    expect(url).toBe("/api/test/react/11")
    expect(init.method).toBe("GET")
    expect(init.redirect).toBe("error")
    expect(init.headers).toEqual({ "X-LLMIO-Admin-Token": "sse-token" })
    expect((init.headers as Record<string, string>).Authorization).toBeUndefined()
  })

  it("无令牌时 SSE 请求不携带鉴权头", async () => {
    localStorage.removeItem("authToken")
    fetchEventSourceMock.mockResolvedValue(undefined)
    const result = setupReactTest()

    await act(async () => {
      await result.current.executeTest()
    })

    const [, init] = fetchEventSourceMock.mock.calls[0] as FetchEventSourceCall
    expect(init.headers).toEqual({})
  })

  it("使用当前语言标记工具事件和测试结果", async () => {
    await i18n.changeLanguage("en-US")
    fetchEventSourceMock.mockImplementationOnce(async (_input: string, init: FetchEventSourceInit) => {
      for (const event of ["start", "toolcall", "toolres", "message", "success"]) {
        init.onmessage?.({ event, data: "data", id: "" })
      }
    })
    const result = setupReactTest()
    await act(async () => { await result.current.executeTest() })
    expect(result.current.reactTestResult.messages).toBe(
      "[Test started] data\n\n[Tool call] data\n\n[Tool output] data\ndata\n[Success] data"
    )
  })

  it("onopen 收到 429 时显示等待秒数", async () => {
    vi.spyOn(console, "error").mockImplementation(() => {})
    localStorage.setItem("authToken", "sse-token")
    fetchEventSourceMock.mockImplementation(async (_input: string, init: FetchEventSourceInit) => {
      await init.onopen?.(new Response("", { status: 429, headers: { "Retry-After": "12" } }))
    })
    const result = setupReactTest()

    await act(async () => {
      await result.current.executeTest()
    })

    expect(result.current.reactTestResult.loading).toBe(false)
    expect(result.current.reactTestResult.success).toBe(false)
    expect(result.current.reactTestResult.error).toBe("请求过于频繁，请在 12 秒后重试")
  })

  it("onopen 收到 429 且无 Retry-After 时给出兜底提示", async () => {
    vi.spyOn(console, "error").mockImplementation(() => {})
    localStorage.setItem("authToken", "sse-token")
    fetchEventSourceMock.mockImplementation(async (_input: string, init: FetchEventSourceInit) => {
      await init.onopen?.(new Response("", { status: 429 }))
    })
    const result = setupReactTest()

    await act(async () => {
      await result.current.executeTest()
    })

    expect(result.current.reactTestResult.error).toBe("请求过于频繁，请稍后重试")
    expect(result.current.reactTestResult.loading).toBe(false)
  })

  it("onopen 收到 200 SSE 时不设置错误", async () => {
    localStorage.setItem("authToken", "sse-token")
    fetchEventSourceMock.mockImplementation(async (_input: string, init: FetchEventSourceInit) => {
      await init.onopen?.(
        new Response("", { status: 200, headers: { "Content-Type": "text/event-stream" } })
      )
    })
    const result = setupReactTest()

    await act(async () => {
      await result.current.executeTest()
    })

    expect(result.current.reactTestResult.error).toBeNull()
  })

  it("onopen 收到 401 时跳转登录页、保留返回路径并报错", async () => {
    vi.spyOn(console, "error").mockImplementation(() => {})
    Object.defineProperty(window, "location", {
      configurable: true,
      value: { href: "/model-providers?tab=react", pathname: "/model-providers", search: "?tab=react" },
    })
    localStorage.setItem("authToken", "expired-token")
    fetchEventSourceMock.mockImplementation(async (_input: string, init: FetchEventSourceInit) => {
      await init.onopen?.(new Response("", { status: 401 }))
    })
    const result = setupReactTest()

    await act(async () => {
      await result.current.executeTest()
    })

    expect(window.location.href).toBe("/login")
    expect(sessionStorage.getItem("loginReturn")).toBe("/model-providers?tab=react")
    expect(result.current.reactTestResult.loading).toBe(false)
    expect(result.current.reactTestResult.success).toBe(false)
    expect(result.current.reactTestResult.error).toBe("Unauthorized")
  })

  it.each(["text/html", "text/event-stream-invalid"])("onopen 拒绝 500 或非 SSE 响应 %s", async (type) => {
    vi.spyOn(console, "error").mockImplementation(() => {})
    localStorage.setItem("authToken", "sse-token")

    fetchEventSourceMock.mockImplementationOnce(async (_input: string, init: FetchEventSourceInit) => {
      await init.onopen?.(new Response("boom", { status: 500, headers: { "Content-Type": "application/json" } }))
    })
    const result = setupReactTest()
    await act(async () => {
      await result.current.executeTest()
    })
    expect(result.current.reactTestResult.loading).toBe(false)
    expect(result.current.reactTestResult.success).toBe(false)
    expect(result.current.reactTestResult.error).toBe("测试失败: HTTP 500")

    fetchEventSourceMock.mockImplementationOnce(async (_input: string, init: FetchEventSourceInit) => {
      await init.onopen?.(new Response("error", { status: 200, headers: { "Content-Type": type } }))
    })
    await act(async () => {
      await result.current.executeTest()
    })
    expect(result.current.reactTestResult.loading).toBe(false)
    expect(result.current.reactTestResult.success).toBe(false)
    expect(result.current.reactTestResult.error).toBe("测试失败: HTTP 200")
  })

  it("旧请求的 onopen 错误不会写入新打开的状态", async () => {
    let oldInit: FetchEventSourceInit | undefined
    fetchEventSourceMock.mockImplementationOnce((_input: string, init: FetchEventSourceInit) => {
      oldInit = init
      return new Promise(() => {})
    })
    const result = setupReactTest()
    await act(async () => {
      void result.current.executeTest()
    })
    expect(oldInit).toBeDefined()

    act(() => result.current.closeTestDialog())
    act(() => result.current.openTestDialog(11))
    act(() => result.current.setTestType("react"))

    await act(async () => {
      await oldInit!.onopen?.(new Response("", { status: 429, headers: { "Retry-After": "9" } }))
    })

    expect(result.current.reactTestResult).toEqual({
      loading: false,
      messages: "",
      success: null,
      error: null,
    })
    expect(sessionStorage.getItem("loginReturn")).toBeNull()
  })
})

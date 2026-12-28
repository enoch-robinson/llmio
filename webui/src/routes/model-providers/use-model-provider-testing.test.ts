import { act, renderHook } from "@testing-library/react"
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest"
import type { FetchEventSourceInit } from "@microsoft/fetch-event-source"

const fetchEventSourceMock = vi.hoisted(() =>
  vi.fn<(url: string, init: FetchEventSourceInit) => Promise<void>>()
)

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
import { deferNext } from "@/test/async"
import { useModelProviderTesting } from "@/routes/model-providers/use-model-provider-testing"

const connectivity = vi.mocked(testModelProvider)
let originalLocation: Location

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

function setup(type: "react" | "connectivity" = "react") {
  const { result } = renderHook(() => useModelProviderTesting())
  function open() {
    act(() => {
      result.current.openTestDialog(11)
      result.current.setTestType(type)
    })
  }
  open()
  return { result, open }
}

async function runStream() {
  const { result } = setup()
  await act(() => result.current.executeTest())
  expect(fetchEventSourceMock).toHaveBeenCalledTimes(1)
  const [url, init] = fetchEventSourceMock.mock.calls[0]
  return { url, init, state: result.current.reactTestResult }
}

async function openResponse(response: Response) {
  if (!response.ok) vi.spyOn(console, "error").mockImplementation(() => {})
  fetchEventSourceMock.mockImplementationOnce(async (_, init) => {
    await init.onopen?.(response)
  })
  return (await runStream()).state
}

function reopenDuringStream() {
  fetchEventSourceMock.mockReturnValueOnce(new Promise(() => {}))
  const { result, open } = setup()
  act(() => {
    void result.current.executeTest()
  })
  const [, old] = fetchEventSourceMock.mock.calls[0]
  expect(old).toBeDefined()
  act(() => result.current.closeTestDialog())
  expect(old.signal?.aborted).toBe(true)
  open()
  return { old, result }
}

const idle = { loading: false, messages: "", success: null, error: null }

describe("useModelProviderTesting · 重新打开测试", () => {
  it("重新打开同一提供商时清除上一次已完成的结果", async () => {
    connectivity.mockResolvedValueOnce({ message: "ok" })
    const { result, open } = setup("connectivity")
    await act(() => result.current.executeTest())
    expect(result.current.connectivity).toEqual({
      loading: false,
      result: { message: "ok" },
    })

    act(() => result.current.closeTestDialog())
    open()
    expect(result.current.connectivity).toBeUndefined()
  })

  it("关闭后重新打开时忽略旧的在途连通性请求", async () => {
    const pending = deferNext(connectivity)
    const { result, open } = setup("connectivity")
    act(() => {
      void result.current.executeTest()
    })
    expect(result.current.connectivity).toEqual({ loading: true, result: null })

    act(() => result.current.closeTestDialog())
    open()
    expect(result.current.connectivity).toBeUndefined()

    await act(async () => {
      pending.resolve({ message: "old-result" })
      await Promise.resolve()
    })

    expect(result.current.connectivity).toBeUndefined()
  })

  it("旧会话的 React 测试事件与关闭回调不会污染新打开的对话框", async () => {
    const { old, result } = reopenDuringStream()
    act(() => {
      old.onmessage?.({
        event: "success",
        data: "stale-success",
        id: "",
        retry: 0,
      })
      old.onclose?.()
    })
    expect(result.current.reactTestResult).toEqual(idle)
  })
})

describe("useModelProviderTesting · SSE 测试", () => {
  it.each([
    { token: "sse-token", headers: { "X-LLMIO-Admin-Token": "sse-token" } },
    { token: null, headers: {} },
  ])("SSE 请求禁止重定向，只携带预期请求头 $headers", async ({ token, headers }) => {
    if (token) localStorage.setItem("authToken", token)
    else localStorage.removeItem("authToken")
    fetchEventSourceMock.mockResolvedValue(undefined)
    const { url, init } = await runStream()
    expect(url).toBe("/api/test/react/11")
    expect(init.method).toBe("GET")
    expect(init.redirect).toBe("error")
    expect(init.headers).toEqual(headers)
    expect((init.headers as Record<string, string>).Authorization).toBeUndefined()
  })

  it("使用当前语言标记工具事件和测试结果", async () => {
    await i18n.changeLanguage("en-US")
    fetchEventSourceMock.mockImplementationOnce(async (_input: string, init: FetchEventSourceInit) => {
      for (const event of ["start", "toolcall", "toolres", "message", "success"]) {
        init.onmessage?.({ event, data: "data", id: "" })
      }
    })
    const { state } = await runStream()
    expect(state.messages).toBe(
      "[Test started] data\n\n[Tool call] data\n\n[Tool output] data\ndata\n[Success] data"
    )
  })

  it.each([
    { retryAfter: "12", error: "请求过于频繁，请在 12 秒后重试" },
    { retryAfter: null, error: "请求过于频繁，请稍后重试" },
  ])("onopen 收到 429，Retry-After=$retryAfter", async ({ retryAfter, error }) => {
    localStorage.setItem("authToken", "sse-token")
    const headers = retryAfter ? { "Retry-After": retryAfter } : undefined
    const state = await openResponse(new Response("", { status: 429, headers }))
    expect(state).toMatchObject({ loading: false, success: false, error })
  })

  it("onopen 收到 200 SSE 时不设置错误", async () => {
    localStorage.setItem("authToken", "sse-token")
    const headers = { "Content-Type": "text/event-stream" }
    const state = await openResponse(new Response("", { status: 200, headers }))
    expect(state.error).toBeNull()
  })

  it("onopen 收到 401 时跳转登录页、保留返回路径并报错", async () => {
    Object.defineProperty(window, "location", {
      configurable: true,
      value: { href: "/model-providers?tab=react", pathname: "/model-providers", search: "?tab=react" },
    })
    localStorage.setItem("authToken", "expired-token")
    const state = await openResponse(new Response("", { status: 401 }))
    expect(window.location.href).toBe("/login")
    expect(sessionStorage.getItem("loginReturn")).toBe("/model-providers?tab=react")
    expect(state).toMatchObject({ loading: false, success: false, error: "Unauthorized" })
  })

  it.each(["text/html", "text/event-stream-invalid"])("onopen 拒绝 500 或非 SSE 响应 %s", async (type) => {
    vi.spyOn(console, "error").mockImplementation(() => {})
    localStorage.setItem("authToken", "sse-token")

    const { result } = setup()
    for (const [status, contentType, body] of [
      [500, "application/json", "boom"],
      [200, type, "error"],
    ] as const) {
      fetchEventSourceMock.mockImplementationOnce(async (_, init) => {
        await init.onopen?.(new Response(body, { status, headers: { "Content-Type": contentType } }))
      })
      await act(() => result.current.executeTest())
      expect(result.current.reactTestResult).toMatchObject({
        loading: false,
        success: false,
        error: `测试失败: HTTP ${status}`,
      })
    }
  })

  it("旧请求的 onopen 错误不会写入新打开的状态", async () => {
    const { old, result } = reopenDuringStream()
    await act(async () => {
      await old.onopen?.(new Response("", { status: 429, headers: { "Retry-After": "9" } }))
    })

    expect(result.current.reactTestResult).toEqual(idle)
    expect(sessionStorage.getItem("loginReturn")).toBeNull()
  })
})

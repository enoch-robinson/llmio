import { afterEach, beforeEach, describe, expect, it, vi } from "vitest"

vi.mock("@/lib/api", async (importOriginal) => {
  const actual = await importOriginal<typeof import("@/lib/api")>()
  return {
    ...actual,
    apiRequest: vi.fn(),
  }
})

import i18n from "@/i18n"
import { apiRequest } from "@/lib/api"
import {
  enableChatgptSessionAffinity,
  fetchChatgptHelper,
  getChatgptSessionAffinity,
  getChatgptUsage,
  getFastStats,
  saveChatgptConcurrency,
  testChatgptFast,
  type ChatgptUsage,
} from "@/routes/providers/chatgpt-api"

const mocked = {
  apiRequest: vi.mocked(apiRequest),
}

const fetchMock = vi.fn<typeof fetch>()
let originalLocation: Location

beforeEach(async () => {
  vi.clearAllMocks()
  localStorage.clear()
  sessionStorage.clear()
  fetchMock.mockReset()
  vi.stubGlobal("fetch", fetchMock)
  originalLocation = window.location
  await i18n.changeLanguage("en-US")
})

afterEach(() => {
  vi.unstubAllGlobals()
  Object.defineProperty(window, "location", {
    value: originalLocation,
    configurable: true,
    writable: true,
  })
})

describe("ChatGPT 用量 API", () => {
  it("并发设置按授权时间平铺提交五项数值并返回配置", async () => {
    const stamp = "2026-12-22T09:00:00.123456789+08:00"
    const settings = { concurrency: 0, fast_concurrency: 2, device_concurrency: 1, queue_size: 20, queue_seconds: 60 }
    mocked.apiRequest.mockResolvedValueOnce(settings)
    await expect(saveChatgptConcurrency(stamp, settings)).resolves.toEqual(settings)
    expect(mocked.apiRequest).toHaveBeenCalledWith("/chatgpt/concurrency", expect.objectContaining({ method: "PUT" }))
    expect(JSON.parse(String(mocked.apiRequest.mock.calls[0][1]?.body))).toEqual({ authorized_at: stamp, ...settings })
  })

  it("自动关联只提交已预览的版本和当前授权时间", async () => {
    const stamp = "2026-12-22T09:00:00+08:00"
    await getChatgptSessionAffinity(stamp)
    expect(mocked.apiRequest).toHaveBeenCalledWith(
      "/chatgpt/session-affinity?authorized_at=2026-12-22T09%3A00%3A00%2B08%3A00",
      { signal: expect.any(AbortSignal) }
    )
    await enableChatgptSessionAffinity(stamp, "revision-a")
    expect(mocked.apiRequest).toHaveBeenLastCalledWith("/chatgpt/session-affinity", {
      method: "POST",
      body: JSON.stringify({ authorized_at: stamp, revision: "revision-a", confirm: true }),
    })
  })
  it("Fast 测试只提交已确认的上游和授权时间，统计单独读取", async () => {
    await testChatgptFast("gpt-test", "2026-12-22T09:00:00Z")
    expect(mocked.apiRequest).toHaveBeenCalledWith("/chatgpt/fast/test", {
      method: "POST",
      body: JSON.stringify({ upstream: "gpt-test", authorized_at: "2026-12-22T09:00:00Z", confirm: true }),
    })
    await getFastStats("2026-12-22T09:00:00.123456789+08:00")
    expect(mocked.apiRequest).toHaveBeenLastCalledWith(
      "/chatgpt/fast/stats?authorized_at=2026-12-22T09%3A00%3A00.123456789%2B08%3A00",
      { signal: expect.any(AbortSignal) }
    )
  })
  it("读取本地用量聚合", async () => {
    const payload: ChatgptUsage = {
      authorized_at: "2026-12-22T09:00:00Z",
      as_of: "2026-12-22T10:00:00Z",
      periods: [],
    }
    mocked.apiRequest.mockResolvedValue(payload)

    await expect(getChatgptUsage()).resolves.toEqual(payload)
    expect(mocked.apiRequest).toHaveBeenCalledWith(
      "/chatgpt/usage",
      expect.objectContaining({ signal: expect.any(AbortSignal) })
    )
  })
})

describe("fetchChatgptHelper · 助手下载", () => {
  it("携带管理专用头、禁止跟随重定向并返回原始二进制", async () => {
    localStorage.setItem("authToken", "helper-token")
    const expectedBlob = { helper: true } as unknown as Blob
    fetchMock.mockResolvedValue({
      status: 200,
      ok: true,
      blob: async () => expectedBlob,
    } as unknown as Response)

    const blob = await fetchChatgptHelper("llmio-auth-linux-amd64")

    expect(blob).toBe(expectedBlob)
    const [url, init] = fetchMock.mock.calls[0]
    expect(url).toBe("/api/chatgpt/helpers/llmio-auth-linux-amd64")
    expect(init?.redirect).toBe("error")
    const headers = init?.headers as Record<string, string>
    expect(headers["X-LLMIO-Admin-Token"]).toBe("helper-token")
    expect(headers["Authorization"]).toBeUndefined()
  })

  it("401 跳登录页并保留返回路径", async () => {
    Object.defineProperty(window, "location", {
      value: { href: "", pathname: "/providers", search: "?tab=chatgpt" },
      configurable: true,
      writable: true,
    })
    localStorage.setItem("authToken", "expired")
    fetchMock.mockResolvedValue(new Response("", { status: 401 }))

    await expect(fetchChatgptHelper("helper")).rejects.toThrow("Unauthorized")
    expect(window.location.href).toBe("/login")
    expect(sessionStorage.getItem("loginReturn")).toBe("/providers?tab=chatgpt")
  })

  it("429 读取 Retry-After 报可读错误且不跳转登录页", async () => {
    Object.defineProperty(window, "location", {
      value: { href: "/providers", pathname: "/providers", search: "" },
      configurable: true,
      writable: true,
    })
    localStorage.setItem("authToken", "helper-token")
    fetchMock.mockResolvedValue(
      new Response("", { status: 429, headers: { "Retry-After": "17" } })
    )

    await expect(fetchChatgptHelper("helper")).rejects.toThrow("Retry after 17 second(s)")
    expect(window.location.href).toBe("/providers")
    expect(sessionStorage.getItem("loginReturn")).toBeNull()
  })

  it("429 缺少 Retry-After 时给出兜底可读错误", async () => {
    Object.defineProperty(window, "location", {
      value: { href: "/providers", pathname: "/providers", search: "" },
      configurable: true,
      writable: true,
    })
    localStorage.setItem("authToken", "helper-token")
    fetchMock.mockResolvedValue(new Response("", { status: 429 }))

    await expect(fetchChatgptHelper("helper")).rejects.toThrow("Retry later")
    expect(window.location.href).toBe("/providers")
  })
})

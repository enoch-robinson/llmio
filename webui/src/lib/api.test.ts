import { afterEach, beforeEach, describe, expect, it, vi } from "vitest"

import i18n from "@/i18n"
import {
  adminAuthHeaders,
  adminFetch,
  apiRequest,
  checkLatestRelease,
  getLogs,
  getRetryAfterSeconds,
  getVersion,
} from "@/lib/api"

/**
 * api 客户端核心行为测试。
 *
 * 只覆盖 apiRequest 这条公共通路（所有 38 个端点函数都走它）与唯一绕过它的
 * checkLatestRelease。端点函数本身是同构的 URL/查询串拼接，逐条枚举测试的
 * 收益低于成本；它们的 URL 正确性由页面集成测试与后端联调保证。
 * 这一取舍记录在 vitest.config.ts 的覆盖率说明里。
 */

type FetchArgs = [input: string, init?: RequestInit]

const fetchMock = vi.fn<(...args: FetchArgs) => Promise<Response>>()

function jsonResponse(body: unknown, status = 200, headers: Record<string, string> = {}) {
  return new Response(JSON.stringify(body), {
    status,
    headers: { "Content-Type": "application/json", ...headers },
  })
}

let originalLocation: Location

beforeEach(async () => {
  fetchMock.mockReset()
  vi.stubGlobal("fetch", fetchMock)
  localStorage.clear()
  originalLocation = window.location
  await i18n.changeLanguage("en-US")
})

afterEach(() => {
  vi.unstubAllGlobals()
  // 某些用例会替换 window.location（jsdom 的 location 不可直接赋值），
  // 这里确保后续测试拿到的是原始对象
  Object.defineProperty(window, "location", { value: originalLocation, configurable: true, writable: true })
  sessionStorage.removeItem("loginReturn")
})

describe("apiRequest · 请求构造", () => {
  it("拼接 /api 前缀", async () => {
    fetchMock.mockResolvedValue(jsonResponse({ code: 200, data: "dev" }))
    await getVersion()
    expect(fetchMock.mock.calls[0][0]).toBe("/api/version")
  })

  it("默认带 JSON 内容类型且禁止跟随重定向", async () => {
    fetchMock.mockResolvedValue(jsonResponse({ code: 200, data: "dev" }))
    await getVersion()
    const init = fetchMock.mock.calls[0][1]!
    expect((init.headers as Record<string, string>)["Content-Type"]).toBe("application/json")
    expect(init.redirect).toBe("error")
  })

  it("localStorage 有 token 时附上专用头且不发送 Authorization", async () => {
    localStorage.setItem("authToken", "secret-token")
    fetchMock.mockResolvedValue(jsonResponse({ code: 200, data: "dev" }))

    await getVersion()

    const init = fetchMock.mock.calls[0][1]!
    const headers = init.headers as Record<string, string>
    expect(headers["X-LLMIO-Admin-Token"]).toBe("secret-token")
    expect(headers["Authorization"]).toBeUndefined()
  })

  it("无 token 时不附专用头也不发送 Authorization", async () => {
    fetchMock.mockResolvedValue(jsonResponse({ code: 200, data: "dev" }))

    await getVersion()

    const init = fetchMock.mock.calls[0][1]!
    const headers = init.headers as Record<string, string>
    expect(headers["X-LLMIO-Admin-Token"]).toBeUndefined()
    expect(headers["Authorization"]).toBeUndefined()
  })

  it("保留调用方附加的头（例如隐私发布的 If-Match）", async () => {
    localStorage.setItem("authToken", "secret-token")
    fetchMock.mockResolvedValue(jsonResponse({ code: 200, data: {} }))

    await apiRequest("/privacy/policies/current", {
      method: "PUT",
      headers: { "If-Match": '"7"' },
      body: "{}",
    })

    const init = fetchMock.mock.calls[0][1]!
    const headers = init.headers as Record<string, string>
    expect(headers["If-Match"]).toBe('"7"')
    expect(headers["X-LLMIO-Admin-Token"]).toBe("secret-token")
    expect(headers["Authorization"]).toBeUndefined()
  })
})

describe("adminAuthHeaders", () => {
  it("无令牌时返回空对象", () => {
    expect(adminAuthHeaders()).toEqual({})
  })

  it("传入令牌时返回专用头且不带 Bearer 前缀", () => {
    expect(adminAuthHeaders("abc")).toEqual({ "X-LLMIO-Admin-Token": "abc" })
  })

  it("从 localStorage 读取令牌", () => {
    localStorage.setItem("authToken", "stored")
    expect(adminAuthHeaders()).toEqual({ "X-LLMIO-Admin-Token": "stored" })
  })
})

describe("adminFetch · 本地路径与头合并", () => {
  it("通用 API 的 Headers 实例也能保留版本条件", async () => {
    fetchMock.mockResolvedValueOnce(jsonResponse({ code: 200, data: {} }))
    await apiRequest("/privacy/policies", { headers: new Headers({ "If-Match": '"8"' }) })
    expect(new Headers(fetchMock.mock.calls[0][1]!.headers).get("If-Match")).toBe('"8"')
  })

  it.each([
    "https://evil.example/api/version",
    "//evil.example/api/version",
    "/\\evil.example/api/version",
    "/api/../version",
    " /api/version",
    "/api/version\n",
    "/api/%5c../version",
    "/apix/version",
    "http://localhost/api/version",
  ])("拒绝不是本地 /api 路径的输入：%s", async (path) => {
    await expect(adminFetch(path)).rejects.toThrow(/local \/api/)
    expect(fetchMock).not.toHaveBeenCalled()
  })

  it("合并 Headers 实例时保留自定义头（含 If-Match）而不丢值", async () => {
    fetchMock.mockResolvedValue(jsonResponse({ code: 200, data: "ok" }))
    await adminFetch(
      "/api/privacy/policies/current",
      { method: "PUT", headers: new Headers({ "If-Match": '"7"', "X-Custom": "value" }) },
      "token-1"
    )
    const init = fetchMock.mock.calls[0][1]!
    const headers = new Headers(init.headers)
    expect(headers.get("X-LLMIO-Admin-Token")).toBe("token-1")
    expect(headers.get("If-Match")).toBe('"7"')
    expect(headers.get("X-Custom")).toBe("value")
    expect(headers.get("Authorization")).toBeNull()
    expect(init.redirect).toBe("error")
  })

  it("合并 [key, value] 元组头时保留自定义头", async () => {
    fetchMock.mockResolvedValue(jsonResponse({ code: 200, data: "ok" }))
    await adminFetch(
      "/api/privacy/policies/current",
      { headers: [["If-Match", '"8"'], ["X-Custom", "tuple"]] },
      "token-2"
    )
    const headers = new Headers(fetchMock.mock.calls[0][1]!.headers)
    expect(headers.get("If-Match")).toBe('"8"')
    expect(headers.get("X-Custom")).toBe("tuple")
    expect(headers.get("X-LLMIO-Admin-Token")).toBe("token-2")
  })
})

describe("getRetryAfterSeconds", () => {
  it("读取正整数秒数，缺失或非法时返回 null", () => {
    expect(getRetryAfterSeconds(new Response("", { status: 429, headers: { "Retry-After": "17" } }))).toBe(17)
    expect(getRetryAfterSeconds(new Response("", { status: 429 }))).toBeNull()
    expect(getRetryAfterSeconds(new Response("", { status: 429, headers: { "Retry-After": "0" } }))).toBeNull()
    expect(getRetryAfterSeconds(new Response("", { status: 429, headers: { "Retry-After": "abc" } }))).toBeNull()
    expect(getRetryAfterSeconds(new Response("", { status: 429, headers: { "Retry-After": "17.5" } }))).toBeNull()
    expect(getRetryAfterSeconds(new Response("", { status: 429, headers: { "Retry-After": "17s" } }))).toBeNull()
    expect(getRetryAfterSeconds(new Response("", { status: 429, headers: { "Retry-After": "-1" } }))).toBeNull()
    expect(getRetryAfterSeconds(new Response("", { status: 429, headers: { "Retry-After": "1e2" } }))).toBeNull()
    expect(getRetryAfterSeconds(new Response("", { status: 429, headers: { "Retry-After": "999999999999999999999999" } }))).toBeNull()
    expect(getRetryAfterSeconds(new Response("", { status: 429, headers: { "Retry-After": " 17 " } }))).toBe(17)
  })
})

describe("apiRequest · 响应处理", () => {
  it("返回信封里的 data，而不是整个响应体", async () => {
    fetchMock.mockResolvedValue(jsonResponse({ code: 200, message: "success", data: "v1.2.3" }))
    await expect(getVersion()).resolves.toBe("v1.2.3")
  })

  it("业务码非 200 时抛出信封里的 message", async () => {
    // 后端的 BadRequest / NotFound 以 HTTP 200 + 业务码返回，
    // 因此只判断 HTTP 状态会漏掉这些错误
    fetchMock.mockResolvedValue(jsonResponse({ code: 400, message: "参数不合法" }))
    await expect(getVersion()).rejects.toThrow("参数不合法")
  })

  it("HTTP 非 2xx 时抛出状态信息", async () => {
    fetchMock.mockResolvedValue(new Response("boom", { status: 500, statusText: "Server Error" }))
    await expect(getVersion()).rejects.toThrow(/500/)
  })

  it("保留 JSON 错误原因以及 HTTP 状态", async () => {
    fetchMock.mockResolvedValue(jsonResponse({ error: { message: "route disabled" } }, 403))
    await expect(getVersion()).rejects.toThrow(/403.*route disabled/)
  })

  it("401 时跳转登录页、记录返回路径并抛 Unauthorized", async () => {
    // jsdom 不允许直接赋值 location.href，用 defineProperty 替换整个 location
    const replace = vi.fn()
    Object.defineProperty(window, "location", {
      value: { href: "", pathname: "/logs", search: "?page=3", replace },
      configurable: true,
      writable: true,
    })

    fetchMock.mockResolvedValue(new Response("", { status: 401 }))

    await expect(getVersion()).rejects.toThrow("Unauthorized")
    // 后端必须返回真实 HTTP 401 才会走到这里，这也是它用 ErrorWithHttpStatus
    // 而非统一信封的原因
    expect(window.location.href).toBe("/login")
    expect(sessionStorage.getItem("loginReturn")).toBe("/logs?page=3")
  })

  it("401 优先于业务码判断", async () => {
    Object.defineProperty(window, "location", {
      value: { href: "" },
      configurable: true,
      writable: true,
    })
    fetchMock.mockResolvedValue(jsonResponse({ code: 401, message: "expired" }, 401))

    await expect(getVersion()).rejects.toThrow("Unauthorized")
  })

  it("429 时读取 Retry-After 抛出可读错误且不跳转登录页", async () => {
    Object.defineProperty(window, "location", {
      value: { href: "/logs", pathname: "/logs", search: "" },
      configurable: true,
      writable: true,
    })
    fetchMock.mockResolvedValue(
      jsonResponse(
        { code: 429, message: "Too many failed authentication attempts, retry later" },
        429,
        { "Retry-After": "30" }
      )
    )

    await expect(getVersion()).rejects.toThrow("Retry after 30 second(s)")
    expect(window.location.href).toBe("/logs")
    expect(sessionStorage.getItem("loginReturn")).toBeNull()
  })

  it("429 缺少 Retry-After 时仍给出可读错误且不跳转", async () => {
    Object.defineProperty(window, "location", {
      value: { href: "/logs", pathname: "/logs", search: "" },
      configurable: true,
      writable: true,
    })
    fetchMock.mockResolvedValue(jsonResponse({ code: 429, message: "rate limited" }, 429))

    await expect(getVersion()).rejects.toThrow("Retry later")
    expect(window.location.href).toBe("/logs")
    expect(sessionStorage.getItem("loginReturn")).toBeNull()
  })

  it("隐私预览并发已满时不把空响应 429 误报为登录失败", async () => {
    fetchMock.mockResolvedValue(new Response(null, { status: 429 }))
    await expect(apiRequest("/privacy/preview", { method: "POST" })).rejects.toThrow("Too many requests. Retry later.")
  })

  it.each([
    ["zh-CN", "请求过于频繁，请在 30 秒后重试"],
    ["zh-TW", "請求過於頻繁，請在 30 秒後重試"],
    ["en-US", "Too many requests. Retry after 30 second(s)."],
  ])("429 用户提示支持三语：%s", async (language, expected) => {
    await i18n.changeLanguage(language)
    fetchMock.mockResolvedValue(
      jsonResponse({ code: 429 }, 429, { "Retry-After": "30" })
    )
    await expect(getVersion()).rejects.toThrow(expected)
  })
})

describe("getLogs · 查询串序列化", () => {
  it("from/to/ua 原样传入查询串", async () => {
    fetchMock.mockResolvedValue(
      jsonResponse({ code: 200, data: { data: [], total: 0, page: 1, page_size: 20, pages: 0 } })
    )

    await getLogs(1, 20, {
      from: "2026-01-01T00:00:00Z",
      to: "2026-01-02 03:04:05",
      ua: "ua-1,ua-2",
    })

    const url = new URL(fetchMock.mock.calls[0][0], "http://localhost")
    expect(url.pathname).toBe("/api/logs")
    expect(url.searchParams.get("from")).toBe("2026-01-01T00:00:00Z")
    expect(url.searchParams.get("to")).toBe("2026-01-02 03:04:05")
    expect(url.searchParams.get("ua")).toBe("ua-1,ua-2")
  })

  it("未传 from/to/ua 时不附加这些参数", async () => {
    fetchMock.mockResolvedValue(
      jsonResponse({ code: 200, data: { data: [], total: 0, page: 1, page_size: 20, pages: 0 } })
    )

    await getLogs(1, 20, { name: "alpha" })

    const url = new URL(fetchMock.mock.calls[0][0], "http://localhost")
    expect(url.searchParams.has("from")).toBe(false)
    expect(url.searchParams.has("to")).toBe(false)
    expect(url.searchParams.has("ua")).toBe(false)
    expect(url.searchParams.get("name")).toBe("alpha")
  })
})

describe("checkLatestRelease", () => {
  it("走 GitHub 公共 API，不带本站 token", async () => {
    localStorage.setItem("authToken", "secret")
    fetchMock.mockResolvedValue(
      jsonResponse({ tag_name: "v1.0.0", html_url: "https://example.com", name: "v1.0.0", published_at: "2026-01-01" })
    )

    await checkLatestRelease("atopos31", "llmio")

    const [url, init] = fetchMock.mock.calls[0]
    expect(url).toBe("https://api.github.com/repos/atopos31/llmio/releases/latest")
    const headers = (init?.headers ?? {}) as Record<string, string>
    expect(headers["Accept"]).toBe("application/vnd.github+json")
    // 绝不能把本站 token 发给第三方
    expect(headers["Authorization"]).toBeUndefined()
    expect(headers["X-LLMIO-Admin-Token"]).toBeUndefined()
  })

  it("失败时返回 null 而不是抛错", async () => {
    // 版本提示是附属功能，离线或限流时不应影响界面
    fetchMock.mockRejectedValue(new Error("network"))
    await expect(checkLatestRelease("a", "b")).resolves.toBeNull()
  })

  it("非 2xx 时返回 null", async () => {
    fetchMock.mockResolvedValue(new Response("", { status: 403 }))
    await expect(checkLatestRelease("a", "b")).resolves.toBeNull()
  })
})

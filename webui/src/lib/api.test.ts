import { afterEach, beforeEach, describe, expect, it, vi } from "vitest"

import i18n from "@/i18n"
import {
  adminAuthHeaders,
  adminFetch,
  apiRequest,
  checkLatestRelease,
  configAPI,
  getAuthKeys,
  getLogs,
  getModelOptions,
  getModelProviderStatuses,
  getModels,
  getModelsWithCounts,
  getRetryAfterSeconds,
  getStats,
  getVersion,
  runCompression,
  updateModelProvider,
} from "@/lib/api"


const fetchMock = vi.fn<(input: string, init: RequestInit) => Promise<Response>>()

function jsonResponse(body: unknown, status = 200, headers: Record<string, string> = {}) {
  return new Response(JSON.stringify(body), {
    status,
    headers: { "Content-Type": "application/json", ...headers },
  })
}

beforeEach(async () => {
  fetchMock.mockReset().mockResolvedValue(jsonResponse({ code: 200, data: "dev" }))
  vi.stubGlobal("fetch", fetchMock)
  localStorage.clear()
  await i18n.changeLanguage("en-US")
})

afterEach(() => {
  vi.unstubAllGlobals()
})

describe("apiRequest · 请求构造", () => {
  it.each([undefined, "secret-token"])("拼接 /api，默认 JSON、禁止重定向，令牌为 %s", async (token) => {
    if (token) localStorage.setItem("authToken", token)
    await expect(getVersion()).resolves.toBe("dev")

    const [url, init] = fetchMock.mock.calls[0]
    expect(url).toBe("/api/version")
    expect(init.redirect).toBe("error")
    expect(init.headers).toStrictEqual({
      "Content-Type": "application/json",
      ...(token ? { "X-LLMIO-Admin-Token": token } : {}),
    })
  })

  it("保留请求的 If-Match 和鉴权头", async () => {
    localStorage.setItem("authToken", "secret-token")
    await apiRequest("/config", {
      method: "PUT",
      headers: { "If-Match": '"7"' },
      body: "{}",
    })
    expect(fetchMock.mock.calls[0][1].headers).toStrictEqual({
      "If-Match": '"7"',
      "Content-Type": "application/json",
      "X-LLMIO-Admin-Token": "secret-token",
    })
  })

  it("Headers 保留版本条件，自定义内容类型不被默认值覆盖", async () => {
    const headers = new Headers({ "If-Match": '"8"', "Content-Type": "text/plain" })
    await apiRequest("/config", { headers })
    const sent = new Headers(fetchMock.mock.calls[0][1].headers)
    expect(sent.get("Content-Type")).toBe("text/plain")
    expect(sent.get("If-Match")).toBe('"8"')
  })
})

describe("adminAuthHeaders", () => {
  it("无令牌时返回空对象，显式令牌优先于存储值且不带 Bearer 前缀", () => {
    expect(adminAuthHeaders()).toEqual({})
    localStorage.setItem("authToken", "stored")
    expect(adminAuthHeaders()).toEqual({ "X-LLMIO-Admin-Token": "stored" })
    expect(adminAuthHeaders("abc")).toEqual({ "X-LLMIO-Admin-Token": "abc" })
    expect(adminAuthHeaders(null)).toEqual({})
  })
})

describe("adminFetch · 本地路径与头合并", () => {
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

  it.each(["Headers", "tuple"])("合并 %s，保留调用方条件和专用头，禁止跟随重定向", async (kind) => {
    const entries: [string, string][] = [["If-Match", '"7"'], ["X-Custom", "value"]]
    const headers = kind === "Headers" ? new Headers(entries) : entries
    await adminFetch("/api/config", { method: "PUT", headers, redirect: "follow" }, "token-1")
    const init = fetchMock.mock.calls[0][1]
    const sent = new Headers(init.headers)
    expect(sent.get("X-LLMIO-Admin-Token")).toBe("token-1")
    expect(sent.get("If-Match")).toBe('"7"')
    expect(sent.get("X-Custom")).toBe("value")
    expect(sent.get("Authorization")).toBeNull()
    expect(init.redirect).toBe("error")
  })
})

it.each([
  ["17", 17],
  [" 17 ", 17],
  [undefined, null],
  ["0", null],
  ["abc", null],
  ["17.5", null],
  ["17s", null],
  ["-1", null],
  ["1e2", null],
  ["999999999999999999999999", null],
] as const)("Retry-After 只接受正整数秒：%s", (value, expected) => {
  const headers = value === undefined ? undefined : { "Retry-After": value }
  expect(getRetryAfterSeconds(new Response(null, { status: 429, headers }))).toBe(expected)
})

describe("apiRequest · 响应处理", () => {
  // jsdom 不支持直接导航，替换整个 location，由 unstubAllGlobals 恢复。
  beforeEach(() => {
    vi.stubGlobal("location", { href: "/logs", pathname: "/logs", search: "?page=3" })
  })

  it.each([400, 401])("HTTP 200 遇到业务码 %i 只抛 message，不触发登录跳转", async (code) => {
    fetchMock.mockResolvedValue(jsonResponse({ code, message: "参数不合法" }))
    await expect(getVersion()).rejects.toThrow("参数不合法")
    expect(window.location.href).toBe("/logs")
    expect(sessionStorage.getItem("loginReturn")).toBeNull()
  })

  it("HTTP 非 2xx 且无 JSON 时抛出状态信息", async () => {
    fetchMock.mockResolvedValue(new Response("boom", { status: 500, statusText: "Server Error" }))
    await expect(getVersion()).rejects.toThrow("API request failed: 500 Server Error")
  })

  it("JSON 错误优先取嵌套原因，最多保留 300 字符和 HTTP 状态", async () => {
    const reason = "route disabled".padEnd(300, "!")
    fetchMock.mockResolvedValue(jsonResponse({ message: "other", error: { message: reason + "extra" } }, 403))
    await expect(getVersion()).rejects.toThrow(new Error(`API request failed: 403 ${reason}`))
  })

  // 鉴权中间件用 ErrorWithHttpStatus 返回真实 HTTP 401，业务码 401 不触发跳转。
  it.each([null, { code: 401, message: "expired" }])("HTTP 401 优先于信封，记录返回路径并跳转：%j", async (body) => {
    fetchMock.mockResolvedValue(body ? jsonResponse(body, 401) : new Response(null, { status: 401 }))
    await expect(getVersion()).rejects.toThrow("Unauthorized")
    expect(window.location.href).toBe("/login")
    expect(sessionStorage.getItem("loginReturn")).toBe("/logs?page=3")
  })

  it.each([
    ["zh-CN", "请求过于频繁，请在 30 秒后重试"],
    ["zh-TW", "請求過於頻繁，請在 30 秒後重試"],
    ["en-US", "Too many requests. Retry after 30 second(s)."],
  ])("429 按 Retry-After 提示且不跳转：%s", async (language, expected) => {
    await i18n.changeLanguage(language)
    const body = { code: 429, message: "Too many failed authentication attempts, retry later" }
    fetchMock.mockResolvedValue(jsonResponse(body, 429, { "Retry-After": "30" }))
    await expect(getVersion()).rejects.toThrow(expected)
    expect(window.location.href).toBe("/logs")
    expect(sessionStorage.getItem("loginReturn")).toBeNull()
  })

  it.each([
    ["版本检查", getVersion, jsonResponse({ code: 429, message: "rate limited" }, 429)],
    ["日志分析", () => apiRequest("/privacy/analyze/1", { method: "POST" }), new Response(null, { status: 429 })],
  ] as const)("%s 遇到无 Retry-After 或空响应的 429 不误报登录失败", async (_, request, response) => {
    fetchMock.mockResolvedValue(response)
    await expect(request()).rejects.toThrow("Too many requests. Retry later.")
    expect(window.location.href).toBe("/logs")
    expect(sessionStorage.getItem("loginReturn")).toBeNull()
  })
})

describe("端点契约", () => {
  it("getModelsWithCounts 只请求一次带计数的列表，保留零值和非零值", async () => {
    const data = [{ ID: 1, association_count: 0 }, { ID: 2, association_count: 3 }]
    localStorage.setItem("authToken", "stored")
    fetchMock.mockResolvedValue(jsonResponse({ code: 200, data }))
    await expect(getModelsWithCounts()).resolves.toEqual(data)
    expect(fetchMock).toHaveBeenCalledTimes(1)
    const [url, init] = fetchMock.mock.calls[0]
    expect(url).toBe("/api/models/select?with_counts=1")
    expect(init.method ?? "GET").toBe("GET")
    expect(init.body).toBeUndefined()
    expect(init.redirect).toBe("error")
    expect(new Headers(init.headers).get("X-LLMIO-Admin-Token")).toBe("stored")
  })

  it.each([
    [() => getModelProviderStatuses(7), "/model-providers/status?model_id=7"],
    [() => getModelOptions(), "/models/select"],
    [() => getModelOptions("a+b", "b"), "/models/select?type=a%2Bb&type=b"],
    [() => getModels({ page: 0, search: "" }), "/models"],
    [
      () => getAuthKeys({ page: 2, page_size: 5, allow_all: "false" }),
      "/auth-keys?page=2&page_size=5&allow_all=false",
    ],
    [() => getLogs(1, 20, { name: "alpha" }), "/logs?page=1&page_size=20&name=alpha"],
    [
      () => getLogs(1, 20, { from: "2026-01-01T00:00:00Z", to: "2026-01-02 03:04:05", ua: "ua-1,ua-2" }),
      "/logs?page=1&page_size=20&from=2026-01-01T00%3A00%3A00Z&to=2026-01-02+03%3A04%3A05&ua=ua-1%2Cua-2",
    ],
  ] as const)("查询参数：%s → %s", async (request, path) => {
    await request()
    expect(fetchMock.mock.calls[0][0]).toBe(`/api${path}`)
  })

  it("分析请求透传取消信号，忽略空筛选项", async () => {
    const { signal } = new AbortController()
    await getStats({ name: "", key_id: "0" }, signal)
    expect(fetchMock).toHaveBeenCalledWith("/api/metrics/stats?key_id=0", expect.objectContaining({ signal }))
  })

  it("分析请求把 ua_exact 逐值展开，每个字面值单独成参", async () => {
    await getStats({ ua_exact: ["Mozilla/5.0 (X11), Foo", "  padded  "] })
    expect(fetchMock.mock.calls[0][0]).toBe(
      "/api/metrics/stats?ua_exact=Mozilla%2F5.0+%28X11%29%2C+Foo&ua_exact=++padded++"
    )
  })

  it("日志请求透传取消信号，UA 含特殊字符时逐值展开 ua_exact", async () => {
    const { signal } = new AbortController()
    await getLogs(1, 20, { ua_exact: ["Mozilla/5.0 (X11), Foo", "  padded  "] }, signal)
    expect(fetchMock.mock.calls[0][0]).toBe(
      "/api/logs?page=1&page_size=20&ua_exact=Mozilla%2F5.0+%28X11%29%2C+Foo&ua_exact=++padded++"
    )
    expect(fetchMock.mock.calls[0][1].signal).toBe(signal)
  })

  it("日志请求无 ua_exact 时不附带参数，普通 UA 仍走 CSV", async () => {
    await getLogs(1, 20, { ua: "ua-1,ua-2" })
    expect(fetchMock.mock.calls[0][0]).toBe("/api/logs?page=1&page_size=20&ua=ua-1%2Cua-2")
  })

  const association = {
    model_id: 1, provider_name: "up", provider_id: 2, weight: 1,
    tool_call: true, structured_output: true, image: false, with_header: false, backup: false,
    customer_headers: {}, extra_body: {}, input_price: 1, cache_read_price: 0, output_price: 2, currency: "USD",
  }
  it.each([
    [
      () => updateModelProvider(7, { ...association, peak: null, tier_policy: "", fast_fallback: false }),
      "/model-providers/7",
      "PUT",
      { ...association, peak: null, tier_policy: "", fast_fallback: false },
    ],
    [
      () => configAPI.updateConfig("policy", { enabled: false }),
      "/config/policy",
      "PUT",
      { value: '{"enabled":false}' },
    ],
    [
      () => runCompression(),
      "/logs/compression/run",
      "POST",
      { full: false, acknowledge_no_backup: false },
    ],
  ] as const)("保留写入载荷：%s → %s", async (request, path, method, body) => {
    await request()
    const [url, init] = fetchMock.mock.calls[0]
    expect(url).toBe(`/api${path}`)
    expect(init.method).toBe(method)
    expect(JSON.parse(String(init.body))).toEqual(body)
  })
})

describe("checkLatestRelease", () => {
  it("走 GitHub 公共 API，绝不能把本站令牌发给第三方", async () => {
    localStorage.setItem("authToken", "secret")
    const release = {
      tag_name: "v1.0.0",
      html_url: "https://example.com",
      name: "v1.0.0",
      published_at: "2026-01-01",
      body: "",
    }
    fetchMock.mockResolvedValue(jsonResponse(release))
    await expect(checkLatestRelease("atopos31", "llmio")).resolves.toEqual(release)
    const [url, init] = fetchMock.mock.calls[0]
    expect(url).toBe("https://api.github.com/repos/atopos31/llmio/releases/latest")
    expect(init.headers).toStrictEqual({ Accept: "application/vnd.github+json" })
  })

  // 版本提示是附属功能，离线或限流时不应影响界面。
  it("网络失败时返回 null 而不是抛错", async () => {
    fetchMock.mockRejectedValue(new Error("network"))
    await expect(checkLatestRelease("a", "b")).resolves.toBeNull()
  })

  it("非 2xx 时返回 null", async () => {
    fetchMock.mockResolvedValue(new Response("", { status: 403 }))
    await expect(checkLatestRelease("a", "b")).resolves.toBeNull()
  })
})

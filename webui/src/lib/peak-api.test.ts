import { afterEach, beforeEach, describe, expect, it, vi } from "vitest"

import i18n from "@/i18n"
import { getPeakCalendar, previewPeakTerms, syncPeakHolidays, updatePeakCalendar } from "@/lib/api"
import { holidaySync, saveFailure, syncFailure } from "@/lib/peak-test-fixtures"

const synced = holidaySync("2026-10-10")
const { calendar } = synced
const terms = {
  enabled: true,
  periods: [{ name: "夜间", start: "22:00", end: "06:00", multiplier: 0.25 }],
}
const fetchMock = vi.fn()

function respond(body: unknown, status = 200, statusText = "OK", headers?: HeadersInit) {
  const text = typeof body === "string" ? body : JSON.stringify(body)
  fetchMock.mockResolvedValueOnce(new Response(text, { status, statusText, headers }))
}

function success(data: unknown) {
  respond({ code: 200, message: "ok", data })
}

beforeEach(async () => {
  vi.stubGlobal("fetch", fetchMock.mockReset())
  localStorage.setItem("authToken", "t-1")
  await i18n.changeLanguage("en-US")
})

afterEach(() => {
  vi.unstubAllGlobals()
  localStorage.clear()
  sessionStorage.removeItem("loginReturn")
})

describe("syncPeakHolidays", () => {
  it("按年份请求并返回已落盘的日历", async () => {
    success(synced)
    await expect(syncPeakHolidays(2026)).resolves.toEqual(synced)
    const [url, init] = fetchMock.mock.calls[0]
    expect(url).toBe("/api/peak-calendar/holidays/sync?year=2026")
    expect(init.method).toBe("POST")
    expect(init.redirect).toBe("error")
    expect(init.headers["X-LLMIO-Admin-Token"]).toBe("t-1")
    expect(init.headers.Authorization).toBeUndefined()
  })

  it.each([
    [502, "Bad Gateway", { code: 502, message: syncFailure }, syncFailure],
    [502, "Bad Gateway", "<html>", "API request failed: 502 Bad Gateway"],
    [200, "OK", { code: 200, message: "ok" }, "API request failed: 200 OK"],
  ] as const)("HTTP %i %s，响应 %j 保留原因或回退到状态码", async (status, text, body, error) => {
    respond(body, status, text)
    await expect(syncPeakHolidays(2026)).rejects.toThrow(error)
  })

  it("401 跳登录页并记录返回路径", async () => {
    vi.stubGlobal("location", { href: "", pathname: "/config", search: "" })
    respond({ code: 401, message: "unauthorized" }, 401)
    await expect(syncPeakHolidays(2026)).rejects.toThrow("Unauthorized")
    expect(window.location.href).toBe("/login")
    expect(sessionStorage.getItem("loginReturn")).toBe("/config")
  })

  it.each([
    ["Too many failed authentication attempts, retry later", "17", "Retry after 17 second(s)"],
    ["rate limited", "", "Retry later"],
  ])("429 不跳转：%s", async (message, retry, error) => {
    vi.stubGlobal("location", { href: "/config", pathname: "/config", search: "" })
    respond({ code: 429, message }, 429, "Too Many Requests", retry ? { "Retry-After": retry } : {})
    await expect(syncPeakHolidays(2026)).rejects.toThrow(error)
    expect(window.location.href).toBe("/config")
    expect(sessionStorage.getItem("loginReturn")).toBeNull()
  })
})

describe("日历与预览", () => {
  it("读日历走 GET，且不带 body", async () => {
    success(calendar)
    await expect(getPeakCalendar()).resolves.toEqual(calendar)
    const [url, init] = fetchMock.mock.calls[0]
    expect(url).toBe("/api/peak-calendar")
    expect(init.method ?? "GET").toBe("GET")
    expect(init.body).toBeUndefined()
  })

  it("整份保存，HTTP 200 + code 400 原样抛出定位信息", async () => {
    respond({ code: 400, message: saveFailure })
    await expect(updatePeakCalendar(calendar)).rejects.toThrow(saveFailure)
    const [url, init] = fetchMock.mock.calls[0]
    expect(url).toBe("/api/peak-calendar")
    expect(init.method).toBe("PUT")
    expect(JSON.parse(init.body)).toEqual(calendar)
  })

  it.each([[3, "Asia/Shanghai"], [1, "UTC"]] as const)("预览 %i 天只提交未保存的条款", async (days, timezone) => {
    const preview = { timezone, points: [] }
    success(preview)
    await expect(previewPeakTerms(terms, days)).resolves.toEqual(preview)
    const [url, init] = fetchMock.mock.calls[0]
    expect(url).toBe(`/api/peak-calendar/preview?days=${days}`)
    expect(init.method).toBe("POST")
    const body = JSON.parse(init.body)
    expect(body).toEqual(terms)
    expect(Object.keys(body)).toEqual(["enabled", "periods"])
  })
})

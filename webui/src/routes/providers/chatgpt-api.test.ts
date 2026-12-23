import { beforeEach, describe, expect, it, vi } from "vitest"

vi.mock("@/lib/api", () => ({
  apiRequest: vi.fn(),
}))

import { apiRequest } from "@/lib/api"
import {
  getChatgptUsage,
  getChatgptQuota,
  setChatgptDiagnostics,
  type ChatgptUsage,
} from "@/routes/providers/chatgpt-api"

const mocked = {
  apiRequest: vi.mocked(apiRequest),
}

beforeEach(() => {
  vi.clearAllMocks()
})

describe("ChatGPT 用量 API", () => {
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

  it("仅加载订阅快照", async () => {
    const payload = { authorized_at: null, quota: { windows: [] } }
    mocked.apiRequest.mockResolvedValue(payload)
    await expect(getChatgptQuota()).resolves.toEqual(payload)
    expect(mocked.apiRequest).toHaveBeenCalledWith("/chatgpt/quota", expect.anything())
  })

  it("提交 5 分钟诊断开关", async () => {
    mocked.apiRequest.mockResolvedValue(null)

    await setChatgptDiagnostics({
      authorized_at: "2026-12-22T09:00:00Z",
      enabled: true,
    })

    expect(mocked.apiRequest).toHaveBeenCalledWith("/chatgpt/diagnostics", {
      method: "POST",
      body: JSON.stringify({
        authorized_at: "2026-12-22T09:00:00Z",
        enabled: true,
      }),
    })
  })
})

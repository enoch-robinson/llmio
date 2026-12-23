import { beforeEach, describe, expect, it, vi } from "vitest"

vi.mock("@/lib/api", () => ({
  apiRequest: vi.fn(),
}))

import { apiRequest } from "@/lib/api"
import {
  getChatgptUsage,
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

})

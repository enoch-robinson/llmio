import { act, renderHook } from "@testing-library/react"
import { afterEach, expect, it, vi } from "vitest"
import { getChatgptQuota, type ChatgptQuota } from "@/routes/providers/chatgpt-api"
import { useChatgptQuota } from "./use-chatgpt-quota"

vi.mock("@/routes/providers/chatgpt-api", () => ({ getChatgptQuota: vi.fn() }))

const read = vi.mocked(getChatgptQuota)
const at = (ms: number) => new Date(Date.now() + ms).toISOString()

afterEach(() => {
  vi.useRealTimers()
  read.mockReset()
})

it("仅在诊断有效时刷新本地快照，各窗口独立到期", async () => {
  vi.useFakeTimers()
  const { result } = renderHook(useChatgptQuota)
  read.mockResolvedValue({
    authorized_at: at(-1000),
    quota: {
      windows: [
        { minutes: 300, used_percent: 45, observed_at: at(0), reset_at: at(1000), source: "header" },
        { minutes: 10080, used_percent: 20, observed_at: at(0), source: "sse" },
      ],
      diagnostics: { expires_at: at(21000), responses: 2, events: 3, header_hits: 1, sse_hits: 1 },
    },
  })
  await act(result.current.reload)
  act(() => { vi.advanceTimersByTime(1000) })
  expect(result.current.snapshot?.quota.windows.map(w => w.minutes)).toEqual([10080])
  expect(result.current.snapshot?.quota.diagnostics?.responses).toBe(2)
  await act(async () => { await vi.advanceTimersByTimeAsync(10000) })
  expect(read).toHaveBeenCalledTimes(2)
  await act(async () => { await vi.advanceTimersByTimeAsync(10000) })
  expect(result.current.snapshot?.quota.diagnostics).toBeUndefined()
  const stopped = read.mock.calls.length
  act(() => { vi.advanceTimersByTime(879000) })
  expect(result.current.snapshot?.quota.windows).toEqual([])
  expect(read).toHaveBeenCalledTimes(stopped)
})

it("忽略旧请求的成功与失败，最新请求失败时清空快照", async () => {
  const { result } = renderHook(useChatgptQuota)
  const current: ChatgptQuota = { authorized_at: at(0), quota: { windows: [] } }
  read.mockResolvedValueOnce({ ...current, authorized_at: null })
    .mockRejectedValueOnce(new Error("stale")).mockResolvedValueOnce(current)
  await act(async () => {
    await Promise.all([result.current.reload(), result.current.reload(), result.current.reload()])
  })
  expect(result.current.snapshot).toEqual(current)
  expect(result.current.failed).toBe(false)
  read.mockRejectedValueOnce(new Error("offline"))
  await act(result.current.reload)
  expect(result.current.failed).toBe(true)
  expect(result.current.snapshot).toBeNull()
})

it("旧定时器与新授权同批更新时不能覆盖新快照", async () => {
  vi.useFakeTimers()
  const { result } = renderHook(useChatgptQuota)
  const current = { authorized_at: at(0), quota: { windows: [] } }
  read.mockResolvedValueOnce({
    authorized_at: at(-1000),
    quota: { windows: [{ minutes: 300, used_percent: 10, observed_at: at(0), source: "header" }] },
  }).mockResolvedValueOnce(current).mockResolvedValueOnce({ ...current, authorized_at: null })
  await act(result.current.reload)
  await act(async () => {
    await result.current.reload()
    vi.advanceTimersByTime(900000)
  })
  expect(result.current.snapshot).toEqual(current)
  await act(result.current.reload)
  expect(result.current.snapshot).toBeNull()
})

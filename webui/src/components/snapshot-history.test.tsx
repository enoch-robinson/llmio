import { fireEvent, render, screen, waitFor } from "@testing-library/react"
import { userEvent } from "@testing-library/user-event"
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest"

import { SnapshotHistory } from "@/components/snapshot-history"
import type { AgentSnapshotData, AgentSnapshotKeyData } from "@/lib/agent-snapshot"
import { SNAPSHOT_HISTORY_MAX_BYTES, serializeSnapshotHistory } from "@/lib/snapshot-history"

const RANGE = { from: 1_759_996_400_000, to: 1_760_000_000_000 }
const SHIFTED_SAME_LENGTH = { from: RANGE.from - 3_600_000, to: RANGE.to - 3_600_000 }
const latency = (value = 1000) => ({ p50: value, p90: value, p95: value, p99: value, avg: value, max: value })

function baseKey(over: Partial<AgentSnapshotKeyData> = {}): AgentSnapshotKeyData {
  return {
    total: 110, finished: 100, success: 90, failed: 10, running: 10,
    successRate: 90, promptTokens: 1000, completionTokens: 500, totalTokens: 1500,
    cachedTokens: 250, cacheHitRate: 25, totalRetries: 2, avgRetries: 0.02,
    errorCategoryCount: 1, mixedCurrency: false, currency: "USD", cost: 0.12,
    firstChunkMs: latency(1000), tps: latency(40), proxyMs: latency(1500),
    ...over,
  }
}

function makeData(over: Partial<AgentSnapshotData> = {}): AgentSnapshotData {
  return {
    generatedAt: RANGE.to,
    range: RANGE,
    view: "trend",
    statsTruncated: false,
    outputTruncated: false,
    truncated: false,
    filter: { provider: 1, model: 2, key: 0, name: 0, ua: 0, status: 1, total: 4 },
    keyData: baseKey(),
    providerCount: 1,
    providerGroupsOmitted: 0,
    providerGroups: [{
      id: "SECRET_PROVIDER_ID", aliasIndex: 1, rank: 1, total: 10, finished: 10, success: 9,
      failed: 1, successRate: 90, totalTokens: 1500, cacheHitRate: 25, retries: 2,
      avgTps: 40, p95FirstChunkMs: 1000, cost: 0.12,
    }],
    issues: [],
    previous: {
      status: "not_requested", truncated: false, range: null, keyData: null,
      providerCount: 0, providerGroupsOmitted: 0, providerGroups: [], comparison: null,
    },
    definitions: ["successRate"],
    ...over,
  }
}

const createObjectURL = vi.fn((blob: Blob) => {
  void blob
  return "blob:snapshot"
})
const revokeObjectURL = vi.fn()

function readBlob(blob: Blob): Promise<string> {
  return new Promise((resolve, reject) => {
    const reader = new FileReader()
    reader.onload = () => resolve(String(reader.result))
    reader.onerror = () => reject(new Error("read"))
    reader.readAsText(blob)
  })
}

beforeEach(async () => {
  createObjectURL.mockClear()
  revokeObjectURL.mockClear()
  Object.defineProperty(URL, "createObjectURL", { configurable: true, value: createObjectURL })
  Object.defineProperty(URL, "revokeObjectURL", { configurable: true, value: revokeObjectURL })
  await (await import("@/i18n")).default.changeLanguage("zh-CN")
  try {
    localStorage.clear()
    sessionStorage.clear()
  } catch {
    // ignore storage unavailability
  }
})

afterEach(() => {
  vi.restoreAllMocks()
  try {
    localStorage.clear()
    sessionStorage.clear()
  } catch {
    // ignore storage unavailability
  }
})

function upload(input: HTMLElement, content: string, name = "history.json") {
  return userEvent.setup().upload(input, new File([content], name, { type: "application/json" }))
}

describe("SnapshotHistory", () => {
  it("downloads a versioned safe JSON without fetching or persisting anything", async () => {
    const user = userEvent.setup()
    const click = vi.spyOn(HTMLAnchorElement.prototype, "click").mockImplementation(() => {})
    const fetchSpy = vi.spyOn(globalThis, "fetch")
    render(<SnapshotHistory data={makeData()} />)

    await user.click(screen.getByRole("button", { name: "下载安全 JSON" }))

    expect(click).toHaveBeenCalledTimes(1)
    expect(createObjectURL).toHaveBeenCalledTimes(1)
    expect(revokeObjectURL).toHaveBeenCalledWith("blob:snapshot")
    const blob = createObjectURL.mock.calls[0][0] as Blob
    expect(blob.type).toBe("application/json")
    const parsed = JSON.parse(await readBlob(blob))
    expect(parsed.version).toBe(1)
    expect(parsed.snapshot.filter.total).toBe(4)
    expect(Object.keys(parsed.snapshot)).not.toContain("providerGroups")
    expect(await readBlob(blob)).not.toContain("SECRET_PROVIDER_ID")
    expect(fetchSpy).not.toHaveBeenCalled()
    expect(localStorage.length).toBe(0)
    expect(sessionStorage.length).toBe(0)
  })

  it("loads a local history file read-only, compares aggregates and can be removed", async () => {
    const user = userEvent.setup()
    const fetchSpy = vi.spyOn(globalThis, "fetch")
    const historyJson = serializeSnapshotHistory(makeData({
      range: SHIFTED_SAME_LENGTH,
      filter: { provider: 0, model: 1, key: 0, name: 0, ua: 0, status: 0, total: 1 },
      keyData: baseKey({
        total: 100, finished: 100, success: 80, failed: 20, successRate: 80,
        totalTokens: 1000, firstChunkMs: latency(1200), cost: 0.1,
      }),
    }))
    render(<SnapshotHistory data={makeData()} />)

    const input = screen.getByLabelText("选择历史快照文件")
    await upload(input, historyJson, "SECRET_FILE_NAME.json")

    expect(await screen.findByText(/仅对比已保存的聚合值/)).toBeInTheDocument()
    expect(screen.getByText(/筛选计数：本期 4 \/ 历史 1/)).toBeInTheDocument()
    expect(screen.getByText("+10")).toBeInTheDocument()
    expect(screen.getByText("+500")).toBeInTheDocument()
    const text = document.body.textContent ?? ""
    expect(text).not.toContain("SECRET_FILE_NAME")
    expect(text).not.toContain("SECRET_PROVIDER_ID")
    expect(fetchSpy).not.toHaveBeenCalled()
    expect(localStorage.length).toBe(0)
    expect(sessionStorage.length).toBe(0)

    await user.click(screen.getByRole("button", { name: "移除" }))
    expect(screen.queryByText(/仅对比已保存的聚合值/)).not.toBeInTheDocument()
  })

  it("rejects invalid, oversized, unsupported and malicious files without rendering free text", async () => {
    const user = userEvent.setup()
    render(<SnapshotHistory data={makeData()} />)
    const input = screen.getByLabelText("选择历史快照文件")

    const expectError = async (content: string, name: string, message: string) => {
      await upload(input, content, name)
      await waitFor(() => expect(screen.getByRole("alert")).toHaveTextContent(message))
    }

    await expectError("{not json", "bad.json", "不是有效的 JSON")
    await expectError("x".repeat(SNAPSHOT_HISTORY_MAX_BYTES + 1), "big.json", "文件过大")

    const valid = JSON.parse(serializeSnapshotHistory(makeData()))
    const malicious = JSON.stringify({
      ...valid,
      snapshot: {
        ...valid.snapshot,
        keyData: { ...valid.snapshot.keyData, name: "<img src=x onerror=alert(1)>" },
        note: "SECRET_FREE_TEXT",
      },
    })
    await expectError(malicious, "SECRET_FILE.json", "文件内容不符合历史快照格式")
    const text = document.body.textContent ?? ""
    expect(text).not.toContain("SECRET_FREE_TEXT")
    expect(text).not.toContain("SECRET_FILE")
    expect(text).not.toContain("onerror")
    expect(document.querySelector("img")).toBeNull()
    expect(document.querySelector("script")).toBeNull()

    await expectError(JSON.stringify({ ...valid, version: 2 }), "old.json", "不支持的历史快照版本")
    await user.click(screen.getByRole("button", { name: "移除" }))
    expect(screen.queryByRole("alert")).not.toBeInTheDocument()
  })

  it("compares complete aggregates despite previous truncation or omitted provider groups", async () => {
    const current = makeData({
      previous: {
        ...makeData().previous,
        status: "ready", truncated: true, range: SHIFTED_SAME_LENGTH,
      },
      outputTruncated: true,
      truncated: true,
    })
    const historyJson = serializeSnapshotHistory(makeData({
      range: SHIFTED_SAME_LENGTH,
      outputTruncated: true,
      truncated: true,
      keyData: baseKey({
        total: 100, finished: 100, success: 80, failed: 20, successRate: 80,
        totalTokens: 1000, firstChunkMs: latency(1200), cost: 0.1,
      }),
    }))
    render(<SnapshotHistory data={current} />)
    await upload(screen.getByLabelText("选择历史快照文件"), historyJson)

    expect(await screen.findByText("+10")).toBeInTheDocument()
    expect(screen.getByText("+500")).toBeInTheDocument()
    expect(screen.queryByText("扫描截断，不计算总量差。")).not.toBeInTheDocument()
  })

  it("clears the previous comparison and error immediately when selecting a replacement file", async () => {
    const user = userEvent.setup()
    render(<SnapshotHistory data={makeData()} />)
    const input = screen.getByLabelText("选择历史快照文件")
    const historyJson = serializeSnapshotHistory(makeData({
      range: SHIFTED_SAME_LENGTH,
      keyData: baseKey({
        total: 100, finished: 100, success: 80, failed: 20, successRate: 80,
        totalTokens: 1000, firstChunkMs: latency(1200), cost: 0.1,
      }),
    }))
    await upload(input, historyJson)
    expect(await screen.findByText("+10")).toBeInTheDocument()

    fireEvent.change(input, {
      target: { files: [new File(["x".repeat(SNAPSHOT_HISTORY_MAX_BYTES + 1)], "big.json")] },
    })
    expect(screen.queryByText(/仅对比已保存的聚合值/)).not.toBeInTheDocument()
    expect(await screen.findByRole("alert")).toHaveTextContent("文件过大")

    fireEvent.change(input, {
      target: { files: [new File([historyJson], "replacement.json", { type: "application/json" })] },
    })
    expect(screen.queryByRole("alert")).not.toBeInTheDocument()
    expect(screen.queryByText(/仅对比已保存的聚合值/)).not.toBeInTheDocument()
    expect(await screen.findByText("+10")).toBeInTheDocument()
    await user.click(screen.getByRole("button", { name: "移除" }))
  })

  it("never mixes currencies and suppresses deltas for truncation or different window lengths", async () => {
    const user = userEvent.setup()
    render(<SnapshotHistory data={makeData()} />)
    const input = screen.getByLabelText("选择历史快照文件")

    const truncated = serializeSnapshotHistory(makeData({
      range: SHIFTED_SAME_LENGTH,
      statsTruncated: true,
      truncated: true,
      keyData: baseKey({ total: 100 }),
    }))
    await upload(input, truncated, "truncated.json")
    expect(await screen.findByText("扫描截断，不计算总量差。")).toBeInTheDocument()
    expect(screen.getAllByText("不计算")).toHaveLength(6)
    await user.click(screen.getByRole("button", { name: "移除" }))

    const longer = serializeSnapshotHistory(makeData({
      range: { from: RANGE.from - 1, to: RANGE.to },
      keyData: baseKey({ total: 100 }),
    }))
    await upload(input, longer, "longer.json")
    expect(await screen.findByText("窗口长度不同或未知，不计算总量差。")).toBeInTheDocument()
    expect(screen.getAllByText("不计算")).toHaveLength(6)
    await user.click(screen.getByRole("button", { name: "移除" }))

    const euro = serializeSnapshotHistory(makeData({
      range: SHIFTED_SAME_LENGTH,
      keyData: baseKey({ currency: "EUR", cost: 0.2 }),
    }))
    await upload(input, euro, "euro.json")
    expect(await screen.findByText("币种不同，不比较成本")).toBeInTheDocument()
    const text = document.body.textContent ?? ""
    expect(text).toContain("$0.1200 (USD)")
    expect(text).toContain("0.2000 EUR (EUR)")
    expect(text).not.toContain("+0.0800")
  })
})

// @vitest-environment node

import { describe, expect, it } from "vitest"

import type { AgentSnapshotData, AgentSnapshotKeyData } from "@/lib/agent-snapshot"
import {
  SNAPSHOT_HISTORY_MAX_BYTES,
  SNAPSHOT_HISTORY_VERSION,
  buildSnapshotHistory,
  compareSnapshotHistory,
  parseSnapshotHistory,
  serializeSnapshotHistory,
} from "@/lib/snapshot-history"

const RANGE = { from: 1_759_996_400_000, to: 1_760_000_000_000 }
const SHIFTED_SAME_LENGTH = { from: RANGE.from - 3_600_000, to: RANGE.to - 3_600_000 }
const latency = (value = 1000) => ({ p50: value, p90: value, p95: value, p99: value, avg: value, max: value })

function makeData(over: Partial<AgentSnapshotData> = {}): AgentSnapshotData {
  return {
    generatedAt: RANGE.to,
    range: RANGE,
    view: "trend",
    statsTruncated: false,
    outputTruncated: false,
    truncated: false,
    filter: { provider: 1, model: 2, key: 0, name: 0, ua: 0, status: 1, total: 4 },
    keyData: {
      total: 110, finished: 100, success: 90, failed: 10, running: 10,
      successRate: 90, promptTokens: 1000, completionTokens: 500, totalTokens: 1500,
      cachedTokens: 250, cacheHitRate: 25, totalRetries: 2, avgRetries: 0.02,
      errorCategoryCount: 1, mixedCurrency: false, currency: "USD", cost: 0.12,
      firstChunkMs: latency(1000), tps: latency(40), proxyMs: latency(1500),
    },
    providerCount: 2,
    providerGroupsOmitted: 0,
    providerGroups: [{
      id: "provider_SECRET_ID", aliasIndex: 1, rank: 1, total: 10, finished: 10, success: 9,
      failed: 1, successRate: 90, totalTokens: 1500, cacheHitRate: 25, retries: 2,
      avgTps: 40, p95FirstChunkMs: 1000, cost: 0.12,
    }],
    issues: ["failures"],
    previous: {
      status: "ready", truncated: false, range: SHIFTED_SAME_LENGTH, keyData: null,
      providerCount: 0, providerGroupsOmitted: 0, providerGroups: [], comparison: null,
    },
    definitions: ["successRate"],
    ...over,
  }
}

function historyFrom(over: Partial<AgentSnapshotData> = {}, keyOver: Partial<AgentSnapshotKeyData> = {}) {
  const data = makeData(over)
  return buildSnapshotHistory({ ...data, keyData: { ...data.keyData, ...keyOver } }).snapshot
}

describe("snapshot history serialization", () => {
  it("exports a versioned whitelist without groups, identifiers, previous data or free text", () => {
    const data = makeData({
      filter: { provider: 1, model: 2, key: 0, name: 0, ua: 0, status: 1, total: 4 },
      keyData: { ...makeData().keyData, currency: "SECRET_CURRENCY", cost: 9 },
    })
    ;(data as AgentSnapshotData & { rawError?: string; filterValues?: string[] }).rawError =
      "SECRET_RAW_ERROR"
    ;(data as AgentSnapshotData & { rawError?: string; filterValues?: string[] }).filterValues = [
      "SECRET_FILTER_VALUE",
    ]
    const text = serializeSnapshotHistory(data)
    const parsed = JSON.parse(text)
    expect(parsed.format).toBe("llmio.agent-snapshot-history")
    expect(parsed.version).toBe(SNAPSHOT_HISTORY_VERSION)
    expect(Object.keys(parsed.snapshot).sort()).toEqual([
      "filter", "generatedAt", "keyData", "outputTruncated", "range",
      "statsTruncated", "truncated", "view",
    ])
    expect(parsed.snapshot.keyData).not.toHaveProperty("providerGroups")
    expect(parsed.snapshot.keyData.currency).toBeNull()
    expect(parsed.snapshot.keyData.cost).toBeNull()
    expect(text).not.toContain("providerGroups")
    expect(text).not.toContain("previous")
    expect(text).not.toContain("provider_SECRET_ID")
    expect(text).not.toContain("SECRET_")
    expect(text).not.toContain("rawError")
    expect(text).not.toContain("filterValues")
  })

  it("round-trips a valid file through strict parsing", () => {
    const data = makeData()
    const result = parseSnapshotHistory(serializeSnapshotHistory(data))
    expect(result).toEqual({ ok: true, snapshot: buildSnapshotHistory(data).snapshot })
    if (result.ok) expect(result.snapshot.keyData.total).toBe(110)
  })

  it("rejects oversized and malformed payloads with fixed error codes", () => {
    expect(parseSnapshotHistory("x".repeat(SNAPSHOT_HISTORY_MAX_BYTES + 1))).toEqual({
      ok: false, error: "tooLarge",
    })
    expect(parseSnapshotHistory("{not json")).toEqual({ ok: false, error: "invalidJson" })
    const base = buildSnapshotHistory(makeData())
    expect(parseSnapshotHistory(JSON.stringify({ ...base, version: 99 }))).toEqual({
      ok: false, error: "unsupportedVersion",
    })
    expect(parseSnapshotHistory(JSON.stringify({ ...base, version: 0 }))).toEqual({
      ok: false, error: "invalidSchema",
    })
    expect(parseSnapshotHistory(JSON.stringify({ ...base, format: "other" }))).toEqual({
      ok: false, error: "invalidSchema",
    })
    expect(parseSnapshotHistory(JSON.stringify({ ...base, extra: "SECRET" }))).toEqual({
      ok: false, error: "invalidSchema",
    })
  })

  it("rejects extra fields, invalid values and inconsistent currency state", () => {
    const base = buildSnapshotHistory(makeData())
    const bad = (mutate: (file: Record<string, unknown>) => void) => {
      const copy = JSON.parse(JSON.stringify(base)) as Record<string, unknown>
      mutate(copy)
      return parseSnapshotHistory(JSON.stringify(copy))
    }
    const snapshotOf = (file: Record<string, unknown>) => file.snapshot as Record<string, unknown>
    const keyOf = (file: Record<string, unknown>) =>
      snapshotOf(file).keyData as Record<string, unknown>

    expect(bad((file) => {
      keyOf(file).name = "SECRET_FREE_TEXT"
    })).toEqual({ ok: false, error: "invalidSchema" })
    expect(bad((file) => {
      keyOf(file).currency = "SECRET_CURRENCY"
    })).toEqual({ ok: false, error: "invalidSchema" })
    expect(bad((file) => {
      keyOf(file).currency = "EUR"
      keyOf(file).cost = 1
      keyOf(file).mixedCurrency = true
    })).toEqual({ ok: false, error: "invalidSchema" })
    expect(bad((file) => {
      keyOf(file).currency = null
      keyOf(file).cost = 1
    })).toEqual({ ok: false, error: "invalidSchema" })
    expect(bad((file) => {
      keyOf(file).currency = "USD"
      keyOf(file).cost = -1
    })).toEqual({ ok: false, error: "invalidSchema" })
    expect(bad((file) => {
      keyOf(file).successRate = 101
    })).toEqual({ ok: false, error: "invalidSchema" })
    expect(bad((file) => {
      keyOf(file).total = 1.5
    })).toEqual({ ok: false, error: "invalidSchema" })
    expect(bad((file) => {
      keyOf(file).firstChunkMs = { p50: 1, p90: 2, p95: 3, p99: 4, avg: 5 }
    })).toEqual({ ok: false, error: "invalidSchema" })
    expect(bad((file) => {
      const key = keyOf(file)
      key.total = 5
      key.success = 90
      key.failed = 10
      key.finished = 100
    })).toEqual({ ok: false, error: "invalidSchema" })
    expect(bad((file) => {
      keyOf(file).finished = 99
    })).toEqual({ ok: false, error: "invalidSchema" })
    expect(bad((file) => {
      keyOf(file).running = 111
    })).toEqual({ ok: false, error: "invalidSchema" })
    expect(bad((file) => {
      snapshotOf(file).statsTruncated = true
      snapshotOf(file).outputTruncated = false
      snapshotOf(file).truncated = false
    })).toEqual({ ok: false, error: "invalidSchema" })
    expect(bad((file) => {
      snapshotOf(file).truncated = true
    })).toEqual({ ok: false, error: "invalidSchema" })
    expect(bad((file) => {
      snapshotOf(file).outputTruncated = true
      snapshotOf(file).truncated = false
    })).toEqual({ ok: false, error: "invalidSchema" })
    expect(bad((file) => {
      snapshotOf(file).view = "SECRET_VIEW"
    })).toEqual({ ok: false, error: "invalidSchema" })
    expect(bad((file) => {
      snapshotOf(file).range = { from: RANGE.to, to: RANGE.from }
    })).toEqual({ ok: false, error: "invalidSchema" })
    expect(bad((file) => {
      snapshotOf(file).statsTruncated = "yes"
    })).toEqual({ ok: false, error: "invalidSchema" })
    expect(bad((file) => {
      const filter = snapshotOf(file).filter as Record<string, unknown>
      filter.total = 2
    })).toEqual({ ok: false, error: "invalidSchema" })
    expect(bad((file) => {
      snapshotOf(file).generatedAt = -1
    })).toEqual({ ok: false, error: "invalidSchema" })
    expect(bad((file) => {
      snapshotOf(file).extra = null
    })).toEqual({ ok: false, error: "invalidSchema" })
  })
})

describe("snapshot history comparison", () => {

  it("does not block complete current KPI comparison for previous-period truncation or top5 omission", () => {
    const current = makeData({
      previous: {
        ...makeData().previous,
        status: "ready", truncated: true, range: SHIFTED_SAME_LENGTH,
      },
      outputTruncated: true,
      truncated: true,
    })
    const built = buildSnapshotHistory(current).snapshot
    expect(built.statsTruncated).toBe(false)
    expect(built.outputTruncated).toBe(false)
    expect(built.truncated).toBe(false)

    const history = historyFrom(
      { range: SHIFTED_SAME_LENGTH },
      {
        total: 100, finished: 100, success: 80, failed: 20, successRate: 80,
        totalTokens: 1000, firstChunkMs: latency(1200), cost: 0.10,
      },
    )
    const result = compareSnapshotHistory(current, history)
    expect(result.truncated).toBe(false)
    expect(result.totalsComparable).toBe(true)
    expect(result.deltas.total).toBe(10)
    expect(result.deltas.cost).toBe(0.02)

    const file = buildSnapshotHistory(makeData({ range: SHIFTED_SAME_LENGTH }))
    const raw = JSON.parse(JSON.stringify(file)) as {
      snapshot: { outputTruncated: boolean; truncated: boolean; keyData: Record<string, number> }
    }
    Object.assign(raw.snapshot.keyData, {
      total: 100, finished: 100, success: 80, failed: 20, successRate: 80,
      totalTokens: 1000, cost: 0.10,
    })
    raw.snapshot.outputTruncated = true
    raw.snapshot.truncated = true
    const parsed = parseSnapshotHistory(JSON.stringify(raw))
    expect(parsed.ok).toBe(true)
    if (!parsed.ok) return
    expect(compareSnapshotHistory(makeData(), parsed.snapshot).totalsComparable).toBe(true)
    expect(compareSnapshotHistory(makeData(), parsed.snapshot).deltas.total).toBe(10)
  })
  it("compares deltas for equal-length untruncated snapshots in the same currency", () => {
    const history = historyFrom(
      { range: SHIFTED_SAME_LENGTH },
      {
        total: 100, finished: 100, success: 80, failed: 20, successRate: 80,
        totalTokens: 1000, firstChunkMs: latency(1200), cost: 0.10,
      },
    )
    const result = compareSnapshotHistory(makeData(), history)
    expect(result).toEqual({
      sameWindow: true,
      truncated: false,
      totalsComparable: true,
      costStatus: "comparable",
      deltas: {
        total: 10, failed: -10, successRate: 10, totalTokens: 500,
        firstChunkP95: -200, cost: 0.02,
      },
    })
  })

  it("does not compute total deltas when windows differ, ranges are missing, or snapshots are truncated", () => {
    const longerHistory = historyFrom({
      range: { from: RANGE.from - 1, to: RANGE.to },
    })
    const sameData = makeData()
    const longer = compareSnapshotHistory(sameData, longerHistory)
    expect(longer.sameWindow).toBe(false)
    expect(longer.totalsComparable).toBe(false)
    expect(Object.values(longer.deltas).every((value) => value === null)).toBe(true)

    const missingRange = compareSnapshotHistory(sameData, historyFrom({ range: null }))
    expect(missingRange.sameWindow).toBe(false)
    expect(missingRange.totalsComparable).toBe(false)

    const truncatedHistory = historyFrom({
      range: SHIFTED_SAME_LENGTH, statsTruncated: true, truncated: true,
    })
    const truncated = compareSnapshotHistory(sameData, truncatedHistory)
    expect(truncated.truncated).toBe(true)
    expect(truncated.sameWindow).toBe(true)
    expect(truncated.totalsComparable).toBe(false)
    expect(Object.values(truncated.deltas).every((value) => value === null)).toBe(true)

    const currentTruncated = compareSnapshotHistory(
      makeData({ statsTruncated: true, truncated: true }),
      historyFrom({ range: SHIFTED_SAME_LENGTH })
    )
    expect(currentTruncated.truncated).toBe(true)
    expect(currentTruncated.totalsComparable).toBe(false)
    expect(currentTruncated.deltas.total).toBeNull()
  })

  it("never compares costs across currencies or mixed/unknown currency states", () => {
    const sameWindow = { range: SHIFTED_SAME_LENGTH }
    const different = compareSnapshotHistory(
      makeData(),
      historyFrom(sameWindow, { currency: "EUR", cost: 0.2, total: 100 })
    )
    expect(different.costStatus).toBe("differentCurrency")
    expect(different.deltas.cost).toBeNull()
    expect(different.deltas.total).toBe(10)

    const mixed = compareSnapshotHistory(
      makeData(),
      historyFrom(sameWindow, { mixedCurrency: true, currency: null, cost: null })
    )
    expect(mixed.costStatus).toBe("mixed")
    expect(mixed.deltas.cost).toBeNull()

    const currentMixed = compareSnapshotHistory(
      makeData({
        keyData: {
          ...makeData().keyData, mixedCurrency: true, currency: null, cost: null,
        },
      }),
      historyFrom(sameWindow)
    )
    expect(currentMixed.costStatus).toBe("mixed")
    expect(currentMixed.deltas.cost).toBeNull()

    const unavailable = compareSnapshotHistory(
      makeData({ keyData: { ...makeData().keyData, currency: null, cost: null } }),
      historyFrom(sameWindow)
    )
    expect(unavailable.costStatus).toBe("unavailable")
    expect(unavailable.deltas.cost).toBeNull()

    const differentCurrencyWithoutCost = compareSnapshotHistory(
      makeData(),
      historyFrom(sameWindow, { currency: "EUR", cost: null })
    )
    expect(differentCurrencyWithoutCost.costStatus).toBe("differentCurrency")
    expect(differentCurrencyWithoutCost.deltas.cost).toBeNull()
  })
})

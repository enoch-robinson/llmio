// @vitest-environment node

import { describe, expect, it } from "vitest"
import { buildAgentSnapshot, type AgentSnapshotData, type AgentSnapshotKeyData } from "@/lib/agent-snapshot"
import { fixture, PREV_RANGE, RANGE } from "@/lib/agent-snapshot-test-fixtures"
import {
  SNAPSHOT_HISTORY_MAX_BYTES,
  SNAPSHOT_HISTORY_VERSION,
  buildSnapshotHistory,
  compareSnapshotHistory,
  parseSnapshotHistory,
  serializeSnapshotHistory,
} from "@/lib/snapshot-history"

const latency = (value: number) => ({ p50: value, p90: value, p95: value, p99: value, avg: value, max: value })
const base = buildAgentSnapshot({
  stats: fixture({ kpi: { total: 110, success: 90, failed: 10, running: 10 } }),
  filter: { provider: ["a"], model: ["b", "c"], key: [], name: [], ua: [], status: ["error"] },
  view: "trend",
  previous: { status: "ready", stats: fixture({ range: PREV_RANGE }) },
})

function makeData(over: Partial<AgentSnapshotData> = {}, key: Partial<AgentSnapshotKeyData> = {}): AgentSnapshotData {
  return {
    ...base,
    providerGroups: [{ ...base.providerGroups[0], id: "provider_SECRET_ID" }],
    keyData: { ...base.keyData, firstChunkMs: latency(1000), tps: latency(40), proxyMs: latency(1500), ...key },
    ...over,
  }
}

const file = buildSnapshotHistory(makeData())
const { snapshot } = file
const history = buildSnapshotHistory(makeData({ range: PREV_RANGE }, {
  total: 100, finished: 100, success: 80, failed: 20, successRate: 80,
  totalTokens: 1000, firstChunkMs: latency(1200), cost: 0.10,
})).snapshot

describe("snapshot history serialization", () => {
  it("exports a versioned whitelist without groups, identifiers, previous data or free text", () => {
    const data = {
      ...makeData({}, { currency: "SECRET_CURRENCY", cost: 9 }),
      rawError: "SECRET_RAW_ERROR",
      filterValues: ["SECRET_FILTER_VALUE"],
    }
    const text = serializeSnapshotHistory(data)
    const parsed = JSON.parse(text)
    expect(parsed).toMatchObject({ format: "llmio.agent-snapshot-history", version: SNAPSHOT_HISTORY_VERSION })
    expect(Object.keys(parsed.snapshot).sort()).toEqual([
      "filter", "generatedAt", "keyData", "outputTruncated", "range", "statsTruncated", "truncated", "view",
    ])
    expect(parsed.snapshot.keyData).toMatchObject({ currency: null, cost: null })
    for (const field of ["providerGroups", "previous", "SECRET_", "rawError", "filterValues"]) {
      expect(text).not.toContain(field)
    }
  })

  it("round-trips a valid file through strict parsing", () => {
    const result = parseSnapshotHistory(serializeSnapshotHistory(makeData()))
    expect(result).toEqual({ ok: true, snapshot })
    if (result.ok) expect(result.snapshot.keyData.total).toBe(110)
  })

  it.each([
    ["tooLarge", "x".repeat(SNAPSHOT_HISTORY_MAX_BYTES + 1)],
    ["invalidJson", "{not json"],
    ["unsupportedVersion", JSON.stringify({ ...file, version: 99 })],
  ])("reports %s", (error, text) => {
    expect(parseSnapshotHistory(text)).toEqual({ ok: false, error })
  })

  const patch = (over: object) => ({ ...file, snapshot: { ...snapshot, ...over } })
  const key = (over: object) => patch({ keyData: { ...snapshot.keyData, ...over } })
  it.each([
    ["version", { ...file, version: 0 }],
    ["format", { ...file, format: "other" }],
    ["extra field", { ...file, extra: "SECRET" }],
    ["name", key({ name: "SECRET_FREE_TEXT" })],
    ["currency", key({ currency: "SECRET_CURRENCY" })],
    ["noncanonical currency", key({ currency: " usd " })],
    ["mixed", key({ currency: "EUR", cost: 1, mixedCurrency: true })],
    ["cost without currency", key({ currency: null, cost: 1 })],
    ["negative cost", key({ currency: "USD", cost: -1 })],
    ["rate", key({ successRate: 101 })],
    ["fractional count", key({ total: 1.5 })],
    ["missing max", key({ firstChunkMs: { p50: 1, p90: 2, p95: 3, p99: 4, avg: 5 } })],
    ["total", key({ total: 5 })],
    ["finished", key({ finished: 99 })],
    ["running", key({ running: 111 })],
    ["stats truncation", patch({ statsTruncated: true })],
    ["truncation", patch({ truncated: true })],
    ["output truncation", patch({ outputTruncated: true })],
    ["view", patch({ view: "SECRET_VIEW" })],
    ["range", patch({ range: { from: RANGE.to, to: RANGE.from } })],
    ["flag type", patch({ statsTruncated: "yes" })],
    ["filter total", patch({ filter: { ...snapshot.filter, total: 2 } })],
    ["time", patch({ generatedAt: -1 })],
    ["snapshot extra", patch({ extra: null })],
  ])("rejects invalid %s", (_, input) => {
    expect(parseSnapshotHistory(JSON.stringify(input))).toEqual({ ok: false, error: "invalidSchema" })
  })
})

describe("snapshot history comparison", () => {
  it("ignores previous-period truncation and top5 omission, including older files", () => {
    const current = makeData({
      previous: { ...base.previous, truncated: true },
      outputTruncated: true,
      truncated: true,
    })
    expect(buildSnapshotHistory(current).snapshot).toMatchObject({
      statsTruncated: false, outputTruncated: false, truncated: false,
    })
    expect(compareSnapshotHistory(current, history)).toMatchObject({
      truncated: false, totalsComparable: true, deltas: { total: 10, cost: 0.02 },
    })
    const legacy = { ...history, outputTruncated: true, truncated: true }
    const parsed = parseSnapshotHistory(JSON.stringify({ ...file, snapshot: legacy }))
    expect(parsed.ok).toBe(true)
    if (parsed.ok) expect(compareSnapshotHistory(makeData(), parsed.snapshot)).toMatchObject({
      totalsComparable: true, deltas: { total: 10 },
    })
  })

  it("compares equal-length complete snapshots in the same currency", () => {
    expect(compareSnapshotHistory(makeData(), history)).toEqual({
      sameWindow: true, truncated: false, totalsComparable: true, costStatus: "comparable",
      deltas: {
        total: 10, failed: -10, successRate: 10, totalTokens: 500, firstChunkP95: -200, cost: 0.02,
      },
    })
  })

  const cut = { statsTruncated: true, truncated: true }
  it.each([
    ["longer", makeData(), { ...history, range: { from: RANGE.from - 1, to: RANGE.to } }, { sameWindow: false }],
    ["missing range", makeData(), { ...history, range: null }, { sameWindow: false }],
    ["truncated history", makeData(), { ...history, ...cut }, { sameWindow: true, truncated: true }],
    ["truncated current", makeData(cut), history, { sameWindow: true, truncated: true }],
  ] as const)("omits deltas for %s", (_, current, prior, expected) => {
    const result = compareSnapshotHistory(current, prior)
    expect(result).toMatchObject({ ...expected, totalsComparable: false })
    expect(Object.values(result.deltas).every((value) => value === null)).toBe(true)
  })

  const mixed = { mixedCurrency: true, currency: null, cost: null }
  it.each([
    ["differentCurrency", {}, { currency: "EUR", cost: 0.2 }],
    ["mixed", {}, mixed],
    ["mixed", mixed, {}],
    ["unavailable", { currency: null, cost: null }, {}],
    ["differentCurrency", {}, { currency: "EUR", cost: null }],
  ] as const)("omits cost for %s (#%#)", (costStatus, current, prior) => {
    const saved = buildSnapshotHistory(makeData({ range: PREV_RANGE }, { total: 100, ...prior }))
    expect(compareSnapshotHistory(makeData({}, current), saved.snapshot)).toMatchObject({
      costStatus, deltas: { total: 10, cost: null },
    })
  })
})

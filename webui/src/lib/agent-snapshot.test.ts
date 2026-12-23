// @vitest-environment node

import { beforeAll, describe, expect, it } from "vitest"

import type { GroupStat, StatsResult } from "@/lib/api"
import {
  AGENT_SNAPSHOT_MAX_CHARS,
  AGENT_SNAPSHOT_MAX_PROVIDERS,
  buildAgentSnapshot,
  buildKeyData,
  buildPreviousPeriodQuery,
  filterDimensionCounts,
  periodStats,
  previousPeriodKey,
  previousRange,
  renderAgentSnapshotJson,
  renderAgentSnapshotMarkdown,
  safeView,
  type SnapshotTranslate,
} from "@/lib/agent-snapshot"
import type { AnalyticsFilter } from "@/lib/analytics"

const RANGE = { from: 1_759_996_400_000, to: 1_760_000_000_000 }
const PREV_RANGE = { from: 1_759_992_800_000, to: 1_759_996_400_000 }

function group(name: string, over: Partial<GroupStat> = {}): GroupStat {
  return {
    name,
    total: 10,
    success: 9,
    error: 1,
    running: 0,
    successRate: 90,
    prompt: 1000,
    completion: 500,
    totalTokens: 1500,
    cached: 250,
    cacheHitRate: 25,
    avgTps: 40,
    maxTps: 88,
    avgFirstChunkMs: 1200,
    p95FirstChunkMs: 1500,
    avgProxyMs: 1500,
    retries: 2,
    cost: 0.12,
    ...over,
  }
}

function fixture(over: Partial<StatsResult> = {}): StatsResult {
  return {
    generatedAt: RANGE.to,
    bucketMs: 30 * 60 * 1000,
    truncated: false,
    range: RANGE,
    kpi: {
      total: 10,
      success: 9,
      failed: 1,
      running: 0,
      finished: 10,
      successRate: 90,
      promptTokens: 1000,
      completionTokens: 500,
      totalTokens: 1500,
      cachedTokens: 250,
      cacheHitRate: 25,
      cost: 0.12,
      currency: "USD",
      totalRetries: 2,
      avgRetries: 0.2,
    },
    trend: [],
    byModel: [group("SECRET_MODEL_NAME")],
    byModelProvider: [],
    byProviderModel: [],
    byProvider: [group("SECRET_PROVIDER_ALPHA"), group("SECRET_PROVIDER_BETA", { total: 5 })],
    byKey: [group("SECRET_KEY_NAME")],
    byName: [group("SECRET_REQUEST_NAME")],
    byUa: [group("SECRET_UA")],
    errors: [
      {
        type: "SECRET_ERROR_TYPE",
        code: "SECRET_ERROR_CODE",
        count: 1,
        providers: [{ name: "SECRET_ERROR_PROVIDER", count: 1 }],
        models: [{ name: "SECRET_ERROR_MODEL", count: 1 }],
        samples: [{ id: 1, createdAt: RANGE.from, error: "SECRET_RAW_ERROR" }],
      },
    ],
    errorTrend: [],
    latency: {
      firstChunk: { p50: 1.5, p90: 2, p95: 3, p99: 4, avg: 1.5, max: 5 },
      tps: { p50: 40, p90: 60, p95: 70, p99: 88, avg: 42, max: 88 },
      proxyMs: { p50: 1400, p90: 1800, p95: 2000, p99: 2400, avg: 1500, max: 2500 },
    },
    topTps: [
      {
        id: 1,
        createdAt: RANGE.from,
        model: "SECRET_TOP_MODEL",
        provider: "SECRET_TOP_PROVIDER",
        keyName: "SECRET_TOP_KEY",
        tps: 88,
        firstChunkMs: 900,
        completionTokens: 500,
        promptTokens: 1000,
        retry: 0,
      },
    ],
    slowest: [],
    recentErrors: [
      {
        id: 2,
        createdAt: RANGE.from,
        model: "SECRET_SLOW_MODEL",
        provider: "SECRET_SLOW_PROVIDER",
        keyName: "SECRET_SLOW_KEY",
        tps: 0,
        firstChunkMs: 0,
        completionTokens: 0,
        promptTokens: 0,
        error: "SECRET_RECENT_ERROR",
        retry: 0,
      },
    ],
    ...over,
  }
}

const filter: AnalyticsFilter = {
  provider: ["SECRET_FILTER_PROVIDER"],
  model: ["SECRET_FILTER_MODEL", "SECRET_FILTER_MODEL_2"],
  key: ["SECRET_FILTER_KEY"],
  name: [],
  ua: ["SECRET_FILTER_UA"],
  status: ["success", "error"],
}

let t: SnapshotTranslate

beforeAll(async () => {
  const i18n = (await import("@/i18n")).default
  await i18n.changeLanguage("en-US")
  t = (key, options) =>
    options ? String(i18n.t(key as never, options as never)) : String(i18n.t(key as never))
})

const SECRETS = [
  "SECRET_PROVIDER_ALPHA", "SECRET_PROVIDER_BETA", "SECRET_MODEL_NAME", "SECRET_KEY_NAME",
  "SECRET_REQUEST_NAME", "SECRET_UA", "SECRET_ERROR_TYPE", "SECRET_ERROR_CODE",
  "SECRET_ERROR_PROVIDER", "SECRET_ERROR_MODEL", "SECRET_RAW_ERROR", "SECRET_TOP_MODEL",
  "SECRET_TOP_PROVIDER", "SECRET_TOP_KEY", "SECRET_SLOW_MODEL", "SECRET_SLOW_PROVIDER",
  "SECRET_SLOW_KEY", "SECRET_RECENT_ERROR", "SECRET_FILTER_PROVIDER", "SECRET_FILTER_MODEL",
  "SECRET_FILTER_KEY", "SECRET_FILTER_UA", "SECRET_VIEW", "SECRET_CURRENCY",
]

describe("agent snapshot", () => {
  it("never emits free text, filter values, keys or raw errors", () => {
    const stats = fixture({ kpi: { ...fixture().kpi, currency: "SECRET_CURRENCY_VALUE" } })
    const snapshot = buildAgentSnapshot({ stats, filter, view: "SECRET_VIEW" })
    const json = renderAgentSnapshotJson(snapshot)
    const markdown = renderAgentSnapshotMarkdown(snapshot, t)
    const combined = `${JSON.stringify(snapshot)}\n${json}\n${markdown}`
    for (const secret of SECRETS) expect(combined).not.toContain(secret)
    expect(snapshot.view).toBe("other")
    expect(snapshot.keyData.currency).toBeNull()
    expect(snapshot.filter).toEqual({ provider: 1, model: 2, key: 1, name: 0, ua: 1, status: 2, total: 7 })
    expect(markdown).toContain("Filter dimension counts")
    expect(markdown).toContain("Definitions")
    expect(markdown).toContain(t("agentSnapshot.issues"))
    expect(markdown).not.toContain("agentSnapshot.")
    expect(markdown).toContain("Provider 1")
    expect(safeView("trend")).toBe("trend")
    expect(safeView("unknown")).toBe("other")
  })

  it("converts KPI firstChunk seconds to ms and keeps provider group ms unchanged", () => {
    const stats = fixture({
      byProvider: [group("A", { p95FirstChunkMs: 1500, avgTps: 40 })],
    })
    const key = buildKeyData(stats)
    expect(key.firstChunkMs.p50).toBe(1500)
    expect(key.firstChunkMs.p95).toBe(3000)
    expect(key.tps.p50).toBe(40)
    expect(key.proxyMs.p95).toBe(2000)
    const snapshot = buildAgentSnapshot({ stats, filter, view: "latency" })
    expect(snapshot.providerGroups[0].p95FirstChunkMs).toBe(1500)
    expect(snapshot.keyData.firstChunkMs.p50).toBe(1500)
    const markdown = renderAgentSnapshotMarkdown(snapshot, t)
    expect(markdown).toContain("First chunk P50: 1500")
    expect(markdown).toContain("First chunk P95: 3000")
  })

  it("caps provider groups and keeps markdown/json valid and bounded", () => {
    const many = Array.from({ length: 25 }, (_, index) =>
      group(`SECRET_PROVIDER_${index}`, { total: 100 - index, totalTokens: 10_000 - index * 10 })
    )
    const snapshot = buildAgentSnapshot({ stats: fixture({ byProvider: many }), filter, view: "trend" })
    expect(snapshot.providerGroups).toHaveLength(AGENT_SNAPSHOT_MAX_PROVIDERS)
    expect(snapshot.providerCount).toBe(25)
    expect(snapshot.providerGroupsOmitted).toBe(20)
    expect(snapshot.truncated).toBe(true)
    expect(snapshot.issues).toContain("providersOmitted")
    const json = renderAgentSnapshotJson(snapshot)
    const markdown = renderAgentSnapshotMarkdown(snapshot, t)
    expect(json.length).toBeLessThanOrEqual(AGENT_SNAPSHOT_MAX_CHARS)
    expect(markdown.length).toBeLessThanOrEqual(AGENT_SNAPSHOT_MAX_CHARS)
    expect(() => JSON.parse(json)).not.toThrow()
    expect(json).not.toContain("SECRET_PROVIDER_")
    expect(markdown).not.toContain("SECRET_PROVIDER_")
    const prior = periodStats(fixture({ range: PREV_RANGE, byProvider: many }))
    expect(prior.byProvider).toHaveLength(5)
    expect(prior.errors).toEqual({ length: 1 })
    expect(prior).not.toHaveProperty("byKey")
    const compared = buildAgentSnapshot({
      stats: fixture(), filter, view: "trend", previous: { status: "ready", stats: prior },
    })
    expect(compared.previous.providerGroupsOmitted).toBe(20)
    expect(compared.previous.keyData?.errorCategoryCount).toBe(1)
  })

  it("preserves both periods with five providers each inside the 8000 cap", () => {
    const names = ["alpha", "bravo", "charlie", "delta", "echo"]
    const current = fixture({
      kpi: { ...fixture().kpi, total: 1500, success: 1400, failed: 100 },
      byProvider: names.map((name, index) =>
        group(`SECRET_${name}`, {
          total: 500 - index * 100,
          success: 450 - index * 90,
          error: 50 - index * 10,
          totalTokens: 5000 - index * 500,
        })
      ),
    })
    const previous = fixture({
      range: PREV_RANGE,
      truncated: true,
      kpi: { ...fixture().kpi, total: 1500, success: 1200, failed: 300 },
      byProvider: [...names].reverse().map((name, index) =>
        group(`SECRET_${name}`, {
          total: 500 - index * 100,
          success: 420 - index * 80,
          error: 80 - index * 20,
          totalTokens: 4000 - index * 500,
        })
      ),
    })
    const snapshot = buildAgentSnapshot({
      stats: current,
      filter,
      view: "trend",
      previous: { status: "ready", stats: previous, range: PREV_RANGE },
    })
    expect(snapshot.providerGroups).toHaveLength(5)
    expect(snapshot.previous.status).toBe("ready")
    expect(snapshot.previous.providerGroups).toHaveLength(5)
    expect(snapshot.previous.truncated).toBe(true)
    expect(snapshot.truncated).toBe(true)
    expect(snapshot.previous.comparison).toBeNull()
    expect(snapshot.issues).toContain("previousTruncated")
    const json = renderAgentSnapshotJson(snapshot)
    const markdown = renderAgentSnapshotMarkdown(snapshot, t)
    expect(json.length).toBeLessThanOrEqual(AGENT_SNAPSHOT_MAX_CHARS)
    expect(markdown.length).toBeLessThanOrEqual(AGENT_SNAPSHOT_MAX_CHARS)
    const parsed = JSON.parse(json)
    expect(parsed.previous.status).toBe("ready")
    expect(parsed.providerGroups).toHaveLength(5)
    expect(parsed.previous.providerGroups).toHaveLength(5)
    expect(markdown).toContain("Previous period anonymous provider groups")
    expect(markdown).toContain("Finished=")
    expect(markdown).toContain("Failed=")
    expect(markdown).toContain("Truncated: Yes")
    expect(json).not.toContain("SECRET_")
    expect(markdown).not.toContain("SECRET_")
  })

  it("hands off anonymous provider contributions in markdown/json within the cap", () => {
    const names = ["alpha", "bravo", "charlie", "delta", "echo"]
    const current = fixture({
      kpi: { ...fixture().kpi, total: 300, success: 250, failed: 50, totalTokens: 3100, cost: 1.6 },
      byProvider: [
        group(`SECRET_${names[0]}`, { total: 100, success: 80, error: 20, totalTokens: 1000, cost: 0.5 }),
        group(`SECRET_${names[1]}`, { total: 80, success: 75, error: 5, totalTokens: 800, cost: 0.4 }),
        group(`SECRET_${names[2]}`, { total: 60, success: 50, error: 10, totalTokens: 600, cost: 0.3 }),
        group(`SECRET_${names[3]}`, { total: 40, success: 40, error: 0, totalTokens: 400, cost: 0.2 }),
        group(`SECRET_${names[4]}`, { total: 20, success: 15, error: 5, totalTokens: 200, cost: 0.1 }),
      ],
    })
    const previous = fixture({
      range: PREV_RANGE,
      kpi: { ...fixture().kpi, total: 300, success: 270, failed: 30, totalTokens: 3200, cost: 1.55 },
      byProvider: [
        group(`SECRET_${names[0]}`, { total: 80, success: 72, error: 8, totalTokens: 900, cost: 0.45 }),
        group(`SECRET_${names[1]}`, { total: 80, success: 70, error: 10, totalTokens: 800, cost: 0.4 }),
        group(`SECRET_${names[2]}`, { total: 70, success: 60, error: 10, totalTokens: 700, cost: 0.35 }),
        group(`SECRET_${names[3]}`, { total: 30, success: 30, error: 0, totalTokens: 300, cost: 0.15 }),
        group(`SECRET_${names[4]}`, { total: 40, success: 38, error: 2, totalTokens: 400, cost: 0.2 }),
      ],
    })
    const snapshot = buildAgentSnapshot({
      stats: current, filter, view: "trend",
      previous: { status: "ready", stats: previous, range: PREV_RANGE },
    })
    const json = renderAgentSnapshotJson(snapshot)
    const markdown = renderAgentSnapshotMarkdown(snapshot, t)
    expect(json.length).toBeLessThanOrEqual(AGENT_SNAPSHOT_MAX_CHARS)
    expect(markdown.length).toBeLessThanOrEqual(AGENT_SNAPSHOT_MAX_CHARS)
    expect(json).not.toContain("SECRET_")
    expect(markdown).not.toContain("SECRET_")
    const parsed = JSON.parse(json)
    expect(parsed.contributions.failed).toMatchObject({ reason: null, totalDelta: 20, otherDelta: 10 })
    expect(parsed.contributions.failed.increases).toContainEqual({
      aliasIndex: expect.any(Number), delta: 12, traffic: 2, rate: 10, rateDelta: 10,
    })
    expect(parsed.contributions.tokens.totalDelta).toBe(-100)
    expect(parsed.contributions.tokens.otherDelta).toBe(0)
    expect(parsed.contributions.cost).toMatchObject({ reason: null, totalDelta: 0.05, otherDelta: 0.1 })
    expect(markdown).toContain("Previous-period growth contributions")
    expect(markdown).toContain("Total change")
    expect(markdown).toContain("Other (residual)")
    expect(markdown).toContain("Traffic")
    expect(markdown).toContain("Provider rate change")
  })

  it("keeps the failure delta but omits split fields when the status filter lacks complete denominators", () => {
    const statusFilter: AnalyticsFilter = { ...filter, status: ["error"] }
    const current = fixture({
      kpi: { ...fixture().kpi, total: 20, success: 0, failed: 20, finished: 20 },
      byProvider: [group("A", { total: 20, success: 0, error: 20 })],
    })
    const previous = fixture({
      range: PREV_RANGE,
      kpi: { ...fixture().kpi, total: 10, success: 0, failed: 10, finished: 10 },
      byProvider: [group("A", { total: 10, success: 0, error: 10 })],
    })
    const snapshot = buildAgentSnapshot({
      stats: current, filter: statusFilter, view: "breakdown",
      previous: { status: "ready", stats: previous, range: PREV_RANGE },
    })
    expect(snapshot.contributions?.failedSplitReason).toBe("status_filter")
    expect(snapshot.contributions?.failed).toMatchObject({ reason: null, totalDelta: 10 })
    expect(snapshot.contributions?.failed.increases).toEqual([
      expect.objectContaining({ aliasIndex: 1, delta: 10, traffic: null, rate: null, rateDelta: null }),
    ])
    const parsed = JSON.parse(renderAgentSnapshotJson(snapshot))
    expect(parsed.contributions.failedSplitReason).toBe("status_filter")
    const markdown = renderAgentSnapshotMarkdown(snapshot, t)
    expect(markdown).toContain("Status filter does not include both success and error")
  })

  it("excludes gateway '-' and blank provider rows from aliases and keeps their delta in other", () => {
    const current = fixture({
      kpi: { ...fixture().kpi, total: 130, success: 110, failed: 20, totalTokens: 1300, cost: 1.3 },
      byProvider: [
        group("A", { total: 100, success: 90, error: 10, totalTokens: 1000, cost: 1 }),
        group("-", { total: 20, success: 12, error: 8, totalTokens: 200, cost: 0.2 }),
        group("  ", { total: 10, success: 8, error: 2, totalTokens: 100, cost: 0.1 }),
      ],
    })
    const previous = fixture({
      range: PREV_RANGE,
      kpi: { ...fixture().kpi, total: 120, success: 113, failed: 7, totalTokens: 1200, cost: 1.2 },
      byProvider: [
        group("A", { total: 100, success: 95, error: 5, totalTokens: 1000, cost: 1 }),
        group("", { total: 10, success: 9, error: 1, totalTokens: 100, cost: 0.1 }),
        group(" - ", { total: 10, success: 9, error: 1, totalTokens: 100, cost: 0.1 }),
      ],
    })
    const snapshot = buildAgentSnapshot({
      stats: current, filter, view: "trend",
      previous: { status: "ready", stats: previous, range: PREV_RANGE },
    })
    expect(snapshot.providerGroups).toHaveLength(1)
    expect(snapshot.providerGroups[0]).toMatchObject({ aliasIndex: 1, failed: 10 })
    expect(snapshot.providerCount).toBe(1)
    expect(snapshot.providerGroupsOmitted).toBe(0)
    expect(snapshot.previous.providerGroups).toHaveLength(1)
    expect(snapshot.contributions?.failed).toMatchObject({ totalDelta: 13, otherDelta: 8 })
    expect(snapshot.contributions?.failed.increases).toEqual([
      expect.objectContaining({ aliasIndex: 1, delta: 5 }),
    ])
    expect(snapshot.contributions?.tokens).toMatchObject({ totalDelta: 100, otherDelta: 100 })
    expect(snapshot.contributions?.cost).toMatchObject({ totalDelta: 0.1, otherDelta: 0.1 })
    const json = renderAgentSnapshotJson(snapshot)
    const markdown = renderAgentSnapshotMarkdown(snapshot, t)
    expect(json).not.toContain('"aliasIndex":2')
    expect(markdown).not.toContain("Provider 2")
  })

  it("keeps five named previous providers through periodStats when a gateway row leads", () => {
    const names = ["A", "B", "C", "D", "E"]
    const previousRaw = fixture({
      range: PREV_RANGE,
      kpi: { ...fixture().kpi, totalTokens: 9000 },
      byProvider: [group("-"), ...names.map((name) => group(name))],
    })
    const prior = periodStats(previousRaw)
    expect(prior.byProvider.map((item) => item.name)).toEqual(names)
    expect(prior.providerCount).toBe(5)

    const current = fixture({
      kpi: { ...fixture().kpi, totalTokens: 10000 },
      byProvider: [group("-"), ...names.map((name) => group(name, name === "E" ? { totalTokens: 2500 } : {}))],
    })
    const snapshot = buildAgentSnapshot({
      stats: current, filter, view: "trend",
      previous: { status: "ready", stats: prior },
    })
    expect(snapshot.previous.providerGroups.map((item) => item.aliasIndex)).toEqual([1, 2, 3, 4, 5])
    expect(snapshot.previous.providerCount).toBe(5)
    expect(snapshot.previous.providerGroupsOmitted).toBe(0)
    expect(snapshot.contributions?.unmatchedProviders).toBe(0)
    expect(snapshot.contributions?.tokens).toMatchObject({ totalDelta: 1000, otherDelta: 0 })
    expect(snapshot.contributions?.tokens.increases).toEqual([{ aliasIndex: 5, delta: 1000 }])
  })

  it("does not let a gateway row consume one of the five anonymous provider aliases", () => {
    const snapshot = buildAgentSnapshot({
      stats: fixture({
        byProvider: [
          group("-", { total: 50, success: 40, error: 10 }),
          group("P1"), group("P2"), group("P3"), group("P4"), group("P5"), group("P6"),
        ],
      }),
      filter, view: "trend",
    })
    expect(snapshot.providerGroups.map((item) => item.aliasIndex)).toEqual([1, 2, 3, 4, 5])
    expect(snapshot.providerGroups).toHaveLength(AGENT_SNAPSHOT_MAX_PROVIDERS)
    expect(snapshot.providerGroupsOmitted).toBe(1)
    expect(snapshot.providerCount).toBe(6)
  })

  it("reports unknown instead of a fake zero when denominators are missing", () => {
    const snapshot = buildAgentSnapshot({
      stats: fixture({
        kpi: {
          ...fixture().kpi,
          total: 5, success: 0, failed: 0, finished: 0, running: 5,
          successRate: 0, promptTokens: 0, cachedTokens: 0, cacheHitRate: 0,
        },
        byProvider: [group("A", { total: 5, success: 0, error: 0, prompt: 0, cached: 0 })],
      }),
      filter,
      view: "trend",
    })
    expect(snapshot.keyData.successRate).toBeNull()
    expect(snapshot.keyData.cacheHitRate).toBeNull()
    expect(snapshot.keyData.firstChunkMs).toEqual({ p50: null, p90: null, p95: null, p99: null, avg: null, max: null })
    expect(snapshot.keyData.avgRetries).toBe(0.4)
    expect(snapshot.issues).toEqual(
      expect.arrayContaining(["successRateUnknown", "cacheHitRateUnknown", "latencyUnknown"])
    )
    expect(snapshot.providerGroups[0].successRate).toBeNull()
    expect(snapshot.providerGroups[0].p95FirstChunkMs).toBeNull()
    const markdown = renderAgentSnapshotMarkdown(snapshot, t)
    expect(JSON.parse(renderAgentSnapshotJson(snapshot)).keyData.successRate).toBeNull()
    expect(markdown).toContain("Success rate: Unknown")
    expect(markdown).toContain("Cache hit rate: Unknown")

    const empty = buildAgentSnapshot({
      stats: fixture({
        kpi: { ...fixture().kpi, total: 0, success: 0, failed: 0, finished: 0, running: 0, totalRetries: 0 },
      }),
      filter,
      view: "trend",
    })
    expect(empty.keyData.avgRetries).toBeNull()
    expect(empty.issues).toContain("noData")
  })

  it("omits total and group cost when mixedCurrency is true", () => {
    const stats = fixture({
      kpi: { ...fixture().kpi, cost: 987654.321, mixedCurrency: true } as StatsResult["kpi"],
      byProvider: [group("A", { cost: 987654.321 })],
    })
    const snapshot = buildAgentSnapshot({ stats, filter, view: "trend" })
    expect(snapshot.keyData.mixedCurrency).toBe(true)
    expect(snapshot.keyData.cost).toBeNull()
    expect(snapshot.providerGroups[0].cost).toBeNull()
    expect(snapshot.issues).toContain("mixedCurrency")
    const json = renderAgentSnapshotJson(snapshot)
    const markdown = renderAgentSnapshotMarkdown(snapshot, t)
    expect(json).not.toContain("987654")
    expect(markdown).not.toContain("987654")
    expect(markdown).toContain("Mixed currencies")
  })

  it("builds an equal-length previous query in Unix seconds with the same filter", () => {
    const query = buildPreviousPeriodQuery(RANGE, filter)
    expect(query).toMatchObject({
      from: "1759992800",
      to: "1759996400",
      provider: "SECRET_FILTER_PROVIDER",
      model: "SECRET_FILTER_MODEL,SECRET_FILTER_MODEL_2",
      key_id: "SECRET_FILTER_KEY",
      ua: "SECRET_FILTER_UA",
      status: "success,error",
    })
    expect(query?.granularity).toBeUndefined()

    // 2000 and 2026 windows stay in Unix seconds; generatedAt/range remain ms.
    const y2000 = { from: Date.UTC(2000, 0, 1, 0), to: Date.UTC(2000, 0, 1, 1) }
    const q2000 = buildPreviousPeriodQuery(y2000, filter)
    expect(q2000).toMatchObject({ from: "946681200", to: "946684800" })
    expect(q2000!.from!.length).toBeLessThanOrEqual(10)
    const y2026 = { from: Date.UTC(2026, 0, 1, 1), to: Date.UTC(2026, 0, 1, 2) }
    const q2026 = buildPreviousPeriodQuery(y2026, filter)
    expect(q2026).toMatchObject({
      from: String(Date.UTC(2026, 0, 1, 0) / 1000),
      to: String(Date.UTC(2026, 0, 1, 1) / 1000),
    })
    expect(previousRange(y2000)).toEqual({ from: Date.UTC(1999, 11, 31, 23), to: Date.UTC(2000, 0, 1, 0) })
    expect(buildAgentSnapshot({ stats: fixture({ range: y2000 }), filter, view: "trend" }).generatedAt).toBe(RANGE.to)

    expect(previousRange({ from: 100, to: 50 })).toBeNull()
    expect(buildPreviousPeriodQuery({ from: 100, to: 50 }, filter)).toBeNull()
    expect(previousRange({ from: 0, to: 1 })).toBeNull()

    const key = previousPeriodKey(RANGE, filter)
    expect(key).toBe(previousPeriodKey(RANGE, {
      ...filter, provider: [...filter.provider], model: [...filter.model].reverse(),
    }))
    expect(key).not.toBe(previousPeriodKey(RANGE, { ...filter, status: ["success"] }))
  })

  it("keeps the same alias for each provider when A/B ranks swap across periods", () => {
    const current = fixture({
      byProvider: [
        group("A", { total: 100, success: 90, error: 10, totalTokens: 1000 }),
        group("B", { total: 50, success: 50, error: 0, totalTokens: 500 }),
      ],
    })
    const previous = fixture({
      range: PREV_RANGE,
      truncated: true,
      byProvider: [
        group("B", { total: 200, success: 180, error: 20, totalTokens: 5000 }),
        group("A", { total: 10, success: 5, error: 5, totalTokens: 100 }),
      ],
    })
    const snapshot = buildAgentSnapshot({
      stats: current, filter, view: "trend",
      previous: { status: "ready", stats: previous, range: PREV_RANGE },
    })
    const currentA = snapshot.providerGroups.find((item) => item.total === 100)!
    const previousA = snapshot.previous.providerGroups.find((item) => item.total === 10)!
    const currentB = snapshot.providerGroups.find((item) => item.total === 50)!
    const previousB = snapshot.previous.providerGroups.find((item) => item.total === 200)!
    expect(currentA.id).toBe(previousA.id)
    expect(currentA.aliasIndex).toBe(previousA.aliasIndex)
    expect(currentB.id).toBe(previousB.id)
    expect(currentB.aliasIndex).toBe(previousB.aliasIndex)
    expect(currentA.id).not.toBe(currentB.id)
    expect(currentA.rank).toBe(1)
    expect(previousB.rank).toBe(1)
    expect(currentA).toMatchObject({ total: 100, finished: 100, success: 90, failed: 10 })
    expect(previousA).toMatchObject({ total: 10, finished: 10, success: 5, failed: 5 })
    expect(currentB).toMatchObject({ total: 50, finished: 50, failed: 0 })
    expect(previousB).toMatchObject({ total: 200, finished: 200, failed: 20 })
    const json = renderAgentSnapshotJson(snapshot)
    expect(json).not.toContain('"A"')
    expect(json).not.toContain('"B"')
    const parsed = JSON.parse(json)
    expect(parsed.previous.providerGroups).toHaveLength(2)
    expect(parsed.previous.providerGroups.find((item: { total: number }) => item.total === 10))
      .toMatchObject({ id: currentA.id, finished: 10, failed: 5 })
  })

  it("computes deltas, hides incomparable cost delta and handles prior states safely", () => {
    const current = fixture({
      kpi: { ...fixture().kpi, total: 20, success: 18, failed: 2, cost: 0.5, totalTokens: 2000 },
      byProvider: [group("A")],
    })
    const previous = fixture({
      kpi: { ...fixture().kpi, total: 10, success: 5, failed: 5, cost: 0.25, currency: "CNY", totalTokens: 1000 },
      byProvider: [group("A", { total: 10 })],
    })
    const snapshot = buildAgentSnapshot({
      stats: current, filter, view: "trend",
      previous: { status: "ready", stats: previous, range: previous.range },
    })
    expect(snapshot.previous.comparison).toMatchObject({
      totalDelta: 10, totalPct: 100, failedDelta: -3, successRateDelta: 40,
      totalTokensDelta: 1000, totalTokensPct: 100, costDelta: null,
    })
    const sameCurrency = buildAgentSnapshot({
      stats: current, filter, view: "trend",
      previous: { status: "ready", stats: fixture({ ...previous, kpi: { ...previous.kpi, currency: "USD" } }), range: previous.range },
    })
    expect(sameCurrency.previous.comparison?.costDelta).toBe(0.25)
    const emptyPrevious = buildAgentSnapshot({
      stats: current, filter, view: "trend",
      previous: { status: "ready", stats: fixture({ kpi: { ...fixture().kpi, total: 0, success: 0, failed: 0 } }), range: RANGE },
    })
    expect(emptyPrevious.previous.comparison?.totalPct).toBeNull()
    expect(emptyPrevious.previous.comparison?.successRateDelta).toBeNull()

    const failed = buildAgentSnapshot({ stats: fixture(), filter, view: "trend", previous: { status: "failed", range: PREV_RANGE } })
    expect(failed.previous).toMatchObject({ status: "failed", truncated: false, keyData: null, providerGroups: [], comparison: null })
    expect(failed.issues).toContain("previousFailed")
    expect(failed.previous.range).toEqual(PREV_RANGE)
    expect(filterDimensionCounts({ ...filter, extra: ["SECRET_EXTRA"] } as AnalyticsFilter).total).toBe(7)
  })
})

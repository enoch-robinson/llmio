import { expect } from "vitest"
import type { AgentSnapshotData } from "@/lib/agent-snapshot"
import type { GroupStat, StatsResult } from "@/lib/api"
import { group as makeGroup, statsFixture } from "@/routes/analytics-test-fixtures"

export const RANGE = { from: 1_759_996_400_000, to: 1_760_000_000_000 }
export const PREV_RANGE = { from: 1_759_992_800_000, to: RANGE.from }

export function group(name: string, over: Partial<GroupStat> = {}) {
  return makeGroup(name, { p95FirstChunkMs: 1500, ...over })
}

type Overrides = Partial<Omit<StatsResult, "kpi">> & { kpi?: Partial<StatsResult["kpi"]> }

export function fixture({ kpi, ...over }: Overrides = {}): StatsResult {
  const base = statsFixture()
  base.latency.firstChunk.p50 = 1.5
  const sample = {
    id: 1, createdAt: RANGE.from, model: "SECRET_TOP_MODEL", provider: "SECRET_TOP_PROVIDER",
    keyName: "SECRET_TOP_KEY", tps: 88, firstChunkMs: 900, completionTokens: 500,
    promptTokens: 1000, retry: 0,
  }
  return {
    ...base,
    range: RANGE,
    kpi: { ...base.kpi, ...kpi },
    byModel: [group("SECRET_MODEL_NAME")],
    byProvider: [group("SECRET_PROVIDER_ALPHA"), group("SECRET_PROVIDER_BETA", { total: 5, totalTokens: 500 })],
    byKey: [group("SECRET_KEY_NAME")],
    byName: [group("SECRET_REQUEST_NAME")],
    byUa: [group("SECRET_UA")],
    errors: [{
      type: "SECRET_ERROR_TYPE", code: "SECRET_ERROR_CODE", count: 1,
      providers: [{ name: "SECRET_ERROR_PROVIDER", count: 1 }],
      models: [{ name: "SECRET_ERROR_MODEL", count: 1 }],
      samples: [{ id: 1, createdAt: RANGE.from, error: "SECRET_RAW_ERROR" }],
    }],
    topTps: [sample],
    recentErrors: [{
      ...sample, id: 2, model: "SECRET_RECENT_MODEL", provider: "SECRET_RECENT_PROVIDER",
      keyName: "SECRET_RECENT_KEY", tps: 0, firstChunkMs: 0, completionTokens: 0,
      promptTokens: 0, error: "SECRET_RECENT_ERROR",
    }],
    ...over,
  }
}

export function swappedRanks() {
  const current = fixture({ byProvider: [
    group("A", { total: 100, success: 90, error: 10, totalTokens: 1000 }),
    group("B", { total: 50, success: 50, error: 0, totalTokens: 500 }),
  ] })
  const previous = fixture({ range: PREV_RANGE, truncated: true, byProvider: [
    group("B", { total: 200, success: 180, error: 20, totalTokens: 5000 }),
    group("A", { total: 10, success: 5, error: 5, totalTokens: 100 }),
  ] })
  return { current, previous }
}

export function expectStableAliases(snapshot: AgentSnapshotData) {
  const [a, b] = snapshot.providerGroups
  const [priorB, priorA] = snapshot.previous.providerGroups
  expect(a).toMatchObject({ rank: 1, total: 100, finished: 100, success: 90, failed: 10 })
  expect(b).toMatchObject({ total: 50, finished: 50, failed: 0 })
  expect(a.id).not.toBe(b.id)
  expect(priorA).toMatchObject({ id: a.id, aliasIndex: a.aliasIndex, total: 10, finished: 10, success: 5, failed: 5 })
  expect(priorB).toMatchObject({ id: b.id, aliasIndex: b.aliasIndex, rank: 1, total: 200, finished: 200, failed: 20 })
}

export function failuresOnly(total: number, range = RANGE) {
  return fixture({
    range,
    kpi: { total, success: 0, failed: total, finished: total },
    byProvider: [group("SECRET_A", { total, success: 0, error: total })],
  })
}

export const runningOnly = {
  kpi: {
    total: 5, success: 0, failed: 0, finished: 0, running: 5, successRate: 0,
    promptTokens: 0, cachedTokens: 0, cacheHitRate: 0,
  },
  byProvider: [group("SECRET_PROVIDER_ALPHA", { total: 5, success: 0, error: 0, prompt: 0, cached: 0 })],
}

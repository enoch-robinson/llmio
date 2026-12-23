// @vitest-environment node

import { describe, expect, it } from "vitest"

import type {
  AgentSnapshotKeyData,
  AgentSnapshotPrevious,
  AgentSnapshotProviderGroup,
} from "@/lib/agent-snapshot"
import { buildContributions, type ContributionInput } from "@/lib/contributions"

function key(over: Partial<AgentSnapshotKeyData> = {}): AgentSnapshotKeyData {
  return {
    total: 0, finished: 0, success: 0, failed: 0, running: 0, successRate: null,
    promptTokens: 0, completionTokens: 0, totalTokens: 0, cachedTokens: 0, cacheHitRate: null,
    totalRetries: 0, avgRetries: null, errorCategoryCount: 0, mixedCurrency: false,
    currency: "USD", cost: 0,
    firstChunkMs: { p50: null, p90: null, p95: null, p99: null, avg: null, max: null },
    tps: { p50: null, p90: null, p95: null, p99: null, avg: null, max: null },
    proxyMs: { p50: null, p90: null, p95: null, p99: null, avg: null, max: null },
    ...over,
  }
}

function provider(
  id: string,
  aliasIndex: number,
  over: Partial<AgentSnapshotProviderGroup> = {}
): AgentSnapshotProviderGroup {
  const failed = over.failed ?? 0
  const success = over.success ?? 0
  return {
    id, aliasIndex, rank: aliasIndex, total: success + failed, finished: success + failed,
    success, failed, successRate: null, totalTokens: 0, cacheHitRate: null, retries: 0,
    avgTps: null, p95FirstChunkMs: null, cost: 0, ...over,
  }
}

function previous(
  providerGroups: AgentSnapshotProviderGroup[],
  keyData: AgentSnapshotKeyData,
  over: Partial<AgentSnapshotPrevious> = {}
): ContributionInput["previous"] {
  return {
    status: "ready", truncated: false, keyData, providerGroups,
    providerGroupsOmitted: 0, ...over,
  }
}

function input(over: Partial<ContributionInput> = {}): ContributionInput {
  return {
    statsTruncated: false,
    keyData: key(),
    providerGroups: [],
    providerGroupsOmitted: 0,
    previous: previous([], key()),
    ...over,
  }
}

describe("snapshot contributions", () => {
  it("separates traffic-change failures from single-provider degradation not root cause", () => {
    // A fails at 10%, B at 1% in both periods; only traffic shares change 20/80 -> 80/20.
    const prevGroups = [
      provider("provider_2", 2, { success: 792, failed: 8, total: 800 }),
      provider("provider_1", 1, { success: 180, failed: 20, total: 200 }),
    ]
    const curGroups = [
      provider("provider_1", 1, { success: 720, failed: 80, total: 800 }),
      provider("provider_2", 2, { success: 198, failed: 2, total: 200 }),
    ]
    const contributions = buildContributions(input({
      keyData: key({ failed: 82, total: 1000, success: 918, finished: 1000 }),
      providerGroups: curGroups,
      previous: previous(prevGroups, key({ failed: 28, total: 1000, success: 972, finished: 1000 })),
    }))

    expect(contributions.failed).toMatchObject({ reason: null, totalDelta: 54, otherDelta: 0 })
    expect(contributions.failed.increases).toEqual([
      { aliasIndex: 1, delta: 60, traffic: 60, rate: 0, rateDelta: 0 },
    ])
    expect(contributions.failed.decreases).toEqual([
      { aliasIndex: 2, delta: -6, traffic: -6, rate: 0, rateDelta: 0 },
    ])
  })

  it("keeps the failure delta but omits split fields when the status filter removes the denominator", () => {
    const prevGroups = [provider("provider_1", 1, { success: 0, failed: 10, total: 10 })]
    const curGroups = [provider("provider_1", 1, { success: 0, failed: 20, total: 20 })]
    const contributions = buildContributions(input({
      canSplitFailures: false,
      keyData: key({ failed: 20, total: 20, success: 0 }),
      providerGroups: curGroups,
      previous: previous(prevGroups, key({ failed: 10, total: 10, success: 0 })),
    }))
    expect(contributions.failedSplitReason).toBe("status_filter")
    expect(contributions.failed).toMatchObject({ reason: null, totalDelta: 10, otherDelta: 0 })
    expect(contributions.failed.increases).toEqual([
      { aliasIndex: 1, delta: 10, traffic: null, rate: null, rateDelta: null },
    ])
  })

  it("attributes a same-traffic failure increase to the provider rate change", () => {
    const prevGroups = [provider("provider_1", 1, { success: 90, failed: 10, total: 100 })]
    const curGroups = [provider("provider_1", 1, { success: 70, failed: 30, total: 100 })]
    const contributions = buildContributions(input({
      keyData: key({ failed: 30 }),
      providerGroups: curGroups,
      previous: previous(prevGroups, key({ failed: 10 })),
    }))
    expect(contributions.failed.increases).toEqual([
      { aliasIndex: 1, delta: 20, traffic: 0, rate: 20, rateDelta: 20 },
    ])
  })

  it("keeps top5 absence and omitted groups in the residual instead of treating them as zero", () => {
    const prevGroups = [
      provider("provider_1", 1, { failed: 10, total: 20, totalTokens: 100, cost: 1 }),
      provider("provider_2", 2, { failed: 5, total: 10, totalTokens: 50, cost: 0.5 }),
    ]
    const curGroups = [
      provider("provider_1", 1, { failed: 15, total: 30, totalTokens: 120, cost: 1.2 }),
      provider("provider_3", 3, { failed: 8, total: 16, totalTokens: 80, cost: 0.8 }),
    ]
    const contributions = buildContributions(input({
      keyData: key({ failed: 23, totalTokens: 200, cost: 2 }),
      providerGroups: curGroups,
      providerGroupsOmitted: 1,
      previous: previous(
        prevGroups,
        key({ failed: 15, totalTokens: 150, cost: 1.5 }),
        { providerGroupsOmitted: 1 }
      ),
    }))

    expect(contributions.unmatchedProviders).toBe(2)
    expect(contributions.omittedProviders).toBe(2)
    expect(contributions.failed).toMatchObject({
      totalDelta: 8, increases: [expect.objectContaining({ aliasIndex: 1, delta: 5 })],
      decreases: [], otherDelta: 3,
    })
    expect(contributions.tokens).toMatchObject({ totalDelta: 50, otherDelta: 30 })
    expect(contributions.cost).toMatchObject({ totalDelta: 0.5, otherDelta: 0.3 })
  })

  it("does not attribute when truncated or previous is not ready", () => {
    const curGroups = [provider("provider_1", 1, { failed: 10 })]
    const prevGroups = [provider("provider_1", 1, { failed: 2 })]
    const truncated = buildContributions(input({
      statsTruncated: true,
      keyData: key({ failed: 10 }),
      providerGroups: curGroups,
      previous: previous(prevGroups, key({ failed: 2 })),
    }))
    expect(truncated.failed).toMatchObject({ reason: "truncated", totalDelta: null, increases: [], decreases: [], otherDelta: null })
    expect(truncated.tokens.reason).toBe("truncated")
    expect(truncated.cost.reason).toBe("truncated")

    const priorTruncated = buildContributions(input({
      keyData: key({ failed: 10 }),
      providerGroups: curGroups,
      previous: previous(prevGroups, key({ failed: 2 }), { truncated: true }),
    }))
    expect(priorTruncated.failed.reason).toBe("truncated")

    const notReady = buildContributions(input({
      keyData: key({ failed: 10 }),
      providerGroups: curGroups,
      previous: previous([], key(), { status: "failed", keyData: null }),
    }))
    expect(notReady.failed.reason).toBe("not_ready")
    expect(notReady.cost.reason).toBe("not_ready")
  })

  it("blocks only cost attribution for mixed or mismatched currencies", () => {
    const curGroups = [
      provider("provider_1", 1, { failed: 10, totalTokens: 20, cost: 2 }),
      provider("provider_2", 2, { failed: 2, totalTokens: 5, cost: 1 }),
    ]
    const prevGroups = [
      provider("provider_1", 1, { failed: 4, totalTokens: 10, cost: 1 }),
      provider("provider_2", 2, { failed: 3, totalTokens: 5, cost: 1 }),
    ]
    const mixed = buildContributions(input({
      keyData: key({ failed: 12, totalTokens: 25, mixedCurrency: true, currency: null, cost: null }),
      providerGroups: curGroups,
      previous: previous(prevGroups, key({ failed: 7, totalTokens: 15 })),
    }))
    expect(mixed.failed.reason).toBeNull()
    expect(mixed.failed.totalDelta).toBe(5)
    expect(mixed.tokens.totalDelta).toBe(10)
    expect(mixed.cost).toMatchObject({ reason: "mixed_currency", totalDelta: null, otherDelta: null })
    expect(mixed.currency).toBeNull()

    const mismatch = buildContributions(input({
      keyData: key({ failed: 12, totalTokens: 25, currency: "USD", cost: 3 }),
      providerGroups: curGroups,
      previous: previous(prevGroups, key({ failed: 7, totalTokens: 15, currency: "CNY", cost: 1 })),
    }))
    expect(mismatch.cost.reason).toBe("currency_mismatch")
    expect(mismatch.failed.reason).toBeNull()
  })
})

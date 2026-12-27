import type { GroupStat, StatsResult } from "@/lib/api"

export function group(name: string, over: Partial<GroupStat> = {}): GroupStat {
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
    p95FirstChunkMs: 3000,
    avgProxyMs: 1500,
    retries: 2,
    cost: 0.12,
    ...over,
  }
}

/** modelProvider 中 model 是请求名，providerModel 中则是上游模型名。
 *  JSON 契约里第一个分量仍叫 model，见 groupByRequestName 的说明。 */
export function jointGroup(model: string, provider: string, over: Partial<GroupStat> = {}): GroupStat {
  return group(`${model} · ${provider}`, { model, provider, ...over })
}

export type StatsOverrides = Partial<Omit<StatsResult, "kpi">> & { kpi?: Partial<StatsResult["kpi"]> }

export function statsFixture({ kpi, ...over }: StatsOverrides = {}): StatsResult {
  return {
    liveInFlight: 0,
    generatedAt: 1_760_000_000_000,
    bucketMs: 30 * 60 * 1000,
    truncated: false,
    range: { from: 1_759_900_000, to: 1_760_000_000 },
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
      ...kpi,
    },
    trend: [],
    byModel: [group("gpt-test")],
    byProvider: [],
    // 联合维度默认留空：它的形状与 byModel 不同（行名是「请求名 · 提供商」），
    // 与其在这里编一份可能被误当成真数据的，不如让要它的用例自己给
    byModelProvider: [],
    byProviderModel: [],
    byKey: [],
    byName: [],
    byUa: [],
    errors: [],
    errorTrend: [],
    latency: {
      firstChunk: { p50: 1, p90: 2, p95: 3, p99: 4, avg: 1.5, max: 5 },
      tps: { p50: 40, p90: 60, p95: 70, p99: 88, avg: 42, max: 88 },
      proxyMs: { p50: 1400, p90: 1800, p95: 2000, p99: 2400, avg: 1500, max: 2500 },
    },
    topTps: [],
    slowest: [],
    recentErrors: [],
    ...over,
  }
}

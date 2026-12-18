import type { AnalyticsFilter, RangePreset } from "@/lib/analytics"
import type { StatsResult } from "@/lib/api"

/**
 * 分析页的查询身份、快照判定与有界缓存。
 *
 * 这些逻辑决定"屏幕上的数字属于哪一次查询"以及"缓存还能不能用"。
 * 它们不涉及排版，但与导出/交接的语义承诺直接相关：条件不匹配的旧数据
 * 不能再被当作当前快照，过期缓存不能无限留在内存里。放在 lib 里便于
 * 用边界用例逐条钉住，页面只负责接线。
 */

/** 结果缓存有效期。慢库上"刚才看过的那一屏"不该因为切走再切回就消失。 */
export const ANALYTICS_CACHE_TTL_MS = 60_000

/** 统计结果缓存的条目上限。按用户意图缓存整份切片，必须设上界防止内存增长。 */
export const ANALYTICS_STATS_CACHE_LIMIT = 8

/** 未加筛选切片只保留选项所需字段，且只缓存最新一个窗口。 */
export const ANALYTICS_UNIVERSE_CACHE_LIMIT = 1

/** 筛选选项只需各维度的分组名，不保留整份未加筛选的结果。 */
export interface FilterUniverseOptions {
  provider: string[]
  model: string[]
  key: string[]
  name: string[]
  ua: string[]
}

export function filterUniverseOptions(stats: StatsResult): FilterUniverseOptions {
  return {
    provider: stats.byProvider.map((g) => g.name),
    model: stats.byModel.map((g) => g.name),
    key: stats.byKey.map((g) => g.name),
    name: stats.byName.map((g) => g.name),
    ua: stats.byUa.map((g) => g.name),
  }
}

export interface AnalyticsScope {
  preset: RangePreset
  customFrom: string
  customTo: string
  granularity: string
}

/**
 * 筛选条件的规范序列化。
 *
 * 各维度的数组先排序：先选 A 再选 B 与先选 B 再选 A 是同一个筛选意图，
 * 若按数组当前顺序拼键会命中不了缓存/把同一查询当成两次身份。
 * 键的顺序固定，避免对象属性插入顺序影响身份。
 */
const FILTER_KEYS: readonly (keyof AnalyticsFilter)[] = [
  "provider",
  "model",
  "key",
  "name",
  "ua",
  "status",
]

export function canonicalFilterKey(filter: AnalyticsFilter): string {
  return JSON.stringify(
    FILTER_KEYS.map((key) => [key, [...filter[key]].sort()])
  )
}

/**
 * 窗口身份：时间范围档位/自定义两端 + 分桶档位。
 *
 * 不含 `now` 算出来的实际时间戳：滚动窗口每次计算都会漂移，把它放进键里
 * 会让缓存永远不命中。时效由缓存 TTL 约束，避免无限复用旧数据。
 */
export function analyticsWindowKey(scope: AnalyticsScope): string {
  const range =
    scope.preset === "custom"
      ? `custom|${scope.customFrom}|${scope.customTo}`
      : scope.preset
  return `${range}|${scope.granularity}`
}

/** 一次取数的完整用户意图身份：窗口身份 + 规范化筛选条件。 */
export function analyticsQueryKey(
  scope: AnalyticsScope,
  filter: AnalyticsFilter
): string {
  return `${analyticsWindowKey(scope)}|${canonicalFilterKey(filter)}`
}

export interface CachedValue<T> {
  value: T
  at: number
}

/**
 * 有界的 TTL + LRU 缓存。
 *
 * - 过期条目在读取/写入时删除，读不到过期值；
 * - 超过条目上限时按最近最少使用淘汰，保证内存不随操作次数增长；
 * - 读取会刷新最近使用顺序（LRU），同一条旧数据被反复使用时不会被误淘汰。
 */
export class TtlLruCache<T> {
  private readonly entries = new Map<string, CachedValue<T>>()
  private readonly maxEntries: number
  private readonly ttlMs: number

  constructor(maxEntries: number, ttlMs: number = ANALYTICS_CACHE_TTL_MS) {
    if (!Number.isInteger(maxEntries) || maxEntries < 1) {
      throw new Error("maxEntries must be a positive integer")
    }
    if (!Number.isFinite(ttlMs) || ttlMs <= 0) {
      throw new Error("ttlMs must be positive")
    }
    this.maxEntries = maxEntries
    this.ttlMs = ttlMs
  }

  get(key: string, now: number = Date.now()): CachedValue<T> | null {
    const entry = this.entries.get(key)
    if (!entry) return null
    if (now - entry.at >= this.ttlMs) {
      this.entries.delete(key)
      return null
    }
    // 刷新最近使用顺序：Map 迭代顺序即 LRU 顺序
    this.entries.delete(key)
    this.entries.set(key, entry)
    return { value: entry.value, at: entry.at }
  }

  set(key: string, value: T, now: number = Date.now()): void {
    this.entries.delete(key)
    this.entries.set(key, { value, at: now })
    this.pruneExpired(now)
    while (this.entries.size > this.maxEntries) {
      const oldest = this.entries.keys().next().value
      if (oldest === undefined) break
      this.entries.delete(oldest)
    }
  }

  clear(): void {
    this.entries.clear()
  }

  get size(): number {
    return this.entries.size
  }

  private pruneExpired(now: number): void {
    for (const [key, entry] of this.entries) {
      if (now - entry.at >= this.ttlMs) this.entries.delete(key)
    }
  }
}

/** 当前加载快照可以交给 Agent 交接组件的最小条件。 */
export interface SnapshotEligibilityInput {
  /** 当前条件对应的查询身份；自定义范围非法时为 null */
  queryKey: string | null
  /** 已成功加载快照的查询身份；尚无数据时为 null */
  loadedQueryKey: string | null
  phase: "loading" | "refreshing" | "idle"
  error: string | null
  canceled: boolean
  hasData: boolean
}

/**
 * 只有成功加载且仍与当前筛选/窗口一致的数据才能作为快照导出。
 *
 * 缓存预览、刷新中、失败/陈旧、取消、非法范围和空切片一律不渲染：
 * 它们要么不是当前条件的数据，要么还没有可核对的结果。
 */
export function canRenderSnapshot(input: SnapshotEligibilityInput): boolean {
  return (
    input.queryKey !== null &&
    input.loadedQueryKey === input.queryKey &&
    input.phase === "idle" &&
    input.error === null &&
    !input.canceled &&
    input.hasData
  )
}

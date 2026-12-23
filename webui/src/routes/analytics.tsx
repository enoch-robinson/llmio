import { PageContainer, PageContent } from "@/components/page"
import { useCallback, useEffect, useMemo, useRef, useState } from "react"
import { Link, useLocation, useNavigate } from "react-router-dom"
import { useTranslation } from "react-i18next"
import { AlertTriangle, ArrowUpRight, Loader2 } from "lucide-react"
import { toast } from "sonner"

import { AgentSnapshot } from "@/components/agent-snapshot"
import { SnapshotHistory } from "@/components/snapshot-history"
import { CostTrendChart, RequestTrendChart, TokenTrendChart } from "@/components/charts/trend-charts"
import { Panel } from "@/components/panel"
import { EmptyState, ErrorState } from "@/components/state-views"
import { Button } from "@/components/ui/button"
import { Skeleton } from "@/components/ui/skeleton"
import { ToggleGroup, ToggleGroupItem } from "@/components/ui/toggle-group"
import { FilterRow, type FilterOption, type FilterOptions, type RangeKey } from "@/routes/analytics-filters"
import { BreakdownView, ErrorsView, LatencyView, ModelsView } from "@/routes/analytics-views"
import {
  activeFilterCount,
  buildStatsQuery,
  customRangeError,
  DEFAULT_MODEL_SORT,
  EMPTY_FILTER,
  fromLocalInput,
  keyFilterOptions,
  nextModelSort,
  presetRange,
  STATUS_VALUES,
  toLocalInput,
  toggleDimensionValue,
  toggleValue,
  VIEWS,
  type AnalyticsFilter,
  type AnalyticsView,
  type DimensionKey,
  type ModelDimension,
  type ModelSort,
  type ModelSortKey,
} from "@/lib/analytics"
import {
  logsFilterForView,
  readAnalysisState,
  toLocalInputSeconds,
} from "@/lib/analysis-navigation"
import {
  ANALYTICS_CACHE_TTL_MS,
  ANALYTICS_STATS_CACHE_LIMIT,
  ANALYTICS_UNIVERSE_CACHE_LIMIT,
  analyticsQueryKey,
  analyticsWindowKey,
  canRenderSnapshot,
  filterUniverseOptions,
  TtlLruCache,
  type FilterUniverseOptions,
} from "@/lib/analytics-snapshot"
import {
  getAuthKeysList,
  getStats,
  getStatsGranularities,
  type AuthKeyItem,
  type StatsResult,
} from "@/lib/api"
import { buildAgentSnapshot } from "@/lib/agent-snapshot"
import { compactNumber, formatCost, formatNumber, formatPercent } from "@/lib/format"
import { getChatgptStatus } from "@/routes/providers/chatgpt-api"

/**
 * 判断一个错误是不是"请求被主动取消"。
 *
 * fetch 被 AbortController 取消时抛的是 `AbortError`。不同运行时给的类型不一样
 * （浏览器是 DOMException，测试环境里往往只是个带 name 的对象），所以只认 name，
 * 不认构造器。
 */
/** 取数的三个可见阶段：首屏（无数据）、刷新（有旧数据）、空闲。 */
type LoadPhase = "loading" | "refreshing" | "idle"

/** 一次成功加载并落屏的结果，连同它对应的查询身份。 */
interface LoadedSnapshot {
  stats: StatsResult
  /** 未加筛选的同窗口选项名，仅用于筛选选项；失败时可为 null */
  universeOptions: FilterUniverseOptions | null
  /** 成功结果对应的完整查询身份（窗口 + 规范化筛选） */
  queryKey: string
}

/** 超过这个秒数才提示"可以先缩小范围"——短请求闪一下提示反而更烦。 */
const slowHintAfterSec = 10

/**
 * 进度条 / 已用时间 / 取消这一组"长时加载"信息，延迟这么久才出现。
 *
 * 绝大多数取数是几百毫秒就回来的：立刻显示再立刻消失，只会让页面闪一下，
 * 反而像出了故障。先给 2 秒宽限，真正慢的请求再显示这些。
 */
const busyDelayMs = 2000

function isAbortError(err: unknown): boolean {
  return (
    typeof err === "object" && err !== null && (err as { name?: string }).name === "AbortError"
  )
}

/** 把请求结果收成可判别联合，让可降级的选项请求失败不炸掉主数据。 */
function settle<T>(
  promise: Promise<T>
): Promise<{ ok: true; value: T } | { ok: false; error: unknown }> {
  return promise.then(
    (value) => ({ ok: true as const, value }),
    (error: unknown) => ({ ok: false as const, error })
  )
}

/**
 * 分析页。
 *
 * 结构上只有两层：**一行筛选，其下全部受它影响**。视图用分段控件切换而不是
 * 并列堆卡——并列堆卡会让人靠滚动找人，而且每张卡看起来都同样重要。
 *
 * 一次筛选 = 一个请求（`/api/metrics/stats` 是单端点、返回整份切片），
 * 因此各视图之间的数字必然吻合，不会出现"趋势图说 100 次、下钻表说 98 次"
 * 这种由多次请求的时间窗漂移造成的假矛盾。
 */
export default function AnalyticsPage() {
  const { t } = useTranslation(["analytics", "common", "home"])
  const navigate = useNavigate()
  const location = useLocation()
  const [initial] = useState(() => readAnalysisState(location.state))

  const [preset, setPreset] = useState<RangeKey>(() => initial ? "custom" : "last_24h")
  /**
   * 自定义范围的起止，`datetime-local` 的本地时间字符串。
   *
   * 与 `preset` 分开存：切回预设再切回自定义时，用户刚填的两端不该丢。
   * 从路由状态初始化时保留秒，不能用只到分钟的 toLocalInput。
   */
  const [customFrom, setCustomFrom] = useState(
    () => initial ? toLocalInputSeconds(initial.range.from) : ""
  )
  const [customTo, setCustomTo] = useState(
    () => initial ? toLocalInputSeconds(initial.range.to) : ""
  )
  const [granularity, setGranularity] = useState(() => initial?.granularity ?? "auto")
  const [granularities, setGranularities] = useState<string[]>([])
  const [filter, setFilter] = useState<AnalyticsFilter>(() => initial?.filter ?? EMPTY_FILTER)
  const [view, setView] = useState<AnalyticsView>(() => initial?.view ?? "trend")
  const [dimension, setDimension] = useState<DimensionKey>("model")
  /**
   * 模型性能表的排序。与 `view` / `dimension` 一样只存在组件内，不进 URL：
   * 这一页的既有做法就是如此（筛选、时间范围也都不进 URL），排序状态再单独
   * 走一套 URL 同步会造出第二种状态机制。代价是刷新后回到默认排序，可接受。
   */
  const [modelSort, setModelSort] = useState<ModelSort>(DEFAULT_MODEL_SORT)
  /**
   * 模型性能表按哪个维度摆行。默认仍是"模型"——与改动前一致，
   * 打开这一页看到的第一眼不该变。
   */
  const [modelDimension, setModelDimension] = useState<ModelDimension>("model")

  /**
   * 最近一次落屏的成功加载结果，与其查询身份绑定。
   *
   * 数字和身份必须一起存：只看 `stats` 无法判断它是不是当前筛选/时间窗的结果，
   * 缓存命中、旧响应晚到、非法范围编辑时都可能把上一份结果错当成当前快照。
   */
  const [snapshot, setSnapshot] = useState<LoadedSnapshot | null>(null)
  const stats = snapshot?.stats ?? null
  const universeOptions = snapshot?.universeOptions ?? null
  const [authKeys, setAuthKeys] = useState<AuthKeyItem[]>([])
  /**
   * 取数的三个阶段。
   *
   * `refreshing` 与 `loading` 分开，是因为它们的**界面表现完全不同**：首屏没有
   * 数据可看，只能给骨架和进度；刷新时旧数据还在，就不该把整页打成空白。
   * 慢库上一次要几十秒，这个区别是"能用"和"看着像卡死"的区别。
   */
  const [phase, setPhase] = useState<LoadPhase>("loading")
  /** 本次取数的起点，用来算已用时间；null 表示没在取数 */
  const [startedAt, setStartedAt] = useState<number | null>(null)
  const [elapsedSec, setElapsedSec] = useState(0)
  /**
   * 用户主动取消了取数。
   *
   * 必须与"查了但没有数据"区分开：取消之后数据压根没取回来，此时说
   * 「所选范围内没有请求」是在撒谎，还会把人引去改时间范围/清筛选——
   * 而真正该做的是重新加载。
   */
  const [canceled, setCanceled] = useState(false)
  /**
   * 这次取数是否已经慢到值得显示"长时加载"那一组信息（进度条/已用时间/取消）。
   *
   * 2 秒内的加载什么都不显示：不闪进度条、也不闪"已用 0 秒"。
   */
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState<string | null>(null)
  /** 仅已连接 ChatGPT 网关时展示入口；查询失败只隐藏入口，不影响分析页。 */
  const [chatgptConnected, setChatgptConnected] = useState(false)

  useEffect(() => {
    let active = true
    const check = async () => {
      try {
        const status = await getChatgptStatus()
        if (active && status?.connected) setChatgptConnected(true)
      } catch {
        // 未连接或接口不可用时保持隐藏
      }
    }
    void check()
    return () => {
      active = false
    }
  }, [])

  const hasFilter = activeFilterCount(filter) > 0
  const customError = preset === "custom" ? customRangeError(customFrom, customTo) : null

  const scope = { preset, customFrom, customTo, granularity }
  // 自定义范围非法时没有可查询的身份：此时旧视图可以保留，但不能再作为快照渲染
  const currentQueryKey = customError ? null : analyticsQueryKey(scope, filter)
  const currentQueryKeyRef = useRef<string | null>(currentQueryKey)
  currentQueryKeyRef.current = currentQueryKey

  /**
   * 已用时间只在取数期间跳动。
   *
   * 慢窗口下"转圈"不提供任何信息，而"已用 12 秒"至少让人知道它还在动、
   * 大概还要一会儿。
   */
  useEffect(() => {
    if (phase === "idle") return
    const t0 = startedAt ?? Date.now()
    setElapsedSec(Math.floor((Date.now() - t0) / 1000))
    const timer = window.setInterval(() => {
      setElapsedSec(Math.floor((Date.now() - t0) / 1000))
    }, 1000)
    return () => window.clearInterval(timer)
  }, [phase, startedAt])

  // 2 秒宽限：绝大多数取数几百毫秒就回来，那一组信息闪一下只会让人以为出了故障
  useEffect(() => {
    if (phase === "idle") {
      setBusy(false)
      return
    }
    const timer = window.setTimeout(() => setBusy(true), busyDelayMs)
    return () => window.clearTimeout(timer)
  }, [phase, startedAt])

  /**
   * 取数用的翻译函数走 ref，不进 `load` 的依赖。
   *
   * `t` 的身份由 i18n 决定，不是"用户换了筛选"。把它写进依赖里，任何一次
   * 语言/命名空间重载都会让 `load` 换新身份、effect 跟着重跑——在慢库上就是
   * 凭空多出一次几十秒的统计请求。历史上那两条相隔 3 秒、参数几乎相同的
   * `/api/metrics/stats` 就是这么来的。
   */
  const tRef = useRef(t)
  tRef.current = t

  /**
   * 在途请求。新的取数一开始就掐掉上一笔。
   *
   * 分析页在慢库上一次要几十秒：不掐的话，用户改完筛选后旧响应会盖掉新结果，
   * 数字看起来"闪一下又变回去"；而且两个几十秒的读事务叠在一起还会一起拖住
   * 写入（回滚日志模式读挡写）。
   */
  const inflight = useRef<AbortController | null>(null)

  /**
   * 结果缓存（stale-while-revalidate），按用户意图身份索引。
   *
   * 键取的是**用户意图**（范围档位 / 自定义两端 / 分桶档位 / 筛选），刻意不带
   * `to=now` 算出来的时间戳——带上它每次键都不一样，缓存永远不会命中。
   * 切回刚看过的范围时先出缓存、再后台刷新：慢库上一次几十秒，这一下能省掉
   * 一次干等。缓存条目数有上限且按 TTL 过期，不会随操作次数无限增长。
   */
  const statsCache = useRef(
    new TtlLruCache<StatsResult>(ANALYTICS_STATS_CACHE_LIMIT)
  )
  /**
   * 未加筛选切片的筛选选项只保留各维度名，且只缓存最新一个窗口。
   *
   * 同一窗口连续切换筛选时不必每次重取；但缓存同样受 TTL 约束，
   * 过期或窗口变化不会被复用，手动刷新也会强制重取。
   */
  const universeCache = useRef(
    new TtlLruCache<FilterUniverseOptions>(ANALYTICS_UNIVERSE_CACHE_LIMIT)
  )
  /**
   * 空闲清理定时器。
   *
   * TTL 只在下次读写时淘汰过期条目，若用户停在当前页不再操作，大结果仍会被
   * 缓存强引用。这里用同一个 timer 在最后一次取数结束 TTL 后一次性清空两个
   * 缓存；有新请求时重置、卸载时清除，不轮询。
   */
  const idleClearTimer = useRef<number | null>(null)
  const clearIdleTimer = useCallback(() => {
    if (idleClearTimer.current !== null) {
      window.clearTimeout(idleClearTimer.current)
      idleClearTimer.current = null
    }
  }, [])
  const scheduleIdleClear = useCallback(() => {
    clearIdleTimer()
    idleClearTimer.current = window.setTimeout(() => {
      idleClearTimer.current = null
      statsCache.current.clear()
      universeCache.current.clear()
    }, ANALYTICS_CACHE_TTL_MS)
  }, [clearIdleTimer])
  /** 有无数据不能进 load 的依赖（否则每次取数回来就重建 load、effect 再跑一遍） */
  const hasDataRef = useRef(false)
  hasDataRef.current = snapshot !== null

  const cancel = useCallback(() => {
    inflight.current?.abort()
    inflight.current = null
    setPhase("idle")
    setStartedAt(null)
    setCanceled(true)
    scheduleIdleClear()
  }, [scheduleIdleClear])

  const load = useCallback(
    async ({ force = false }: { force?: boolean } = {}) => {
      // 自定义范围还没填完或前后颠倒时**不发请求、也不清空**：正在编辑的半截
      // 输入不该把已有视图打成空白。控件旁边已经写明为什么。
      // 每次取数时才读 now：刷新不会沿用上一次的右端
      const span =
        preset === "custom" ? customSpan(customFrom, customTo) : presetRange(preset, new Date())
      if (!span) {
        // 非法输入也要掐掉在途请求：旧响应不能在范围已不可用时晚到落屏
        inflight.current?.abort()
        inflight.current = null
        setPhase("idle")
        setStartedAt(null)
        scheduleIdleClear()
        return
      }

      const windowKey = analyticsWindowKey({
        preset,
        customFrom,
        customTo,
        granularity,
      })
      const queryKey = analyticsQueryKey(
        { preset, customFrom, customTo, granularity },
        filter
      )

      inflight.current?.abort()
      const ac = new AbortController()
      inflight.current = ac
      clearIdleTimer()
      setCanceled(false)
      setError(null)

      // 命中缓存就先上屏，再后台刷新——"看得见旧数据"比"骨架转圈"好得多
      const now = Date.now()
      const hit = statsCache.current.get(queryKey, now)
      const previewUniverse = universeCache.current.get(windowKey, now)
      // 手动刷新强制重取选项切片；平时同窗口且未过期的切片可直接复用
      const reusableUniverse = force ? null : previewUniverse
      if (hit) {
        setSnapshot({
          stats: hit.value,
          universeOptions: previewUniverse?.value ?? null,
          queryKey,
        })
      }

      // 有东西看的时候只做"更新中"，别把整页换成骨架
      setPhase(hasDataRef.current || hit ? "refreshing" : "loading")
      setStartedAt(Date.now())
      const finishMain = (
        data: StatsResult,
        options: FilterUniverseOptions | null
      ) => {
        statsCache.current.set(queryKey, data, Date.now())
        setSnapshot({ stats: data, universeOptions: options, queryKey })
        setError(null)
        // 主数据已可用：立刻解除刷新态，选项迟到不应继续挡住图表与交接
        setPhase("idle")
        setStartedAt(null)
      }
      try {
        const filtered = buildStatsQuery({ ...span, granularity, filter })
        if (!hasFilter) {
          const data = await getStats(filtered, ac.signal)
          // 被取代的那一笔直接丢弃：它的数据对应的是一个已经不成立的筛选/窗口
          if (ac.signal.aborted || currentQueryKeyRef.current !== queryKey) {
            ac.abort()
            return
          }
          const options = filterUniverseOptions(data)
          // 无筛选的整份切片本身就是同一窗口的 universe，可供后续筛选复用
          universeCache.current.set(windowKey, options, Date.now())
          finishMain(data, options)
          return
        }

        const rangeOnly = buildStatsQuery({ ...span, granularity, filter: EMPTY_FILTER })
        const dataOutcomePromise = settle(getStats(filtered, ac.signal))
        const baseOutcomePromise = reusableUniverse
          ? Promise.resolve({ ok: true as const, value: reusableUniverse.value })
          : settle(getStats(rangeOnly, ac.signal).then(filterUniverseOptions))
        const dataOutcome = await dataOutcomePromise
        if (ac.signal.aborted || currentQueryKeyRef.current !== queryKey) {
          ac.abort()
          return
        }
        if (!dataOutcome.ok) throw dataOutcome.error

        // 主数据一到就提交并解除刷新态；选项切片可以更慢，不应阻塞图表与交接
        finishMain(
          dataOutcome.value,
          reusableUniverse?.value ?? previewUniverse?.value ?? null
        )

        // 同一请求内等选项切片：迟到只补全选项字段，不改变主结果身份
        const baseOutcome = await baseOutcomePromise
        if (ac.signal.aborted || currentQueryKeyRef.current !== queryKey) {
          ac.abort()
          return
        }
        if (baseOutcome.ok && !reusableUniverse) {
          const options = baseOutcome.value
          // 只有真正发出去取回来的切片才刷新缓存时间；复用不延长 TTL
          universeCache.current.set(windowKey, options, Date.now())
          setSnapshot((prev) =>
            prev && prev.queryKey === queryKey
              ? { ...prev, universeOptions: options }
              : prev
          )
        }
        // 选项失败只降级：不设 error、不退回旧窗口数据，主数据与错误态不变
      } catch (err) {
        // 主动取消不是失败：既不置错误态，也不弹提示
        if (ac.signal.aborted || isAbortError(err)) return
        if (currentQueryKeyRef.current !== queryKey) {
          ac.abort()
          return
        }
        const message = err instanceof Error ? err.message : String(err)
        setError(message)
        toast.error(tRef.current("analytics:load_failed", { message }))
        setPhase("idle")
        setStartedAt(null)
        // 主数据失败时不需要等选项切片，顺手取消它
        ac.abort()
      } finally {
        // 只有"还是我这一笔"才回收：否则会把后来那笔或已取消的状态改掉
        if (inflight.current === ac) {
          inflight.current = null
          scheduleIdleClear()
        }
      }
    },
    [
      preset,
      customFrom,
      customTo,
      granularity,
      filter,
      hasFilter,
      clearIdleTimer,
      scheduleIdleClear,
    ]
  )

  useEffect(() => {
    void load()
  }, [load])

  // 离开页面时掐掉在途请求并清除空闲缓存定时器
  useEffect(
    () => () => {
      inflight.current?.abort()
      inflight.current = null
      clearIdleTimer()
    },
    [clearIdleTimer]
  )

  // 档位列表来自服务端（`service.BucketGranularities` 是档位的唯一真相来源）。
  // 拿不到时**不退回本地写死的一份**——那会造出第二份真相来源，在服务端改档位后
  // 前端会安静地继续提供已经不存在的档位。此时控件不显示，auto 仍然可用。
  useEffect(() => {
    let active = true
    getStatsGranularities()
      .then((list) => {
        if (active) setGranularities(list ?? [])
      })
      .catch(() => {
        if (active) setGranularities([])
      })
    return () => {
      active = false
    }
  }, [])

  // 密钥筛选传的是 id，而分组结果里只有展示名，因此需要一次名字→id 的对齐。
  // 拿不到就不提供选项（见 lib 里 keyFilterOptions 的说明）。
  useEffect(() => {
    let active = true
    getAuthKeysList()
      .then((list) => {
        if (active) setAuthKeys(list ?? [])
      })
      .catch(() => {
        if (active) setAuthKeys([])
      })
    return () => {
      active = false
    }
  }, [])

  const options: FilterOptions = useMemo(() => {
    const src = universeOptions ?? (stats ? filterUniverseOptions(stats) : null)
    const opts = (values: string[]): FilterOption[] =>
      values.map((v) => ({ value: v, label: v }))
    return {
      provider: opts(src ? src.provider : []),
      model: opts(src ? src.model : []),
      key: src ? keyFilterOptions(src.key.map((name) => ({ name })), authKeys) : [],
      name: opts(src ? src.name : []),
      ua: opts(src ? src.ua : []),
      status: STATUS_VALUES.map((s) => ({ value: s, label: t(`common:status.${s}` as never) })),
    }
  }, [universeOptions, stats, authKeys, t])

  const handleToggle = useCallback(
    (field: keyof AnalyticsFilter, value: string) => {
      setFilter((f) => ({ ...f, [field]: toggleValue(f[field], value) }))
    },
    []
  )

  const handleDrill = useCallback((dim: DimensionKey, value: string) => {
    setFilter((f) => toggleDimensionValue(f, dim, value))
  }, [])

  /** 点表头：同列翻转方向，换列从降序起步（判定在 lib 里，可单测）。 */
  const handleModelSort = useCallback((key: ModelSortKey) => {
    setModelSort((s) => nextModelSort(s, key))
  }, [])

  /**
   * 切到自定义时用**当前预设的窗口**预填两端。
   *
   * 不预填（留两个空框）会让人先面对一个空状态再从头填；预填之后往往只需要
   * 改一端。两头都空时给"近 24 小时"当起点。
   */
  const handlePreset = useCallback(
    (p: RangeKey) => {
      if (p === "custom" && preset !== "custom") {
        // 这里的 preset 已被窄化掉 custom，因此直接当预填的起点
        const r = presetRange(preset, new Date())
        setCustomFrom(toLocalInput(r.from))
        setCustomTo(toLocalInput(r.to))
      }
      setPreset(p)
    },
    [preset]
  )

  const hasData = (stats?.kpi.total ?? 0) > 0
  // FilterRow 的按钮/禁用态沿用原来的"是否在取数"语义
  const loading = phase !== "idle"
  const slow = loading && elapsedSec >= slowHintAfterSec
  const rangeLabel =
    preset === "custom" ? t("analytics:range.custom") : t(`analytics:range.${preset}` as never)

  // 刷新失败但旧结果仍属于当前条件：保留旧图并注明过期，可重试；
  // 换了条件后失败则没有可展示的当前结果，仍走整页错误态
  const staleError =
    error !== null &&
    currentQueryKey !== null &&
    snapshot !== null &&
    snapshot.queryKey === currentQueryKey
      ? error
      : null
  const blockingError =
    error !== null &&
    staleError === null &&
    (snapshot === null || currentQueryKey !== null)
  const snapshotReady = canRenderSnapshot({
    queryKey: currentQueryKey,
    loadedQueryKey: snapshot?.queryKey ?? null,
    phase,
    error,
    canceled,
    hasData,
  })

  // 空切片仍可本地对比历史快照：沿用同一套过期/失败/非法区间守卫，只放开 hasData。
  const historyReady = canRenderSnapshot({
    queryKey: currentQueryKey,
    loadedQueryKey: snapshot?.queryKey ?? null,
    phase,
    error,
    canceled,
    hasData: true,
  })
  const historyData = useMemo(
    () => historyReady && !hasData && stats ? buildAgentSnapshot({ stats, filter, view }) : null,
    [historyReady, hasData, stats, filter, view]
  )
  const analysisForHistory = useMemo(() => {
    if (!snapshotReady || !stats) return null
    return {
      range: { from: stats.range.from, to: stats.range.to },
      filter,
      view,
      granularity,
    }
  }, [snapshotReady, stats, filter, view, granularity])
  const analysisHistoryKey = useMemo(
    () => analysisForHistory ? JSON.stringify(analysisForHistory) : "",
    [analysisForHistory]
  )
  const syncedHistoryKey = useRef<string | null>(null)
  useEffect(() => {
    if (!analysisForHistory || syncedHistoryKey.current === analysisHistoryKey) return
    syncedHistoryKey.current = analysisHistoryKey
    navigate(location.pathname, { replace: true, state: { analysis: analysisForHistory } })
  }, [analysisForHistory, analysisHistoryKey, location.pathname, navigate])

  // 错误视图若与已有状态筛选冲突只阻止跳转；跳转状态始终保留原筛选，
  // 仅错误日志在请求处固定为 error，回到分析页后筛选不被改写。
  const logsConflict = logsFilterForView(filter, view) === null
  const goLogs = () => {
    if (!analysisForHistory || logsConflict) return
    navigate("/logs", { state: { analysis: analysisForHistory } })
  }

  return (
    <PageContainer>
      <FilterRow
        preset={preset}
        onPreset={handlePreset}
        granularities={granularities}
        granularity={granularity}
        onGranularity={setGranularity}
        customFrom={customFrom}
        customTo={customTo}
        customError={customError}
        onCustomFrom={setCustomFrom}
        onCustomTo={setCustomTo}
        filter={filter}
        options={options}
        onToggle={handleToggle}
        onClear={() => setFilter(EMPTY_FILTER)}
        onRefresh={() => void load({ force: true })}
        loading={loading}
      />

      {chatgptConnected && (
        <div className="flex shrink-0 justify-end">
          <Button
            type="button"
            variant="outline"
            size="sm"
            className="h-7 gap-1 px-2 text-xs"
            asChild
          >
            <Link to="/analytics/chatgpt">
              <ArrowUpRight className="size-3.5" aria-hidden="true" />
              <span>{t("analytics:chatgpt.entry")}</span>
            </Link>
          </Button>
        </div>
      )}

      {/* 刷新时旧数据还在：慢过 2 秒才给细进度条 + 已用时间 + 取消，而不是把整页换成骨架。
          快请求什么都不显示，免得闪一下 */}
      {phase === "refreshing" && busy && (
        <div
          className="flex flex-wrap items-center gap-2 text-xs text-muted-foreground"
          role="status"
          aria-live="polite"
        >
          <div className="h-0.5 min-w-16 flex-1 animate-pulse rounded bg-primary/40" />
          <span>{t("analytics:refreshing", { seconds: elapsedSec })}</span>
          <Button size="sm" variant="ghost" className="h-6 px-2 text-xs" onClick={cancel}>
            {t("analytics:cancel")}
          </Button>
        </div>
      )}

      {/* 慢窗口的出口：与其让人干等，不如给一个"先看 24 小时"的按钮 */}
      {slow && preset !== "last_24h" && (
        <div className="flex flex-wrap items-center gap-2 rounded-md border border-border bg-accent/40 px-3 py-2 text-sm">
          <span>{t("analytics:slow_hint", { range: rangeLabel, seconds: elapsedSec })}</span>
          <Button
            size="sm"
            variant="outline"
            className="h-7"
            onClick={() => handlePreset("last_24h")}
          >
            {t("analytics:view_last_24h")}
          </Button>
        </div>
      )}

      {stats?.truncated && (
        <div className="flex items-start gap-2 rounded-md border border-border bg-accent/40 px-3 py-2 text-sm">
          <AlertTriangle className="mt-0.5 size-4 shrink-0 text-status-warning-ink" aria-hidden="true" />
          <span>{t("analytics:truncated_warning")}</span>
        </div>
      )}

      {staleError !== null && (
        <div
          className="flex flex-wrap items-center gap-2 rounded-md border border-border bg-accent/40 px-3 py-2 text-sm"
          role="status"
        >
          <AlertTriangle className="mt-0.5 size-4 shrink-0 text-status-warning-ink" aria-hidden="true" />
          <span className="min-w-0 flex-1">
            {t("analytics:stale_warning", { message: staleError })}
          </span>
          <Button
            size="sm"
            variant="outline"
            className="h-7"
            onClick={() => void load()}
          >
            {t("analytics:retry")}
          </Button>
        </div>
      )}

      {/* 视图切换器在内容之上、筛选行之下：它换的是"看哪一面"，
          不改变切片，因此不属于筛选行 */}
      {hasData && !blockingError && (
        <ToggleGroup
          type="single"
          variant="outline"
          value={view}
          onValueChange={(v) => {
            if (v) setView(v as AnalyticsView)
          }}
          aria-label={t("analytics:views.label")}
          // 四项在窄屏上等分整行，因此这里要允许换行：等分（flex-1）会把
          // 每项压到文字的 min-content 之下，只有换行才收得住
          className="w-full flex-wrap sm:w-fit"
        >
          {VIEWS.map((v) => (
            <ToggleGroupItem key={v} value={v} size="sm" className="flex-1 sm:flex-none">
              {t(`analytics:views.${v}` as never)}
            </ToggleGroupItem>
          ))}
        </ToggleGroup>
      )}

      {/* 页面自己拥有滚动区：外壳不再滚（见 index.css 的说明），
          否则右边缘会出现两条并排的滚动条 */}
      <PageContent>
        {snapshotReady && stats && (
          <div className="mb-3 grid min-w-0 gap-1.5">
            <div className="flex flex-wrap items-center justify-end gap-2">
              {logsConflict && (
                <span className="text-[11px] text-status-warning-ink">
                  {t("home:view_logs_blocked")}
                </span>
              )}
              <Button
                type="button"
                variant="outline"
                size="sm"
                className="h-7 gap-1 px-2 text-xs"
                disabled={logsConflict}
                title={logsConflict ? t("home:view_logs_blocked") : undefined}
                aria-label={t("home:view_logs")}
                onClick={goLogs}
              >
                <ArrowUpRight className="size-3.5" aria-hidden="true" />
                <span>{t("home:view_logs")}</span>
              </Button>
            </div>
            <AgentSnapshot stats={stats} filter={filter} view={view} />
          </div>
        )}
        {blockingError ? (
          <ErrorState
            title={t("analytics:empty.error_title")}
            message={error ?? ""}
            retryLabel={t("analytics:retry")}
            onRetry={() => void load()}
          />
        ) : loading && !stats ? (
          // 骨架对读屏用户等于空白，因此这里显式声明"正在加载"：
          // 否则加载态与"没有数据"在无障碍树上无法区分
          <div className="space-y-3" role="status" aria-busy="true">
            <span className="sr-only">{t("analytics:loading")}</span>
            {/* 骨架立刻有（否则页面是空的），但"已用时间 + 取消"要慢过 2 秒才出现 */}
            {busy && (
              <div className="flex flex-wrap items-center gap-3">
                <Loader2 className="size-4 shrink-0 animate-spin text-muted-foreground" aria-hidden="true" />
                <span className="text-sm text-muted-foreground">
                  {t("analytics:loading_window", { range: rangeLabel, seconds: elapsedSec })}
                </span>
                <Button size="sm" variant="ghost" className="h-7 px-2 text-xs" onClick={cancel}>
                  {t("analytics:cancel")}
                </Button>
              </div>
            )}
            <div className="h-16 animate-pulse rounded-lg bg-muted" />
            <Skeleton className="h-56 w-full" />
          </div>
        ) : !hasData && canceled ? (
          // 取消 ≠ 空。数据没取回来时不能宣称"范围内没有请求"，
          // 那样会把用户引去改时间范围/清筛选，而真正该做的是重新加载
          <div className="flex flex-col items-center gap-3 rounded-lg border border-border px-4 py-12 text-center">
            <p className="text-sm font-medium">{t("analytics:canceled.title")}</p>
            <p className="text-xs text-muted-foreground">{t("analytics:canceled.hint")}</p>
            <Button size="sm" variant="outline" onClick={() => void load()}>
              {t("analytics:retry")}
            </Button>
          </div>
        ) : !hasData ? (
          <div className="grid min-w-0 gap-3">
            <EmptyState title={t("analytics:empty.title")} hint={t("analytics:empty.hint")} />
            {historyData && <SnapshotHistory data={historyData} />}
          </div>
        ) : (
          <div className="space-y-3 pb-1">
            {view === "trend" && <TrendView stats={stats!} />}
            {view === "breakdown" && (
              <BreakdownView
                stats={stats!}
                dimension={dimension}
                onDimension={setDimension}
                filter={filter}
                onToggleValue={handleDrill}
              />
            )}
            {view === "latency" && <LatencyView stats={stats!} />}
            {view === "errors" && <ErrorsView stats={stats!} />}
            {view === "models" && (
              <ModelsView
                stats={stats!}
                sort={modelSort}
                onSort={handleModelSort}
                dimension={modelDimension}
                onDimension={setModelDimension}
              />
            )}
          </div>
        )}
      </PageContent>
    </PageContainer>
  )
}

/**
 * 趋势视图。
 *
 * 三张图而不是一张双轴图：请求数与 Token 量级差着几个数量级，双轴会把
 * 缩放对齐关系变成任意的，从而凭空造出数据里不存在的相关性。成本同理独立。
 *
 * 图与读数并列而不是只给图：读者问的第一个问题往往是"一共多少"，
 * 而这个数字在图里读不出来（要加起来）。
 */
function TrendView({ stats }: { stats: StatsResult }) {
  const { t } = useTranslation("analytics")
  const k = stats.kpi
  // 缓存命中率的分母是输入 Token；分母为 0 时不是 0%，而是不适用
  const cacheHit = k.promptTokens > 0 ? formatPercent(k.cacheHitRate) : "—"
  return (
    <>
      <Panel
        title={t("trend.requests")}
        note={t("trend.requests_note", {
          total: formatNumber(k.total),
          success: formatNumber(k.success),
          error: formatNumber(k.failed),
          running: formatNumber(k.running),
        })}
      >
        <RequestTrendChart data={stats.trend} />
      </Panel>

      {/* 缓存命中率写在 Token 图上而不是 KPI 行里：它的分母是输入 Token，
          挨着输入/输出读数才读得懂 */}
      <Panel
        title={t("trend.tokens")}
        note={`${t("trend.tokens_note", {
          prompt: compactNumber(k.promptTokens),
          completion: compactNumber(k.completionTokens),
          cached: compactNumber(k.cachedTokens),
        })} · ${cacheHit}`}
      >
        <TokenTrendChart data={stats.trend} />
      </Panel>

      {/* 点下钻任一分组名后本视图随同一筛选重取——成本趋势因此天然支持
          按模型/提供商/Key/请求名/UA 切片，不需要给每个分组单独开趋势接口。
          混币时各币种金额不可相加，cost 只是占位值：隐藏图表与合计，只留提示 */}
      {k.mixedCurrency ? (
        <div className="flex items-start gap-2 rounded-md border border-status-warning/40 bg-status-warning/5 px-3 py-2 text-sm">
          <AlertTriangle className="mt-0.5 size-4 shrink-0 text-status-warning-ink" aria-hidden="true" />
          <span className="text-status-warning-ink">{t("trend.cost_mixed")}</span>
        </div>
      ) : (
        <Panel
          title={t("trend.cost")}
          note={`${t("trend.cost_note")} · ${formatCost(k.cost, k.currency)}`}
        >
          <CostTrendChart data={stats.trend} currency={k.currency} />
        </Panel>
      )}
    </>
  )
}

/** 自定义范围 → 查询用的 unix 秒。不可用时返回 null（合法性只由 `customRangeError` 判定）。 */
function customSpan(from: string, to: string): { from: number; to: number } | null {
  if (customRangeError(from, to)) return null
  const a = fromLocalInput(from)
  const b = fromLocalInput(to)
  if (a === null || b === null) return null // 已由 customRangeError 排除，这里只为收窄类型
  return { from: a, to: b }
}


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

  DEFAULT_MODEL_SORT,
  EMPTY_FILTER,

  keyFilterOptions,
  nextModelSort,
  parseCustomRange,
  presetRange,
  STATUS_VALUES,
  toLocalInput,
  toggleFilterValue,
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
  type AnalyticsScope,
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

/**
 * 判断一个错误是不是"请求被主动取消"。
 *
 * fetch 被 AbortController 取消时抛的是 `AbortError`。不同运行时给的类型不一样
 * （浏览器是 DOMException，测试环境里往往只是个带 name 的对象），所以只认 name，
 * 不认构造器。
 */
function isAbortError(err: unknown): boolean {
  return (
    typeof err === "object" && err !== null && (err as { name?: string }).name === "AbortError"
  )
}

interface RequestState {
  startedAt: number | null
  canceled: boolean
  error: string | null
}

const idle: RequestState = { startedAt: null, canceled: false, error: null }

function useAnalyticsStats(scope: AnalyticsScope, filter: AnalyticsFilter) {
  const { t } = useTranslation("analytics")
  const tRef = useRef(t)
  tRef.current = t
  const { preset, customFrom, customTo, granularity } = scope
  const custom = useMemo(
    () => preset === "custom" ? parseCustomRange(customFrom, customTo) : null,
    [preset, customFrom, customTo]
  )
  const customError = custom?.error ?? null
  const windowKey = analyticsWindowKey(scope)
  const queryKey = customError ? null : analyticsQueryKey(scope, filter)
  const currentKey = useRef(queryKey)
  currentKey.current = queryKey

  const [snapshot, setSnapshot] = useState<LoadedSnapshot | null>(null)
  const [request, setRequest] = useState<RequestState>(() => ({ ...idle, startedAt: Date.now() }))
  const { startedAt, canceled, error } = request
  const loading = startedAt !== null
  const phase = !loading ? "idle" : snapshot ? "refreshing" : "loading"
  const [elapsedSec, setElapsedSec] = useState(0)
  const [busy, setBusy] = useState(false)

  useEffect(() => {
    if (startedAt === null) {
      setBusy(false)
      return
    }
    const tick = () => setElapsedSec(Math.floor((Date.now() - startedAt) / 1000))
    tick()
    const clock = window.setInterval(tick, 1000)
    const delay = window.setTimeout(() => setBusy(true), busyDelayMs)
    return () => {
      window.clearInterval(clock)
      window.clearTimeout(delay)
    }
  }, [startedAt, phase])

  const inflight = useRef<AbortController | null>(null)
  const [statsCache] = useState(() => new TtlLruCache<StatsResult>(ANALYTICS_STATS_CACHE_LIMIT))
  const [universeCache] = useState(() => new TtlLruCache<FilterUniverseOptions>(ANALYTICS_UNIVERSE_CACHE_LIMIT))
  const idleTimer = useRef<number>(undefined)
  const finish = useCallback(() => {
    inflight.current = null
    window.clearTimeout(idleTimer.current)
    idleTimer.current = window.setTimeout(() => {
      statsCache.clear()
      universeCache.clear()
    }, ANALYTICS_CACHE_TTL_MS)
  }, [statsCache, universeCache])

  const cancel = () => {
    inflight.current?.abort()
    setRequest({ ...idle, canceled: true })
    finish()
  }

  const load = useCallback(async (force = false) => {
    inflight.current?.abort()
    const span = preset === "custom" ? custom?.span : presetRange(preset, new Date())
    if (!span || queryKey === null) {
      setRequest((prev) => ({ ...prev, startedAt: null }))
      finish()
      return
    }

    const ac = new AbortController()
    inflight.current = ac
    const isCurrent = () => {
      if (currentKey.current !== queryKey) ac.abort()
      return !ac.signal.aborted
    }
    window.clearTimeout(idleTimer.current)
    const now = Date.now()

    const cached = statsCache.get(queryKey, now)
    const preview = universeCache.get(windowKey, now)?.value ?? null
    if (cached) setSnapshot({ stats: cached.value, universeOptions: preview, queryKey })
    setRequest({ ...idle, startedAt: now })


    const fetchStats = (filter: AnalyticsFilter) =>
      getStats(buildStatsQuery({ ...span, granularity, filter }), ac.signal)
    const filtered = activeFilterCount(filter) > 0
    try {
      const main = fetchStats(filter)
      const options = filtered && (force || !preview)
        ? fetchStats(EMPTY_FILTER).then(filterUniverseOptions).catch(() => null)
        : null
      const stats = await main
      if (!isCurrent()) return

      let universeOptions = preview
      if (!filtered) {
        universeOptions = filterUniverseOptions(stats)
        universeCache.set(windowKey, universeOptions)
      }
      statsCache.set(queryKey, stats)
      setSnapshot({ stats, universeOptions, queryKey })
      setRequest(idle)

      if (!options) return
      const fresh = await options
      if (!isCurrent() || !fresh) return
      universeCache.set(windowKey, fresh)
      setSnapshot({ stats, universeOptions: fresh, queryKey })
    } catch (err) {
      if (!isCurrent() || isAbortError(err)) return
      const message = err instanceof Error ? err.message : String(err)
      setRequest({ ...idle, error: message })
      toast.error(tRef.current("load_failed", { message }))
      ac.abort()
    } finally {
      if (inflight.current === ac) finish()
    }
  }, [preset, custom, granularity, windowKey, queryKey, filter, statsCache, universeCache, finish])

  useEffect(() => {
    void load()
    return () => {
      inflight.current?.abort()
      inflight.current = null
      window.clearTimeout(idleTimer.current)
    }
  }, [load])

  const loadedQueryKey = snapshot?.queryKey ?? null
  const staleError = queryKey !== null && loadedQueryKey === queryKey ? error : null
  const blockingError = error !== null && staleError === null && (!snapshot || queryKey !== null)
  const historyReady = canRenderSnapshot({
    queryKey,
    loadedQueryKey,
    phase,
    error,
    canceled,
    hasData: true,
  })
  return {
    snapshot, customError, loading, busy, elapsedSec, canceled, error,
    staleError, blockingError, historyReady, load, cancel,
  }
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

  const [scope, setScope] = useState<AnalyticsScope>(() => ({
    preset: initial ? "custom" : "last_24h",
    customFrom: initial ? toLocalInputSeconds(initial.range.from) : "",
    customTo: initial ? toLocalInputSeconds(initial.range.to) : "",
    granularity: initial?.granularity ?? "auto",
  }))
  const { preset, granularity } = scope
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

  const [authKeys, setAuthKeys] = useState<AuthKeyItem[]>([])
  /** 仅已连接 ChatGPT 网关时展示入口；查询失败只隐藏入口，不影响分析页。 */
  const [chatgptConnected, setChatgptConnected] = useState(false)

  useEffect(() => {
    let active = true
    const check = async () => {
      try {
        const status = await getChatgptStatus()
        if (active && status?.connected) setChatgptConnected(true)
      } catch {
        return
      }
    }
    void check()
    return () => {
      active = false
    }
  }, [])

  const {
    snapshot, customError, loading, busy, elapsedSec, canceled, error,
    staleError, blockingError, historyReady, load, cancel,
  } = useAnalyticsStats(scope, filter)
  const stats = snapshot?.stats ?? null
  const universeOptions = snapshot?.universeOptions ?? null

  useEffect(() => {
    let active = true
    function loadOptions<T>(request: Promise<T[]>, setOptions: (options: T[]) => void) {
      void request.catch(() => []).then((list) => {
        if (active) setOptions(list ?? [])
      })
    }

    // 档位列表来自服务端（`service.BucketGranularities` 是档位的唯一真相来源）。
    // 拿不到时**不退回本地写死的一份**——那会造出第二份真相来源，在服务端改档位后
    // 前端会安静地继续提供已经不存在的档位。此时控件不显示，auto 仍然可用。
    loadOptions(getStatsGranularities(), setGranularities)
    // 密钥筛选传的是 id，而分组结果里只有展示名，因此需要一次名字→id 的对齐。
    // 拿不到就不提供选项（见 lib 里 keyFilterOptions 的说明）。
    loadOptions(getAuthKeysList(), setAuthKeys)
    return () => {
      active = false
    }
  }, [])

  const options: FilterOptions = useMemo(() => {
    const src = universeOptions ?? (stats ? filterUniverseOptions(stats) : null)
    const opts = (values: string[] = []): FilterOption[] =>
      values.map((v) => ({ value: v, label: v }))
    return {
      provider: opts(src?.provider),
      model: opts(src?.model),
      key: src ? keyFilterOptions(src.key.map((name) => ({ name })), authKeys) : [],
      name: opts(src?.name),
      ua: opts(src?.ua),
      status: STATUS_VALUES.map((s) => ({ value: s, label: t(`common:status.${s}` as never) })),
    }
  }, [universeOptions, stats, authKeys, t])

  const handleToggle = (field: keyof AnalyticsFilter, value: string) => {
    setFilter((f) => toggleFilterValue(f, field, value))
  }

  /** 点表头：同列翻转方向，换列从降序起步（判定在 lib 里，可单测）。 */
  const handleModelSort = (key: ModelSortKey) => {
    setModelSort((s) => nextModelSort(s, key))
  }

  const handlePreset = (next: RangeKey) => {
    if (next === preset) return
    if (next === "custom" && preset !== "custom") {
      const range = presetRange(preset, new Date())
      setScope({
        ...scope,
        preset: next,
        customFrom: toLocalInput(range.from),
        customTo: toLocalInput(range.to),
      })
    } else {
      setScope({ ...scope, preset: next })
    }
  }

  const hasData = stats !== null && stats.kpi.total > 0
  const slow = loading && elapsedSec >= slowHintAfterSec
  const rangeLabel = t(`analytics:range.${preset}`)
  const snapshotReady = historyReady && hasData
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
  const syncedHistoryKey = useRef<string | null>(null)
  useEffect(() => {
    if (!analysisForHistory) return
    const key = JSON.stringify(analysisForHistory)
    if (syncedHistoryKey.current === key) return
    syncedHistoryKey.current = key
    navigate(location.pathname, { replace: true, state: { analysis: analysisForHistory } })
  }, [analysisForHistory, location.pathname, navigate])

  // 错误视图若与已有状态筛选冲突只阻止跳转；跳转状态始终保留原筛选，
  // 仅错误日志在请求处固定为 error，回到分析页后筛选不被改写。
  const logsConflict = logsFilterForView(filter, view) === null
  const goLogs = () => {
    if (!analysisForHistory || logsConflict) return
    navigate("/logs", { state: { analysis: analysisForHistory } })
  }

  const cancelButton = (
    <Button size="sm" variant="ghost" className="px-2.25 text-xs" onClick={cancel}>
      {t("analytics:cancel")}
    </Button>
  )

  return (
    <PageContainer>
      <FilterRow
        {...scope}
        onPreset={handlePreset}
        granularities={granularities}
        onGranularity={(granularity) => setScope({ ...scope, granularity })}
        customError={customError}
        onCustomFrom={(customFrom) => setScope({ ...scope, customFrom })}
        onCustomTo={(customTo) => setScope({ ...scope, customTo })}
        filter={filter}
        options={options}
        onToggle={handleToggle}
        onClear={() => setFilter(EMPTY_FILTER)}
        onRefresh={() => void load(true)}
        loading={loading}
      />

      {chatgptConnected && (
        <div className="flex shrink-0 justify-end">
          <Button
            type="button"
            variant="outline"
            size="sm"
            className="gap-1.5 px-2.25 text-xs"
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
      {loading && stats && busy && (
        <div
          className="flex flex-wrap items-center gap-1.5 text-xs text-muted-foreground"
          role="status"
          aria-live="polite"
        >
          <div className="h-0.5 min-w-16 flex-1 animate-pulse rounded bg-primary/40" />
          <span>{t("analytics:refreshing", { seconds: elapsedSec })}</span>
          {cancelButton}
        </div>
      )}

      {/* 慢窗口的出口：与其让人干等，不如给一个"先看 24 小时"的按钮 */}
      {slow && preset !== "last_24h" && (
        <div className="inset-surface flex flex-wrap items-center gap-1.5 rounded-md border border-border bg-accent/40 p-3 text-sm">
          <span>{t("analytics:slow_hint", { range: rangeLabel, seconds: elapsedSec })}</span>
          <Button
            size="sm"
            variant="outline"
            onClick={() => handlePreset("last_24h")}
          >
            {t("analytics:view_last_24h")}
          </Button>
        </div>
      )}

      {stats?.truncated && (
        <div className="inset-surface flex items-start gap-1.5 rounded-md border border-border bg-accent/40 p-3 text-sm">
          <AlertTriangle className="mt-0.5 size-4 shrink-0 text-status-warning-ink" aria-hidden="true" />
          <span>{t("analytics:truncated_warning")}</span>
        </div>
      )}

      {staleError !== null && (
        <div
          className="inset-surface flex flex-wrap items-center gap-1.5 rounded-md border border-border bg-accent/40 p-3 text-sm"
          role="status"
        >
          <AlertTriangle className="mt-0.5 size-4 shrink-0 text-status-warning-ink" aria-hidden="true" />
          <span className="min-w-0 flex-1">
            {t("analytics:stale_warning", { message: staleError })}
          </span>
          <Button
            size="sm"
            variant="outline"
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
            <div className="flex flex-wrap items-center justify-end gap-1.5">
              {logsConflict && (
                <span className="text-[11px] text-status-warning-ink">
                  {t("home:view_logs_blocked")}
                </span>
              )}
              <Button
                type="button"
                variant="outline"
                size="sm"
                className="gap-1.5 px-2.25 text-xs"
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
                {cancelButton}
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
            {view === "trend" && <TrendView stats={stats} />}
            {view === "breakdown" && (
              <BreakdownView
                stats={stats}
                dimension={dimension}
                onDimension={setDimension}
                filter={filter}
                onToggleValue={handleToggle}
              />
            )}
            {view === "latency" && <LatencyView stats={stats} />}
            {view === "errors" && <ErrorsView stats={stats} />}
            {view === "models" && (
              <ModelsView
                stats={stats}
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
        <div className="inset-surface flex items-start gap-1.5 rounded-md border border-status-warning/40 bg-status-warning/5 p-3 text-sm">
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

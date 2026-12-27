import { PageContainer, PageHeader, PageContent } from "@/components/page"
import { useCallback, useEffect, useRef, useState } from "react"
import { useTranslation } from "react-i18next"
import { Link } from "react-router-dom"
import { AlertTriangle, ArrowUpRight, RefreshCw } from "lucide-react"

import { CostTrendChart, FirstChunkHistogram, RequestTrendChart, TokenTrendChart } from "@/components/charts/trend-charts"
import { LogDetailSheet } from "@/components/log-detail-sheet"
import { RefreshSelect } from "@/components/refresh-select"
import { StatusMark } from "@/components/status-mark"
import { Button } from "@/components/ui/button"
import { ToggleGroup, ToggleGroupItem } from "@/components/ui/toggle-group"
import { Panel } from "@/components/panel"
import { EmptyState, ErrorState } from "@/components/state-views"
import { Card, CardContent } from "@/components/ui/card"
import { useAutoRefresh } from "@/hooks/use-auto-refresh"
import { HomeEmpty } from "@/routes/home/HomeEmpty"
import { getStats, type StatsResult } from "@/lib/api"
import { EMPTY_FILTER, statsRowNames } from "@/lib/analytics"
import {
  compactNumber,
  formatClockSeconds,
  formatCost,
  formatDateTime,
  formatNumber,
  formatPercent,
  formatSeconds,
} from "@/lib/format"
import { cn } from "@/lib/utils"
import {
  DEFAULT_UI_PREFS,
  HOME_RANGES,
  type HomeRange,
  refreshSecFor,
  readUiPrefs,
  withHomeRange,
  withRefreshSec,
  writeUiPrefs,
  type UiPrefs,
} from "@/lib/prefs"

/** 时间范围的选项清单在 lib/prefs 的 HOME_RANGES 里，取值即后端的换算口径。 */
const RANGE_HOURS: Record<HomeRange, number | "today"> = {
  today: "today",
  last_24h: 24,
  last_7d: 24 * 7,
  last_30d: 24 * 30,
}

// 0 关闭轮询。总览按窗口聚合最多 20 万条日志（StatsScanLimit），不沿用日志分页的 5 秒档。
const HOME_REFRESH_SECONDS = [0, 10, 30, 60, 300]

/** 无分母或无成功样本时的占位，不把"不适用"写成 0。 */
const DASH = "—"

function rangeToQuery(key: HomeRange): { from: string; to: string } {
  const now = new Date()
  const to = Math.floor(now.getTime() / 1000)
  const spec = RANGE_HOURS[key]
  const from = spec === "today"
    ? Math.floor(now.setHours(0, 0, 0, 0) / 1000)
    : to - spec * 3600
  return { from: String(from), to: String(to) }
}

export default function Home() {
  const { t } = useTranslation(["home", "common"])
  const [prefs, setPrefs] = useState(readUiPrefs)
  const range = prefs.homeRange
  const sec = refreshSecFor(prefs, "home", HOME_REFRESH_SECONDS)
  const [snapshot, setSnapshot] = useState<{
    range: HomeRange
    stats: StatsResult
    updatedAt: number
    checkHistory: boolean
  } | null>(null)
  const request = useRef<AbortController | null>(null)
  const [loadError, setLoadError] = useState<string | null>(null)
  // 切换范围时沿用旧快照的范围标记，避免把旧数据误读为新结果。
  const stats = snapshot?.stats
  const displayedRange = snapshot && snapshot.range !== range ? snapshot.range : null
  // 静默轮询时统计值可能不变，用图标和秒级时间戳区分正在刷新与上次成功刷新。
  const [refresh, setRefresh] = useState<"idle" | "pending" | "slow">("idle")
  const refreshing = refresh !== "idle"
  const slowRefresh = refresh === "slow"
  const spinning = refreshing && (!displayedRange || slowRefresh)

  const setPref = (next: UiPrefs) => {
    setPrefs(next)
    writeUiPrefs(next)
  }

  const load = useCallback(
    async (silent = false) => {
      // 轮询不抢占用户查询；切换范围则取消之前的请求，连迟到的错误也丢弃。
      if (silent && request.current) return
      request.current?.abort()
      const controller = new AbortController()
      request.current = controller
      setRefresh(current => current === "slow" ? current : "pending")
      if (!silent) setLoadError(null)
      const timer = window.setTimeout(() => {
        if (!controller.signal.aborted) setRefresh("slow")
      }, 200)
      try {
        const data = await getStats(rangeToQuery(range), controller.signal)
        if (controller.signal.aborted) return
        const updatedAt = Date.now()
        setSnapshot((previous) => ({
          range,
          stats: data,
          updatedAt,
          checkHistory:
            (previous?.checkHistory ?? true) &&
            range === DEFAULT_UI_PREFS.homeRange &&
            data.kpi.total === 0 && !data.liveInFlight && !data.truncated,
        }))
        setLoadError(null)
      } catch (err) {
        if (controller.signal.aborted) return
        // 主动查询失败须留在页面上，不能误报为空；轮询遇到瞬时故障则保留上次结果。
        if (!silent) setLoadError(err instanceof Error ? err.message : String(err))
      } finally {
        window.clearTimeout(timer)
        if (request.current === controller) {
          request.current = null
          setRefresh("idle")
        }
      }
    },
    [range]
  )

  useEffect(() => {
    void load()
    return () => request.current?.abort()
  }, [load])

  useAutoRefresh(sec, () => void load(true))

  const hasData = stats && stats.kpi.total > 0
  const reload = () => void load()

  return (
    <PageContainer>
      {/* 筛选行在内容之上一整行：它作用于页面上所有图表，因此不能塞进某张卡片里 */}
      <PageHeader title={t("home:title")}>
        <ToggleGroup
          type="single"
          variant="outline"
          value={range}
          onValueChange={(value) => {
            if (value) setPref(withHomeRange(prefs, value as HomeRange))
          }}
          aria-label={t("home:range.label")}
          className="grid w-full grid-cols-2 min-[380px]:flex min-[380px]:w-auto"
        >
          {HOME_RANGES.map((key) => (
            <ToggleGroupItem key={key} value={key} size="sm" className="px-2.25">
              {t(`home:range.${key}` as never)}
            </ToggleGroupItem>
          ))}
        </ToggleGroup>

        <RefreshSelect
          value={sec}
          options={HOME_REFRESH_SECONDS}
          onChange={(s) => setPref(withRefreshSec(prefs, "home", s))}
          pending={spinning}
        />
        <Button
          variant="outline"
          size="icon"
          className="size-(--control-sm) disabled:opacity-100"
          onClick={reload}
          disabled={refreshing}
          aria-label={t("home:refresh")}
          title={t("home:refresh")}
        >
          <RefreshCw className={cn("size-4 motion-reduce:animate-none", spinning && "animate-spin")} />
        </Button>

        <span className="relative h-9 whitespace-nowrap text-xs text-muted-foreground tabular-nums">
          {snapshot && snapshot.updatedAt > 0 ? (
            <span className="leading-9">{t("home:updated_at", { time: formatClockSeconds(snapshot.updatedAt) })}</span>
          ) : (
            <span aria-hidden="true" className="invisible before:content-[attr(data-clock)]"
              data-clock={t("home:updated_at", { time: "00:00:00" })} />
          )}
          <span aria-live="polite" className="absolute end-0 top-6 text-[11px] leading-3">
            {displayedRange && (hasData || slowRefresh || loadError) &&
              t("home:showing", { range: t(`home:range.${displayedRange}` as never) })}
          </span>
        </span>
      </PageHeader>

      {stats?.truncated && (
        <div className="inset-surface flex items-start gap-1.5 rounded-md border border-border bg-accent/40 p-3 text-sm">
          <AlertTriangle className="mt-0.5 size-4 shrink-0 text-status-warning-ink" aria-hidden="true" />
          <span>{t("home:truncated_warning")}</span>
        </div>
      )}

      {loadError && stats && (
        <div className="inset-surface flex flex-wrap items-center gap-1.5 rounded-md border border-status-critical/40 bg-status-critical/5 p-3 text-sm">
          <AlertTriangle className="size-4 shrink-0 text-status-critical-ink" aria-hidden="true" />
          <span className="text-status-critical-ink">{t("home:error.stale")}</span>
          <span className="reading min-w-0 flex-1 truncate text-xs text-muted-foreground" title={loadError}>
            {loadError}
          </span>
          <Button variant="outline" size="sm" onClick={reload}>
            {t("home:retry")}
          </Button>
        </div>
      )}

      <PageContent>
        {stats && (hasData || !!stats.liveInFlight) && (
          <HeroRow inFlight={stats.liveInFlight} />
        )}
        {!stats && !loadError ? (
          <div role="status" aria-busy="true" className="space-y-3">
            <span className="sr-only">{t("home:loading")}</span>
            <div className="h-20 animate-pulse rounded-lg bg-muted" />
            <div className="h-56 animate-pulse rounded-lg bg-muted" />
          </div>
        ) : loadError && !stats ? (
          <ErrorState
            title={t("home:error.load")}
            message={loadError}
            retryLabel={t("home:retry")}
            onRetry={reload}
          />
        ) : !hasData && stats?.liveInFlight ? (
          <EmptyState title={t("home:empty.no_history")} />
        ) : !hasData ? (
          <HomeEmpty checkHistory={snapshot?.checkHistory ?? false} />
        ) : (
          <div className="space-y-3">
            <KpiRow stats={stats} />

            {stats.kpi.mixedCurrency && (
              <div className="inset-surface flex items-start gap-1.5 rounded-md border border-status-warning/40 bg-status-warning/5 p-3 text-sm">
                <AlertTriangle className="mt-0.5 size-4 shrink-0 text-status-warning-ink" aria-hidden="true" />
                <span className="text-status-warning-ink">{t("home:kpi.cost_mixed")}</span>
              </div>
            )}

            {/* 趋势拆成三张单轴图。原实现把请求数与 Token 放一张图用双轴，
                那会凭空造出数据里没有的相关性（规范里的头号禁项）。成本同样
                独立成图——它又是一个量级。混币时成本不可合计，整张图隐藏。 */}
            <div className="grid grid-cols-1 gap-3 xl:grid-cols-2 2xl:grid-cols-3">
              <Panel title={t("home:trend.requests")}>
                <RequestTrendChart data={stats.trend} />
              </Panel>
              <Panel title={t("home:trend.tokens")}>
                <TokenTrendChart data={stats.trend} />
              </Panel>
              {!stats.kpi.mixedCurrency && (
                <Panel
                  className="xl:col-span-2 2xl:col-span-1"
                  title={t("home:trend.cost")}
                >
                  <CostTrendChart data={stats.trend} currency={stats.kpi.currency} />
                  <p className="mt-1 text-center text-xs text-muted-foreground">{t("home:kpi.cost_hint")}</p>
                </Panel>
              )}
            </div>

            <div className="grid grid-cols-1 gap-3 xl:grid-cols-2">
              <Panel
                title={t("home:latency.title")}
                note={t("home:latency.percentile_note")}
              >
                <FirstChunkHistogram
                  histogram={stats.latency.firstChunk.histogram ?? { edges: [], counts: [], total: 0 }}
                />
                <PercentileRow stats={stats} />
              </Panel>

              <Panel title={t("home:errors.title")}>
                <ErrorList stats={stats} />
              </Panel>
            </div>

            <Leaderboards stats={stats} />
          </div>
        )}
      </PageContent>
    </PageContainer>
  )
}

function HeroRow({ inFlight }: { inFlight?: number }) {
  const { t } = useTranslation("home")
  return (
    <Card className="mb-3">
      <CardContent className="flex flex-wrap items-end gap-x-6 gap-y-3">
        <div>
          <div className="text-xs text-muted-foreground">{t("in_flight")}</div>
          {/* 比例数字而非 tnum：等宽数字在大号时看起来松散 */}
          <div className="text-5xl font-semibold leading-none tracking-tight">
            {inFlight === undefined ? DASH : formatNumber(inFlight)}
          </div>
          <div className="mt-1 text-xs text-muted-foreground">{t("in_flight_hint")}</div>
        </div>
      </CardContent>
    </Card>
  )
}

/** KPI 行。用一排紧凑读数而非四张大卡——大卡会把信息密度压得过低。 */
function KpiRow({ stats }: { stats: StatsResult }) {
  const { t } = useTranslation("home")
  const k = stats.kpi
  // 成功率的分母是 success + failed（不含在途）；没有已完成请求时不写成 0%。
  const hasFinished = k.finished > 0 && k.success + k.failed > 0
  // 延迟与吞吐只在成功请求上统计；没有成功样本时不写成 0s / 0.0。
  const hasSuccess = k.success > 0
  const prompt = formatNumber(k.promptTokens)
  const metric = (label: string, value: string, hint?: string) => (
    <Card className="min-w-0">
      <CardContent className="[overflow-wrap:anywhere]">
        <div className="text-xs text-muted-foreground">{label}</div>
        <div className="reading mt-1 text-lg font-semibold">{value}</div>
        {hint && <div className="mt-1 text-xs text-muted-foreground">{hint}</div>}
      </CardContent>
    </Card>
  )

  return (
    <div className="grid grid-cols-2 gap-3 md:grid-cols-4 2xl:grid-cols-8">
      {metric(t("kpi.requests"), formatNumber(k.total))}
      {metric(t("kpi.success_rate"), hasFinished ? formatPercent(k.successRate) : DASH, t("kpi.success_rate_hint"))}
      {metric(t("kpi.tokens"), compactNumber(k.totalTokens), t("kpi.tokens_hint", {
        prompt,
        completion: formatNumber(k.completionTokens),
      }))}
      {metric(t("kpi.cache_hit"), k.promptTokens > 0 ? formatPercent(k.cacheHitRate) : DASH, t("kpi.cache_hit_hint", {
        prompt,
        cached: formatNumber(k.cachedTokens),
      }))}
      {metric(t("kpi.retries"), formatNumber(k.totalRetries), t("kpi.retries_hint", { avg: k.avgRetries.toFixed(2) }))}
      {metric(t("kpi.avg_tps"), hasSuccess ? stats.latency.tps.avg.toFixed(1) : DASH)}
      {metric(t("kpi.first_chunk_p50"), hasSuccess ? formatSeconds(stats.latency.firstChunk.p50) : DASH)}
      {!k.mixedCurrency && metric(t("kpi.cost"), formatCost(k.cost, k.currency), t("kpi.cost_hint"))}
    </div>
  )
}

function PercentileRow({ stats }: { stats: StatsResult }) {
  const { t } = useTranslation("home")
  const { firstChunk } = stats.latency
  const hasSuccess = stats.kpi.success > 0
  return (
    <div className="mt-3 grid grid-cols-4 gap-1.5 border-t border-border pt-3">
      {(["p50", "p90", "p95", "p99"] as const).map((key) => (
        <div key={key}>
          <div className="text-[11px] text-muted-foreground">{t(`latency.${key}`)}</div>
          <div className="reading text-sm font-medium">
            {hasSuccess ? formatSeconds(firstChunk[key]) : DASH}
          </div>
        </div>
      ))}
    </div>
  )
}

// 类别多、计数接近时，文字列表比环形图更容易比较，也不依赖颜色。
// 每类最多返回最近 3 条样本（maxErrorSamples）。失败请求仅在开启 ioLog 时记录 ChatIO.Input，
// 由详情抽屉按 canViewChatIO 判断是否提供请求内容入口。
function ErrorList({ stats }: { stats: StatsResult }) {
  const { t } = useTranslation(["home", "common"])
  const [sampleId, setSampleId] = useState<number | null>(null)

  if (stats.errors.length === 0) {
    return <p className="py-6 text-center text-sm text-muted-foreground">{t("home:errors.empty")}</p>
  }

  return (
    <>
      <ul className="space-y-3">
        {stats.errors.slice(0, 5).map((g) => (
          <li key={g.code}>
            <div className="flex items-baseline justify-between gap-1.5">
              <span className="flex items-center gap-1.5 text-sm font-medium">
                <StatusMark status="error" label={g.type} />
              </span>
              <span className="reading text-sm text-muted-foreground">
                {t("home:errors.count", { count: g.count })}
              </span>
            </div>
            <div className="mt-(--space-micro) flex flex-wrap gap-x-3 gap-y-(--space-micro) text-[11px] text-muted-foreground">
              {(["providers", "models"] as const).map(group => g[group].length > 0 && (
                <span key={group}>
                  {t(`home:errors.affected_${group}`)}：
                  {g[group].map(item => `${item.name}(${item.count})`).join("、")}
                </span>
              ))}
            </div>
            {g.samples.length > 0 && (
              <ul className="mt-1.5 space-y-0.5" aria-label={t("home:errors.samples")}>
                {g.samples.map((s) => (
                  <li key={s.id}>
                    <button
                      type="button"
                      onClick={() => setSampleId(s.id)}
                      className="flex w-full items-baseline gap-1.5 rounded-sm text-left text-[11px] text-muted-foreground underline-offset-2 hover:underline"
                    >
                      <span className="reading shrink-0">{formatDateTime(s.createdAt)}</span>
                      <span className="truncate" title={s.error}>
                        {s.error}
                      </span>
                      <ArrowUpRight className="ml-auto size-3 shrink-0" aria-hidden="true" />
                    </button>
                  </li>
                ))}
              </ul>
            )}
          </li>
        ))}
      </ul>

      <Link
        to="/analytics"
        state={{
          analysis: {
            range: { from: stats.range.from, to: stats.range.to },
            filter: EMPTY_FILTER,
            view: "errors",
            granularity: "auto",
          },
        }}
        className="mt-3 inline-flex items-center gap-1.5 text-xs text-primary underline-offset-2 hover:underline"
      >
        {t("home:errors.view_all")}
        <ArrowUpRight className="size-3" aria-hidden="true" />
      </Link>

      <LogDetailSheet logId={sampleId} onClose={() => setSampleId(null)} />
    </>
  )
}

// 失败请求不一定有请求体，三个榜单统一打开详情抽屉，不直链 chat-io。
// 优先显示用户熟悉的 llmio 别名，仅在名称不同时补充上游模型 ID。
function Leaderboards({ stats }: { stats: StatsResult }) {
  const { t } = useTranslation("home")
  const [logId, setLogId] = useState<number | null>(null)
  const board = (
    title: string,
    rows: StatsResult["topTps"],
    metric: (row: StatsResult["topTps"][number]) => string,
    critical = false,
  ) => (
    <Panel title={title}>
      {rows.length === 0 ? (
        <p className="py-(--space-inset) text-center text-xs text-muted-foreground">{t("top.empty")}</p>
      ) : (
        <ul className="space-y-1.5">
          {rows.map((r) => {
            const { model, requestName } = statsRowNames(r)
            const value = metric(r)
            const primary = requestName ?? model
            const upstream = requestName ? `（${model}）` : ""
            const provider = ` · ${r.provider}`
            return (
              <li key={r.id}>
                <button
                  type="button"
                  onClick={() => setLogId(r.id)}
                  className="inset-surface flex w-full items-baseline justify-between gap-1.5 rounded-sm px-1.5 py-(--space-micro) text-left text-xs hover:bg-accent"
                >
                  {/* 左列吃掉剩余宽度并截断，右列按内容宽度但不许`shrink-0`。
                      右列装的是错误原文（等宽字体，可达 300px 以上），
                      `shrink-0` 会让它永不收缩，把整行撑宽后一路顶到内容区——
                      窄卡片上表现为页面内容区出现一条横向滚动条。 */}
                  <span className="min-w-0 flex-1 truncate" title={primary + upstream + provider}>
                    {primary}
                    <span className="text-muted-foreground">{upstream}{provider}</span>
                  </span>
                  <span
                    className={cn("reading min-w-0 shrink truncate", critical && "text-status-critical-ink")}
                    title={value}
                  >
                    {value}
                  </span>
                </button>
              </li>
            )
          })}
        </ul>
      )}
    </Panel>
  )

  const tps = t("top.tps")
  return (
    <div className="grid grid-cols-1 gap-3 xl:grid-cols-3">
      {board(tps, stats.topTps, row => `${row.tps.toFixed(1)} ${tps}`)}
      {board(t("top.slowest"), stats.slowest, row => formatSeconds(row.firstChunkMs / 1000))}
      {board(t("top.recent_errors"), stats.recentErrors, row => row.error?.slice(0, 40) ?? "", true)}
      <LogDetailSheet logId={logId} onClose={() => setLogId(null)} />
    </div>
  )
}


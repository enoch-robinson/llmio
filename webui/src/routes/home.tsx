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
  if (spec === "today") {
    const start = new Date(now.getFullYear(), now.getMonth(), now.getDate())
    return { from: String(Math.floor(start.getTime() / 1000)), to: String(to) }
  }
  return { from: String(to - spec * 3600), to: String(to) }
}

export default function Home() {
  const { t } = useTranslation(["home", "common"])
  const [prefs, setPrefs] = useState(readUiPrefs)
  const range = prefs.homeRange
  const sec = refreshSecFor(prefs, "home", HOME_REFRESH_SECONDS)
  const [snapshot, setSnapshot] = useState<{
    range: HomeRange
    stats: StatsResult
    checkHistory: boolean
  } | null>(null)
  const request = useRef<AbortController | null>(null)
  const [loadError, setLoadError] = useState<string | null>(null)
  // 切换范围时沿用旧快照的范围标记，避免把旧数据误读为新结果。
  const stats = snapshot?.stats
  const displayedRange = snapshot && snapshot.range !== range ? snapshot.range : null
  // 静默轮询时统计值可能不变，用图标和秒级时间戳区分正在刷新与上次成功刷新。
  const [refreshing, setRefreshing] = useState(false)
  const [slowRefresh, setSlowRefresh] = useState(false)
  const spinning = refreshing && (!displayedRange || slowRefresh)
  const [updatedAt, setUpdatedAt] = useState(0)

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
      setRefreshing(true)
      if (!silent) setLoadError(null)
      const timer = window.setTimeout(() => {
        if (!controller.signal.aborted) setSlowRefresh(true)
      }, 200)
      try {
        const data = await getStats(rangeToQuery(range), controller.signal)
        if (controller.signal.aborted) return
        setSnapshot((previous) => ({
          range,
          stats: data,
          checkHistory:
            (previous?.checkHistory ?? true) &&
            range === DEFAULT_UI_PREFS.homeRange &&
            data.kpi.total === 0 && !data.liveInFlight && !data.truncated,
        }))
        setLoadError(null)
        setUpdatedAt(Date.now())
      } catch (err) {
        if (controller.signal.aborted) return
        // 主动查询失败须留在页面上，不能误报为空；轮询遇到瞬时故障则保留上次结果。
        if (!silent) setLoadError(err instanceof Error ? err.message : String(err))
      } finally {
        window.clearTimeout(timer)
        if (request.current === controller) {
          request.current = null
          setRefreshing(false)
          setSlowRefresh(false)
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

  const hasData = (stats?.kpi.total ?? 0) > 0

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
          onClick={() => void load()}
          disabled={refreshing}
          aria-label={t("home:refresh")}
          title={t("home:refresh")}
        >
          <RefreshCw className={cn("size-4 motion-reduce:animate-none", spinning && "animate-spin")} />
        </Button>

        <span className="relative h-9 whitespace-nowrap text-xs text-muted-foreground tabular-nums">
          {stats && updatedAt > 0 ? (
            <span className="leading-9">{t("home:updated_at", { time: formatClockSeconds(updatedAt) })}</span>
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
          <Button variant="outline" size="sm" onClick={() => void load()}>
            {t("home:retry")}
          </Button>
        </div>
      )}

      <PageContent>
        {stats && (hasData || !!stats.liveInFlight) && (
          <HeroRow
            inFlight={stats.liveInFlight}
            inFlightLabel={t("home:in_flight")}
            inFlightHint={t("home:in_flight_hint")}
          />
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
            onRetry={() => void load()}
          />
        ) : !hasData && stats?.liveInFlight ? (
          <EmptyState title={t("home:empty.no_history")} />
        ) : !hasData ? (
          <HomeEmpty checkHistory={snapshot?.checkHistory ?? false} />
        ) : (
          <div className="space-y-3">
            <KpiRow stats={stats!} />

            {stats!.kpi.mixedCurrency && (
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
                <RequestTrendChart data={stats!.trend} />
              </Panel>
              <Panel title={t("home:trend.tokens")}>
                <TokenTrendChart data={stats!.trend} />
              </Panel>
              {!stats!.kpi.mixedCurrency && (
                <Panel
                  className="xl:col-span-2 2xl:col-span-1"
                  title={t("home:trend.cost")}
                >
                  <CostTrendChart data={stats!.trend} currency={stats!.kpi.currency} />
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
                  histogram={
                    stats!.latency.firstChunk.histogram ?? {
                      edges: [],
                      counts: [],
                      total: 0,
                    }
                  }
                />
                <PercentileRow stats={stats!} />
              </Panel>

              <Panel title={t("home:errors.title")}>
                <ErrorList stats={stats!} unavailable={t("home:errors.empty")} />
              </Panel>
            </div>

            <div className="grid grid-cols-1 gap-3 xl:grid-cols-3">
              <LeaderboardCard
                title={t("home:top.tps")}
                rows={stats!.topTps}
                metric={(r) => `${r.tps.toFixed(1)} ${t("home:top.tps")}`}
                empty={t("home:top.empty")}
              />
              <LeaderboardCard
                title={t("home:top.slowest")}
                rows={stats!.slowest}
                metric={(r) => formatSeconds(r.firstChunkMs / 1000)}
                empty={t("home:top.empty")}
              />
              <LeaderboardCard
                title={t("home:top.recent_errors")}
                rows={stats!.recentErrors}
                metric={(r) => r.error?.slice(0, 40) ?? ""}
                empty={t("home:top.empty")}
                tone="critical"
              />
            </div>
          </div>
        )}
      </PageContent>
    </PageContainer>
  )
}

/**
 * 主视觉区。
 *
 * 首屏回答"现在正在发生什么"，所以主角是**在途请求数**而不是累计量——
 * 累计数字说明不了当下是否健康。累计量随后在 KPI 行里呈现。
 */
function HeroRow({
  inFlight,
  inFlightLabel,
  inFlightHint,
}: {
  inFlight: number | undefined
  inFlightLabel: string
  inFlightHint: string
}) {
  return (
    <Card className="mb-3">
      <CardContent className="flex flex-wrap items-end gap-x-6 gap-y-3">
        <div>
          <div className="text-xs text-muted-foreground">{inFlightLabel}</div>
          {/* 比例数字而非 tnum：等宽数字在大号时看起来松散 */}
          <div className="text-5xl font-semibold leading-none tracking-tight">
            {inFlight === undefined ? DASH : formatNumber(inFlight)}
          </div>
          <div className="mt-1 text-xs text-muted-foreground">{inFlightHint}</div>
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
  const hasPrompt = k.promptTokens > 0

  const items: { label: string; value: string; hint?: string }[] = [
    { label: t("kpi.requests"), value: formatNumber(k.total) },
    {
      label: t("kpi.success_rate"),
      value: hasFinished ? formatPercent(k.successRate) : DASH,
      hint: t("kpi.success_rate_hint"),
    },
    {
      label: t("kpi.tokens"),
      value: compactNumber(k.totalTokens),
      hint: t("kpi.tokens_hint", {
        prompt: formatNumber(k.promptTokens),
        completion: formatNumber(k.completionTokens),
      }),
    },
    {
      label: t("kpi.cache_hit"),
      value: hasPrompt ? formatPercent(k.cacheHitRate) : DASH,
      hint: t("kpi.cache_hit_hint", {
        cached: formatNumber(k.cachedTokens),
        prompt: formatNumber(k.promptTokens),
      }),
    },
    {
      label: t("kpi.retries"),
      value: formatNumber(k.totalRetries),
      hint: t("kpi.retries_hint", { avg: k.avgRetries.toFixed(2) }),
    },
    { label: t("kpi.avg_tps"), value: hasSuccess ? stats.latency.tps.avg.toFixed(1) : DASH },
    {
      label: t("kpi.first_chunk_p50"),
      value: hasSuccess ? formatSeconds(stats.latency.firstChunk.p50) : DASH,
    },
    // 混币时 cost 仍保留 API 兼容的原始数值，但不是可用金额（也不是被置 0）：
    // 各币种不可相加，不展示金额，只留上方提示。
    ...(k.mixedCurrency
      ? []
      : [
          {
            label: t("kpi.cost"),
            value: formatCost(k.cost, k.currency),
            hint: t("kpi.cost_hint"),
          },
        ]),
  ]

  return (
    <div className="grid grid-cols-2 gap-3 md:grid-cols-4 2xl:grid-cols-8">
      {items.map((it) => (
        <Card key={it.label} className="min-w-0">
          <CardContent className="[overflow-wrap:anywhere]">
            <div className="text-xs text-muted-foreground">
              {it.label}
            </div>
            {/* 读数列用等宽数字，纵向对齐 */}
            <div className="reading mt-1 text-lg font-semibold">
              {it.value}
            </div>
            {it.hint && (
              <div className="mt-1 text-xs text-muted-foreground">
                {it.hint}
              </div>
            )}
          </CardContent>
        </Card>
      ))}
    </div>
  )
}

function PercentileRow({ stats }: { stats: StatsResult }) {
  const { t } = useTranslation("home")
  const l = stats.latency.firstChunk
  const hasSuccess = stats.kpi.success > 0
  const cells = [
    { label: t("latency.p50"), v: l.p50 },
    { label: t("latency.p90"), v: l.p90 },
    { label: t("latency.p95"), v: l.p95 },
    { label: t("latency.p99"), v: l.p99 },
  ]
  return (
    <div className="mt-3 grid grid-cols-4 gap-1.5 border-t border-border pt-3">
      {cells.map((c) => (
        <div key={c.label}>
          <div className="text-[11px] text-muted-foreground">{c.label}</div>
          <div className="reading text-sm font-medium">
            {hasSuccess ? formatSeconds(c.v) : DASH}
          </div>
        </div>
      ))}
    </div>
  )
}

// 类别多、计数接近时，文字列表比环形图更容易比较，也不依赖颜色。
// 每类最多返回最近 3 条样本（maxErrorSamples）。失败请求仅在开启 ioLog 时记录 ChatIO.Input，
// 由详情抽屉按 canViewChatIO 判断是否提供请求内容入口。
function ErrorList({ stats, unavailable }: { stats: StatsResult; unavailable: string }) {
  const { t } = useTranslation(["home", "common"])
  const [sampleId, setSampleId] = useState<number | null>(null)

  if (stats.errors.length === 0) {
    return <p className="py-6 text-center text-sm text-muted-foreground">{unavailable}</p>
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
              {g.providers.length > 0 && (
                <span>
                  {t("home:errors.affected_providers")}：
                  {g.providers.map((p) => `${p.name}(${p.count})`).join("、")}
                </span>
              )}
              {g.models.length > 0 && (
                <span>
                  {t("home:errors.affected_models")}：
                  {g.models.map((m) => `${m.name}(${m.count})`).join("、")}
                </span>
              )}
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
function LeaderboardCard({
  title,
  rows,
  metric,
  empty,
  tone,
}: {
  title: string
  rows: StatsResult["topTps"]
  metric: (row: StatsResult["topTps"][number]) => string
  empty: string
  tone?: "critical"
}) {
  const [logId, setLogId] = useState<number | null>(null)

  return (
    <Panel title={title}>
      {rows.length === 0 ? (
        <p className="py-(--space-inset) text-center text-xs text-muted-foreground">{empty}</p>
      ) : (
        <ul className="space-y-1.5">
          {rows.map((r) => {
            const names = statsRowNames(r)
            const requestName = names.requestName
            const primary = requestName ?? names.model
            const title = requestName
              ? `${requestName}（${names.model}） · ${r.provider}`
              : `${names.model} · ${r.provider}`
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
                  <span className="min-w-0 flex-1 truncate" title={title}>
                    {primary}
                    {requestName && (
                      <span className="text-muted-foreground">（{names.model}）</span>
                    )}
                    <span className="text-muted-foreground"> · {r.provider}</span>
                  </span>
                  <span
                    className={
                      tone === "critical"
                        ? "reading min-w-0 shrink truncate text-status-critical-ink"
                        : "reading min-w-0 shrink truncate"
                    }
                    title={metric(r)}
                  >
                    {metric(r)}
                  </span>
                </button>
              </li>
            )
          })}
        </ul>
      )}

      <LogDetailSheet logId={logId} onClose={() => setLogId(null)} />
    </Panel>
  )
}


import { useCallback, useEffect, useRef, useState } from "react"
import { Link } from "react-router-dom"
import { useTranslation } from "react-i18next"
import { ArrowLeft, RefreshCw } from "lucide-react"

import { PageContainer, PageContent, PageHeader } from "@/components/page"
import { Panel } from "@/components/panel"
import { EmptyState, ErrorState } from "@/components/state-views"
import { Button } from "@/components/ui/button"
import { Skeleton } from "@/components/ui/skeleton"
import { ToggleGroup, ToggleGroupItem } from "@/components/ui/toggle-group"
import { formatFull, formatNumber, formatPercent } from "@/lib/format"
import {
  getChatgptUsage,
  type ChatgptUsage,
  type ChatgptUsagePeriod,
} from "@/routes/providers/chatgpt-api"

/** 无用量记录或无分母时的占位，不把"缺失"写成 0。 */
const DASH = "—"

function formatTimestamp(value: string): string {
  if (!value || value.startsWith("0001-01-01")) return DASH
  const ms = new Date(value).getTime()
  if (!Number.isFinite(ms)) return value
  return formatFull(ms)
}

function errorMessage(err: unknown): string {
  return err instanceof Error ? err.message : String(err)
}

/**
 * ChatGPT 网关用量分析。
 *
 * 这里只读本地网关日志聚合的用量（输入/输出、缓存、前五模型），
 * 订阅额度与诊断归套餐余量页。
 */
export default function AnalyticsChatgptPage() {
  const { t } = useTranslation("analytics")
  const [usage, setUsage] = useState<ChatgptUsage | null>(null)
  const [loading, setLoading] = useState(true)
  const [refreshing, setRefreshing] = useState(false)
  const [error, setError] = useState<string | null>(null)
  const [hours, setHours] = useState(5)
  const requestSeq = useRef(0)

  const load = useCallback(async (manual: boolean) => {
    const seq = ++requestSeq.current
    if (manual) {
      setRefreshing(true)
    } else {
      setLoading(true)
    }
    setError(null)
    try {
      const next = await getChatgptUsage()
      if (seq !== requestSeq.current) return
      setUsage(next)
    } catch (err) {
      if (seq !== requestSeq.current) return
      // 刷新失败时不保留上一份授权数据，避免把过期账号的用量当成当前结果。
      setUsage(null)
      setError(errorMessage(err))
    } finally {
      if (seq === requestSeq.current) {
        setLoading(false)
        setRefreshing(false)
      }
    }
  }, [])

  useEffect(() => {
    void load(false)
    return () => {
      requestSeq.current += 1
    }
  }, [load])

  const periods = usage?.periods ?? []
  const period = periods.find((p) => p.hours === hours) ?? null
  const busy = loading || refreshing

  return (
    <PageContainer>
      <PageHeader title={t("chatgpt.title")}>
        <Button type="button" variant="outline" size="sm" asChild>
          <Link to="/analytics">
            <ArrowLeft className="size-3.5" aria-hidden="true" />
            <span>{t("chatgpt.back")}</span>
          </Link>
        </Button>
        <Button
          type="button"
          variant="outline"
          size="sm"
          disabled={busy}
          onClick={() => void load(true)}
        >
          <RefreshCw
            className={refreshing ? "size-3.5 animate-spin" : "size-3.5"}
            aria-hidden="true"
          />
          <span>{refreshing ? t("chatgpt.refreshing") : t("chatgpt.refresh")}</span>
        </Button>
      </PageHeader>

      <PageContent>
        {error !== null ? (
          <ErrorState
            title={t("chatgpt.load_failed")}
            message={error}
            retryLabel={t("chatgpt.retry")}
            onRetry={() => void load(true)}
          />
        ) : loading && usage === null ? (
          <div role="status" aria-busy="true" className="space-y-3">
            <span className="sr-only">{t("chatgpt.loading")}</span>
            <Skeleton className="h-8 w-48" />
            <Skeleton className="h-24 w-full" />
            <Skeleton className="h-40 w-full" />
          </div>
        ) : usage !== null ? (
          <div className="space-y-3 pb-1">
            <div className="flex flex-wrap items-center justify-between gap-2">
              <ToggleGroup
                type="single"
                variant="outline"
                size="sm"
                value={String(hours)}
                onValueChange={(value) => {
                  if (value) setHours(Number(value))
                }}
                aria-label={t("chatgpt.period.label")}
                className="flex-wrap"
              >
                <ToggleGroupItem value="5" size="sm">
                  {t("chatgpt.period.hours_5")}
                </ToggleGroupItem>
                <ToggleGroupItem value="168" size="sm">
                  {t("chatgpt.period.hours_7d")}
                </ToggleGroupItem>
              </ToggleGroup>
              <span className="text-[11px] text-muted-foreground">
                {period ? `${formatTimestamp(period.since)} – ${formatTimestamp(usage.as_of)}` : null}
              </span>
            </div>

            {period ? (
              <PeriodSections period={period} />
            ) : (
              <EmptyState title={t("chatgpt.empty_period")} />
            )}
          </div>
        ) : null}
      </PageContent>
    </PageContainer>
  )
}

function PeriodSections({ period }: { period: ChatgptUsagePeriod }) {
  const { t } = useTranslation("analytics")
  const hasRecords = period.reported > 0
  const totalTokens = period.input + period.output
  const cacheRatio =
    hasRecords && period.input > 0
      ? formatPercent((period.cached / period.input) * 100)
      : DASH
  const models = period.models.slice(0, 5)
  const shareBase = hasRecords ? totalTokens : 0

  return (
    <>
      <Panel title={t("chatgpt.overview")}>
        <dl className="grid grid-cols-2 gap-x-4 gap-y-3 sm:grid-cols-5">
          <Stat
            label={t("chatgpt.total_tokens")}
            value={hasRecords ? formatNumber(totalTokens) : DASH}
          />
          <Stat
            label={t("chatgpt.input")}
            value={hasRecords ? formatNumber(period.input) : DASH}
          />
          <Stat
            label={t("chatgpt.output")}
            value={hasRecords ? formatNumber(period.output) : DASH}
          />
          <Stat
            label={t("chatgpt.cache_ratio")}
            value={cacheRatio}
            sub={
              hasRecords && period.input > 0
                ? t("chatgpt.cache_detail", {
                    cached: formatNumber(period.cached),
                    input: formatNumber(period.input),
                  })
                : undefined
            }
          />
          <Stat
            label={t("chatgpt.reported_requests")}
            value={`${formatNumber(period.reported)} / ${formatNumber(period.requests)}`}
          />
        </dl>
      </Panel>

      <Panel title={t("chatgpt.models.title")}>
        {models.length === 0 ? (
          <p className="py-4 text-center text-xs text-muted-foreground">
            {t("chatgpt.models.empty")}
          </p>
        ) : (
          <ul className="space-y-2">
            {models.map((model, index) => {
              const name = model.name || t("chatgpt.models.unknown")
              const share =
                shareBase > 0 ? (model.tokens / shareBase) * 100 : null
              const shareText = share === null ? DASH : formatPercent(share)
              const width =
                share === null ? 0 : Math.max(0, Math.min(100, share))
              return (
                <li key={`${model.name}-${index}`} className="min-w-0 space-y-1">
                  <div className="flex flex-wrap items-baseline justify-between gap-x-3 gap-y-0.5 text-xs">
                    <span className="min-w-0 flex-1 truncate" title={name}>
                      {name}
                    </span>
                    <span className="flex shrink-0 flex-wrap items-baseline gap-x-2 gap-y-0.5 text-muted-foreground">
                      <span>
                        {t("chatgpt.models.requests", {
                          n: formatNumber(model.requests),
                        })}
                      </span>
                      <span className="reading text-foreground">
                        {hasRecords ? formatNumber(model.tokens) : DASH}
                      </span>
                      <span>
                        {t("chatgpt.models.share", { percent: shareText })}
                      </span>
                    </span>
                  </div>
                  {/* 占比同时以文字给出，条形只作比较，不单独承载信息 */}
                  <div
                    className="h-1.5 overflow-hidden rounded-sm bg-muted"
                    aria-hidden="true"
                  >
                    <div
                      className="h-full rounded-sm bg-primary/60"
                      style={{ width: `${width}%` }}
                    />
                  </div>
                </li>
              )
            })}
          </ul>
        )}
      </Panel>
    </>
  )
}

function Stat({
  label,
  value,
  sub,
}: {
  label: string
  value: string
  sub?: string
}) {
  return (
    <div className="min-w-0">
      <dt className="text-xs text-muted-foreground">{label}</dt>
      <dd className="min-w-0">
        <span className="reading block text-lg font-medium">{value}</span>
        {sub ? (
          <span className="block text-[11px] text-muted-foreground">{sub}</span>
        ) : null}
      </dd>
    </div>
  )
}

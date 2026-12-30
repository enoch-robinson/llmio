import { useState } from "react"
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
import { useResource } from "@/lib/use-resource"
import { getChatgptUsage, type ChatgptUsagePeriod } from "@/routes/providers/chatgpt-api"

/** 无用量记录或无分母时的占位，不把"缺失"写成 0。 */
const DASH = "—"

function formatTimestamp(value: string): string {
  if (!value || value.startsWith("0001-01-01")) return DASH
  const ms = new Date(value).getTime()
  if (!Number.isFinite(ms)) return value
  return formatFull(ms)
}

/**
 * ChatGPT 网关用量分析。
 *
 * 这里只读本地网关日志聚合的用量（输入/输出、缓存、前五模型）。
 */
export default function AnalyticsChatgptPage() {
  const { t } = useTranslation("analytics")
  const [hours, setHours] = useState(5)
  // 刷新失败时不保留上一份授权数据，避免把过期账号的用量当成当前结果。
  const { data: usage, loading, refreshing, error, retry: refresh } = useResource(getChatgptUsage, {
    keep: "loading",
  })

  const periods = usage?.periods ?? []
  const period = periods.find((p) => p.hours === hours) ?? null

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
          disabled={loading}
          onClick={refresh}
        >
          <RefreshCw
            className={refreshing ? "size-3.5 animate-spin" : "size-3.5"}
            aria-hidden="true"
          />
          <span>{refreshing ? t("chatgpt.refreshing") : t("chatgpt.refresh")}</span>
        </Button>
      </PageHeader>

      <PageContent>
        {error !== undefined ? (
          <ErrorState
            title={t("chatgpt.load_failed")}
            message={error}
            retryLabel={t("chatgpt.retry")}
            onRetry={refresh}
          />
        ) : loading && !refreshing ? (
          <div role="status" aria-busy="true" className="space-y-3">
            <span className="sr-only">{t("chatgpt.loading")}</span>
            <Skeleton className="h-8 w-48" />
            <Skeleton className="h-24 w-full" />
            <Skeleton className="h-40 w-full" />
          </div>
        ) : usage ? (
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
  const tokens = (n: number) => hasRecords ? formatNumber(n) : DASH
  const models = period.models.slice(0, 5)
  const shareBase = hasRecords ? totalTokens : 0

  return (
    <>
      <Panel title={t("chatgpt.overview")}>
        <dl className="grid grid-cols-2 gap-x-4 gap-y-3 sm:grid-cols-4">
          <Stat label={t("chatgpt.total_tokens")} value={tokens(totalTokens)} />
          <Stat label={t("chatgpt.input")} value={tokens(period.input)} />
          <Stat label={t("chatgpt.output")} value={tokens(period.output)} />
          <Stat
            label={t("chatgpt.reported_requests")}
            value={`${formatNumber(period.reported)} / ${formatNumber(period.requests)}`}
          />
        </dl>
      </Panel>

      <CacheStats period={period} />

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
                        {tokens(model.tokens)}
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

function CacheStats({ period }: { period: ChatgptUsagePeriod }) {
  const { t } = useTranslation("analytics")
  const { input, cached, cache_reported_input: metered } = period
  const hasInput = period.reported > 0 && Number.isSafeInteger(input) && input > 0
  const legacy = hasInput && metered === undefined
  const hasCoverage =
    hasInput && metered !== undefined && Number.isSafeInteger(metered) && metered >= 0 && metered <= input
  const validRead = Number.isSafeInteger(cached) && cached >= 0 && cached <= (metered ?? input)
  const hasHitRate = hasCoverage && metered > 0 && validRead
  const showShare = hasHitRate || (legacy && validRead && cached > 0)
  const counts = {
    input: formatNumber(input),
    metered: hasCoverage ? formatNumber(metered) : DASH,
    cached: showShare ? formatNumber(cached) : DASH,
  }

  let note = t("chatgpt.cache_note")
  if (legacy) note = t("chatgpt.cache_legacy")
  else if (hasInput && !hasHitRate) note = t("chatgpt.cache_unreported")

  return (
    <Panel title={t("chatgpt.cache_title")}>
      <dl className="grid gap-x-4 gap-y-3 sm:grid-cols-3">
        <Stat
          label={t("chatgpt.cache_coverage")}
          value={hasCoverage ? formatPercent((metered / input) * 100) : DASH}
          sub={hasCoverage ? t("chatgpt.cache_coverage_detail", counts) : undefined}
        />
        <Stat
          label={t("chatgpt.cache_hit_rate")}
          value={hasHitRate ? formatPercent((cached / metered) * 100) : DASH}
          sub={hasHitRate ? t("chatgpt.cache_hit_detail", counts) : undefined}
        />
        <Stat
          label={t("chatgpt.cache_ratio")}
          value={showShare ? formatPercent((cached / input) * 100) : DASH}
          sub={showShare ? t("chatgpt.cache_detail", counts) : undefined}
        />
      </dl>
      <p className="mt-3 text-xs text-muted-foreground">{note}</p>
    </Panel>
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

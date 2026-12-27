import { useCallback, useEffect, useMemo, useRef, useState } from "react"
import { useTranslation } from "react-i18next"
import { AlertTriangle, ClipboardList, Copy, Eye, EyeOff, History, Loader2, X } from "lucide-react"
import { toast } from "sonner"

import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/ui/button"
import { Card, CardContent, CardHeader, CardTitle } from "@/components/ui/card"
import { Collapsible, CollapsibleContent, CollapsibleTrigger } from "@/components/ui/collapsible"
import { SnapshotHistory } from "@/components/snapshot-history"
import { getStats, type StatsResult } from "@/lib/api"
import {
  buildAgentSnapshot,
  buildPreviousPeriodQuery,
  issueText,
  periodStats,
  previousPeriodKey,
  previousRange,
  renderAgentSnapshotJson,
  renderAgentSnapshotMarkdown,
  type AgentSnapshotPreviousInput,
  type ProviderSummary,
  type SnapshotTranslate,
} from "@/lib/agent-snapshot"
import { screenMetrics } from "@/lib/agent-snapshot-text"
import { FILTER_FIELDS, type AnalyticsFilter } from "@/lib/analytics"
import { formatFull } from "@/lib/format"
import { copyToClipboard } from "@/lib/utils"

export interface AgentSnapshotProps {
  stats: StatsResult
  filter: AnalyticsFilter
  view: string
}

const NOT_REQUESTED: AgentSnapshotPreviousInput = { status: "not_requested" }
const ACTION = "h-7 gap-1 px-2 text-xs"

export function AgentSnapshot({ stats, filter, view }: AgentSnapshotProps) {
  const { t } = useTranslation("common")
  const translate = useCallback<SnapshotTranslate>(
    (key, options) => options
      ? String(t(key as never, options as never))
      : String(t(key as never)),
    [t]
  )
  const comparisonKey = useMemo(() => previousPeriodKey(stats.range, filter), [stats.range, filter])
  const query = useMemo(() => buildPreviousPeriodQuery(stats.range, filter), [stats.range, filter])
  const priorRange = useMemo(() => previousRange(stats.range), [stats.range])
  const controllerRef = useRef<AbortController | null>(null)
  const [period, setPeriod] = useState<{ key: string; previous: AgentSnapshotPreviousInput } | null>(null)
  const [open, setOpen] = useState(false)
  const [preview, setPreview] = useState(false)
  const [contributionsOpen, setContributionsOpen] = useState(false)

  useEffect(() => {
    setPeriod(null)
    return () => controllerRef.current?.abort()
  }, [comparisonKey])

  const previous = period?.key === comparisonKey ? period.previous : NOT_REQUESTED
  const data = useMemo(() => buildAgentSnapshot({ stats, filter, view, previous }), [stats, filter, view, previous])
  const markdown = useMemo(() => renderAgentSnapshotMarkdown(data, translate), [data, translate])
  const json = useMemo(() => renderAgentSnapshotJson(data), [data])

  const update = (previous: AgentSnapshotPreviousInput) => setPeriod({ key: comparisonKey, previous })
  const loadPrevious = async () => {
    if (!query || !priorRange) return
    controllerRef.current?.abort()
    const controller = new AbortController()
    controllerRef.current = controller
    update({ status: "loading", range: priorRange })
    try {
      const fetched = await getStats(query, controller.signal)
      if (controller.signal.aborted) return
      const matches = fetched.range?.from === priorRange.from && fetched.range?.to === priorRange.to
      update(matches ? { status: "ready", stats: periodStats(fetched), range: priorRange }
        : { status: "failed", range: priorRange })
    } catch {
      if (!controller.signal.aborted) update({ status: "failed", range: priorRange })
    } finally {
      if (controllerRef.current === controller) controllerRef.current = null
    }
  }

  const cancelPrevious = () => {
    controllerRef.current?.abort()
    update({ status: "canceled", range: priorRange })
  }

  const copy = async (text: string) => {
    try {
      await copyToClipboard(text)
      toast.success(t("agentSnapshot.copied"))
    } catch {
      toast.error(t("agentSnapshot.copyFailed"))
    }
  }

  const { previous: prev, contributions } = data
  const display = screenMetrics(data, translate)
  const { unknown, metrics, providerText } = display
  const previousReady = prev.status === "ready" && prev.keyData !== null
  const isRetry = prev.status === "failed" || prev.status === "canceled"

  const providerList = (
    { providerGroups: groups, providerGroupsOmitted: omitted, providerCount: count }: ProviderSummary,
    heading: string
  ) => (
    <section className="grid min-w-0 gap-1">
      <h4 className="text-[11px] font-medium text-muted-foreground">
        {heading} · {t("agentSnapshot.providerCount", { count })}
      </h4>
      {groups.length === 0 ? (
        <p className="text-[11px] text-muted-foreground">{t("agentSnapshot.providersEmpty")}</p>
      ) : (
        <ul className="grid min-w-0 gap-1">
          {groups.map((group) => (
            <li key={group.id} className="rounded-md border px-2 py-1 text-[11px] tabular-nums">
              {providerText(group)}
            </li>
          ))}
        </ul>
      )}
      {omitted > 0 && (
        <p className="text-[11px] text-muted-foreground">
          {t("agentSnapshot.providerOmitted", { count: omitted })}
        </p>
      )}
    </section>
  )

  const loading = prev.status === "loading"
  const compareLabel = loading ? t("agentSnapshot.cancelPrevious")
    : t(isRetry ? "agentSnapshot.retryPrevious" : "agentSnapshot.comparePrevious")
  const previewLabel = t(preview ? "agentSnapshot.hidePreview" : "agentSnapshot.preview")
  const CompareIcon = loading ? X : History
  const PreviewIcon = preview ? EyeOff : Eye

  return (
    <Card className="min-w-0 gap-0 py-0">
      <CardHeader className="grid-cols-1 px-3 pt-3 pb-0">
        <div className="flex min-w-0 flex-wrap items-center justify-between gap-2">
          <div className="flex min-w-0 flex-wrap items-center gap-x-2 gap-y-1">
            <CardTitle className="flex items-center gap-1.5 text-sm font-medium">
              <ClipboardList className="size-4 shrink-0 text-muted-foreground" aria-hidden="true" />
              {t("agentSnapshot.title")}
            </CardTitle>
            <Badge variant={data.truncated ? "destructive" : "outline"}>
              {t(data.truncated ? "agentSnapshot.truncated" : "agentSnapshot.complete")}
            </Badge>
            <span className="text-[11px] text-muted-foreground">
              {data.generatedAt === null ? unknown : formatFull(data.generatedAt)}
              {" · "}
              {data.range ? `${formatFull(data.range.from)} – ${formatFull(data.range.to)}` : unknown}
              {" · "}
              {t(`agentSnapshot.views.${data.view}` as never)}
              {" · "}
              {t("agentSnapshot.filterTotal", { count: data.filter.total })}
            </span>
          </div>
          <div className="flex flex-wrap items-center gap-1.5">
            {([["agentSnapshot.copyMarkdown", markdown], ["agentSnapshot.copyJson", json]] as const).map(([key, text]) => (
              <Button
                key={key} type="button" variant="outline" size="sm" className={ACTION}
                aria-label={t(key)} onClick={() => void copy(text)}
              >
                <Copy className="size-3.5" aria-hidden="true" />
                <span>{t(key)}</span>
              </Button>
            ))}
            <Button
              type="button" variant="ghost" size="sm" className={ACTION}
              aria-expanded={preview}
              aria-label={previewLabel} onClick={() => setPreview((value) => !value)}
            >
              <PreviewIcon className="size-3.5" aria-hidden="true" />
              <span>{previewLabel}</span>
            </Button>
            {loading && (
              <span role="status" className="inline-flex items-center gap-1 text-[11px] text-muted-foreground">
                <Loader2 className="size-3.5 animate-spin" aria-hidden="true" />
                {t("agentSnapshot.previousLoading")}
              </span>
            )}
            <Button
              type="button" variant="outline" size="sm" className={ACTION}
              key={loading ? "cancel" : "compare"}
              disabled={!loading && !query} aria-label={compareLabel}
              onClick={loading ? cancelPrevious : loadPrevious}
            >
              <CompareIcon className="size-3.5" aria-hidden="true" />
              <span>{compareLabel}</span>
            </Button>
          </div>
        </div>
      </CardHeader>

      <CardContent className="grid min-w-0 grid-cols-1 gap-2 px-3 py-2 text-xs">
        {prev.status === "not_requested" && (
          <p className="text-[11px] text-muted-foreground">{t("agentSnapshot.previousNotRequested")}</p>
        )}
        {prev.status === "failed" && (
          <p role="alert" className="flex items-start gap-1.5 text-[11px] text-destructive">
            <AlertTriangle className="mt-0.5 size-3.5 shrink-0" aria-hidden="true" />
            {t("agentSnapshot.previousFailed")}
          </p>
        )}
        {prev.status === "canceled" && (
          <p role="status" className="text-[11px] text-muted-foreground">{t("agentSnapshot.previousCanceled")}</p>
        )}
        {!query && (
          <p className="text-[11px] text-muted-foreground">{t("agentSnapshot.issueCodes.invalidRange")}</p>
        )}
        {previousReady && (
          <div className="flex min-w-0 flex-wrap items-center gap-x-3 gap-y-1 text-[11px] tabular-nums">
            <span>
              {t("agentSnapshot.previous.previousLabel")}:{" "}
              {prev.range ? `${formatFull(prev.range.from)} – ${formatFull(prev.range.to)}` : unknown}
            </span>
            {display.previous?.map((row) => <span key={row}>{row}</span>)}
            {prev.truncated && (
              <span className="text-status-warning-ink">
                {t("agentSnapshot.issueCodes.previousTruncated")}
              </span>
            )}
          </div>
        )}

        {preview && (
          <pre
            dir="auto" aria-label={t("agentSnapshot.previewLabel")}
            className="max-h-72 max-w-full overflow-auto whitespace-pre-wrap break-words rounded-md bg-muted p-2 text-[11px] leading-relaxed"
          >
            {markdown}
          </pre>
        )}

        <div className="flex min-w-0 items-center gap-2">
          <Button
            type="button" variant="ghost" size="sm" className="h-6 px-1.5 text-[11px]"
            aria-expanded={open} onClick={() => setOpen((value) => !value)}
          >
            {t(open ? "agentSnapshot.hideDetails" : "agentSnapshot.details")}
          </Button>
          {!open && (
            <span className="min-w-0 break-words text-[11px] text-muted-foreground">
              {t("agentSnapshot.description")}
            </span>
          )}
        </div>

        {open && (
          <div className="grid min-w-0 gap-2 border-t pt-2">
            <section className="grid min-w-0 gap-1">
              <h4 className="text-[11px] font-medium text-muted-foreground">
                {t("agentSnapshot.filterCounts")} · {t("agentSnapshot.filterTotal", { count: data.filter.total })}
              </h4>
              <div className="flex flex-wrap gap-1">
                {FILTER_FIELDS.map((dimension) => (
                  <span key={dimension} className="rounded-md border px-1.5 py-0.5 text-[11px] tabular-nums">
                    {t(`agentSnapshot.dimensions.${dimension}` as never)}: {data.filter[dimension]}
                  </span>
                ))}
              </div>
            </section>

            <section className="grid min-w-0 gap-1">
              <h4 className="text-[11px] font-medium text-muted-foreground">{t("agentSnapshot.keyData")}</h4>
              <dl className="grid grid-cols-2 gap-x-3 gap-y-1 sm:grid-cols-3 lg:grid-cols-4">
                {metrics.map(({ label, value }) => (
                  <div key={label} className="flex min-w-0 items-baseline gap-1 text-[11px]">
                    <dt className="truncate text-muted-foreground">{label}</dt>
                    <dd className="reading ml-auto truncate font-medium tabular-nums">{value}</dd>
                  </div>
                ))}
              </dl>
            </section>

            {providerList(data, t("agentSnapshot.providers"))}
            {previousReady && providerList(prev, t("agentSnapshot.previous.providers"))}

            {previousReady && contributions && (
              <Collapsible
                open={contributionsOpen}
                onOpenChange={setContributionsOpen}
                className="min-w-0 rounded-md border"
              >
                <CollapsibleTrigger className="flex w-full items-center px-2 py-1 text-start text-[11px] font-medium text-muted-foreground hover:bg-accent">
                  {translate("analytics:contributions.title")}
                </CollapsibleTrigger>
                <CollapsibleContent>
                  <div className="grid min-w-0 gap-1.5 border-t px-2 py-1.5 text-[11px]">
                    {display.contributions(contributions).map(({ kind, label, total, reason, parts }) => reason !== null ? (
                      <p key={kind} className="min-w-0 break-words text-muted-foreground">{label}: {reason}</p>
                    ) : (
                      <section key={kind} className="grid min-w-0 gap-0.5">
                        <div className="flex min-w-0 flex-wrap items-baseline gap-x-1.5">
                          <span className="font-medium">{label}</span>
                          <span className="text-muted-foreground">{translate("analytics:contributions.totalDelta")}</span>
                          <span className="tabular-nums">{total}</span>
                        </div>
                        {parts.map((part) => (
                          <div key={part.label} className="flex min-w-0 flex-wrap items-center gap-1">
                            <span className="text-muted-foreground">{part.label}</span>
                            {part.items.map((item) => (
                              <span key={item} className="rounded border px-1 tabular-nums">{item}</span>
                            ))}
                          </div>
                        ))}
                        {!parts.length && <p className="text-muted-foreground">{translate("analytics:contributions.noChange")}</p>}
                        {kind === "failed" && contributions.failedSplitReason !== null && (
                          <p className="min-w-0 break-words text-status-warning-ink">
                            {translate("analytics:contributions.missingDenominator")}
                          </p>
                        )}
                      </section>
                    ))}
                    <p className="min-w-0 break-words text-muted-foreground">
                      {translate("analytics:contributions.note", {
                        omitted: contributions.omittedProviders, unmatched: contributions.unmatchedProviders,
                      })}
                    </p>
                  </div>
                </CollapsibleContent>
              </Collapsible>
            )}

            <SnapshotHistory data={data} />

            <section className="grid min-w-0 gap-1">
              <h4 className="text-[11px] font-medium text-muted-foreground">{t("agentSnapshot.definitions")}</h4>
              <ul className="grid list-disc gap-0.5 pl-4 text-[11px] leading-relaxed text-muted-foreground">
                {data.definitions.map((definition) => (
                  <li key={definition}>{t(`agentSnapshot.definitionItems.${definition}` as never)}</li>
                ))}
              </ul>
            </section>

            <section className="grid min-w-0 gap-1">
              <h4 className="text-[11px] font-medium text-muted-foreground">{t("agentSnapshot.issues")}</h4>
              {data.issues.length === 0 ? (
                <p className="text-[11px] text-muted-foreground">{t("agentSnapshot.noIssues")}</p>
              ) : (
                <ul className="grid min-w-0 gap-1 text-[11px]">
                  {data.issues.map((issue) => (
                    <li key={issue} className="min-w-0 break-words">
                      {issueText(issue, data, translate)}
                    </li>
                  ))}
                </ul>
              )}
            </section>
          </div>
        )}
      </CardContent>
    </Card>
  )
}

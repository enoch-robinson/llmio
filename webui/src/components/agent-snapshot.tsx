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
  type AgentSnapshotKeyData,
  type AgentSnapshotPreviousInput,
  type AgentSnapshotProviderGroup,
  type SnapshotTranslate,
} from "@/lib/agent-snapshot"
import type { AnalyticsFilter } from "@/lib/analytics"
import { formatCost, formatFull } from "@/lib/format"
import { copyToClipboard } from "@/lib/utils"

export interface AgentSnapshotProps {
  stats: StatsResult
  filter: AnalyticsFilter
  view: string
}

const NOT_REQUESTED: AgentSnapshotPreviousInput = { status: "not_requested" }
const DIMENSIONS = ["provider", "model", "key", "name", "ua", "status"] as const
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
  const keyRef = useRef(comparisonKey)
  keyRef.current = comparisonKey
  const lastKeyRef = useRef(comparisonKey)
  const query = useMemo(() => buildPreviousPeriodQuery(stats.range, filter), [stats.range, filter])
  const priorRange = useMemo(() => previousRange(stats.range), [stats.range])
  const controllerRef = useRef<AbortController | null>(null)
  const requestIdRef = useRef(0)
  const [previous, setPrevious] = useState<AgentSnapshotPreviousInput>(NOT_REQUESTED)
  const [open, setOpen] = useState(false)
  const [preview, setPreview] = useState(false)
  const [contributionsOpen, setContributionsOpen] = useState(false)

  useEffect(() => {
    if (lastKeyRef.current === comparisonKey) return
    lastKeyRef.current = comparisonKey
    controllerRef.current?.abort()
    controllerRef.current = null
    requestIdRef.current += 1
    setPrevious(NOT_REQUESTED)
  }, [comparisonKey])

  useEffect(() => () => {
    controllerRef.current?.abort()
    requestIdRef.current += 1
  }, [])

  const effectivePrevious = lastKeyRef.current === comparisonKey ? previous : NOT_REQUESTED
  const data = useMemo(
    () => buildAgentSnapshot({ stats, filter, view, previous: effectivePrevious }),
    [stats, filter, view, effectivePrevious]
  )
  const markdown = useMemo(() => renderAgentSnapshotMarkdown(data, translate), [data, translate])
  const json = useMemo(() => renderAgentSnapshotJson(data), [data])

  const loadPrevious = useCallback(async () => {
    if (!query || !priorRange) return
    const keyAtStart = comparisonKey
    controllerRef.current?.abort()
    const controller = new AbortController()
    controllerRef.current = controller
    const requestId = ++requestIdRef.current
    setPrevious({ status: "loading", range: priorRange })
    try {
      const fetched = await getStats(query, controller.signal)
      if (controller.signal.aborted || requestIdRef.current !== requestId || keyRef.current !== keyAtStart) return
      if (fetched.range?.from !== priorRange.from || fetched.range?.to !== priorRange.to) {
        setPrevious({ status: "failed", range: priorRange })
        return
      }
      setPrevious({ status: "ready", stats: periodStats(fetched), range: priorRange })
    } catch {
      if (controller.signal.aborted || requestIdRef.current !== requestId || keyRef.current !== keyAtStart) return
      // Never surface raw error text.
      setPrevious({ status: "failed", range: priorRange })
    } finally {
      if (controllerRef.current === controller) controllerRef.current = null
    }
  }, [comparisonKey, priorRange, query])

  const cancelPrevious = () => {
    if (!priorRange) return
    controllerRef.current?.abort()
    controllerRef.current = null
    requestIdRef.current += 1
    setPrevious({ status: "canceled", range: priorRange })
  }

  const copy = async (text: string) => {
    try {
      await copyToClipboard(text)
      toast.success(t("agentSnapshot.copied"))
    } catch {
      toast.error(t("agentSnapshot.copyFailed"))
    }
  }

  const k = data.keyData
  const prev = data.previous
  const prevKey = prev.keyData
  const unknown = t("agentSnapshot.unknown")
  const rate = (value: number | null) => value === null ? unknown : `${value.toFixed(1)}%`
  const num = (value: number | null) => value === null ? unknown : String(value)
  const signed = (value: number | null, digits: number) =>
    value === null ? unknown : `${value > 0 ? "+" : ""}${value.toFixed(digits)}`
  const cost = (key: AgentSnapshotKeyData) =>
    key.mixedCurrency ? t("agentSnapshot.mixedCurrencyNoCost")
      : key.cost === null || key.currency === null ? unknown
      : `${formatCost(key.cost, key.currency)} (${key.currency})`
  const providerText = (group: AgentSnapshotProviderGroup) => [
    translate("agentSnapshot.providerAnonymous", { index: group.aliasIndex }),
    `${t("agentSnapshot.metrics.total")} ${group.total}`,
    `${t("agentSnapshot.metrics.finished")} ${group.finished}`,
    `${t("agentSnapshot.metrics.failed")} ${group.failed}`,
    `${t("agentSnapshot.metrics.successRate")} ${rate(group.successRate)}`,
    `${t("agentSnapshot.metrics.totalTokens")} ${group.totalTokens}`,
    `${t("agentSnapshot.metrics.firstChunkP95")} ${num(group.p95FirstChunkMs)}`,
    `${t("agentSnapshot.metrics.totalRetries")} ${group.retries}`,
    `${t("agentSnapshot.metrics.avgTps")} ${num(group.avgTps)}`,
  ].join(" · ")
  const metrics: [string, string][] = [
    [t("agentSnapshot.metrics.total"), String(k.total)],
    [t("agentSnapshot.metrics.finished"), String(k.finished)],
    [t("agentSnapshot.metrics.success"), String(k.success)],
    [t("agentSnapshot.metrics.failed"), String(k.failed)],
    [t("agentSnapshot.metrics.running"), String(k.running)],
    [t("agentSnapshot.metrics.successRate"), rate(k.successRate)],
    [t("agentSnapshot.metrics.totalTokens"), String(k.totalTokens)],
    [t("agentSnapshot.metrics.cacheHitRate"), rate(k.cacheHitRate)],
    [t("agentSnapshot.metrics.totalRetries"), String(k.totalRetries)],
    [t("agentSnapshot.metrics.avgRetries"), num(k.avgRetries)],
    [t("agentSnapshot.metrics.cost"), cost(k)],
    [t("agentSnapshot.metrics.firstChunkP95"), num(k.firstChunkMs.p95)],
    [t("agentSnapshot.metrics.tpsAvg"), num(k.tps.avg)],
  ]
  const previousReady = prev.status === "ready" && prevKey !== null
  const isRetry = prev.status === "failed" || prev.status === "canceled"

  const contributionSigned = (value: number | null, digits: number, suffix = "") =>
    value === null ? unknown : `${value > 0 ? "+" : ""}${value.toFixed(digits)}${suffix}`
  const contributions = data.contributions
  const contributionDelta = (kind: "failed" | "tokens" | "cost", value: number | null) => {
    if (value === null) return unknown
    const digits = kind === "cost" ? 4 : 0
    const text = contributionSigned(value, digits)
    return kind === "cost" && contributions?.currency ? `${text} ${contributions.currency}` : text
  }
  const contributionItem = (
    kind: "failed" | "tokens" | "cost",
    item: { aliasIndex: number; delta: number; traffic?: number | null; rate?: number | null; rateDelta?: number | null }
  ) => {
    const showBreakdown = kind === "failed" && (item.traffic != null || item.rate != null)
    return (
      <span key={`${kind}_${item.aliasIndex}`} className="rounded border px-1 tabular-nums">
        {translate("agentSnapshot.providerAnonymous", { index: item.aliasIndex })}{" "}
        {contributionDelta(kind, item.delta)}
        {showBreakdown && ` (${[
          `${translate("analytics:contributions.traffic")} ${contributionSigned(item.traffic ?? null, 2)}`,
          `${translate("analytics:contributions.rateEffect")} ${contributionSigned(item.rate ?? null, 2)}`,
          `${translate("analytics:contributions.rateDelta")} ${contributionSigned(item.rateDelta ?? null, 1, "pp")}`,
        ].join(" · ")})`}
      </span>
    )
  }
  const providerList = (
    groups: AgentSnapshotProviderGroup[],
    omitted: number,
    count: number,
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
              aria-label={t(preview ? "agentSnapshot.hidePreview" : "agentSnapshot.preview")}
              onClick={() => setPreview((value) => !value)}
            >
              {preview ? <EyeOff className="size-3.5" aria-hidden="true" /> : <Eye className="size-3.5" aria-hidden="true" />}
              <span>{t(preview ? "agentSnapshot.hidePreview" : "agentSnapshot.preview")}</span>
            </Button>
            {prev.status === "loading" ? (
              <>
                <span role="status" className="inline-flex items-center gap-1 text-[11px] text-muted-foreground">
                  <Loader2 className="size-3.5 animate-spin" aria-hidden="true" />
                  {t("agentSnapshot.previousLoading")}
                </span>
                <Button
                  type="button" variant="outline" size="sm" className={ACTION}
                  aria-label={t("agentSnapshot.cancelPrevious")} onClick={cancelPrevious}
                >
                  <X className="size-3.5" aria-hidden="true" />
                  <span>{t("agentSnapshot.cancelPrevious")}</span>
                </Button>
              </>
            ) : (
              <Button
                type="button" variant="outline" size="sm" className={ACTION}
                disabled={!query} aria-label={t(isRetry ? "agentSnapshot.retryPrevious" : "agentSnapshot.comparePrevious")}
                onClick={() => void loadPrevious()}
              >
                <History className="size-3.5" aria-hidden="true" />
                <span>{t(isRetry ? "agentSnapshot.retryPrevious" : "agentSnapshot.comparePrevious")}</span>
              </Button>
            )}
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
            <span>
              {t("agentSnapshot.previous.total")} {prevKey.total}
              {prev.comparison && ` (${signed(prev.comparison.totalDelta, 0)} / ${
                prev.comparison.totalPct === null ? unknown : `${signed(prev.comparison.totalPct, 1)}%`
              })`}
            </span>
            <span>{t("agentSnapshot.metrics.finished")} {prevKey.finished}</span>
            <span>{t("agentSnapshot.metrics.failed")} {prevKey.failed}</span>
            <span>
              {t("agentSnapshot.previous.successRate")} {rate(prevKey.successRate)}
              {prev.comparison && ` (${signed(prev.comparison.successRateDelta, 1)})`}
            </span>
            <span>
              {t("agentSnapshot.previous.tokens")} {prevKey.totalTokens}
              {prev.comparison && ` (${signed(prev.comparison.totalTokensDelta, 0)} / ${
                prev.comparison.totalTokensPct === null ? unknown : `${signed(prev.comparison.totalTokensPct, 1)}%`
              })`}
            </span>
            <span>
              {t("agentSnapshot.previous.cost")} {cost(prevKey)}
              {prev.comparison && ` (${signed(prev.comparison.costDelta, 4)})`}
            </span>
            <span>
              {t("agentSnapshot.previous.p95FirstChunk")} {num(prevKey.firstChunkMs.p95)}
              {prev.comparison && ` (${signed(prev.comparison.firstChunkP95Delta, 2)})`}
            </span>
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
                {DIMENSIONS.map((dimension) => (
                  <span key={dimension} className="rounded-md border px-1.5 py-0.5 text-[11px] tabular-nums">
                    {t(`agentSnapshot.dimensions.${dimension}` as never)}: {data.filter[dimension]}
                  </span>
                ))}
              </div>
            </section>

            <section className="grid min-w-0 gap-1">
              <h4 className="text-[11px] font-medium text-muted-foreground">{t("agentSnapshot.keyData")}</h4>
              <dl className="grid grid-cols-2 gap-x-3 gap-y-1 sm:grid-cols-3 lg:grid-cols-4">
                {metrics.map(([label, value]) => (
                  <div key={label} className="flex min-w-0 items-baseline gap-1 text-[11px]">
                    <dt className="truncate text-muted-foreground">{label}</dt>
                    <dd className="reading ml-auto truncate font-medium tabular-nums">{value}</dd>
                  </div>
                ))}
              </dl>
            </section>

            {providerList(data.providerGroups, data.providerGroupsOmitted, data.providerCount, t("agentSnapshot.providers"))}

            {previousReady && providerList(
              prev.providerGroups, prev.providerGroupsOmitted, prev.providerCount, t("agentSnapshot.previous.providers")
            )}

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
                  {(["failed", "tokens", "cost"] as const).map((kind) => {
                    const metric = kind === "failed" ? contributions.failed
                      : kind === "tokens" ? contributions.tokens : contributions.cost
                    const label = translate(`analytics:contributions.metrics.${kind}`)
                    if (metric.reason !== null) {
                      return (
                        <p key={kind} className="min-w-0 break-words text-muted-foreground">
                          {label}: {translate(`analytics:contributions.reasons.${metric.reason}`)}
                        </p>
                      )
                    }
                    const hasOther = metric.otherDelta !== null && metric.otherDelta !== 0
                    return (
                      <section key={kind} className="grid min-w-0 gap-0.5">
                        <div className="flex min-w-0 flex-wrap items-baseline gap-x-1.5">
                          <span className="font-medium">{label}</span>
                          <span className="text-muted-foreground">
                            {translate("analytics:contributions.totalDelta")}
                          </span>
                          <span className="tabular-nums">
                            {contributionDelta(kind, metric.totalDelta)}
                          </span>
                        </div>
                        {metric.increases.length > 0 && (
                          <div className="flex min-w-0 flex-wrap items-center gap-1">
                            <span className="text-muted-foreground">
                              {translate("analytics:contributions.increase")}
                            </span>
                            {metric.increases.map((item) => contributionItem(kind, item))}
                          </div>
                        )}
                        {metric.decreases.length > 0 && (
                          <div className="flex min-w-0 flex-wrap items-center gap-1">
                            <span className="text-muted-foreground">
                              {translate("analytics:contributions.decrease")}
                            </span>
                            {metric.decreases.map((item) => contributionItem(kind, item))}
                          </div>
                        )}
                        {hasOther && (
                          <div className="flex min-w-0 flex-wrap items-center gap-1">
                            <span className="text-muted-foreground">
                              {translate("analytics:contributions.other")}
                            </span>
                            <span className="rounded border px-1 tabular-nums">
                              {contributionDelta(kind, metric.otherDelta)}
                            </span>
                          </div>
                        )}
                        {metric.increases.length === 0 && metric.decreases.length === 0 && !hasOther && (
                          <p className="text-muted-foreground">
                            {translate("analytics:contributions.noChange")}
                          </p>
                        )}
                        {kind === "failed" && contributions.failedSplitReason !== null && (
                          <p className="min-w-0 break-words text-status-warning-ink">
                            {translate("analytics:contributions.missingDenominator")}
                          </p>
                        )}
                      </section>
                    )
                  })}
                  <p className="min-w-0 break-words text-muted-foreground">
                    {translate("analytics:contributions.note", {
                      omitted: contributions.omittedProviders,
                      unmatched: contributions.unmatchedProviders,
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

export default AgentSnapshot

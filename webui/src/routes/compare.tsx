import { PageContainer, PageHeader, PageContent } from "@/components/page"
import { useCallback, useMemo, useState } from "react"
import { Link, useSearchParams } from "react-router-dom"
import { useTranslation } from "react-i18next"
import { toast } from "sonner"
import { AlertTriangle, ArrowLeft, CircleDot, Copy, FileJson, Wrench } from "lucide-react"

import { StatusMark } from "@/components/status-mark"
import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/ui/button"
import { Card, CardContent, CardHeader, CardTitle } from "@/components/ui/card"
import { getChatIO, getLogById, type ChatIO, type ChatLog } from "@/lib/api"
import {
  MAX_COMPARE,
  commonPrefixEntries,
  describePrefix,
  divergenceOf,
  extractStructure,
  toEntries,
  type PromptEntry,
  type PromptStructure,
} from "@/lib/compare"
import { formatDurationNs, formatNumber, formatPercent, formatFull } from "@/lib/format"
import {
  buildCompareDiagnostic,
  renderCompareDiagnosticMarkdown,
  type DiagnosticTranslate,
} from "@/lib/log-diagnostic"
import { cacheCounts } from "@/lib/log-cache"
import { canViewChatIO } from "@/lib/logs"
import { cacheRate } from "@/lib/logs-columns"
import { useKeyedResource } from "@/lib/use-resource"
import { copyToClipboard } from "@/lib/utils"
import { LogCacheComparison, ResponseCacheComparison } from "./compare-cache"

type Item = {
  id: number
  log: ChatLog | null
  io: ChatIO | null
  structure: PromptStructure
  /** 加载失败的原因，用于把"取不到"与"没记录"区分开 */
  error: string | null
}

const EMPTY_ITEMS: Item[] = []

async function loadLogs(ids: number[]): Promise<Item[]> {
  const results = await Promise.allSettled(ids.map(id => getLogById(id)))
  return results.map((result, index) => ({
    id: ids[index],
    log: result.status === "fulfilled" ? result.value : null,
    io: null,
    structure: { tools: [], system: null, messages: [] },
    error: result.status === "rejected" ? String(result.reason) : null,
  }))
}

function loadInputs(items: Item[]) {
  return Promise.all(items.map(async (item): Promise<Item> => {
    if (!item.log || !canViewChatIO(item.log)) return item
    try {
      const io = await getChatIO(item.id)
      return { ...item, io, structure: extractStructure(io.Input) }
    } catch (error) {
      return { ...item, error: String(error) }
    }
  }))
}

function hasDiagnostics({ log }: Item) {
  const details = log?.prompt_tokens_details
  return details?.responses_diagnostic != null || details?.stream_terminal != null || details?.cache_invalid != null
}

export default function ComparePage() {
  const { t } = useTranslation(["compare", "common", "logs"])
  const translate = useCallback<DiagnosticTranslate>(
    (key, options) =>
      options ? String(t(key as never, options as never)) : String(t(key as never)),
    [t]
  )
  const [searchParams] = useSearchParams()
  const raw = searchParams.get("ids") ?? ""
  const ids = useMemo(() => {
    const unique = new Set<number>()
    for (const part of raw.split(",")) {
      const id = Number(part.trim())
      if (Number.isInteger(id) && id > 0) unique.add(id)
      if (unique.size === MAX_COMPARE) break
    }
    return [...unique]
  }, [raw])

  const { data: logs, loading: loadingLogs, retry } = useKeyedResource(loadLogs, ids.length ? ids : undefined)
  const [requestedInputs, setRequestedInputs] = useState<Item[]>()
  const showDiagnostics = logs?.some(hasDiagnostics)
  const metadataOnly = !!showDiagnostics && requestedInputs !== logs
  const inputs = useKeyedResource(loadInputs, metadataOnly ? undefined : logs)
  const loading = loadingLogs || (!metadataOnly && inputs.loading)
  const items = (metadataOnly ? logs : inputs.data) ?? EMPTY_ITEMS
  const responsePair = items.length === 2 && items.every(item => (item.log?.Style || item.io?.Style) === "openai-res")

  // 只对有内容的请求做前缀分析：一条没记录 IO 的请求会把前缀误算成 0
  const { enoughToCompare, missingCount, prefixEntries, rows } = useMemo(() => {
    const valid = items.filter((item) => toEntries(item.structure).length > 0)
    const enoughToCompare = valid.length >= 2
    const length = enoughToCompare ? commonPrefixEntries(valid.map((item) => item.structure)) : 0
    return {
      enoughToCompare,
      missingCount: items.length - valid.length,
      prefixEntries: length ? toEntries(valid[0].structure).slice(0, length) : [],
      rows: items.map((item) => ({ item, divergence: divergenceOf(item.structure, length) })),
    }
  }, [items])
  const overview = metadataOnly || responsePair
  const prefixLen = prefixEntries.length
  const copyDiagnostic = async () => {
    try {
      // 只有点击复制时才构造诊断包，避免页面加载/重载就预先渲染 Markdown。
      const diagnosticMarkdown = renderCompareDiagnosticMarkdown(
        buildCompareDiagnostic(
          items.map((item) => ({
            log: item.log,
            io: item.io,
            structure: item.structure,
            failed: item.error !== null,
          })),
          metadataOnly
        ),
        translate
      )
      await copyToClipboard(diagnosticMarkdown)
      toast.success(t("diagnostic.copied"))
    } catch {
      toast.error(t("diagnostic.copyFailed"))
    }
  }

  return (
    <PageContainer>
      <PageHeader title={t("title", { count: items.length })}>
        <Button variant="ghost" size="sm" className="h-8 gap-1 text-xs" asChild>
          <Link to="/logs">
            <ArrowLeft className="size-3.5" aria-hidden="true" />
            {t("back")}
          </Link>
        </Button>
        <Button
          variant="outline"
          size="sm"
          className="h-8 gap-1 text-xs"
          disabled={items.length === 0}
          onClick={() => void copyDiagnostic()}
        >
          <Copy className="size-3.5" aria-hidden="true" />
          {t("diagnostic.copy")}
        </Button>
        <Button variant="outline" size="sm" className="h-8 text-xs" onClick={retry}>
          {t("reload")}
        </Button>
      </PageHeader>

      {ids.length === 0 ? (
        <Card>
          <CardContent className="flex flex-col items-center gap-1 py-16 text-center">
            <p className="text-sm font-medium">{t("empty.no_ids")}</p>
            <Link to="/logs" className="text-xs text-primary underline-offset-2 hover:underline">
              {t("empty.go_logs")}
            </Link>
          </CardContent>
        </Card>
      ) : loading ? (
        /* 骨架对读屏等于空白：不声明 role="status"，"正在读取"与"没有可对比的
           请求"在无障碍树上就是同一件事。这一页的失败是逐条的（allSettled +
           卡片内原文），因此这里只差一个可读的加载声明。 */
        <div role="status" aria-busy="true" className="space-y-3">
          <span className="sr-only">{t("common:loading")}</span>
          <div className="h-24 animate-pulse rounded-lg bg-muted" />
          <div className="h-64 animate-pulse rounded-lg bg-muted" />
        </div>
      ) : (
        <PageContent className="space-y-3">
          {showDiagnostics && (
            <LogCacheComparison items={items}>
              {metadataOnly && items.filter(item => item.log && canViewChatIO(item.log)).length >= 2 && (
                <Button variant="outline" size="sm" onClick={() => setRequestedInputs(logs)}>
                  {t("continuity.loadInputs")}
                </Button>
              )}
            </LogCacheComparison>
          )}
          {!overview && missingCount > 0 && (
            <div className="inset-surface flex items-start gap-1.5 rounded-md border border-border bg-accent/40 px-3 py-1.5 text-sm">
              <AlertTriangle className="mt-0.5 size-4 shrink-0 text-status-warning-ink" aria-hidden="true" />
              <span>{t("partial", { missing: missingCount, total: items.length })}</span>
            </div>
          )}

          {metadataOnly ? null : responsePair ? (
            <ResponseCacheComparison first={items[0]} second={items[1]} />
          ) : (
            <Card>
              <CardHeader>
                <CardTitle className="text-sm font-medium">{t("prefix.title")}</CardTitle>
              </CardHeader>
              <CardContent className="space-y-3">
                {!enoughToCompare ? (
                  <p className="text-sm text-muted-foreground">{t("prefix.insufficient")}</p>
                ) : prefixLen === 0 ? (
                  <p className="text-sm text-muted-foreground">{t("prefix.none")}</p>
                ) : (
                  <>
                    <div className="flex flex-wrap items-baseline gap-x-6 gap-y-1">
                      <div>
                        <span className="text-xs text-muted-foreground">{t("prefix.length")}</span>
                        <div className="text-2xl font-semibold">{prefixLen}</div>
                      </div>
                      <div className="text-sm text-muted-foreground">
                        {t("prefix.composition", describePrefix(prefixEntries))}
                      </div>
                    </div>
                    <EntryList entries={prefixEntries} max={8} />
                    <p className="text-[11px] text-muted-foreground">{t("prefix.note")}</p>
                  </>
                )}
              </CardContent>
            </Card>
          )}
          <Card>
            <CardHeader>
              <CardTitle className="text-sm font-medium">{t(overview ? "continuity.overview" : "diverge.title")}</CardTitle>
            </CardHeader>
            <CardContent className="overflow-x-auto">
              <table className="w-full min-w-[860px] text-sm">
                <thead>
                  <tr className="border-b border-border text-left text-[11px] tracking-wide text-muted-foreground uppercase">
                    <th className="py-1.5 pr-3 font-normal">{t("table.id")}</th>
                    <th className="py-1.5 pr-3 font-normal">{t("table.status")}</th>
                    <th className="py-1.5 pr-3 font-normal">{t("table.model")}</th>
                    {!overview && <th className="py-1.5 pr-3 font-normal">{t("table.diverge")}</th>}
                    <th className="py-1.5 pr-3 font-normal">{t("table.cache")}</th>
                    <th className="py-1.5 pr-3 text-right font-normal">{t("table.tokens")}</th>
                    <th className="py-1.5 pr-3 text-right font-normal">{t("table.tps")}</th>
                    <th className="py-1.5 text-right font-normal">{t("table.first_chunk")}</th>
                  </tr>
                </thead>
                <tbody>
                  {rows.map(({ item, divergence: d }) => {
                    const counts = item.log && cacheCounts(item.log)
                    const rate = item.log && counts && cacheRate(item.log, counts)
                    return (
                      <tr key={item.id} className="border-b border-border/60 last:border-0">
                        <td className="reading py-1.5 pr-3 text-xs">
                          <Link to={`/logs/${item.id}/chat-io`} className="text-primary underline-offset-2 hover:underline">
                            #{item.id}
                          </Link>
                        </td>
                        <td className="py-1.5 pr-3">
                          {item.log ? (
                            <StatusMark
                              status={item.log.Status}
                              label={t(`common:status.${item.log.Status}` as never, { defaultValue: item.log.Status })}
                            />
                          ) : (
                            <span className="text-xs text-muted-foreground">{t("table.missing")}</span>
                          )}
                        </td>
                        <td className="max-w-[140px] truncate py-1.5 pr-3 text-xs" title={item.log?.Name}>
                          {item.log?.Name ?? "-"}
                        </td>
                        {!overview && <td className="py-1.5 pr-3 text-xs">
                          {item.error ? (
                            <span className="text-status-critical-ink">{t("table.load_failed")}</span>
                          ) : !enoughToCompare || d.total === 0 ? (
                            <span className="text-muted-foreground">—</span>
                          ) : d.divergesAt === null ? (
                            <span className="text-status-good-ink">{t("table.no_diverge")}</span>
                          ) : (
                            <span>
                              {t("table.from_entry", { n: d.divergesAt + 1 })}
                              {d.entry && (
                                <span className="text-muted-foreground">
                                  {" · "}
                                  {entryLabel(d.entry, t)}
                                </span>
                              )}
                            </span>
                          )}
                        </td>}
                        <td className="reading py-1.5 pr-3 text-xs">
                          {rate === null ? (
                            <span className="text-muted-foreground">
                              {counts?.read === "invalid" ? t("logs:cache.invalid")
                                : item.log && item.log.prompt_tokens > 0 ? t("logs:table.cache_unreported") : "—"}
                            </span>
                          ) : (
                            formatPercent(rate, 0)
                          )}
                        </td>
                        <td className="reading py-1.5 pr-3 text-right text-xs">
                          {item.log ? formatNumber(item.log.total_tokens) : "-"}
                        </td>
                        <td className="reading py-1.5 pr-3 text-right text-xs">
                          {item.log?.Tps ? item.log.Tps.toFixed(1) : "-"}
                        </td>
                        <td className="reading py-1.5 text-right text-xs">
                          {item.log ? formatDurationNs(item.log.FirstChunkTime) : "-"}
                        </td>
                      </tr>
                    )
                  })}
                </tbody>
              </table>
            </CardContent>
          </Card>

          {!overview && (
            <div className="grid grid-cols-1 gap-3 xl:grid-cols-2">
              {rows.map(({ item, divergence }) => (
                <DivergenceCard
                  key={item.id}
                  item={item}
                  divergence={divergence}
                  comparable={enoughToCompare}
                />
              ))}
            </div>
          )}
        </PageContent>
      )}
    </PageContainer>
  )
}

function entryLabel(e: PromptEntry, t: (k: never, o?: never) => string): string {
  if (e.kind === "tool") return t("entry.tool" as never, { name: e.label } as never)
  if (e.kind === "system") return t("entry.system" as never)
  return t("entry.message" as never, { role: e.label } as never)
}

function kindIcon(kind: PromptEntry["kind"]) {
  if (kind === "tool") return <Wrench className="size-3" aria-hidden="true" />
  if (kind === "system") return <FileJson className="size-3" aria-hidden="true" />
  return <CircleDot className="size-3" aria-hidden="true" />
}

/**
 * 条目列表。
 *
 * 直接标注每一条的种类与名称，而不是只靠颜色区分——颜色在色盲下不可依赖，
 * 而"这是工具还是消息"恰恰是本页最关键的区分。
 */
function EntryRows({ entries, offset, variant }: {
  entries: PromptEntry[]
  offset: number
  variant: "secondary" | "outline"
}) {
  const { t } = useTranslation("compare")
  return entries.map((e, i) => (
    <li key={`${e.kind}-${e.label}-${i}`} className="flex items-center gap-2 text-xs">
      <span className="reading w-6 shrink-0 text-muted-foreground">{offset + i + 1}</span>
      <Badge variant={variant} className="shrink-0 gap-1 font-normal">
        {kindIcon(e.kind)}
        {entryLabel(e, t)}
      </Badge>
      <span className="min-w-0 flex-1 truncate text-muted-foreground" title={e.text}>
        {preview(e)}
      </span>
    </li>
  ))
}

function EntryList({ entries, max }: { entries: PromptEntry[]; max: number }) {
  const { t } = useTranslation("compare")
  return (
    <ol className="space-y-1.5">
      <EntryRows entries={entries.slice(0, max)} offset={0} variant="secondary" />
      {entries.length > max && (
        <li className="pl-8 text-[11px] text-muted-foreground">{t("more", { count: entries.length - max })}</li>
      )}
    </ol>
  )
}

/** 条目内容的简短预览。去掉用于比较的分隔符后截断。 */
function preview(e: PromptEntry): string {
  const body = e.text.includes("\u0000") ? e.text.split("\u0000").slice(1).join("\u0000") : e.text
  return body.replace(/\s+/g, " ").slice(0, 120)
}

function DivergenceCard({
  item,
  divergence: d,
  comparable,
}: {
  item: Item
  divergence: ReturnType<typeof divergenceOf>
  comparable: boolean
}) {
  const { t } = useTranslation("compare")
  const tail = d.divergesAt === null ? [] : toEntries(item.structure).slice(d.divergesAt)

  return (
    <Card className="min-w-0">
      <CardHeader>
        <CardTitle className="flex flex-wrap items-center gap-2 text-sm font-medium">
          <span className="reading">#{item.id}</span>
          {item.log && <span className="truncate font-normal text-muted-foreground">{item.log.Name}</span>}
          {item.log && (
            <span className="reading ml-auto text-[11px] font-normal text-muted-foreground">
              {formatFull(new Date(item.log.CreatedAt).getTime())}
            </span>
          )}
        </CardTitle>
      </CardHeader>
      <CardContent className="min-w-0 space-y-3">
        {item.error ? (
          <p className="text-xs text-status-critical-ink">{item.error}</p>
        ) : d.total === 0 ? (
          <p className="text-xs text-muted-foreground">{t("detail.no_content")}</p>
        ) : !comparable ? (
          <p className="text-xs text-muted-foreground">—</p>
        ) : d.divergesAt === null ? (
          <p className="text-xs text-status-good-ink">{t("detail.contains_prefix")}</p>
        ) : (
          <>
            <p className="text-xs text-muted-foreground">
              {t("detail.share", { n: d.divergesAt, total: d.total })}
            </p>
            <ol className="space-y-1.5 border-l border-border pl-3">
              <EntryRows entries={tail.slice(0, 12)} offset={d.prefixLen} variant="outline" />
            </ol>
            {tail.length > 12 && (
              <p className="pl-8 text-[11px] text-muted-foreground">{t("more", { count: tail.length - 12 })}</p>
            )}
          </>
        )}
      </CardContent>
    </Card>
  )
}

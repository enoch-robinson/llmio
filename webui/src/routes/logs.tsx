import { PageContainer, PageHeader, PageContent } from "@/components/page"
import { ActionButton, RowActions } from "@/components/row-actions"
import { useMemo, useState } from "react"
import { useLocation, useNavigate, useSearchParams } from "react-router-dom"
import { useTranslation } from "react-i18next"
import { toast } from "sonner"
import { AlertTriangle, ArrowLeft, ChevronLeft, ChevronRight, Columns3, GitCompareArrows, RefreshCw, Search, Trash2, X } from "lucide-react"

import { LogDetailSheet } from "@/components/log-detail-sheet"
import { MultiSelectFilter, type FilterOption } from "@/components/multi-select-filter"
import { RefreshSelect } from "@/components/refresh-select"
import { SessionInsights } from "@/components/session-insights"
import { StatusMark } from "@/components/status-mark"
import { ErrorState } from "@/components/state-views"
import { Button } from "@/components/ui/button"
import { Checkbox } from "@/components/ui/checkbox"
import { Dialog, DialogContent, DialogDescription, DialogHeader, DialogTitle } from "@/components/ui/dialog"
import { Input } from "@/components/ui/input"
import { Popover, PopoverContent, PopoverTrigger } from "@/components/ui/popover"
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select"
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "@/components/ui/table"
import { useAutoRefresh } from "@/hooks/use-auto-refresh"
import { useResource } from "@/lib/use-resource"
import { STATUS_VALUES, logDetailPath, uaQueryFields } from "@/lib/analytics"
import { readAnalysisState } from "@/lib/analysis-navigation"
import {
  cleanLogs,
  getAuthKeysList,
  getLogs,
  getModelOptions,
  getObservedProviderModels,
  getProviderTemplates,
  getProviders,
  type ChatLog,
} from "@/lib/api"
import { MAX_COMPARE } from "@/lib/compare"
import { compactNumber, formatFull, formatNumber } from "@/lib/format"
import { cacheMetadata, responsesFields, type CacheCount, type CacheMetadata } from "@/lib/log-cache"
import {
  activeMultiCount,
  canViewChatIO,
  applyMultiFilter,
  joinMulti,
  readMultiFilter,
  parseMulti,
  toggleMulti,
  type LogsMultiKey,
} from "@/lib/logs"
import {
  type LogColumn,
  LOG_COLUMNS,
  LOG_DEFAULT_VISIBLE_IDS,
  LOG_TOGGLEABLE_IDS,
  cacheRate,
  visibleColumns,
} from "@/lib/logs-columns"
import {
  refreshSecFor,
  readUiPrefs,
  withLogsColumns,
  withRefreshSec,
  writeUiPrefs,
  type UiPrefs,
} from "@/lib/prefs"
import { cn } from "@/lib/utils"


/** 自动刷新档位（秒）。0 表示关闭。 */
const LOGS_REFRESH_SECONDS = [0, 5, 10, 30, 60]

function namedOption(value: string): FilterOption {
  return { value, label: value }
}

const optionLoaders = {
  providerName: async () => (await getProviders()).map(p => namedOption(p.Name)),
  requestName: async () => (await getModelOptions()).map(m => namedOption(m.Name)),
  providerModel: async () => (await getObservedProviderModels()).map(namedOption),
  authKey: async () => (await getAuthKeysList()).map(k => ({ value: String(k.id), label: k.name })),
  style: async () => (await getProviderTemplates()).map(x => namedOption(x.type)),
}

function useLogOptions(enabled: boolean) {
  return {
    providerName: useResource(enabled ? optionLoaders.providerName : undefined),
    requestName: useResource(enabled ? optionLoaders.requestName : undefined),
    providerModel: useResource(enabled ? optionLoaders.providerModel : undefined),
    authKey: useResource(enabled ? optionLoaders.authKey : undefined),
    style: useResource(enabled ? optionLoaders.style : undefined),
  }
}

export default function LogsPage() {
  const { t } = useTranslation(["logs", "common", "layout"])
  const navigate = useNavigate()
  const location = useLocation()
  const analysis = useMemo(() => readAnalysisState(location.state), [location.state])

  const options = useLogOptions(!analysis)

  // 筛选与分页状态同步到 URL，浏览器返回时自动恢复，链接也可分享
  const [searchParams, setSearchParams] = useSearchParams()
  const page = Math.max(1, Number(searchParams.get("page")) || 1)
  const pageSize = Math.max(1, Number(searchParams.get("pageSize")) || 20)
  /**
   * 六个多选维度。URL 里的取值是逗号拼接的一串（与后端 splitCSV + IN 同口径），
   * 页面只认这一份**解析后**的结果：控件的取值、发给后端的参数、有没有在筛选，
   * 全部由它派生。若某处直接读原始串，就会出现"界面上没筛、请求里却带着 all"
   * 这种两处口径不一——而它不会报错，只会筛出意料之外的东西。
   */
  const multiFilter = useMemo(() => readMultiFilter((k) => searchParams.get(k)), [searchParams])
  const traceIdFilter = searchParams.get("traceId") ?? ""
  const sessionIdFilter = searchParams.get("sessionId") ?? ""
  const idFilter = searchParams.get("id") ?? ""

  const navigation = { replace: true, state: location.state }
  const updateParams = (update: (next: URLSearchParams) => void) => {
    setSearchParams((prev) => {
      const next = new URLSearchParams(prev)
      update(next)
      return next
    }, navigation)
  }
  const patchParams = (patch: Record<string, string | number>) => {
    updateParams((next) => {
      for (const [key, value] of Object.entries(patch)) {
        const text = String(value)
        if (!text || (key === "page" && text === "1") || (key === "pageSize" && text === "20")) {
          next.delete(key)
        } else {
          next.set(key, text)
        }
      }
    })
  }
  const toggleMultiFilter = (key: LogsMultiKey, value: string) => {
    updateParams((next) => {
      const current = parseMulti(next.get(key))
      applyMultiFilter(next, key, toggleMulti(current, value))
    })
  }
  const clearFilters = () => setSearchParams(new URLSearchParams(), navigation)
  const hasActiveFilter = activeMultiCount(multiFilter) > 0 || !!(traceIdFilter || sessionIdFilter || idFilter)

  const [detailLog, setDetailLog] = useState<ChatLog | null>(null)

  const [cleanType, setCleanType] = useState<"count" | "days">("count")
  const [cleanValue, setCleanValue] = useState("1000")
  const [cleanPhase, setCleanPhase] = useState<"closed" | "editing" | "saving" | "failed">("closed")
  const cleanLoading = cleanPhase === "saving"
  const cleanLabel = (type: typeof cleanType) => t(type === "count" ? "clean.by_count" : "clean.by_days")
  const retention = /^[1-9][0-9]*$/.test(cleanValue) ? Number(cleanValue) : NaN
  const retentionLimit = cleanType === "days" ? 365000 : Number.MAX_SAFE_INTEGER
  const validRetention = Number.isSafeInteger(retention) && retention <= retentionLimit

  /**
   * 对比选中项。用 Map 而非 Set 保存整条记录：
   * 选中需要跨页/跨筛选存活，而翻页后原记录已不在当前列表里，
   * 只留 ID 就没法再展示它的模型名等信息。
   */
  const [selected, setSelected] = useState<Map<number, ChatLog>>(new Map())

  // 自动刷新档位与可见列落 localStorage：三页共用一份偏好，刷新页面后仍在
  const [uiPrefs, setUiPrefs] = useState(() => readUiPrefs())
  const refreshSec = refreshSecFor(uiPrefs, "logs", LOGS_REFRESH_SECONDS)
  const columnIds = uiPrefs.logsColumns.length ? uiPrefs.logsColumns : LOG_DEFAULT_VISIBLE_IDS
  const cols = useMemo(() => visibleColumns(uiPrefs.logsColumns), [uiPrefs.logsColumns])

  const setPref = (next: UiPrefs) => {
    setUiPrefs(next)
    writeUiPrefs(next)
  }

  const analysisQuery = useMemo(() => {
    if (!analysis) return null
    const f = analysis.filter
    return {
      from: String(analysis.range.from),
      to: String(analysis.range.to),
      ...uaQueryFields(f.ua),
      providerName: f.provider.join(","),
      providerModel: f.model.join(","),
      name: f.name.join(","),
      authKeyId: f.key.join(","),
      status: analysis.view === "errors" ? "error" : f.status.join(","),
    }
  }, [analysis])

  const logsFilters = useMemo(
    () => analysisQuery ?? {
      // 空列表即"没筛"：拼出来是空串，于是这个参数根本不发
      providerName: joinMulti(multiFilter.providerName) || undefined,
      name: joinMulti(multiFilter.requestName) || undefined,
      providerModel: joinMulti(multiFilter.providerModel) || undefined,
      status: joinMulti(multiFilter.status) || undefined,
      style: joinMulti(multiFilter.style) || undefined,
      authKeyId: joinMulti(multiFilter.authKey) || undefined,
      traceId: traceIdFilter.trim() || undefined,
      sessionId: sessionIdFilter.trim() || undefined,
      id: idFilter.trim() || undefined,
    },
    [analysisQuery, multiFilter, traceIdFilter, sessionIdFilter, idFilter]
  )
  const queryKey = useMemo(
    () => JSON.stringify([page, pageSize, logsFilters]),
    [page, pageSize, logsFilters]
  )
  const load = useMemo(() => ({
    withSignal: async (signal: AbortSignal) => {
      const result = await getLogs(page, pageSize, logsFilters, signal)
      if (!signal.aborted) {
        setDetailLog(current => current && (result.data.find(log => log.ID === current.ID) ?? current))
      }
      return { ...result, queryKey }
    },
  }), [page, pageSize, logsFilters, queryKey])
  const { data: result, loading, error: loadError, stale, retry, poll } = useResource(load, { keep: "always" })
  useAutoRefresh(refreshSec, poll)
  const { data: logs = [], total = 0, inflight_total: inflightTotal, pages = 0 } = result ?? {}
  const isCurrentPage = result?.queryKey === queryKey && !stale
  const freshLogs = isCurrentPage ? logs : []
  const emptyPage = !loading && logs.length === 0
  const runningShown = freshLogs.filter((log) => log.Status === "running").length
  const runningTotal = inflightTotal ?? runningShown
  const selectableLogs = freshLogs.filter((log) => log.Status === "success")
  const selectedOnPage = selectableLogs.filter((log) => selected.has(log.ID)).length
  const partiallySelected = selectedOnPage > 0 && selectedOnPage < selectableLogs.length
  const pageSelectionLabel = selectedOnPage
    ? t("compare.clear_page")
    : t("compare.select_all", { max: MAX_COMPARE })

  const toggleSelection = (rows: ChatLog[], clear: boolean) => {
    const next = new Map(selected)
    for (const log of rows) {
      if (clear) next.delete(log.ID)
      else if (next.size < MAX_COMPARE) next.set(log.ID, log)
      else {
        toast.warning(t("compare.limit", { max: MAX_COMPARE }))
        break
      }
    }
    setSelected(next)
  }

  const compareIds = useMemo(() => [...selected.keys()].join(","), [selected])

  const handleCleanLogs = async () => {
    if (!validRetention || cleanLoading) return

    setCleanPhase("saving")
    try {
      const result = await cleanLogs({ type: cleanType, value: retention })
      toast.success(t("clean.success", { count: result.deleted_count }))
      setCleanPhase("closed")
      if (result.deleted_count > 0) setSelected(new Map())
      if (page > 1 && result.deleted_count > 0) patchParams({ page: 1 })
      else retry()
    } catch {
      setCleanPhase("failed")
    }
  }

  const analysisFilterEntries = useMemo(() => {
    if (!analysis) return []
    const fields = ["provider", "model", "name", "key", "status", "ua"] as const
    return fields
      .filter((field) => analysis.filter[field].length > 0)
      .map((field) => [field, analysis.filter[field].join(", ")] as const)
  }, [analysis])

  const renderMetric = (kind: NonNullable<LogColumn["kind"]>, log: ChatLog, counts: CacheMetadata) => {
    if (kind === "role") return t(log.Backup ? "role.backup" : "role.primary")
    if (kind === "status") {
      const status = STATUS_VALUES.find((s) => s === log.Status) ?? "unknown"
      const terminal = counts.streamTerminal
      return <>
        <StatusMark status={log.Status} label={t(`common:status.${status}`)} />
        {terminal && <span className={cn("block text-xs", terminal === "completed" ? "text-muted-foreground" : "text-status-warning-ink")}>
          {t("cache.streamTerminal")}: {t(`cache.terminal.${terminal}`)}
        </span>}
      </>
    }
    const rate = cacheRate(log, counts)
    const display = (value: CacheCount) => typeof value === "number" ? formatNumber(value)
      : value === "invalid" ? t("cache.invalid") : t("table.cache_unreported")
    const hint = [`${t("cache.read")}: ${display(counts.read)}`, `${t("cache.write")}: ${display(counts.write)}`]
    if (counts.ttl30m !== null) hint.push(`${t("cache.ttl30m")}: ${display(counts.ttl30m)}`)
    if (counts.ttl12h !== null) hint.push(`${t("cache.ttl12h")}: ${display(counts.ttl12h)}`)
    for (const [label, value] of responsesFields(counts, key => t(key as never))) hint.push(`${label}: ${value}`)
    const summary = rate !== null && typeof counts.read === "number"
      ? t("table.cache_value", { percent: rate.toFixed(0), tokens: compactNumber(counts.read) })
      : counts.read === "invalid" || log.prompt_tokens > 0 ? display(counts.read) : "—"
    return <span title={hint.join(" · ")} className={rate === null ? "text-muted-foreground" : undefined}>{summary}</span>
  }

  const exitAnalysisScope = () => {
    navigate("/logs", { replace: true, state: null })
  }

  /**
   * 一个多选筛选维度。
   *
   * 共享组件只认字符串，翻译留在这一层（本页的文案在 `logs` 命名空间里）。
   * 触发器上的无障碍名字带上已选计数：`getByRole("button", {name})` 因此能
   * 区分"供应商"和"供应商（已选 2 个）"，读屏用户也听得到筛了几项。
   */
  const renderFilter = (field: LogsMultiKey, label: string) => {
    const selected = multiFilter[field]
    const resource = field === "status" ? undefined : options[field]
    const choices = field === "status"
      ? STATUS_VALUES.map((value) => ({ value, label: t(`common:status.${value}`) }))
      : resource?.data ?? []
    return (
      <MultiSelectFilter
        label={label}
        options={choices}
        selected={selected}
        onToggle={(value) => toggleMultiFilter(field, value)}
        emptyText={resource?.loading ? t("common:loading") : t("filters.empty")}
        emptyState={resource?.error !== undefined ? (
          <div className="space-y-1 p-2 text-xs">
            <p role="alert" className="text-status-critical-ink">{t("filters.load_failed")}</p>
            <Button type="button" size="sm" variant="outline" onClick={resource.retry}>{t("retry")}</Button>
          </div>
        ) : undefined}
        ariaLabel={
          selected.length > 0
            ? t("filters.active", { label, count: selected.length })
            : label
        }
      />
    )
  }

  return (
    <PageContainer>
      <PageHeader title={t("title")}>
        {!analysis && [
          { field: "id", placeholder: t("id_placeholder"), value: idFilter },
          { field: "traceId", placeholder: t("trace_id_placeholder"), value: traceIdFilter },
          { field: "sessionId", placeholder: t("session_id_placeholder"), value: sessionIdFilter },
        ].map(({ field, placeholder, value }) => (
          <div key={field} className="relative">
            <Search className="pointer-events-none absolute top-1/2 left-2 size-3.5 -translate-y-1/2 text-muted-foreground" />
            <Input
              placeholder={placeholder}
              value={value}
              onChange={(e) => patchParams({ [field]: e.target.value, page: 1 })}
              className={cn("h-(--control-sm) pl-7.5 text-xs", field === "id" ? "w-40" : "w-44")}
            />
          </div>
        ))}
      </PageHeader>

      {analysis && (
        <div
          role="region"
          aria-label={t("layout:drilldown.title")}
          className="inset-surface grid min-w-0 gap-1.5 rounded-md border border-border bg-muted/40 p-3 text-xs"
        >
          <div className="flex min-w-0 flex-wrap items-center gap-1.5">
            <span className="font-medium">{t("layout:drilldown.title")}</span>
            <span className="min-w-0 break-words text-muted-foreground">
              {t("layout:drilldown.note")}
            </span>
            <div className="ml-auto flex flex-wrap items-center gap-1.5">
              <Button
                type="button"
                variant="outline"
                size="sm"
                className="gap-1.5 text-xs"
                onClick={() => navigate("/analytics", { state: { analysis } })}
              >
                <ArrowLeft className="size-3.5" aria-hidden="true" />
                {t("layout:drilldown.backToAnalytics")}
              </Button>
              <Button type="button" variant="ghost" size="sm" className="gap-1.5 text-xs" onClick={exitAnalysisScope}>
                <X className="size-3.5" aria-hidden="true" />
                {t("layout:drilldown.exitScope")}
              </Button>
            </div>
          </div>
          <div className="flex min-w-0 flex-wrap items-center gap-x-3 gap-y-1.5 text-[11px]">
            <span>
              <span className="text-muted-foreground">{t("layout:drilldown.range")}: </span>
              <span className="tabular-nums">
                {`${formatFull(analysis.range.from)} – ${formatFull(analysis.range.to)}`}
              </span>
            </span>
            {analysisFilterEntries.length === 0 ? (
              <span className="text-muted-foreground">
                {t("layout:drilldown.filters")}: {t("layout:drilldown.none")}
              </span>
            ) : (
              analysisFilterEntries.map(([key, value]) => (
                <span
                  key={key}
                  className="min-w-0 max-w-full break-all rounded-md border px-1.5 py-(--space-micro) tabular-nums"
                >
                  {t(`layout:drilldown.filterLabels.${key}` as never)}: {value}
                </span>
              ))
            )}
            {analysis.view === "errors" && (
              <span className="text-status-warning-ink">{t("layout:drilldown.errorsOnly")}</span>
            )}
          </div>
        </div>
      )}

      {/* 筛选行在内容之上一整行，作用于其下的表格与分页。
          六个维度都是**多选**：看日志时的诉求多数是"这几个供应商/模型放在一起看"，
          单选时代只能一个一个来回切，切一次还得重看一遍上下文。 */}
      <div className="flex flex-wrap items-center gap-1.5">
        {!analysis && (
          <>
            {/*
              两个"名字"维度必须分开：请求名是客户端请求体里写的（本地别名表），
              模型是真正发给上游的 id（取自历史日志）。同名可跨提供商，
              两者的取值集合不同源，混在一个下拉里就会筛到对不上的东西。
            */}
            {renderFilter("requestName", t("filters.request_name"))}
            {renderFilter("providerModel", t("filters.provider_model"))}
            {renderFilter("authKey", t("filters.project"))}
            {renderFilter("status", t("filters.status"))}
            {renderFilter("style", t("filters.type"))}
            {renderFilter("providerName", t("filters.provider"))}
          </>
        )}

        <div className="ml-auto flex flex-wrap items-center gap-1.5">
          <SessionInsights logs={freshLogs} />
          <RefreshSelect
            value={refreshSec}
            options={LOGS_REFRESH_SECONDS}
            onChange={(s) => setPref(withRefreshSec(uiPrefs, "logs", s))}
          />

          <Popover>
            <PopoverTrigger asChild>
              <Button variant="outline" size="icon" className="size-(--control-sm)" aria-label={t("table.columns")} title={t("table.columns")}>
                <Columns3 className="size-4" />
              </Button>
            </PopoverTrigger>
            <PopoverContent className="max-h-(--radix-popover-content-available-height) w-63 overflow-y-auto p-3" align="end">
              <div className="mb-3 flex items-center justify-between">
                <span className="text-xs font-medium">{t("table.columns")}</span>
                <button
                  type="button"
                  className="text-xs text-muted-foreground hover:text-foreground"
                  onClick={() => setPref(withLogsColumns(uiPrefs, [...LOG_DEFAULT_VISIBLE_IDS], LOG_TOGGLEABLE_IDS))}
                >
                  {t("table.reset_columns")}
                </button>
              </div>
              <div className="space-y-1.5">
                {LOG_COLUMNS.filter((c) => !c.always && c.labelKey).map((c) => {
                  return (
                    <label key={c.id} className="flex items-center gap-1.5 text-sm cursor-pointer">
                      <Checkbox
                        checked={columnIds.includes(c.id)}
                        onCheckedChange={(v) => {
                          const next = v
                            ? [...columnIds, c.id]
                            : columnIds.filter((id) => id !== c.id)
                          setPref(withLogsColumns(uiPrefs, next, LOG_TOGGLEABLE_IDS))
                        }}
                      />
                      <span>{t(c.labelKey as never)}</span>
                    </label>
                  )
                })}
              </div>
            </PopoverContent>
          </Popover>

          {!analysis && hasActiveFilter && (
            <Button variant="ghost" size="sm" className="gap-1.5 text-xs" onClick={clearFilters}>
              <X className="size-3.5" aria-hidden="true" />
              {t("filters.clear")}
            </Button>
          )}

          <Button
            onClick={retry}
            variant="outline"
            size="icon"
            className="size-(--control-sm)"
            aria-label={t("common:actions.refresh")}
            title={t("common:actions.refresh")}
          >
            <RefreshCw className="size-4" />
          </Button>
          {!analysis && (
            <Button
              onClick={() => setCleanPhase("editing")}
              variant="outline"
              size="icon"
              className="size-(--control-sm)"
              aria-label={t("clean.tooltip")}
              title={t("clean.tooltip")}
            >
              <Trash2 className="size-4" />
            </Button>
          )}
        </div>
      </div>

      {/* 已经有行时失败不清屏——保留上一次的结果，但要说清"这次没取到"，
          否则翻页失败后页码变了、行还是上一页的，读者会以为那是新一页。 */}
      {loadError && logs.length > 0 && (
        <div className="inset-surface flex flex-wrap items-center gap-1.5 rounded-md border border-status-critical/40 bg-status-critical/5 p-3 text-sm">
          <AlertTriangle className="size-4 shrink-0 text-status-critical-ink" aria-hidden="true" />
          <span className="text-status-critical-ink">{t("error.stale")}</span>
          <span className="reading min-w-0 flex-1 truncate text-xs text-muted-foreground" title={loadError}>
            {loadError}
          </span>
          <Button variant="outline" size="sm" onClick={retry}>
            {t("retry")}
          </Button>
        </div>
      )}

      {selected.size > 0 && (
        <div className="inset-surface flex flex-wrap items-center gap-3 rounded-md border border-border bg-accent/40 p-3">
          <span className="text-sm">
            {t("compare.selected", { count: selected.size, max: MAX_COMPARE })}
          </span>
          <div className="flex flex-wrap gap-1.5">
            {[...selected.values()].map((l) => (
              <span
                key={l.ID}
                className="inline-flex items-center gap-1.5 rounded-sm bg-background px-1.5 py-(--space-micro) text-xs"
              >
                <span className="reading text-muted-foreground">#{l.ID}</span>
                <span className="max-w-[120px] truncate" title={l.Name}>
                  {l.Name}
                </span>
                <button
                  type="button"
                  className="rounded-sm text-muted-foreground hover:text-foreground"
                  onClick={() => toggleSelection([l], true)}
                  aria-label={t("compare.remove", { id: l.ID })}
                >
                  <X className="size-3" aria-hidden="true" />
                </button>
              </span>
            ))}
          </div>
          <div className="ml-auto flex flex-wrap gap-1.5">
            <Button variant="ghost" size="sm" className="text-xs" onClick={() => setSelected(new Map())}>
              {t("compare.clear")}
            </Button>
            <Button
              size="sm"
              className="gap-1.5 text-xs"
              onClick={() => navigate(`/compare?ids=${compareIds}`)}
            >
              <GitCompareArrows className="size-3.5" aria-hidden="true" />
              {t("compare.open")}
            </Button>
          </div>
        </div>
      )}

      <div className="inset-surface min-h-0 flex-1 rounded-md border border-border bg-background">
        <PageContent className="h-full overflow-auto">
          <Table className="table-fixed">
            <TableHeader className="sticky top-0 z-10 bg-muted">
              <TableRow className="hover:bg-muted">
                {cols.map((col) => (
                  <TableHead key={col.id} className={cn("w-28 whitespace-normal [overflow-wrap:anywhere]", col.headClass)}>
                    {col.id === "select" ? (
                      <Checkbox
                        checked={partiallySelected ? "indeterminate" : selectedOnPage > 0}
                        disabled={selectableLogs.length === 0}
                        onCheckedChange={() => toggleSelection(selectableLogs, selectedOnPage > 0)}
                        aria-label={pageSelectionLabel}
                        title={pageSelectionLabel}
                      />
                    ) : col.labelKey ? (
                      t(col.labelKey as never)
                    ) : null}
                  </TableHead>
                ))}
              </TableRow>
            </TableHeader>
            <TableBody>
              {logs.map((log) => {
                const isSelected = selected.has(log.ID)
                const canViewIO = canViewChatIO(log)
                const cache = cacheMetadata(log)
                return (
                  <TableRow
                    key={log.ID}
                    data-state={isSelected ? "selected" : undefined}
                    className={cn("cursor-pointer", isSelected && "bg-accent/50")}
                    onClick={() => setDetailLog(log)}
                  >
                    {cols.map((col) => {
                      if (col.id === "select") {
                        return (
                          <TableCell key={col.id} onClick={(e) => e.stopPropagation()}>
                            <Checkbox
                              checked={isSelected}
                              disabled={!isCurrentPage || log.Status !== "success"}
                              onCheckedChange={() => toggleSelection([log], isSelected)}
                              aria-label={t("compare.select_row", { id: log.ID })}
                            />
                          </TableCell>
                        )
                      }
                      if (col.id === "actions") {
                        return (
                          <TableCell key={col.id}>
                            <RowActions compact>
                              <ActionButton action="detail" label={t("detail.title", { id: log.ID })}
                                hint={t("table.detail")} onClick={() => setDetailLog(log)} />
                              <ActionButton action="io" label={t("table.view_io")} disabled={!canViewIO}
                                hint={canViewIO ? t("table.view_io") : t("table.io_unavailable")}
                                onClick={() => navigate(logDetailPath(log.ID))} />
                            </RowActions>
                          </TableCell>
                        )
                      }
                      if (col.kind) {
                        return (
                          <TableCell key={col.id} className={cn(col.cellClass)}>
                            {renderMetric(col.kind, log, cache)}
                          </TableCell>
                        )
                      }
                      const value = col.value?.(log) ?? ""
                      const titleAttr = col.cellClass?.includes("truncate") ? value || undefined : undefined
                      const wrapsLong = col.id === "request_name" || col.id === "user_agent"
                      return (
                        <TableCell
                          key={col.id}
                          className={cn("whitespace-normal [overflow-wrap:anywhere]", col.cellClass, wrapsLong && "whitespace-normal break-all")}
                          title={titleAttr}
                        >
                          {value}
                        </TableCell>
                      )
                    })}
                  </TableRow>
                )
              })}
            </TableBody>
          </Table>

          {loading && (
            <div role="status" aria-busy="true" className="p-(--space-section) text-center text-sm text-muted-foreground">
              {t("loading")}
            </div>
          )}
          {emptyPage && loadError && (
            /* 失败用失败态而不是空态：空态那句"暂无请求日志"是关于服务端事实的
               断言，不该由一次失败的请求替它说 */
            <ErrorState
              title={t("error.load")}
              message={loadError}
              retryLabel={t("retry")}
              onRetry={retry}
            />
          )}
          {emptyPage && !loadError && (
            <div className="flex flex-col items-center gap-1.5 p-(--space-page) text-center">
              <p className="text-sm font-medium">{t("no_data")}</p>
              {(analysis || hasActiveFilter) && (
                <button
                  type="button"
                  className="text-xs text-primary underline-offset-2 hover:underline"
                  onClick={analysis ? exitAnalysisScope : clearFilters}
                >
                  {analysis ? t("layout:drilldown.exitScope") : t("filters.clear")}
                </button>
              )}
            </div>
          )}
        </PageContent>
      </div>

      <div className="flex shrink-0 flex-col gap-3 border-t border-border pt-3 sm:flex-row sm:items-end sm:justify-between">
        <div className="flex min-h-5 min-w-0 flex-wrap items-center gap-x-3 text-sm text-muted-foreground sm:min-h-(--control-sm)">
          {isCurrentPage && (
            <>
              <span>{pages > 0 ? t("history_pages", { total, page, pages }) : t("history_empty")}</span>
              {runningTotal > 0 && (
                <span>{runningTotal > runningShown
                  ? t("inflight_limited", { total: runningTotal, shown: runningShown })
                  : t("inflight", { total: runningTotal })}</span>
              )}
            </>
          )}
        </div>
        <div className="flex shrink-0 flex-wrap items-center gap-3">
          <Select value={String(pageSize)} onValueChange={(v) => patchParams({ pageSize: Number(v), page: 1 })}>
            <SelectTrigger size="sm" className="w-24 text-xs" aria-label={t("common:pagination.per_page")}>
              <SelectValue />
            </SelectTrigger>
            <SelectContent>
              {[10, 20, 50, 100].map((size) => (
                <SelectItem key={size} value={String(size)}>
                  {size}
                </SelectItem>
              ))}
            </SelectContent>
          </Select>
          <div className="flex flex-wrap gap-1.5">
            <Button
              variant="outline"
              size="icon"
              className="size-(--control-sm)"
              onClick={() => patchParams({ page: page - 1 })}
              disabled={page <= 1}
              aria-label={t("common:pagination.prev")}
            >
              <ChevronLeft className="size-4" />
            </Button>
            <Button
              variant="outline"
              size="icon"
              className="size-(--control-sm)"
              onClick={() => patchParams({ page: page + 1 })}
              disabled={page >= pages}
              aria-label={t("common:pagination.next")}
            >
              <ChevronRight className="size-4" />
            </Button>
          </div>
        </div>
      </div>

      <LogDetailSheet log={detailLog} peers={freshLogs} onClose={() => setDetailLog(null)} />

      <Dialog
        open={cleanPhase !== "closed"}
        onOpenChange={(open) => {
          if (!cleanLoading) setCleanPhase(open ? "editing" : "closed")
        }}
      >
        <DialogContent className="max-h-[90dvh] grid-cols-1 overflow-y-auto sm:max-w-md">
          <DialogHeader>
            <DialogTitle>{t("clean.title")}</DialogTitle>
            <DialogDescription>{t("clean.scope")}</DialogDescription>
          </DialogHeader>
          <div className="space-y-4 py-4">
            <div className="flex gap-2">
              {(["count", "days"] as const).map((type) => (
                <Button
                  key={type}
                  disabled={cleanLoading}
                  variant={cleanType === type ? "default" : "outline"}
                  aria-pressed={cleanType === type}
                  size="sm"
                  className="flex-1 border dark:border-input"
                  onClick={() => {
                    setCleanPhase("editing")
                    setCleanType(type)
                    setCleanValue(type === "count" ? "1000" : "30")
                  }}
                >
                  {cleanLabel(type)}
                </Button>
              ))}
            </div>
            <div className="flex items-center gap-2">
              <Input
                inputMode="numeric"
                disabled={cleanLoading}
                aria-invalid={!validRetention}
                aria-label={cleanLabel(cleanType)}
                value={cleanValue}
                onChange={(e) => {
                  setCleanPhase("editing")
                  setCleanValue(e.target.value)
                }}
                placeholder={cleanType === "count" ? t("clean.count_placeholder") : t("clean.days_placeholder")}
              />
              <span className="text-sm whitespace-nowrap text-muted-foreground">
                {cleanType === "count" ? t("clean.count_unit") : t("clean.days_unit")}
              </span>
            </div>
            <p aria-live="polite" className={cn("text-sm", !validRetention && "text-status-critical-ink")}>
              {validRetention
                ? t(cleanType === "count" ? "clean.keep_count" : "clean.keep_days", { value: cleanValue })
                : t("clean.invalid", { max: retentionLimit })}
            </p>
            {cleanPhase === "failed" && <p role="alert" className="text-sm text-status-critical-ink">{t("clean.failed")}</p>}
          </div>
          <div className="flex flex-wrap justify-end gap-2">
            <Button variant="outline" disabled={cleanLoading} onClick={() => setCleanPhase("closed")}>
              {t("clean.cancel")}
            </Button>
            <Button
              variant="destructive"
              onClick={handleCleanLogs}
              disabled={cleanLoading || !validRetention}
            >
              {cleanLoading ? t("clean.confirming") : t("clean.confirm")}
            </Button>
          </div>
        </DialogContent>
      </Dialog>
    </PageContainer>
  )
}

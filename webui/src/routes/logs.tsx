import { PageContainer, PageHeader, PageContent } from "@/components/page"
import { ActionButton, RowActions } from "@/components/row-actions"
import { PrivacyButton } from "@/components/privacy-button"
import { useCallback, useEffect, useMemo, useRef, useState } from "react"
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
import { readAnalysisState } from "@/lib/analysis-navigation"
import {
  cleanLogs,
  getAuthKeysList,
  getLogs,
  getModelOptions,
  getObservedProviderModels,
  getProviderTemplates,
  getProviders,
  type AuthKeyItem,
  type ChatLog,
  type Model,
  type Provider,
} from "@/lib/api"
import { compactNumber, formatFull } from "@/lib/format"
import {
  activeMultiCount,
  canViewChatIO,
  applyMultiFilter,
  joinMulti,
  readMultiFilter,
  readMultiValue,
  toggleMulti,
  type LogsMultiKey,
} from "@/lib/logs"
import {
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

/** 对比上限。与后端一次返回的详情体积、以及人眼能同时比较的条数都有关。 */
const MAX_COMPARE = 6

/** 自动刷新档位（秒）。0 表示关闭。 */
const LOGS_REFRESH_SECONDS = [0, 5, 10, 30, 60]

/** 请求状态到 i18n 键的映射。后端的 status 是固定的三个英文值。 */
function statusKey(status: string): "success" | "error" | "running" | "unknown" {
  return status === "success" || status === "error" || status === "running" ? status : "unknown"
}

export default function LogsPage() {
  const { t } = useTranslation(["logs", "common", "layout"])
  const navigate = useNavigate()
  const location = useLocation()
  const analysis = useMemo(() => readAnalysisState(location.state), [location.state])

  const [logs, setLogs] = useState<ChatLog[]>([])
  const [loading, setLoading] = useState(true)
  const [loadError, setLoadError] = useState<string | null>(null)
  const [total, setTotal] = useState(0)
  const [inflightTotal, setInflightTotal] = useState<number>()
  const [pages, setPages] = useState(0)
  const [loadedQueryKey, setLoadedQueryKey] = useState<string | null>(null)
  const requestIdRef = useRef(0)
  const [providers, setProviders] = useState<Provider[]>([])
  const [models, setModels] = useState<Model[]>([])
  // 上游模型名候选来自历史日志（区别于 models 那份本地别名表）
  const [providerModels, setProviderModels] = useState<string[]>([])
  const [authKeys, setAuthKeys] = useState<AuthKeyItem[]>([])
  const [availableStyles, setAvailableStyles] = useState<string[]>([])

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

  const patchParams = useCallback(
    (patch: Record<string, string | number>) => {
      setSearchParams(
        (prev) => {
          const next = new URLSearchParams(prev)
          for (const [k, v] of Object.entries(patch)) {
            const s = String(v)
            // 空串对每个参数都等于"没筛"：多选全取消后拼出来的正是空串，
            // 于是这个参数从 URL 上消失（旧版是写回 "all" 哨兵值）
            const isDefault =
              s === "" || (k === "page" && s === "1") || (k === "pageSize" && s === "20")
            if (isDefault) next.delete(k)
            else next.set(k, s)
          }
          return next
        },
        { replace: true, state: location.state }
      )
    },
    [setSearchParams, location.state]
  )

  /** 任一筛选变化都回到第 1 页——否则会停在一个可能已不存在的页码上。 */
  const setFilter = useCallback(
    (key: string, value: string) => patchParams({ [key]: value, page: 1 }),
    [patchParams]
  )

  /**
   * 多选维度上的一次勾选。
   *
   * 读写都发生在 `setSearchParams` 的函数式更新里，而不是"先读当前数组、
   * 算好新串、再写回去"：连点两下复选框时，后者两次都基于同一份旧 URL 计算，
   * 第二次会把第一次的结果覆盖掉——表现是"点了两下只选上了一个"。
   */
  const toggleMultiFilter = useCallback(
    (key: LogsMultiKey, value: string) => {
      setSearchParams(
        (prev) => {
          const next = new URLSearchParams(prev)
          return applyMultiFilter(next, key, toggleMulti(readMultiValue((k) => next.get(k), key), value))
        },
        { replace: true, state: location.state }
      )
    },
    [setSearchParams, location.state]
  )

  const hasActiveFilter =
    activeMultiCount(multiFilter) > 0 ||
    traceIdFilter !== "" ||
    sessionIdFilter !== "" ||
    idFilter !== ""

  const clearFilters = useCallback(() => {
    setSearchParams(new URLSearchParams(), { replace: true, state: location.state })
  }, [setSearchParams, location.state])

  // 详情抽屉
  const [detailLog, setDetailLog] = useState<ChatLog | null>(null)

  // 清理弹窗
  const [cleanType, setCleanType] = useState<"count" | "days">("count")
  const [cleanValue, setCleanValue] = useState("1000")
  const [isCleanDialogOpen, setIsCleanDialogOpen] = useState(false)
  const [cleanLoading, setCleanLoading] = useState(false)
  const [cleanFailed, setCleanFailed] = useState(false)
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
  const cols = useMemo(() => visibleColumns(uiPrefs.logsColumns), [uiPrefs.logsColumns])

  const setPref = (next: UiPrefs) => {
    setUiPrefs(next)
    writeUiPrefs(next)
  }

  const fetchOptions = useCallback(async () => {
    // 筛选下拉的选项来源与日志本身无关，失败只影响可选范围，不阻断列表
    const [p, m, pm, a, tpl] = await Promise.allSettled([
      getProviders(),
      getModelOptions(),
      getObservedProviderModels(),
      getAuthKeysList(),
      getProviderTemplates(),
    ])
    if (p.status === "fulfilled") setProviders(p.value)
    if (m.status === "fulfilled") setModels(m.value)
    if (pm.status === "fulfilled") setProviderModels(pm.value)
    if (a.status === "fulfilled") setAuthKeys(a.value)
    if (tpl.status === "fulfilled") setAvailableStyles(tpl.value.map((x) => x.type))
  }, [])

  const analysisQuery = useMemo(() => {
    if (!analysis) return null
    const f = analysis.filter
    return {
      from: String(analysis.range.from),
      to: String(analysis.range.to),
      ua: f.ua.join(","),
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

  const fetchLogs = useCallback(
    async (silent = false) => {
      const requestId = ++requestIdRef.current
      const keyAtStart = queryKey
      if (!silent) setLoading(true)
      try {
        const result = await getLogs(page, pageSize, logsFilters)
        if (requestIdRef.current !== requestId) return
        setLogs(result.data)
        setDetailLog((current) => current && (result.data.find((log) => log.ID === current.ID) ?? current))
        setTotal(result.total)
        setInflightTotal(result.inflight_total)
        setPages(result.pages)
        setLoadedQueryKey(keyAtStart)
        setLoadError(null)
        // 静默刷新（自动刷新）失败不落成页面上的错误：一次网络瞬断就把整页
        // 换成失败态，比保留上一次的结果更打扰人。手动的取数失败则必须说出来。
      } catch (err) {
        if (requestIdRef.current !== requestId) return
        if (!silent) {
          setLoadError(err instanceof Error ? err.message : String(err))
        }
      } finally {
        if (requestIdRef.current === requestId) setLoading(false)
      }
    },
    [page, pageSize, logsFilters, queryKey]
  )

  useEffect(() => {
    if (analysis) return
    void fetchOptions()
  }, [analysis, fetchOptions])

  useEffect(() => {
    void fetchLogs()
  }, [fetchLogs])

  useEffect(() => () => {
    requestIdRef.current += 1
  }, [])

  // 自动刷新走静默取数：不闪骨架、失败不落错误条
  useAutoRefresh(refreshSec, () => {
    void fetchLogs(true)
  })

  const isCurrentPage = loadedQueryKey === queryKey && loadError === null
  const freshLogs = isCurrentPage ? logs : []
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

    setCleanFailed(false)
    setCleanLoading(true)
    try {
      const result = await cleanLogs({ type: cleanType, value: retention })
      toast.success(t("clean.success", { count: result.deleted_count }))
      setIsCleanDialogOpen(false)
      if (result.deleted_count > 0) setSelected(new Map())
      if (page > 1 && result.deleted_count > 0) patchParams({ page: 1 })
      else void fetchLogs()
    } catch {
      setCleanFailed(true)
    } finally {
      setCleanLoading(false)
    }
  }

  const analysisFilterEntries = useMemo(() => {
    if (!analysis) return []
    const f = analysis.filter
    const entries: [keyof typeof f, string][] = []
    if (f.provider.length) entries.push(["provider", f.provider.join(", ")])
    if (f.model.length) entries.push(["model", f.model.join(", ")])
    if (f.name.length) entries.push(["name", f.name.join(", ")])
    if (f.key.length) entries.push(["key", f.key.join(", ")])
    if (f.status.length) entries.push(["status", f.status.join(", ")])
    if (f.ua.length) entries.push(["ua", f.ua.join(", ")])
    return entries
  }, [analysis])

  const backToAnalysis = () => {
    if (!analysis) return
    navigate("/analytics", { state: { analysis } })
  }
  const exitAnalysisScope = () => {
    navigate("/logs", { replace: true, state: null })
  }

  return (
    <PageContainer>
      <PageHeader title={t("title")}>
        {!analysis && (
          <>
            <div className="relative">
              <Search className="pointer-events-none absolute top-1/2 left-2 size-3.5 -translate-y-1/2 text-muted-foreground" />
              <Input
                placeholder={t("id_placeholder")}
                value={idFilter}
                onChange={(e) => setFilter("id", e.target.value)}
                className="h-(--control-sm) w-40 pl-7.5 text-xs"
              />
            </div>
            <div className="relative">
              <Search className="pointer-events-none absolute top-1/2 left-2 size-3.5 -translate-y-1/2 text-muted-foreground" />
              <Input
                placeholder={t("trace_id_placeholder")}
                value={traceIdFilter}
                onChange={(e) => setFilter("traceId", e.target.value)}
                className="h-(--control-sm) w-44 pl-7.5 text-xs"
              />
            </div>
            <div className="relative">
              <Search className="pointer-events-none absolute top-1/2 left-2 size-3.5 -translate-y-1/2 text-muted-foreground" />
              <Input
                placeholder={t("session_id_placeholder")}
                value={sessionIdFilter}
                onChange={(e) => setFilter("sessionId", e.target.value)}
                className="h-(--control-sm) w-44 pl-7.5 text-xs"
              />
            </div>
          </>
        )}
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
              <Button type="button" variant="outline" size="sm" className="gap-1.5 text-xs" onClick={backToAnalysis}>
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
            <DimensionFilter
              label={t("filters.request_name")}
              selected={multiFilter.requestName}
              onToggle={(v) => toggleMultiFilter("requestName", v)}
              options={models.map((m) => ({ value: m.Name, label: m.Name }))}
            />
            <DimensionFilter
              label={t("filters.provider_model")}
              selected={multiFilter.providerModel}
              onToggle={(v) => toggleMultiFilter("providerModel", v)}
              options={providerModels.map((m) => ({ value: m, label: m }))}
            />
            <DimensionFilter
              label={t("filters.project")}
              selected={multiFilter.authKey}
              onToggle={(v) => toggleMultiFilter("authKey", v)}
              options={authKeys.map((k) => ({ value: String(k.id), label: k.name }))}
            />
            <DimensionFilter
              label={t("filters.status")}
              selected={multiFilter.status}
              onToggle={(v) => toggleMultiFilter("status", v)}
              options={[
                { value: "success", label: t("common:status.success") },
                { value: "running", label: t("common:status.running") },
                { value: "error", label: t("common:status.error") },
              ]}
            />
            <DimensionFilter
              label={t("filters.type")}
              selected={multiFilter.style}
              onToggle={(v) => toggleMultiFilter("style", v)}
              options={availableStyles.map((s) => ({ value: s, label: s }))}
            />
            <DimensionFilter
              label={t("filters.provider")}
              selected={multiFilter.providerName}
              onToggle={(v) => toggleMultiFilter("providerName", v)}
              options={providers.map((p) => ({ value: p.Name, label: p.Name }))}
            />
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
                  const checked = uiPrefs.logsColumns.length === 0
                    ? c.defaultVisible === true
                    : uiPrefs.logsColumns.includes(c.id)
                  return (
                    <label key={c.id} className="flex items-center gap-1.5 text-sm cursor-pointer">
                      <Checkbox
                        checked={checked}
                        onCheckedChange={(v) => {
                          const current = uiPrefs.logsColumns.length === 0
                            ? LOG_DEFAULT_VISIBLE_IDS
                            : uiPrefs.logsColumns
                          const next = v
                            ? [...current, c.id]
                            : current.filter((id) => id !== c.id)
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
            onClick={() => void fetchLogs()}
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
              onClick={() => {
                setCleanFailed(false)
                setIsCleanDialogOpen(true)
              }}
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
          <Button variant="outline" size="sm" onClick={() => void fetchLogs()}>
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
                              <ActionButton action="io" label={t("table.view_io")} disabled={!canViewChatIO(log)}
                                hint={canViewChatIO(log) ? t("table.view_io") : t("table.io_unavailable")}
                                onClick={() => navigate(`/logs/${log.ID}/chat-io`)} />
                              {log.TraceID && <PrivacyButton target={{ kind: 'trace', name: log.TraceID }} />}
                            </RowActions>
                          </TableCell>
                        )
                      }
                      const value = col.value?.(log) ?? ""
                      const titleAttr = col.cellClass?.includes("truncate") ? value || undefined : undefined
                      const wrapsLong = col.id === "request_name" || col.id === "user_agent"
                      if (col.kind === "status") {
                        return (
                          <TableCell key={col.id} className={cn(col.cellClass)}>
                            <StatusMark status={log.Status} label={t(`common:status.${statusKey(log.Status)}` as never)} />
                          </TableCell>
                        )
                      }
                      if (col.kind === "cache") {
                        const rate = cacheRate(log)
                        return (
                          <TableCell key={col.id} className={cn(col.cellClass)}>
                            {rate === null ? (
                              <span className="text-muted-foreground">
                                {log.prompt_tokens > 0 ? t("table.cache_unreported") : "—"}
                              </span>
                            ) : (
                              t("table.cache_value", { percent: rate.toFixed(0), tokens: compactNumber(log.prompt_tokens_details?.cached_tokens ?? 0) })
                            )}
                          </TableCell>
                        )
                      }
                      if (col.kind === "role") {
                        return (
                          <TableCell key={col.id} className={cn(col.cellClass)}>
                            {t(log.Backup ? "role.backup" : "role.primary")}
                          </TableCell>
                        )
                      }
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
          {!loading && loadError && logs.length === 0 && (
            /* 失败用失败态而不是空态：空态那句"暂无请求日志"是关于服务端事实的
               断言，不该由一次失败的请求替它说 */
            <ErrorState
              title={t("error.load")}
              message={loadError}
              retryLabel={t("retry")}
              onRetry={() => void fetchLogs()}
            />
          )}
          {!loading && !loadError && logs.length === 0 && (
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

      <Dialog open={isCleanDialogOpen} onOpenChange={(open) => !cleanLoading && setIsCleanDialogOpen(open)}>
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
                    setCleanFailed(false)
                    setCleanType(type)
                    setCleanValue(type === "count" ? "1000" : "30")
                  }}
                >
                  {type === "count" ? t("clean.by_count") : t("clean.by_days")}
                </Button>
              ))}
            </div>
            <div className="flex items-center gap-2">
              <Input
                inputMode="numeric"
                disabled={cleanLoading}
                aria-invalid={!validRetention}
                aria-label={cleanType === "count" ? t("clean.by_count") : t("clean.by_days")}
                value={cleanValue}
                onChange={(e) => {
                  setCleanFailed(false)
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
            {cleanFailed && <p role="alert" className="text-sm text-status-critical-ink">{t("clean.failed")}</p>}
          </div>
          <div className="flex flex-wrap justify-end gap-2">
            <Button variant="outline" disabled={cleanLoading} onClick={() => setIsCleanDialogOpen(false)}>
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

/**
 * 一个多选筛选维度。
 *
 * 共享组件只认字符串，翻译留在这一层（本页的文案在 `logs` 命名空间里）。
 * 触发器上的无障碍名字带上已选计数：`getByRole("button", {name})` 因此能
 * 区分"供应商"和"供应商（已选 2 个）"，读屏用户也听得到筛了几项。
 */
function DimensionFilter({
  label,
  selected,
  onToggle,
  options,
}: {
  label: string
  selected: string[]
  onToggle: (value: string) => void
  options: FilterOption[]
}) {
  const { t } = useTranslation("logs")
  return (
    <MultiSelectFilter
      label={label}
      options={options}
      selected={selected}
      onToggle={onToggle}
      emptyText={t("filters.empty")}
      ariaLabel={
        selected.length > 0
          ? t("filters.active", { label, count: selected.length })
          : label
      }
    />
  )
}

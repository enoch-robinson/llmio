import { PageContainer, PageHeader, PageContent } from "@/components/page"
import { useCallback, useEffect, useMemo, useRef, useState } from "react"
import { useTranslation } from "react-i18next"
import {
  AlertTriangle,
  ChevronDown,
  Plus,
  RefreshCw,
  RotateCcw,
  Settings2,
} from "lucide-react"
import { toast } from "sonner"

import { QuotaCard, QuotaDisabledCard, QuotaStatusBadge } from "@/routes/quota-card"
import { QuotaEditorDialog } from "@/routes/quota-editor"
import { QuotaItemDialog } from "@/routes/quota-item-dialog"
import { QuotaSettingsDialog } from "@/routes/quota-settings"
import { QuotaSourceViewDialog } from "@/routes/quota-source-view"
import { RefreshSelect } from "@/components/refresh-select"
import { useAutoRefresh } from "@/hooks/use-auto-refresh"
import { EmptyState, ErrorState } from "@/components/state-views"
import { Button } from "@/components/ui/button"
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuLabel,
  DropdownMenuSeparator,
  DropdownMenuTrigger,
} from "@/components/ui/dropdown-menu"
import { Skeleton } from "@/components/ui/skeleton"
import { ToggleGroup, ToggleGroupItem } from "@/components/ui/toggle-group"
import {
  CHART_STYLES,
  applyOverride,
  cardEntryId,
  cardEntryName,
  clearSourceOverrides,
  DEFAULT_QUOTA_VIEW,
  editableSource,
  itemOverrideKey,
  itemsOf,
  loadQuotaView,
  pruneOverrides,
  QUOTA_VIEW_STORAGE_KEY,
  quotaCardEntries,
  round1,
  saveQuotaView,
  tightestItem,
  type QuotaCardEntry,
  type QuotaChartStyle,
  type QuotaItem,
  type QuotaOverridePatch,
  type QuotaRunResult,
  type QuotaSource,
  type QuotaSourceResult,
  type QuotaViewPrefs,
  type QuotaConfigResponse,
} from "@/lib/quota"
import {
  getQuotaConfig,
  runQuotaSources,
  refreshQuotaSource,
  updateQuotaSource,
} from "@/lib/api"
import {
  refreshSecFor,
  readUiPrefs,
  withRefreshSec,
  writeUiPrefs,
  type UiPrefs,
} from "@/lib/prefs"
import { cn } from "@/lib/utils"
import { formatClock } from "@/lib/format"

/** 自动刷新档位（秒）。0 = 关闭。余量接口普遍较慢，因而起点比日志页高。 */
const QUOTA_REFRESH_SECONDS = [0, 60, 120, 300, 600]
type Refresh = "initial" | "auto" | "force" | "afterWrite" | { id: string }

function summarize(sources: QuotaSourceResult[]) {
  const ok = sources.filter((source) => source.ok)
  const items = ok.flatMap(itemsOf)
  const worst = tightestItem(items)
  const source = worst && ok.find((source) => source.items?.includes(worst))
  return {
    okCount: ok.length,
    failCount: sources.length - ok.length,
    items: items.length,
    worst: source && worst ? { source, it: worst } : null,
  }
}

export default function QuotaPage() {
  const { t } = useTranslation("quota")

  const [cfg, setCfg] = useState<QuotaConfigResponse | null>(null)
  const [result, setResult] = useState<QuotaRunResult>()
  const { sources, updatedAt, summary, entries } = useMemo(() => {
    const sources = result?.sources ?? []
    return {
      sources,
      updatedAt: result?.generatedAt ?? 0,
      summary: summarize(sources),
      entries: quotaCardEntries(sources, cfg?.config),
    }
  }, [result, cfg])
  const [loading, setLoading] = useState(true)
  const [refreshing, setRefreshing] = useState(false)
  const [refreshingId, setRefreshingId] = useState<string | null>(null)
  const [loadError, setLoadError] = useState<string | null>(null)
  const [uiPrefs, setUiPrefs] = useState(() => readUiPrefs())
  const interval = refreshSecFor(uiPrefs, "quota", QUOTA_REFRESH_SECONDS)

  const setUiPref = (next: UiPrefs) => {
    setUiPrefs(next)
    writeUiPrefs(next)
  }

  const [prefs, setPrefs] = useState<QuotaViewPrefs>(() => {
    try {
      return loadQuotaView(localStorage.getItem(QUOTA_VIEW_STORAGE_KEY))
    } catch {
      // 隐私模式下 localStorage 访问本身就会抛，而不是返回 null
      return { ...DEFAULT_QUOTA_VIEW, overrides: {} }
    }
  })
  const [editing, setEditing] = useState<QuotaSource | null>()
  const [viewing, setViewing] = useState<QuotaSourceResult | null>(null)
  const [busyId, setBusyId] = useState<string | null>(null)
  const [itemCtx, setItemCtx] = useState<{
    source: QuotaSourceResult
    item: QuotaItem
  } | null>(null)
  const [settingsOpen, setSettingsOpen] = useState(false)

  const prefsRef = useRef(prefs)
  prefsRef.current = prefs

  const persist = useCallback((next: QuotaViewPrefs) => {
    setPrefs(next)
    try {
      localStorage.setItem(QUOTA_VIEW_STORAGE_KEY, saveQuotaView(next))
    } catch {
      // 存不进去不影响本次会话的展示
    }
  }, [])

  const load = useCallback(async (mode: Refresh) => {
    const single = typeof mode === "object"
    const force = mode === "force" || undefined
    if (single) setRefreshingId(mode.id)
    else if (force) setRefreshing(true)
    else if (mode !== "afterWrite") setLoading(true)

    try {
      const [config, run] = single
        ? [null, await refreshQuotaSource(mode.id)] as const
        : await Promise.all([getQuotaConfig(), runQuotaSources({ force })])
      setResult(run)
      if (config) {
        setCfg(config)
        setLoadError(null)
        const ids = [...config.config.sources, ...(run.sources ?? [])].map((s) => s.id)
        persist(pruneOverrides(prefsRef.current, ids))
      }
    } catch (err) {
      const description = err instanceof Error ? err.message : String(err)
      if (!single) setLoadError(description)
      if (mode !== "auto") toast.error(t("error.load"), { description })
    } finally {
      if (single) setRefreshingId(null)
      else {
        setLoading(false)
        setRefreshing(false)
      }
    }
  }, [persist, t])

  useEffect(() => {
    void load("initial")
  }, [load])
  useAutoRefresh(interval, () => load("auto"))
  const refresh = () => load("force")

  const enableSource = async (source: QuotaSource) => {
    setBusyId(source.id)
    try {
      await updateQuotaSource({ ...source, enabled: true })
      await load("afterWrite")
    } catch (err) {
      toast.error(t("error.save"), { description: err instanceof Error ? err.message : String(err) })
    } finally {
      setBusyId(null)
    }
  }

  const setOverride = (key: string, patch: QuotaOverridePatch) =>
    persist(applyOverride(prefsRef.current, key, patch))

  const viewProps = (key: string) => ({
    override: prefs.overrides[key] ?? {},
    onChange: (patch: QuotaOverridePatch) => setOverride(key, patch),
  })

  const resetView = () => {
    persist({ ...DEFAULT_QUOTA_VIEW, overrides: {} })
    toast.success(t("menu.reset_view"))
  }
  const resetSourceView = (id: string) => {
    persist(clearSourceOverrides(prefsRef.current, id))
    toast.success(t("source_view.reset"))
  }

  const visible: QuotaCardEntry[] = []
  const hidden: QuotaCardEntry[] = []
  for (const entry of entries) {
    const target = prefs.overrides[cardEntryId(entry)]?.hidden ? hidden : visible
    target.push(entry)
  }
  const disabledCount = entries.length - sources.length
  const editable = cfg?.writeEnabled !== false
  const openManual = () => setEditing(null)
  const openEdit = (source: QuotaSource) => {
    const config = cfg?.config.sources.find((s) => s.id === source.id)
    setEditing(editableSource(source, config))
  }

  return (
    <PageContainer>
      <PageHeader title={t("title")}>
        <ToggleGroup
          type="single"
          variant="outline"
          size="sm"
          value={prefs.chartStyle}
          onValueChange={(v) => v && persist({ ...prefs, chartStyle: v as QuotaChartStyle })}
          aria-label={t("chart_style_label")}
        >
          {CHART_STYLES.map((s) => (
            <ToggleGroupItem key={s.value} value={s.value} size="sm" title={t(`${s.labelKey}_desc` as never, { defaultValue: "" })}>
              {t(s.labelKey as never, { ns: "quota" })}
            </ToggleGroupItem>
          ))}
        </ToggleGroup>

        <Button
          variant="ghost"
          size="sm"
          onClick={() => persist({ ...prefs, showMeta: !prefs.showMeta })}
          aria-pressed={prefs.showMeta}
          className={cn(!prefs.showMeta && "text-muted-foreground")}
        >
          {t("show_meta")}
        </Button>

        <RefreshSelect
          value={interval}
          options={QUOTA_REFRESH_SECONDS}
          onChange={(s) => setUiPref(withRefreshSec(uiPrefs, "quota", s))}
        />

        <Button variant="outline" size="sm" disabled={refreshing} onClick={refresh}>
          <RefreshCw className={cn("size-3.5", refreshing && "animate-spin")} />
          {refreshing ? t("refreshing") : t("refresh")}
        </Button>

        <DropdownMenu>
          <DropdownMenuTrigger asChild>
            <Button size="sm" disabled={!editable}>
              <Plus className="size-3.5" />
              {t("menu.add_source")}
              <ChevronDown className="size-3" />
            </Button>
          </DropdownMenuTrigger>
          <DropdownMenuContent align="end">
            <DropdownMenuItem onSelect={openManual}>{t("menu.manual")}</DropdownMenuItem>
            <DropdownMenuSeparator />
            <DropdownMenuLabel>{t("settings.title")}</DropdownMenuLabel>
            <DropdownMenuItem onSelect={() => setSettingsOpen(true)}>
              <Settings2 className="size-4" />
              {t("menu.settings")}
            </DropdownMenuItem>
            <DropdownMenuItem onSelect={resetView}>
              <RotateCcw className="size-4" />
              {t("menu.reset_view")}
            </DropdownMenuItem>
          </DropdownMenuContent>
        </DropdownMenu>
      </PageHeader>

      {/* 提示和摘要与卡片一起滚动，数据返回时不改变滚动区域的位置。 */}
      <PageContent className="space-y-(--space-related)">
        {cfg && !cfg.writeEnabled && (
          <div className="inset-surface flex items-start gap-1.5 rounded-md border border-border bg-accent/40 p-3 text-sm">
            <AlertTriangle className="mt-0.5 size-4 shrink-0 text-status-warning-ink" />
            <span className="min-w-0 [overflow-wrap:anywhere]">{t("readonly_notice")}</span>
          </div>
        )}

        {!loading && sources.length > 0 && (
          <div className="flex flex-wrap items-center gap-2 text-sm">
            {summary.worst ? (
              <>
                <span className="text-muted-foreground">{t("summary.worst")}</span>
                <span className="flex items-center gap-1.5 font-medium">
                  <QuotaStatusBadge status={summary.worst.it.status} compact />
                  {summary.worst.source.name} · {summary.worst.it.label}
                  {summary.worst.it.percent !== null && (
                    <span className="reading">{round1(summary.worst.it.percent)}%</span>
                  )}
                </span>
              </>
            ) : (
              <span className="text-muted-foreground">
                {summary.okCount ? t("summary.no_items") : t("summary.all_ok")}
              </span>
            )}
            <span className="text-muted-foreground">
              · {t("summary.items", { count: summary.items, defaultValue: "{{count}} items" })}
            </span>
            <span className="text-muted-foreground">
              ·{" "}
              {t("summary.sources_ok", {
                ok: summary.okCount,
                total: sources.length,
                defaultValue: "{{ok}}/{{total}} ok",
              })}
            </span>
            {summary.failCount > 0 && (
              <span className="rounded-sm bg-status-critical/10 px-1.5 py-0.5 text-xs text-status-critical-ink">
                {t("summary.fails", { count: summary.failCount, defaultValue: "{{count}} failing" })}
              </span>
            )}
            {disabledCount > 0 && (
              <span className="text-muted-foreground">
                ·{" "}
                {t("summary.disabled", {
                  count: disabledCount,
                  defaultValue: "{{count}} disabled",
                })}
              </span>
            )}
            {updatedAt > 0 && (
              <span className="text-xs text-muted-foreground">
                · {t("summary.gen_time", { time: formatClock(updatedAt), defaultValue: "{{time}}" })}
              </span>
            )}
          </div>
        )}

        {!loading && !loadError && sources.length === 0 && disabledCount > 0 && (
          <p className="text-sm text-muted-foreground">{t("all_disabled")}</p>
        )}

        {loading ? (
          <div role="status" aria-busy="true" className="grid gap-3 sm:grid-cols-2 xl:grid-cols-3">
            <span className="sr-only">{t("loading")}</span>
            {[0, 1, 2].map((i) => (
              <Skeleton key={i} className="h-32" />
            ))}
          </div>
        ) : loadError && sources.length === 0 ? (
          <ErrorState
            title={t("error.load")}
            message={loadError}
            retryLabel={t("refresh")}
            onRetry={refresh}
          />
        ) : entries.length === 0 ? (
          <EmptyState
            title={t("empty.title")}
            hint={t("empty.desc")}
            action={
              editable && (
                <Button size="sm" onClick={openManual}>
                  <Plus className="size-3.5" />
                  {t("menu.manual")}
                </Button>
              )
            }
          />
        ) : (
          <div className="flex flex-col gap-3">
            <div className="grid gap-3 sm:grid-cols-2 xl:grid-cols-3">
              {visible.map((entry) =>
                entry.kind === "result" ? (
                  <QuotaCard
                    key={entry.result.id}
                    source={entry.result}
                    prefs={prefs}
                    editable={editable}
                    refreshing={refreshingId === entry.result.id}
                    onRefresh={(id) => load({ id })}
                    onEdit={openEdit}
                    onView={setViewing}
                    onEditItem={(source, item) => setItemCtx({ source, item })}
                  />
                ) : (
                  <QuotaDisabledCard
                    key={entry.source.id}
                    source={entry.source}
                    prefs={prefs}
                    editable={editable}
                    busy={busyId === entry.source.id}
                    onEnable={enableSource}
                    onEdit={openEdit}
                  />
                )
              )}
            </div>

            {hidden.length > 0 && (
              <div className="flex flex-wrap items-center gap-1.5 text-xs text-muted-foreground">
                <span>{t("hidden_sources")}</span>
                {hidden.map((entry) => (
                  <button
                    key={cardEntryId(entry)}
                    type="button"
                    className="rounded-sm border border-border px-1.5 py-0.5 hover:bg-accent"
                    onClick={() => setOverride(cardEntryId(entry), { hidden: false })}
                  >
                    {cardEntryName(entry)} · {t("restore")}
                  </button>
                ))}
              </div>
            )}
          </div>
        )}
      </PageContent>

      {/* 每次打开时挂载并初始化草稿；后台刷新替换配置对象不应重置编辑内容。 */}
      {editing !== undefined && (
        <QuotaEditorDialog
          open
          onOpenChange={(o) => !o && setEditing(undefined)}
          source={editing}
          builtins={cfg?.builtins ?? []}
          defaults={{
            refresh: cfg?.defaultRefresh ?? 20,
            warning: cfg?.defaultWarning ?? 80,
          }}
          onSaved={() => {
            setEditing(undefined)
            void load("afterWrite")
          }}
        />
      )}

      {viewing && (
        <QuotaSourceViewDialog
          open
          onOpenChange={(o) => !o && setViewing(null)}
          source={viewing}
          {...viewProps(viewing.id)}
          onReset={() => resetSourceView(viewing.id)}
        />
      )}

      {itemCtx && (
        <QuotaItemDialog
          open
          onOpenChange={(o) => !o && setItemCtx(null)}
          source={itemCtx.source}
          item={itemCtx.item}
          {...viewProps(itemOverrideKey(itemCtx.source.id, itemCtx.item.id))}
        />
      )}

      {settingsOpen && cfg && (
        <QuotaSettingsDialog
          open
          onOpenChange={setSettingsOpen}
          config={cfg}
          onSaved={refresh}
        />
      )}
    </PageContainer>
  )
}
